package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// SiteOverride holds optional user-supplied per-site API/passkey parameters inside IYUUAutoSeed.
// The plugin NEVER reads host site cookies; cookies stay inside Neo-Go and are used only via /host/v1/sites/fetch.
type SiteOverride struct {
	Domain           string `json:"domain"`
	URL              string `json:"url,omitempty"`
	Passkey          string `json:"passkey,omitempty"` // write-only masked
	UID              string `json:"uid,omitempty"`
	APIKey           string `json:"api_key,omitempty"` // write-only masked
	Token            string `json:"token,omitempty"`   // write-only masked
	RSSKey           string `json:"rss_key,omitempty"` // write-only masked
	DownloadTemplate string `json:"download_template,omitempty"`
	DetailsTemplate  string `json:"details_template,omitempty"`
}

func MaskedSiteOverride(o SiteOverride) map[string]any {
	mask := func(s string) string {
		if s != "" {
			return SecretKeepSentinel
		}
		return ""
	}
	return map[string]any{
		"domain":            o.Domain,
		"url":               o.URL,
		"passkey":           mask(o.Passkey),
		"has_passkey":       o.Passkey != "",
		"uid":               o.UID,
		"api_key":           mask(o.APIKey),
		"has_api_key":       o.APIKey != "",
		"token":             mask(o.Token),
		"has_token":         o.Token != "",
		"rss_key":           mask(o.RSSKey),
		"has_rss_key":       o.RSSKey != "",
		"download_template": o.DownloadTemplate,
		"details_template":  o.DetailsTemplate,
	}
}

var (
	placeholderRe = regexp.MustCompile(`\{(\w*)\}`)
	formActionRe  = regexp.MustCompile(`(?is)<form[^>]+action=["']([^"']*download\.php\?id=[^"']*)["']`)
	hrefDLRe      = regexp.MustCompile(`(?is)<a[^>]+href=["']([^"']*(?:download\.php\?(?:hash|id)=|/dl/)[^"']*)["']`)
	credParamRe   = regexp.MustCompile(`(?i)[?&](?:passkey|authkey|sign|torrent_pass|downhash)=`)
	staticExtRe   = regexp.MustCompile(`(?i)\.(?:css|js|png|jpe?g|gif|svg|ico|woff2?)$`)
)

func siteBaseURL(summary pluginsdk.SiteSummary, ov *SiteOverride) string {
	if ov != nil && strings.TrimSpace(ov.URL) != "" {
		return strings.TrimRight(strings.TrimSpace(ov.URL), "/")
	}
	dom := strings.TrimSpace(summary.Domain)
	if dom == "" && ov != nil {
		dom = strings.TrimSpace(ov.Domain)
	}
	if dom == "" {
		return ""
	}
	if strings.Contains(dom, "://") {
		return strings.TrimRight(dom, "/")
	}
	return "https://" + strings.TrimRight(dom, "/")
}

func resolveURL(base, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.HasPrefix(strings.ToLower(ref), "javascript:") || strings.HasPrefix(ref, "#") {
		return ""
	}
	ref = strings.ReplaceAll(ref, "&amp;", "&")
	if strings.HasPrefix(strings.ToLower(ref), "http://") || strings.HasPrefix(strings.ToLower(ref), "https://") {
		return ref
	}
	bu, err := url.Parse(strings.TrimRight(base, "/") + "/")
	if err != nil {
		return ref
	}
	ru, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return bu.ResolveReference(ru).String()
}

func extractPlaceholders(tmpl string) map[string]bool {
	out := make(map[string]bool)
	for _, m := range placeholderRe.FindAllStringSubmatch(tmpl, -1) {
		k := m[1]
		if k == "" {
			k = "id"
		}
		out[k] = true
	}
	return out
}

func fillTemplate(tmpl string, vals map[string]string) (string, []string) {
	u := strings.ReplaceAll(tmpl, "id={}", "id={id}")
	u = strings.ReplaceAll(u, "/{torrent_key}", "")
	if vals["id"] != "" {
		u = strings.ReplaceAll(u, "{}", vals["id"])
	}
	for _, k := range []string{"id", "uid", "passkey", "hash", "downHash", "rsskey"} {
		u = strings.ReplaceAll(u, "{"+k+"}", vals[k])
	}
	left := extractPlaceholders(u)
	var missing []string
	for k := range left {
		missing = append(missing, k)
	}
	return u, missing
}

func extractTorrentLinksFromHTML(htmlBody, baseURL string) []string {
	var links []string
	seen := make(map[string]struct{})
	add := func(raw string) {
		abs := resolveURL(baseURL, raw)
		if abs == "" {
			return
		}
		u, err := url.Parse(abs)
		if err != nil || staticExtRe.MatchString(u.Path) {
			return
		}
		if _, dup := seen[abs]; dup {
			return
		}
		seen[abs] = struct{}{}
		links = append(links, abs)
	}
	for _, m := range formActionRe.FindAllStringSubmatch(htmlBody, -1) {
		add(m[1])
	}
	for _, m := range hrefDLRe.FindAllStringSubmatch(htmlBody, -1) {
		add(m[1])
	}
	// Prioritize credentialed links first
	var cred, other []string
	for _, l := range links {
		if credParamRe.MatchString(l) {
			cred = append(cred, l)
		} else {
			other = append(other, l)
		}
	}
	out := append(cred, other...)
	if len(out) > 8 {
		out = out[:8]
	}
	return out
}

func (p *IYUUAutoSeedPlugin) fetchSiteText(ctx context.Context, siteID int64, targetURL, method, body string, headers map[string]string) (*pluginsdk.SiteFetchResponse, error) {
	if p.host == nil {
		return nil, errors.New("宿主 SiteFetch 能力桥未连接")
	}
	if method == "" {
		method = http.MethodGet
	}
	return p.host.SiteFetch(ctx, pluginsdk.SiteFetchRequest{
		SiteID:         siteID,
		Method:         method,
		URL:            targetURL,
		Body:           body,
		Headers:        headers,
		TimeoutSeconds: 20,
	})
}

func (p *IYUUAutoSeedPlugin) downloadDirectBytes(ctx context.Context, targetURL string) ([]byte, int, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, 0, "", err
	}
	req.Header.Set("User-Agent", "MoviePilot-IYUUAutoSeed/3.1")
	cli := p.httpClient
	if cli == nil {
		cli = &http.Client{Timeout: 25 * time.Second}
	}
	resp, err := cli.Do(req)
	if err != nil {
		return nil, 0, "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, resp.StatusCode, resp.Header.Get("Content-Type"), err
	}
	return raw, resp.StatusCode, resp.Header.Get("Content-Type"), nil
}

// resolveCandidateTorrentURLs resolves download URL(s) and whether they require host site cookies.
func (p *IYUUAutoSeedPlugin) resolveCandidateTorrentURLs(ctx context.Context, site pluginsdk.SiteSummary, ov *SiteOverride, iyuuSite IYUUSite, cand IYUUSeedCandidate) (urls []string, needsCookie bool, errMsg string, isCred bool) {
	tmpl := iyuuSite.DownloadPage
	if ov != nil && strings.TrimSpace(ov.DownloadTemplate) != "" {
		tmpl = strings.TrimSpace(ov.DownloadTemplate)
	}
	if strings.TrimSpace(tmpl) == "" {
		return nil, true, "未获取到站点的下载地址模板", true
	}
	baseURL := siteBaseURL(site, ov)

	// 1. Token / API download-link endpoint (e.g., M-Team / API-key sites returning signed direct URLs).
	if strings.Contains(tmpl, "download-link") || len(extractPlaceholders(tmpl)) == 0 {
		apiKey := ""
		token := ""
		if ov != nil {
			apiKey = strings.TrimSpace(ov.APIKey)
			token = strings.TrimSpace(ov.Token)
		}
		if apiKey == "" && token == "" {
			return nil, true, "站点存取令牌/API Key 未配置（请在「下载器与站点」补充站点覆盖配置）", true
		}
		apiPath := "/" + strings.TrimLeft(strings.ReplaceAll(tmpl, "{}", cand.TorrentID), "/")
		var signedURL string
		var lastErr string
		for _, base := range uniqueStrings([]string{baseURL, strings.TrimRight(iyuuSite.BaseURL, "/")}) {
			if base == "" {
				continue
			}
			fullURL := base + apiPath
			if strings.Contains(tmpl, "download-link") {
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, fullURL, bytes.NewReader([]byte("{}")))
				if err != nil {
					continue
				}
				authTok := apiKey
				if authTok == "" {
					authTok = token
				}
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept", "application/json")
				req.Header.Set("Authorization", "Bearer "+authTok)
				resp, err := p.httpClient.Do(req)
				if err != nil {
					lastErr = "下载链接接口无响应"
					continue
				}
				raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
				_ = resp.Body.Close()
				var payload struct {
					Code any            `json:"code"`
					Msg  string         `json:"msg"`
					Data map[string]any `json:"data"`
				}
				if json.Unmarshal(raw, &payload) == nil {
					if u, ok := payload.Data["url"].(string); ok && u != "" {
						signedURL = u
						break
					}
					lastErr = fmt.Sprintf("下载链接接口异常：code=%v msg=%s", payload.Code, payload.Msg)
					if resp.StatusCode == 401 || resp.StatusCode == 403 {
						return nil, false, lastErr, true
					}
				} else {
					lastErr = fmt.Sprintf("下载链接接口响应非 JSON（HTTP %d）", resp.StatusCode)
				}
			} else {
				u := fullURL
				if strings.Contains(u, "?") {
					u += "&id=" + url.QueryEscape(cand.TorrentID)
				} else {
					u += "?id=" + url.QueryEscape(cand.TorrentID)
				}
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
				if err != nil {
					continue
				}
				req.Header.Set("Accept", "application/json")
				req.Header.Set("x-api-key", apiKey)
				resp, err := p.httpClient.Do(req)
				if err != nil {
					lastErr = "下载链接接口无响应"
					continue
				}
				raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
				_ = resp.Body.Close()
				var payload struct {
					Code any    `json:"code"`
					Msg  string `json:"msg"`
					Data any    `json:"data"`
				}
				if json.Unmarshal(raw, &payload) == nil {
					if uStr, ok := payload.Data.(string); ok && uStr != "" {
						signedURL = uStr
						break
					}
					lastErr = fmt.Sprintf("下载链接接口异常：code=%v msg=%s", payload.Code, payload.Msg)
				} else {
					lastErr = fmt.Sprintf("下载链接接口响应非 JSON（HTTP %d）", resp.StatusCode)
				}
			}
		}
		if signedURL != "" {
			return []string{signedURL}, false, "", false
		}
		return nil, false, lastErr, false
	}

	// 2. Direct template fill when passkey / rsskey / uid override exists
	ph := extractPlaceholders(tmpl)
	vals := map[string]string{
		"id": cand.TorrentID,
	}
	if ov != nil {
		vals["passkey"] = ov.Passkey
		vals["uid"] = ov.UID
		vals["rsskey"] = ov.RSSKey
	}
	if ph["passkey"] && vals["passkey"] != "" {
		filled, missing := fillTemplate(tmpl, vals)
		if len(missing) == 0 {
			return []string{resolveURL(baseURL, filled)}, false, "", false
		}
	}
	if ph["rsskey"] && vals["rsskey"] != "" {
		filled, missing := fillTemplate(tmpl, vals)
		if len(missing) == 0 {
			return []string{resolveURL(baseURL, filled)}, false, "", false
		}
	}

	// 3. Scrape details page via host /host/v1/sites/fetch (keeps site cookies inside host!)
	if site.ID > 0 {
		detTmpl := iyuuSite.DetailsPage
		if ov != nil && strings.TrimSpace(ov.DetailsTemplate) != "" {
			detTmpl = strings.TrimSpace(ov.DetailsTemplate)
		}
		if detTmpl == "" {
			detTmpl = "details.php?id={id}&hit=1"
		}
		detPath := strings.ReplaceAll(strings.ReplaceAll(detTmpl, "id={}", "id={id}"), "{}", cand.TorrentID)
		detPath = strings.ReplaceAll(detPath, "{id}", cand.TorrentID)
		detURL := resolveURL(baseURL, detPath)
		resp, err := p.fetchSiteText(ctx, site.ID, detURL, http.MethodGet, "", nil)
		if err != nil {
			return nil, true, "经宿主抓取详情页失败：" + RedactReason(err.Error()), false
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, true, fmt.Sprintf("HTTP %d 站点详情页鉴权失败", resp.StatusCode), true
		}
		if resp.StatusCode == http.StatusOK && resp.Body != "" {
			if cfChalRe.MatchString(resp.Body) {
				return nil, true, "Cloudflare 人机校验拦截", false
			}
			links := extractTorrentLinksFromHTML(resp.Body, baseURL)
			if len(links) > 0 {
				needCk := !credParamRe.MatchString(links[0])
				return links, needCk, "", false
			}
			return nil, true, "详情页未找到下载链接", false
		}
		return nil, true, fmt.Sprintf("HTTP %d 详情页请求异常", resp.StatusCode), false
	}

	return nil, true, "站点缺少可用下载凭证或宿主 SiteID", true
}

// fetchTorrentBinary fetches a .torrent file directly if self-signed/credentialed, or via host SiteFetch.
// Strictly validates bencode structure & detects UTF-8 JSON corruption from host SiteFetchResponse.Body.
func (p *IYUUAutoSeedPlugin) fetchTorrentBinary(ctx context.Context, site pluginsdk.SiteSummary, targetURL string, needsCookie bool) ([]byte, string, string, int) {
	if !needsCookie || credParamRe.MatchString(targetURL) {
		raw, status, ct, err := p.downloadDirectBytes(ctx, targetURL)
		if err != nil {
			return nil, "无法打开链接：" + RedactReason(err.Error()), "", 0
		}
		if status != http.StatusOK {
			detail := fmt.Sprintf("HTTP %d %s「%s」", status, ct, SanitizeProbeReason(string(raw)))
			return nil, fmt.Sprintf("下载种子失败，状态码：%d", status), detail, status
		}
		if LooksLikeErrorPage(raw) {
			detail := fmt.Sprintf("HTTP %d %s「%s」", status, ct, SanitizeProbeReason(string(raw)))
			return nil, "种子数据有误（站点返回错误页/登录页）", detail, status
		}
		return raw, "", "", status
	}

	if site.ID <= 0 {
		return nil, "缺少站点 Cookie（未关联宿主 SiteID，且未配置 passkey/api_key）", "", 0
	}
	resp, err := p.fetchSiteText(ctx, site.ID, targetURL, http.MethodGet, "", nil)
	if err != nil {
		return nil, "经宿主 SiteFetch 下载失败：" + RedactReason(err.Error()), "", 0
	}
	if resp.StatusCode != http.StatusOK {
		detail := fmt.Sprintf("HTTP %d %s「%s」", resp.StatusCode, resp.ContentType, SanitizeProbeReason(resp.Body))
		return nil, fmt.Sprintf("下载种子失败，状态码：%d", resp.StatusCode), detail, resp.StatusCode
	}
	raw := []byte(resp.Body)
	if LooksLikeErrorPage(raw) {
		detail := fmt.Sprintf("HTTP %d %s「%s」", resp.StatusCode, resp.ContentType, SanitizeProbeReason(resp.Body))
		return nil, "种子数据有误（站点返回错误页/登录页）", detail, resp.StatusCode
	}
	if _, herr := TorrentInfoHash(raw); herr != nil {
		if HasUTF8Replacement(raw) {
			return nil, "宿主 SiteFetch 当前以 UTF-8 JSON 字符串返回响应，破坏了二进制 .torrent；请在「下载器与站点」为该站配置 passkey/api_key/rss_key 以启用直下签名链接", "检测到 U+FFFD 替换字节", resp.StatusCode
		}
		return nil, "种子数据有误：" + herr.Error(), SanitizeProbeReason(resp.Body), resp.StatusCode
	}
	return raw, "", "", resp.StatusCode
}

func uniqueStrings(in []string) []string {
	var out []string
	seen := make(map[string]struct{}, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		low := strings.ToLower(s)
		if _, dup := seen[low]; dup {
			continue
		}
		seen[low] = struct{}{}
		out = append(out, s)
	}
	return out
}
