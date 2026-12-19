package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// PluginConfig defines SubscribeCal persistent settings stored in PluginConfig:SubscribeCal.
// Secrets (github_token, tmdb_api_key) are NEVER stored here; they live in isolated KV keys.
type PluginConfig struct {
	Enabled             bool   `json:"enabled"`
	Cron                string `json:"cron"`
	CalcTime            bool   `json:"calc_time"`
	CalName             string `json:"calname"`
	TZ                  string `json:"tz"`
	IntervalMinutes     int    `json:"interval_minutes"`
	DashboardSize       int    `json:"dashboard_size"`
	SidebarNav          bool   `json:"sidebar_nav"`
	GistEnabled         bool   `json:"gist_enabled"`
	GitHubAuthMode      string `json:"github_auth_mode"`
	GitHubUser          string `json:"github_user"`
	GitHubOAuthClientID string `json:"github_oauth_client_id"`
	GistID              string `json:"gist_id"`
	GistFilename        string `json:"gist_filename"`
	GistProxy           string `json:"gist_proxy"`
	GistPublic          bool   `json:"gist_public"`
}

func defaultConfig() PluginConfig {
	return PluginConfig{
		Enabled:         false,
		Cron:            "",
		CalcTime:        false,
		CalName:         DefaultCalName,
		TZ:              DefaultTZ,
		IntervalMinutes: 15,
		DashboardSize:   6,
		SidebarNav:      true,
		GistEnabled:     false,
		GitHubAuthMode:  "oauth",
		GistFilename:    "calendar.ics",
		GistProxy:       "",
		GistPublic:      false,
	}
}

// RefreshSummary reports outcomes of the last calendar refresh run.
type RefreshSummary struct {
	Running         bool   `json:"running"`
	LastRefreshAt   string `json:"last_refresh_at"`
	LastError       string `json:"last_error"`
	SubCount        int    `json:"sub_count"`
	EventCount      int    `json:"event_count"`
	SkippedWash     int    `json:"skipped_wash"`
	MissingDateSubs int    `json:"missing_date_subs"`
	TMDBKeyMissing  int    `json:"tmdb_key_missing"`
}

// SubscribeCalPlugin implements MoviePilot-Neo-Go Plugin API v1.
type SubscribeCalPlugin struct {
	mu          sync.RWMutex
	updateMu    sync.Mutex
	gistMu      sync.Mutex
	host        *pluginsdk.HostClient
	cfg         PluginConfig
	githubToken string
	githubUser  string
	tmdbAPIKey  string
	oauthSessions map[string]*oauthSession
	refresh     RefreshSummary

	// Overridable for unit tests
	httpClient      *http.Client
	ghEndpoints     githubEndpoints
	bangumiAPIBase  string
	tmdbAPIBase     string
	useHostNetFetch bool

	bgCtx    context.Context
	bgCancel context.CancelFunc
	wg       sync.WaitGroup
}

// NewPlugin creates a new SubscribeCalPlugin with safe defaults.
func NewPlugin() *SubscribeCalPlugin {
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &SubscribeCalPlugin{
		cfg:             defaultConfig(),
		oauthSessions:   make(map[string]*oauthSession),
		httpClient:      &http.Client{Timeout: 20 * time.Second},
		ghEndpoints:     defaultGitHubEndpoints(),
		bangumiAPIBase:  defaultBangumiAPIBase,
		tmdbAPIBase:     defaultTMDBAPIBase,
		useHostNetFetch: true,
		bgCtx:           bgCtx,
		bgCancel:        bgCancel,
	}
}

func (p *SubscribeCalPlugin) logJSON(level, msg string, fields map[string]any) {
	entry := map[string]any{"level": level, "msg": msg}
	if len(fields) > 0 {
		entry["fields"] = fields
	}
	if b, err := json.Marshal(entry); err == nil {
		fmt.Fprintln(os.Stderr, string(b))
	}
}

func (p *SubscribeCalPlugin) Manifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{
		APIVersion:       1,
		Runtime:          pluginsdk.RuntimeBinary,
		ID:               "SubscribeCal",
		StorageNamespace: "SubscribeCal",
		Name:             "订阅日历",
		Version:          "2.4.0",
		MinCoreVersion:   "1.0.0",
		Description:      "对齐官方「播出日历」视觉与交互（7 天滚动条、2:3 海报卡片、集号合并与缺集微标、直达详情/搜索），同时保留月历视图、RFC 5545 iCal 导出与 GitHub Gist 同步。",
		Author:           "dibin666",
		AuthorURL:        "https://github.com/dibin666/MoviePilot-Neo-Plugins",
		Icon:             "icon.png",
		Order:            42,
		AuthLevel:        1,
		Binary:           "subscribecal",
		Permissions: []string{
			pluginsdk.PermKVRead,
			pluginsdk.PermKVWrite,
			pluginsdk.PermConfigRead,
			pluginsdk.PermConfigWrite,
			pluginsdk.PermSubscribeRead,
			pluginsdk.PermMetadataRead,
			pluginsdk.PermUIESM,
		},
		HTTPProxy: pluginsdk.HTTPProxySpec{
			Enabled:        true,
			MaxBodyMB:      16,
			MaxConcurrency: 8,
		},
		Resources: pluginsdk.ResourcesSpec{MaxMemoryMB: 128},
		CronJobs: []pluginsdk.CronJobSpec{
			{
				ID:          "SubscribeCal",
				Name:        "订阅日历定时刷新",
				Expr:        cronFieldsDesc,
				Action:      "/refresh",
				Description: "定时全量刷新订阅播出日期并按需同步到 GitHub Gist",
			},
		},
		SidebarNav: []pluginsdk.SidebarNavItem{
			{
				NavKey:     "main",
				Title:      "订阅日历",
				Icon:       "calendar",
				Section:    "automation",
				Permission: "manage",
				Order:      42,
			},
		},
		UI: pluginsdk.UISpec{
			Mode:          pluginsdk.RenderModeHybrid,
			IframeEntry:   "ui/panel.html",
			MountProtocol: pluginsdk.MountProtocolIframe,
		},
	}
}

func (p *SubscribeCalPlugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.mu.Lock()
	p.host = host
	p.mu.Unlock()

	p.loadSecretsFromKV(ctx)
	needsConfigSave := p.applyConfigMap(ctx, req.Config)
	if needsConfigSave {
		p.persistConfig(ctx)
	}

	p.mu.RLock()
	enabled := p.cfg.Enabled
	nav, crons := p.runtimeMetaLocked()
	gistEnabled := p.cfg.GistEnabled
	hasToken := p.githubToken != ""
	gistID := p.cfg.GistID
	p.mu.RUnlock()

	// First-time Gist initialization if enabled with token and missing gist ID.
	if enabled && gistEnabled && hasToken && gistID == "" {
		p.scheduleGistSync(true)
	}

	return &pluginsdk.InitResponse{
		OK:         true,
		Enabled:    enabled,
		SidebarNav: nav,
		CronJobs:   crons,
	}, nil
}

func (p *SubscribeCalPlugin) RuntimeStatus(_ context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	nav, crons := p.runtimeMetaLocked()
	return p.cfg.Enabled, nav, crons
}

func (p *SubscribeCalPlugin) runtimeMetaLocked() ([]pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	var nav []pluginsdk.SidebarNavItem
	var crons []pluginsdk.CronJobSpec
	if p.cfg.Enabled && p.cfg.SidebarNav {
		nav = []pluginsdk.SidebarNavItem{{
			NavKey:     "main",
			Title:      "订阅日历",
			Icon:       "calendar",
			Section:    "automation",
			Permission: "manage",
			Order:      42,
		}}
	}
	if p.cfg.Enabled {
		expr := cronFieldsDesc
		if ValidateCron5(p.cfg.Cron) {
			expr = strings.TrimSpace(p.cfg.Cron)
		}
		crons = []pluginsdk.CronJobSpec{{
			ID:          "SubscribeCal",
			Name:        "订阅日历定时刷新",
			Expr:        expr,
			Action:      "/refresh",
			Description: "定时全量刷新订阅播出日期并按需同步到 GitHub Gist",
		}}
	}
	return nav, crons
}

func (p *SubscribeCalPlugin) Stop(_ context.Context) error {
	p.bgCancel()
	done := make(chan struct{})
	go func() {
		p.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(700 * time.Millisecond):
	}
	return nil
}

func (p *SubscribeCalPlugin) OnCron(ctx context.Context, jobID string) error {
	if jobID != "" && jobID != "SubscribeCal" {
		return nil
	}
	p.mu.RLock()
	enabled := p.cfg.Enabled
	p.mu.RUnlock()
	if !enabled {
		return nil
	}
	p.fullUpdate(ctx, true)
	return nil
}

// ---------------- Storage & Config Helpers ----------------

func (p *SubscribeCalPlugin) loadSecretsFromKV(ctx context.Context) {
	if p.host == nil {
		return
	}
	var auth GitHubAuth
	if found, err := p.host.KVGet(ctx, GistAuthDataKey, &auth); err == nil && found && strings.TrimSpace(auth.Token) != "" {
		p.mu.Lock()
		p.githubToken = strings.TrimSpace(auth.Token)
		if auth.User != "" {
			p.githubUser = strings.TrimSpace(auth.User)
		}
		p.mu.Unlock()
	}
	var tmdb map[string]string
	if found, err := p.host.KVGet(ctx, TMDBAuthDataKey, &tmdb); err == nil && found {
		if key := strings.TrimSpace(tmdb["api_key"]); key != "" {
			p.mu.Lock()
			p.tmdbAPIKey = key
			p.mu.Unlock()
		}
	}
}

func (p *SubscribeCalPlugin) saveGitHubAuth(ctx context.Context, auth GitHubAuth) {
	if p.host == nil {
		return
	}
	clean := strings.TrimSpace(auth.Token)
	if clean == "" {
		_ = p.host.KVDelete(ctx, GistAuthDataKey)
		return
	}
	auth.Token = clean
	auth.User = strings.TrimSpace(auth.User)
	_ = p.host.KVSet(ctx, GistAuthDataKey, auth)
}

func (p *SubscribeCalPlugin) saveTMDBKey(ctx context.Context, key string) {
	if p.host == nil {
		return
	}
	clean := strings.TrimSpace(key)
	if clean == "" {
		_ = p.host.KVDelete(ctx, TMDBAuthDataKey)
		return
	}
	_ = p.host.KVSet(ctx, TMDBAuthDataKey, map[string]string{"api_key": clean})
}

func (p *SubscribeCalPlugin) loadGistMeta(ctx context.Context) GistMeta {
	if p.host == nil {
		return GistMeta{}
	}
	var meta GistMeta
	_, _ = p.host.KVGet(ctx, GistMetaDataKey, &meta)
	return meta
}

func (p *SubscribeCalPlugin) saveGistMeta(ctx context.Context, meta GistMeta) {
	if p.host == nil {
		return
	}
	_ = p.host.KVSet(ctx, GistMetaDataKey, meta)
}

func (p *SubscribeCalPlugin) loadKeys(ctx context.Context) []string {
	if p.host == nil {
		return nil
	}
	var keys []string
	_, _ = p.host.KVGet(ctx, SubKeysDataKey, &keys)
	return keys
}

func (p *SubscribeCalPlugin) saveKeys(ctx context.Context, keys []string) {
	if p.host == nil {
		return
	}
	if keys == nil {
		keys = []string{}
	}
	_ = p.host.KVSet(ctx, SubKeysDataKey, keys)
}

func (p *SubscribeCalPlugin) loadSubEvents(ctx context.Context, key string) map[string]CalendarEvent {
	if p.host == nil {
		return map[string]CalendarEvent{}
	}
	var evs map[string]CalendarEvent
	if found, err := p.host.KVGet(ctx, key, &evs); err == nil && found && evs != nil {
		return evs
	}
	return map[string]CalendarEvent{}
}

func (p *SubscribeCalPlugin) saveSubEvents(ctx context.Context, key string, evs map[string]CalendarEvent) {
	if p.host == nil {
		return
	}
	_ = p.host.KVSet(ctx, key, evs)
}

func (p *SubscribeCalPlugin) deleteSubEvents(ctx context.Context, key string) {
	if p.host == nil {
		return
	}
	_ = p.host.KVDelete(ctx, key)
}

func (p *SubscribeCalPlugin) applyConfigMap(ctx context.Context, raw map[string]any) bool {
	if raw == nil {
		return false
	}
	p.mu.Lock()
	cfg := p.cfg
	if v, ok := asBool(raw, "enabled"); ok {
		cfg.Enabled = v
	}
	if v, ok := asString(raw, "cron"); ok {
		cfg.Cron = strings.TrimSpace(v)
	}
	if v, ok := asBool(raw, "calc_time"); ok {
		cfg.CalcTime = v
	}
	if v, ok := asString(raw, "calname"); ok {
		if strings.TrimSpace(v) != "" {
			cfg.CalName = strings.TrimSpace(v)
		} else {
			cfg.CalName = DefaultCalName
		}
	}
	if v, ok := asString(raw, "tz"); ok && strings.TrimSpace(v) != "" {
		cfg.TZ = strings.TrimSpace(v)
	}
	if v, ok := asInt(raw, "interval_minutes"); ok {
		cfg.IntervalMinutes = clampInt(v, 0, 1440)
	}
	if v, ok := asInt(raw, "dashboard_size"); ok {
		cfg.DashboardSize = clampInt(v, 1, 12)
	}
	if v, ok := asBool(raw, "sidebar_nav"); ok {
		cfg.SidebarNav = v
	}
	if v, ok := asBool(raw, "gist_enabled"); ok {
		cfg.GistEnabled = v
	}
	if v, ok := asString(raw, "github_auth_mode"); ok {
		m := strings.ToLower(strings.TrimSpace(v))
		if m == "oauth" || m == "token" {
			cfg.GitHubAuthMode = m
		}
	}
	if v, ok := asString(raw, "github_user"); ok {
		cfg.GitHubUser = strings.TrimSpace(v)
		if cfg.GitHubUser != "" {
			p.githubUser = cfg.GitHubUser
		}
	}
	if v, ok := asString(raw, "github_oauth_client_id"); ok {
		cfg.GitHubOAuthClientID = strings.TrimSpace(v)
	}
	if v, ok := asString(raw, "gist_id"); ok {
		cfg.GistID = strings.TrimSpace(v)
	}
	if v, ok := asString(raw, "gist_filename"); ok {
		cfg.GistFilename = NormalizeGistFilename(v)
	}
	if v, ok := asString(raw, "gist_proxy"); ok {
		cfg.GistProxy = NormalizeProxyPrefix(v)
	}
	if v, ok := asBool(raw, "gist_public"); ok {
		cfg.GistPublic = v
	}
	if cfg.CalName == "" {
		cfg.CalName = DefaultCalName
	}
	if cfg.TZ == "" {
		cfg.TZ = DefaultTZ
	}
	if cfg.GistFilename == "" {
		cfg.GistFilename = "calendar.ics"
	}
	p.cfg = cfg

	dirtySecretsInConfig := false
	var ghAuthUpdate *GitHubAuth
	if tokRaw, exists := raw["github_token"]; exists {
		dirtySecretsInConfig = true
		tok := strings.TrimSpace(fmt.Sprint(tokRaw))
		if tokRaw == nil {
			tok = ""
		}
		switch {
		case tok == TokenKeepSentinel:
			// keep existing secret untouched
		case tok != "":
			if p.githubToken != "" && tok != p.githubToken {
				p.githubUser = ""
				p.cfg.GitHubUser = ""
			}
			p.githubToken = tok
			ghAuthUpdate = &GitHubAuth{Token: tok, User: p.githubUser, Mode: p.cfg.GitHubAuthMode}
		default:
			p.githubToken = ""
			p.githubUser = ""
			p.cfg.GitHubUser = ""
			ghAuthUpdate = &GitHubAuth{}
		}
	}

	var tmdbUpdate *string
	if keyRaw, exists := raw["tmdb_api_key"]; exists {
		dirtySecretsInConfig = true
		k := strings.TrimSpace(fmt.Sprint(keyRaw))
		if keyRaw == nil {
			k = ""
		}
		switch {
		case k == TokenKeepSentinel:
		default:
			p.tmdbAPIKey = k
			kCopy := k
			tmdbUpdate = &kCopy
		}
	}
	p.mu.Unlock()

	if ghAuthUpdate != nil {
		p.saveGitHubAuth(ctx, *ghAuthUpdate)
	}
	if tmdbUpdate != nil {
		p.saveTMDBKey(ctx, *tmdbUpdate)
	}
	return dirtySecretsInConfig
}

func (p *SubscribeCalPlugin) configMapLocked() map[string]any {
	return map[string]any{
		"enabled":                p.cfg.Enabled,
		"cron":                   p.cfg.Cron,
		"calc_time":              p.cfg.CalcTime,
		"calname":                p.cfg.CalName,
		"tz":                     p.cfg.TZ,
		"interval_minutes":       p.cfg.IntervalMinutes,
		"dashboard_size":         p.cfg.DashboardSize,
		"sidebar_nav":            p.cfg.SidebarNav,
		"gist_enabled":           p.cfg.GistEnabled,
		"github_auth_mode":       p.cfg.GitHubAuthMode,
		"github_user":            p.githubUser,
		"github_oauth_client_id": p.cfg.GitHubOAuthClientID,
		"gist_id":                p.cfg.GistID,
		"gist_filename":          p.cfg.GistFilename,
		"gist_proxy":             p.cfg.GistProxy,
		"gist_public":            p.cfg.GistPublic,
	}
}

func (p *SubscribeCalPlugin) maskedConfigLocked() map[string]any {
	m := p.configMapLocked()
	if p.githubToken != "" {
		m["github_token"] = TokenKeepSentinel
		m["has_github_token"] = true
	} else {
		m["github_token"] = ""
		m["has_github_token"] = false
	}
	if p.tmdbAPIKey != "" {
		m["tmdb_api_key"] = TokenKeepSentinel
		m["has_tmdb_api_key"] = true
	} else {
		m["tmdb_api_key"] = ""
		m["has_tmdb_api_key"] = false
	}
	return m
}

func (p *SubscribeCalPlugin) persistConfig(ctx context.Context) {
	if p.host == nil {
		return
	}
	p.mu.RLock()
	m := p.configMapLocked()
	p.mu.RUnlock()
	if err := p.host.ConfigSave(ctx, m); err != nil {
		p.logJSON("WARN", "failed to persist SubscribeCal config", map[string]any{"error": err.Error()})
	}
}

// ---------------- Calendar Generation & Query ----------------

func IsCalendarSubscribe(sub pluginsdk.SubscribeItem) bool {
	return sub.ID > 0 && !sub.BestVersion
}

func (p *SubscribeCalPlugin) scheduleGistSync(force bool) {
	p.mu.RLock()
	should := p.cfg.Enabled && p.cfg.GistEnabled && p.githubToken != ""
	p.mu.RUnlock()
	if !should {
		return
	}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		ctx, cancel := context.WithTimeout(p.bgCtx, 45*time.Second)
		defer cancel()
		p.syncToGist(ctx, force, nil)
	}()
}

func (p *SubscribeCalPlugin) fullUpdate(ctx context.Context, syncGist bool) RefreshSummary {
	if !p.updateMu.TryLock() {
		p.mu.RLock()
		defer p.mu.RUnlock()
		return p.refresh
	}
	defer p.updateMu.Unlock()

	p.mu.Lock()
	p.refresh.Running = true
	p.refresh.LastError = ""
	cfg := p.cfg
	p.mu.Unlock()

	loc := LoadLocation(cfg.TZ)
	summary := RefreshSummary{Running: true}

	if p.host == nil {
		summary.Running = false
		summary.LastError = "宿主能力桥未连接"
		p.mu.Lock()
		p.refresh = summary
		p.mu.Unlock()
		return summary
	}

	subs, err := p.host.ListSubscribes(ctx, "")
	if err != nil {
		summary.Running = false
		summary.LastError = "获取订阅列表失败：" + err.Error()
		p.mu.Lock()
		p.refresh = summary
		p.mu.Unlock()
		return summary
	}

	oldKeys := p.loadKeys(ctx)
	newKeys := make([]string, 0, len(subs))
	seen := make(map[string]struct{})
	totalEvents := 0

	for _, sub := range subs {
		if !IsCalendarSubscribe(sub) {
			summary.SkippedWash++
			continue
		}
		key := BuildSubKey(sub.ID, sub.TMDBID, sub.BangumiID, sub.Year, sub.Season)
		infos, source := p.fetchSubCalendarInfo(ctx, sub)
		if len(infos) == 0 {
			if source == "host_tmdb_no_date" || source == "tmdb_missing_key" {
				summary.TMDBKeyMissing++
			}
			// Keep old events if network temporarily failed
			existing := p.loadSubEvents(ctx, key)
			if len(existing) > 0 {
				if _, dup := seen[key]; !dup {
					seen[key] = struct{}{}
					newKeys = append(newKeys, key)
					totalEvents += len(existing)
				}
			} else {
				summary.MissingDateSubs++
			}
			continue
		}

		evs := p.buildSubEvents(ctx, sub, key, infos, source, loc)
		if len(evs) == 0 {
			p.deleteSubEvents(ctx, key)
			summary.MissingDateSubs++
			continue
		}
		p.saveSubEvents(ctx, key, evs)
		if _, dup := seen[key]; !dup {
			seen[key] = struct{}{}
			newKeys = append(newKeys, key)
			totalEvents += len(evs)
		}
	}

	// Remove stale keys
	for _, oldKey := range oldKeys {
		if _, ok := seen[oldKey]; !ok {
			p.deleteSubEvents(ctx, oldKey)
		}
	}
	p.saveKeys(ctx, newKeys)

	summary.Running = false
	summary.LastRefreshAt = time.Now().In(loc).Format("2006-01-02 15:04:05")
	summary.SubCount = len(newKeys)
	summary.EventCount = totalEvents

	p.mu.Lock()
	p.refresh = summary
	p.mu.Unlock()

	if syncGist {
		p.scheduleGistSync(false)
	}
	return summary
}

func (p *SubscribeCalPlugin) buildSubEvents(ctx context.Context, sub pluginsdk.SubscribeItem, key string, infos []CalendarInfo, source string, loc *time.Location) map[string]CalendarEvent {
	oldEvents := p.loadSubEvents(ctx, key)
	isTV := isTVType(sub.Type)
	titleYear := sub.Name
	if strings.TrimSpace(sub.Year) != "" {
		titleYear = fmt.Sprintf("%s (%s)", sub.Name, sub.Year)
	}
	totalEps := len(infos)
	nowUTC := time.Now().UTC().Format(ICSDateTimeFormat)
	out := make(map[string]CalendarEvent, len(infos))

	for _, info := range infos {
		if _, ok := ParseDate(info.AirDate); !ok {
			continue
		}
		airDate := info.AirDate[:10]
		eventID := info.ID
		if eventID == "" {
			sVal, eVal := 0, 0
			if info.SeasonNumber != nil {
				sVal = *info.SeasonNumber
			}
			if info.EpisodeNumber != nil {
				eVal = *info.EpisodeNumber
			}
			eventID = fmt.Sprintf("%d-%d", sVal, eVal)
		}

		ev := oldEvents[eventID]
		if ev.UID == "" {
			ev.UID = fmt.Sprintf("subcal-%s-%s", strings.Trim(key, "_"), eventID)
			ev.Created = nowUTC
		}
		// Neo-Go API v1 lacks /host/v1/downloadhistory, so events are emitted as all-day VALUE=DATE.
		ev.AllDay = true
		ev.AirDate = airDate
		ev.DTStart = UTCAirDate(airDate, 0, loc)
		ev.DTEnd = UTCAirDate(airDate, 1439, loc)
		if isTV && info.EpisodeNumber != nil {
			ev.Summary = fmt.Sprintf("[%d/%d]%s", *info.EpisodeNumber, totalEps, titleYear)
			ev.EpisodeName = info.Name
			ev.Season = info.SeasonNumber
			ev.Episode = info.EpisodeNumber
			te := totalEps
			ev.TotalEpisodes = &te
		} else {
			ev.Summary = titleYear
			ev.EpisodeName = ""
			ev.Season = nil
			ev.Episode = nil
			ev.TotalEpisodes = nil
		}
		ev.Description = BuildDescription(isTV, info.SeasonNumber, info.EpisodeNumber, info.Name, info.Overview)
		ev.Status = "CONFIRMED"
		ev.Transp = "TRANSPARENT"
		ev.LastModified = nowUTC
		ev.Source = source
		out[eventID] = ev
	}
	return out
}

func (p *SubscribeCalPlugin) collectStoredEvents(ctx context.Context) map[string]CalendarEvent {
	keys := p.loadKeys(ctx)
	out := make(map[string]CalendarEvent)
	for _, k := range keys {
		for evID, ev := range p.loadSubEvents(ctx, k) {
			out[k+evID] = ev
		}
	}
	return out
}

func (p *SubscribeCalPlugin) collectItemsInRange(ctx context.Context, startDate, endDate time.Time) []TimeLineItem {
	p.mu.RLock()
	loc := LoadLocation(p.cfg.TZ)
	p.mu.RUnlock()

	if p.host == nil {
		return []TimeLineItem{}
	}
	subs, err := p.host.ListSubscribes(ctx, "")
	if err != nil {
		return []TimeLineItem{}
	}
	items := make([]TimeLineItem, 0)
	seenKeys := make(map[string]struct{})
	for _, sub := range subs {
		if !IsCalendarSubscribe(sub) {
			continue
		}
		key := BuildSubKey(sub.ID, sub.TMDBID, sub.BangumiID, sub.Year, sub.Season)
		if _, dup := seenKeys[key]; dup {
			continue
		}
		seenKeys[key] = struct{}{}
		evs := p.loadSubEvents(ctx, key)
		for _, ev := range evs {
			ld, ok := ev.LocalDate(loc)
			if !ok || ld.Before(startDate) || ld.After(endDate) {
				continue
			}
			totalEps := ev.TotalEpisodes
			if totalEps == nil {
				totalEps = sub.TotalEpisode
			}
			items = append(items, TimeLineItem{
				ID:            sub.ID,
				Date:          ld.Format("2006-01-02"),
				DTStart:       ev.DTStart,
				DTEnd:         ev.DTEnd,
				AllDay:        ev.AllDay,
				Summary:       ev.Summary,
				Name:          sub.Name,
				EpisodeName:   ev.EpisodeName,
				Description:   ev.Description,
				UID:           ev.UID,
				Year:          sub.Year,
				Type:          sub.Type,
				Season:        ev.Season,
				Episode:       ev.Episode,
				TotalEpisodes: totalEps,
				LackEpisode:   sub.LackEpisode,
				Poster:        sub.Poster,
				Vote:          sub.Vote,
				State:         sub.State,
				TMDBID:        sub.TMDBID,
				DoubanID:      sub.DoubanID,
				BangumiID:     sub.BangumiID,
				Source:        ev.Source,
			})
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Date != items[j].Date {
			return items[i].Date < items[j].Date
		}
		if items[i].DTStart != items[j].DTStart {
			return items[i].DTStart < items[j].DTStart
		}
		if items[i].ID != items[j].ID {
			return items[i].ID < items[j].ID
		}
		ei, ej := 0, 0
		if items[i].Episode != nil {
			ei = *items[i].Episode
		}
		if items[j].Episode != nil {
			ej = *items[j].Episode
		}
		return ei < ej
	})
	return items
}

// ---------------- Action & Proxy HTTP Routing ----------------

func (p *SubscribeCalPlugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	if req == nil {
		return pluginsdk.Fail("无效请求")
	}
	switch req.Action {
	case "/refresh":
		summary := p.fullUpdate(ctx, true)
		return pluginsdk.OK(summary, "日历刷新完成")
	case "/status":
		return pluginsdk.OK(p.statusPayload(ctx))
	default:
		return &pluginsdk.ActionResponse{StatusCode: http.StatusNotFound, ContentType: "application/json; charset=utf-8", Body: []byte(`{"success":false,"message":"unknown action"}`)}
	}
}

func (p *SubscribeCalPlugin) statusPayload(ctx context.Context) map[string]any {
	meta := p.loadGistMeta(ctx)
	gist := p.buildGistStatus(meta)
	p.mu.RLock()
	cfgMasked := p.maskedConfigLocked()
	refresh := p.refresh
	hasTMDBKey := p.tmdbAPIKey != ""
	p.mu.RUnlock()

	return map[string]any{
		"enabled":      cfgMasked["enabled"],
		"config":       cfgMasked,
		"refresh":      refresh,
		"gist":         gist,
		"has_tmdb_key": hasTMDBKey,
		"capabilities": map[string]any{
			"episode_dates_via_host_tmdb": false,
			"download_history_calc_time":  false,
			"anonymous_ical_proxy":        false,
			"subscribe_events":            false,
			"note": "Neo-Go /host/v1/metadata/tmdb 暂不包含单集播出日期，TMDB 剧集需在设置中填写可选 TMDB API Key（Bangumi 订阅免 Key）；外部长期 iCal 订阅请使用 GitHub Gist 同步链接。",
		},
	}
}

func (p *SubscribeCalPlugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	path := r.URL.Path

	switch {
	case path == "/status" && r.Method == http.MethodGet:
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Data: p.statusPayload(ctx)})

	case path == "/config" && r.Method == http.MethodGet:
		p.mu.RLock()
		cfg := p.maskedConfigLocked()
		p.mu.RUnlock()
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Data: cfg})

	case (path == "/config" && (r.Method == http.MethodPut || r.Method == http.MethodPost)):
		var body map[string]any
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
			writeJSONResp(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: "配置 JSON 格式无效"})
			return
		}
		p.applyConfigMap(ctx, body)
		p.persistConfig(ctx)
		p.mu.RLock()
		cfg := p.maskedConfigLocked()
		p.mu.RUnlock()
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Message: "配置已保存", Data: cfg})

	case path == "/grouped_events" && r.Method == http.MethodGet:
		before := clampInt(atoiDefault(r.URL.Query().Get("before_days"), 3), 0, 366)
		after := clampInt(atoiDefault(r.URL.Query().Get("after_days"), 14), 0, 366)
		p.mu.RLock()
		loc := LoadLocation(p.cfg.TZ)
		p.mu.RUnlock()
		now := time.Now().In(loc)
		today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		items := p.collectItemsInRange(ctx, today.AddDate(0, 0, -before), today.AddDate(0, 0, after))
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Data: items})

	case path == "/events" && r.Method == http.MethodGet:
		start, ok1 := ParseDate(r.URL.Query().Get("start"))
		end, ok2 := ParseDate(r.URL.Query().Get("end"))
		if !ok1 || !ok2 {
			writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Data: []TimeLineItem{}})
			return
		}
		if end.Before(start) {
			start, end = end, start
		}
		maxEnd := start.AddDate(0, 0, 62)
		if end.After(maxEnd) {
			end = maxEnd
		}
		items := p.collectItemsInRange(ctx, start, end)
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Data: items})

	case path == "/refresh" && r.Method == http.MethodPost:
		syncMode := r.URL.Query().Get("sync") == "1"
		if syncMode {
			s := p.fullUpdate(ctx, true)
			writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Message: fmt.Sprintf("刷新完成：共 %d 个订阅、%d 条日程", s.SubCount, s.EventCount), Data: s})
			return
		}
		p.mu.RLock()
		running := p.refresh.Running
		p.mu.RUnlock()
		if running {
			writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Message: "日历数据正在刷新中"})
			return
		}
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			bg, cancel := context.WithTimeout(p.bgCtx, 2*time.Minute)
			defer cancel()
			p.fullUpdate(bg, true)
		}()
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Message: "已开始刷新日历数据"})

	case (path == "/download/calendar.ics" || path == "/subscribe") && r.Method == http.MethodGet:
		events := p.collectStoredEvents(ctx)
		p.mu.RLock()
		calName, tz := p.cfg.CalName, p.cfg.TZ
		p.mu.RUnlock()
		content := GenerateICS(events, calName, tz)
		w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
		if path == "/download/calendar.ics" {
			w.Header().Set("Content-Disposition", `attachment; filename="calendar.ics"`)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, content)

	case path == "/gist/status" && r.Method == http.MethodGet:
		meta := p.loadGistMeta(ctx)
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Data: p.buildGistStatus(meta)})

	case path == "/gist/sync" && r.Method == http.MethodPost:
		var body map[string]any
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
		ok, msg, data := p.syncToGist(ctx, true, body)
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: ok, Message: msg, Data: data})

	case path == "/github/token/verify" && r.Method == http.MethodPost:
		var body struct {
			Token string `json:"token"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
		tok := strings.TrimSpace(body.Token)
		if tok == "" || tok == TokenKeepSentinel {
			p.mu.RLock()
			tok = p.githubToken
			p.mu.RUnlock()
		}
		ok, msg, info := p.verifyGitHubToken(ctx, tok)
		if ok && info.Login != "" {
			p.mu.Lock()
			p.githubToken = tok
			p.githubUser = info.Login
			p.cfg.GitHubUser = info.Login
			p.cfg.GitHubAuthMode = "token"
			p.mu.Unlock()
			p.saveGitHubAuth(ctx, GitHubAuth{Token: tok, User: info.Login, Mode: "token"})
			p.persistConfig(ctx)
		}
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: ok, Message: msg, Data: info})

	case path == "/github/oauth/start" && r.Method == http.MethodPost:
		p.handleOAuthStart(w, r)

	case path == "/github/oauth/poll" && r.Method == http.MethodPost:
		p.handleOAuthPoll(w, r)

	case path == "/github/oauth/logout" && r.Method == http.MethodPost:
		p.mu.Lock()
		p.githubToken = ""
		p.githubUser = ""
		p.cfg.GitHubUser = ""
		p.mu.Unlock()
		p.saveGitHubAuth(ctx, GitHubAuth{})
		p.persistConfig(ctx)
		meta := p.loadGistMeta(ctx)
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Message: "已解除 GitHub 授权", Data: p.buildGistStatus(meta)})

	default:
		writeJSONResp(w, http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "未找到代理端点: " + path})
	}
}

func (p *SubscribeCalPlugin) handleOAuthStart(w http.ResponseWriter, r *http.Request) {
	p.pruneOAuthSessions()
	var body struct {
		ClientID string `json:"client_id"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
	p.mu.RLock()
	customCID := p.cfg.GitHubOAuthClientID
	p.mu.RUnlock()
	clientID := strings.TrimSpace(body.ClientID)
	if clientID == "" {
		clientID = customCID
	}
	if clientID == "" {
		clientID = defaultGitHubOAuthClientID
	}

	status, raw, _, err := p.githubRequest(r.Context(), http.MethodPost,
		p.ghEndpoints.DeviceCodeURL, "", map[string]string{
			"client_id": clientID,
			"scope":     "gist",
		}, map[string]string{"Accept": "application/json"})
	var resp map[string]any
	_ = json.Unmarshal(raw, &resp)
	devCode, _ := resp["device_code"].(string)
	if err != nil || status != http.StatusOK || devCode == "" {
		detail := "无法连接 GitHub，请检查网络或代理"
		if err == nil {
			if m, ok := resp["error_description"].(string); ok && m != "" {
				detail = m
			} else if m, ok := resp["error"].(string); ok && m != "" {
				detail = m
			} else {
				detail = fmt.Sprintf("HTTP %d", status)
			}
		}
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: false, Message: "发起 GitHub OAuth 授权失败：" + detail})
		return
	}

	expiresIn := intFromAny(resp["expires_in"], 900)
	interval := intFromAny(resp["interval"], 5)
	if interval < 5 {
		interval = 5
	}
	sessionID := randomHex(16)
	p.mu.Lock()
	p.oauthSessions[sessionID] = &oauthSession{
		DeviceCode: devCode,
		ClientID:   clientID,
		Interval:   interval,
		ExpiresAt:  time.Now().Add(time.Duration(expiresIn) * time.Second),
	}
	p.mu.Unlock()

	verifyURI, _ := resp["verification_uri"].(string)
	if verifyURI == "" {
		verifyURI = "https://github.com/login/device"
	}
	writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{
		Success: true,
		Message: "请在 GitHub 输入授权码完成确认",
		Data: map[string]any{
			"session_id":       sessionID,
			"user_code":        resp["user_code"],
			"verification_uri": verifyURI,
			"expires_in":       expiresIn,
			"interval":         interval,
		},
	})
}

func (p *SubscribeCalPlugin) handleOAuthPoll(w http.ResponseWriter, r *http.Request) {
	p.pruneOAuthSessions()
	var body map[string]any
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
	sid, _ := body["session_id"].(string)
	sid = strings.TrimSpace(sid)

	p.mu.RLock()
	sess, ok := p.oauthSessions[sid]
	p.mu.RUnlock()
	if !ok || sess == nil {
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{
			Success: false,
			Message: "授权会话已过期，请重新发起授权",
			Data:    map[string]any{"status": "expired_token"},
		})
		return
	}

	status, raw, _, err := p.githubRequest(r.Context(), http.MethodPost,
		p.ghEndpoints.OAuthTokenURL, "", map[string]string{
			"client_id":   sess.ClientID,
			"device_code": sess.DeviceCode,
			"grant_type":  "urn:ietf:params:oauth:grant-type:device_code",
		}, map[string]string{"Accept": "application/json"})
	var data map[string]any
	if err != nil || status == 0 || json.Unmarshal(raw, &data) != nil {
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Message: "等待网络响应", Data: map[string]any{"status": "pending"}})
		return
	}
	if errStr, _ := data["error"].(string); errStr != "" {
		switch errStr {
		case "authorization_pending":
			writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Message: "等待用户在 GitHub 确认授权", Data: map[string]any{"status": "pending", "interval": sess.Interval}})
			return
		case "slow_down":
			p.mu.Lock()
			if s2, exists := p.oauthSessions[sid]; exists {
				s2.Interval = intFromAny(data["interval"], s2.Interval+5)
				sess.Interval = s2.Interval
			}
			p.mu.Unlock()
			writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Message: "降低轮询频率", Data: map[string]any{"status": "slow_down", "interval": sess.Interval}})
			return
		default:
			p.mu.Lock()
			delete(p.oauthSessions, sid)
			p.mu.Unlock()
			msgMap := map[string]string{
				"expired_token":         "设备码已过期，请重新发起授权",
				"access_denied":         "已取消 GitHub 授权",
				"incorrect_device_code": "设备码无效，请重新发起授权",
			}
			msg := msgMap[errStr]
			if msg == "" {
				msg, _ = data["error_description"].(string)
			}
			if msg == "" {
				msg = "授权失败：" + errStr
			}
			writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: false, Message: msg, Data: map[string]any{"status": errStr}})
			return
		}
	}

	accessTok, _ := data["access_token"].(string)
	accessTok = strings.TrimSpace(accessTok)
	if accessTok == "" {
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Message: "等待授权完成", Data: map[string]any{"status": "pending"}})
		return
	}

	p.mu.Lock()
	delete(p.oauthSessions, sid)
	p.mu.Unlock()

	vok, vmsg, uinfo := p.verifyGitHubToken(r.Context(), accessTok)
	login := ""
	if vok {
		login = uinfo.Login
	}
	p.mu.Lock()
	p.githubToken = accessTok
	p.githubUser = login
	p.cfg.GitHubUser = login
	p.cfg.GitHubAuthMode = "oauth"
	p.cfg.GistEnabled = true
	if v, ok := asString(body, "gist_proxy"); ok {
		p.cfg.GistProxy = NormalizeProxyPrefix(v)
	}
	if v, ok := asString(body, "gist_filename"); ok && strings.TrimSpace(v) != "" {
		p.cfg.GistFilename = NormalizeGistFilename(v)
	}
	if v, ok := asString(body, "gist_id"); ok && strings.TrimSpace(v) != "" {
		p.cfg.GistID = strings.TrimSpace(v)
	}
	if v, ok := asBool(body, "gist_public"); ok {
		p.cfg.GistPublic = v
	}
	p.mu.Unlock()
	p.saveGitHubAuth(r.Context(), GitHubAuth{Token: accessTok, User: login, Mode: "oauth"})
	p.persistConfig(r.Context())

	syncOK, syncMsg, gistData := p.syncToGist(r.Context(), true, nil)
	msg := fmt.Sprintf("GitHub OAuth 授权成功，%s", syncMsg)
	if login != "" {
		msg = fmt.Sprintf("GitHub OAuth 授权成功（@%s），%s", login, syncMsg)
	}
	writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{
		Success: true,
		Message: msg,
		Data: map[string]any{
			"status":         "authorized",
			"sync_ok":        syncOK,
			"verify_message": vmsg,
			"gist":           gistData,
		},
	})
}

// ---------------- Utility Functions ----------------

func writeJSONResp(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func asString(m map[string]any, key string) (string, bool) {
	v, ok := m[key]
	if !ok || v == nil {
		return "", false
	}
	if s, ok := v.(string); ok {
		return s, true
	}
	return fmt.Sprint(v), true
}

func asBool(m map[string]any, key string) (bool, bool) {
	v, ok := m[key]
	if !ok || v == nil {
		return false, false
	}
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		b, err := strconv.ParseBool(strings.TrimSpace(x))
		return b, err == nil
	case float64:
		return x != 0, true
	default:
		return false, false
	}
}

func asInt(m map[string]any, key string) (int, bool) {
	v, ok := m[key]
	if !ok || v == nil {
		return 0, false
	}
	switch x := v.(type) {
	case int:
		return x, true
	case float64:
		return int(x), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return int(f), err == nil
	default:
		return 0, false
	}
}

func intFromAny(v any, def int) int {
	switch x := v.(type) {
	case int:
		return x
	case float64:
		return int(x)
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil {
			return n
		}
	}
	return def
}

func atoiDefault(s string, def int) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return def
	}
	return n
}

func clampInt(v, minV, maxV int) int {
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}
