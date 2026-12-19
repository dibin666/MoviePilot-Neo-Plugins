package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	CacheDataKey      = "__seed_caches__"
	CacheMetaKey      = "__cache_meta__"
	RecordsDataKey    = "__seed_records__"
	RunHistoryDataKey = "__run_history__"
	SiteStatusDataKey = "__site_status__"
	SecretsDataKey    = "__plugin_secrets__"

	DefaultMaxRecords = 500
	MaxRunHistory     = 30
	MaxCacheMeta      = 2000
	MaxSeedCacheItems = 10000
	RetryMinGapSec    = 6 * 3600
	SiteMissingMaxTry = 3
	SiteRoundLimit    = 100
	SiteFailStreakMax = 10
	SiteHoldAfterRnds = 3
	SiteHoldSkipMax   = 8
	DefaultCronExpr   = "0 */6 * * *"
)

// PluginConfig holds non-secret configuration stored in PluginConfig:IYUUAutoSeed.
type PluginConfig struct {
	Enabled           bool     `json:"enabled"`
	Cron              string   `json:"cron"`
	SkipVerify        bool     `json:"skipverify"`
	AutoStart         bool     `json:"auto_start"`
	AutoCategory      bool     `json:"auto_category"`
	ReuseSavePath     bool     `json:"reuse_save_path"`
	AddHostToTag      bool     `json:"addhosttotag"`
	Notify            bool     `json:"notify"`
	Downloaders       []string `json:"downloaders"`
	AutoDownloader    string   `json:"auto_downloader"`
	Sites             []string `json:"sites"`
	NoLabels          string   `json:"nolabels"`
	NoPaths           string   `json:"nopaths"`
	LabelsAfterSeed   string   `json:"labelsafterseed"`
	CategoryAfterSeed string   `json:"categoryafterseed"`
	SizeGB            float64  `json:"size"`
	SidebarNav        bool     `json:"sidebar_nav"`
	DashboardSize     int      `json:"dashboard_size"`
	MaxRecords        int      `json:"max_records"`
	TZ                string   `json:"tz"`
}

func defaultPluginConfig() PluginConfig {
	return PluginConfig{
		Enabled:         false,
		ReuseSavePath:   true,
		LabelsAfterSeed: "已整理,辅种",
		SidebarNav:      true,
		DashboardSize:   6,
		MaxRecords:      DefaultMaxRecords,
		TZ:              "Asia/Shanghai",
	}
}

// SecretStore keeps all sensitive plugin fields isolated in KV (__plugin_secrets__).
type SecretStore struct {
	Token         string             `json:"token,omitempty"`
	Downloaders   []DownloaderConfig `json:"downloaders,omitempty"`
	SiteOverrides []SiteOverride     `json:"site_overrides,omitempty"`
}

// CacheEntry matches legacy Python __seed_caches__ structure.
type CacheEntry struct {
	Expire float64 `json:"expire"`
	Tries  int     `json:"tries"`
	Max    int     `json:"max"`
	Last   float64 `json:"last"`
}

type CacheBuckets struct {
	Success        map[string]CacheEntry `json:"success"`
	Error          map[string]CacheEntry `json:"error"`
	PermanentError map[string]CacheEntry `json:"permanent_error"`
}

type CacheMetaEntry struct {
	TorrentName      string `json:"torrent_name"`
	SiteName         string `json:"site_name"`
	SiteDomain       string `json:"site_domain"`
	SourceDownloader string `json:"source_downloader"`
	TargetDownloader string `json:"target_downloader"`
	Status           string `json:"status"`
	ErrorBrief       string `json:"error_brief"`
	ErrorReason      string `json:"error_reason"`
	ErrorDetail      string `json:"error_detail"`
	DetailsURL       string `json:"details_url"`
	UpdatedAt        string `json:"updated_at"`
}

type FlexString string

func (f *FlexString) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		*f = ""
		return nil
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		var out string
		if err := json.Unmarshal(data, &out); err != nil {
			return err
		}
		*f = FlexString(out)
		return nil
	}
	*f = FlexString(s)
	return nil
}

type FlexInt int

func (f *FlexInt) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	var n int
	if err := json.Unmarshal(data, &n); err == nil {
		*f = FlexInt(n)
		return nil
	}
	var fl float64
	if err := json.Unmarshal(data, &fl); err == nil {
		*f = FlexInt(int(fl))
		return nil
	}
	var str string
	if err := json.Unmarshal(data, &str); err == nil {
		v, _ := strconv.Atoi(strings.TrimSpace(str))
		*f = FlexInt(v)
		return nil
	}
	*f = 0
	return nil
}

type SeedRecord struct {
	ID               string     `json:"id"`
	RunID            string     `json:"run_id"`
	Timestamp        string     `json:"timestamp"`
	Status           string     `json:"status"` // success | dry_run | fail_retry | fail_dead | fail_temp | fail_downloader | fail_credential
	TorrentName      string     `json:"torrent_name"`
	SourceHash       string     `json:"source_hash"`
	TargetHash       string     `json:"target_hash"`
	ActualHash       string     `json:"actual_hash"`
	Repacked         bool       `json:"repacked,omitempty"`
	SiteName         string     `json:"site_name"`
	SiteDomain       string     `json:"site_domain"`
	SiteID           FlexString `json:"site_id,omitempty"`
	TorrentID        FlexString `json:"torrent_id,omitempty"`
	DetailsURL       string     `json:"details_url"`
	SourceDownloader string     `json:"source_downloader"`
	TargetDownloader string     `json:"target_downloader"`
	DownloaderType   string     `json:"downloader_type"`
	SavePath         string     `json:"save_path"`
	Category         string     `json:"category"`
	Tags             []string   `json:"tags"`
	SizeBytes        int64      `json:"size_bytes"`
	SkipVerify       bool       `json:"skip_verify"`
	AutoStart        bool       `json:"auto_start"`
	RecheckState     string     `json:"recheck_state"`
	ErrorStage       string     `json:"error_stage"`
	ErrorCode        FlexInt    `json:"error_code,omitempty"`
	ErrorBrief       string     `json:"error_brief"`
	ErrorReason      string     `json:"error_reason"`
	ErrorDetail      string     `json:"error_detail"`
	MaskedURL        string     `json:"masked_url"`
	RetryTries       int        `json:"retry_tries"`
	RetryMax         int        `json:"retry_max"`
}

type RunCounts struct {
	Scanned   int `json:"scanned"`
	Eligible  int `json:"eligible"`
	Total     int `json:"total"`
	RealTotal int `json:"realtotal"`
	Success   int `json:"success"`
	Exist     int `json:"exist"`
	Fail      int `json:"fail"`
	Cached    int `json:"cached"`
	Dead      int `json:"dead"`
	Skipped   int `json:"skipped"`
}

type RunDownloaderStat struct {
	Name             string `json:"name"`
	Type             string `json:"type"`
	TargetDownloader string `json:"target_downloader"`
	Scanned          int    `json:"scanned"`
	Eligible         int    `json:"eligible"`
	Success          int    `json:"success"`
	Exist            int    `json:"exist"`
	Fail             int    `json:"fail"`
	Skipped          int    `json:"skipped"`
}

type RunHistoryItem struct {
	RunID         string              `json:"run_id"`
	RoundSeq      int                 `json:"round_seq"`
	Trigger       string              `json:"trigger"`
	DryRun        bool                `json:"dry_run,omitempty"`
	Status        string              `json:"status"` // completed | aborted | stopped | error
	StartedAt     string              `json:"started_at"`
	FinishedAt    string              `json:"finished_at"`
	DurationSec   float64             `json:"duration_sec"`
	AbortReason   string              `json:"abort_reason"`
	AbortMessage  string              `json:"abort_message"`
	Counts        RunCounts           `json:"counts"`
	Downloaders   []RunDownloaderStat `json:"downloaders"`
	SkipReasons   map[string]int      `json:"skip_reasons"`
	SiteFailCount map[string]int      `json:"site_fail_counts"`
	HoldNotices   []string            `json:"hold_notices"`
}

type SiteStatusEntry struct {
	Domain        string `json:"domain"`
	Name          string `json:"name"`
	Health        string `json:"health"`
	ProbeNote     string `json:"probe_note"`
	TotalSuccess  int    `json:"total_success"`
	TotalFail     int    `json:"total_fail"`
	RoundSeq      int    `json:"round_seq"`
	FailRounds    int    `json:"fail_rounds"`
	HoldUntil     int    `json:"hold_until"`
	LastSuccessAt string `json:"last_success_at"`
	LastFailAt    string `json:"last_fail_at"`
	LastError     string `json:"last_error"`
	UpdatedAt     string `json:"updated_at"`
}

type LiveRunState struct {
	Running           bool      `json:"running"`
	DryRun            bool      `json:"dry_run,omitempty"`
	Phase             string    `json:"phase"`
	PhaseLabel        string    `json:"phase_label"`
	Trigger           string    `json:"trigger"`
	RunID             string    `json:"run_id"`
	StartedAt         string    `json:"started_at"`
	CurrentDownloader string    `json:"current_downloader"`
	TargetDownloader  string    `json:"target_downloader"`
	ProcessedBatches  int       `json:"processed_batches"`
	TotalBatches      int       `json:"total_batches"`
	Message           string    `json:"message"`
	Counts            RunCounts `json:"counts"`
}

// IYUUAutoSeedPlugin implements MoviePilot-Neo-Go Plugin API v1.
type IYUUAutoSeedPlugin struct {
	mu           sync.RWMutex
	runMu        sync.Mutex
	host         *pluginsdk.HostClient
	cfg          PluginConfig
	secrets      SecretStore
	iyuu         *IYUUClient
	httpClient   *http.Client
	dlFactory    func(DownloaderConfig) (DownloaderClient, error)

	caches      CacheBuckets
	cacheMeta   map[string]CacheMetaEntry
	records     []SeedRecord
	runHistory  []RunHistoryItem
	siteStatus  map[string]SiteStatusEntry
	recheckQ    map[string][]string
	roundSeq    int

	// Per-round volatile state
	siteDown       map[string]string // domain -> category (credential/server/block)
	siteOK         map[string]bool
	siteHealthy    map[string]bool
	siteProbeNote  map[string]string
	siteRoundCount map[string]int
	siteFailStreak map[string]int
	siteCooldown   map[string]time.Time
	autoRechecked  map[string]bool
	live           LiveRunState
	running        atomic.Bool
	stopRequested  atomic.Bool

	bgCtx    context.Context
	bgCancel context.CancelFunc
	wg       sync.WaitGroup
}

func NewPlugin() *IYUUAutoSeedPlugin {
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &IYUUAutoSeedPlugin{
		cfg:            defaultPluginConfig(),
		httpClient:     &http.Client{Timeout: 30 * time.Second},
		dlFactory:      NewDownloaderClient,
		caches:         emptyCacheBuckets(),
		cacheMeta:      make(map[string]CacheMetaEntry),
		siteStatus:     make(map[string]SiteStatusEntry),
		recheckQ:       make(map[string][]string),
		siteDown:       make(map[string]string),
		siteOK:         make(map[string]bool),
		siteHealthy:    make(map[string]bool),
		siteProbeNote:  make(map[string]string),
		siteRoundCount: make(map[string]int),
		siteFailStreak: make(map[string]int),
		siteCooldown:   make(map[string]time.Time),
		autoRechecked:  make(map[string]bool),
		live:           LiveRunState{Phase: "idle", PhaseLabel: "空闲"},
		bgCtx:          bgCtx,
		bgCancel:       bgCancel,
	}
}

func emptyCacheBuckets() CacheBuckets {
	return CacheBuckets{
		Success:        make(map[string]CacheEntry),
		Error:          make(map[string]CacheEntry),
		PermanentError: make(map[string]CacheEntry),
	}
}

func (p *IYUUAutoSeedPlugin) logJSON(level, msg string, fields map[string]any) {
	entry := map[string]any{"level": level, "msg": msg}
	if len(fields) > 0 {
		entry["fields"] = fields
	}
	if b, err := json.Marshal(entry); err == nil {
		fmt.Fprintln(os.Stderr, string(b))
	}
}

func (p *IYUUAutoSeedPlugin) nowStr() string {
	p.mu.RLock()
	tz := p.cfg.TZ
	p.mu.RUnlock()
	if tz == "" {
		tz = "Asia/Shanghai"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	return time.Now().In(loc).Format("2006-01-02 15:04:05")
}

func (p *IYUUAutoSeedPlugin) Manifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{
		APIVersion:       1,
		Runtime:          pluginsdk.RuntimeBinary,
		ID:               "IYUUAutoSeed",
		StorageNamespace: "IYUUAutoSeed",
		Name:             "IYUU自动辅种",
		Version:          "3.1.0",
		MinCoreVersion:   "1.0.0",
		Description:      "基于 IYUU 官方 API 自动辅种（Go 原生移植）：内置 qBittorrent / Transmission / rTorrent 直连适配器（支持主辅分离与 qB 5.x），复用宿主 SiteFetch 保护站点 Cookie，提供实时进度、失败诊断、站点熔断与精细缓存管理。",
		Author:           "dibin666,jxxghp,CKun",
		AuthorURL:        "https://github.com/dibin666/MoviePilot-Neo-Plugins",
		Icon:             "icon.png",
		Label:            "IYUU,辅种,下载器,自动化",
		Order:            17,
		AuthLevel:        1,
		Binary:           "iyuuautoseed",
		Permissions: []string{
			pluginsdk.PermKVRead,
			pluginsdk.PermKVWrite,
			pluginsdk.PermConfigRead,
			pluginsdk.PermConfigWrite,
			pluginsdk.PermSiteRead,
			pluginsdk.PermSiteFetch,
			pluginsdk.PermDownloaderRead,
			pluginsdk.PermNotifySend,
			pluginsdk.PermUIESM,
		},
		HTTPProxy: pluginsdk.HTTPProxySpec{
			Enabled:        true,
			MaxBodyMB:      16,
			MaxConcurrency: 8,
		},
		Resources: pluginsdk.ResourcesSpec{MaxMemoryMB: 256},
		CronJobs: []pluginsdk.CronJobSpec{
			{
				ID:          "IYUUAutoSeed",
				Name:        "IYUU自动辅种定时任务",
				Expr:        DefaultCronExpr,
				Action:      "/run",
				Description: "定时扫描源下载器并向 IYUU 官方接口查询辅种",
			},
		},
		SidebarNav: []pluginsdk.SidebarNavItem{
			{
				NavKey:     "main",
				Title:      "IYUU辅种",
				Icon:       "seed",
				Section:    "organize",
				Permission: "manage",
				Order:      90,
			},
		},
		UI: pluginsdk.UISpec{
			Mode:          pluginsdk.RenderModeHybrid,
			IframeEntry:   "ui/panel.html",
			MountProtocol: pluginsdk.MountProtocolIframe,
		},
	}
}

func (p *IYUUAutoSeedPlugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.mu.Lock()
	p.host = host
	p.mu.Unlock()

	p.loadPersistedState(ctx)
	dirtySecrets := p.applyConfigMap(ctx, req.Config)
	if dirtySecrets {
		p.persistSecrets(ctx)
		p.persistConfig(ctx)
	}

	p.mu.Lock()
	if p.secrets.Token != "" {
		if p.iyuu == nil {
			p.iyuu = NewIYUUClient(p.secrets.Token, p.httpClient)
		} else {
			p.iyuu.SetToken(p.secrets.Token)
		}
	}
	enabled := p.cfg.Enabled
	nav, crons := p.runtimeMetaLocked()
	p.mu.Unlock()

	return &pluginsdk.InitResponse{
		OK:         true,
		Enabled:    enabled,
		SidebarNav: nav,
		CronJobs:   crons,
	}, nil
}

func (p *IYUUAutoSeedPlugin) RuntimeStatus(_ context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	nav, crons := p.runtimeMetaLocked()
	return p.cfg.Enabled, nav, crons
}

func (p *IYUUAutoSeedPlugin) runtimeMetaLocked() ([]pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	var nav []pluginsdk.SidebarNavItem
	var crons []pluginsdk.CronJobSpec
	if p.cfg.Enabled && p.cfg.SidebarNav {
		nav = []pluginsdk.SidebarNavItem{{
			NavKey:     "main",
			Title:      "IYUU辅种",
			Icon:       "seed",
			Section:    "organize",
			Permission: "manage",
			Order:      90,
		}}
	}
	if p.cfg.Enabled && validateCron5(p.cfg.Cron) {
		crons = []pluginsdk.CronJobSpec{{
			ID:          "IYUUAutoSeed",
			Name:        "IYUU自动辅种定时任务",
			Expr:        strings.TrimSpace(p.cfg.Cron),
			Action:      "/run",
			Description: "定时扫描源下载器并向 IYUU 官方接口查询辅种",
		}}
	}
	return nav, crons
}

func (p *IYUUAutoSeedPlugin) Stop(_ context.Context) error {
	p.stopRequested.Store(true)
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

func (p *IYUUAutoSeedPlugin) OnCron(ctx context.Context, jobID string) error {
	if jobID != "" && jobID != "IYUUAutoSeed" {
		return nil
	}
	p.mu.RLock()
	enabled := p.cfg.Enabled
	hasTok := p.secrets.Token != ""
	p.mu.RUnlock()
	if !enabled || !hasTok {
		return nil
	}
	p.runAutoSeed(ctx, "cron", false, false)
	return nil
}

// ---------------- Persistence ----------------

func (p *IYUUAutoSeedPlugin) loadPersistedState(ctx context.Context) {
	if p.host == nil {
		return
	}
	var secrets SecretStore
	if found, err := p.host.KVGet(ctx, SecretsDataKey, &secrets); err == nil && found {
		p.mu.Lock()
		p.secrets = secrets
		p.mu.Unlock()
	}
	var caches CacheBuckets
	if found, err := p.host.KVGet(ctx, CacheDataKey, &caches); err == nil && found {
		if caches.Success == nil {
			caches.Success = make(map[string]CacheEntry)
		}
		if caches.Error == nil {
			caches.Error = make(map[string]CacheEntry)
		}
		if caches.PermanentError == nil {
			caches.PermanentError = make(map[string]CacheEntry)
		}
		p.mu.Lock()
		p.caches = caches
		p.mu.Unlock()
	}
	var meta map[string]CacheMetaEntry
	if found, err := p.host.KVGet(ctx, CacheMetaKey, &meta); err == nil && found && meta != nil {
		p.mu.Lock()
		p.cacheMeta = meta
		p.mu.Unlock()
	}
	var recs []SeedRecord
	if found, err := p.host.KVGet(ctx, RecordsDataKey, &recs); err == nil && found {
		p.mu.Lock()
		p.records = recs
		p.mu.Unlock()
	}
	var runs []RunHistoryItem
	if found, err := p.host.KVGet(ctx, RunHistoryDataKey, &runs); err == nil && found {
		p.mu.Lock()
		p.runHistory = runs
		p.mu.Unlock()
	}
	var ss map[string]SiteStatusEntry
	if found, err := p.host.KVGet(ctx, SiteStatusDataKey, &ss); err == nil && found && ss != nil {
		p.mu.Lock()
		p.siteStatus = ss
		for _, entry := range ss {
			if entry.RoundSeq > p.roundSeq {
				p.roundSeq = entry.RoundSeq
			}
		}
		p.mu.Unlock()
	}
}

func (p *IYUUAutoSeedPlugin) persistSecrets(ctx context.Context) {
	if p.host == nil {
		return
	}
	p.mu.RLock()
	cp := p.secrets
	p.mu.RUnlock()
	_ = p.host.KVSet(ctx, SecretsDataKey, cp)
}

func (p *IYUUAutoSeedPlugin) persistCaches(ctx context.Context) {
	if p.host == nil {
		return
	}
	p.mu.Lock()
	trimCacheMap(p.caches.Success)
	trimCacheMap(p.caches.Error)
	trimCacheMap(p.caches.PermanentError)
	p.trimCacheMetaLocked()
	cb := p.caches
	cm := p.cacheMeta
	p.mu.Unlock()
	_ = p.host.KVSet(ctx, CacheDataKey, cb)
	_ = p.host.KVSet(ctx, CacheMetaKey, cm)
}

func (p *IYUUAutoSeedPlugin) persistRecordsAndSites(ctx context.Context) {
	if p.host == nil {
		return
	}
	p.mu.RLock()
	maxRec := p.cfg.MaxRecords
	if maxRec < 50 {
		maxRec = DefaultMaxRecords
	}
	recs := p.records
	if len(recs) > maxRec {
		recs = recs[:maxRec]
	}
	ss := p.siteStatus
	p.mu.RUnlock()
	_ = p.host.KVSet(ctx, RecordsDataKey, recs)
	_ = p.host.KVSet(ctx, SiteStatusDataKey, ss)
}

func (p *IYUUAutoSeedPlugin) persistRunHistory(ctx context.Context) {
	if p.host == nil {
		return
	}
	p.mu.RLock()
	runs := p.runHistory
	if len(runs) > MaxRunHistory {
		runs = runs[:MaxRunHistory]
	}
	p.mu.RUnlock()
	_ = p.host.KVSet(ctx, RunHistoryDataKey, runs)
}

func trimCacheMap(m map[string]CacheEntry) {
	if len(m) <= MaxSeedCacheItems {
		return
	}
	type kv struct {
		k    string
		last float64
	}
	var exp []kv
	for k, v := range m {
		if v.Max > 0 && v.Last > 0 {
			exp = append(exp, kv{k: k, last: v.Last})
		}
	}
	sort.Slice(exp, func(i, j int) bool { return exp[i].last < exp[j].last })
	for _, it := range exp {
		if len(m) <= MaxSeedCacheItems {
			break
		}
		delete(m, it.k)
	}
}

func (p *IYUUAutoSeedPlugin) trimCacheMetaLocked() {
	if len(p.cacheMeta) <= MaxCacheMeta {
		return
	}
	for k := range p.cacheMeta {
		_, ok1 := p.caches.Success[k]
		_, ok2 := p.caches.Error[k]
		_, ok3 := p.caches.PermanentError[k]
		if !ok1 && !ok2 && !ok3 {
			delete(p.cacheMeta, k)
		}
	}
}

func (p *IYUUAutoSeedPlugin) applyConfigMap(ctx context.Context, raw map[string]any) bool {
	if raw == nil {
		return false
	}
	p.mu.Lock()
	cfg := p.cfg
	dirtySecrets := false

	if v, ok := asBool(raw, "enabled"); ok {
		cfg.Enabled = v
	}
	if v, ok := asString(raw, "cron"); ok {
		cfg.Cron = strings.TrimSpace(v)
	}
	if v, ok := asBool(raw, "skipverify"); ok {
		cfg.SkipVerify = v
	}
	if v, ok := asBool(raw, "auto_start"); ok {
		cfg.AutoStart = v
	}
	if v, ok := asBool(raw, "auto_category"); ok {
		cfg.AutoCategory = v
	}
	if v, ok := asBool(raw, "reuse_save_path"); ok {
		cfg.ReuseSavePath = v
	}
	if v, ok := asBool(raw, "addhosttotag"); ok {
		cfg.AddHostToTag = v
	}
	if v, ok := asBool(raw, "notify"); ok {
		cfg.Notify = v
	}
	if v, ok := asString(raw, "auto_downloader"); ok {
		cfg.AutoDownloader = strings.TrimSpace(v)
	}
	if v, ok := asString(raw, "nolabels"); ok {
		cfg.NoLabels = strings.TrimSpace(v)
	}
	if v, ok := asString(raw, "nopaths"); ok {
		cfg.NoPaths = strings.TrimSpace(v)
	}
	if v, ok := asString(raw, "labelsafterseed"); ok {
		s := strings.TrimSpace(v)
		if s == "" {
			s = "已整理,辅种"
		}
		cfg.LabelsAfterSeed = s
	}
	if v, ok := asString(raw, "categoryafterseed"); ok {
		cfg.CategoryAfterSeed = strings.TrimSpace(v)
	}
	if v, ok := asFloat(raw, "size"); ok {
		if v < 0 {
			v = 0
		}
		cfg.SizeGB = v
	}
	if v, ok := asBool(raw, "sidebar_nav"); ok {
		cfg.SidebarNav = v
	}
	if v, ok := asInt(raw, "dashboard_size"); ok {
		cfg.DashboardSize = clampInt(v, 4, 12)
	}
	if v, ok := asInt(raw, "max_records"); ok {
		cfg.MaxRecords = clampInt(v, 50, 2000)
	}
	if v, ok := asString(raw, "tz"); ok && strings.TrimSpace(v) != "" {
		cfg.TZ = strings.TrimSpace(v)
	}
	if list, ok := asStringSlice(raw, "downloaders"); ok {
		cfg.Downloaders = list
	}
	if list, ok := asStringSlice(raw, "sites"); ok {
		cfg.Sites = list
	}
	p.cfg = cfg

	// Secret: IYUU Token (with __KEEP__ sentinel)
	if tokRaw, exists := raw["token"]; exists {
		dirtySecrets = true
		tok := ""
		if tokRaw != nil {
			tok = strings.TrimSpace(fmt.Sprint(tokRaw))
		}
		if tok != SecretKeepSentinel {
			p.secrets.Token = tok
			if p.iyuu != nil {
				p.iyuu.SetToken(tok)
			}
		}
	}

	// Secret: Direct Downloader configurations (preserve passwords/api_keys on __KEEP__)
	if dlRaw, exists := raw["downloader_configs"]; exists {
		dirtySecrets = true
		if b, err := json.Marshal(dlRaw); err == nil {
			var incoming []DownloaderConfig
			if json.Unmarshal(b, &incoming) == nil {
				prevByName := make(map[string]DownloaderConfig, len(p.secrets.Downloaders))
				for _, prev := range p.secrets.Downloaders {
					prevByName[strings.ToLower(strings.TrimSpace(prev.Name))] = prev
				}
				merged := make([]DownloaderConfig, 0, len(incoming))
				for _, d := range incoming {
					d.Name = strings.TrimSpace(d.Name)
					d.URL = strings.TrimSpace(d.URL)
					d.Type = strings.ToLower(strings.TrimSpace(d.Type))
					if d.Name == "" || d.URL == "" {
						continue
					}
					prev := prevByName[strings.ToLower(d.Name)]
					if d.Password == SecretKeepSentinel {
						d.Password = prev.Password
					}
					if d.APIKey == SecretKeepSentinel {
						d.APIKey = prev.APIKey
					}
					merged = append(merged, d)
				}
				p.secrets.Downloaders = merged
			}
		}
	}

	// Secret: Optional per-site overrides (preserve secrets on __KEEP__)
	if ovRaw, exists := raw["site_overrides"]; exists {
		dirtySecrets = true
		if b, err := json.Marshal(ovRaw); err == nil {
			var incoming []SiteOverride
			if json.Unmarshal(b, &incoming) == nil {
				prevByDom := make(map[string]SiteOverride, len(p.secrets.SiteOverrides))
				for _, prev := range p.secrets.SiteOverrides {
					prevByDom[strings.ToLower(strings.TrimSpace(prev.Domain))] = prev
				}
				merged := make([]SiteOverride, 0, len(incoming))
				for _, o := range incoming {
					o.Domain = strings.ToLower(strings.TrimSpace(o.Domain))
					if o.Domain == "" {
						continue
					}
					prev := prevByDom[o.Domain]
					if o.Passkey == SecretKeepSentinel {
						o.Passkey = prev.Passkey
					}
					if o.APIKey == SecretKeepSentinel {
						o.APIKey = prev.APIKey
					}
					if o.Token == SecretKeepSentinel {
						o.Token = prev.Token
					}
					if o.RSSKey == SecretKeepSentinel {
						o.RSSKey = prev.RSSKey
					}
					merged = append(merged, o)
				}
				p.secrets.SiteOverrides = merged
			}
		}
	}
	p.mu.Unlock()
	return dirtySecrets
}

func (p *IYUUAutoSeedPlugin) configMapLocked() map[string]any {
	return map[string]any{
		"enabled":           p.cfg.Enabled,
		"cron":              p.cfg.Cron,
		"skipverify":        p.cfg.SkipVerify,
		"auto_start":        p.cfg.AutoStart,
		"auto_category":     p.cfg.AutoCategory,
		"reuse_save_path":   p.cfg.ReuseSavePath,
		"addhosttotag":      p.cfg.AddHostToTag,
		"notify":            p.cfg.Notify,
		"downloaders":       p.cfg.Downloaders,
		"auto_downloader":   p.cfg.AutoDownloader,
		"sites":             p.cfg.Sites,
		"nolabels":          p.cfg.NoLabels,
		"nopaths":           p.cfg.NoPaths,
		"labelsafterseed":   p.cfg.LabelsAfterSeed,
		"categoryafterseed": p.cfg.CategoryAfterSeed,
		"size":              p.cfg.SizeGB,
		"sidebar_nav":       p.cfg.SidebarNav,
		"dashboard_size":    p.cfg.DashboardSize,
		"max_records":       p.cfg.MaxRecords,
		"tz":                p.cfg.TZ,
	}
}

func (p *IYUUAutoSeedPlugin) maskedConfigLocked() map[string]any {
	m := p.configMapLocked()
	if p.secrets.Token != "" {
		m["token"] = SecretKeepSentinel
		m["has_token"] = true
	} else {
		m["token"] = ""
		m["has_token"] = false
	}
	dls := make([]map[string]any, 0, len(p.secrets.Downloaders))
	for _, d := range p.secrets.Downloaders {
		dls = append(dls, MaskedDownloaderConfig(d))
	}
	m["downloader_configs"] = dls
	ovs := make([]map[string]any, 0, len(p.secrets.SiteOverrides))
	for _, o := range p.secrets.SiteOverrides {
		ovs = append(ovs, MaskedSiteOverride(o))
	}
	m["site_overrides"] = ovs
	return m
}

func (p *IYUUAutoSeedPlugin) persistConfig(ctx context.Context) {
	if p.host == nil {
		return
	}
	p.mu.RLock()
	m := p.configMapLocked()
	p.mu.RUnlock()
	_ = p.host.ConfigSave(ctx, m)
}

// ---------------- Core Seeding Pipeline ----------------

func (p *IYUUAutoSeedPlugin) findDownloaderConfig(name string) (DownloaderConfig, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, d := range p.secrets.Downloaders {
		if d.Name == name && d.Enabled {
			return d, true
		}
	}
	return DownloaderConfig{}, false
}

func (p *IYUUAutoSeedPlugin) findSiteOverride(domain string) *SiteOverride {
	dom := strings.ToLower(strings.TrimSpace(domain))
	body := DomainBody(dom)
	p.mu.RLock()
	defer p.mu.RUnlock()
	for i := range p.secrets.SiteOverrides {
		ovDom := strings.ToLower(strings.TrimSpace(p.secrets.SiteOverrides[i].Domain))
		if ovDom == dom || (body != "" && DomainBody(ovDom) == body) {
			cp := p.secrets.SiteOverrides[i]
			return &cp
		}
	}
	return nil
}

func (p *IYUUAutoSeedPlugin) effectiveTags(siteName string) []string {
	p.mu.RLock()
	raw := p.cfg.LabelsAfterSeed
	addHost := p.cfg.AddHostToTag
	p.mu.RUnlock()
	var tags []string
	for _, t := range strings.Split(raw, ",") {
		if s := strings.TrimSpace(t); s != "" {
			tags = append(tags, s)
		}
	}
	if addHost && strings.TrimSpace(siteName) != "" {
		found := false
		for _, t := range tags {
			if t == siteName {
				found = true
				break
			}
		}
		if !found {
			tags = append(tags, siteName)
		}
	}
	return tags
}

func (p *IYUUAutoSeedPlugin) retryBlockedLocked(hash string, now float64) bool {
	entry, ok := p.caches.PermanentError[hash]
	if !ok {
		return false
	}
	if entry.Max <= 0 {
		return true
	}
	if entry.Expire > 0 && entry.Expire > now {
		return true
	}
	if entry.Tries >= entry.Max {
		return true
	}
	return entry.Last > 0 && (now-entry.Last) < RetryMinGapSec
}

func (p *IYUUAutoSeedPlugin) siteHeldLocked(domain string) bool {
	st, ok := p.siteStatus[domain]
	if !ok || st.HoldUntil <= 0 {
		return false
	}
	return st.HoldUntil > p.roundSeq
}

func (p *IYUUAutoSeedPlugin) setLive(fn func(*LiveRunState)) {
	p.mu.Lock()
	fn(&p.live)
	p.mu.Unlock()
}

func (p *IYUUAutoSeedPlugin) appendRecordLocked(rec SeedRecord) {
	maxRec := p.cfg.MaxRecords
	if maxRec < 50 {
		maxRec = DefaultMaxRecords
	}
	p.records = append([]SeedRecord{rec}, p.records...)
	if len(p.records) > maxRec {
		p.records = p.records[:maxRec]
	}
	if rec.TargetHash != "" {
		p.cacheMeta[rec.TargetHash] = CacheMetaEntry{
			TorrentName:      rec.TorrentName,
			SiteName:         rec.SiteName,
			SiteDomain:       rec.SiteDomain,
			SourceDownloader: rec.SourceDownloader,
			TargetDownloader: rec.TargetDownloader,
			Status:           rec.Status,
			ErrorBrief:       rec.ErrorBrief,
			ErrorReason:      rec.ErrorReason,
			ErrorDetail:      rec.ErrorDetail,
			DetailsURL:       rec.DetailsURL,
			UpdatedAt:        rec.Timestamp,
		}
	}
}

func (p *IYUUAutoSeedPlugin) runAutoSeed(ctx context.Context, trigger string, dryRun, clearCache bool) RunHistoryItem {
	if !p.runMu.TryLock() {
		return RunHistoryItem{Status: "busy", AbortMessage: "已有辅种任务正在运行中"}
	}
	defer p.runMu.Unlock()

	p.running.Store(true)
	p.stopRequested.Store(false)
	defer func() {
		p.running.Store(false)
		p.stopRequested.Store(false)
	}()

	startTime := time.Now()
	startedAt := p.nowStr()
	runID := fmt.Sprintf("run_%d_%s", startTime.Unix(), randomHex(3))

	if clearCache {
		p.mu.Lock()
		p.caches = emptyCacheBuckets()
		p.cacheMeta = make(map[string]CacheMetaEntry)
		p.mu.Unlock()
		p.persistCaches(ctx)
	}

	p.mu.Lock()
	cfg := p.cfg
	tok := p.secrets.Token
	if p.iyuu == nil {
		p.iyuu = NewIYUUClient(tok, p.httpClient)
	} else {
		p.iyuu.SetToken(tok)
	}
	iyuuCli := p.iyuu
	p.roundSeq++
	roundSeq := p.roundSeq
	p.caches.Error = make(map[string]CacheEntry) // clear transient errors per round
	p.siteDown = make(map[string]string)
	p.siteOK = make(map[string]bool)
	p.siteHealthy = make(map[string]bool)
	p.siteProbeNote = make(map[string]string)
	p.siteRoundCount = make(map[string]int)
	p.siteFailStreak = make(map[string]int)
	p.siteCooldown = make(map[string]time.Time)
	p.live = LiveRunState{
		Running:    true,
		DryRun:     dryRun,
		Phase:      "scanning",
		PhaseLabel: "初始化辅种任务",
		Trigger:    trigger,
		RunID:      runID,
		StartedAt:  startedAt,
	}
	p.mu.Unlock()

	item := RunHistoryItem{
		RunID:         runID,
		RoundSeq:      roundSeq,
		Trigger:       trigger,
		DryRun:        dryRun,
		Status:        "completed",
		StartedAt:     startedAt,
		SkipReasons:   make(map[string]int),
		SiteFailCount: make(map[string]int),
	}

	if tok == "" {
		item.Status = "error"
		item.AbortReason = "auth"
		item.AbortMessage = "未配置 IYUU Token"
		return p.finalizeRun(ctx, startTime, item)
	}

	// Build source downloader list
	sourceNames := cfg.Downloaders
	if len(sourceNames) == 0 {
		p.mu.RLock()
		for _, d := range p.secrets.Downloaders {
			if d.Enabled {
				sourceNames = append(sourceNames, d.Name)
			}
		}
		p.mu.RUnlock()
	}
	if len(sourceNames) == 0 {
		item.Status = "error"
		item.AbortReason = "config"
		item.AbortMessage = "未配置任何已启用的下载器连接"
		return p.finalizeRun(ctx, startTime, item)
	}

	// Fetch host sites (desensitized; cookies stay in host)
	var hostSites []pluginsdk.SiteSummary
	if p.host != nil {
		if list, err := p.host.ListSites(ctx); err == nil {
			hostSites = list
		}
	}
	iyuuCli.ResetSites()
	iyuuSites := iyuuCli.GetAllSites(ctx)
	var reportSIDs []string
	selectedSites := make(map[string]bool)
	for _, s := range cfg.Sites {
		selectedSites[strings.TrimSpace(s)] = true
	}
	for _, hs := range hostSites {
		if len(selectedSites) > 0 && !selectedSites[strconv.FormatInt(hs.ID, 10)] {
			continue
		}
		if matched, ok := MatchIYUUSite(hs.Name, hs.Domain, "", iyuuSites); ok {
			reportSIDs = append(reportSIDs, matched.ID)
		}
	}
	iyuuCli.SetReportSIDs(reportSIDs)

	var targetClient DownloaderClient
	var targetCfg DownloaderConfig
	if cfg.AutoDownloader != "" {
		tc, ok := p.findDownloaderConfig(cfg.AutoDownloader)
		if !ok {
			item.Status = "error"
			item.AbortReason = "downloader"
			item.AbortMessage = "主辅分离目标下载器未配置或未启用：" + cfg.AutoDownloader
			return p.finalizeRun(ctx, startTime, item)
		}
		cli, err := p.dlFactory(tc)
		if err != nil {
			item.Status = "error"
			item.AbortReason = "downloader"
			item.AbortMessage = err.Error()
			return p.finalizeRun(ctx, startTime, item)
		}
		targetClient = cli
		targetCfg = tc
	}

	aborted := false
	stopped := false
	for _, srcName := range sourceNames {
		if p.stopRequested.Load() || ctx.Err() != nil {
			stopped = true
			break
		}
		if aborted {
			break
		}
		srcCfg, ok := p.findDownloaderConfig(srcName)
		if !ok {
			continue
		}
		srcClient, err := p.dlFactory(srcCfg)
		if err != nil {
			p.logJSON("WARN", "downloader init failed", map[string]any{"name": srcName, "error": err.Error()})
			continue
		}
		effTargetName := srcName
		effTargetClient := srcClient
		effTargetCfg := srcCfg
		if targetClient != nil {
			effTargetName = targetCfg.Name
			effTargetClient = targetClient
			effTargetCfg = targetCfg
		}

		dlStat := RunDownloaderStat{Name: srcName, Type: srcCfg.Type, TargetDownloader: effTargetName}
		p.setLive(func(l *LiveRunState) {
			l.Phase = "scanning"
			l.PhaseLabel = "扫描下载器 " + srcName
			l.CurrentDownloader = srcName
			l.TargetDownloader = effTargetName
		})

		torrents, err := srcClient.ListTorrents(ctx, nil)
		if err != nil {
			p.logJSON("WARN", "list torrents failed", map[string]any{"name": srcName, "error": err.Error()})
			item.Downloaders = append(item.Downloaders, dlStat)
			continue
		}
		existingHashes := make(map[string]bool, len(torrents))
		if effTargetName != srcName {
			if targetTorrents, terr := effTargetClient.ListTorrents(ctx, nil); terr == nil {
				for _, tt := range targetTorrents {
					existingHashes[strings.ToLower(tt.Hash)] = true
				}
			}
		}

		type seedSrc struct {
			item     TorrentItem
			category string
		}
		var eligible []seedSrc
		noLabels := splitTrim(cfg.NoLabels, ",")
		noPaths := splitTrim(cfg.NoPaths, "\n")
		nowF := float64(time.Now().Unix())

		for _, t := range torrents {
			if !t.CompletedOK {
				continue
			}
			dlStat.Scanned++
			item.Counts.Scanned++
			h := strings.ToLower(t.Hash)
			existingHashes[h] = true

			p.mu.RLock()
			blocked := p.retryBlockedLocked(h, nowF)
			_, inErr := p.caches.Error[h]
			p.mu.RUnlock()
			if blocked || inErr {
				continue
			}
			if matchNoPath(t.SavePath, noPaths) {
				continue
			}
			if hasAnyTag(t.Tags, noLabels) {
				continue
			}
			sizeGB := float64(t.Size) / (1024 * 1024 * 1024)
			if cfg.SizeGB > 0 && sizeGB < cfg.SizeGB {
				continue
			}
			cat := cfg.CategoryAfterSeed
			if cfg.AutoCategory && t.Category != "" {
				cat = t.Category
			}
			eligible = append(eligible, seedSrc{item: t, category: cat})
		}

		dlStat.Eligible = len(eligible)
		item.Counts.Eligible += len(eligible)

		// Put previously retried hashes at tail so new torrents get site rate-limit quota first.
		p.mu.RLock()
		sort.SliceStable(eligible, func(i, j int) bool {
			_, pi := p.caches.PermanentError[strings.ToLower(eligible[i].item.Hash)]
			_, pj := p.caches.PermanentError[strings.ToLower(eligible[j].item.Hash)]
			return !pi && pj
		})
		p.mu.RUnlock()

		const batchSize = 200
		totalBatches := (len(eligible) + batchSize - 1) / batchSize
		for bIdx := 0; bIdx < len(eligible); bIdx += batchSize {
			if p.stopRequested.Load() || ctx.Err() != nil {
				stopped = true
				break
			}
			end := bIdx + batchSize
			if end > len(eligible) {
				end = len(eligible)
			}
			chunk := eligible[bIdx:end]
			batchNo := (bIdx / batchSize) + 1
			p.setLive(func(l *LiveRunState) {
				l.Phase = "querying"
				l.PhaseLabel = fmt.Sprintf("查询 IYUU（%s 第 %d/%d 批）", srcName, batchNo, totalBatches)
				l.ProcessedBatches = batchNo - 1
				l.TotalBatches = totalBatches
			})

			srcByHash := make(map[string]seedSrc, len(chunk))
			hashes := make([]string, 0, len(chunk))
			for _, s := range chunk {
				lh := strings.ToLower(s.item.Hash)
				srcByHash[lh] = s
				hashes = append(hashes, lh)
			}

			seedMap, msg, code := iyuuCli.GetSeedInfo(ctx, hashes)
			if seedMap == nil {
				if code == 401 || code == 403 || strings.Contains(msg, "缺少token") {
					item.Status = "aborted"
					item.AbortReason = "auth"
					item.AbortMessage = "IYUU 鉴权失败：" + msg
					aborted = true
					break
				}
				if code == 404 {
					item.Status = "aborted"
					item.AbortReason = "empty"
					item.AbortMessage = "IYUU 未返回可辅种数据或无权限：" + msg
					aborted = true
					break
				}
				if code == 0 {
					continue
				}
				item.Status = "aborted"
				item.AbortReason = "api"
				item.AbortMessage = msg
				aborted = true
				break
			}

			p.setLive(func(l *LiveRunState) {
				l.Phase = "seeding"
				l.PhaseLabel = fmt.Sprintf("向 %s %s辅种", effTargetName, ternaryStr(dryRun, "模拟", "注入"))
			})

			for srcHash, cands := range seedMap {
				srcEntry := srcByHash[srcHash]
				for _, cand := range cands {
					if p.stopRequested.Load() || ctx.Err() != nil {
						stopped = true
						break
					}
					item.Counts.Total++
					targetHash := strings.ToLower(cand.InfoHash)
					if existingHashes[targetHash] {
						item.Counts.Exist++
						dlStat.Exist++
						continue
					}
					p.mu.RLock()
					_, okCached := p.caches.Success[targetHash]
					_, errCached := p.caches.Error[targetHash]
					retryBlk := p.retryBlockedLocked(targetHash, float64(time.Now().Unix()))
					p.mu.RUnlock()
					if okCached || errCached || retryBlk {
						item.Counts.Skipped++
						dlStat.Skipped++
						item.SkipReasons["缓存跳过"]++
						continue
					}

					iyuuSite, foundIYUU := iyuuCli.GetSite(ctx, cand.SID)
					if !foundIYUU {
						item.Counts.Skipped++
						dlStat.Skipped++
						item.SkipReasons["站点无模板"]++
						continue
					}
					matchedHost, hasHost := matchLocalHostSite(iyuuSite, hostSites)
					siteDomain := DomainBody(iyuuSite.BaseURL)
					if hasHost && matchedHost.Domain != "" {
						siteDomain = strings.ToLower(matchedHost.Domain)
					} else if iyuuSite.BaseURL != "" {
						siteDomain = strings.TrimPrefix(strings.ToLower(iyuuSite.BaseURL), "https://")
						siteDomain = strings.TrimPrefix(siteDomain, "http://")
						siteDomain = strings.Split(siteDomain, "/")[0]
					}
					siteName := iyuuSite.Nickname
					if hasHost && matchedHost.Name != "" {
						siteName = matchedHost.Name
					}
					if len(selectedSites) > 0 && hasHost && !selectedSites[strconv.FormatInt(matchedHost.ID, 10)] {
						continue
					}

					ov := p.findSiteOverride(siteDomain)
					if !hasHost && ov == nil {
						continue
					}

					p.mu.RLock()
					held := p.siteHeldLocked(siteDomain)
					downReason := p.siteDown[siteDomain]
					cdUntil := p.siteCooldown[siteDomain]
					reqCount := p.siteRoundCount[siteDomain]
					p.mu.RUnlock()
					if held {
						item.Counts.Skipped++
						item.SkipReasons["站点熔断中"]++
						continue
					}
					if downReason != "" {
						item.Counts.Skipped++
						item.SkipReasons["站点不可用"]++
						continue
					}
					if cdUntil.After(time.Now()) {
						item.Counts.Skipped++
						item.SkipReasons["流控冷却中"]++
						continue
					}
					if reqCount >= SiteRoundLimit {
						item.Counts.Skipped++
						item.SkipReasons["单站本轮限额"]++
						continue
					}

					item.Counts.RealTotal++
					p.mu.Lock()
					p.siteRoundCount[siteDomain]++
					p.mu.Unlock()

					savePath := srcEntry.item.SavePath
					if effTargetName != srcName {
						savePath = MapSavePath(savePath, srcCfg.SavePathMapFrom, srcCfg.SavePathMapTo)
						savePath = MapSavePath(savePath, effTargetCfg.SavePathMapFrom, effTargetCfg.SavePathMapTo)
					}
					tName := srcEntry.item.Name
					if tName == "" {
						tName = cand.Name
					}
					baseURL := siteBaseURL(matchedHost, ov)
					detailsURL := resolveURL(baseURL, strings.ReplaceAll(strings.ReplaceAll(nonEmpty(iyuuSite.DetailsPage, "details.php?id={id}&hit=1"), "{}", cand.TorrentID), "{id}", cand.TorrentID))

					if dryRun {
						item.Counts.Success++
						dlStat.Success++
						p.mu.Lock()
						p.appendRecordLocked(SeedRecord{
							ID:               randomHex(6),
							RunID:            runID,
							Timestamp:        p.nowStr(),
							Status:           "dry_run",
							TorrentName:      tName,
							SourceHash:       srcHash,
							TargetHash:       targetHash,
							SiteName:         siteName,
							SiteDomain:       siteDomain,
							SiteID:           FlexString(cand.SID),
							TorrentID:        FlexString(cand.TorrentID),
							DetailsURL:       detailsURL,
							SourceDownloader: srcName,
							TargetDownloader: effTargetName,
							DownloaderType:   effTargetCfg.Type,
							SavePath:         savePath,
							Category:         srcEntry.category,
							Tags:             p.effectiveTags(siteName),
							SizeBytes:        srcEntry.item.Size,
							SkipVerify:       cfg.SkipVerify,
							AutoStart:        cfg.AutoStart,
						})
						p.mu.Unlock()
						continue
					}

					candURLs, needsCookie, lerr, isCred := p.resolveCandidateTorrentURLs(ctx, matchedHost, ov, iyuuSite, cand)
					if len(candURLs) == 0 {
						p.recordFailure(runID, &item, &dlStat, siteName, siteDomain, cand, tName, srcHash, srcName, effTargetName, effTargetCfg.Type, savePath, srcEntry.category, srcEntry.item.Size, detailsURL, "link", lerr, "", MaskURL(iyuuSite.DownloadPage), 0, isCred, true)
						continue
					}

					var torrentBytes []byte
					var actualHash, lastErr, lastDetail, usedURL string
					var lastStatus int
					for _, u := range candURLs {
						usedURL = u
						raw, derr, detail, st := p.fetchTorrentBinary(ctx, matchedHost, u, needsCookie)
						if len(raw) == 0 {
							lastErr, lastDetail, lastStatus = derr, detail, st
							continue
						}
						ih, herr := TorrentInfoHash(raw)
						if herr != nil {
							lastErr, lastDetail, lastStatus = derr, herr.Error(), st
							continue
						}
						torrentBytes = raw
						actualHash = ih
						break
					}
					if len(torrentBytes) == 0 {
						cred := lastStatus == 401 || lastStatus == 403
						p.recordFailure(runID, &item, &dlStat, siteName, siteDomain, cand, tName, srcHash, srcName, effTargetName, effTargetCfg.Type, savePath, srcEntry.category, srcEntry.item.Size, detailsURL, "download_torrent", nonEmpty(lastErr, "下载种子失败"), lastDetail, MaskURL(usedURL), lastStatus, cred, true)
						continue
					}

					tags := p.effectiveTags(siteName)
					addedHash, isDup, aerr := effTargetClient.AddTorrent(ctx, torrentBytes, AddTorrentOptions{
						SavePath:      savePath,
						Category:      srcEntry.category,
						Tags:          tags,
						SkipChecking:  cfg.SkipVerify,
						Paused:        !cfg.AutoStart,
						ReuseSavePath: cfg.ReuseSavePath,
					})
					if aerr != nil {
						p.recordFailure(runID, &item, &dlStat, siteName, siteDomain, cand, tName, srcHash, srcName, effTargetName, effTargetCfg.Type, savePath, srcEntry.category, srcEntry.item.Size, detailsURL, "downloader_add", aerr.Error(), "", "", 0, false, false)
						continue
					}
					if addedHash == "" {
						addedHash = actualHash
					}
					if isDup {
						item.Counts.Exist++
						dlStat.Exist++
						existingHashes[addedHash] = true
						continue
					}

					recheckState := "queued"
					if !cfg.SkipVerify {
						_ = effTargetClient.RecheckTorrents(ctx, []string{addedHash})
						recheckState = "rechecking"
					} else if cfg.AutoStart {
						_ = effTargetClient.StartTorrents(ctx, []string{addedHash})
						recheckState = "seeding"
					} else {
						recheckState = "paused_manual"
					}
					if recheckState == "queued" || recheckState == "rechecking" {
						p.addRecheckQueue(effTargetName, addedHash)
					}

					existingHashes[targetHash] = true
					existingHashes[addedHash] = true
					item.Counts.Success++
					dlStat.Success++

					p.mu.Lock()
					p.siteOK[siteDomain] = true
					delete(p.siteFailStreak, siteDomain)
					stEntry := p.siteStatus[siteDomain]
					stEntry.Domain = siteDomain
					stEntry.Name = siteName
					stEntry.Health = "ok"
					stEntry.FailRounds = 0
					stEntry.HoldUntil = 0
					stEntry.TotalSuccess++
					stEntry.LastSuccessAt = p.nowStr()
					stEntry.RoundSeq = roundSeq
					stEntry.UpdatedAt = p.nowStr()
					p.siteStatus[siteDomain] = stEntry

					delete(p.caches.PermanentError, targetHash)
					delete(p.caches.Error, targetHash)
					p.caches.Success[targetHash] = CacheEntry{Last: float64(time.Now().Unix())}
					p.appendRecordLocked(SeedRecord{
						ID:               randomHex(6),
						RunID:            runID,
						Timestamp:        p.nowStr(),
						Status:           "success",
						TorrentName:      tName,
						SourceHash:       srcHash,
						TargetHash:       targetHash,
						ActualHash:       addedHash,
						Repacked:         actualHash != "" && actualHash != targetHash,
						SiteName:         siteName,
						SiteDomain:       siteDomain,
						SiteID:           FlexString(cand.SID),
						TorrentID:        FlexString(cand.TorrentID),
						DetailsURL:       detailsURL,
						SourceDownloader: srcName,
						TargetDownloader: effTargetName,
						DownloaderType:   effTargetCfg.Type,
						SavePath:         savePath,
						Category:         srcEntry.category,
						Tags:             tags,
						SizeBytes:        srcEntry.item.Size,
						SkipVerify:       cfg.SkipVerify,
						AutoStart:        cfg.AutoStart,
						RecheckState:     recheckState,
					})
					p.mu.Unlock()
				}
				if stopped {
					break
				}
			}
			p.setLive(func(l *LiveRunState) {
				l.ProcessedBatches = batchNo
				l.Counts = item.Counts
			})
			if stopped || aborted {
				break
			}
		}
		item.Downloaders = append(item.Downloaders, dlStat)
	}

	if stopped {
		item.Status = "stopped"
	}

	// Escalate site-level failures into cross-round circuit breaker holds.
	p.escalateSiteFailures(&item)

	return p.finalizeRun(ctx, startTime, item)
}

func (p *IYUUAutoSeedPlugin) recordFailure(runID string, item *RunHistoryItem, dlStat *RunDownloaderStat,
	siteName, siteDomain string, cand IYUUSeedCandidate, tName, srcHash, srcDL, targetDL, dlType, savePath, category string, sizeBytes int64,
	detailsURL, stage, reason, detail, maskedURL string, code int, isCred, siteBased bool) {

	item.Counts.Fail++
	dlStat.Fail++
	item.SiteFailCount[siteName]++
	targetHash := strings.ToLower(cand.InfoHash)
	nowF := float64(time.Now().Unix())
	brief := RedactReason(reason)
	if code > 0 {
		brief = fmt.Sprintf("HTTP %d", code)
	}

	recStatus := "fail_temp"
	tries, maxR := 0, 0
	p.mu.Lock()
	switch {
	case !siteBased:
		recStatus = "fail_downloader"
		p.caches.Error[targetHash] = CacheEntry{Last: nowF}
	case isCred || code == 401 || code == 403:
		recStatus = "fail_credential"
		p.caches.Error[targetHash] = CacheEntry{Last: nowF}
		p.siteDown[siteDomain] = "credential"
	case code == 429:
		recStatus = "fail_temp"
		p.siteCooldown[siteDomain] = time.Now().Add(30 * time.Second)
		p.caches.Error[targetHash] = CacheEntry{Last: nowF}
	case code >= 500 && code <= 599:
		recStatus = "fail_temp"
		p.siteFailStreak[siteDomain]++
		if p.siteFailStreak[siteDomain] >= SiteFailStreakMax {
			p.siteDown[siteDomain] = "server"
		}
		p.caches.Error[targetHash] = CacheEntry{Last: nowF}
	case strings.Contains(reason, "SiteFetch 当前以 UTF-8"):
		// Do not permanently kill torrents for a host transport limitation.
		recStatus = "fail_temp"
		p.caches.Error[targetHash] = CacheEntry{Last: nowF}
	default:
		prev := p.caches.PermanentError[targetHash]
		tries = prev.Tries + 1
		maxR = SiteMissingMaxTry
		if tries >= maxR {
			recStatus = "fail_dead"
			p.caches.PermanentError[targetHash] = CacheEntry{Tries: 0, Max: 0, Last: nowF}
			item.Counts.Dead++
		} else {
			recStatus = "fail_retry"
			p.caches.PermanentError[targetHash] = CacheEntry{Tries: tries, Max: maxR, Last: nowF}
			item.Counts.Cached++
		}
	}

	stEntry := p.siteStatus[siteDomain]
	stEntry.Domain = siteDomain
	stEntry.Name = siteName
	stEntry.TotalFail++
	stEntry.LastFailAt = p.nowStr()
	stEntry.LastError = RedactReason(reason)
	if isCred || code == 401 || code == 403 {
		stEntry.Health = "credential"
	} else if code == 429 {
		stEntry.Health = "rate_limited"
	} else if p.siteDown[siteDomain] != "" {
		stEntry.Health = "down"
	}
	stEntry.RoundSeq = p.roundSeq
	stEntry.UpdatedAt = p.nowStr()
	p.siteStatus[siteDomain] = stEntry

	p.appendRecordLocked(SeedRecord{
		ID:               randomHex(6),
		RunID:            runID,
		Timestamp:        p.nowStr(),
		Status:           recStatus,
		TorrentName:      tName,
		SourceHash:       srcHash,
		TargetHash:       targetHash,
		SiteName:         siteName,
		SiteDomain:       siteDomain,
		SiteID:           FlexString(cand.SID),
		TorrentID:        FlexString(cand.TorrentID),
		DetailsURL:       detailsURL,
		SourceDownloader: srcDL,
		TargetDownloader: targetDL,
		DownloaderType:   dlType,
		SavePath:         savePath,
		Category:         category,
		SizeBytes:        sizeBytes,
		ErrorStage:       stage,
		ErrorCode:        FlexInt(code),
		ErrorBrief:       brief,
		ErrorReason:      RedactReason(reason),
		ErrorDetail:      RedactReason(detail),
		MaskedURL:        maskedURL,
		RetryTries:       tries,
		RetryMax:         maxR,
	})
	p.mu.Unlock()
}

func (p *IYUUAutoSeedPlugin) escalateSiteFailures(item *RunHistoryItem) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for dom := range p.siteDown {
		st := p.siteStatus[dom]
		st.Domain = dom
		st.FailRounds++
		st.RoundSeq = p.roundSeq
		if st.FailRounds >= SiteHoldAfterRnds {
			shift := st.FailRounds - SiteHoldAfterRnds
			if shift > 3 {
				shift = 3
			}
			hold := 1 << shift
			if hold > SiteHoldSkipMax {
				hold = SiteHoldSkipMax
			}
			st.HoldUntil = p.roundSeq + hold + 1
			st.Health = "held"
			item.HoldNotices = append(item.HoldNotices, fmt.Sprintf("%s（连续 %d 轮，跳过后续 %d 轮）", dom, st.FailRounds, hold))
		}
		p.siteStatus[dom] = st
	}
}

func (p *IYUUAutoSeedPlugin) finalizeRun(ctx context.Context, startTime time.Time, item RunHistoryItem) RunHistoryItem {
	item.FinishedAt = p.nowStr()
	item.DurationSec = float64(time.Since(startTime).Milliseconds()) / 1000.0

	p.mu.Lock()
	p.runHistory = append([]RunHistoryItem{item}, p.runHistory...)
	if len(p.runHistory) > MaxRunHistory {
		p.runHistory = p.runHistory[:MaxRunHistory]
	}
	p.live = LiveRunState{Phase: "idle", PhaseLabel: "空闲"}
	shouldNotify := p.cfg.Notify && !item.DryRun && (item.Counts.Success > 0 || item.Counts.Fail > 0 || item.Status == "aborted")
	p.mu.Unlock()

	p.persistCaches(ctx)
	p.persistRecordsAndSites(ctx)
	p.persistRunHistory(ctx)

	if shouldNotify && p.host != nil {
		title := "【IYUU自动辅种任务完成】"
		if item.Status == "aborted" {
			title = "【IYUU自动辅种任务中止】"
		}
		text := fmt.Sprintf("可辅种总数：%d\n实际处理：%d\n已存在：%d\n成功：%d\n失败：%d（失效 %d，待重试 %d）",
			item.Counts.Total, item.Counts.RealTotal, item.Counts.Exist, item.Counts.Success, item.Counts.Fail, item.Counts.Dead, item.Counts.Cached)
		if item.AbortMessage != "" {
			text += "\n原因：" + item.AbortMessage
		}
		if len(item.HoldNotices) > 0 {
			text += "\n熔断站点：" + strings.Join(item.HoldNotices, "、")
		}
		_, _ = p.host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
			MType: "SiteMessage",
			Title: title,
			Text:  text,
		})
	}
	return item
}

func (p *IYUUAutoSeedPlugin) addRecheckQueue(dlName, hash string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	list := p.recheckQ[dlName]
	for _, h := range list {
		if h == hash {
			return
		}
	}
	p.recheckQ[dlName] = append(list, hash)
}

func (p *IYUUAutoSeedPlugin) runRecheck(ctx context.Context) int {
	p.mu.RLock()
	snapshot := make(map[string][]string, len(p.recheckQ))
	for k, v := range p.recheckQ {
		if len(v) > 0 {
			snapshot[k] = append([]string(nil), v...)
		}
	}
	p.mu.RUnlock()

	remaining := 0
	for dlName, hashes := range snapshot {
		cfg, ok := p.findDownloaderConfig(dlName)
		if !ok {
			remaining += len(hashes)
			continue
		}
		cli, err := p.dlFactory(cfg)
		if err != nil {
			remaining += len(hashes)
			continue
		}
		items, err := cli.ListTorrents(ctx, hashes)
		if err != nil {
			remaining += len(hashes)
			continue
		}
		var toStart, finished []string
		for _, it := range items {
			if it.CanSeed {
				toStart = append(toStart, it.Hash)
				finished = append(finished, it.Hash)
			} else if it.IsSeeding {
				finished = append(finished, it.Hash)
			}
		}
		if len(toStart) > 0 {
			_ = cli.StartTorrents(ctx, toStart)
		}
		finSet := make(map[string]bool, len(finished))
		for _, h := range finished {
			finSet[strings.ToLower(h)] = true
		}
		p.mu.Lock()
		var left []string
		for _, h := range p.recheckQ[dlName] {
			if !finSet[strings.ToLower(h)] {
				left = append(left, h)
			}
		}
		p.recheckQ[dlName] = left
		remaining += len(left)
		if len(finished) > 0 {
			for i := range p.records {
				if p.records[i].Status == "success" && (finSet[strings.ToLower(p.records[i].ActualHash)] || finSet[strings.ToLower(p.records[i].TargetHash)]) {
					p.records[i].RecheckState = "seeding"
				}
			}
		}
		p.mu.Unlock()
	}
	p.persistRecordsAndSites(ctx)
	return remaining
}

// ---------------- Action & Proxy HTTP Routing ----------------

func (p *IYUUAutoSeedPlugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	if req == nil {
		return pluginsdk.Fail("无效请求")
	}
	switch req.Action {
	case "/run":
		res := p.runAutoSeed(ctx, "cron", false, false)
		return pluginsdk.OK(res, "辅种任务已执行")
	case "/status":
		return pluginsdk.OK(p.buildStatusPayload(ctx))
	default:
		return &pluginsdk.ActionResponse{StatusCode: http.StatusNotFound, ContentType: "application/json; charset=utf-8", Body: []byte(`{"success":false,"message":"unknown action"}`)}
	}
}

func (p *IYUUAutoSeedPlugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	path := r.URL.Path

	switch {
	case path == "/status" && r.Method == http.MethodGet:
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Data: p.buildStatusPayload(ctx)})

	case path == "/config" && r.Method == http.MethodGet:
		p.mu.RLock()
		cfg := p.maskedConfigLocked()
		p.mu.RUnlock()
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Data: cfg})

	case path == "/config" && (r.Method == http.MethodPut || r.Method == http.MethodPost):
		var body map[string]any
		if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&body); err != nil {
			writeJSONResp(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: "配置 JSON 格式无效"})
			return
		}
		p.applyConfigMap(ctx, body)
		p.persistSecrets(ctx)
		p.persistConfig(ctx)
		p.mu.RLock()
		cfg := p.maskedConfigLocked()
		p.mu.RUnlock()
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Message: "配置已保存", Data: cfg})

	case path == "/records" && r.Method == http.MethodGet:
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Data: p.queryRecords(r)})

	case path == "/records/clear" && r.Method == http.MethodPost:
		var body struct {
			Scope string `json:"scope"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
		removed := p.clearRecords(ctx, body.Scope)
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Message: fmt.Sprintf("已清理 %d 条记录", removed), Data: map[string]int{"removed": removed}})

	case path == "/runs" && r.Method == http.MethodGet:
		limit := clampInt(atoiDefault(r.URL.Query().Get("limit"), MaxRunHistory), 1, MaxRunHistory)
		p.mu.RLock()
		n := len(p.runHistory)
		if n > limit {
			n = limit
		}
		items := append([]RunHistoryItem(nil), p.runHistory[:n]...)
		p.mu.RUnlock()
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Data: map[string]any{"items": items, "total": len(items)}})

	case path == "/sites" && r.Method == http.MethodGet:
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Data: map[string]any{"items": p.buildSiteList(ctx)}})

	case path == "/site/unhold" && r.Method == http.MethodPost:
		var body struct {
			Domain string `json:"domain"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
		p.unholdSite(ctx, body.Domain)
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Message: "已解除站点熔断与冷却状态"})

	case path == "/site/test" && r.Method == http.MethodPost:
		p.handleSiteTest(w, r)

	case path == "/downloader/test" && r.Method == http.MethodPost:
		p.handleDownloaderTest(w, r)

	case path == "/recheck" && r.Method == http.MethodGet:
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Data: p.buildRecheckList()})

	case path == "/recheck" && r.Method == http.MethodPost:
		left := p.runRecheck(ctx)
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Message: fmt.Sprintf("已完成校验检查，剩余 %d 项", left), Data: p.buildRecheckList()})

	case path == "/caches" && r.Method == http.MethodGet:
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Data: p.queryCaches(r)})

	case path == "/cache/clear" && r.Method == http.MethodPost:
		var body struct {
			Scope    string `json:"scope"`
			InfoHash string `json:"info_hash"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
		removed, msg := p.clearCache(ctx, body.Scope, body.InfoHash)
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Message: msg, Data: map[string]any{"removed": removed, "counts": p.cacheCounts()}})

	case path == "/run" && r.Method == http.MethodPost:
		var body struct {
			ClearCache bool `json:"clear_cache"`
			DryRun     bool `json:"dry_run"`
			Sync       bool `json:"sync"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
		if p.running.Load() {
			writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: false, Message: "已有辅种任务正在运行中"})
			return
		}
		p.mu.RLock()
		hasTok := p.secrets.Token != ""
		p.mu.RUnlock()
		if !hasTok {
			writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: false, Message: "请先配置 IYUU Token"})
			return
		}
		if body.Sync {
			res := p.runAutoSeed(ctx, "manual", body.DryRun, body.ClearCache)
			writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Message: "任务完成", Data: res})
			return
		}
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			bg, cancel := context.WithTimeout(p.bgCtx, 30*time.Minute)
			defer cancel()
			p.runAutoSeed(bg, "manual", body.DryRun, body.ClearCache)
		}()
		msg := "已启动 IYUU 自动辅种任务"
		if body.DryRun {
			msg = "已启动模拟运行（Dry-Run）"
		} else if body.ClearCache {
			msg = "已清空缓存并启动辅种任务"
		}
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Message: msg})

	case path == "/stop" && r.Method == http.MethodPost:
		if !p.running.Load() {
			writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Message: "当前没有运行中的辅种任务"})
			return
		}
		p.stopRequested.Store(true)
		p.setLive(func(l *LiveRunState) { l.PhaseLabel = "正在安全停止…" })
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Message: "已发送停止信号"})

	case path == "/iyuu/test" && r.Method == http.MethodPost:
		p.handleIYUUTest(w, r)

	default:
		writeJSONResp(w, http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "未找到代理端点: " + path})
	}
}

func (p *IYUUAutoSeedPlugin) handleIYUUTest(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token string `json:"token"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
	tok := strings.TrimSpace(body.Token)
	if tok == "" || tok == SecretKeepSentinel {
		p.mu.RLock()
		tok = p.secrets.Token
		p.mu.RUnlock()
	}
	cli := NewIYUUClient(tok, p.httpClient)
	if p.iyuu != nil {
		cli.apiBase = p.iyuu.apiBase
	}
	ok, msg, sites := cli.TestConnection(r.Context())
	if !ok {
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: false, Message: msg, Data: map[string]int{"iyuu_sites": 0, "matched_sites": 0}})
		return
	}
	var hostSites []pluginsdk.SiteSummary
	if p.host != nil {
		hostSites, _ = p.host.ListSites(r.Context())
	}
	matched := 0
	for _, hs := range hostSites {
		if _, found := MatchIYUUSite(hs.Name, hs.Domain, "", sites); found {
			matched++
		}
	}
	writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{
		Success: true,
		Message: fmt.Sprintf("连接成功！IYUU 支持 %d 个站点，匹配本机 %d/%d 个站点", len(sites), matched, len(hostSites)),
		Data:    map[string]int{"iyuu_sites": len(sites), "matched_sites": matched, "local_sites": len(hostSites)},
	})
}

func (p *IYUUAutoSeedPlugin) handleDownloaderTest(w http.ResponseWriter, r *http.Request) {
	var dc DownloaderConfig
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&dc); err != nil {
		writeJSONResp(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: "JSON 无效"})
		return
	}
	p.mu.RLock()
	for _, prev := range p.secrets.Downloaders {
		if strings.EqualFold(prev.Name, dc.Name) {
			if dc.Password == SecretKeepSentinel {
				dc.Password = prev.Password
			}
			if dc.APIKey == SecretKeepSentinel {
				dc.APIKey = prev.APIKey
			}
			break
		}
	}
	p.mu.RUnlock()

	cli, err := p.dlFactory(dc)
	if err != nil {
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: false, Message: err.Error()})
		return
	}
	ver, err := cli.Test(r.Context())
	if err != nil {
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: false, Message: err.Error()})
		return
	}
	items, _ := cli.ListTorrents(r.Context(), nil)
	writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{
		Success: true,
		Message: fmt.Sprintf("连接成功（%s %s，共 %d 个任务）", cli.Type(), ver, len(items)),
		Data:    map[string]any{"version": ver, "torrents": len(items)},
	})
}

func (p *IYUUAutoSeedPlugin) handleSiteTest(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SiteID int64  `json:"site_id"`
		Domain string `json:"domain"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
	if body.SiteID <= 0 {
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: false, Message: "缺少宿主 site_id"})
		return
	}
	resp, err := p.fetchSiteText(r.Context(), body.SiteID, "", http.MethodGet, "", nil)
	dom := strings.ToLower(strings.TrimSpace(body.Domain))
	if err != nil {
		p.mu.Lock()
		if dom != "" {
			st := p.siteStatus[dom]
			st.Domain = dom
			st.Health = "down"
			st.ProbeNote = RedactReason(err.Error())
			st.LastError = st.ProbeNote
			st.UpdatedAt = p.nowStr()
			p.siteStatus[dom] = st
		}
		p.mu.Unlock()
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: false, Message: "探测失败：" + RedactReason(err.Error())})
		return
	}
	ok := resp.StatusCode >= 200 && resp.StatusCode < 400 && !cfChalRe.MatchString(resp.Body)
	note := fmt.Sprintf("HTTP %d", resp.StatusCode)
	if cfChalRe.MatchString(resp.Body) {
		note = "Cloudflare 人机校验拦截"
	}
	p.mu.Lock()
	if dom != "" {
		st := p.siteStatus[dom]
		st.Domain = dom
		st.ProbeNote = note
		if ok {
			st.Health = "ok"
			delete(p.siteDown, dom)
		} else {
			st.Health = "down"
			st.LastError = note
		}
		st.UpdatedAt = p.nowStr()
		p.siteStatus[dom] = st
	}
	p.mu.Unlock()
	writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: ok, Message: fmt.Sprintf("%s：%s", dom, note), Data: map[string]any{"healthy": ok, "note": note}})
}

func (p *IYUUAutoSeedPlugin) buildStatusPayload(ctx context.Context) map[string]any {
	p.mu.RLock()
	cfg := p.cfg
	hasTok := p.secrets.Token != ""
	live := p.live
	var latest *RunHistoryItem
	if len(p.runHistory) > 0 {
		cp := p.runHistory[0]
		latest = &cp
	}
	recCount := len(p.records)
	recOK := 0
	for _, r := range p.records {
		if r.Status == "success" {
			recOK++
		}
	}
	recheckPending := 0
	for _, v := range p.recheckQ {
		recheckPending += len(v)
	}
	var recent []SeedRecord
	if len(p.records) > 8 {
		recent = append([]SeedRecord(nil), p.records[:8]...)
	} else {
		recent = append([]SeedRecord(nil), p.records...)
	}
	dlCount := len(p.secrets.Downloaders)
	dls := make([]map[string]any, 0, dlCount)
	for _, d := range p.secrets.Downloaders {
		dls = append(dls, map[string]any{
			"name":            d.Name,
			"type":            d.Type,
			"enabled":         d.Enabled,
			"is_split_target": cfg.AutoDownloader != "" && d.Name == cfg.AutoDownloader,
			"recheck_pending": len(p.recheckQ[d.Name]),
		})
	}
	p.mu.RUnlock()

	var hostDLs []pluginsdk.DownloaderSnapshot
	if p.host != nil {
		hostDLs, _ = p.host.ListDownloaders(ctx)
	}
	sites := p.buildSiteList(ctx)
	okSites, warnSites := 0, 0
	for _, s := range sites {
		switch s["health"] {
		case "ok":
			okSites++
		case "down", "credential", "held", "rate_limited":
			warnSites++
		}
	}

	return map[string]any{
		"enabled":         cfg.Enabled,
		"configured":      hasTok && dlCount > 0,
		"has_token":       hasTok,
		"cron":            cfg.Cron,
		"split_mode":      cfg.AutoDownloader != "",
		"auto_downloader": cfg.AutoDownloader,
		"running":         p.running.Load(),
		"recheck_pending": recheckPending,
		"live":            live,
		"latest_run":      latest,
		"recent_summary":  map[string]int{"total": recCount, "success": recOK, "fail": recCount - recOK},
		"recent_records":  recent,
		"downloaders":     dls,
		"host_downloader_count": len(hostDLs),
		"cache_counts":    p.cacheCounts(),
		"site_summary":    map[string]int{"total": len(sites), "ok": okSites, "warning": warnSites},
		"capabilities": map[string]any{
			"host_downloader_add":      false,
			"site_fetch_binary_safe":   false,
			"note": "Neo-Go /host/v1/* 暂未提供下载器添加接口，请在「下载器与站点」配置直连 qB/Tr/rTorrent 端点；宿主 SiteFetch 以 UTF-8 JSON 字符串返回响应可能破坏二进制 .torrent，建议使用 API/passkey/rss_key 覆盖项走直下签名链接。",
		},
	}
}

func (p *IYUUAutoSeedPlugin) buildSiteList(ctx context.Context) []map[string]any {
	var hostSites []pluginsdk.SiteSummary
	if p.host != nil {
		hostSites, _ = p.host.ListSites(ctx)
	}
	p.mu.RLock()
	iyuuCli := p.iyuu
	iyuuSites := map[string]IYUUSite{}
	if iyuuCli != nil {
		iyuuSites = iyuuCli.GetCachedSites()
	}
	statusCopy := make(map[string]SiteStatusEntry, len(p.siteStatus))
	for k, v := range p.siteStatus {
		statusCopy[k] = v
	}
	roundSeq := p.roundSeq
	p.mu.RUnlock()
	if len(iyuuSites) == 0 && iyuuCli != nil {
		iyuuSites = iyuuCli.GetAllSites(ctx)
	}

	out := make([]map[string]any, 0, len(hostSites))
	seen := make(map[string]bool)
	for _, hs := range hostSites {
		dom := strings.ToLower(strings.TrimSpace(hs.Domain))
		seen[dom] = true
		st := statusCopy[dom]
		matched, isMatched := MatchIYUUSite(hs.Name, dom, "", iyuuSites)
		holdRemain := st.HoldUntil - roundSeq
		if holdRemain < 0 {
			holdRemain = 0
		}
		health := st.Health
		if health == "" {
			health = "unknown"
		}
		if holdRemain > 0 {
			health = "held"
		}
		out = append(out, map[string]any{
			"id":                    hs.ID,
			"name":                  hs.Name,
			"domain":                dom,
			"enabled":               hs.Enabled,
			"iyuu_matched":          isMatched,
			"iyuu_sid":              matched.ID,
			"health":                health,
			"probe_note":            st.ProbeNote,
			"fail_rounds":           st.FailRounds,
			"hold_remaining_rounds": holdRemain,
			"total_success":         st.TotalSuccess,
			"total_fail":            st.TotalFail,
			"last_success_at":       st.LastSuccessAt,
			"last_fail_at":          st.LastFailAt,
			"last_error":            st.LastError,
		})
	}
	for dom, st := range statusCopy {
		if seen[dom] {
			continue
		}
		holdRemain := st.HoldUntil - roundSeq
		if holdRemain < 0 {
			holdRemain = 0
		}
		out = append(out, map[string]any{
			"id":                    0,
			"name":                  nonEmpty(st.Name, dom),
			"domain":                dom,
			"enabled":               true,
			"iyuu_matched":          false,
			"health":                nonEmpty(st.Health, "unknown"),
			"probe_note":            st.ProbeNote,
			"fail_rounds":           st.FailRounds,
			"hold_remaining_rounds": holdRemain,
			"total_success":         st.TotalSuccess,
			"total_fail":            st.TotalFail,
			"last_error":            st.LastError,
		})
	}
	return out
}

func (p *IYUUAutoSeedPlugin) unholdSite(ctx context.Context, domain string) {
	dom := strings.ToLower(strings.TrimSpace(domain))
	p.mu.Lock()
	if dom != "" {
		st := p.siteStatus[dom]
		st.FailRounds = 0
		st.HoldUntil = 0
		if st.Health == "held" || st.Health == "down" || st.Health == "rate_limited" {
			st.Health = "unknown"
		}
		st.LastError = ""
		p.siteStatus[dom] = st
		delete(p.siteDown, dom)
		delete(p.siteFailStreak, dom)
		delete(p.siteCooldown, dom)
	} else {
		for k, st := range p.siteStatus {
			st.FailRounds = 0
			st.HoldUntil = 0
			if st.Health == "held" || st.Health == "down" || st.Health == "rate_limited" {
				st.Health = "unknown"
			}
			p.siteStatus[k] = st
		}
		p.siteDown = make(map[string]string)
		p.siteFailStreak = make(map[string]int)
		p.siteCooldown = make(map[string]time.Time)
	}
	p.mu.Unlock()
	p.persistRecordsAndSites(ctx)
}

func (p *IYUUAutoSeedPlugin) queryRecords(r *http.Request) map[string]any {
	q := r.URL.Query()
	statusF := strings.TrimSpace(q.Get("status"))
	if statusF == "" {
		statusF = "all"
	}
	dlF := strings.TrimSpace(q.Get("downloader"))
	siteF := strings.TrimSpace(q.Get("site"))
	kw := strings.ToLower(strings.TrimSpace(q.Get("keyword")))
	page := clampInt(atoiDefault(q.Get("page"), 1), 1, 10000)
	pageSize := clampInt(atoiDefault(q.Get("page_size"), 30), 5, 200)

	p.mu.RLock()
	all := append([]SeedRecord(nil), p.records...)
	p.mu.RUnlock()

	dlSet, siteSet := make(map[string]bool), make(map[string]bool)
	var filtered []SeedRecord
	counts := map[string]int{"all": 0, "success": 0, "failed": 0}
	for _, rec := range all {
		if rec.TargetDownloader != "" {
			dlSet[rec.TargetDownloader] = true
		}
		if rec.SiteName != "" {
			siteSet[rec.SiteName] = true
		}
		if dlF != "" && rec.TargetDownloader != dlF && rec.SourceDownloader != dlF {
			continue
		}
		if siteF != "" && rec.SiteName != siteF {
			continue
		}
		if kw != "" {
			hay := strings.ToLower(rec.TorrentName + " " + rec.SourceHash + " " + rec.TargetHash + " " + rec.ActualHash + " " + rec.SiteName + " " + rec.ErrorReason + " " + rec.ErrorDetail)
			if !strings.Contains(hay, kw) {
				continue
			}
		}
		counts["all"]++
		if rec.Status == "success" || rec.Status == "dry_run" {
			counts["success"]++
		} else {
			counts["failed"]++
		}
		switch statusF {
		case "success":
			if rec.Status != "success" && rec.Status != "dry_run" {
				continue
			}
		case "failed":
			if rec.Status == "success" || rec.Status == "dry_run" {
				continue
			}
		case "fail_retry", "fail_dead", "fail_temp", "fail_downloader", "fail_credential":
			if rec.Status != statusF {
				continue
			}
		}
		filtered = append(filtered, rec)
	}
	total := len(filtered)
	start := (page - 1) * pageSize
	if start > total {
		start = total
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	return map[string]any{
		"items":     filtered[start:end],
		"total":     total,
		"page":      page,
		"page_size": pageSize,
		"counts":    counts,
		"filters": map[string][]string{
			"downloaders": sortedKeys(dlSet),
			"sites":       sortedKeys(siteSet),
		},
	}
}

func (p *IYUUAutoSeedPlugin) clearRecords(ctx context.Context, scope string) int {
	p.mu.Lock()
	before := len(p.records)
	switch scope {
	case "failed":
		var kept []SeedRecord
		for _, r := range p.records {
			if r.Status == "success" {
				kept = append(kept, r)
			}
		}
		p.records = kept
	case "success":
		var kept []SeedRecord
		for _, r := range p.records {
			if r.Status != "success" {
				kept = append(kept, r)
			}
		}
		p.records = kept
	default:
		p.records = nil
	}
	removed := before - len(p.records)
	p.mu.Unlock()
	p.persistRecordsAndSites(ctx)
	return removed
}

func (p *IYUUAutoSeedPlugin) cacheCounts() map[string]int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	retry, dead := 0, 0
	for _, e := range p.caches.PermanentError {
		if e.Max <= 0 || e.Tries >= e.Max {
			dead++
		} else {
			retry++
		}
	}
	return map[string]int{
		"success":    len(p.caches.Success),
		"retry":      retry,
		"dead":       dead,
		"temp_error": len(p.caches.Error),
		"total":      len(p.caches.Success) + len(p.caches.Error) + len(p.caches.PermanentError),
	}
}

func (p *IYUUAutoSeedPlugin) queryCaches(r *http.Request) map[string]any {
	ctype := nonEmpty(r.URL.Query().Get("cache_type"), "retry")
	kw := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("keyword")))
	p.mu.RLock()
	var rows []map[string]any
	add := func(h, bucket string, e CacheEntry) {
		m := p.cacheMeta[h]
		if kw != "" && !strings.Contains(strings.ToLower(h+" "+m.TorrentName+" "+m.SiteName+" "+m.ErrorReason), kw) {
			return
		}
		rows = append(rows, map[string]any{
			"hash":         h,
			"bucket":       bucket,
			"tries":        e.Tries,
			"max":          e.Max,
			"torrent_name": m.TorrentName,
			"site_name":    m.SiteName,
			"error_brief":  m.ErrorBrief,
			"error_reason": m.ErrorReason,
			"updated_at":   m.UpdatedAt,
		})
	}
	switch ctype {
	case "retry", "dead":
		for h, e := range p.caches.PermanentError {
			isDead := e.Max <= 0 || e.Tries >= e.Max
			if ctype == "dead" && isDead {
				add(h, "dead", e)
			} else if ctype == "retry" && !isDead {
				add(h, "retry", e)
			}
		}
	case "temp_error":
		for h, e := range p.caches.Error {
			add(h, "temp_error", e)
		}
	case "success":
		for h, e := range p.caches.Success {
			add(h, "success", e)
		}
	}
	p.mu.RUnlock()
	if rows == nil {
		rows = []map[string]any{}
	}
	return map[string]any{"counts": p.cacheCounts(), "items": rows, "total": len(rows)}
}

func (p *IYUUAutoSeedPlugin) clearCache(ctx context.Context, scope, infoHash string) (int, string) {
	infoHash = strings.ToLower(strings.TrimSpace(infoHash))
	p.mu.Lock()
	removed := 0
	if infoHash != "" {
		if _, ok := p.caches.PermanentError[infoHash]; ok {
			delete(p.caches.PermanentError, infoHash)
			removed++
		}
		if _, ok := p.caches.Error[infoHash]; ok {
			delete(p.caches.Error, infoHash)
			removed++
		}
		if _, ok := p.caches.Success[infoHash]; ok {
			delete(p.caches.Success, infoHash)
			removed++
		}
		p.mu.Unlock()
		p.persistCaches(ctx)
		if removed > 0 {
			return removed, "已移出辅种缓存，下轮将重新尝试"
		}
		return 0, "该种子当前不在缓存中"
	}
	switch scope {
	case "success":
		removed = len(p.caches.Success)
		p.caches.Success = make(map[string]CacheEntry)
	case "temp_error", "error":
		removed = len(p.caches.Error)
		p.caches.Error = make(map[string]CacheEntry)
	case "retry":
		for h, e := range p.caches.PermanentError {
			if e.Max > 0 && e.Tries < e.Max {
				delete(p.caches.PermanentError, h)
				removed++
			}
		}
	case "dead":
		for h, e := range p.caches.PermanentError {
			if e.Max <= 0 || e.Tries >= e.Max {
				delete(p.caches.PermanentError, h)
				removed++
			}
		}
	default:
		removed = len(p.caches.Success) + len(p.caches.Error) + len(p.caches.PermanentError)
		p.caches = emptyCacheBuckets()
		p.cacheMeta = make(map[string]CacheMetaEntry)
	}
	p.mu.Unlock()
	p.persistCaches(ctx)
	return removed, fmt.Sprintf("已清理 %d 条缓存", removed)
}

func (p *IYUUAutoSeedPlugin) buildRecheckList() map[string]any {
	p.mu.RLock()
	defer p.mu.RUnlock()
	var items []map[string]any
	for dl, hashes := range p.recheckQ {
		for _, h := range hashes {
			m := p.cacheMeta[h]
			items = append(items, map[string]any{
				"downloader": dl,
				"hash":       h,
				"name":       nonEmpty(m.TorrentName, h),
				"site_name":  m.SiteName,
			})
		}
	}
	if items == nil {
		items = []map[string]any{}
	}
	return map[string]any{"items": items, "total": len(items)}
}

// ---------------- Helpers ----------------

func matchLocalHostSite(iyuuSite IYUUSite, hostSites []pluginsdk.SiteSummary) (pluginsdk.SiteSummary, bool) {
	d1 := DomainBody(iyuuSite.BaseURL)
	d2 := DomainBody(iyuuSite.Site)
	nick := strings.ToLower(strings.TrimSpace(iyuuSite.Nickname))
	for _, hs := range hostSites {
		hd := DomainBody(hs.Domain)
		if (hd != "" && (hd == d1 || hd == d2)) || (nick != "" && strings.ToLower(strings.TrimSpace(hs.Name)) == nick) {
			return hs, true
		}
	}
	return pluginsdk.SiteSummary{}, false
}

func matchNoPath(savePath string, noPaths []string) bool {
	if savePath == "" || len(noPaths) == 0 {
		return false
	}
	norm := filepath.Clean(savePath)
	for _, np := range noPaths {
		if np != "" && strings.HasPrefix(norm, filepath.Clean(np)) {
			return true
		}
	}
	return false
}

func hasAnyTag(tags, skip []string) bool {
	if len(tags) == 0 || len(skip) == 0 {
		return false
	}
	set := make(map[string]bool, len(tags))
	for _, t := range tags {
		set[strings.TrimSpace(t)] = true
	}
	for _, s := range skip {
		if set[s] {
			return true
		}
	}
	return false
}

func splitTrim(raw, sep string) []string {
	var out []string
	for _, s := range strings.Split(raw, sep) {
		if t := strings.TrimSpace(s); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func nonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func ternaryStr(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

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
	}
	return false, false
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
	}
	return 0, false
}

func asFloat(m map[string]any, key string) (float64, bool) {
	v, ok := m[key]
	if !ok || v == nil {
		return 0, false
	}
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	}
	return 0, false
}

func asStringSlice(m map[string]any, key string) ([]string, bool) {
	v, ok := m[key]
	if !ok || v == nil {
		return nil, false
	}
	switch x := v.(type) {
	case string:
		return splitTrim(x, ","), true
	case []any:
		var out []string
		for _, it := range x {
			if s := strings.TrimSpace(fmt.Sprint(it)); s != "" {
				out = append(out, s)
			}
		}
		return out, true
	case []string:
		return append([]string(nil), x...), true
	}
	return nil, false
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

func validateCron5(expr string) bool {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return false
	}
	bounds := [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	for i, f := range fields {
		for _, part := range strings.Split(f, ",") {
			if part == "" {
				return false
			}
			rp := part
			if idx := strings.IndexByte(part, '/'); idx >= 0 {
				rp = part[:idx]
				st, err := strconv.Atoi(part[idx+1:])
				if err != nil || st <= 0 {
					return false
				}
			}
			if rp == "*" {
				continue
			}
			if idx := strings.IndexByte(rp, '-'); idx >= 0 {
				a, e1 := strconv.Atoi(rp[:idx])
				b, e2 := strconv.Atoi(rp[idx+1:])
				if e1 != nil || e2 != nil || a < bounds[i][0] || b > bounds[i][1] || a > b {
					return false
				}
			} else {
				v, err := strconv.Atoi(rp)
				if err != nil || v < bounds[i][0] || v > bounds[i][1] {
					return false
				}
			}
		}
	}
	return true
}
