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

// SiteOverride holds optional user-supplied per-site API/passkey/url_join/limit parameters inside IYUUAutoSeed.
// Mirrors ledccn/iyuuplus-dev site options (passkey, uid, x_api_key, rsskey, url_join, limit).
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
	URLJoinHTTPS     bool   `json:"url_join_https,omitempty"`
	URLJoinIPv4      bool   `json:"url_join_ipv4,omitempty"`
	URLJoinIPv6      bool   `json:"url_join_ipv6,omitempty"`
	LimitCount       int    `json:"limit_count,omitempty"`     // per-round site limit override (0 = default 100)
	LimitSleepSec    int    `json:"limit_sleep_sec,omitempty"` // optional per-torrent sleep (0..30s)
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
		"url_join_https":    o.URLJoinHTTPS,
		"url_join_ipv4":     o.URLJoinIPv4,
		"url_join_ipv6":     o.URLJoinIPv6,
		"limit_count":       o.LimitCount,
		"limit_sleep_sec":   o.LimitSleepSec,
	}
}

var (
	placeholderRe = regexp.MustCompile(`\{(\w*)\}`)
	formActionRe  = regexp.MustCompile(`(?is)<form[^>]+action=["']([^"']*(?:download\.php\?(?:id|tid|hash)=|torrents\.php\?action=download)[^"']*)["']`)
	hrefDLRe      = regexp.MustCompile(`(?is)<a[^>]+href=["']([^"']*(?:download\.php\?(?:hash|id|tid|downhash)=|torrents\.php\?action=download|/dl/|/torrents?/download/|download\?id=)[^"']*)["']`)
	inputDLRe     = regexp.MustCompile(`(?is)<input[^>]+value=["'](https?://[^"']*(?:download\.php\?|torrents\.php\?action=download|/torrents?/download/|/dl/)[^"']*)["']`)
	credParamRe   = regexp.MustCompile(`(?i)(?:[?&](?:passkey|authkey|sign|torrent_pass|downhash|cuhash|rsskey)=|/torrents?/download/\d+\.[a-z0-9]{8,}|/dl/\d+/[a-z0-9]{16,})`)
	passkeyValRe  = regexp.MustCompile(`(?i)[?&]passkey=([a-z0-9]{16,64})(?:&|$)`)
	rssKeyRe1        = regexp.MustCompile(`/rss/\d+\.([A-Za-z0-9]{8,})`)
	rssKeyRe2        = regexp.MustCompile(`(?i)rsskey=([A-Za-z0-9]{8,})`)
	rssKeyRe3        = regexp.MustCompile(`/torrents?/download/\d+\.([A-Za-z0-9]{8,})`)
	staticExtRe      = regexp.MustCompile(`(?i)\.(?:css|js|png|jpe?g|gif|svg|ico|woff2?)$`)
	loginPathRe      = regexp.MustCompile(`(?i)(?:/login(?:\.php)?|/takelogin\.php|/sign[_-]?in|/account/login)(?:$|[/?#])`)
	loginQueryRe     = regexp.MustCompile(`(?i)(?:^|&)(?:mod=logging|action=login)(?:&|$)`)
	loginFormRe      = regexp.MustCompile(`(?is)(?:action=["'][^"']*takelogin\.php|<input[^>]+type=["']?password["']?)`)
	loggedInMarkerRe = regexp.MustCompile(`(?i)(?:logout\.php|usercp\.php|userdetails\.php|mybonus\.php|action=logout|mod=space|/logout\b|passkey=)`)
)

// isLoginPage detects whether a site response redirected to a login URL or rendered an unauthenticated login form.
func isLoginPage(finalURL, body string) bool {
	if strings.TrimSpace(finalURL) != "" {
		if u, err := url.Parse(finalURL); err == nil {
			if loginPathRe.MatchString(u.Path) || loginQueryRe.MatchString(u.RawQuery) {
				return true
			}
		}
	}
	if body != "" && loginFormRe.MatchString(body) && !loggedInMarkerRe.MatchString(body) {
		return true
	}
	return false
}

// evaluateSiteProbeResponse classifies a web probe response into health/down state, detecting
// Cloudflare challenges, HTTP 401/403, server errors, and silent 200 login-page redirects.
func evaluateSiteProbeResponse(resp *pluginsdk.SiteFetchResponse) (ok bool, health string, downKind string, note string) {
	if resp == nil {
		return false, "down", "server", "空响应"
	}
	if cfChalRe.MatchString(resp.Body) {
		return false, "down", "block", "Cloudflare 人机校验拦截"
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return false, "credential", "credential", fmt.Sprintf("HTTP %d（凭据被拒或无权访问）", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return false, "down", "server", fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	if isLoginPage(resp.FinalURL, resp.Body) {
		return false, "credential", "credential", "Cookie 已失效（已跳转登录页）"
	}
	return true, "ok", "", fmt.Sprintf("HTTP %d", resp.StatusCode)
}

// isCredentialedDownloadURL reports whether a download URL carries its own authentication token
// (passkey / downhash / authkey / torrent_pass / sign / cuhash / rsskey) and can be fetched directly without site cookies.
func isCredentialedDownloadURL(raw string) bool {
	return credParamRe.MatchString(raw)
}

// extractPasskeyFromURL returns a static passkey value from a credentialed NexusPHP link,
// returning "" if the URL also carries a per-torrent sign/downhash token.
func extractPasskeyFromURL(raw string) string {
	low := strings.ToLower(raw)
	if strings.Contains(low, "sign=") || strings.Contains(low, "downhash=") || strings.Contains(low, "cuhash=") {
		return ""
	}
	m := passkeyValRe.FindStringSubmatch(raw)
	if len(m) > 1 {
		return m[1]
	}
	return ""
}

// siteBaseURL resolves the best scheme+host base URL for a site.
// Priority: user SiteOverride.URL > learned FinalURL from host SiteFetch > IYUU base_url (if same registered domain) > https://<site.Domain>.
func (p *IYUUAutoSeedPlugin) siteBaseURL(summary pluginsdk.SiteSummary, ov *SiteOverride, iyuuSite IYUUSite) string {
	if ov != nil && strings.TrimSpace(ov.URL) != "" {
		return strings.TrimRight(strings.TrimSpace(ov.URL), "/")
	}
	dom := strings.ToLower(strings.TrimSpace(summary.Domain))
	if dom == "" && ov != nil {
		dom = strings.ToLower(strings.TrimSpace(ov.Domain))
	}
	if dom != "" {
		p.mu.RLock()
		learned := p.siteLearnedBase[dom]
		p.mu.RUnlock()
		if learned != "" {
			return learned
		}
	}
	if iyuuBase := iyuuSite.NormalizedBaseURL(); iyuuBase != "" {
		if dom == "" || RegisteredDomain(iyuuBase) == RegisteredDomain(dom) {
			return strings.TrimRight(iyuuBase, "/")
		}
	}
	if dom == "" {
		return ""
	}
	if strings.Contains(dom, "://") {
		return strings.TrimRight(dom, "/")
	}
	return "https://" + strings.TrimRight(dom, "/")
}

func (p *IYUUAutoSeedPlugin) learnSiteBaseFromFinalURL(domain, finalURL string) {
	dom := strings.ToLower(strings.TrimSpace(domain))
	if dom == "" || strings.TrimSpace(finalURL) == "" {
		return
	}
	u, err := url.Parse(finalURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return
	}
	base := u.Scheme + "://" + u.Host
	p.mu.Lock()
	if p.siteLearnedBase == nil {
		p.siteLearnedBase = make(map[string]string)
	}
	p.siteLearnedBase[dom] = base
	p.mu.Unlock()
}

func resolveURL(base, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.HasPrefix(strings.ToLower(ref), "javascript:") || strings.HasPrefix(ref, "#") || strings.HasPrefix(strings.ToLower(ref), "mailto:") {
		return ""
	}
	ref = strings.ReplaceAll(ref, "&amp;", "&")
	if strings.HasPrefix(strings.ToLower(ref), "http://") || strings.HasPrefix(strings.ToLower(ref), "https://") {
		return ref
	}
	if strings.TrimSpace(base) == "" {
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

// applyURLJoin appends optional https=1 / ipv4=1 / ipv6=1 query flags (per ledccn/iyuuplus-dev OptionsUrlJoin).
func applyURLJoin(rawURL string, ov *SiteOverride) string {
	if rawURL == "" || ov == nil {
		return rawURL
	}
	if !ov.URLJoinHTTPS && !ov.URLJoinIPv4 && !ov.URLJoinIPv6 {
		return rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	q := u.Query()
	if ov.URLJoinHTTPS && q.Get("https") == "" {
		q.Set("https", "1")
	}
	if ov.URLJoinIPv4 && q.Get("ipv4") == "" {
		q.Set("ipv4", "1")
	}
	if ov.URLJoinIPv6 && q.Get("ipv6") == "" {
		q.Set("ipv6", "1")
	}
	u.RawQuery = q.Encode()
	return u.String()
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
	u = strings.ReplaceAll(u, "tid={}", "tid={id}")
	u = strings.ReplaceAll(u, "/{torrent_key}", "")
	if vals["id"] != "" {
		u = strings.ReplaceAll(u, "{}", vals["id"])
	}
	for _, k := range []string{"id", "uid", "passkey", "hash", "downHash", "rsskey", "authkey", "torrent_pass", "sign", "cuhash"} {
		if v, exists := vals[k]; exists && v != "" {
			u = strings.ReplaceAll(u, "{"+k+"}", v)
		}
	}
	left := extractPlaceholders(u)
	var missing []string
	for k := range left {
		missing = append(missing, k)
	}
	return u, missing
}

func sameRegisteredSite(linkURL, baseURL string) bool {
	if baseURL == "" {
		return true
	}
	lh := RegisteredDomain(linkURL)
	bh := RegisteredDomain(baseURL)
	if lh == "" || bh == "" {
		return true
	}
	return lh == bh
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
		if !sameRegisteredSite(abs, baseURL) {
			return
		}
		if _, dup := seen[abs]; dup {
			return
		}
		seen[abs] = struct{}{}
		links = append(links, abs)
	}
	for _, m := range inputDLRe.FindAllStringSubmatch(htmlBody, -1) {
		add(m[1])
	}
	for _, m := range formActionRe.FindAllStringSubmatch(htmlBody, -1) {
		add(m[1])
	}
	for _, m := range hrefDLRe.FindAllStringSubmatch(htmlBody, -1) {
		add(m[1])
	}
	// Prioritize self-authenticated credentialed links first so we avoid cookie-only binary SiteFetch.
	var cred, other []string
	for _, l := range links {
		if isCredentialedDownloadURL(l) {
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

func extractRSSKeyFromHTML(htmlBody string) string {
	for _, re := range []*regexp.Regexp{rssKeyRe1, rssKeyRe2, rssKeyRe3} {
		if m := re.FindStringSubmatch(htmlBody); len(m) > 1 {
			return m[1]
		}
	}
	return ""
}

// fetchSiteText delegates same-site web/API requests to Neo-Go's /host/v1/sites/fetch.
// IMPORTANT: Always pass relative paths (e.g. "details.php?id=123&hit=1" or "") for web target
// so Neo-Go resolves against profile.URL (preserving www./pt. subdomains) without 403 same-origin rejection.
func (p *IYUUAutoSeedPlugin) fetchSiteText(ctx context.Context, siteID int64, domain, targetMode, targetPath, method, body string, headers map[string]string) (*pluginsdk.SiteFetchResponse, error) {
	if p.host == nil {
		return nil, errors.New("宿主 SiteFetch 能力桥未连接")
	}
	if method == "" {
		method = http.MethodGet
	}
	if targetMode == "" {
		targetMode = pluginsdk.SiteFetchTargetWeb
	}
	resp, err := p.host.SiteFetch(ctx, pluginsdk.SiteFetchRequest{
		SiteID:         siteID,
		Target:         targetMode,
		Method:         method,
		URL:            targetPath,
		Body:           body,
		Headers:        headers,
		TimeoutSeconds: 20,
	})
	if err == nil && resp != nil && targetMode == pluginsdk.SiteFetchTargetWeb {
		p.learnSiteBaseFromFinalURL(domain, resp.FinalURL)
	}
	return resp, err
}

func (p *IYUUAutoSeedPlugin) downloadDirectBytes(ctx context.Context, targetURL string) ([]byte, int, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, 0, "", err
	}
	req.Header.Set("User-Agent", "MoviePilot-IYUUAutoSeed/3.2")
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

// resolvedCandidateLinks describes resolved download URLs and how they were obtained.
type resolvedCandidateLinks struct {
	URLs                 []string
	NeedsCookie          bool
	UsedEphemeralPasskey bool
	Mode                 string // override_passkey | ephemeral_passkey | host_api | override_api | iyuu_signature | rsskey | details_scrape
}

// classifySiteDownloadReadiness reports how a site will download torrents (used in Dry-Run & UI diagnostics).
func (p *IYUUAutoSeedPlugin) classifySiteDownloadReadiness(site pluginsdk.SiteSummary, ov *SiteOverride, iyuuSite IYUUSite) (mode string, label string, ready bool) {
	tmpl := strings.TrimSpace(iyuuSite.DownloadPage)
	if ov != nil && strings.TrimSpace(ov.DownloadTemplate) != "" {
		tmpl = strings.TrimSpace(ov.DownloadTemplate)
	}
	if tmpl == "" {
		return "no_template", "无下载模板", false
	}
	ph := extractPlaceholders(tmpl)
	isTokenAPI := strings.Contains(tmpl, "download-link") || strings.Contains(tmpl, "genDlToken") || len(ph) == 0

	if isTokenAPI {
		if site.ID > 0 && site.HasAPIKey {
			return "host_api", "宿主 API Key 换取直链", true
		}
		if ov != nil && (strings.TrimSpace(ov.APIKey) != "" || strings.TrimSpace(ov.Token) != "") {
			return "override_api", "覆盖 API Key 换取直链", true
		}
		if site.ID > 0 && site.HasCookie {
			return "host_details_scrape", "宿主 Cookie 解析详情页", true
		}
		return "missing_credential", "需在宿主或覆盖项配置 API Key", false
	}
	if ph["passkey"] && !ph["sign"] && ov != nil && strings.TrimSpace(ov.Passkey) != "" {
		return "override_passkey", "Passkey 直下", true
	}
	if iyuuSite.SupportsIYUUSignature() && ov != nil && strings.TrimSpace(ov.UID) != "" {
		return "iyuu_signature", "IYUU 合作签名直下", true
	}
	if ph["rsskey"] && ov != nil && strings.TrimSpace(ov.RSSKey) != "" {
		return "override_rsskey", "RSSKey 直下", true
	}
	if site.ID > 0 && site.HasCookie {
		return "host_details_scrape", "宿主 Cookie 解析详情页直链", true
	}
	if site.ID > 0 && site.HasAPIKey {
		return "host_api", "宿主 API 通道", true
	}
	return "missing_credential", "需配置宿主 Cookie 或站点 Passkey", false
}

// resolveCandidateTorrentURLs resolves download URL(s) and whether they require host site cookies.
// Supports all 16 IYUU download_page templates, Neo-Go v1.0.9 SiteFetch API channel,
// IYUU cooperative signatures, per-round ephemeral passkey/rsskey caching, and relative-path details scraping.
func (p *IYUUAutoSeedPlugin) resolveCandidateTorrentURLs(ctx context.Context, site pluginsdk.SiteSummary, ov *SiteOverride, iyuuSite IYUUSite, cand IYUUSeedCandidate, iyuuCli *IYUUClient, torrentName string, skipEphemeral bool) (resolvedCandidateLinks, string, bool) {
	tmpl := strings.TrimSpace(iyuuSite.DownloadPage)
	if ov != nil && strings.TrimSpace(ov.DownloadTemplate) != "" {
		tmpl = strings.TrimSpace(ov.DownloadTemplate)
	}
	if tmpl == "" {
		return resolvedCandidateLinks{}, "未获取到站点的下载地址模板", true
	}
	siteDomain := strings.ToLower(strings.TrimSpace(site.Domain))
	if siteDomain == "" && ov != nil {
		siteDomain = strings.ToLower(strings.TrimSpace(ov.Domain))
	}
	baseURL := p.siteBaseURL(site, ov, iyuuSite)
	ph := extractPlaceholders(tmpl)

	// 1. Token / API download-link endpoints (e.g., M-Team api/torrent/genDlToken, Piggo /v1/api/torrents/{}/download-link).
	if strings.Contains(tmpl, "download-link") || strings.Contains(tmpl, "genDlToken") || len(ph) == 0 {
		signedURL, mode, lastErr, isCred := p.resolveAPISignedLink(ctx, site, ov, iyuuSite, tmpl, cand, baseURL)
		if signedURL != "" {
			return resolvedCandidateLinks{
				URLs:        []string{applyURLJoin(signedURL, ov)},
				NeedsCookie: false,
				Mode:        mode,
			}, "", false
		}
		return resolvedCandidateLinks{}, nonEmpty(lastErr, "获取站点 API 下载链接失败"), isCred
	}

	// 2. Direct template fill when user configured Passkey in SiteOverride (covers ~90 of 105 IYUU sites).
	vals := map[string]string{
		"id": cand.TorrentID,
	}
	if ov != nil {
		vals["passkey"] = strings.TrimSpace(ov.Passkey)
		vals["uid"] = strings.TrimSpace(ov.UID)
		vals["rsskey"] = strings.TrimSpace(ov.RSSKey)
	}
	if ph["passkey"] && !ph["sign"] && vals["passkey"] != "" {
		filled, missing := fillTemplate(tmpl, vals)
		if len(missing) == 0 {
			u := applyURLJoin(resolveURL(baseURL, filled), ov)
			return resolvedCandidateLinks{URLs: []string{u}, NeedsCookie: false, Mode: "override_passkey"}, "", false
		}
	}

	// 2b. Ephemeral per-round passkey learned from an earlier details.php scrape on this site during the same run.
	if !skipEphemeral && ph["passkey"] && !ph["sign"] && !ph["downHash"] && !ph["hash"] && siteDomain != "" {
		p.mu.RLock()
		ephPK := p.roundPasskeys[siteDomain]
		p.mu.RUnlock()
		if ephPK != "" {
			epVals := map[string]string{"id": cand.TorrentID, "passkey": ephPK}
			filled, missing := fillTemplate(tmpl, epVals)
			if len(missing) == 0 {
				u := applyURLJoin(resolveURL(baseURL, filled), ov)
				return resolvedCandidateLinks{
					URLs:                 []string{u},
					NeedsCookie:          false,
					UsedEphemeralPasskey: true,
					Mode:                 "ephemeral_passkey",
				}, "", false
			}
		}
	}

	// 3. IYUU Cooperative Site Signature (hddolby / pthome / hdhome -> /reseed/sites/signature).
	if iyuuSite.SupportsIYUUSignature() && vals["uid"] != "" && iyuuCli != nil {
		if signStr, err := iyuuCli.GetSiteSignature(ctx, vals["uid"], iyuuSite.ID); err == nil && signStr != "" {
			dlPath := fmt.Sprintf("download.php?id=%s&%s", url.QueryEscape(cand.TorrentID), signStr)
			u := applyURLJoin(resolveURL(baseURL, dlPath), ov)
			return resolvedCandidateLinks{URLs: []string{u}, NeedsCookie: false, Mode: "iyuu_signature"}, "", false
		}
	}

	// 4. RSSKey templates (monikadesign, hdpost): use override or per-round scraped rsskey.
	if ph["rsskey"] {
		rk := vals["rsskey"]
		if rk == "" && siteDomain != "" {
			p.mu.RLock()
			rk = p.roundRSSKeys[siteDomain]
			p.mu.RUnlock()
		}
		if rk == "" && site.ID > 0 {
			if resp, err := p.fetchSiteText(ctx, site.ID, siteDomain, pluginsdk.SiteFetchTargetWeb, "", http.MethodGet, "", nil); err == nil && resp != nil && resp.StatusCode == http.StatusOK {
				if extracted := extractRSSKeyFromHTML(resp.Body); extracted != "" {
					rk = extracted
					if siteDomain != "" {
						p.mu.Lock()
						if p.roundRSSKeys == nil {
							p.roundRSSKeys = make(map[string]string)
						}
						p.roundRSSKeys[siteDomain] = rk
						p.mu.Unlock()
					}
				}
			}
		}
		if rk != "" {
			filled, missing := fillTemplate(tmpl, map[string]string{"id": cand.TorrentID, "rsskey": rk})
			if len(missing) == 0 {
				u := applyURLJoin(resolveURL(p.siteBaseURL(site, ov, iyuuSite), filled), ov)
				return resolvedCandidateLinks{URLs: []string{u}, NeedsCookie: false, Mode: "rsskey"}, "", false
			}
		}
	}

	// 5. Downhash templates via API search when API key is available (parity with plugins.v2/iyuuautoseed).
	if (ph["downHash"] || ph["hash"]) && ph["id"] && ov != nil && strings.TrimSpace(ov.APIKey) != "" && torrentName != "" {
		if u := p.resolveDownhashViaAPI(ctx, baseURL, strings.TrimSpace(ov.APIKey), tmpl, cand, torrentName); u != "" {
			return resolvedCandidateLinks{URLs: []string{applyURLJoin(u, ov)}, NeedsCookie: false, Mode: "override_api"}, "", false
		}
	}

	// 6. Scrape details page via host /host/v1/sites/fetch using a RELATIVE path
	// (preserves host's profile.URL subdomain like www./pt., keeps site cookies inside Neo-Go!).
	if site.ID > 0 {
		detTmpl := strings.TrimSpace(iyuuSite.DetailsPage)
		if ov != nil && strings.TrimSpace(ov.DetailsTemplate) != "" {
			detTmpl = strings.TrimSpace(ov.DetailsTemplate)
		}
		if detTmpl == "" {
			detTmpl = "details.php?id={id}&hit=1"
		}
		detPath := strings.ReplaceAll(strings.ReplaceAll(detTmpl, "id={}", "id={id}"), "{}", cand.TorrentID)
		detPath = strings.ReplaceAll(detPath, "{id}", cand.TorrentID)
		if strings.Contains(detPath, "{") {
			detPath = "details.php?id=" + url.QueryEscape(cand.TorrentID) + "&hit=1"
		}
		// Keep detPath relative so Neo-Go SiteFetch resolves against profile.URL cleanly.
		detPath = strings.TrimLeft(detPath, "/")

		resp, err := p.fetchSiteText(ctx, site.ID, siteDomain, pluginsdk.SiteFetchTargetWeb, detPath, http.MethodGet, "", nil)
		if err != nil {
			return resolvedCandidateLinks{}, "经宿主抓取详情页失败：" + RedactReason(err.Error()), false
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return resolvedCandidateLinks{}, fmt.Sprintf("HTTP %d 站点详情页鉴权失败", resp.StatusCode), true
		}
		if resp.StatusCode == http.StatusOK && resp.Body != "" {
			if cfChalRe.MatchString(resp.Body) {
				return resolvedCandidateLinks{}, "Cloudflare 人机校验拦截", false
			}
			// Re-resolve baseURL now that fetchSiteText learned FinalURL (e.g., https://www.tjupt.org).
			realBase := p.siteBaseURL(site, ov, iyuuSite)
			links := extractTorrentLinksFromHTML(resp.Body, realBase)
			if len(links) > 0 {
				// Learn ephemeral per-round passkey if details page gave a static passkey link for a {id}+{passkey} site.
				if siteDomain != "" && ph["passkey"] && !ph["sign"] && !ph["downHash"] && !ph["hash"] {
					for _, l := range links {
						if pk := extractPasskeyFromURL(l); pk != "" {
							p.mu.Lock()
							if p.roundPasskeys == nil {
								p.roundPasskeys = make(map[string]string)
							}
							p.roundPasskeys[siteDomain] = pk
							p.mu.Unlock()
							break
						}
					}
				}
				for i := range links {
					if isCredentialedDownloadURL(links[i]) {
						links[i] = applyURLJoin(links[i], ov)
					}
				}
				needCk := !isCredentialedDownloadURL(links[0])
				return resolvedCandidateLinks{
					URLs:        links,
					NeedsCookie: needCk,
					Mode:        "details_scrape",
				}, "", false
			}
			return resolvedCandidateLinks{}, "详情页未找到下载链接", false
		}
		return resolvedCandidateLinks{}, fmt.Sprintf("HTTP %d 详情页请求异常", resp.StatusCode), false
	}

	return resolvedCandidateLinks{}, "站点缺少可用下载凭证或宿主 SiteID", true
}

func (p *IYUUAutoSeedPlugin) resolveAPISignedLink(ctx context.Context, site pluginsdk.SiteSummary, ov *SiteOverride, iyuuSite IYUUSite, tmpl string, cand IYUUSeedCandidate, baseURL string) (signedURL, mode, lastErr string, isCred bool) {
	isBearerLink := strings.Contains(tmpl, "download-link")
	relPath := "/" + strings.TrimLeft(strings.ReplaceAll(strings.ReplaceAll(tmpl, "{}", cand.TorrentID), "{id}", cand.TorrentID), "/")
	if !isBearerLink {
		if strings.Contains(relPath, "?") {
			relPath += "&id=" + url.QueryEscape(cand.TorrentID)
		} else {
			relPath += "?id=" + url.QueryEscape(cand.TorrentID)
		}
	}

	// Priority A: Use Neo-Go v1.0.9 Host SiteFetch API channel when the host site already has an API Key configured!
	if site.ID > 0 && site.HasAPIKey {
		reqBody := ""
		headers := map[string]string{"Accept": "application/json"}
		if isBearerLink {
			reqBody = "{}"
			headers["Content-Type"] = "application/json"
		}
		resp, err := p.fetchSiteText(ctx, site.ID, site.Domain, pluginsdk.SiteFetchTargetAPI, relPath, http.MethodPost, reqBody, headers)
		if err == nil && resp != nil {
			if u, perr, cred := parseAPIDownloadLinkResponse(resp.StatusCode, []byte(resp.Body), isBearerLink); u != "" {
				return u, "host_api", "", false
			} else if perr != "" {
				lastErr = perr
				if cred {
					isCred = true
				}
			}
		} else if err != nil {
			lastErr = RedactReason(err.Error())
		}
	}

	// Priority B: Use user-configured SiteOverride APIKey/Token directly.
	apiKey := ""
	token := ""
	if ov != nil {
		apiKey = strings.TrimSpace(ov.APIKey)
		token = strings.TrimSpace(ov.Token)
	}
	if apiKey == "" && token == "" {
		if lastErr != "" {
			return "", "", lastErr, isCred
		}
		return "", "", "站点存取令牌/API Key 未配置（请在宿主站点设置或「下载器与站点」覆盖配置填写）", true
	}

	reg := RegisteredDomain(nonEmpty(site.Domain, iyuuSite.BaseURL))
	bases := uniqueStrings([]string{
		baseURL,
		iyuuSite.NormalizedBaseURL(),
		func() string {
			if reg != "" {
				return "https://api." + reg
			}
			return ""
		}(),
		func() string {
			if reg != "" {
				return "https://" + reg
			}
			return ""
		}(),
	})

	for _, base := range bases {
		fullURL := strings.TrimRight(base, "/") + relPath
		var bodyReader io.Reader
		if isBearerLink {
			bodyReader = bytes.NewReader([]byte("{}"))
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, fullURL, bodyReader)
		if err != nil {
			continue
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "MoviePilot-IYUUAutoSeed/3.2")
		if isBearerLink {
			authTok := nonEmpty(apiKey, token)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+authTok)
		} else {
			req.Header.Set("x-api-key", nonEmpty(apiKey, token))
		}
		resp, err := p.httpClient.Do(req)
		if err != nil {
			lastErr = "下载链接接口无响应"
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		u, perr, cred := parseAPIDownloadLinkResponse(resp.StatusCode, raw, isBearerLink)
		if u != "" {
			return u, "override_api", "", false
		}
		lastErr = perr
		if cred {
			return "", "", lastErr, true
		}
	}
	return "", "", nonEmpty(lastErr, "下载链接接口返回为空"), isCred
}

func parseAPIDownloadLinkResponse(statusCode int, raw []byte, isBearerLink bool) (signedURL, errMsg string, isCred bool) {
	if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden {
		return "", fmt.Sprintf("HTTP %d 下载链接接口鉴权被拒", statusCode), true
	}
	var payload struct {
		Code    any    `json:"code"`
		Msg     string `json:"msg"`
		Message string `json:"message"`
		Data    any    `json:"data"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", fmt.Sprintf("下载链接接口响应非 JSON（HTTP %d）", statusCode), false
	}
	if s, ok := payload.Data.(string); ok && strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s), "", false
	}
	if m, ok := payload.Data.(map[string]any); ok {
		if u, ok := m["url"].(string); ok && strings.TrimSpace(u) != "" {
			return strings.TrimSpace(u), "", false
		}
	}
	code := parseIYUUCode(payload.Code)
	msg := nonEmpty(payload.Msg, payload.Message)
	cred := code == 401 || code == 403 || statusCode == 401 || statusCode == 403
	if isBearerLink || msg != "" {
		return "", fmt.Sprintf("下载链接接口异常：code=%v msg=%s", payload.Code, msg), cred
	}
	return "", fmt.Sprintf("下载链接接口未返回有效 URL（HTTP %d）", statusCode), cred
}

func (p *IYUUAutoSeedPlugin) resolveDownhashViaAPI(ctx context.Context, baseURL, apiKey, tmpl string, cand IYUUSeedCandidate, torrentName string) string {
	if baseURL == "" || apiKey == "" || torrentName == "" {
		return ""
	}
	keywords := uniqueStrings([]string{
		torrentName,
		truncateRunes(torrentName, 40),
		truncateRunes(torrentName, 24),
	})
	targetHash := strings.ToLower(strings.TrimSpace(cand.InfoHash))
	for _, kw := range keywords {
		if len([]rune(kw)) < 4 {
			continue
		}
		payload, _ := json.Marshal(map[string]any{
			"keyword":     kw,
			"page_number": 0,
			"page_size":   50,
			"visible":     1,
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/api/v1/torrent/search", bytes.NewReader(payload))
		if err != nil {
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("x-api-key", apiKey)
		resp, err := p.httpClient.Do(req)
		if err != nil {
			return ""
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		_ = resp.Body.Close()
		var out struct {
			Data []struct {
				ID       any    `json:"id"`
				InfoHash string `json:"info_hash"`
				DownHash string `json:"downhash"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &out) != nil {
			continue
		}
		for _, item := range out.Data {
			if strings.ToLower(strings.TrimSpace(item.InfoHash)) == targetHash && strings.TrimSpace(item.DownHash) != "" {
				filled, missing := fillTemplate(tmpl, map[string]string{
					"id":       nonEmpty(anyIDString(item.ID), cand.TorrentID),
					"hash":     strings.TrimSpace(item.DownHash),
					"downHash": strings.TrimSpace(item.DownHash),
				})
				if len(missing) == 0 {
					return resolveURL(baseURL, filled)
				}
			}
		}
	}
	return ""
}

func truncateRunes(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= max {
		return string(r)
	}
	return string(r[:max])
}

// fetchTorrentBinary fetches a .torrent file directly if self-signed/credentialed, or via host SiteFetch.
// Strictly validates bencode structure & detects UTF-8 JSON corruption from host SiteFetchResponse.Body.
func (p *IYUUAutoSeedPlugin) fetchTorrentBinary(ctx context.Context, site pluginsdk.SiteSummary, targetURL string, needsCookie bool) ([]byte, string, string, int) {
	if !needsCookie || isCredentialedDownloadURL(targetURL) {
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
	// Convert to relative path for host SiteFetch so subdomain differences never trigger 403 same-origin rejection.
	relPath := targetURL
	if parsed, err := url.Parse(targetURL); err == nil && parsed.Scheme != "" {
		relPath = strings.TrimLeft(parsed.RequestURI(), "/")
	}
	resp, err := p.fetchSiteText(ctx, site.ID, site.Domain, pluginsdk.SiteFetchTargetWeb, relPath, http.MethodGet, "", nil)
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
