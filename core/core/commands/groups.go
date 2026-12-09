package cmd

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"whoisthat-core/db"
	"whoisthat-core/lib"
	appconfig "whoisthat-core/lib/AppConfig"
	"whoisthat-core/lib/happ"
	"whoisthat-core/lib/logger"
	"whoisthat-core/lib/netmark"
	proxy "whoisthat-core/lib/proxy/mainproxy"
	"whoisthat-core/lib/xrayjson"
	"whoisthat-core/structs"
	"whoisthat-core/utils"
)

var subscription_mutex = sync.Mutex{}

var (
	userinfoRe = regexp.MustCompile(`://[^/\s@]+@`)
	queryRe    = regexp.MustCompile(`\?[^\s"']*`)
)

// redactSecret removes credentials from a URL before it reaches a log line or
// a notification: provider tokens live in the query string or in userinfo.
func redactSecret(s string) string {
	s = userinfoRe.ReplaceAllString(s, "://…@")
	return queryRe.ReplaceAllString(s, "?…")
}

// redactSubscriptionURL also hides the path, where providers often put the
// subscription token.
func redactSubscriptionURL(s string) string {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return redactSecret(s)
	}
	if u.Path != "" && u.Path != "/" {
		u.Path = "/..."
	}
	return redactSecret(u.String())
}

// UpdateSubscription is the manual/foreground refresh path. It blocks on the
// subscription lock so a CLI `sub refresh` or a just-added group is never
// dropped because the background scheduler happens to be fetching.
func (cmd *Cmd) UpdateSubscription(data structs.UpdateSubscriptionData, proxy_manager *proxy.ProxyManager) {
	subscription_mutex.Lock()
	defer subscription_mutex.Unlock()
	cmd.updateSubscriptionLocked(data, proxy_manager, false)
}

// AutoUpdateSubscription is the background path. It never waits for a manual
// update, re-checks the group under the lock, and returns whether an attempt
// was made so the scheduler can drive retries/backoff.
func (cmd *Cmd) AutoUpdateSubscription(data structs.UpdateSubscriptionData, proxy_manager *proxy.ProxyManager, force bool) (ok bool, attempted bool) {
	if !subscription_mutex.TryLock() {
		return true, false
	}
	defer subscription_mutex.Unlock()

	group, err := cmd.DB.LoadGroupConfig(data.GroupId)
	if err != nil {
		logger.Warnf("auto-update: cannot load group %d: %v", data.GroupId, err)
		return false, true
	}
	if group.SubscriptionUrl == "" || group.SubAutoUpdateDisabled {
		return true, false
	}
	if force {
		// A manual update may have learned the interval while this target sat
		// in the probe queue.
		if effectiveUpdateInterval(group) > 0 {
			return true, false
		}
	} else if !subscriptionDue(group, time.Now()) {
		return true, false
	}
	return cmd.updateSubscriptionLocked(data, proxy_manager, true), true
}

func (cmd *Cmd) updateSubscriptionLocked(data structs.UpdateSubscriptionData, proxy_manager *proxy.ProxyManager, background bool) bool {
	group, err := cmd.DB.LoadGroupConfig(data.GroupId)
	if err != nil {
		cmd.warn("update-subscription-failed", "Failed to load group config for updating subscription")
		return false
	}

	fetched, err := fetchSubscription(group)
	if err != nil {
		logger.Warnf("update-subscription: failed to GET %s: %s", redactSubscriptionURL(group.SubscriptionUrl), err)
		cmd.warn("update-subscription-failed", err.Error())
		return false
	}
	if fetched.NotModified {
		return cmd.applyNotModified(data, group, fetched.Resp, background)
	}
	subscription_content := fetched.Body
	resp := fetched.Resp

	// Extract Happ routing links from response headers and body. A JSON
	// subscription still uses its routing header for custom geo assets.
	happLinks := happ.ExtractLinksFromResponse(resp)
	happLinks = append(happLinks, happ.ExtractLinks([]byte(subscription_content))...)

	var db_profiles []structs.DBAddProfileData
	if fetched.JSONProfiles != nil {
		db_profiles = lib.ConfigProfilesToDBData(fetched.JSONProfiles, data.GroupId)
	} else {
		db_profiles = lib.GetDBAddProfileDatasFromStr(subscription_content, data.GroupId)
	}
	format := "uri"
	if fetched.JSONProfiles != nil {
		format = "json"
	} else {
		for _, profile := range db_profiles {
			if profile.Managed {
				format = "json"
				break
			}
		}
	}

	// Persist subscription-derived metadata against a fresh group snapshot.
	// Never save the pre-fetch struct: a concurrent rename, auto-update toggle
	// or routing-mode change must not be overwritten.
	fields := subscriptionFieldsFromResponse(resp, subscription_content, group.SubscriptionUrl, format)
	if len(db_profiles) == 0 {
		// An empty body says nothing about the subscription format.
		fields.Format = nil
	}
	group, err = cmd.DB.MergeSubscriptionFields(data.GroupId, fields)
	if err != nil {
		logger.Warn("update-subscription: failed to save subscription metadata:", err)
		cmd.warn("update-subscription-failed", "Failed to save subscription metadata")
		return false
	}

	if len(db_profiles) == 0 {
		logger.Warnf("update-subscription: parsed 0 profiles from content (len=%d)", len(subscription_content))
		cmd.warn("update-subscription-failed", "No profiles found in subscription")
		return false
	}

	keep_profile_id := 0
	if proxy_manager != nil {
		status := proxy_manager.GetStatus()
		if status.Connection == "connected" && status.Profile.GroupId == data.GroupId {
			keep_profile_id = status.Profile.Id
		}
	}

	profiles, err := cmd.DB.UpdateGroupAndProfiles(data.GroupId, db_profiles, keep_profile_id)
	if err != nil {
		logger.Warn("update-subscription: failed to update DB:", err)
		cmd.warn("update-subscription-failed", "Failed to add new subscription content to database")
		return false
	}

	// The timestamps mean "last successful profile merge" and "last successful
	// check"; both move only after the profiles are durable. The validators
	// are stored with the URL that produced them.
	now := time.Now().Unix()
	fields = db.SubscriptionFields{LastUpdated: &now, LastChecked: &now}
	applyValidatorFields(&fields, fetched.Resp, fetched.URL)
	group, err = cmd.DB.MergeSubscriptionFields(data.GroupId, fields)
	if err != nil {
		logger.Warn("update-subscription: failed to save last-updated timestamp:", err)
		cmd.warn("update-subscription-failed", "Failed to save subscription metadata")
		return false
	}

	// Upsert extracted Happ routing profiles
	var profilesNeedingGeo []structs.RoutingProfile
	happRoutingMutex.Lock()
	for _, link := range happLinks {
		rp, isOff, err := happ.UpsertFromLink(cmd.DB, data.GroupId, link, now)
		if err != nil {
			logger.Warnf("update-subscription: failed to import happ routing link: %v", err)
			continue
		}
		if !isOff && rp.State == "updating" {
			profilesNeedingGeo = append(profilesNeedingGeo, rp)
		}
	}
	happRoutingMutex.Unlock()

	// Refresh group configuration after Happ link updates
	if refreshedGroup, err := cmd.DB.LoadGroupConfig(data.GroupId); err == nil {
		group = refreshedGroup
	}

	routingProfiles, _ := cmd.DB.ListRoutingProfileInfos(data.GroupId, group.ActiveRoutingProfileId)
	if background {
		logger.Debugf("auto-update: subscription %s: %d profiles, %d routing profiles", group.Name, len(profiles), len(routingProfiles))
	} else {
		logger.Infof("subscription %s: %d profiles, %d routing profiles", group.Name, len(profiles), len(routingProfiles))
	}
	cmd.send("subscription-updated", structs.SubscriptionUpdated{
		GroupId:         data.GroupId,
		Group:           group,
		Profiles:        profiles,
		RoutingProfiles: routingProfiles,
		Auto:            background,
	})

	if !background && proxy_manager != nil {
		st := proxy_manager.GetStatus()
		if st.Connection == "connected" && st.Profile.GroupId == data.GroupId {
			cmd.refreshDnsHijackFor(st.Profile)
		}
	}

	if len(profilesNeedingGeo) > 0 {
		go func(gID int, profs []structs.RoutingProfile, bg bool) {
			for _, p := range profs {
				ctx, cancel := context.WithTimeout(context.Background(), 7*time.Minute)
				err := happ.EnsureProfileGeo(ctx, cmd.DB, &p)
				cancel()
				if err != nil {
					logger.Warnf("async geo download failed for profile %s: %v", p.Name, err)
				}
				happRoutingMutex.Lock()
				grp, err := cmd.DB.LoadGroupConfig(gID)
				if err == nil {
					if grp.PendingActiveRoutingProfileId == p.Id && p.State == "ready" {
						if err := cmd.DB.SetActiveRoutingProfile(gID, p.Id); err != nil {
							logger.Warnf("group %d: cannot persist active routing profile %s: %v", gID, p.Id, err)
						} else {
							grp.ActiveRoutingProfileId = p.Id
						}
					}
					// A background refresh must not reconfigure a live session;
					// the new routing profile applies on the next connect.
					if !bg && proxy_manager != nil {
						st := proxy_manager.GetStatus()
						if st.Connection == "connected" && st.Profile.GroupId == gID && grp.ActiveRoutingProfileId == p.Id {
							cmd.reloadRouting(proxy_manager, appconfig.GetConfig().TunName)
							cmd.refreshDnsHijackFor(st.Profile)
						}
					}
					rProfiles, _ := cmd.DB.ListRoutingProfileInfos(gID, grp.ActiveRoutingProfileId)
					groupWithProfiles, _ := cmd.DB.GetGroupDataAndProfiles(gID)
					cmd.send("subscription-updated", structs.SubscriptionUpdated{
						GroupId:         gID,
						Group:           grp,
						Profiles:        groupWithProfiles.Profiles,
						RoutingProfiles: rProfiles,
						Auto:            bg,
					})
				}
				happRoutingMutex.Unlock()
			}
		}(data.GroupId, profilesNeedingGeo, background)
	}

	// Auto-test the freshly-imported profiles so users see live latencies
	// immediately after `u`. Skip for background refreshes so the network is
	// not put under test load, and skip large subscriptions to avoid
	// port-pool exhaustion on slow machines.
	ac := appconfig.GetConfig()
	if !background && proxy_manager != nil && ac.TestConfig.AutoTestOnSub && len(profiles) > 0 && len(profiles) <= 50 {
		method := "http-get"
		total := proxy_manager.TestGroup(profiles, method, 0)
		proxy_manager.SeedTestProgress(data.GroupId, total)
	}
	return true
}

// applyNotModified finishes a conditional-GET refresh: metadata headers are
// merged, the profile list stays as it is, and the request ends with the usual
// subscription-updated frame so CLI and deeplink callers do not wait for a
// timeout.
func (cmd *Cmd) applyNotModified(data structs.UpdateSubscriptionData, group structs.Group, resp *http.Response, background bool) bool {
	now := time.Now().Unix()
	fields := subscriptionHeaderFields(resp)
	fields.LastChecked = &now
	merged, err := cmd.DB.MergeSubscriptionFields(data.GroupId, fields)
	if err != nil {
		logger.Warn("update-subscription: failed to save 304 metadata:", err)
		cmd.warn("update-subscription-failed", "Failed to save subscription metadata")
		return false
	}
	groupWithProfiles, err := cmd.DB.GetGroupDataAndProfiles(data.GroupId)
	if err != nil {
		logger.Warn("update-subscription: failed to read group after 304:", err)
		cmd.warn("update-subscription-failed", "Failed to read subscription profiles")
		return false
	}
	logger.Debugf("update-subscription: %s not modified", redactSubscriptionURL(group.SubscriptionUrl))
	cmd.send("subscription-updated", structs.SubscriptionUpdated{
		GroupId:         data.GroupId,
		Group:           merged,
		Profiles:        groupWithProfiles.Profiles,
		RoutingProfiles: groupWithProfiles.RoutingProfiles,
		Auto:            background,
		Unchanged:       true,
	})
	return true
}

func applyValidatorFields(fields *db.SubscriptionFields, resp *http.Response, usedURL string) {
	etag := ""
	lastModified := ""
	if resp != nil {
		etag = resp.Header.Get("ETag")
		lastModified = resp.Header.Get("Last-Modified")
	}
	fields.ETag = &etag
	fields.LastModified = &lastModified
	if (etag != "" || lastModified != "") && usedURL != "" {
		fields.ValidatorURL = &usedURL
		return
	}
	empty := ""
	fields.ValidatorURL = &empty
}

func subscriptionHeaderFields(resp *http.Response) db.SubscriptionFields {
	fields := subscriptionUserInfoFields(resp)
	if resp == nil {
		return fields
	}
	if title := decodeProfileTitle(resp.Header.Get("profile-title")); title != "" {
		fields.Title = &title
	}
	if raw := strings.TrimSpace(resp.Header.Get("profile-update-interval")); raw != "" {
		if seconds, action := parseUpdateIntervalValue(raw); action != updateIntervalKeep {
			fields.ProviderInterval = &seconds
		}
	}
	return fields
}

func subscriptionUserInfoFields(resp *http.Response) db.SubscriptionFields {
	fields := db.SubscriptionFields{}
	if resp == nil {
		return fields
	}
	for _, part := range strings.Split(resp.Header.Get("subscription-userinfo"), ";") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		val, err := strconv.ParseInt(strings.TrimSpace(kv[1]), 10, 64)
		if err != nil {
			continue
		}
		switch strings.TrimSpace(kv[0]) {
		case "upload":
			fields.Upload = &val
		case "download":
			fields.Download = &val
		case "total":
			fields.Total = &val
		case "expire":
			fields.Expires = &val
		}
	}
	return fields
}

// maxSubBytes caps how much we'll read from a subscription endpoint. A
// legit subscription is a few hundred KB of base64 URIs; 64 MiB leaves room
// for large share-link lists and protects the core from OOM via a hostile or
// misconfigured server.
const (
	maxSubBytes      = 64 * 1024 * 1024
	subHeaderTimeout = 30 * time.Second
	subIdleTimeout   = 60 * time.Second
	subTotalTimeout  = 10 * time.Minute
)

func newSubClient() *http.Client {
	transport := netmark.Transport()
	transport.ResponseHeaderTimeout = subHeaderTimeout
	return &http.Client{Transport: transport}
}

// subClient has no total Client.Timeout: a 64 MiB body on a slow link is
// legitimate. Headers are bounded by ResponseHeaderTimeout, the body by an
// idle watchdog and a generous overall deadline.
var subClient = newSubClient()

// fetchedSubscription carries a body that was already classified once, so a
// JSON subscription is not parsed twice (sniff + import). NotModified is a 304
// response: the group exists, but the provider body is unchanged.
type fetchedSubscription struct {
	Body         string
	Resp         *http.Response
	URL          string
	JSONProfiles []xrayjson.Profile
	NotModified  bool
}

var errNotModified = errors.New("subscription not modified")

type idleTimeoutReader struct {
	body    io.ReadCloser
	timeout time.Duration
	timer   *time.Timer
}

func newIdleTimeoutReader(body io.ReadCloser, timeout time.Duration) *idleTimeoutReader {
	r := &idleTimeoutReader{body: body, timeout: timeout}
	r.timer = time.AfterFunc(timeout, func() { _ = body.Close() })
	return r
}

func (r *idleTimeoutReader) Read(p []byte) (int, error) {
	n, err := r.body.Read(p)
	if n > 0 {
		r.timer.Reset(r.timeout)
	}
	return n, err
}

func (r *idleTimeoutReader) Close() error {
	r.timer.Stop()
	return r.body.Close()
}

// fetchSubscription prefers the provider's JSON form (<url>/json) so each
// server keeps its own provider-owned routing. When that endpoint is missing or
// does not return usable Xray configurations, the regular share-link list is
// used.
func fetchSubscription(group structs.Group) (fetchedSubscription, error) {
	fetchOne := func(rawURL string) (fetchedSubscription, error) {
		etag := ""
		lastModified := ""
		if group.SubValidatorURL != "" && rawURL == group.SubValidatorURL {
			etag = group.SubETag
			lastModified = group.SubLastModified
		}
		body, resp, err := fetchSubscriptionURL(rawURL, etag, lastModified)
		if errors.Is(err, errNotModified) {
			return fetchedSubscription{Resp: resp, URL: rawURL, NotModified: true}, nil
		}
		if err != nil {
			return fetchedSubscription{}, err
		}
		var profiles []xrayjson.Profile
		if parsed, parseErr := xrayjson.Parse([]byte(body)); parseErr == nil && len(parsed) > 0 {
			profiles = parsed
		}
		return fetchedSubscription{Body: body, Resp: resp, URL: rawURL, JSONProfiles: profiles}, nil
	}

	if jsonURL, ok := subscriptionJSONURL(group.SubscriptionUrl); ok {
		fetched, err := fetchOne(jsonURL)
		if err == nil {
			if fetched.NotModified || len(fetched.JSONProfiles) > 0 {
				if !fetched.NotModified {
					logger.Debugf("update-subscription: using JSON format %s", redactSubscriptionURL(jsonURL))
				}
				return fetched, nil
			}
		}
	}

	return fetchOne(group.SubscriptionUrl)
}

// subscriptionJSONURL appends /json to a subscription URL unless it already
// points at the JSON endpoint.
func subscriptionJSONURL(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false
	}
	if strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/json") {
		return "", false
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/json"
	return u.String(), true
}

func sanitizeTransportError(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		return urlErr.Err
	}
	return err
}

func fetchSubscriptionURL(subscriptionURL, etag, lastModified string) (string, *http.Response, error) {
	// Reject non-http(s) schemes to avoid protocol-smuggling surprises
	// (e.g. file:// reads from local disk).
	if !strings.HasPrefix(subscriptionURL, "http://") &&
		!strings.HasPrefix(subscriptionURL, "https://") {
		return "", nil, fmt.Errorf("invalid subscription URL scheme")
	}

	ctx, cancel := context.WithTimeout(context.Background(), subTotalTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, "GET", subscriptionURL, nil)
	if err != nil {
		return "", nil, fmt.Errorf("invalid subscription URL")
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if lastModified != "" {
		req.Header.Set("If-Modified-Since", lastModified)
	}

	cfg := appconfig.GetConfig()
	if cfg.HwidEnabled && cfg.Hwid != "" {
		req.Header.Set("x-hwid", cfg.Hwid)
		req.Header.Set("x-device-os", appconfig.Platform())
		req.Header.Set("x-ver-os", appconfig.KernelVersion())
		req.Header.Set("x-device-model", appconfig.DistroModel())
	}
	req.Header.Set("user-agent", cfg.UserAgent)

	resp, err := subClient.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("subscription request failed: %w", sanitizeTransportError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		return "", resp, errNotModified
	}
	if resp.StatusCode != 200 {
		return "", nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxSubBytes {
		return "", nil, fmt.Errorf("subscription body exceeds %d MiB", maxSubBytes>>20)
	}

	body := newIdleTimeoutReader(resp.Body, subIdleTimeout)
	defer body.Close()

	// Read one extra byte so "exactly the limit" is accepted and "over the
	// limit" is a visible error instead of a silently truncated profile list.
	bodyBytes, err := readLimitedBody(body, maxSubBytes)
	if err != nil {
		return "", nil, err
	}

	return string(bodyBytes), resp, nil
}

func readLimitedBody(r io.Reader, limit int64) ([]byte, error) {
	bodyBytes, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read subscription body: %w", err)
	}
	if int64(len(bodyBytes)) > limit {
		return nil, fmt.Errorf("subscription body exceeds %d MiB", limit>>20)
	}
	return bodyBytes, nil
}

const (
	minUpdateIntervalHours   = 1
	maxUpdateIntervalHours   = 8760
	maxUpdateIntervalSeconds = maxUpdateIntervalHours * 3600
)

type updateIntervalAction int

const (
	updateIntervalKeep updateIntervalAction = iota
	updateIntervalSet
	updateIntervalClear
)

// parseUpdateIntervalValue interprets the provider value. The standard unit is
// hours; 0 explicitly disables the schedule. Invalid values are ignored so a
// single bad header cannot erase a working interval.
func parseUpdateIntervalValue(raw string) (int64, updateIntervalAction) {
	raw = strings.Trim(strings.TrimSpace(raw), `"'`)
	if raw == "" {
		return 0, updateIntervalKeep
	}
	hours, err := strconv.Atoi(raw)
	if err != nil {
		return 0, updateIntervalKeep
	}
	switch {
	case hours == 0:
		return 0, updateIntervalClear
	case hours < minUpdateIntervalHours || hours > maxUpdateIntervalHours:
		return 0, updateIntervalKeep
	default:
		return int64(hours) * 3600, updateIntervalSet
	}
}

// parseProfileUpdateInterval prefers the standard HTTP header and falls back to
// a body directive (plain or base64), which some providers use instead.
func parseProfileUpdateInterval(resp *http.Response, body string) (int64, updateIntervalAction) {
	sawValue := false
	if resp != nil {
		if raw := strings.TrimSpace(resp.Header.Get("profile-update-interval")); raw != "" {
			sawValue = true
			if seconds, action := parseUpdateIntervalValue(raw); action != updateIntervalKeep {
				return seconds, action
			}
		}
	}
	if raw, ok := lib.SubscriptionHeader(body, "profile-update-interval"); ok {
		sawValue = true
		if seconds, action := parseUpdateIntervalValue(raw); action != updateIntervalKeep {
			return seconds, action
		}
	}
	if sawValue {
		return 0, updateIntervalKeep
	}
	return 0, updateIntervalClear
}

func subscriptionFieldsFromResponse(resp *http.Response, body, subscriptionURL, format string) db.SubscriptionFields {
	fields := db.SubscriptionFields{Format: &format}
	if title := subscriptionTitle(resp, subscriptionURL); title != "" {
		fields.Title = &title
	}
	userinfo := subscriptionUserInfoFields(resp)
	fields.Upload = userinfo.Upload
	fields.Download = userinfo.Download
	fields.Total = userinfo.Total
	fields.Expires = userinfo.Expires
	if seconds, action := parseProfileUpdateInterval(resp, body); action != updateIntervalKeep {
		fields.ProviderInterval = &seconds
	}
	return fields
}

// subscriptionTitle returns the display name a provider advertises in the
// profile-title response header (Happ/Remnawave send it, optionally base64
// encoded), falling back to the subscription URL host.
func subscriptionTitle(resp *http.Response, subscriptionURL string) string {
	if resp != nil {
		if title := decodeProfileTitle(resp.Header.Get("profile-title")); title != "" {
			return title
		}
	}
	return utils.SubscriptionHost(subscriptionURL)
}

func decodeProfileTitle(raw string) string {
	title := strings.Trim(strings.TrimSpace(raw), `"'`)
	if encoded, ok := strings.CutPrefix(title, "base64:"); ok {
		encoded = strings.TrimSpace(encoded)
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			decoded, err = base64.RawStdEncoding.DecodeString(encoded)
		}
		if err != nil {
			return ""
		}
		title = string(decoded)
	}
	title = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, title)
	title = strings.Join(strings.Fields(title), " ")
	title = strings.Trim(title, `"'`)
	// Keep the tree readable even if a provider sends a paragraph.
	if runes := []rune(title); len(runes) > 80 {
		title = string(runes[:80])
	}
	return title
}
