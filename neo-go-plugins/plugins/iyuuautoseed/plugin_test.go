package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func makeTestTorrent(name string) ([]byte, string) {
	info := "d4:name" + itoa(len(name)) + ":" + name + "12:piece lengthi16384e6:pieces20:\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0a\x0b\x0c\x0d\x0e\x0f\x10\x11\x12\x13\x14e"
	sum := sha1.Sum([]byte(info))
	full := []byte("d8:announce16:http://pt.test/a4:info" + info + "e")
	return full, hex.EncodeToString(sum[:])
}

func itoa(n int) string {
	return string(bytes.TrimSpace([]byte(jsonNum(n))))
}
func jsonNum(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestBencodeAndRedaction(t *testing.T) {
	tor, wantHash := makeTestTorrent("demo.mkv")
	gotHash, err := TorrentInfoHash(tor)
	if err != nil || gotHash != wantHash {
		t.Fatalf("TorrentInfoHash=%q err=%v want %q", gotHash, err, wantHash)
	}
	if !LooksLikeErrorPage([]byte("<!DOCTYPE html><html>login</html>")) {
		t.Fatalf("expected HTML to look like error page")
	}
	if !HasUTF8Replacement([]byte("d\xef\xbf\xbd")) {
		t.Fatalf("expected replacement bytes to be detected")
	}
	masked := MaskURL("https://pt.example.org/download.php?id=123&passkey=SUPERSECRET&downhash=XYZ")
	if strings.Contains(masked, "SUPERSECRET") || strings.Contains(masked, "XYZ") || strings.Contains(masked, "pt.example.org") {
		t.Fatalf("MaskURL leaked secret/host: %q", masked)
	}
	red := RedactReason("err passkey=abc123 hash=0123456789abcdef0123456789abcdef01234567")
	if strings.Contains(red, "abc123") || strings.Contains(red, "0123456789abcdef") {
		t.Fatalf("RedactReason leaked secret: %q", red)
	}
}

func TestIYUUClientBatchAndFallback(t *testing.T) {
	var reportCalls atomic.Int32
	var indexCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/reseed/sites/index":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"sites": []map[string]any{
					{"id": 1, "site": "demo", "nickname": "DemoPT", "base_url": "https://demo.example.org", "download_page": "download.php?id={id}&passkey={passkey}"},
				}},
			})
		case "/reseed/sites/reportExisting":
			n := reportCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"sid_sha1": "sidsha-" + itoa(int(n))}})
		case "/reseed/index/index":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			n := indexCalls.Add(1)
			if n == 1 {
				// Simulate timestamp expiry -> must retry with fresh timestamp
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 400, "msg": "时间戳已过期"})
				return
			}
			if n == 2 {
				// Simulate subset miss -> trigger full fallback
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 404, "msg": "未查询到可辅种数据"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"aaaa": map[string]any{"torrent": []map[string]any{{"sid": 1, "torrent_id": 42, "info_hash": "bbbb"}}},
				},
			})
		}
	}))
	defer srv.Close()

	cli := NewIYUUClient("tok-1", srv.Client())
	cli.apiBase = srv.URL
	cli.SetReportSIDs([]string{"1"})
	res, msg, code := cli.GetSeedInfo(context.Background(), []string{"dddd", "aaaa"})
	if code != 0 || len(res["aaaa"]) != 1 || res["aaaa"][0].TorrentID != "42" {
		t.Fatalf("unexpected GetSeedInfo res=%#v msg=%q code=%d", res, msg, code)
	}
	if reportCalls.Load() < 2 {
		t.Fatalf("expected fallback reportExisting call, got %d", reportCalls.Load())
	}
}

func TestQBittorrentClientV5AndCookie(t *testing.T) {
	torBytes, wantHash := makeTestTorrent("qbtest.mkv")
	var gotStopped, gotAuth, removedTempTag, deletedGlobalTag atomic.Bool
	var loginHit atomic.Bool
	var tempTag string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			loginHit.Store(true)
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "ok"})
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/app/version":
			if r.Header.Get("Authorization") == "Bearer qb5-key" {
				gotAuth.Store(true)
			}
			_, _ = w.Write([]byte("v5.0.4"))
		case "/api/v2/torrents/add":
			_ = r.ParseMultipartForm(4 << 20)
			if r.FormValue("stopped") == "true" && r.FormValue("paused") == "true" {
				gotStopped.Store(true)
			}
			for _, t := range strings.Split(r.FormValue("tags"), ",") {
				if strings.HasPrefix(t, "mpiyuu-") {
					tempTag = t
				}
			}
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"hash": wantHash, "name": "qbtest.mkv", "save_path": "/downloads", "tags": "辅种," + tempTag, "state": "stoppedUP", "progress": 1.0, "total_size": 1024, "completed": 1024},
			})
		case "/api/v2/torrents/removeTags":
			removedTempTag.Store(true)
		case "/api/v2/torrents/deleteTags":
			deletedGlobalTag.Store(true)
		case "/api/v2/torrents/start", "/api/v2/torrents/recheck":
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	// qB 5.x Bearer API key mode
	qb5 := NewQBClient(DownloaderConfig{Name: "qb5", Type: "qbittorrent", URL: srv.URL, APIKey: "qb5-key"})
	if ver, err := qb5.Test(context.Background()); err != nil || ver != "v5.0.4" || !gotAuth.Load() {
		t.Fatalf("qb5 Test failed: ver=%q err=%v auth=%v", ver, err, gotAuth.Load())
	}
	h, dup, err := qb5.AddTorrent(context.Background(), torBytes, AddTorrentOptions{SavePath: "/downloads", Tags: []string{"辅种"}, Paused: true, ReuseSavePath: true})
	if err != nil || dup || h != wantHash || !gotStopped.Load() || !removedTempTag.Load() || !deletedGlobalTag.Load() {
		t.Fatalf("qb5 AddTorrent failed: h=%q want=%q err=%v stopped=%v rm=%v del=%v", h, wantHash, err, gotStopped.Load(), removedTempTag.Load(), deletedGlobalTag.Load())
	}
	if err := qb5.StartTorrents(context.Background(), []string{wantHash}); err != nil {
		t.Fatalf("qb5 StartTorrents failed: %v", err)
	}

	// qB 4.x cookie login mode
	qb4 := NewQBClient(DownloaderConfig{Name: "qb4", Type: "qbittorrent", URL: srv.URL, Username: "admin", Password: "pw"})
	if _, err := qb4.Test(context.Background()); err != nil || !loginHit.Load() {
		t.Fatalf("qb4 cookie login failed: err=%v loginHit=%v", err, loginHit.Load())
	}
}

func TestTransmissionClientSessionRetry(t *testing.T) {
	torBytes, wantHash := makeTestTorrent("trtest.mkv")
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("X-Transmission-Session-Id") != "sess-ok" {
			w.Header().Set("X-Transmission-Session-Id", "sess-ok")
			w.WriteHeader(http.StatusConflict)
			return
		}
		var req struct {
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Method {
		case "session-get":
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "arguments": map[string]any{"version": "4.0.5"}})
		case "torrent-add":
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "arguments": map[string]any{"torrent-added": map[string]any{"hashString": wantHash}}})
		case "torrent-get":
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "arguments": map[string]any{"torrents": []map[string]any{
				{"hashString": wantHash, "name": "trtest.mkv", "downloadDir": "/downloads", "totalSize": 2048, "leftUntilDone": 0, "percentDone": 1.0, "status": 6, "labels": []string{"辅种"}},
			}}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "arguments": map[string]any{}})
		}
	}))
	defer srv.Close()

	tr := NewTransmissionClient(DownloaderConfig{Name: "tr", Type: "transmission", URL: srv.URL})
	ver, err := tr.Test(context.Background())
	if err != nil || ver != "4.0.5" || calls.Load() < 2 {
		t.Fatalf("tr Test failed: ver=%q err=%v calls=%d", ver, err, calls.Load())
	}
	h, dup, err := tr.AddTorrent(context.Background(), torBytes, AddTorrentOptions{SavePath: "/downloads", Paused: true, Tags: []string{"辅种"}})
	if err != nil || dup || h != wantHash {
		t.Fatalf("tr AddTorrent failed: h=%q dup=%v err=%v", h, dup, err)
	}
	items, err := tr.ListTorrents(context.Background(), nil)
	if err != nil || len(items) != 1 || !items[0].IsSeeding {
		t.Fatalf("tr ListTorrents failed: %#v err=%v", items, err)
	}
}

func TestSiteFetchBinaryCorruptionDetection(t *testing.T) {
	dir := t.TempDir()
	hostSock := filepath.Join(dir, "host.sock")
	token := "test-token"
	corrupted := string([]byte("d8:announce10:http://a/1\xff\xfe4:infoe")) // invalid UTF-8 becomes U+FFFD in JSON

	mux := http.NewServeMux()
	mux.HandleFunc("/host/v1/sites/fetch", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(pluginsdk.SiteFetchResponse{
			StatusCode:  http.StatusOK,
			ContentType: "application/x-bittorrent",
			Body:        corrupted,
		})
	})
	hl, _ := net.Listen("unix", hostSock)
	hs := &http.Server{Handler: mux}
	go func() { _ = hs.Serve(hl) }()
	defer func() { _ = hs.Close(); _ = hl.Close() }()

	p := NewPlugin()
	p.host = pluginsdk.NewHostClient(hostSock, token)
	raw, reason, _, _ := p.fetchTorrentBinary(context.Background(), pluginsdk.SiteSummary{ID: 7, Domain: "pt.test"}, "https://pt.test/download.php?id=1", true)
	if len(raw) != 0 || !strings.Contains(reason, "UTF-8 JSON") {
		t.Fatalf("expected UTF-8 corruption diagnostic, got raw=%d reason=%q", len(raw), reason)
	}
}

func TestMockUDSHandshakeSecretMaskingAndCircuitBreaker(t *testing.T) {
	dir := t.TempDir()
	hostSock := filepath.Join(dir, "host.sock")
	pluginSock := filepath.Join(dir, "plugin.sock")
	token := "tok-iyuu-uds"

	kv := map[string]any{}
	savedCfg := map[string]any{}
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
	hostMux.HandleFunc("/host/v1/sites", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"sites": []pluginsdk.SiteSummary{{ID: 1, Name: "Demo", Domain: "demo.test", Enabled: true}}})
	})
	hostMux.HandleFunc("/host/v1/downloaders", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"downloaders": []pluginsdk.DownloaderSnapshot{}})
	})
	hl, _ := net.Listen("unix", hostSock)
	hs := &http.Server{Handler: hostMux}
	go func() { _ = hs.Serve(hl) }()
	defer func() { _ = hs.Close(); _ = hl.Close() }()

	plugin := NewPlugin()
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
			PluginID:     "IYUUAutoSeed",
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
			t.Fatalf("%s %s err: %v", method, path, err)
		}
		return resp
	}

	for i := 0; i < 40; i++ {
		req, _ := http.NewRequest(http.MethodGet, "http://plugin/_internal/health", nil)
		req.Header.Set(pluginsdk.HeaderPluginToken, token)
		if resp, err := cli.Do(req); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}

	resp := do(http.MethodPost, "/_internal/init", pluginsdk.InitRequest{
		PluginID:         "IYUUAutoSeed",
		StorageNamespace: "IYUUAutoSeed",
		Config: map[string]any{
			"enabled": true,
			"token":   "IYUU-SECRET",
			"downloader_configs": []map[string]any{
				{"name": "qB", "type": "qbittorrent", "url": "http://127.0.0.1:8080", "password": "pw-secret", "enabled": true},
			},
		},
	})
	_ = resp.Body.Close()
	if _, leaked := savedCfg["token"]; leaked {
		t.Fatalf("IYUU token leaked into PluginConfig")
	}

	// Update with __KEEP__ -> secrets preserved and never returned in plaintext
	resp = do(http.MethodPut, "/_proxy/config", map[string]any{
		"token": SecretKeepSentinel,
		"downloader_configs": []map[string]any{
			{"name": "qB", "type": "qbittorrent", "url": "http://127.0.0.1:8080", "password": SecretKeepSentinel, "enabled": true},
		},
	})
	var cfgResp struct {
		Data map[string]any `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&cfgResp)
	_ = resp.Body.Close()
	if cfgResp.Data["token"] != SecretKeepSentinel || plugin.secrets.Token != "IYUU-SECRET" {
		t.Fatalf("token __KEEP__ failed: %#v", cfgResp.Data)
	}
	if plugin.secrets.Downloaders[0].Password != "pw-secret" {
		t.Fatalf("downloader password __KEEP__ failed")
	}

	// Escalate site failure 3 rounds -> circuit breaker hold, then unhold!
	for r := 1; r <= SiteHoldAfterRnds; r++ {
		plugin.roundSeq = r
		plugin.siteDown["bad.test"] = "credential"
		it := RunHistoryItem{}
		plugin.escalateSiteFailures(&it)
	}
	if !plugin.siteHeldLocked("bad.test") {
		t.Fatalf("expected bad.test to be held after %d rounds", SiteHoldAfterRnds)
	}
	resp = do(http.MethodPost, "/_proxy/site/unhold", map[string]any{"domain": "bad.test"})
	_ = resp.Body.Close()
	if plugin.siteHeldLocked("bad.test") {
		t.Fatalf("expected bad.test to be unheld")
	}

	resp = do(http.MethodPost, "/_internal/stop", nil)
	_ = resp.Body.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeWithOptions err: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("plugin did not stop in time")
	}
}
