package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"whoisthat-core/lib"
	appconfig "whoisthat-core/lib/AppConfig"
	"whoisthat-core/lib/happ"
	"whoisthat-core/lib/logger"
	proxy "whoisthat-core/lib/proxy/mainproxy"
	"whoisthat-core/lib/xrayjson"
	"whoisthat-core/structs"
)

const (
	maxStreamBytes         = int64(2) << 30
	maxStreamProfiles      = 50_000
	maxProfileConfigBytes  = 4 << 20
	progressBytesThreshold = 1 << 20
	progressProfileStep    = 100
)

type subscriptionProgressReporter struct {
	cmd      *Cmd
	data     structs.UpdateSubscriptionData
	enabled  bool
	total    int64
	bytes    int64
	profiles int
	skipped  int
	phase    string
	lastAt   int64
}

func newProgressReporter(cmd *Cmd, data structs.UpdateSubscriptionData, total int64) *subscriptionProgressReporter {
	return &subscriptionProgressReporter{cmd: cmd, data: data, enabled: data.Progress, total: total}
}

func (r *subscriptionProgressReporter) setPhase(phase string) {
	r.phase = phase
	r.emit()
}

func (r *subscriptionProgressReporter) setBytes(n int64) {
	r.bytes = n
	if n-r.lastAt >= progressBytesThreshold {
		r.lastAt = n
		r.emit()
	}
}

func (r *subscriptionProgressReporter) addProfile() {
	r.profiles++
	if r.profiles%progressProfileStep == 0 {
		r.emit()
	}
}

func (r *subscriptionProgressReporter) addSkipped() {
	r.skipped++
}

func (r *subscriptionProgressReporter) emit() {
	if !r.enabled {
		return
	}
	r.cmd.send("subscription-progress", structs.SubscriptionProgress{
		GroupId:    r.data.GroupId,
		BytesRead:  r.bytes,
		TotalBytes: r.total,
		Profiles:   r.profiles,
		Skipped:    r.skipped,
		Phase:      r.phase,
	})
}

type streamCounter struct {
	r      io.Reader
	n      int64
	limit  int64
	onRead func(int64)
}

func (c *streamCounter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.n > c.limit {
		return n, fmt.Errorf("subscription body exceeds %d GiB", c.limit>>30)
	}
	if c.onRead != nil {
		c.onRead(c.n)
	}
	return n, err
}

func (cmd *Cmd) keepProfileID(groupID int, proxy_manager *proxy.ProxyManager) int {
	if proxy_manager == nil {
		return 0
	}
	status := proxy_manager.GetStatus()
	if status.Connection == "connected" && status.Profile.GroupId == groupID {
		return status.Profile.Id
	}
	return 0
}

func (cmd *Cmd) importWholeSource(data structs.UpdateSubscriptionData, group structs.Group, source *subscriptionSource, proxy_manager *proxy.ProxyManager, progress *subscriptionProgressReporter) ([]structs.Profile, string, error) {
	dbProfiles := lib.GetDBAddProfileDatasFromStr(source.Whole, data.GroupId)
	if len(dbProfiles) == 0 {
		return nil, "uri", nil
	}
	format := "uri"
	for _, p := range dbProfiles {
		if p.Managed {
			format = "json"
			break
		}
	}
	progress.setPhase("writing")
	profiles, err := cmd.DB.UpdateGroupAndProfiles(data.GroupId, dbProfiles, cmd.keepProfileID(data.GroupId, proxy_manager))
	return profiles, format, err
}

func (cmd *Cmd) importStreamSource(ctx context.Context, data structs.UpdateSubscriptionData, group structs.Group, source *subscriptionSource, proxy_manager *proxy.ProxyManager, progress *subscriptionProgressReporter) ([]structs.Profile, error) {
	imp, err := cmd.DB.BeginGroupImport(data.GroupId, cmd.keepProfileID(data.GroupId, proxy_manager))
	if err != nil {
		return nil, err
	}
	keep := true
	defer func() {
		if keep {
			imp.Abort()
		}
	}()

	seen := make(map[string]int)
	skipped := 0
	counter := &streamCounter{
		r:     source.Reader(),
		limit: maxStreamBytes,
		onRead: func(n int64) {
			progress.setBytes(n)
		},
	}
	progress.setPhase("downloading")
	progress.setPhase("parsing")
	err = xrayjson.DecodeEach(counter, source.Array, func(raw json.RawMessage, index int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if imp.Count() >= maxStreamProfiles {
			return fmt.Errorf("subscription has more than %d profiles", maxStreamProfiles)
		}
		if len(raw) > maxProfileConfigBytes {
			skipped++
			progress.addSkipped()
			logger.Warnf("update-subscription: profile %d exceeds %d bytes; skipped", index, maxProfileConfigBytes)
			return nil
		}
		parsed, err := xrayjson.ParseOne(raw, index)
		if err != nil {
			skipped++
			progress.addSkipped()
			logger.Debugf("update-subscription: profile %d skipped: %v", index, err)
			return nil
		}
		seen[parsed.ProviderKey]++
		if n := seen[parsed.ProviderKey]; n > 1 {
			parsed.ProviderKey = fmt.Sprintf("%s#%d", parsed.ProviderKey, n)
		}
		_, added, err := imp.Add(structs.DBAddProfileData{
			Name:        parsed.Name,
			Protocol:    parsed.Protocol,
			Address:     parsed.Address,
			Host:        parsed.Host,
			Port:        parsed.Port,
			GroupId:     data.GroupId,
			NanoID:      lib.GenerateNanoID(),
			Config:      raw,
			ProviderKey: parsed.ProviderKey,
			Managed:     true,
		})
		if err != nil {
			return err
		}
		if added {
			progress.addProfile()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if imp.Count() == 0 {
		progress.setPhase("committing")
		imp.Abort()
		keep = false
		return nil, nil
	}
	progress.setPhase("committing")
	profiles, err := imp.Finish()
	keep = false
	return profiles, err
}

func (cmd *Cmd) sendCancelled(groupID int, background bool) {
	group, err := cmd.DB.LoadGroupConfig(groupID)
	if err != nil {
		return
	}
	groupWithProfiles, err := cmd.DB.GetGroupDataAndProfiles(groupID)
	if err != nil {
		return
	}
	cmd.send("subscription-updated", structs.SubscriptionUpdated{
		GroupId:         groupID,
		Group:           group,
		Profiles:        groupWithProfiles.Profiles,
		RoutingProfiles: groupWithProfiles.RoutingProfiles,
		Auto:            background,
		Cancelled:       true,
	})
}

func (cmd *Cmd) finishSubscriptionSource(data structs.UpdateSubscriptionData, group structs.Group, source *subscriptionSource, profiles []structs.Profile, format string, proxy_manager *proxy.ProxyManager, background bool) bool {
	now := time.Now().Unix()
	fields := subscriptionFieldsFromResponse(source.Resp, source.Whole, group.SubscriptionUrl, format)
	fields.LastUpdated = &now
	fields.LastChecked = &now
	applyValidatorFields(&fields, source.Resp, source.URL)
	group, err := cmd.DB.MergeSubscriptionFields(data.GroupId, fields)
	if err != nil {
		logger.Warn("update-subscription: failed to save subscription metadata:", err)
		cmd.warn("update-subscription-failed", "Failed to save subscription metadata")
		return false
	}

	happLinks := happLinksForSource(source)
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
		go cmd.ensureGeoAfterImport(data.GroupId, profilesNeedingGeo, background, proxy_manager)
	}
	return true
}

func happLinksForSource(source *subscriptionSource) []string {
	links := happ.ExtractLinksFromResponse(source.Resp)
	if !source.JSON {
		links = append(links, happ.ExtractLinks([]byte(source.Whole))...)
	}
	return links
}

func (cmd *Cmd) mergeEmptySubscriptionFields(groupID int, group structs.Group, source *subscriptionSource) {
	fields := subscriptionFieldsFromResponse(source.Resp, source.Whole, group.SubscriptionUrl, "")
	// An empty body says nothing about the subscription format.
	fields.Format = nil
	if _, err := cmd.DB.MergeSubscriptionFields(groupID, fields); err != nil {
		logger.Warn("update-subscription: failed to save empty-subscription metadata:", err)
	}
}

func (cmd *Cmd) ensureGeoAfterImport(gid int, profiles []structs.RoutingProfile, background bool, proxy_manager *proxy.ProxyManager) {
	for _, p := range profiles {
		ctx, cancel := context.WithTimeout(context.Background(), 7*time.Minute)
		err := happ.EnsureProfileGeo(ctx, cmd.DB, &p)
		cancel()
		if err != nil {
			logger.Warnf("async geo download failed for profile %s: %v", p.Name, err)
		}
		happRoutingMutex.Lock()
		grp, err := cmd.DB.LoadGroupConfig(gid)
		if err == nil {
			if grp.PendingActiveRoutingProfileId == p.Id && p.State == "ready" {
				if err := cmd.DB.SetActiveRoutingProfile(gid, p.Id); err != nil {
					logger.Warnf("group %d: cannot persist active routing profile %s: %v", gid, p.Id, err)
				} else {
					grp.ActiveRoutingProfileId = p.Id
				}
			}
			// A background refresh must not reconfigure a live session;
			// the new routing profile applies on the next connect.
			if !background && proxy_manager != nil {
				st := proxy_manager.GetStatus()
				if st.Connection == "connected" && st.Profile.GroupId == gid && grp.ActiveRoutingProfileId == p.Id {
					cmd.reloadRouting(proxy_manager, appconfig.GetConfig().TunName)
					cmd.refreshDnsHijackFor(st.Profile)
				}
			}
			rProfiles, _ := cmd.DB.ListRoutingProfileInfos(gid, grp.ActiveRoutingProfileId)
			groupWithProfiles, _ := cmd.DB.GetGroupDataAndProfiles(gid)
			cmd.send("subscription-updated", structs.SubscriptionUpdated{
				GroupId:         gid,
				Group:           grp,
				Profiles:        groupWithProfiles.Profiles,
				RoutingProfiles: rProfiles,
				Auto:            background,
			})
		}
		happRoutingMutex.Unlock()
	}
}
