package cmd

import (
	"context"
	"encoding/base64"
	"errors"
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
	"whoisthat-core/lib/logger"
	"whoisthat-core/lib/netmark"
	proxy "whoisthat-core/lib/proxy/mainproxy"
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
// dropped because the background scheduler happens to be fetching. The
// per-refresh download budget starts after the lock is acquired, so a manual
// refresh can wait for refreshes already queued ahead of it.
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

	ctx, cancel := context.WithTimeout(context.Background(), subTotalTimeout)
	defer cancel()
	run := registerSubscriptionRun(data.GroupId, cancel)
	defer unregisterSubscriptionRun(data.GroupId, run)

	progress := newProgressReporter(cmd, data, 0)
	progress.setPhase("connecting")
	source, err := openSubscription(ctx, group)
	if err != nil {
		if run.cancelled.Load() {
			cmd.sendCancelled(data.GroupId, background)
			return false
		}
		logger.Warnf("update-subscription: failed to GET %s: %s", redactSubscriptionURL(group.SubscriptionUrl), err)
		cmd.warn("update-subscription-failed", err.Error())
		return false
	}
	defer source.Close()
	if source.NotModified {
		return cmd.applyNotModified(data, group, source.Resp, background)
	}

	progress.total = source.Resp.ContentLength
	progress.setPhase("downloading")

	importSource := func(src *subscriptionSource) ([]structs.Profile, string, error) {
		if src.JSON {
			profiles, err := cmd.importStreamSource(ctx, data, group, src, proxy_manager, progress)
			return profiles, "json", err
		}
		return cmd.importWholeSource(data, group, src, proxy_manager, progress)
	}

	profiles, format, err := importSource(source)
	if err != nil && ctx.Err() == nil && !run.cancelled.Load() && source.URL != group.SubscriptionUrl {
		// A broken or empty /json endpoint falls back to the main URL.
		_ = source.Close()
		progress.bytes, progress.profiles, progress.skipped, progress.lastAt = 0, 0, 0, 0
		source, err = openSubscriptionURL(ctx, group, group.SubscriptionUrl)
		if err == nil {
			defer source.Close()
			if source.NotModified {
				return cmd.applyNotModified(data, group, source.Resp, background)
			}
			progress.total = source.Resp.ContentLength
			profiles, format, err = importSource(source)
		}
	}
	if err != nil {
		if run.cancelled.Load() {
			cmd.sendCancelled(data.GroupId, background)
			return false
		}
		logger.Warnf("update-subscription: failed to import %s: %s", redactSubscriptionURL(group.SubscriptionUrl), err)
		cmd.warn("update-subscription-failed", err.Error())
		return false
	}
	if len(profiles) == 0 {
		if source.URL != group.SubscriptionUrl {
			// The /json stream produced no usable configuration (for example a
			// JSON error object). Try the main URL before giving up.
			_ = source.Close()
			progress.bytes, progress.profiles, progress.skipped, progress.lastAt = 0, 0, 0, 0
			source, err = openSubscriptionURL(ctx, group, group.SubscriptionUrl)
			if err == nil {
				defer source.Close()
				if source.NotModified {
					return cmd.applyNotModified(data, group, source.Resp, background)
				}
				progress.total = source.Resp.ContentLength
				profiles, format, err = importSource(source)
			}
		}
	}
	if err != nil {
		if run.cancelled.Load() {
			cmd.sendCancelled(data.GroupId, background)
			return false
		}
		logger.Warnf("update-subscription: failed to import %s: %s", redactSubscriptionURL(group.SubscriptionUrl), err)
		cmd.warn("update-subscription-failed", err.Error())
		return false
	}
	if len(profiles) == 0 {
		cmd.mergeEmptySubscriptionFields(data.GroupId, group, source)
		logger.Warn("update-subscription: no usable profiles in subscription")
		cmd.warn("update-subscription-failed", "No profiles found in subscription")
		return false
	}
	if run.cancelled.Load() {
		cmd.sendCancelled(data.GroupId, background)
		return false
	}

	if !cmd.finishSubscriptionSource(data, group, source, profiles, format, proxy_manager, background) {
		return false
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
)

// subTotalTimeout is the overall download budget for one subscription refresh.
// Tests shorten it; do not add parallel refresh tests that mutate it.
var subTotalTimeout = 10 * time.Minute

func newSubClient() *http.Client {
	transport := netmark.Transport()
	transport.ResponseHeaderTimeout = subHeaderTimeout
	return &http.Client{Transport: transport}
}

// subClient has no total Client.Timeout: a 64 MiB body on a slow link is
// legitimate. Headers are bounded by ResponseHeaderTimeout, the body by an
// idle watchdog and a generous overall deadline.
var subClient = newSubClient()

// fetchedSubscription is gone; subscription_source.go owns streaming and
// whole-body reads.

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
