package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestICSEscapeAndFold(t *testing.T) {
	got := ICSEscape("A\\B;C,D\r\nE\nF")
	want := `A\\B\;C\,D\nE\nF`
	if got != want {
		t.Fatalf("ICSEscape=%q want %q", got, want)
	}

	// Ensure multi-byte UTF-8 characters are never split across folded lines.
	long := "SUMMARY:" + strings.Repeat("繁中测试", 25)
	folded := ICSFold(long)
	parts := strings.Split(folded, "\r\n")
	if len(parts) < 2 {
		t.Fatalf("expected folded line, got %d part(s)", len(parts))
	}
	if len(parts[0]) > 75 {
		t.Fatalf("first line exceeds 75 bytes: %d", len(parts[0]))
	}
	for i := 1; i < len(parts); i++ {
		if !strings.HasPrefix(parts[i], " ") {
			t.Fatalf("continuation line %d missing leading space", i)
		}
		if len(parts[i]) > 75 {
			t.Fatalf("continuation line %d exceeds 75 bytes: %d", i, len(parts[i]))
		}
	}
	unfolded := strings.ReplaceAll(folded, "\r\n ", "")
	if unfolded != long {
		t.Fatalf("unfolded mismatch")
	}
}

func TestGenerateICSAndSkipWash(t *testing.T) {
	if IsCalendarSubscribe(pluginsdk.SubscribeItem{ID: 1, Name: "洗版", BestVersion: true}) {
		t.Fatalf("best_version subscribe must be skipped")
	}
	if !IsCalendarSubscribe(pluginsdk.SubscribeItem{ID: 2, Name: "追更", BestVersion: false}) {
		t.Fatalf("regular subscribe must be included")
	}

	s := 1
	ep := 3
	ics := GenerateICS(map[string]CalendarEvent{
		"a": {
			UID:         "uid-1",
			AllDay:      true,
			AirDate:     "2026-12-20",
			Summary:     "[3/12]测试番剧 (2026)",
			Description: "S01E03 测试, 简介; 换行\n第二行",
		},
		"b": {
			UID:     "uid-2",
			AllDay:  false,
			DTStart: "20261221T120000Z",
			DTEnd:   "20261221T122400Z",
			Summary: "定时事件",
			Season:  &s,
			Episode: &ep,
		},
	}, "我的日历", "Asia/Shanghai")

	for _, needle := range []string{
		"BEGIN:VCALENDAR\r\n",
		"VERSION:2.0\r\n",
		"X-WR-CALNAME:我的日历\r\n",
		"DTSTART;VALUE=DATE:20261220\r\n",
		"DTEND;VALUE=DATE:20261221\r\n",
		"DTSTART:20261221T120000Z\r\n",
		"END:VCALENDAR\r\n",
	} {
		if !strings.Contains(ics, needle) {
			t.Fatalf("missing %q in ICS:\n%s", needle, ics)
		}
	}
	if strings.Contains(StripDTStamp(ics), "DTSTAMP:") {
		t.Fatalf("StripDTStamp failed to remove DTSTAMP")
	}
}

func TestGistURLAndMirrors(t *testing.T) {
	if got := NormalizeProxyPrefix("edgeone.gh-proxy.org"); got != "https://edgeone.gh-proxy.org/" {
		t.Fatalf("NormalizeProxyPrefix=%q", got)
	}
	if got := NormalizeGistFilename("../../evil/my cal"); got != "my_cal.ics" {
		t.Fatalf("NormalizeGistFilename=%q", got)
	}
	raw := BuildGistRawURL("alice", "abc123", "my.ics")
	if raw != "https://gist.githubusercontent.com/alice/abc123/raw/my.ics" {
		t.Fatalf("raw=%q", raw)
	}
	sub := BuildGistSubscribeURL(raw, "https://edgeone.gh-proxy.org")
	if sub != "https://edgeone.gh-proxy.org/"+raw {
		t.Fatalf("sub=%q", sub)
	}
	if len(DefaultGistMirrors) < 8 {
		t.Fatalf("expected 8 mirror presets, got %d", len(DefaultGistMirrors))
	}
}

func TestMockUDSHandshakeAndKeepSentinel(t *testing.T) {
	dir := t.TempDir()
	hostSock := filepath.Join(dir, "host.sock")
	pluginSock := filepath.Join(dir, "plugin.sock")
	token := "test-token-subcal"

	kv := map[string]any{}
	savedCfg := map[string]any{}
	s1 := 1
	subList := []pluginsdk.SubscribeItem{
		{ID: 1, Name: "洗版跳过", BestVersion: true, BangumiID: 111, Type: "电视剧", Season: &s1},
		{ID: 2, Name: "测试动画", BestVersion: false, BangumiID: 222, Type: "电视剧", Year: "2026", Season: &s1},
	}

	hostMux := http.NewServeMux()
	hostMux.HandleFunc("/host/v1/kv/", func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/host/v1/kv/")
		switch r.Method {
		case http.MethodGet:
			v, ok := kv[key]
			_ = json.NewEncoder(w).Encode(map[string]any{"key": key, "found": ok, "value": v})
		case http.MethodPut:
			var body struct{ Value any }
			_ = json.NewDecoder(r.Body).Decode(&body)
			kv[key] = body.Value
			_ = json.NewEncoder(w).Encode(pluginsdk.APIResponse{Success: true})
		case http.MethodDelete:
			delete(kv, key)
			_ = json.NewEncoder(w).Encode(pluginsdk.APIResponse{Success: true})
		}
	})
	hostMux.HandleFunc("/host/v1/config", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			_ = json.NewDecoder(r.Body).Decode(&savedCfg)
		}
		_ = json.NewEncoder(w).Encode(savedCfg)
	})
	hostMux.HandleFunc("/host/v1/subscribes", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"items": subList})
	})
	hl, err := net.Listen("unix", hostSock)
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: hostMux}
	go func() { _ = hs.Serve(hl) }()
	defer func() { _ = hs.Close(); _ = hl.Close() }()

	bgm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total": 1,
			"data": []map[string]any{
				{"id": 9001, "airdate": "2026-12-20", "ep": 1, "name_cn": "第一话", "desc": "开播", "duration_seconds": 1440},
			},
		})
	}))
	defer bgm.Close()

	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/user":
			w.Header().Set("X-OAuth-Scopes", "gist")
			_ = json.NewEncoder(w).Encode(map[string]any{"login": "alice"})
		case r.URL.Path == "/gists" && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "gist99", "owner": map[string]any{"login": "alice"}, "html_url": "https://gist.github.com/alice/gist99"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer gh.Close()

	plugin := NewPlugin()
	plugin.bangumiAPIBase = bgm.URL
	plugin.useHostNetFetch = false
	plugin.ghEndpoints = githubEndpoints{APIBase: gh.URL, DeviceCodeURL: gh.URL + "/dev", OAuthTokenURL: gh.URL + "/tok"}
	mf := plugin.Manifest()
	mf.Normalize()
	if err := mf.Validate(); err != nil {
		t.Fatalf("manifest invalid: %v", err)
	}
	if _, err := pluginsdk.LoadManifestFile("manifest.yaml"); err != nil {
		t.Fatalf("manifest.yaml invalid: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- pluginsdk.ServeWithOptions(ctx, pluginsdk.ServeOptions{
			PluginID:     "SubscribeCal",
			PluginSocket: pluginSock,
			HostSocket:   hostSock,
			HostToken:    token,
		}, plugin)
	}()

	cli := &http.Client{Transport: &http.Transport{DialContext: func(c context.Context, _, _ string) (net.Conn, error) {
		return net.Dial("unix", pluginSock)
	}}}
	do := func(method, path string, body any) *http.Response {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, _ := http.NewRequest(method, "http://plugin"+path, rdr)
		req.Header.Set(pluginsdk.HeaderPluginToken, token)
		req.Header.Set(pluginsdk.HeaderMPPluginToken, token)
		resp, err := cli.Do(req)
		if err != nil {
			t.Fatalf("%s %s failed: %v", method, path, err)
		}
		return resp
	}

	// Wait for health
	var healthy bool
	for i := 0; i < 40; i++ {
		req, _ := http.NewRequest(http.MethodGet, "http://plugin/_internal/health", nil)
		req.Header.Set(pluginsdk.HeaderPluginToken, token)
		if resp, err := cli.Do(req); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				healthy = true
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !healthy {
		t.Fatalf("plugin did not become healthy")
	}

	// Init with plaintext github_token -> must migrate to KV and strip from config!
	resp := do(http.MethodPost, "/_internal/init", pluginsdk.InitRequest{
		PluginID:         "SubscribeCal",
		StorageNamespace: "SubscribeCal",
		Config:           map[string]any{"enabled": true, "github_token": "secret-pat-123", "gist_proxy": "edgeone.gh-proxy.org"},
	})
	_ = resp.Body.Close()
	if _, leaked := savedCfg["github_token"]; leaked {
		t.Fatalf("github_token leaked into PluginConfig")
	}

	// Save config with __KEEP__ -> token must remain preserved!
	resp = do(http.MethodPut, "/_proxy/config", map[string]any{"enabled": true, "github_token": TokenKeepSentinel, "calname": "新日历"})
	var cfgResp struct {
		Data map[string]any `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&cfgResp)
	_ = resp.Body.Close()
	if cfgResp.Data["github_token"] != TokenKeepSentinel || cfgResp.Data["has_github_token"] != true {
		t.Fatalf("expected masked keep token, got %#v", cfgResp.Data)
	}

	// Synchronous refresh via proxy
	resp = do(http.MethodPost, "/_proxy/refresh?sync=1", nil)
	_ = resp.Body.Close()

	// Download ICS
	resp = do(http.MethodGet, "/_proxy/download/calendar.ics", nil)
	buf := new(bytes.Buffer)
	_, _ = buf.ReadFrom(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(buf.String(), "测试动画") || strings.Contains(buf.String(), "洗版跳过") {
		t.Fatalf("unexpected ICS output:\n%s", buf.String())
	}

	// Sync to Gist using kept token
	resp = do(http.MethodPost, "/_proxy/gist/sync", map[string]any{})
	var gistResp struct {
		Success bool              `json:"success"`
		Data    GistStatusPayload `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&gistResp)
	_ = resp.Body.Close()
	if !gistResp.Success || gistResp.Data.GistID != "gist99" || !strings.HasPrefix(gistResp.Data.SubscribeURL, "https://edgeone.gh-proxy.org/") {
		t.Fatalf("unexpected gist sync: %#v", gistResp)
	}

	// Graceful stop
	resp = do(http.MethodPost, "/_internal/stop", nil)
	_ = resp.Body.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeWithOptions error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("plugin did not stop promptly")
	}
}
