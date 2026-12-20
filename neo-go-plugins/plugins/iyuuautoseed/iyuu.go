package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	defaultIYUUAPIBase = "https://2025.iyuu.cn"
	iyuuClientVersion  = "8.2.0"
	iyuuErrorCooldown  = 300 * time.Second
	iyuuRequestTimeout = 60 * time.Second
	iyuuRetryBackoff   = 2 * time.Second

	// Distinct internal error codes (negative so they never collide with business code 0 or HTTP status codes).
	iyuuCodeParseErr     = -1
	iyuuCodeTransportErr = -2
)

var (
	schemeRe     = regexp.MustCompile(`(?i)^https?://`)
	compactSepRe = regexp.MustCompile(`[\s\-_.·]+`)

	// Sites supporting IYUU cooperative signature download (/reseed/sites/signature), per ledccn/iyuuplus-dev BaseDriver.
	iyuuSignatureSites = map[string]bool{
		"hddolby": true,
		"pthome":  true,
		"hdhome":  true,
	}
)

// IYUUSite describes a site entry returned by /reseed/sites/index.
type IYUUSite struct {
	ID             string `json:"-"`
	RawID          any    `json:"id"`
	Site           string `json:"site"`
	Nickname       string `json:"nickname"`
	BaseURL        string `json:"base_url"`
	DownloadPage   string `json:"download_page"`
	DetailsPage    string `json:"details_page"`
	IsHTTPS        any    `json:"is_https"`
	CookieRequired any    `json:"cookie_required"`
}

// NeedCookie reports whether IYUU marks this site as requiring cookies for downloads.
func (s IYUUSite) NeedCookie() bool {
	switch v := s.CookieRequired.(type) {
	case bool:
		return v
	case float64:
		return v != 0
	case int:
		return v != 0
	case string:
		t := strings.TrimSpace(strings.ToLower(v))
		return t == "1" || t == "true"
	}
	return false
}

// NormalizedBaseURL builds a scheme-qualified base URL honoring IYUU's is_https flag.
func (s IYUUSite) NormalizedBaseURL() string {
	host := strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	if host == "" {
		return ""
	}
	if schemeRe.MatchString(host) {
		return host
	}
	scheme := "https"
	switch v := s.IsHTTPS.(type) {
	case float64:
		if int(v) == 0 {
			scheme = "http"
		}
	case int:
		if v == 0 {
			scheme = "http"
		}
	case string:
		if strings.TrimSpace(v) == "0" {
			scheme = "http"
		}
	}
	return scheme + "://" + host
}

// SupportsIYUUSignature reports whether this IYUU site supports /reseed/sites/signature.
func (s IYUUSite) SupportsIYUUSignature() bool {
	return iyuuSignatureSites[strings.ToLower(strings.TrimSpace(s.Site))]
}

// IYUUSeedCandidate represents a cross-seed candidate torrent from /reseed/index/index.
type IYUUSeedCandidate struct {
	SID       string `json:"sid"`
	TorrentID string `json:"torrent_id"`
	InfoHash  string `json:"info_hash"`
	Name      string `json:"name,omitempty"`
}

type cachedSignature struct {
	signString string
	expiresAt  time.Time
}

// IYUUClient aligns with ledccn/iyuuplus-dev & iyuu_helper.py v8.2.0:
// cooldown, 429 rate-limit guard, timestamp retry, cooperative signature, and subset->full fallback.
type IYUUClient struct {
	mu                sync.Mutex
	apiBase           string
	token             string
	httpClient        *http.Client
	sites             map[string]IYUUSite
	sidSHA1           string
	sitesStale        bool
	reportFullOnly    bool
	fallbackAttempted bool
	reportSIDs        []string
	hasReportSIDs     bool
	sitesErr          string
	sitesFailedAt     time.Time
	sidSHA1Err        string
	sidSHA1FailedAt   time.Time
	sidSHA1Code       int
	rateLimitedUntil  time.Time
	rateLimitMsg      string
	sigCache          map[string]cachedSignature
}

// NewIYUUClient creates an IYUU API client.
func NewIYUUClient(token string, cli *http.Client) *IYUUClient {
	if cli == nil {
		cli = &http.Client{Timeout: iyuuRequestTimeout}
	}
	return &IYUUClient{
		apiBase:    defaultIYUUAPIBase,
		token:      strings.TrimSpace(token),
		httpClient: cli,
		sites:      make(map[string]IYUUSite),
		sigCache:   make(map[string]cachedSignature),
	}
}

func (c *IYUUClient) SetToken(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := strings.TrimSpace(token)
	if t != c.token {
		c.token = t
		c.sidSHA1 = ""
		c.sitesStale = true
		c.sitesErr = ""
		c.sidSHA1Err = ""
		c.rateLimitedUntil = time.Time{}
		c.rateLimitMsg = ""
		c.sigCache = make(map[string]cachedSignature)
	}
}

func (c *IYUUClient) SetAPIBase(base string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if b := strings.TrimRight(strings.TrimSpace(base), "/"); b != "" {
		c.apiBase = b
	}
}

func (c *IYUUClient) APIBase() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.apiBase
}

func (c *IYUUClient) Token() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token
}

func (c *IYUUClient) RateLimitStatus() (bool, time.Time, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.rateLimitedUntil.IsZero() && time.Now().Before(c.rateLimitedUntil) {
		return true, c.rateLimitedUntil, c.rateLimitMsg
	}
	return false, time.Time{}, ""
}

func (c *IYUUClient) ResetSites() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sitesStale = true
	c.sidSHA1 = ""
	c.sitesErr = ""
	c.sitesFailedAt = time.Time{}
	c.sidSHA1Err = ""
	c.sidSHA1FailedAt = time.Time{}
	c.sidSHA1Code = 0
	c.reportSIDs = nil
	c.hasReportSIDs = false
	c.fallbackAttempted = false
}

func (c *IYUUClient) SetReportSIDs(sids []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	clean := make([]string, 0, len(sids))
	seen := make(map[string]struct{}, len(sids))
	for _, s := range sids {
		if t := strings.TrimSpace(s); t != "" {
			if _, dup := seen[t]; dup {
				continue
			}
			seen[t] = struct{}{}
			clean = append(clean, t)
		}
	}
	c.reportSIDs = clean
	c.hasReportSIDs = true
}

func (c *IYUUClient) GetCachedSites() map[string]IYUUSite {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]IYUUSite, len(c.sites))
	for k, v := range c.sites {
		out[k] = v
	}
	return out
}

func (c *IYUUClient) recordRateLimit(headers http.Header, msg string) {
	until := time.Now().Add(iyuuErrorCooldown)
	if headers != nil {
		if resetStr := strings.TrimSpace(headers.Get("X-RateLimit-Reset")); resetStr != "" {
			if ts, err := strconv.ParseInt(resetStr, 10, 64); err == nil && ts > time.Now().Unix() {
				candidate := time.Unix(ts, 0)
				if candidate.Before(time.Now().Add(24 * time.Hour)) {
					until = candidate
				}
			}
		} else if raStr := strings.TrimSpace(headers.Get("Retry-After")); raStr != "" {
			if sec, err := strconv.Atoi(raStr); err == nil && sec > 0 && sec <= 86400 {
				until = time.Now().Add(time.Duration(sec) * time.Second)
			}
		}
	}
	c.mu.Lock()
	c.rateLimitedUntil = until
	c.rateLimitMsg = msg
	c.mu.Unlock()
}

func (c *IYUUClient) doRequest(ctx context.Context, path, method string, params map[string]any, retry bool) (json.RawMessage, string, int) {
	if limited, until, rmsg := c.RateLimitStatus(); limited {
		rem := int(time.Until(until).Seconds())
		if rem < 1 {
			rem = 1
		}
		return nil, fmt.Sprintf("IYUU 接口限流冷却中（剩余 %d 秒）：%s", rem, rmsg), http.StatusTooManyRequests
	}

	attempts := 1
	if retry {
		attempts = 2
	}
	for attempt := 0; attempt < attempts; attempt++ {
		if params != nil {
			if _, ok := params["timestamp"]; ok {
				params["timestamp"] = time.Now().Unix()
			}
		}
		var bodyReader io.Reader
		target := strings.TrimRight(c.APIBase(), "/") + path
		if method == http.MethodPost {
			b, err := json.Marshal(params)
			if err != nil {
				return nil, "序列化 IYUU 请求失败：" + err.Error(), iyuuCodeParseErr
			}
			bodyReader = bytes.NewReader(b)
		} else if len(params) > 0 {
			q := url.Values{}
			for k, v := range params {
				q.Set(k, fmt.Sprint(v))
			}
			target += "?" + q.Encode()
		}
		req, err := http.NewRequestWithContext(ctx, method, target, bodyReader)
		if err != nil {
			return nil, "构造 IYUU 请求失败：" + err.Error(), iyuuCodeParseErr
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("token", c.Token())
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.httpClient.Do(req)
		if err != nil {
			if attempt+1 < attempts && ctx.Err() == nil {
				select {
				case <-time.After(iyuuRetryBackoff):
					continue
				case <-ctx.Done():
					return nil, "任务已取消", iyuuCodeTransportErr
				}
			}
			return nil, "请求IYUU失败，未获取到返回信息", iyuuCodeTransportErr
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		_ = resp.Body.Close()
		if rerr != nil {
			return nil, "读取 IYUU 响应失败：" + rerr.Error(), iyuuCodeTransportErr
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			var payload struct {
				Msg string `json:"msg"`
			}
			_ = json.Unmarshal(raw, &payload)
			msg := fmt.Sprintf("请求IYUU失败，状态码：429，返回信息：%s", nonEmpty(payload.Msg, resp.Status))
			c.recordRateLimit(resp.Header, msg)
			return nil, msg, http.StatusTooManyRequests
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			if resp.StatusCode == http.StatusBadRequest && attempt+1 < attempts {
				var payload struct {
					Msg string `json:"msg"`
				}
				_ = json.Unmarshal(raw, &payload)
				detail := payload.Msg
				if detail == "" {
					detail = string(raw)
				}
				if strings.Contains(detail, "时间戳") {
					continue
				}
			}
			return nil, fmt.Sprintf("请求IYUU失败，状态码：%d，错误原因：%s", resp.StatusCode, resp.Status), resp.StatusCode
		}
		var env struct {
			Code any             `json:"code"`
			Msg  string          `json:"msg"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			preview := string(raw)
			if len(preview) > 200 {
				preview = preview[:200]
			}
			preview = strings.ReplaceAll(preview, "\n", `\n`)
			return nil, fmt.Sprintf("请求IYUU失败，响应解析失败：状态码：%d，响应前缀：%s", resp.StatusCode, preview), iyuuCodeParseErr
		}
		code := parseIYUUCode(env.Code)
		if code == 0 {
			return env.Data, "", 0
		}
		if code == http.StatusTooManyRequests {
			msg := fmt.Sprintf("请求IYUU失败，状态码：429，返回信息：%s", env.Msg)
			c.recordRateLimit(resp.Header, msg)
			return nil, msg, http.StatusTooManyRequests
		}
		if code == http.StatusBadRequest && strings.Contains(env.Msg, "时间戳") && attempt+1 < attempts {
			continue
		}
		return nil, fmt.Sprintf("请求IYUU失败，状态码：%d，返回信息：%s", code, env.Msg), code
	}
	return nil, "请求IYUU失败，未获取到返回信息", iyuuCodeTransportErr
}

func parseIYUUCode(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(x))
		if err == nil {
			return n
		}
	}
	return iyuuCodeParseErr
}

func anyIDString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(x)
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	default:
		return strings.TrimSpace(fmt.Sprint(v))
	}
}

func parseIYUUSitesData(data json.RawMessage) map[string]IYUUSite {
	var wrapper struct {
		Sites []IYUUSite `json:"sites"`
	}
	if err := json.Unmarshal(data, &wrapper); err != nil {
		return map[string]IYUUSite{}
	}
	out := make(map[string]IYUUSite, len(wrapper.Sites))
	for _, s := range wrapper.Sites {
		id := anyIDString(s.RawID)
		if id == "" {
			continue
		}
		s.ID = id
		out[id] = s
	}
	return out
}

// TestConnection verifies token validity and refreshes cached IYUU site metadata.
func (c *IYUUClient) TestConnection(ctx context.Context) (bool, string, map[string]IYUUSite) {
	if c.Token() == "" {
		return false, "请先填写 IYUU Token", nil
	}
	data, msg, code := c.doRequest(ctx, "/reseed/sites/index", http.MethodGet, nil, false)
	if data != nil && code == 0 {
		sites := parseIYUUSitesData(data)
		c.mu.Lock()
		c.sites = sites
		c.sitesStale = false
		c.sitesErr = ""
		c.sitesFailedAt = time.Time{}
		c.mu.Unlock()
		return true, fmt.Sprintf("连接成功，IYUU 支持 %d 个辅种站点", len(sites)), sites
	}
	if code == 401 || code == 403 {
		return false, "IYUU 鉴权失败，请检查 Token 是否正确：" + msg, nil
	}
	if msg == "" {
		msg = "无法连接 IYUU 接口"
	}
	return false, msg, nil
}

func (c *IYUUClient) GetAllSites(ctx context.Context) map[string]IYUUSite {
	c.mu.Lock()
	if len(c.sites) > 0 && !c.sitesStale {
		cp := make(map[string]IYUUSite, len(c.sites))
		for k, v := range c.sites {
			cp[k] = v
		}
		c.mu.Unlock()
		return cp
	}
	if c.sitesErr != "" && time.Since(c.sitesFailedAt) < iyuuErrorCooldown {
		cp := make(map[string]IYUUSite, len(c.sites))
		for k, v := range c.sites {
			cp[k] = v
		}
		c.mu.Unlock()
		return cp
	}
	c.mu.Unlock()

	data, msg, code := c.doRequest(ctx, "/reseed/sites/index", http.MethodGet, nil, true)
	c.mu.Lock()
	defer c.mu.Unlock()
	if data != nil && code == 0 {
		c.sites = parseIYUUSitesData(data)
		c.sitesStale = false
		c.sitesErr = ""
		c.sitesFailedAt = time.Time{}
	} else {
		if msg == "" {
			msg = "未返回站点清单"
		}
		c.sitesErr = msg
		c.sitesFailedAt = time.Now()
	}
	cp := make(map[string]IYUUSite, len(c.sites))
	for k, v := range c.sites {
		cp[k] = v
	}
	return cp
}

func (c *IYUUClient) GetSite(ctx context.Context, sid string) (IYUUSite, bool) {
	if strings.TrimSpace(sid) == "" {
		return IYUUSite{}, false
	}
	sites := c.GetAllSites(ctx)
	s, ok := sites[strings.TrimSpace(sid)]
	return s, ok
}

// GetSiteSignature requests a short-lived cooperative download signature from IYUU (/reseed/sites/signature).
// Supported on hddolby / pthome / hdhome (matching ledccn/iyuuplus-dev BaseDriver::getSiteUserSignature).
func (c *IYUUClient) GetSiteSignature(ctx context.Context, uid, sid string) (string, error) {
	uid = strings.TrimSpace(uid)
	sid = strings.TrimSpace(sid)
	if uid == "" || sid == "" {
		return "", fmt.Errorf("缺少用户 UID 或站点 SID")
	}
	cacheKey := sid + ":" + uid
	c.mu.Lock()
	if cached, ok := c.sigCache[cacheKey]; ok && time.Now().Before(cached.expiresAt) {
		c.mu.Unlock()
		return cached.signString, nil
	}
	c.mu.Unlock()

	data, msg, code := c.doRequest(ctx, "/reseed/sites/signature", http.MethodGet, map[string]any{
		"user_id": uid,
		"sid":     sid,
	}, false)
	if data == nil || code != 0 {
		return "", fmt.Errorf("%s", nonEmpty(msg, "获取 IYUU 合作站点下载签名失败"))
	}
	var payload struct {
		SignString string `json:"signString"`
		ExpiresIn  int    `json:"expires_in"`
	}
	if err := json.Unmarshal(data, &payload); err != nil || strings.TrimSpace(payload.SignString) == "" {
		return "", fmt.Errorf("IYUU 未返回有效站点签名 signString")
	}
	ttl := payload.ExpiresIn
	if ttl <= 120 {
		ttl = 600
	} else {
		ttl -= 60
	}
	c.mu.Lock()
	c.sigCache[cacheKey] = cachedSignature{
		signString: strings.TrimSpace(payload.SignString),
		expiresAt:  time.Now().Add(time.Duration(ttl) * time.Second),
	}
	c.mu.Unlock()
	return strings.TrimSpace(payload.SignString), nil
}

func (c *IYUUClient) reportExisting(ctx context.Context) (string, string, int) {
	sites := c.GetAllSites(ctx)
	c.mu.Lock()
	if len(sites) == 0 {
		errMsg := c.sitesErr
		if errMsg == "" {
			errMsg = "未获取到站点清单"
		}
		c.sidSHA1Err = errMsg
		c.mu.Unlock()
		return "", errMsg, iyuuCodeTransportErr
	}
	if c.hasReportSIDs && len(c.reportSIDs) == 0 {
		c.hasReportSIDs = false
		c.reportSIDs = nil
	}
	if c.sidSHA1Err != "" && time.Since(c.sidSHA1FailedAt) < iyuuErrorCooldown {
		errMsg, code := c.sidSHA1Err, c.sidSHA1Code
		c.mu.Unlock()
		return "", errMsg, code
	}
	var sidList []any
	if c.reportFullOnly || !c.hasReportSIDs {
		keys := make([]string, 0, len(sites))
		for k := range sites {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if n, err := strconv.Atoi(k); err == nil {
				sidList = append(sidList, n)
			} else {
				sidList = append(sidList, k)
			}
		}
	} else {
		for _, k := range c.reportSIDs {
			if n, err := strconv.Atoi(k); err == nil {
				sidList = append(sidList, n)
			} else {
				sidList = append(sidList, k)
			}
		}
	}
	c.mu.Unlock()

	data, msg, code := c.doRequest(ctx, "/reseed/sites/reportExisting", http.MethodPost, map[string]any{"sid_list": sidList}, false)
	c.mu.Lock()
	defer c.mu.Unlock()
	if data != nil && code == 0 {
		var res struct {
			SIDSHA1 string `json:"sid_sha1"`
		}
		_ = json.Unmarshal(data, &res)
		if res.SIDSHA1 != "" {
			c.sidSHA1 = res.SIDSHA1
			c.sidSHA1Err = ""
			c.sidSHA1Code = 0
			c.sidSHA1FailedAt = time.Time{}
			return res.SIDSHA1, "", 0
		}
	}
	if msg == "" {
		msg = "未返回站点哈希"
	}
	c.sidSHA1Err = msg
	c.sidSHA1Code = code
	c.sidSHA1FailedAt = time.Now()
	return "", msg, code
}

func (c *IYUUClient) reseedIndex(ctx context.Context, jsonHashes, sha1Hex, sidSHA1 string) (map[string][]IYUUSeedCandidate, string, int) {
	data, msg, code := c.doRequest(ctx, "/reseed/index/index", http.MethodPost, map[string]any{
		"hash":      jsonHashes,
		"sha1":      sha1Hex,
		"sid_sha1":  sidSHA1,
		"timestamp": time.Now().Unix(),
		"version":   iyuuClientVersion,
	}, true)
	if data == nil || code != 0 {
		return nil, msg, code
	}
	return parseReseedMap(data), "", 0
}

func parseReseedMap(raw json.RawMessage) map[string][]IYUUSeedCandidate {
	var rawMap map[string]struct {
		Torrent json.RawMessage `json:"torrent"`
	}
	if err := json.Unmarshal(raw, &rawMap); err != nil {
		return map[string][]IYUUSeedCandidate{}
	}
	out := make(map[string][]IYUUSeedCandidate, len(rawMap))
	for hashKey, entry := range rawMap {
		var list []map[string]any
		if err := json.Unmarshal(entry.Torrent, &list); err != nil {
			var single map[string]any
			if err2 := json.Unmarshal(entry.Torrent, &single); err2 == nil && single != nil {
				list = []map[string]any{single}
			}
		}
		var cands []IYUUSeedCandidate
		for _, item := range list {
			sid := anyIDString(item["sid"])
			tid := anyIDString(item["torrent_id"])
			ih := strings.ToLower(strings.TrimSpace(anyIDString(item["info_hash"])))
			name := strings.TrimSpace(anyIDString(item["name"]))
			if sid == "" || ih == "" {
				continue
			}
			cands = append(cands, IYUUSeedCandidate{
				SID:       sid,
				TorrentID: tid,
				InfoHash:  ih,
				Name:      name,
			})
		}
		if len(cands) > 0 {
			out[strings.ToLower(hashKey)] = cands
		}
	}
	return out
}

// ComputeIYUUSHA1 computes the SHA-1 digest of the compact sorted info_hash JSON array.
func ComputeIYUUSHA1(sortedHashes []string) (string, string) {
	cp := append([]string(nil), sortedHashes...)
	sort.Strings(cp)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(cp)
	compact := strings.TrimSuffix(buf.String(), "\n")
	sum := sha1.Sum([]byte(compact))
	return compact, hex.EncodeToString(sum[:])
}

// GetSeedInfo queries IYUU for cross-seed candidates matching the provided info_hashes.
func (c *IYUUClient) GetSeedInfo(ctx context.Context, hashes []string) (map[string][]IYUUSeedCandidate, string, int) {
	c.mu.Lock()
	sidSHA1 := c.sidSHA1
	c.mu.Unlock()
	if sidSHA1 == "" {
		var errMsg string
		var code int
		sidSHA1, errMsg, code = c.reportExisting(ctx)
		if sidSHA1 == "" {
			return nil, errMsg, code
		}
	}

	jsonHashes, sha1Hex := ComputeIYUUSHA1(hashes)
	res, msg, code := c.reseedIndex(ctx, jsonHashes, sha1Hex, sidSHA1)
	if res == nil && strings.Contains(msg, "站点哈希值 require") {
		sidSHA1, errMsg, ecode := c.reportExisting(ctx)
		if sidSHA1 == "" {
			return nil, errMsg, ecode
		}
		res, msg, code = c.reseedIndex(ctx, jsonHashes, sha1Hex, sidSHA1)
	}

	c.mu.Lock()
	canFallback := res == nil && c.hasReportSIDs && len(c.reportSIDs) > 0 && !c.fallbackAttempted &&
		(code == http.StatusNotFound || strings.Contains(msg, "未查询到可辅种数据"))
	if canFallback {
		c.fallbackAttempted = true
		c.hasReportSIDs = false
		c.reportSIDs = nil
		c.sidSHA1 = ""
		c.sidSHA1Err = ""
		c.sidSHA1FailedAt = time.Time{}
	}
	c.mu.Unlock()

	if canFallback {
		sidSHA1, errMsg, ecode := c.reportExisting(ctx)
		if sidSHA1 != "" {
			res, msg, code = c.reseedIndex(ctx, jsonHashes, sha1Hex, sidSHA1)
			if res != nil {
				c.mu.Lock()
				c.reportFullOnly = true
				c.mu.Unlock()
			}
		} else {
			return nil, errMsg, ecode
		}
	}
	return res, msg, code
}

// NormalizeHost strips scheme, path, query, port, trailing dots, and leading www./api. prefixes,
// while preserving meaningful subdomains (such as u2.dmhy.org or pt.keepfrds.com).
func NormalizeHost(raw string) string {
	s := strings.ToLower(strings.TrimSpace(schemeRe.ReplaceAllString(raw, "")))
	if idx := strings.IndexAny(s, "/?#:"); idx >= 0 {
		s = s[:idx]
	}
	s = strings.TrimRight(s, ".")
	var labels []string
	for _, p := range strings.Split(s, ".") {
		if p != "" {
			labels = append(labels, p)
		}
	}
	for len(labels) > 1 && (labels[0] == "api" || labels[0] == "www") {
		labels = labels[1:]
	}
	return strings.Join(labels, ".")
}

// RegisteredDomain extracts the eTLD+1 approximation ignoring scheme/www/api prefixes.
func RegisteredDomain(raw string) string {
	norm := NormalizeHost(raw)
	if norm == "" {
		return ""
	}
	labels := strings.Split(norm, ".")
	if len(labels) < 2 {
		return norm
	}
	suffix := 2
	if len(labels) >= 3 && len(labels[len(labels)-1]) == 2 {
		switch labels[len(labels)-2] {
		case "com", "net", "org", "edu", "co":
			suffix = 3
		}
	}
	return strings.Join(labels[len(labels)-suffix:], ".")
}

// distinctSubdomain returns a non-generic subdomain prefix (anything other than "", "www", "api", "pt", "kp", "xp", "next", "new").
// Used so u2.dmhy.org does not falsely collide with public dmhy.org.
func distinctSubdomain(raw string) string {
	norm := NormalizeHost(raw)
	reg := RegisteredDomain(raw)
	if norm == "" || reg == "" || norm == reg || !strings.HasSuffix(norm, "."+reg) {
		return ""
	}
	sub := strings.TrimSuffix(norm, "."+reg)
	switch sub {
	case "", "pt", "kp", "xp", "next", "new", "tracker", "t":
		return ""
	default:
		return sub
	}
}

// DomainBody returns the main label of RegisteredDomain without TLD.
func DomainBody(raw string) string {
	reg := RegisteredDomain(raw)
	if idx := strings.LastIndexByte(reg, '.'); idx > 0 {
		return reg[:idx]
	}
	return reg
}

// CompactName removes whitespace and common separators for fuzzy site matching.
func CompactName(s string) string {
	return compactSepRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(s)), "")
}

// MatchIYUUSite finds a unique IYUU site matching a local site's domain/url/name with hierarchical priority:
// 1) exact normalized host, 2) registered domain (excluding distinct subdomain conflicts like u2.dmhy.org vs dmhy.org),
// 3) domain body, 4) nickname, 5) compact slug.
func MatchIYUUSite(siteName, siteDomain, siteURL string, iyuuSites map[string]IYUUSite) (IYUUSite, bool) {
	if len(iyuuSites) == 0 {
		return IYUUSite{}, false
	}
	h1, h2 := NormalizeHost(siteDomain), NormalizeHost(siteURL)
	r1, r2 := RegisteredDomain(siteDomain), RegisteredDomain(siteURL)
	b1, b2 := DomainBody(siteDomain), DomainBody(siteURL)
	sub1, sub2 := distinctSubdomain(siteDomain), distinctSubdomain(siteURL)
	localSub := sub1
	if localSub == "" {
		localSub = sub2
	}
	sname := strings.ToLower(strings.TrimSpace(siteName))
	scomp := CompactName(siteName)

	// Collect in deterministic ID order so tie behavior is predictable.
	ids := make([]string, 0, len(iyuuSites))
	for id := range iyuuSites {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	type matcher func(meta IYUUSite) bool
	levels := []matcher{
		// Level 1: exact normalized host match (e.g. u2.dmhy.org == u2.dmhy.org)
		func(meta IYUUSite) bool {
			mh := NormalizeHost(meta.BaseURL)
			if mh == "" {
				return false
			}
			return (h1 != "" && h1 == mh) || (h2 != "" && h2 == mh)
		},
		// Level 2: exact registered domain match without distinct subdomain conflict
		func(meta IYUUSite) bool {
			mr := RegisteredDomain(meta.BaseURL)
			if mr == "" {
				return false
			}
			msub := distinctSubdomain(meta.BaseURL)
			if msub != "" && localSub != msub {
				return false
			}
			if localSub != "" && msub != localSub {
				return false
			}
			return (r1 != "" && r1 == mr) || (r2 != "" && r2 == mr)
		},
		// Level 3: domain body match (handles TLD changes like pterclub.net vs pterclub.com)
		func(meta IYUUSite) bool {
			msub := distinctSubdomain(meta.BaseURL)
			if msub != "" && localSub != msub {
				return false
			}
			if localSub != "" && msub != localSub {
				return false
			}
			m1, m2 := DomainBody(meta.BaseURL), DomainBody(meta.Site)
			return (b1 != "" && (b1 == m1 || b1 == m2)) || (b2 != "" && (b2 == m1 || b2 == m2))
		},
		// Level 4: exact nickname match (handles renamed domains like ptchdbits.co <-> 彩虹岛, hamsters.space <-> 蝴蝶)
		func(meta IYUUSite) bool {
			mn := strings.ToLower(strings.TrimSpace(meta.Nickname))
			return sname != "" && mn != "" && sname == mn
		},
		// Level 5: compact site slug match (e.g. "UBits" <-> "ubits")
		func(meta IYUUSite) bool {
			mc := CompactName(meta.Site)
			return scomp != "" && mc != "" && scomp == mc
		},
	}

	for _, matchFn := range levels {
		var hits []IYUUSite
		for _, id := range ids {
			meta := iyuuSites[id]
			if matchFn(meta) {
				hits = append(hits, meta)
			}
		}
		if len(hits) == 1 {
			return hits[0], true
		}
	}
	return IYUUSite{}, false
}

// MatchIYUUSiteSummary matches a Neo-Go host SiteSummary to an IYUU site (excluding public trackers).
func MatchIYUUSiteSummary(hs pluginsdk.SiteSummary, iyuuSites map[string]IYUUSite) (IYUUSite, bool) {
	if hs.Public {
		return IYUUSite{}, false
	}
	return MatchIYUUSite(hs.Name, hs.Domain, "", iyuuSites)
}

// matchLocalHostSite finds the best Neo-Go host SiteSummary for a given IYUU site with hierarchical priority,
// preventing public trackers (e.g. dmhy.org) from shadowing private trackers (e.g. u2.dmhy.org).
func matchLocalHostSite(iyuuSite IYUUSite, hostSites []pluginsdk.SiteSummary) (pluginsdk.SiteSummary, bool) {
	if len(hostSites) == 0 {
		return pluginsdk.SiteSummary{}, false
	}
	mh := NormalizeHost(iyuuSite.BaseURL)
	mr := RegisteredDomain(iyuuSite.BaseURL)
	msub := distinctSubdomain(iyuuSite.BaseURL)
	mb1, mb2 := DomainBody(iyuuSite.BaseURL), DomainBody(iyuuSite.Site)
	mnick := strings.ToLower(strings.TrimSpace(iyuuSite.Nickname))
	mcomp := CompactName(iyuuSite.Site)

	pick := func(candidates []pluginsdk.SiteSummary) (pluginsdk.SiteSummary, bool) {
		if len(candidates) == 0 {
			return pluginsdk.SiteSummary{}, false
		}
		if len(candidates) == 1 {
			return candidates[0], true
		}
		// Prefer enabled non-public sites if multiple match.
		var active []pluginsdk.SiteSummary
		for _, c := range candidates {
			if c.Enabled && !c.Public {
				active = append(active, c)
			}
		}
		if len(active) == 1 {
			return active[0], true
		}
		if len(active) > 0 {
			return active[0], true
		}
		return candidates[0], true
	}

	type matcher func(hs pluginsdk.SiteSummary) bool
	levels := []matcher{
		// Level 1: exact normalized host match
		func(hs pluginsdk.SiteSummary) bool {
			return !hs.Public && mh != "" && NormalizeHost(hs.Domain) == mh
		},
		// Level 2: registered domain match without distinct subdomain conflict
		func(hs pluginsdk.SiteSummary) bool {
			if hs.Public || mr == "" {
				return false
			}
			hsub := distinctSubdomain(hs.Domain)
			if msub != "" && hsub != msub {
				return false
			}
			if hsub != "" && msub != hsub {
				return false
			}
			return RegisteredDomain(hs.Domain) == mr
		},
		// Level 3: domain body match without distinct subdomain conflict
		func(hs pluginsdk.SiteSummary) bool {
			if hs.Public {
				return false
			}
			hsub := distinctSubdomain(hs.Domain)
			if msub != "" && hsub != msub {
				return false
			}
			if hsub != "" && msub != hsub {
				return false
			}
			hb := DomainBody(hs.Domain)
			return hb != "" && (hb == mb1 || hb == mb2)
		},
		// Level 4: exact nickname match
		func(hs pluginsdk.SiteSummary) bool {
			return !hs.Public && mnick != "" && strings.ToLower(strings.TrimSpace(hs.Name)) == mnick
		},
		// Level 5: compact site slug match
		func(hs pluginsdk.SiteSummary) bool {
			return !hs.Public && mcomp != "" && CompactName(hs.Name) == mcomp
		},
	}

	for _, matchFn := range levels {
		var hits []pluginsdk.SiteSummary
		for _, hs := range hostSites {
			if matchFn(hs) {
				hits = append(hits, hs)
			}
		}
		if chosen, ok := pick(hits); ok {
			return chosen, true
		}
	}
	return pluginsdk.SiteSummary{}, false
}
