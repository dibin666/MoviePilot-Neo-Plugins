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
	MaxSoftFails      = 2
	MaxSiteSleepSec   = 30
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
	DownloadMode     string     `json:"download_mode,omitempty"`
	ReadinessNote    string     `json:"readiness_note,omitempty"`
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
	RunID           string              `json:"run_id"`
	RoundSeq        int                 `json:"round_seq"`
	Trigger         string              `json:"trigger"`
	DryRun          bool                `json:"dry_run,omitempty"`
	Status          string              `json:"status"` // completed | aborted | stopped | error | busy
	StartedAt       string              `json:"started_at"`
	FinishedAt      string              `json:"finished_at"`
	DurationSec     float64             `json:"duration_sec"`
	AbortReason     string              `json:"abort_reason"`
	AbortMessage    string              `json:"abort_message"`
	Counts          RunCounts           `json:"counts"`
	Downloaders     []RunDownloaderStat `json:"downloaders"`
	SkipReasons     map[string]int      `json:"skip_reasons"`
	SiteFailCount   map[string]int      `json:"site_fail_counts"`
	SiteMatchCount  map[string]int      `json:"site_match_counts,omitempty"`
	ReadinessCounts map[string]int      `json:"readiness_counts,omitempty"`
	HoldNotices     []string            `json:"hold_notices"`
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

type runOptions struct {
	Trigger    string
	DryRun     bool
	ClearCache bool
	MaxBatches int // 0 = unlimited
}

// IYUUAutoSeedPlugin implements MoviePilot-Neo-Go Plugin API v1.
type IYUUAutoSeedPlugin struct {
	mu         sync.RWMutex
	runMu      sync.Mutex
	host       *pluginsdk.HostClient
	cfg        PluginConfig
	secrets     SecretStore
	iyuu        *IYUUClient
	iyuuAPIBase string
	httpClient  *http.Client
	dlFactory  func(DownloaderConfig) (DownloaderClient, error)

	caches     CacheBuckets
	cacheMeta  map[string]CacheMetaEntry
	records    []SeedRecord
	runHistory []RunHistoryItem
	siteStatus map[string]SiteStatusEntry
	recheckQ   map[string][]string
	roundSeq   int

	// Cached lightweight host metadata (avoids querying downloaders on /status)
	hostDLNames   []string
	hostDLAt      time.Time
	hostSites     []pluginsdk.SiteSummary
	hostSitesAt   time.Time

	// Per-round volatile state (ephemeral, never persisted)
	siteDown        map[string]string // domain -> category (credential/server/block)
	siteOK          map[string]bool
	siteHealthy     map[string]bool
	siteProbeNote   map[string]string
	siteRoundCount  map[string]int
	siteFailStreak  map[string]int
	siteCooldown    map[string]time.Time
	siteLearnedBase map[string]string // domain -> https://www.example.org learned from SiteFetch FinalURL
	roundPasskeys   map[string]string // domain -> ephemeral per-round passkey learned from details.php
	roundRSSKeys    map[string]string // domain -> ephemeral per-round rsskey learned from homepage
	autoRechecked   map[string]bool
	live            LiveRunState
	running         atomic.Bool
	stopRequested   atomic.Bool

	bgCtx     context.Context
	bgCancel  context.CancelFunc
	bgOnce    sync.Once
	wg        sync.WaitGroup
}

func NewPlugin() *IYUUAutoSeedPlugin {
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &IYUUAutoSeedPlugin{
		cfg:             defaultPluginConfig(),
		httpClient:      &http.Client{Timeout: 45 * time.Second},
		dlFactory:       NewDownloaderClient,
		caches:          emptyCacheBuckets(),
		cacheMeta:       make(map[string]CacheMetaEntry),
		siteStatus:      make(map[string]SiteStatusEntry),
		recheckQ:        make(map[string][]string),
		siteDown:        make(map[string]string),
		siteOK:          make(map[string]bool),
		siteHealthy:     make(map[string]bool),
		siteProbeNote:   make(map[string]string),
		siteRoundCount:  make(map[string]int),
		siteFailStreak:  make(map[string]int),
		siteCooldown:    make(map[string]time.Time),
		siteLearnedBase: make(map[string]string),
		roundPasskeys:   make(map[string]string),
		roundRSSKeys:    make(map[string]string),
		autoRechecked:   make(map[string]bool),
		live:            LiveRunState{Phase: "idle", PhaseLabel: "空闲"},
		bgCtx:           bgCtx,
		bgCancel:        bgCancel,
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

func formatNow(tz string) string {
	if tz == "" {
		tz = "Asia/Shanghai"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	return time.Now().In(loc).Format("2006-01-02 15:04:05")
}

// nowStrLocked formats the current time assuming the caller ALREADY holds p.mu (Lock or RLock).
func (p *IYUUAutoSeedPlugin) nowStrLocked() string {
	return formatNow(p.cfg.TZ)
}

func (p *IYUUAutoSeedPlugin) nowStr() string {
	p.mu.RLock()
	tz := p.cfg.TZ
	p.mu.RUnlock()
	return formatNow(tz)
}

func (p *IYUUAutoSeedPlugin) Manifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{
		APIVersion:       1,
		Runtime:          pluginsdk.RuntimeBinary,
		ID:               "IYUUAutoSeed",
		StorageNamespace: "IYUUAutoSeed",
		Name:             "IYUU自动辅种",
		Version:          "3.2.0",
		MinCoreVersion:   "1.0.0",
		Description:      "基于 IYUU 官方 API 自动辅种（Go 原生完整适配版）：支持 qBittorrent 4.x/5.x（含 BEP-52 与大库流式解析）/ Transmission / rTorrent 主辅分离、Neo-Go v1.0.9 SiteFetch Web/API 双通道、IYUU 合作站点签名、全 16 类下载模板自动解析、Dry-Run 模拟诊断、站点预检熔断与精细缓存管理。",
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
		Resources: pluginsdk.ResourcesSpec{MaxMemoryMB: 512},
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
			if p.iyuuAPIBase != "" {
				p.iyuu.SetAPIBase(p.iyuuAPIBase)
			}
		} else {
			p.iyuu.SetToken(p.secrets.Token)
		}
	}
	iyuuCli := p.iyuu
	enabled := p.cfg.Enabled
	dlCount := len(p.secrets.Downloaders)
	nav, crons := p.runtimeMetaLocked()
	p.mu.Unlock()

	p.startBackgroundLoops(iyuuCli)
	p.logJSON("INFO", "IYUUAutoSeed 初始化完成", map[string]any{
		"version":     "3.2.0",
		"enabled":     enabled,
		"downloaders": dlCount,
		"has_token":   iyuuCli != nil && iyuuCli.Token() != "",
	})

	return &pluginsdk.InitResponse{
		OK:         true,
		Enabled:    enabled,
		SidebarNav: nav,
		CronJobs:   crons,
	}, nil
}

func (p *IYUUAutoSeedPlugin) startBackgroundLoops(iyuuCli *IYUUClient) {
	p.bgOnce.Do(func() {
		// Warm IYUU sites list asynchronously so /status and /sites are instant.
		if iyuuCli != nil && iyuuCli.Token() != "" {
			p.wg.Add(1)
			go func() {
				defer p.wg.Done()
				wctx, cancel := context.WithTimeout(p.bgCtx, 20*time.Second)
				defer cancel()
				_ = iyuuCli.GetAllSites(wctx)
			}()
		}

		// Background 3-minute recheck loop (matching legacy Python check_recheck interval).
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			ticker := time.NewTicker(3 * time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-p.bgCtx.Done():
					return
				case <-ticker.C:
					p.mu.RLock()
					hasPending := false
					for _, list := range p.recheckQ {
						if len(list) > 0 {
							hasPending = true
							break
						}
					}
					p.mu.RUnlock()
					if hasPending {
						rctx, cancel := context.WithTimeout(p.bgCtx, 2*time.Minute)
						_ = p.runRecheck(rctx)
						cancel()
					}
				}
			}
		}()
	})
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

func (p *IYUUAutoSeedPlugin) launchAsyncRun(opts runOptions) (bool, string) {
	if p.running.Load() {
		return false, "已有辅种任务正在运行中"
	}
	p.mu.RLock()
	hasTok := p.secrets.Token != ""
	p.mu.RUnlock()
	if !hasTok {
		return false, "请先配置 IYUU Token"
	}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		bg, cancel := context.WithTimeout(p.bgCtx, 60*time.Minute)
		defer cancel()
		p.runAutoSeed(bg, opts)
	}()
	if opts.DryRun {
		return true, "已启动模拟运行（Dry-Run）"
	}
	if opts.ClearCache {
		return true, "已清空缓存并启动辅种任务"
	}
	return true, "已启动 IYUU 自动辅种任务"
}

func (p *IYUUAutoSeedPlugin) OnCron(_ context.Context, jobID string) error {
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
	// Run asynchronously on bgCtx so Neo-Go cron RPC timeout never cancels a multi-minute seed run.
	_, _ = p.launchAsyncRun(runOptions{Trigger: "cron"})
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
	// Shallow-copy maps under lock before serializing outside lock to prevent concurrent map iteration races.
	cb := CacheBuckets{
		Success:        copyCacheMap(p.caches.Success),
		Error:          copyCacheMap(p.caches.Error),
		PermanentError: copyCacheMap(p.caches.PermanentError),
	}
	cm := make(map[string]CacheMetaEntry, len(p.cacheMeta))
	for k, v := range p.cacheMeta {
		cm[k] = v
	}
	p.mu.Unlock()
	_ = p.host.KVSet(ctx, CacheDataKey, cb)
	_ = p.host.KVSet(ctx, CacheMetaKey, cm)
}

func copyCacheMap(src map[string]CacheEntry) map[string]CacheEntry {
	dst := make(map[string]CacheEntry, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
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
	n := len(p.records)
	if n > maxRec {
		n = maxRec
	}
	recs := append([]SeedRecord(nil), p.records[:n]...)
	ss := make(map[string]SiteStatusEntry, len(p.siteStatus))
	for k, v := range p.siteStatus {
		ss[k] = v
	}
	p.mu.RUnlock()
	_ = p.host.KVSet(ctx, RecordsDataKey, recs)
	_ = p.host.KVSet(ctx, SiteStatusDataKey, ss)
}

func (p *IYUUAutoSeedPlugin) persistRunHistory(ctx context.Context) {
	if p.host == nil {
		return
	}
	p.mu.RLock()
	n := len(p.runHistory)
	if n > MaxRunHistory {
		n = MaxRunHistory
	}
	runs := append([]RunHistoryItem(nil), p.runHistory[:n]...)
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

func (p *IYUUAutoSeedPlugin) applyConfigMap(_ context.Context, raw map[string]any) bool {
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
					if o.LimitSleepSec < 0 {
						o.LimitSleepSec = 0
					}
					if o.LimitSleepSec > MaxSiteSleepSec {
						o.LimitSleepSec = MaxSiteSleepSec
					}
					if o.LimitCount < 0 {
						o.LimitCount = 0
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

// ---------------- Host Cached Lookups (No Downloader Storm!) ----------------

func (p *IYUUAutoSeedPlugin) getHostSites(ctx context.Context, forceRefresh bool) []pluginsdk.SiteSummary {
	if p.host == nil {
		return nil
	}
	if !forceRefresh {
		p.mu.RLock()
		if len(p.hostSites) > 0 && time.Since(p.hostSitesAt) < 20*time.Second {
			cp := append([]pluginsdk.SiteSummary(nil), p.hostSites...)
			p.mu.RUnlock()
			return cp
		}
		p.mu.RUnlock()
	}
	list, err := p.host.ListSites(ctx)
	if err != nil {
		p.mu.RLock()
		cp := append([]pluginsdk.SiteSummary(nil), p.hostSites...)
		p.mu.RUnlock()
		return cp
	}
	p.mu.Lock()
	p.hostSites = append([]pluginsdk.SiteSummary(nil), list...)
	p.hostSitesAt = time.Now()
	p.mu.Unlock()
	return list
}

// getHostDownloaderNames queries lightweight /host/v1/metadata/options (requires only config:read,
// NEVER pulls 17+ MiB of qBittorrent torrents like /host/v1/downloaders!).
func (p *IYUUAutoSeedPlugin) getHostDownloaderNames(ctx context.Context) []string {
	if p.host == nil {
		return nil
	}
	p.mu.RLock()
	if !p.hostDLAt.IsZero() && time.Since(p.hostDLAt) < 60*time.Second {
		cp := append([]string(nil), p.hostDLNames...)
		p.mu.RUnlock()
		return cp
	}
	p.mu.RUnlock()

	opts, err := p.host.GetMetadataOptions(ctx)
	if err != nil || opts == nil {
		p.mu.Lock()
		p.hostDLAt = time.Now()
		cp := append([]string(nil), p.hostDLNames...)
		p.mu.Unlock()
		return cp
	}
	p.mu.Lock()
	p.hostDLNames = append([]string(nil), opts.Downloaders...)
	p.hostDLAt = time.Now()
	cp := append([]string(nil), p.hostDLNames...)
	p.mu.Unlock()
	return cp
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

func buildEffectiveTags(labelsAfterSeed string, addHost bool, siteName string) []string {
	var tags []string
	for _, t := range strings.Split(labelsAfterSeed, ",") {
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

// effectiveTagsLocked assumes caller ALREADY holds p.mu (Lock or RLock).
func (p *IYUUAutoSeedPlugin) effectiveTagsLocked(siteName string) []string {
	return buildEffectiveTags(p.cfg.LabelsAfterSeed, p.cfg.AddHostToTag, siteName)
}

func (p *IYUUAutoSeedPlugin) effectiveTags(siteName string) []string {
	p.mu.RLock()
	raw := p.cfg.LabelsAfterSeed
	addHost := p.cfg.AddHostToTag
	p.mu.RUnlock()
	return buildEffectiveTags(raw, addHost, siteName)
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

// appendRecordLocked assumes caller ALREADY holds p.mu.Lock() and NEVER calls any locking method.
func (p *IYUUAutoSeedPlugin) appendRecordLocked(rec SeedRecord, writeCacheMeta bool) {
	maxRec := p.cfg.MaxRecords
	if maxRec < 50 {
		maxRec = DefaultMaxRecords
	}
	p.records = append([]SeedRecord{rec}, p.records...)
	if len(p.records) > maxRec {
		p.records = p.records[:maxRec]
	}
	if writeCacheMeta && rec.TargetHash != "" {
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

// precheckBatchSites probes each candidate site once per round via relative-path host SiteFetch,
// learning real FinalURL subdomains (www./pt.) and skipping unreachable sites for the round.
func (p *IYUUAutoSeedPlugin) precheckBatchSites(ctx context.Context, seedMap map[string][]IYUUSeedCandidate, iyuuCli *IYUUClient, hostSites []pluginsdk.SiteSummary, selectedSites map[string]bool) {
	if p.host == nil || len(seedMap) == 0 {
		return
	}
	type probeTarget struct {
		site   pluginsdk.SiteSummary
		domain string
	}
	pending := make(map[string]probeTarget)
	for _, cands := range seedMap {
		for _, cand := range cands {
			iyuuSite, ok := iyuuCli.GetSite(ctx, cand.SID)
			if !ok {
				continue
			}
			hs, hasHost := matchLocalHostSite(iyuuSite, hostSites)
			if !hasHost || hs.ID <= 0 || !hs.Enabled {
				continue
			}
			if len(selectedSites) > 0 && !selectedSites[strconv.FormatInt(hs.ID, 10)] {
				continue
			}
			dom := strings.ToLower(strings.TrimSpace(hs.Domain))
			if dom == "" {
				continue
			}
			if _, queued := pending[dom]; queued {
				continue
			}
			p.mu.RLock()
			_, alreadyChecked := p.siteHealthy[dom]
			down := p.siteDown[dom] != ""
			held := p.siteHeldLocked(dom)
			p.mu.RUnlock()
			if alreadyChecked || down || held {
				continue
			}
			pending[dom] = probeTarget{site: hs, domain: dom}
		}
	}
	if len(pending) == 0 {
		return
	}
	p.setLive(func(l *LiveRunState) {
		l.Phase = "prechecking"
		l.PhaseLabel = fmt.Sprintf("站点连通性预检（%d 站）", len(pending))
	})
	for dom, target := range pending {
		if p.stopRequested.Load() || ctx.Err() != nil {
			return
		}
		// Skip precheck if user provided a direct passkey/API/signature override (no web cookie needed).
		ov := p.findSiteOverride(dom)
		if ov != nil && (ov.Passkey != "" || ov.APIKey != "" || ov.Token != "" || ov.RSSKey != "") {
			p.mu.Lock()
			p.siteHealthy[dom] = true
			p.siteProbeNote[dom] = "覆盖凭据直连模式"
			p.mu.Unlock()
			continue
		}
		resp, err := p.fetchSiteText(ctx, target.site.ID, dom, pluginsdk.SiteFetchTargetWeb, "", http.MethodGet, "", nil)
		nowS := p.nowStr()
		if err != nil {
			note := RedactReason(err.Error())
			p.mu.Lock()
			p.siteHealthy[dom] = false
			p.siteProbeNote[dom] = note
			p.siteDown[dom] = "server"
			st := p.siteStatus[dom]
			st.Domain = dom
			st.Name = target.site.Name
			st.Health = "down"
			st.ProbeNote = note
			st.LastError = note
			st.RoundSeq = p.roundSeq
			st.UpdatedAt = nowS
			p.siteStatus[dom] = st
			p.mu.Unlock()
			continue
		}
		ok, health, downKind, note := evaluateSiteProbeResponse(resp)
		p.mu.Lock()
		p.siteHealthy[dom] = ok
		p.siteProbeNote[dom] = note
		st := p.siteStatus[dom]
		st.Domain = dom
		st.Name = target.site.Name
		st.ProbeNote = note
		st.RoundSeq = p.roundSeq
		st.UpdatedAt = nowS
		if ok {
			st.Health = "ok"
			st.LastError = ""
		} else {
			p.siteDown[dom] = downKind
			st.Health = health
			st.LastError = note
		}
		p.siteStatus[dom] = st
		p.mu.Unlock()
	}
}

func (p *IYUUAutoSeedPlugin) runAutoSeed(ctx context.Context, opts runOptions) RunHistoryItem {
	if !p.runMu.TryLock() {
		return RunHistoryItem{Status: "busy", AbortMessage: "已有辅种任务正在运行中"}
	}
	defer p.runMu.Unlock()

	p.running.Store(true)
	p.stopRequested.Store(false)
	defer func() {
		// Always wipe ephemeral per-round credentials on exit.
		p.mu.Lock()
		p.roundPasskeys = make(map[string]string)
		p.roundRSSKeys = make(map[string]string)
		p.mu.Unlock()
		p.running.Store(false)
		p.stopRequested.Store(false)
	}()

	dryRun := opts.DryRun
	startTime := time.Now()
	startedAt := p.nowStr()
	runID := fmt.Sprintf("run_%d_%s", startTime.Unix(), randomHex(3))

	if opts.ClearCache && !dryRun {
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
		if p.iyuuAPIBase != "" {
			p.iyuu.SetAPIBase(p.iyuuAPIBase)
		}
	} else {
		p.iyuu.SetToken(tok)
	}
	iyuuCli := p.iyuu
	if !dryRun {
		p.roundSeq++
		p.caches.Error = make(map[string]CacheEntry) // clear transient errors only on real rounds
	}
	roundSeq := p.roundSeq
	p.siteDown = make(map[string]string)
	p.siteOK = make(map[string]bool)
	p.siteHealthy = make(map[string]bool)
	p.siteProbeNote = make(map[string]string)
	p.siteRoundCount = make(map[string]int)
	p.siteFailStreak = make(map[string]int)
	p.siteCooldown = make(map[string]time.Time)
	p.roundPasskeys = make(map[string]string)
	p.roundRSSKeys = make(map[string]string)
	p.live = LiveRunState{
		Running:    true,
		DryRun:     dryRun,
		Phase:      "scanning",
		PhaseLabel: ternaryStr(dryRun, "初始化模拟运行（Dry-Run）", "初始化辅种任务"),
		Trigger:    opts.Trigger,
		RunID:      runID,
		StartedAt:  startedAt,
	}
	p.mu.Unlock()

	p.logJSON("INFO", "开始 IYUU 辅种任务", map[string]any{
		"run_id":      runID,
		"trigger":     opts.Trigger,
		"dry_run":     dryRun,
		"max_batches": opts.MaxBatches,
	})

	item := RunHistoryItem{
		RunID:           runID,
		RoundSeq:        roundSeq,
		Trigger:         opts.Trigger,
		DryRun:          dryRun,
		Status:          "completed",
		StartedAt:       startedAt,
		SkipReasons:     make(map[string]int),
		SiteFailCount:   make(map[string]int),
		SiteMatchCount:  make(map[string]int),
		ReadinessCounts: make(map[string]int),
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
	hostSites := p.getHostSites(ctx, true)
	iyuuCli.ResetSites()
	iyuuSites := iyuuCli.GetAllSites(ctx)
	var reportSIDs []string
	selectedSites := make(map[string]bool)
	for _, s := range cfg.Sites {
		if t := strings.TrimSpace(s); t != "" {
			selectedSites[t] = true
		}
	}
	for _, hs := range hostSites {
		if !hs.Enabled || hs.Public {
			continue
		}
		if len(selectedSites) > 0 && !selectedSites[strconv.FormatInt(hs.ID, 10)] {
			continue
		}
		if matched, ok := MatchIYUUSiteSummary(hs, iyuuSites); ok {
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
	softFails := 0
	successBatches := 0
	seenTargetsByDL := make(map[string]map[string]string)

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
			p.logJSON("WARN", "源下载器未配置直连或未启用，跳过", map[string]any{"name": srcName})
			continue
		}
		srcClient, err := p.dlFactory(srcCfg)
		if err != nil {
			p.logJSON("WARN", "下载器客户端初始化失败", map[string]any{"name": srcName, "error": err.Error()})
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
			p.logJSON("WARN", "扫描下载器种子列表失败", map[string]any{"name": srcName, "error": err.Error()})
			item.Downloaders = append(item.Downloaders, dlStat)
			continue
		}

		existingHashes := make(map[string]bool, len(torrents)*2)
		seenTargets := seenTargetsByDL[effTargetName]
		if seenTargets == nil {
			seenTargets = make(map[string]string)
			seenTargetsByDL[effTargetName] = seenTargets
		}
		for _, t := range torrents {
			if h := strings.ToLower(t.Hash); h != "" {
				existingHashes[h] = true
			}
			if h1 := strings.ToLower(t.InfoHashV1); h1 != "" {
				existingHashes[h1] = true
			}
		}
		if effTargetName != srcName {
			if targetTorrents, terr := effTargetClient.ListTorrents(ctx, nil); terr == nil {
				for _, tt := range targetTorrents {
					if h := strings.ToLower(tt.Hash); h != "" {
						existingHashes[h] = true
					}
					if h1 := strings.ToLower(tt.InfoHashV1); h1 != "" {
						existingHashes[h1] = true
					}
				}
			}
		}

		type seedSrc struct {
			item     TorrentItem
			seedHash string
			category string
		}
		var eligible []seedSrc
		seenSrcHash := make(map[string]bool, len(torrents))
		noLabels := splitTrim(cfg.NoLabels, ",")
		noPaths := splitTrim(cfg.NoPaths, "\n")
		nowF := float64(time.Now().Unix())

		for _, t := range torrents {
			if !t.CompletedOK {
				continue
			}
			dlStat.Scanned++
			item.Counts.Scanned++
			h := strings.ToLower(t.SeedHash())
			if h == "" || seenSrcHash[h] {
				continue
			}
			seenSrcHash[h] = true

			p.mu.RLock()
			blocked := p.retryBlockedLocked(h, nowF)
			_, inErr := p.caches.Error[h]
			p.mu.RUnlock()
			if !dryRun && (blocked || inErr) {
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
			eligible = append(eligible, seedSrc{item: t, seedHash: h, category: cat})
		}

		dlStat.Eligible = len(eligible)
		item.Counts.Eligible += len(eligible)
		p.logJSON("INFO", "下载器扫描完成", map[string]any{
			"downloader": srcName,
			"total":      len(torrents),
			"scanned":    dlStat.Scanned,
			"eligible":   dlStat.Eligible,
			"report_sids": len(reportSIDs),
		})

		// Put previously retried hashes at tail so new torrents get site rate-limit quota first.
		p.mu.RLock()
		sort.SliceStable(eligible, func(i, j int) bool {
			_, pi := p.caches.PermanentError[eligible[i].seedHash]
			_, pj := p.caches.PermanentError[eligible[j].seedHash]
			return !pi && pj
		})
		p.mu.RUnlock()

		const batchSize = 200
		totalBatches := (len(eligible) + batchSize - 1) / batchSize
		if opts.MaxBatches > 0 && opts.MaxBatches < totalBatches {
			totalBatches = opts.MaxBatches
		}
		for bIdx := 0; bIdx < len(eligible); bIdx += batchSize {
			batchNo := (bIdx / batchSize) + 1
			if opts.MaxBatches > 0 && batchNo > opts.MaxBatches {
				break
			}
			if p.stopRequested.Load() || ctx.Err() != nil {
				stopped = true
				break
			}
			end := bIdx + batchSize
			if end > len(eligible) {
				end = len(eligible)
			}
			chunk := eligible[bIdx:end]
			p.setLive(func(l *LiveRunState) {
				l.Phase = "querying"
				l.PhaseLabel = fmt.Sprintf("查询 IYUU（%s 第 %d/%d 批）", srcName, batchNo, totalBatches)
				l.ProcessedBatches = batchNo - 1
				l.TotalBatches = totalBatches
				l.Counts = item.Counts
			})

			srcByHash := make(map[string]seedSrc, len(chunk))
			hashes := make([]string, 0, len(chunk))
			for _, s := range chunk {
				srcByHash[s.seedHash] = s
				hashes = append(hashes, s.seedHash)
			}

			seedMap, msg, code := iyuuCli.GetSeedInfo(ctx, hashes)
			if seedMap == nil {
				if code == http.StatusUnauthorized || code == http.StatusForbidden || strings.Contains(msg, "缺少token") {
					item.Status = "aborted"
					item.AbortReason = "auth"
					item.AbortMessage = "IYUU 鉴权失败：" + msg
					aborted = true
					break
				}
				if code == http.StatusTooManyRequests {
					item.Status = "aborted"
					item.AbortReason = "rate_limit"
					item.AbortMessage = msg
					aborted = true
					break
				}
				if code == http.StatusNotFound {
					// If earlier batches already returned data, a 404 on this batch simply means zero matches for these 200 hashes (matching ledccn/iyuuplus-dev).
					if successBatches > 0 {
						p.setLive(func(l *LiveRunState) {
							l.ProcessedBatches = batchNo
							l.Counts = item.Counts
						})
						continue
					}
					item.Status = "aborted"
					item.AbortReason = "empty"
					item.AbortMessage = "IYUU 未返回可辅种数据或无权限：" + msg
					aborted = true
					break
				}
				if code == 0 {
					successBatches++
					p.setLive(func(l *LiveRunState) {
						l.ProcessedBatches = batchNo
						l.Counts = item.Counts
					})
					continue
				}
				// Soft-fail tolerance for network jitter or timestamp drift (up to 2 batches per round).
				if code == iyuuCodeTransportErr || (code == http.StatusBadRequest && strings.Contains(msg, "时间戳")) {
					softFails++
					if softFails <= MaxSoftFails {
						p.logJSON("WARN", "IYUU 批次临时抖动，跳过本批继续", map[string]any{"batch": batchNo, "soft_fails": softFails, "error": msg})
						continue
					}
					item.Status = "aborted"
					item.AbortReason = "soft"
					item.AbortMessage = fmt.Sprintf("IYUU 接口连续抖动超过 %d 次：%s", MaxSoftFails, msg)
					aborted = true
					break
				}
				item.Status = "aborted"
				item.AbortReason = "api"
				item.AbortMessage = msg
				aborted = true
				break
			}
			successBatches++

			if !dryRun {
				p.precheckBatchSites(ctx, seedMap, iyuuCli, hostSites, selectedSites)
			}

			p.setLive(func(l *LiveRunState) {
				l.Phase = "seeding"
				l.PhaseLabel = fmt.Sprintf("向 %s %s辅种（第 %d/%d 批）", effTargetName, ternaryStr(dryRun, "模拟", "注入"), batchNo, totalBatches)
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
					targetKey := targetHash
					if targetKey == "" {
						targetKey = fmt.Sprintf("sid:%s#tid:%s", cand.SID, cand.TorrentID)
					}
					if existingHashes[targetHash] {
						item.Counts.Exist++
						dlStat.Exist++
						continue
					}
					if prevState, dup := seenTargets[targetKey]; dup {
						if prevState == "matched" {
							item.Counts.Exist++
							dlStat.Exist++
						} else {
							item.Counts.Skipped++
							dlStat.Skipped++
							item.SkipReasons["本轮已尝试"]++
						}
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
					siteDomain := NormalizeHost(iyuuSite.BaseURL)
					if hasHost && matchedHost.Domain != "" {
						siteDomain = strings.ToLower(strings.TrimSpace(matchedHost.Domain))
					}
					siteName := iyuuSite.Nickname
					if hasHost && matchedHost.Name != "" {
						siteName = matchedHost.Name
					}
					ov := p.findSiteOverride(siteDomain)
					if !hasHost && ov == nil {
						continue
					}
					if hasHost && !matchedHost.Enabled && ov == nil {
						item.Counts.Skipped++
						dlStat.Skipped++
						item.SkipReasons["宿主站点已停用"]++
						continue
					}
					if len(selectedSites) > 0 && hasHost && !selectedSites[strconv.FormatInt(matchedHost.ID, 10)] {
						continue
					}

					siteLimit := SiteRoundLimit
					siteSleep := 0
					if ov != nil {
						if ov.LimitCount > 0 {
							siteLimit = ov.LimitCount
						}
						siteSleep = ov.LimitSleepSec
					}

					p.mu.RLock()
					held := p.siteHeldLocked(siteDomain)
					downReason := p.siteDown[siteDomain]
					cdUntil := p.siteCooldown[siteDomain]
					reqCount := p.siteRoundCount[siteDomain]
					p.mu.RUnlock()
					if held {
						item.Counts.Skipped++
						dlStat.Skipped++
						item.SkipReasons["站点熔断中"]++
						continue
					}
					if downReason != "" {
						item.Counts.Skipped++
						dlStat.Skipped++
						item.SkipReasons["站点不可用"]++
						continue
					}
					if cdUntil.After(time.Now()) {
						item.Counts.Skipped++
						dlStat.Skipped++
						item.SkipReasons["流控冷却中"]++
						continue
					}
					if reqCount >= siteLimit {
						item.Counts.Skipped++
						dlStat.Skipped++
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
					baseURL := p.siteBaseURL(matchedHost, ov, iyuuSite)
					detailsURL := resolveURL(baseURL, strings.ReplaceAll(strings.ReplaceAll(nonEmpty(iyuuSite.DetailsPage, "details.php?id={id}&hit=1"), "{}", cand.TorrentID), "{id}", cand.TorrentID))

					if dryRun {
						mode, label, _ := p.classifySiteDownloadReadiness(matchedHost, ov, iyuuSite)
						seenTargets[targetKey] = "matched"
						item.Counts.Success++
						dlStat.Success++
						item.SiteMatchCount[siteName]++
						item.ReadinessCounts[label]++
						// Lock-free helper calls (nowStrLocked / effectiveTagsLocked) — zero deadlock!
						p.mu.Lock()
						p.appendRecordLocked(SeedRecord{
							ID:               randomHex(6),
							RunID:            runID,
							Timestamp:        p.nowStrLocked(),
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
							Tags:             p.effectiveTagsLocked(siteName),
							SizeBytes:        srcEntry.item.Size,
							SkipVerify:       cfg.SkipVerify,
							AutoStart:        cfg.AutoStart,
							DownloadMode:     mode,
							ReadinessNote:    label,
						}, false)
						p.mu.Unlock()
						continue
					}

					resolved, lerr, isCred := p.resolveCandidateTorrentURLs(ctx, matchedHost, ov, iyuuSite, cand, iyuuCli, tName, false)
					if len(resolved.URLs) == 0 {
						seenTargets[targetKey] = "failed"
						p.recordFailure(runID, &item, &dlStat, siteName, siteDomain, cand, tName, srcHash, srcName, effTargetName, effTargetCfg.Type, savePath, srcEntry.category, srcEntry.item.Size, detailsURL, "link", lerr, "", MaskURL(iyuuSite.DownloadPage), 0, isCred, true)
						continue
					}

					torrentBytes, actualHash, usedURL, lastErr, lastDetail, lastStatus := p.downloadBestCandidateTorrent(ctx, matchedHost, resolved, targetHash)

					// If ephemeral passkey failed, invalidate it and fall back once to details.php scraping.
					if len(torrentBytes) == 0 && resolved.UsedEphemeralPasskey {
						p.mu.Lock()
						delete(p.roundPasskeys, siteDomain)
						p.mu.Unlock()
						if retryRes, rerr, _ := p.resolveCandidateTorrentURLs(ctx, matchedHost, ov, iyuuSite, cand, iyuuCli, tName, true); rerr == "" && len(retryRes.URLs) > 0 {
							resolved = retryRes
							torrentBytes, actualHash, usedURL, lastErr, lastDetail, lastStatus = p.downloadBestCandidateTorrent(ctx, matchedHost, resolved, targetHash)
						}
					}

					if len(torrentBytes) == 0 {
						seenTargets[targetKey] = "failed"
						cred := lastStatus == http.StatusUnauthorized || lastStatus == http.StatusForbidden
						p.recordFailure(runID, &item, &dlStat, siteName, siteDomain, cand, tName, srcHash, srcName, effTargetName, effTargetCfg.Type, savePath, srcEntry.category, srcEntry.item.Size, detailsURL, "download_torrent", nonEmpty(lastErr, "下载种子失败"), lastDetail, MaskURL(usedURL), lastStatus, cred, true)
						continue
					}

					// Repacked torrent duplicate guard (parity with plugins.v2/iyuuautoseed lines 3471-3476).
					if actualHash != "" && actualHash != targetHash {
						if existingHashes[actualHash] {
							seenTargets[targetKey] = "matched"
							item.Counts.Exist++
							dlStat.Exist++
							p.mu.Lock()
							p.caches.Success[targetHash] = CacheEntry{Last: float64(time.Now().Unix())}
							p.mu.Unlock()
							continue
						}
						if found, ferr := effTargetClient.ListTorrents(ctx, []string{actualHash}); ferr == nil && len(found) > 0 {
							existingHashes[actualHash] = true
							seenTargets[targetKey] = "matched"
							item.Counts.Exist++
							dlStat.Exist++
							p.mu.Lock()
							p.caches.Success[targetHash] = CacheEntry{Last: float64(time.Now().Unix())}
							p.mu.Unlock()
							continue
						}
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
						seenTargets[targetKey] = "failed"
						p.recordFailure(runID, &item, &dlStat, siteName, siteDomain, cand, tName, srcHash, srcName, effTargetName, effTargetCfg.Type, savePath, srcEntry.category, srcEntry.item.Size, detailsURL, "downloader_add", aerr.Error(), "", "", 0, false, false)
						continue
					}
					if addedHash == "" {
						addedHash = actualHash
					}
					if isDup {
						seenTargets[targetKey] = "matched"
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

					seenTargets[targetKey] = "matched"
					existingHashes[targetHash] = true
					existingHashes[addedHash] = true
					item.Counts.Success++
					dlStat.Success++
					item.SiteMatchCount[siteName]++

					p.mu.Lock()
					nowS := p.nowStrLocked()
					p.siteOK[siteDomain] = true
					delete(p.siteFailStreak, siteDomain)
					stEntry := p.siteStatus[siteDomain]
					stEntry.Domain = siteDomain
					stEntry.Name = siteName
					stEntry.Health = "ok"
					stEntry.FailRounds = 0
					stEntry.HoldUntil = 0
					stEntry.LastError = ""
					stEntry.TotalSuccess++
					stEntry.LastSuccessAt = nowS
					stEntry.RoundSeq = roundSeq
					stEntry.UpdatedAt = nowS
					p.siteStatus[siteDomain] = stEntry

					delete(p.caches.PermanentError, targetHash)
					delete(p.caches.Error, targetHash)
					p.caches.Success[targetHash] = CacheEntry{Last: float64(time.Now().Unix())}
					p.appendRecordLocked(SeedRecord{
						ID:               randomHex(6),
						RunID:            runID,
						Timestamp:        nowS,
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
						DownloadMode:     resolved.Mode,
					}, true)
					p.mu.Unlock()

					// Optional per-site rate-limit sleep (matching ledccn/iyuuplus-dev ReseedDownloadServices).
					if siteSleep > 0 {
						select {
						case <-time.After(time.Duration(siteSleep) * time.Second):
						case <-ctx.Done():
							stopped = true
						}
					}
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

	if !dryRun {
		// Escalate site-level failures into cross-round circuit breaker holds.
		p.escalateSiteFailures(&item)
		if !stopped {
			p.setLive(func(l *LiveRunState) {
				l.Phase = "rechecking"
				l.PhaseLabel = "检查待校验队列"
			})
			_ = p.runRecheck(ctx)
		}
	}

	return p.finalizeRun(ctx, startTime, item)
}

func (p *IYUUAutoSeedPlugin) downloadBestCandidateTorrent(ctx context.Context, site pluginsdk.SiteSummary, resolved resolvedCandidateLinks, targetHash string) (torrentBytes []byte, actualHash, usedURL, lastErr, lastDetail string, lastStatus int) {
	var fallbackBytes []byte
	var fallbackHash, fallbackURL string

	for _, u := range resolved.URLs {
		usedURL = u
		raw, derr, detail, st := p.fetchTorrentBinary(ctx, site, u, resolved.NeedsCookie)
		if len(raw) == 0 {
			lastErr, lastDetail, lastStatus = derr, detail, st
			continue
		}
		ih, herr := TorrentInfoHash(raw)
		if herr != nil {
			lastErr, lastDetail, lastStatus = nonEmpty(derr, "种子解析失败"), herr.Error(), st
			continue
		}
		if ih == targetHash || targetHash == "" {
			return raw, ih, u, "", "", st
		}
		if len(fallbackBytes) == 0 {
			fallbackBytes, fallbackHash, fallbackURL = raw, ih, u
		}
		lastErr = "候选种子与目标 info_hash 不一致"
	}
	if len(fallbackBytes) > 0 {
		return fallbackBytes, fallbackHash, fallbackURL, "", "", http.StatusOK
	}
	return nil, "", usedURL, lastErr, lastDetail, lastStatus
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
	nowS := p.nowStrLocked()
	switch {
	case !siteBased:
		recStatus = "fail_downloader"
		p.caches.Error[targetHash] = CacheEntry{Last: nowF}
	case isCred || code == http.StatusUnauthorized || code == http.StatusForbidden:
		recStatus = "fail_credential"
		p.caches.Error[targetHash] = CacheEntry{Last: nowF}
		p.siteDown[siteDomain] = "credential"
	case code == http.StatusTooManyRequests:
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
	case strings.Contains(reason, "SiteFetch 当前以 UTF-8") || strings.Contains(reason, "Cloudflare") || strings.Contains(reason, "无法打开链接"):
		// Do not permanently kill torrents for transport, CF, or host UTF-8 limitations.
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
	stEntry.LastFailAt = nowS
	stEntry.LastError = RedactReason(reason)
	if isCred || code == http.StatusUnauthorized || code == http.StatusForbidden {
		stEntry.Health = "credential"
	} else if code == http.StatusTooManyRequests {
		stEntry.Health = "rate_limited"
	} else if p.siteDown[siteDomain] != "" {
		stEntry.Health = "down"
	}
	stEntry.RoundSeq = p.roundSeq
	stEntry.UpdatedAt = nowS
	p.siteStatus[siteDomain] = stEntry

	p.appendRecordLocked(SeedRecord{
		ID:               randomHex(6),
		RunID:            runID,
		Timestamp:        nowS,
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
	}, true)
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

	if !item.DryRun {
		p.persistCaches(ctx)
	}
	p.persistRecordsAndSites(ctx)
	p.persistRunHistory(ctx)

	p.logJSON("INFO", "IYUU 辅种任务结束", map[string]any{
		"run_id":       item.RunID,
		"dry_run":      item.DryRun,
		"status":       item.Status,
		"duration_sec": item.DurationSec,
		"scanned":      item.Counts.Scanned,
		"eligible":     item.Counts.Eligible,
		"total":        item.Counts.Total,
		"realtotal":    item.Counts.RealTotal,
		"success":      item.Counts.Success,
		"exist":        item.Counts.Exist,
		"fail":         item.Counts.Fail,
		"skipped":      item.Counts.Skipped,
		"abort_reason": item.AbortReason,
	})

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
		if strings.EqualFold(h, hash) {
			return
		}
	}
	p.recheckQ[dlName] = append(list, strings.ToLower(hash))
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

	if len(snapshot) == 0 {
		return 0
	}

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
		var toStart, finished, needRecheck []string
		p.mu.RLock()
		for _, it := range items {
			lh := strings.ToLower(it.Hash)
			if it.CanSeed {
				toStart = append(toStart, lh)
				finished = append(finished, lh)
			} else if it.IsSeeding {
				finished = append(finished, lh)
			} else if it.NeedsRecheck && !p.autoRechecked[lh] {
				needRecheck = append(needRecheck, lh)
			}
		}
		p.mu.RUnlock()

		if len(toStart) > 0 {
			_ = cli.StartTorrents(ctx, toStart)
		}
		if len(needRecheck) > 0 {
			_ = cli.RecheckTorrents(ctx, needRecheck)
		}
		finSet := make(map[string]bool, len(finished))
		for _, h := range finished {
			finSet[strings.ToLower(h)] = true
		}
		recheckSet := make(map[string]bool, len(needRecheck))
		for _, h := range needRecheck {
			recheckSet[strings.ToLower(h)] = true
		}

		p.mu.Lock()
		for h := range recheckSet {
			p.autoRechecked[h] = true
		}
		var left []string
		for _, h := range p.recheckQ[dlName] {
			if !finSet[strings.ToLower(h)] {
				left = append(left, h)
			}
		}
		p.recheckQ[dlName] = left
		remaining += len(left)
		if len(finished) > 0 || len(needRecheck) > 0 {
			for i := range p.records {
				if p.records[i].Status != "success" {
					continue
				}
				ah := strings.ToLower(p.records[i].ActualHash)
				th := strings.ToLower(p.records[i].TargetHash)
				if finSet[ah] || finSet[th] {
					p.records[i].RecheckState = "seeding"
				} else if recheckSet[ah] || recheckSet[th] {
					p.records[i].RecheckState = "rechecking"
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
		var body struct {
			ClearCache bool `json:"clear_cache"`
			DryRun     bool `json:"dry_run"`
			Sync       bool `json:"sync"`
			MaxBatches int  `json:"max_batches"`
		}
		_ = req.DecodeJSON(&body)
		opts := runOptions{
			Trigger:    "action",
			DryRun:     body.DryRun,
			ClearCache: body.ClearCache,
			MaxBatches: body.MaxBatches,
		}
		if body.Sync {
			res := p.runAutoSeed(ctx, opts)
			return pluginsdk.OK(res, "辅种任务已执行")
		}
		ok, msg := p.launchAsyncRun(opts)
		if !ok {
			return pluginsdk.Fail(msg)
		}
		return pluginsdk.OK(map[string]any{"started": true, "dry_run": body.DryRun}, msg)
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
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Data: map[string]any{"items": p.buildSiteList(ctx, true)}})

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
			MaxBatches int  `json:"max_batches"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
		opts := runOptions{
			Trigger:    "manual",
			DryRun:     body.DryRun,
			ClearCache: body.ClearCache,
			MaxBatches: body.MaxBatches,
		}
		if body.Sync {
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
			res := p.runAutoSeed(ctx, opts)
			writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Message: "任务完成", Data: res})
			return
		}
		ok, msg := p.launchAsyncRun(opts)
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: ok, Message: msg})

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
	p.mu.RLock()
	savedTok := p.secrets.Token
	existingIYUU := p.iyuu
	p.mu.RUnlock()
	if tok == "" || tok == SecretKeepSentinel {
		tok = savedTok
	}
	cli := NewIYUUClient(tok, p.httpClient)
	if existingIYUU != nil {
		cli.SetAPIBase(existingIYUU.APIBase())
	} else if p.iyuuAPIBase != "" {
		cli.SetAPIBase(p.iyuuAPIBase)
	}
	ok, msg, sites := cli.TestConnection(r.Context())
	if !ok {
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: false, Message: msg, Data: map[string]int{"iyuu_sites": 0, "matched_sites": 0}})
		return
	}
	// If testing the active token, warm the plugin's live IYUU client cache too.
	if tok == savedTok && existingIYUU != nil {
		existingIYUU.mu.Lock()
		existingIYUU.sites = sites
		existingIYUU.sitesStale = false
		existingIYUU.sitesErr = ""
		existingIYUU.mu.Unlock()
	}

	hostSites := p.getHostSites(r.Context(), true)
	matched := 0
	for _, hs := range hostSites {
		if _, found := MatchIYUUSiteSummary(hs, sites); found {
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
	items, lerr := cli.ListTorrents(r.Context(), nil)
	if lerr != nil {
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{
			Success: true,
			Message: fmt.Sprintf("认证成功（%s %s），但拉取种子列表异常：%s", cli.Type(), ver, lerr.Error()),
			Data:    map[string]any{"version": ver, "torrents": 0},
		})
		return
	}
	completed := 0
	for _, it := range items {
		if it.CompletedOK {
			completed++
		}
	}
	writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{
		Success: true,
		Message: fmt.Sprintf("连接成功（%s %s，共 %d 个任务，已完成 %d 个）", cli.Type(), ver, len(items), completed),
		Data:    map[string]any{"version": ver, "torrents": len(items), "completed": completed},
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
	dom := strings.ToLower(strings.TrimSpace(body.Domain))
	resp, err := p.fetchSiteText(r.Context(), body.SiteID, dom, pluginsdk.SiteFetchTargetWeb, "", http.MethodGet, "", nil)
	if err != nil {
		p.mu.Lock()
		if dom != "" {
			st := p.siteStatus[dom]
			st.Domain = dom
			st.Health = "down"
			st.ProbeNote = RedactReason(err.Error())
			st.LastError = st.ProbeNote
			st.UpdatedAt = p.nowStrLocked()
			p.siteStatus[dom] = st
		}
		p.mu.Unlock()
		p.persistRecordsAndSites(r.Context())
		writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{Success: false, Message: "探测失败：" + RedactReason(err.Error())})
		return
	}
	ok, health, _, note := evaluateSiteProbeResponse(resp)
	p.mu.Lock()
	if dom != "" {
		st := p.siteStatus[dom]
		st.Domain = dom
		st.ProbeNote = note
		if ok {
			st.Health = "ok"
			st.FailRounds = 0
			st.HoldUntil = 0
			st.LastError = ""
			delete(p.siteDown, dom)
			delete(p.siteCooldown, dom)
		} else {
			st.Health = health
			st.LastError = note
		}
		st.UpdatedAt = p.nowStrLocked()
		p.siteStatus[dom] = st
	}
	p.mu.Unlock()
	p.persistRecordsAndSites(r.Context())
	writeJSONResp(w, http.StatusOK, pluginsdk.APIResponse{
		Success: ok,
		Message: fmt.Sprintf("%s：%s", dom, note),
		Data:    map[string]any{"healthy": ok, "note": note, "final_url": resp.FinalURL},
	})
}

func (p *IYUUAutoSeedPlugin) buildStatusPayload(ctx context.Context) map[string]any {
	p.mu.RLock()
	cfg := p.cfg
	hasTok := p.secrets.Token != ""
	live := p.live
	iyuuCli := p.iyuu
	var latest *RunHistoryItem
	if len(p.runHistory) > 0 {
		cp := p.runHistory[0]
		latest = &cp
	}
	recCount := len(p.records)
	recOK, recDry, recFail := 0, 0, 0
	for _, r := range p.records {
		switch r.Status {
		case "success":
			recOK++
		case "dry_run":
			recDry++
		default:
			recFail++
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

	var rlLimited bool
	var rlUntilStr, rlMsg string
	if iyuuCli != nil {
		limited, until, msg := iyuuCli.RateLimitStatus()
		rlLimited = limited
		rlMsg = msg
		if limited {
			rlUntilStr = until.Format("2006-01-02 15:04:05")
		}
	}

	hostDLNames := p.getHostDownloaderNames(ctx)
	sites := p.buildSiteList(ctx, false)
	okSites, warnSites, enabledSites, readySites := 0, 0, 0, 0
	for _, s := range sites {
		if b, _ := s["enabled_for_seed"].(bool); b {
			enabledSites++
			if r, _ := s["readiness_ok"].(bool); r {
				readySites++
			}
		}
		switch s["health"] {
		case "ok":
			okSites++
		case "down", "credential", "held", "rate_limited":
			warnSites++
		}
	}

	return map[string]any{
		"enabled":               cfg.Enabled,
		"configured":            hasTok && dlCount > 0,
		"has_token":             hasTok,
		"cron":                  cfg.Cron,
		"split_mode":            cfg.AutoDownloader != "",
		"auto_downloader":       cfg.AutoDownloader,
		"running":               p.running.Load(),
		"recheck_pending":       recheckPending,
		"live":                  live,
		"latest_run":            latest,
		"recent_summary":        map[string]int{"total": recCount, "success": recOK, "dry_run": recDry, "fail": recFail},
		"recent_records":        recent,
		"downloaders":           dls,
		"host_downloader_count": len(hostDLNames),
		"host_downloader_names": hostDLNames,
		"cache_counts":          p.cacheCounts(),
		"site_summary":          map[string]int{"total": len(sites), "enabled": enabledSites, "ready": readySites, "ok": okSites, "warning": warnSites},
		"iyuu_rate_limit": map[string]any{
			"limited": rlLimited,
			"until":   rlUntilStr,
			"message": rlMsg,
		},
		"capabilities": map[string]any{
			"host_downloader_add":    false,
			"site_fetch_api_channel": true,
			"site_fetch_binary_safe": false,
			"note":                   "已适配 MoviePilot-Neo-Go v1.0.9：自动经宿主 SiteFetch Web 通道解析详情页带签直链（Passkey/DownHash/AuthKey/RSSKey），API 站点自动走宿主 API 通道换取签名链接；如遇纯 Cookie 二进制下载站点，可在「下载器与站点」补充 Passkey / UID 覆盖配置。",
		},
	}
}

func (p *IYUUAutoSeedPlugin) buildSiteList(ctx context.Context, fetchIYUU bool) []map[string]any {
	hostSites := p.getHostSites(ctx, fetchIYUU)
	p.mu.RLock()
	iyuuCli := p.iyuu
	selectedList := append([]string(nil), p.cfg.Sites...)
	statusCopy := make(map[string]SiteStatusEntry, len(p.siteStatus))
	for k, v := range p.siteStatus {
		statusCopy[k] = v
	}
	roundSeq := p.roundSeq
	p.mu.RUnlock()

	iyuuSites := map[string]IYUUSite{}
	if iyuuCli != nil {
		iyuuSites = iyuuCli.GetCachedSites()
		if len(iyuuSites) == 0 && fetchIYUU {
			iyuuSites = iyuuCli.GetAllSites(ctx)
		}
	}

	selectedSet := make(map[string]bool, len(selectedList))
	for _, s := range selectedList {
		if t := strings.TrimSpace(s); t != "" {
			selectedSet[t] = true
		}
	}

	out := make([]map[string]any, 0, len(hostSites))
	seen := make(map[string]bool)
	for _, hs := range hostSites {
		dom := strings.ToLower(strings.TrimSpace(hs.Domain))
		seen[dom] = true
		st := statusCopy[dom]
		matched, isMatched := MatchIYUUSiteSummary(hs, iyuuSites)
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
		ov := p.findSiteOverride(dom)
		readinessMode, readinessLabel, readinessOK := "", "未匹配 IYUU", false
		if isMatched {
			readinessMode, readinessLabel, readinessOK = p.classifySiteDownloadReadiness(hs, ov, matched)
		}
		enabledForSeed := hs.Enabled && !hs.Public && (len(selectedSet) == 0 || selectedSet[strconv.FormatInt(hs.ID, 10)])
		out = append(out, map[string]any{
			"id":                     hs.ID,
			"name":                   hs.Name,
			"domain":                 dom,
			"enabled":                hs.Enabled,
			"public":                 hs.Public,
			"schema":                 hs.Schema,
			"has_cookie":             hs.HasCookie,
			"has_api_key":            hs.HasAPIKey,
			"has_override":           ov != nil,
			"enabled_for_seed":       enabledForSeed,
			"selected":               len(selectedSet) == 0 || selectedSet[strconv.FormatInt(hs.ID, 10)],
			"iyuu_matched":           isMatched,
			"iyuu_sid":               matched.ID,
			"iyuu_download_template": matched.DownloadPage,
			"readiness_mode":         readinessMode,
			"readiness_label":        readinessLabel,
			"readiness_ok":           readinessOK,
			"health":                 health,
			"probe_note":             st.ProbeNote,
			"fail_rounds":            st.FailRounds,
			"hold_remaining_rounds":  holdRemain,
			"total_success":          st.TotalSuccess,
			"total_fail":             st.TotalFail,
			"last_success_at":        st.LastSuccessAt,
			"last_fail_at":           st.LastFailAt,
			"last_error":             st.LastError,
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
			"enabled":               false,
			"enabled_for_seed":      false,
			"iyuu_matched":          false,
			"readiness_label":       "历史站点",
			"readiness_ok":          false,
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
	counts := map[string]int{"all": 0, "success": 0, "dry_run": 0, "failed": 0}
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
			hay := strings.ToLower(rec.TorrentName + " " + rec.SourceHash + " " + rec.TargetHash + " " + rec.ActualHash + " " + rec.SiteName + " " + rec.ErrorReason + " " + rec.ErrorDetail + " " + rec.ReadinessNote)
			if !strings.Contains(hay, kw) {
				continue
			}
		}
		counts["all"]++
		switch rec.Status {
		case "success":
			counts["success"]++
		case "dry_run":
			counts["dry_run"]++
		default:
			counts["failed"]++
		}
		switch statusF {
		case "success":
			if rec.Status != "success" && rec.Status != "dry_run" {
				continue
			}
		case "dry_run":
			if rec.Status != "dry_run" {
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
	items := filtered[start:end]
	if items == nil {
		items = []SeedRecord{}
	}
	return map[string]any{
		"items":     items,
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
			if r.Status == "success" || r.Status == "dry_run" {
				kept = append(kept, r)
			}
		}
		p.records = kept
	case "dry_run":
		var kept []SeedRecord
		for _, r := range p.records {
			if r.Status != "dry_run" {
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
