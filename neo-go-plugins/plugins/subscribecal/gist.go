package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultGitHubAPIBase         = "https://api.github.com"
	defaultGitHubDeviceCodeURL   = "https://github.com/login/device/code"
	defaultGitHubOAuthTokenURL   = "https://github.com/login/oauth/access_token"
	defaultGitHubOAuthClientID   = "Ov23limvKrKEoBPx3Qf3"
)

// GitHubAuth holds stored GitHub credentials in isolated KV (__github_auth__).
type GitHubAuth struct {
	Token string `json:"token"`
	User  string `json:"user"`
	Mode  string `json:"mode"`
}

// GistMeta tracks the last successful or attempted Gist sync state.
type GistMeta struct {
	GistID       string `json:"gist_id,omitempty"`
	Owner        string `json:"owner,omitempty"`
	GistFilename string `json:"gist_filename,omitempty"`
	HTMLURL      string `json:"html_url,omitempty"`
	ContentHash  string `json:"content_hash,omitempty"`
	LastSyncAt   string `json:"last_sync_at,omitempty"`
	LastError    string `json:"last_error,omitempty"`
	EventCount   int    `json:"event_count"`
}

// GistStatusPayload is returned to the UI without ever exposing plaintext tokens.
type GistStatusPayload struct {
	Enabled              bool               `json:"enabled"`
	AuthMode             string             `json:"auth_mode"`
	Authenticated        bool               `json:"authenticated"`
	GitHubUser           string             `json:"github_user"`
	GistID               string             `json:"gist_id"`
	GistFilename         string             `json:"gist_filename"`
	GistProxy            string             `json:"gist_proxy"`
	GistPublic           bool               `json:"gist_public"`
	RawURL               string             `json:"raw_url"`
	SubscribeURL         string             `json:"subscribe_url"`
	HTMLURL              string             `json:"html_url"`
	LastSyncAt           string             `json:"last_sync_at"`
	LastError            string             `json:"last_error"`
	EventCount           int                `json:"event_count"`
	DefaultOAuthClientID string             `json:"default_oauth_client_id"`
	HasCustomClientID    bool               `json:"has_custom_oauth_client_id"`
	Mirrors              []GistMirrorPreset `json:"mirrors"`
}

// GitHubUserInfo holds verified account metadata (no secrets).
type GitHubUserInfo struct {
	Login        string   `json:"login"`
	AvatarURL    string   `json:"avatar_url,omitempty"`
	Scopes       []string `json:"scopes"`
	HasGistScope bool     `json:"has_gist_scope"`
}

type oauthSession struct {
	DeviceCode string
	ClientID   string
	Interval   int
	ExpiresAt  time.Time
}

type githubEndpoints struct {
	APIBase        string
	DeviceCodeURL  string
	OAuthTokenURL  string
}

func defaultGitHubEndpoints() githubEndpoints {
	return githubEndpoints{
		APIBase:       defaultGitHubAPIBase,
		DeviceCodeURL: defaultGitHubDeviceCodeURL,
		OAuthTokenURL: defaultGitHubOAuthTokenURL,
	}
}

func (p *SubscribeCalPlugin) githubRequest(ctx context.Context, method, targetURL, token string, body any, extraHeaders map[string]string) (int, []byte, http.Header, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, targetURL, reader)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "MoviePilot-SubscribeCal/2.3")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	cli := p.httpClient
	if cli == nil {
		cli = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := cli.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, nil, resp.Header, err
	}
	return resp.StatusCode, raw, resp.Header, nil
}

func (p *SubscribeCalPlugin) verifyGitHubToken(ctx context.Context, token string) (bool, string, GitHubUserInfo) {
	clean := strings.TrimSpace(token)
	if clean == "" {
		return false, "请先填写 GitHub Token", GitHubUserInfo{}
	}
	status, raw, hdr, err := p.githubRequest(ctx, http.MethodGet, p.ghEndpoints.APIBase+"/user", clean, nil, nil)
	if err != nil || status == 0 {
		return false, "无法连接 GitHub API，请检查网络或代理设置", GitHubUserInfo{}
	}
	if status == http.StatusUnauthorized {
		return false, "GitHub Token 无效或已过期", GitHubUserInfo{}
	}
	var payload map[string]any
	_ = json.Unmarshal(raw, &payload)
	login, _ := payload["login"].(string)
	if status != http.StatusOK || login == "" {
		msg, _ := payload["message"].(string)
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", status)
		}
		return false, "GitHub 验证失败：" + msg, GitHubUserInfo{}
	}
	avatarURL, _ := payload["avatar_url"].(string)
	rawScopes := hdr.Get("X-OAuth-Scopes")
	var scopes []string
	hasGist := true
	if strings.TrimSpace(rawScopes) != "" {
		hasGist = false
		for _, s := range strings.Split(rawScopes, ",") {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			scopes = append(scopes, s)
			if s == "gist" {
				hasGist = true
			}
		}
	}
	info := GitHubUserInfo{
		Login:        login,
		AvatarURL:    avatarURL,
		Scopes:       scopes,
		HasGistScope: hasGist,
	}
	if !hasGist {
		return false, fmt.Sprintf("账号 @%s 的 Token 缺少 gist 权限，请勾选 gist 后重新生成", login), info
	}
	return true, fmt.Sprintf("验证成功：@%s", login), info
}

func (p *SubscribeCalPlugin) buildGistStatus(meta GistMeta) GistStatusPayload {
	p.mu.RLock()
	cfg := p.cfg
	hasToken := p.githubToken != ""
	user := p.githubUser
	p.mu.RUnlock()

	owner := user
	if owner == "" {
		owner = meta.Owner
	}
	gistID := cfg.GistID
	if gistID == "" {
		gistID = meta.GistID
	}
	filename := NormalizeGistFilename(cfg.GistFilename)
	rawURL := BuildGistRawURL(owner, gistID, filename)
	subURL := BuildGistSubscribeURL(rawURL, cfg.GistProxy)
	htmlURL := meta.HTMLURL
	if htmlURL == "" && owner != "" && gistID != "" {
		htmlURL = fmt.Sprintf("https://gist.github.com/%s/%s", url.PathEscape(owner), url.PathEscape(gistID))
	}
	return GistStatusPayload{
		Enabled:              cfg.GistEnabled,
		AuthMode:             cfg.GitHubAuthMode,
		Authenticated:        hasToken,
		GitHubUser:           owner,
		GistID:               gistID,
		GistFilename:         filename,
		GistProxy:            cfg.GistProxy,
		GistPublic:           cfg.GistPublic,
		RawURL:               rawURL,
		SubscribeURL:         subURL,
		HTMLURL:              htmlURL,
		LastSyncAt:           meta.LastSyncAt,
		LastError:            meta.LastError,
		EventCount:           meta.EventCount,
		DefaultOAuthClientID: defaultGitHubOAuthClientID,
		HasCustomClientID:    cfg.GitHubOAuthClientID != "",
		Mirrors:              DefaultGistMirrors,
	}
}

func (p *SubscribeCalPlugin) syncToGist(ctx context.Context, force bool, overrides map[string]any) (bool, string, GistStatusPayload) {
	if !p.gistMu.TryLock() {
		meta := p.loadGistMeta(ctx)
		return true, "正在同步到 GitHub Gist，请稍候", p.buildGistStatus(meta)
	}
	defer p.gistMu.Unlock()

	p.mu.RLock()
	cfg := p.cfg
	token := p.githubToken
	curUser := p.githubUser
	p.mu.RUnlock()

	if overrides != nil {
		if rawTok, ok := overrides["github_token"].(string); ok {
			t := strings.TrimSpace(rawTok)
			if t != "" && t != TokenKeepSentinel {
				token = t
			}
		}
	}
	if token == "" {
		return false, "尚未配置 GitHub Token 或完成 OAuth 授权", p.buildGistStatus(p.loadGistMeta(ctx))
	}

	calName := cfg.CalName
	filename := NormalizeGistFilename(cfg.GistFilename)
	gistID := cfg.GistID
	gistPublic := cfg.GistPublic
	gistProxy := cfg.GistProxy
	authMode := cfg.GitHubAuthMode
	gistEnabled := cfg.GistEnabled
	if overrides != nil {
		if v, ok := overrides["calname"].(string); ok && strings.TrimSpace(v) != "" {
			calName = strings.TrimSpace(v)
		}
		if v, ok := overrides["gist_filename"].(string); ok && strings.TrimSpace(v) != "" {
			filename = NormalizeGistFilename(v)
		}
		if v, ok := overrides["gist_id"].(string); ok {
			gistID = strings.TrimSpace(v)
		}
		if v, ok := overrides["gist_public"].(bool); ok {
			gistPublic = v
		}
		if v, ok := overrides["gist_proxy"].(string); ok {
			gistProxy = NormalizeProxyPrefix(v)
		}
		if v, ok := overrides["github_auth_mode"].(string); ok {
			m := strings.ToLower(strings.TrimSpace(v))
			if m == "oauth" || m == "token" {
				authMode = m
			}
		}
		if v, ok := overrides["gist_enabled"].(bool); ok {
			gistEnabled = v
		}
	}

	events := p.collectStoredEvents(ctx)
	icsContent := GenerateICS(events, calName, cfg.TZ)
	stable := StripDTStamp(icsContent)
	sum := sha256.Sum256([]byte(stable))
	contentHash := hex.EncodeToString(sum[:])

	meta := p.loadGistMeta(ctx)
	if !force && gistID != "" && meta.GistID == gistID && meta.GistFilename == filename && meta.ContentHash == contentHash && meta.Owner != "" {
		return true, "日历内容无变化，无需重复同步", p.buildGistStatus(meta)
	}

	payload := map[string]any{
		"description": "MoviePilot 订阅日历 - " + calName,
		"files": map[string]any{
			filename: map[string]any{"content": icsContent},
		},
	}

	var (
		status int
		raw    []byte
		err    error
	)
	if gistID != "" {
		status, raw, _, err = p.githubRequest(ctx, http.MethodPatch,
			p.ghEndpoints.APIBase+"/gists/"+url.PathEscape(gistID), token, payload, nil)
		if err == nil && status == http.StatusNotFound {
			gistID = ""
		}
	}
	if gistID == "" {
		createBody := map[string]any{
			"description": payload["description"],
			"public":      gistPublic,
			"files":       payload["files"],
		}
		status, raw, _, err = p.githubRequest(ctx, http.MethodPost,
			p.ghEndpoints.APIBase+"/gists", token, createBody, nil)
	}

	var respData map[string]any
	_ = json.Unmarshal(raw, &respData)
	newGistID, _ := respData["id"].(string)
	if err != nil || (status != http.StatusOK && status != http.StatusCreated) || newGistID == "" {
		detail := "无法连接 GitHub API，请检查网络或系统代理"
		if err == nil {
			if m, ok := respData["message"].(string); ok && m != "" {
				detail = m
			} else {
				detail = fmt.Sprintf("HTTP %d", status)
			}
		}
		errMsg := "同步到 GitHub Gist 失败：" + detail
		meta.LastError = errMsg
		p.saveGistMeta(ctx, meta)
		return false, errMsg, p.buildGistStatus(meta)
	}

	owner := curUser
	if ownerObj, ok := respData["owner"].(map[string]any); ok {
		if login, ok := ownerObj["login"].(string); ok && login != "" {
			owner = login
		}
	}
	htmlURL, _ := respData["html_url"].(string)
	nowText := time.Now().In(LoadLocation(cfg.TZ)).Format("2006-01-02 15:04:05")

	p.mu.Lock()
	tokenChanged := token != p.githubToken
	userChanged := owner != "" && owner != p.githubUser
	p.githubToken = token
	if owner != "" {
		p.githubUser = owner
	}
	cfgChanged := false
	if newGistID != p.cfg.GistID {
		p.cfg.GistID = newGistID
		cfgChanged = true
	}
	if owner != "" && owner != p.cfg.GitHubUser {
		p.cfg.GitHubUser = owner
		cfgChanged = true
	}
	if filename != p.cfg.GistFilename {
		p.cfg.GistFilename = filename
		cfgChanged = true
	}
	if authMode != p.cfg.GitHubAuthMode {
		p.cfg.GitHubAuthMode = authMode
		cfgChanged = true
	}
	if overrides != nil {
		if _, ok := overrides["gist_proxy"]; ok && gistProxy != p.cfg.GistProxy {
			p.cfg.GistProxy = gistProxy
			cfgChanged = true
		}
		if _, ok := overrides["gist_public"]; ok && gistPublic != p.cfg.GistPublic {
			p.cfg.GistPublic = gistPublic
			cfgChanged = true
		}
		if _, ok := overrides["gist_enabled"]; ok && gistEnabled != p.cfg.GistEnabled {
			p.cfg.GistEnabled = gistEnabled
			cfgChanged = true
		}
	}
	p.mu.Unlock()

	if tokenChanged || userChanged {
		p.saveGitHubAuth(ctx, GitHubAuth{Token: token, User: owner, Mode: authMode})
	}
	if cfgChanged {
		p.persistConfig(ctx)
	}

	newMeta := GistMeta{
		GistID:       newGistID,
		Owner:        owner,
		GistFilename: filename,
		HTMLURL:      htmlURL,
		ContentHash:  contentHash,
		LastSyncAt:   nowText,
		LastError:    "",
		EventCount:   len(events),
	}
	p.saveGistMeta(ctx, newMeta)
	return true, fmt.Sprintf("已同步到 GitHub Gist（共 %d 条日程）", len(events)), p.buildGistStatus(newMeta)
}

func (p *SubscribeCalPlugin) pruneOAuthSessions() {
	now := time.Now()
	p.mu.Lock()
	for k, v := range p.oauthSessions {
		if !v.ExpiresAt.After(now) {
			delete(p.oauthSessions, k)
		}
	}
	p.mu.Unlock()
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
