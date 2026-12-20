package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// SecretKeepSentinel is submitted by UI when an existing stored secret is unchanged.
const SecretKeepSentinel = "__KEEP__"

// DownloaderConfig defines a direct downloader connection configured inside IYUUAutoSeed
// (required because Neo-Go /host/v1/* currently provides List/Delete but not AddTorrent).
type DownloaderConfig struct {
	Name            string `json:"name"`
	Type            string `json:"type"` // qbittorrent | transmission | rtorrent
	URL             string `json:"url"`
	Username        string `json:"username,omitempty"`
	Password        string `json:"password,omitempty"` // write-only masked with __KEEP__
	APIKey          string `json:"api_key,omitempty"`  // qBittorrent 5.x Bearer API key, write-only masked
	InsecureTLS     bool   `json:"insecure_tls,omitempty"`
	SavePathMapFrom string `json:"save_path_map_from,omitempty"`
	SavePathMapTo   string `json:"save_path_map_to,omitempty"`
	Default         bool   `json:"default,omitempty"`
	Enabled         bool   `json:"enabled"`
}

// TorrentItem is the normalized torrent descriptor across all downloaders.
type TorrentItem struct {
	Hash         string
	InfoHashV1   string // BEP-52 hybrid v1 SHA-1 hash on qBittorrent 5.x when distinct from Hash
	Name         string
	SavePath     string
	Category     string
	Tags         []string
	Size         int64
	Completed    int64
	State        string
	Progress     float64 // 0.0 - 100.0
	CanSeed      bool
	IsSeeding    bool
	CompletedOK  bool
	NeedsRecheck bool
}

// SeedHash returns the 40-char SHA-1 info_hash expected by IYUU (preferring infohash_v1 on hybrid torrents).
func (t TorrentItem) SeedHash() string {
	if t.InfoHashV1 != "" {
		return t.InfoHashV1
	}
	return t.Hash
}

// AddTorrentOptions controls how a torrent file is added to a target downloader.
type AddTorrentOptions struct {
	SavePath      string
	Category      string
	Tags          []string
	SkipChecking  bool
	Paused        bool
	ReuseSavePath bool
}

// DownloaderClient is the unified direct client interface for qBittorrent / Transmission / rTorrent.
type DownloaderClient interface {
	Type() string
	Test(ctx context.Context) (version string, err error)
	ListTorrents(ctx context.Context, hashes []string) ([]TorrentItem, error)
	AddTorrent(ctx context.Context, torrentBytes []byte, opts AddTorrentOptions) (hash string, duplicate bool, err error)
	StartTorrents(ctx context.Context, hashes []string) error
	RecheckTorrents(ctx context.Context, hashes []string) error
}

func newDownloaderHTTPClient(insecureTLS bool, timeout time.Duration, jar http.CookieJar) *http.Client {
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: insecureTLS}, // user opt-in for self-signed LAN WebUI
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		Jar:       jar,
	}
}

// NewDownloaderClient instantiates the appropriate downloader adapter.
func NewDownloaderClient(cfg DownloaderConfig) (DownloaderClient, error) {
	u := strings.TrimRight(strings.TrimSpace(cfg.URL), "/")
	if u == "" {
		return nil, fmt.Errorf("下载器 %s 未配置 URL", cfg.Name)
	}
	cfg.URL = u
	switch strings.ToLower(strings.TrimSpace(cfg.Type)) {
	case "qbittorrent", "qb":
		return NewQBClient(cfg), nil
	case "transmission", "tr":
		return NewTransmissionClient(cfg), nil
	case "rtorrent", "rt":
		return NewRTorrentClient(cfg), nil
	default:
		return nil, fmt.Errorf("不支持的下载器类型: %s", cfg.Type)
	}
}

// MapSavePath applies optional cross-seed path prefix mapping.
func MapSavePath(path, fromPrefix, toPrefix string) string {
	p := strings.TrimSpace(path)
	from := strings.TrimSpace(fromPrefix)
	to := strings.TrimSpace(toPrefix)
	if p == "" || from == "" {
		return p
	}
	if strings.HasPrefix(p, from) {
		return to + strings.TrimPrefix(p, from)
	}
	return p
}

// MaskedDownloaderConfig returns a copy safe to expose to the UI (secrets replaced with __KEEP__).
func MaskedDownloaderConfig(cfg DownloaderConfig) map[string]any {
	hasPwd := cfg.Password != ""
	hasKey := cfg.APIKey != ""
	pwd := ""
	if hasPwd {
		pwd = SecretKeepSentinel
	}
	key := ""
	if hasKey {
		key = SecretKeepSentinel
	}
	return map[string]any{
		"name":               cfg.Name,
		"type":               cfg.Type,
		"url":                cfg.URL,
		"username":           cfg.Username,
		"password":           pwd,
		"has_password":       hasPwd,
		"api_key":            key,
		"has_api_key":        hasKey,
		"insecure_tls":       cfg.InsecureTLS,
		"save_path_map_from": cfg.SavePathMapFrom,
		"save_path_map_to":   cfg.SavePathMapTo,
		"default":            cfg.Default,
		"enabled":            cfg.Enabled,
	}
}
