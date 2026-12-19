package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// TransmissionClient implements Transmission RPC with X-Transmission-Session-Id 409 retry.
type TransmissionClient struct {
	mu        sync.Mutex
	cfg       DownloaderConfig
	client    *http.Client
	sessionID string
}

func NewTransmissionClient(cfg DownloaderConfig) *TransmissionClient {
	return &TransmissionClient{
		cfg:    cfg,
		client: newDownloaderHTTPClient(cfg.InsecureTLS, 25*time.Second, nil),
	}
}

func (t *TransmissionClient) Type() string { return "transmission" }

func (t *TransmissionClient) rpcURL() string {
	u := strings.TrimRight(t.cfg.URL, "/")
	if strings.HasSuffix(u, "/transmission/rpc") {
		return u
	}
	return u + "/transmission/rpc"
}

func (t *TransmissionClient) rpc(ctx context.Context, method string, args map[string]any) (json.RawMessage, error) {
	payload, err := json.Marshal(map[string]any{
		"method":    method,
		"arguments": args,
	})
	if err != nil {
		return nil, err
	}
	for attempt := 0; attempt < 3; attempt++ {
		t.mu.Lock()
		sid := t.sessionID
		t.mu.Unlock()

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.rpcURL(), bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if sid != "" {
			req.Header.Set("X-Transmission-Session-Id", sid)
		}
		if t.cfg.Username != "" || t.cfg.Password != "" {
			req.SetBasicAuth(t.cfg.Username, t.cfg.Password)
		}
		resp, err := t.client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("Transmission RPC 连接失败: %w", err)
		}
		if resp.StatusCode == http.StatusConflict {
			newSID := resp.Header.Get("X-Transmission-Session-Id")
			_ = resp.Body.Close()
			if newSID == "" {
				return nil, errors.New("Transmission 返回 409 但缺少 X-Transmission-Session-Id")
			}
			t.mu.Lock()
			t.sessionID = newSID
			t.mu.Unlock()
			continue
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 24<<20))
		_ = resp.Body.Close()
		if rerr != nil {
			return nil, rerr
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("Transmission RPC HTTP %d", resp.StatusCode)
		}
		var env struct {
			Result    string          `json:"result"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			return nil, fmt.Errorf("解析 Transmission 响应失败: %w", err)
		}
		if env.Result != "success" {
			return nil, fmt.Errorf("Transmission RPC 错误: %s", env.Result)
		}
		return env.Arguments, nil
	}
	return nil, errors.New("Transmission Session ID 协商重试超限")
}

func (t *TransmissionClient) Test(ctx context.Context) (string, error) {
	raw, err := t.rpc(ctx, "session-get", map[string]any{"fields": []string{"version"}})
	if err != nil {
		return "", err
	}
	var out struct {
		Version string `json:"version"`
	}
	_ = json.Unmarshal(raw, &out)
	return out.Version, nil
}

func (t *TransmissionClient) ListTorrents(ctx context.Context, hashes []string) ([]TorrentItem, error) {
	args := map[string]any{
		"fields": []string{"hashString", "name", "downloadDir", "totalSize", "leftUntilDone", "percentDone", "status", "labels"},
	}
	if len(hashes) > 0 {
		args["ids"] = hashes
	}
	raw, err := t.rpc(ctx, "torrent-get", args)
	if err != nil {
		return nil, err
	}
	var out struct {
		Torrents []struct {
			HashString    string   `json:"hashString"`
			Name          string   `json:"name"`
			DownloadDir   string   `json:"downloadDir"`
			TotalSize     int64    `json:"totalSize"`
			LeftUntilDone int64    `json:"leftUntilDone"`
			PercentDone   float64  `json:"percentDone"`
			Status        int      `json:"status"` // 0=stopped, 1=check_wait, 2=checking, 3=dl_wait, 4=dl, 5=seed_wait, 6=seeding
			Labels        []string `json:"labels"`
		} `json:"torrents"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	items := make([]TorrentItem, 0, len(out.Torrents))
	for _, r := range out.Torrents {
		state := trStatusName(r.Status)
		canSeed := r.Status == 0 && r.PercentDone >= 0.9999
		isSeeding := r.PercentDone >= 0.9999 && r.Status != 1 && r.Status != 2
		items = append(items, TorrentItem{
			Hash:        strings.ToLower(r.HashString),
			Name:        r.Name,
			SavePath:    r.DownloadDir,
			Tags:        r.Labels,
			Size:        r.TotalSize,
			Completed:   r.TotalSize - r.LeftUntilDone,
			State:       state,
			Progress:    r.PercentDone * 100.0,
			CanSeed:     canSeed,
			IsSeeding:   isSeeding,
			CompletedOK: r.PercentDone >= 0.9999,
		})
	}
	return items, nil
}

func trStatusName(s int) string {
	switch s {
	case 0:
		return "stopped"
	case 1:
		return "check_wait"
	case 2:
		return "checking"
	case 3:
		return "download_wait"
	case 4:
		return "downloading"
	case 5:
		return "seed_wait"
	case 6:
		return "seeding"
	default:
		return fmt.Sprintf("status_%d", s)
	}
}

func (t *TransmissionClient) AddTorrent(ctx context.Context, torrentBytes []byte, opts AddTorrentOptions) (string, bool, error) {
	args := map[string]any{
		"metainfo": base64.StdEncoding.EncodeToString(torrentBytes),
		"paused":   opts.Paused,
	}
	if opts.SavePath != "" {
		args["download-dir"] = opts.SavePath
	}
	if len(opts.Tags) > 0 {
		args["labels"] = opts.Tags
	}
	raw, err := t.rpc(ctx, "torrent-add", args)
	if err != nil {
		return "", false, err
	}
	var out struct {
		Added *struct {
			HashString string `json:"hashString"`
		} `json:"torrent-added"`
		Duplicate *struct {
			HashString string `json:"hashString"`
		} `json:"torrent-duplicate"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", false, err
	}
	if out.Added != nil && out.Added.HashString != "" {
		return strings.ToLower(out.Added.HashString), false, nil
	}
	if out.Duplicate != nil && out.Duplicate.HashString != "" {
		return strings.ToLower(out.Duplicate.HashString), true, nil
	}
	return "", false, errors.New("Transmission 未返回添加后的种子 hash")
}

func (t *TransmissionClient) StartTorrents(ctx context.Context, hashes []string) error {
	if len(hashes) == 0 {
		return nil
	}
	_, err := t.rpc(ctx, "torrent-start", map[string]any{"ids": hashes})
	return err
}

func (t *TransmissionClient) RecheckTorrents(ctx context.Context, hashes []string) error {
	if len(hashes) == 0 {
		return nil
	}
	_, err := t.rpc(ctx, "torrent-verify", map[string]any{"ids": hashes})
	return err
}
