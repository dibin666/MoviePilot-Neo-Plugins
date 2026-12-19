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
)

const (
	defaultIYUUAPIBase = "https://2025.iyuu.cn"
	iyuuClientVersion  = "8.2.0"
	iyuuErrorCooldown  = 300 * time.Second
	iyuuRequestTimeout = 60 * time.Second
	iyuuRetryBackoff   = 2 * time.Second
)

var (
	schemeRe    = regexp.MustCompile(`(?i)^https?://`)
	compactSepRe = regexp.MustCompile(`[\s\-_.·]+`)
)

// IYUUSite describes a site entry returned by /reseed/sites/index.
type IYUUSite struct {
	ID           string `json:"-"`
	RawID        any    `json:"id"`
	Site         string `json:"site"`
	Nickname     string `json:"nickname"`
	BaseURL      string `json:"base_url"`
	DownloadPage string `json:"download_page"`
	DetailsPage  string `json:"details_page"`
	IsHTTPS      any    `json:"is_https"`
}

// IYUUSeedCandidate represents a cross-seed candidate torrent from /reseed/index/index.
type IYUUSeedCandidate struct {
	SID       string `json:"sid"`
	TorrentID string `json:"torrent_id"`
	InfoHash  string `json:"info_hash"`
	Name      string `json:"name,omitempty"`
}

// IYUUClient mirrors iyuu_helper.py v8.2.0 with cooldown, timestamp retry, and subset->full fallback.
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
	}
}

func (c *IYUUClient) Token() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token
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
	for _, s := range sids {
		if t := strings.TrimSpace(s); t != "" {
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

func (c *IYUUClient) doRequest(ctx context.Context, path, method string, params map[string]any, retry bool) (json.RawMessage, string, int) {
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
		target := strings.TrimRight(c.apiBase, "/") + path
		if method == http.MethodPost {
			b, err := json.Marshal(params)
			if err != nil {
				return nil, "序列化 IYUU 请求失败：" + err.Error(), -1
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
			return nil, "构造 IYUU 请求失败：" + err.Error(), -1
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
					return nil, "任务已取消", -1
				}
			}
			return nil, "请求IYUU失败，未获取到返回信息", 0
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		_ = resp.Body.Close()
		if rerr != nil {
			return nil, "读取 IYUU 响应失败：" + rerr.Error(), resp.StatusCode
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
			return nil, fmt.Sprintf("请求IYUU失败，响应解析失败：状态码：%d，响应前缀：%s", resp.StatusCode, preview), -1
		}
		code := parseIYUUCode(env.Code)
		if code == 0 {
			return env.Data, "", 0
		}
		if code == http.StatusBadRequest && strings.Contains(env.Msg, "时间戳") && attempt+1 < attempts {
			continue
		}
		return nil, fmt.Sprintf("请求IYUU失败，状态码：%d，返回信息：%s", code, env.Msg), code
	}
	return nil, "请求IYUU失败，未获取到返回信息", 0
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
	return -1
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
		return "", errMsg, 0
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

// RegisteredDomain extracts the eTLD+1 approximation ignoring scheme/www/api prefixes.
func RegisteredDomain(raw string) string {
	s := strings.ToLower(strings.TrimSpace(schemeRe.ReplaceAllString(raw, "")))
	if idx := strings.IndexAny(s, "/?#:"); idx >= 0 {
		s = s[:idx]
	}
	var labels []string
	for _, p := range strings.Split(s, ".") {
		if p != "" {
			labels = append(labels, p)
		}
	}
	for len(labels) > 1 && (labels[0] == "api" || labels[0] == "www") {
		labels = labels[1:]
	}
	if len(labels) < 2 {
		return strings.Join(labels, "")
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

// MatchIYUUSite finds a unique IYUU site matching a local site's domain/url/name.
func MatchIYUUSite(siteName, siteDomain, siteURL string, iyuuSites map[string]IYUUSite) (IYUUSite, bool) {
	if len(iyuuSites) == 0 {
		return IYUUSite{}, false
	}
	d1, d2 := DomainBody(siteDomain), DomainBody(siteURL)
	sname := strings.ToLower(strings.TrimSpace(siteName))
	scomp := CompactName(siteName)

	var matches []IYUUSite
	for _, meta := range iyuuSites {
		m1, m2 := DomainBody(meta.BaseURL), DomainBody(meta.Site)
		domainMatch := (d1 != "" && (d1 == m1 || d1 == m2)) || (d2 != "" && (d2 == m1 || d2 == m2))
		nameMatch := sname != "" && sname == strings.ToLower(strings.TrimSpace(meta.Nickname))
		compMatch := scomp != "" && scomp == CompactName(meta.Site)
		if domainMatch || nameMatch || compMatch {
			matches = append(matches, meta)
		}
	}
	if len(matches) == 1 {
		return matches[0], true
	}
	return IYUUSite{}, false
}
