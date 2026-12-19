package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// QBClient implements qBittorrent WebUI API v2 supporting cookie auth (4.x/5.x)
// and Bearer API key auth (5.x), plus paused/stopped compatibility.
type QBClient struct {
	mu       sync.Mutex
	cfg      DownloaderConfig
	client   *http.Client
	loggedIn bool
	version  string
	isV5     bool
}

func NewQBClient(cfg DownloaderConfig) *QBClient {
	jar, _ := cookiejar.New(nil)
	return &QBClient{
		cfg:    cfg,
		client: newDownloaderHTTPClient(cfg.InsecureTLS, 60*time.Second, jar),
	}
}

func (q *QBClient) Type() string { return "qbittorrent" }

func (q *QBClient) applyAuth(req *http.Request) {
	if strings.TrimSpace(q.cfg.APIKey) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(q.cfg.APIKey))
	}
}

func (q *QBClient) ensureLogin(ctx context.Context) error {
	if strings.TrimSpace(q.cfg.APIKey) != "" {
		return nil // Bearer API Key mode needs no cookie login
	}
	q.mu.Lock()
	if q.loggedIn {
		q.mu.Unlock()
		return nil
	}
	q.mu.Unlock()

	if q.cfg.Username == "" && q.cfg.Password == "" {
		return nil // allow localhost/IP-whitelisted WebUI
	}
	form := url.Values{
		"username": {q.cfg.Username},
		"password": {q.cfg.Password},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, q.cfg.URL+"/api/v2/auth/login", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", q.cfg.URL)
	resp, err := q.client.Do(req)
	if err != nil {
		return fmt.Errorf("qBittorrent 登录失败: %w", err)
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || strings.Contains(strings.ToLower(string(raw)), "fails") {
		return fmt.Errorf("qBittorrent 认证被拒 (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	q.mu.Lock()
	q.loggedIn = true
	q.mu.Unlock()
	return nil
}

func (q *QBClient) doRequest(ctx context.Context, method, path string, body io.Reader, contentType string) (*http.Response, error) {
	if err := q.ensureLogin(ctx); err != nil {
		return nil, err
	}
	var payload []byte
	if body != nil {
		var err error
		payload, err = io.ReadAll(body)
		if err != nil {
			return nil, err
		}
	}
	for attempt := 0; attempt < 2; attempt++ {
		var rdr io.Reader
		if payload != nil {
			rdr = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, q.cfg.URL+path, rdr)
		if err != nil {
			return nil, err
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		q.applyAuth(req)
		resp, err := q.client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusForbidden && attempt == 0 && strings.TrimSpace(q.cfg.APIKey) == "" {
			_ = resp.Body.Close()
			q.mu.Lock()
			q.loggedIn = false
			q.mu.Unlock()
			if err := q.ensureLogin(ctx); err != nil {
				return nil, err
			}
			continue
		}
		return resp, nil
	}
	return nil, errors.New("qBittorrent 请求重试失败")
}

func (q *QBClient) Test(ctx context.Context) (string, error) {
	resp, err := q.doRequest(ctx, http.MethodGet, "/api/v2/app/version", nil, "")
	if err != nil {
		return "", err
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("qBittorrent HTTP %d", resp.StatusCode)
	}
	ver := strings.TrimSpace(string(raw))
	q.mu.Lock()
	q.version = ver
	q.isV5 = strings.HasPrefix(strings.TrimPrefix(ver, "v"), "5.")
	q.mu.Unlock()
	return ver, nil
}

func (q *QBClient) detectV5(ctx context.Context) bool {
	q.mu.Lock()
	ver := q.version
	isV5 := q.isV5
	q.mu.Unlock()
	if ver != "" {
		return isV5
	}
	_, _ = q.Test(ctx)
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.isV5
}

func (q *QBClient) ListTorrents(ctx context.Context, hashes []string) ([]TorrentItem, error) {
	path := "/api/v2/torrents/info"
	if len(hashes) > 0 {
		clean := make([]string, 0, len(hashes))
		for _, h := range hashes {
			if t := strings.TrimSpace(h); t != "" {
				clean = append(clean, strings.ToLower(t))
			}
		}
		if len(clean) > 0 {
			path += "?hashes=" + url.QueryEscape(strings.Join(clean, "|"))
		}
	}
	resp, err := q.doRequest(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("qBittorrent 获取种子失败 HTTP %d", resp.StatusCode)
	}
	var rows []struct {
		Hash      string  `json:"hash"`
		Name      string  `json:"name"`
		SavePath  string  `json:"save_path"`
		Category  string  `json:"category"`
		Tags      string  `json:"tags"`
		TotalSize int64   `json:"total_size"`
		Size      int64   `json:"size"`
		Completed int64   `json:"completed"`
		State     string  `json:"state"`
		Progress  float64 `json:"progress"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("解析 qBittorrent 种子列表失败: %w", err)
	}
	out := make([]TorrentItem, 0, len(rows))
	for _, r := range rows {
		var tags []string
		for _, t := range strings.Split(r.Tags, ",") {
			if s := strings.TrimSpace(t); s != "" {
				tags = append(tags, s)
			}
		}
		size := r.TotalSize
		if size <= 0 {
			size = r.Size
		}
		st := r.State
		canSeed := st == "pausedUP" || st == "stoppedUP"
		isSeeding := st == "uploading" || st == "stalledUP" || st == "pausedUP" || st == "stoppedUP" || st == "queuedUP" || st == "forcedUP"
		completedOK := r.Progress >= 0.9999 && (r.TotalSize <= 0 || r.Completed == 0 || r.Completed == r.TotalSize)
		out = append(out, TorrentItem{
			Hash:        strings.ToLower(r.Hash),
			Name:        r.Name,
			SavePath:    r.SavePath,
			Category:    r.Category,
			Tags:        tags,
			Size:        size,
			Completed:   r.Completed,
			State:       st,
			Progress:    r.Progress * 100.0,
			CanSeed:     canSeed,
			IsSeeding:   isSeeding,
			CompletedOK: completedOK,
		})
	}
	return out, nil
}

func (q *QBClient) AddTorrent(ctx context.Context, torrentBytes []byte, opts AddTorrentOptions) (string, bool, error) {
	expectedHash, _ := TorrentInfoHash(torrentBytes)
	tempTagBytes := make([]byte, 5)
	_, _ = rand.Read(tempTagBytes)
	tempTag := "mpiyuu-" + hex.EncodeToString(tempTagBytes)

	tags := make([]string, 0, len(opts.Tags)+1)
	for _, t := range opts.Tags {
		if s := strings.TrimSpace(t); s != "" {
			tags = append(tags, s)
		}
	}
	tags = append(tags, tempTag)

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("torrents", "seed.torrent")
	if err != nil {
		return "", false, err
	}
	if _, err := fw.Write(torrentBytes); err != nil {
		return "", false, err
	}
	if opts.SavePath != "" {
		_ = mw.WriteField("savepath", opts.SavePath)
	}
	if opts.ReuseSavePath {
		_ = mw.WriteField("autoTMM", "false")
	} else if opts.Category != "" {
		_ = mw.WriteField("category", opts.Category)
	}
	_ = mw.WriteField("tags", strings.Join(tags, ","))
	if opts.SkipChecking {
		_ = mw.WriteField("skip_checking", "true")
	}
	pausedStr := strconv.FormatBool(opts.Paused)
	// Send both paused (qB 4.x) and stopped (qB 5.x) so both generations honor the flag.
	_ = mw.WriteField("paused", pausedStr)
	_ = mw.WriteField("stopped", pausedStr)
	if err := mw.Close(); err != nil {
		return "", false, err
	}

	resp, err := q.doRequest(ctx, http.MethodPost, "/api/v2/torrents/add", &buf, mw.FormDataContentType())
	if err != nil {
		return "", false, err
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	bodyText := strings.TrimSpace(string(raw))
	if resp.StatusCode != http.StatusOK || strings.EqualFold(bodyText, "Fails.") {
		return "", false, fmt.Errorf("qBittorrent 添加任务失败 (HTTP %d): %s", resp.StatusCode, bodyText)
	}

	// Find hash by temp tag or fallback to expectedHash.
	foundHash := ""
	for i := 0; i < 3; i++ {
		items, lerr := q.ListTorrents(ctx, nil)
		if lerr == nil {
			for _, it := range items {
				for _, t := range it.Tags {
					if t == tempTag {
						foundHash = it.Hash
						break
					}
				}
				if foundHash != "" {
					break
				}
			}
		}
		if foundHash != "" {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if foundHash == "" {
		foundHash = expectedHash
	}

	if foundHash != "" && opts.ReuseSavePath && opts.Category != "" {
		_ = q.setCategory(ctx, foundHash, opts.Category)
	}
	q.cleanupTempTag(ctx, foundHash, tempTag)
	return foundHash, false, nil
}

func (q *QBClient) setCategory(ctx context.Context, hash, category string) error {
	form := url.Values{"hashes": {hash}, "category": {category}}
	resp, err := q.doRequest(ctx, http.MethodPost, "/api/v2/torrents/setCategory", strings.NewReader(form.Encode()), "application/x-www-form-urlencoded")
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

func (q *QBClient) cleanupTempTag(ctx context.Context, hash, tag string) {
	if hash != "" {
		form := url.Values{"hashes": {hash}, "tags": {tag}}
		if resp, err := q.doRequest(ctx, http.MethodPost, "/api/v2/torrents/removeTags", strings.NewReader(form.Encode()), "application/x-www-form-urlencoded"); err == nil {
			_ = resp.Body.Close()
		}
	}
	form := url.Values{"tags": {tag}}
	if resp, err := q.doRequest(ctx, http.MethodPost, "/api/v2/torrents/deleteTags", strings.NewReader(form.Encode()), "application/x-www-form-urlencoded"); err == nil {
		_ = resp.Body.Close()
	}
}

func (q *QBClient) StartTorrents(ctx context.Context, hashes []string) error {
	if len(hashes) == 0 {
		return nil
	}
	form := url.Values{"hashes": {strings.Join(hashes, "|")}}
	primary := "/api/v2/torrents/resume"
	secondary := "/api/v2/torrents/start"
	if q.detectV5(ctx) {
		primary, secondary = secondary, primary
	}
	resp, err := q.doRequest(ctx, http.MethodPost, primary, strings.NewReader(form.Encode()), "application/x-www-form-urlencoded")
	if err != nil {
		return err
	}
	code := resp.StatusCode
	_ = resp.Body.Close()
	if code == http.StatusNotFound {
		resp2, err2 := q.doRequest(ctx, http.MethodPost, secondary, strings.NewReader(form.Encode()), "application/x-www-form-urlencoded")
		if err2 != nil {
			return err2
		}
		code2 := resp2.StatusCode
		_ = resp2.Body.Close()
		if code2 >= 400 {
			return fmt.Errorf("qBittorrent 启动种子失败 HTTP %d", code2)
		}
		return nil
	}
	if code >= 400 {
		return fmt.Errorf("qBittorrent 启动种子失败 HTTP %d", code)
	}
	return nil
}

func (q *QBClient) RecheckTorrents(ctx context.Context, hashes []string) error {
	if len(hashes) == 0 {
		return nil
	}
	form := url.Values{"hashes": {strings.Join(hashes, "|")}}
	resp, err := q.doRequest(ctx, http.MethodPost, "/api/v2/torrents/recheck", strings.NewReader(form.Encode()), "application/x-www-form-urlencoded")
	if err != nil {
		return err
	}
	code := resp.StatusCode
	_ = resp.Body.Close()
	if code >= 400 {
		return fmt.Errorf("qBittorrent 发起校验失败 HTTP %d", code)
	}
	return nil
}
