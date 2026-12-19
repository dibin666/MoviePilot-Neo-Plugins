package main

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	ICSDateTimeFormat = "20060102T150405Z"
	DefaultTZ         = "Asia/Shanghai"
	DefaultCalName    = "追剧日历"
	TokenKeepSentinel = "__KEEP__"
	GistAuthDataKey   = "__github_auth__"
	GistMetaDataKey   = "__gist_meta__"
	TMDBAuthDataKey   = "__tmdb_auth__"
	SubKeysDataKey    = "__key__"
)

var (
	httpSchemeRe   = regexp.MustCompile(`(?i)^https?://`)
	unsafeFileRe   = regexp.MustCompile(`[^A-Za-z0-9._\-\p{Han}]+`)
	dtstampLineRe  = regexp.MustCompile(`(?m)^DTSTAMP:.*\r?$`)
	cronFieldsDesc = "0 */12 * * *"
)

// GistMirrorPreset matches legacy SubscribeCal domestic CDN mirror presets.
type GistMirrorPreset struct {
	Title string `json:"title"`
	Value string `json:"value"`
}

// DefaultGistMirrors lists verified GitHub Gist raw proxy mirrors.
var DefaultGistMirrors = []GistMirrorPreset{
	{Title: "直连 GitHub（不加速）", Value: ""},
	{Title: "Tencent EdgeOne（edgeone.gh-proxy.org · 推荐）", Value: "https://edgeone.gh-proxy.org/"},
	{Title: "香港直连节点（hk.gh-proxy.org）", Value: "https://hk.gh-proxy.org/"},
	{Title: "Fastly CDN（cdn.gh-proxy.org）", Value: "https://cdn.gh-proxy.org/"},
	{Title: "GH-Proxy 主站（gh-proxy.org）", Value: "https://gh-proxy.org/"},
	{Title: "GH-Proxy 全球（gh-proxy.com）", Value: "https://gh-proxy.com/"},
	{Title: "GHFast 加速（ghfast.top）", Value: "https://ghfast.top/"},
	{Title: "YYLX 加速（git.yylx.win）", Value: "https://git.yylx.win/"},
}

// CalendarInfo holds raw episode or movie release metadata from TMDB or Bangumi.
type CalendarInfo struct {
	AirDate       string `json:"air_date,omitempty"`
	EpisodeNumber *int   `json:"episode_number,omitempty"`
	EpisodeType   string `json:"episode_type,omitempty"`
	Title         string `json:"title,omitempty"`
	Name          string `json:"name,omitempty"`
	ID            string `json:"id,omitempty"`
	Overview      string `json:"overview,omitempty"`
	Runtime       int    `json:"runtime,omitempty"`
	SeasonNumber  *int   `json:"season_number,omitempty"`
	Source        string `json:"source,omitempty"`
}

// CalendarEvent is persisted per subscription key in plugindata KV and serialized to ICS.
type CalendarEvent struct {
	Created       string `json:"created,omitempty"`
	DTStart       string `json:"dtstart,omitempty"`
	DTEnd         string `json:"dtend,omitempty"`
	AllDay        bool   `json:"all_day"`
	AirDate       string `json:"air_date,omitempty"`
	Summary       string `json:"summary,omitempty"`
	EpisodeName   string `json:"episode_name,omitempty"`
	Description   string `json:"description,omitempty"`
	Season        *int   `json:"season,omitempty"`
	Episode       *int   `json:"episode,omitempty"`
	TotalEpisodes *int   `json:"total_episodes,omitempty"`
	Location      string `json:"location,omitempty"`
	UID           string `json:"uid,omitempty"`
	Transp        string `json:"transp,omitempty"`
	Sequence      int    `json:"sequence"`
	Status        string `json:"status,omitempty"`
	LastModified  string `json:"last_modified,omitempty"`
	Source        string `json:"source,omitempty"`
}

// TimeLineItem is returned to the UI for calendar grid and timeline views.
type TimeLineItem struct {
	ID            int64   `json:"id"`
	Date          string  `json:"date"`
	DTStart       string  `json:"dtstart,omitempty"`
	DTEnd         string  `json:"dtend,omitempty"`
	AllDay        bool    `json:"all_day"`
	Summary       string  `json:"summary"`
	Name          string  `json:"name"`
	EpisodeName   string  `json:"episode_name,omitempty"`
	Description   string  `json:"description,omitempty"`
	UID           string  `json:"uid,omitempty"`
	Year          string  `json:"year,omitempty"`
	Type          string  `json:"type,omitempty"`
	Season        *int    `json:"season,omitempty"`
	Episode       *int    `json:"episode,omitempty"`
	TotalEpisodes *int    `json:"total_episodes,omitempty"`
	LackEpisode   *int    `json:"lack_episode,omitempty"`
	Poster        string  `json:"poster,omitempty"`
	Vote          float64 `json:"vote,omitempty"`
	State         string  `json:"state,omitempty"`
	TMDBID        int     `json:"tmdbid,omitempty"`
	DoubanID      string  `json:"doubanid,omitempty"`
	BangumiID     int     `json:"bangumiid,omitempty"`
	Source        string  `json:"source,omitempty"`
}

// LoadLocation returns the configured timezone or Asia/Shanghai fallback.
func LoadLocation(tzName string) *time.Location {
	tzName = strings.TrimSpace(tzName)
	if tzName == "" {
		tzName = DefaultTZ
	}
	loc, err := time.LoadLocation(tzName)
	if err != nil {
		loc, err = time.LoadLocation(DefaultTZ)
		if err != nil {
			return time.FixedZone("CST", 8*3600)
		}
	}
	return loc
}

// NormalizeProxyPrefix normalizes a GitHub proxy mirror prefix.
func NormalizeProxyPrefix(value string) string {
	text := strings.TrimSpace(value)
	if text == "" {
		return ""
	}
	if !httpSchemeRe.MatchString(text) {
		text = "https://" + text
	}
	return strings.TrimRight(text, "/") + "/"
}

// NormalizeGistFilename prevents path traversal and enforces .ics suffix.
func NormalizeGistFilename(value string) string {
	name := strings.TrimSpace(value)
	name = strings.ReplaceAll(name, "\\", "/")
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	name = unsafeFileRe.ReplaceAllString(name, "_")
	name = strings.Trim(name, "._")
	if name == "" {
		return "calendar.ics"
	}
	if !strings.HasSuffix(strings.ToLower(name), ".ics") {
		name += ".ics"
	}
	return name
}

// BuildGistRawURL constructs a commit-less raw URL always serving the latest gist revision.
func BuildGistRawURL(owner, gistID, filename string) string {
	cleanOwner := strings.TrimSpace(owner)
	cleanID := strings.TrimSpace(gistID)
	if cleanOwner == "" || cleanID == "" {
		return ""
	}
	cleanFile := NormalizeGistFilename(filename)
	return fmt.Sprintf("https://gist.githubusercontent.com/%s/%s/raw/%s",
		url.PathEscape(cleanOwner),
		url.PathEscape(cleanID),
		url.PathEscape(cleanFile),
	)
}

// BuildGistSubscribeURL prepends a mirror proxy prefix if configured.
func BuildGistSubscribeURL(rawURL, proxyPrefix string) string {
	cleanRaw := strings.TrimSpace(rawURL)
	if cleanRaw == "" {
		return ""
	}
	prefix := NormalizeProxyPrefix(proxyPrefix)
	if prefix == "" {
		return cleanRaw
	}
	return prefix + cleanRaw
}

// ParseDate parses YYYY-MM-DD (using the first 10 chars) into a UTC midnight time.
func ParseDate(value string) (time.Time, bool) {
	s := strings.TrimSpace(value)
	if len(s) < 10 {
		return time.Time{}, false
	}
	t, err := time.Parse("2006-01-02", s[:10])
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// ParseICSUTC parses YYYYMMDDTHHMMSSZ strings into UTC time.
func ParseICSUTC(value string) (time.Time, bool) {
	s := strings.TrimSpace(value)
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(ICSDateTimeFormat, s)
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

// UTCAirDate converts a local YYYY-MM-DD + delay minutes to RFC 5545 UTC format.
func UTCAirDate(airDate string, delayMinutes int, loc *time.Location) string {
	d, ok := ParseDate(airDate)
	if !ok {
		return ""
	}
	if loc == nil {
		loc = LoadLocation(DefaultTZ)
	}
	localDT := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, loc).Add(time.Duration(delayMinutes) * time.Minute)
	return localDT.UTC().Format(ICSDateTimeFormat)
}

// ICSEscape escapes RFC 5545 TEXT property values.
func ICSEscape(text string) string {
	if text == "" {
		return ""
	}
	r := strings.NewReplacer(
		`\`, `\\`,
		`;`, `\;`,
		`,`, `\,`,
		"\r\n", `\n`,
		"\n", `\n`,
		"\r", `\n`,
	)
	return r.Replace(text)
}

// ICSFold folds an iCalendar line at 75 octets without splitting UTF-8 characters.
func ICSFold(line string) string {
	if len(line) <= 75 {
		return line
	}
	var parts []string
	var cur strings.Builder
	curSize := 0
	limit := 75
	for _, ru := range line {
		size := utf8.RuneLen(ru)
		if size < 0 {
			size = 1
		}
		if curSize+size > limit && cur.Len() > 0 {
			parts = append(parts, cur.String())
			cur.Reset()
			curSize = 0
			limit = 74 // continuation line starts with single SP octet
		}
		cur.WriteRune(ru)
		curSize += size
	}
	if cur.Len() > 0 {
		parts = append(parts, cur.String())
	}
	return strings.Join(parts, "\r\n ")
}

// LocalDate returns the event's local date string (YYYY-MM-DD).
func (e CalendarEvent) LocalDate(loc *time.Location) (time.Time, bool) {
	if e.AllDay && e.AirDate != "" {
		return ParseDate(e.AirDate)
	}
	if dt, ok := ParseICSUTC(e.DTStart); ok {
		if loc == nil {
			loc = LoadLocation(DefaultTZ)
		}
		local := dt.In(loc)
		return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC), true
	}
	return ParseDate(e.AirDate)
}

// ToICSLines renders a CalendarEvent as RFC 5545 VEVENT lines.
func (e CalendarEvent) ToICSLines(loc *time.Location, nowUTC string) []string {
	if nowUTC == "" {
		nowUTC = time.Now().UTC().Format(ICSDateTimeFormat)
	}
	uid := strings.TrimSpace(e.UID)
	if uid == "" {
		uid = fmt.Sprintf("subcal-%d", time.Now().UnixNano())
	}
	dtstamp := e.LastModified
	if dtstamp == "" {
		dtstamp = nowUTC
	}
	lines := []string{
		"BEGIN:VEVENT",
		"UID:" + uid,
		"DTSTAMP:" + dtstamp,
	}
	if e.AllDay {
		if d, ok := e.LocalDate(loc); ok {
			lines = append(lines, "DTSTART;VALUE=DATE:"+d.Format("20060102"))
			lines = append(lines, "DTEND;VALUE=DATE:"+d.AddDate(0, 0, 1).Format("20060102"))
		}
	} else {
		if e.DTStart != "" {
			lines = append(lines, "DTSTART:"+e.DTStart)
		}
		if e.DTEnd != "" {
			lines = append(lines, "DTEND:"+e.DTEnd)
		}
	}
	if e.Summary != "" {
		lines = append(lines, "SUMMARY:"+ICSEscape(e.Summary))
	}
	if e.Description != "" {
		lines = append(lines, "DESCRIPTION:"+ICSEscape(e.Description))
	}
	if e.Location != "" {
		lines = append(lines, "LOCATION:"+ICSEscape(e.Location))
	}
	if e.Created != "" {
		lines = append(lines, "CREATED:"+e.Created)
	}
	status := e.Status
	if status == "" {
		status = "CONFIRMED"
	}
	transp := e.Transp
	if transp == "" {
		transp = "TRANSPARENT"
	}
	lines = append(lines,
		"LAST-MODIFIED:"+dtstamp,
		"SEQUENCE:"+strconv.Itoa(e.Sequence),
		"STATUS:"+status,
		"TRANSP:"+transp,
		"END:VEVENT",
	)
	return lines
}

// GenerateICS renders a complete RFC 5545 VCALENDAR document with CRLF line endings.
func GenerateICS(events map[string]CalendarEvent, calName, tzName string) string {
	calName = strings.TrimSpace(calName)
	if calName == "" {
		calName = DefaultCalName
	}
	tzName = strings.TrimSpace(tzName)
	if tzName == "" {
		tzName = DefaultTZ
	}
	loc := LoadLocation(tzName)
	nowUTC := time.Now().UTC().Format(ICSDateTimeFormat)

	lines := []string{
		"BEGIN:VCALENDAR",
		"PRODID:-//dibin666//MoviePilot SubscribeCal 2.3//CN",
		"VERSION:2.0",
		"CALSCALE:GREGORIAN",
		"METHOD:PUBLISH",
		"X-WR-CALNAME:" + ICSEscape(calName),
		"X-WR-TIMEZONE:" + tzName,
		"REFRESH-INTERVAL;VALUE=DURATION:PT6H",
		"X-PUBLISHED-TTL:PT6H",
	}

	keys := make([]string, 0, len(events))
	for k := range events {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		lines = append(lines, events[k].ToICSLines(loc, nowUTC)...)
	}
	lines = append(lines, "END:VCALENDAR")

	folded := make([]string, len(lines))
	for i, l := range lines {
		folded[i] = ICSFold(l)
	}
	return strings.Join(folded, "\r\n") + "\r\n"
}

// StripDTStamp removes volatile DTSTAMP lines before hashing ICS content for Gist dedup.
func StripDTStamp(ics string) string {
	return dtstampLineRe.ReplaceAllString(ics, "")
}

// BuildSubKey matches the legacy Python SubscribeCal KV key format for seamless reuse.
func BuildSubKey(id int64, tmdbID, bangumiID int, year string, season *int) string {
	identity := ""
	switch {
	case tmdbID > 0:
		identity = strconv.Itoa(tmdbID)
	case bangumiID > 0:
		identity = fmt.Sprintf("bgm%d", bangumiID)
	default:
		identity = fmt.Sprintf("sub%d", id)
	}
	seasonStr := "None"
	if season != nil {
		seasonStr = strconv.Itoa(*season)
	}
	yearStr := strings.TrimSpace(year)
	if yearStr == "" {
		yearStr = "None"
	}
	return fmt.Sprintf("__key_%s_%s_%s__", identity, yearStr, seasonStr)
}

// ComputeMedianRuntime calculates median runtime minutes across episodes with positive runtime.
func ComputeMedianRuntime(items []CalendarInfo) int {
	var runtimes []int
	for _, it := range items {
		if it.Runtime > 0 {
			runtimes = append(runtimes, it.Runtime)
		}
	}
	if len(runtimes) == 0 {
		return 0
	}
	sort.Ints(runtimes)
	mid := len(runtimes) / 2
	if len(runtimes)%2 == 1 {
		return runtimes[mid]
	}
	return (runtimes[mid-1] + runtimes[mid]) / 2
}

// BuildDescription builds an RFC 5545 description with SxxExx heading and truncated overview.
func BuildDescription(isTV bool, season, episode *int, epName, overview string) string {
	var parts []string
	if isTV {
		var heading strings.Builder
		if season != nil {
			fmt.Fprintf(&heading, "S%02d", *season)
		}
		if episode != nil {
			fmt.Fprintf(&heading, "E%02d", *episode)
		}
		if name := strings.TrimSpace(epName); name != "" {
			if heading.Len() > 0 {
				heading.WriteByte(' ')
			}
			heading.WriteString(name)
		}
		if heading.Len() > 0 {
			parts = append(parts, heading.String())
		}
	}
	ov := strings.TrimSpace(overview)
	if ov != "" {
		runes := []rune(ov)
		if len(runes) > 300 {
			ov = string(runes[:300]) + "…"
		}
		parts = append(parts, ov)
	}
	return strings.Join(parts, "\n")
}

// ValidateCron5 validates a standard 5-field cron expression.
func ValidateCron5(expr string) bool {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return false
	}
	bounds := [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	for i, f := range fields {
		if !validCronField(f, bounds[i][0], bounds[i][1]) {
			return false
		}
	}
	return true
}

func validCronField(raw string, minVal, maxVal int) bool {
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return false
		}
		rangePart := part
		if idx := strings.IndexByte(part, '/'); idx >= 0 {
			rangePart = part[:idx]
			step, err := strconv.Atoi(part[idx+1:])
			if err != nil || step <= 0 {
				return false
			}
		}
		if rangePart == "*" {
			continue
		}
		if idx := strings.IndexByte(rangePart, '-'); idx >= 0 {
			a, err1 := strconv.Atoi(rangePart[:idx])
			b, err2 := strconv.Atoi(rangePart[idx+1:])
			if err1 != nil || err2 != nil || a < minVal || b > maxVal || a > b {
				return false
			}
		} else {
			v, err := strconv.Atoi(rangePart)
			if err != nil || v < minVal || v > maxVal {
				return false
			}
		}
	}
	return true
}
