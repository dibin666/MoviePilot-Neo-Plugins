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
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func makeTestTorrent(name string) ([]byte, string) {
	info := "d4:name" + strconv.Itoa(len(name)) + ":" + name + "12:piece lengthi16384e6:pieces20:\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0a\x0b\x0c\x0d\x0e\x0f\x10\x11\x12\x13\x14e"
	sum := sha1.Sum([]byte(info))
	full := []byte("d8:announce16:http://pt.test/a4:info" + info + "e")
	return full, hex.EncodeToString(sum[:])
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

func TestSiteMatchingHierarchyAndU2Disambiguation(t *testing.T) {
	iyuuSites := map[string]IYUUSite{
		"1":  {ID: "1", Site: "keepfrds", Nickname: "朋友", BaseURL: "pt.keepfrds.com", DownloadPage: "download.php?id={}&passkey={passkey}"},
		"6":  {ID: "6", Site: "pter", Nickname: "猫站", BaseURL: "pterclub.com", DownloadPage: "download.php?id={}&passkey={passkey}"},
		"25": {ID: "25", Site: "chdbits", Nickname: "彩虹岛", BaseURL: "chdbits.co", DownloadPage: "download.php?id={}&passkey={passkey}"},
		"37": {ID: "37", Site: "dmhy", Nickname: "幼儿园", BaseURL: "u2.dmhy.org", DownloadPage: "download.php?id={}&passkey={passkey}"},
		"67": {ID: "67", Site: "hudbt", Nickname: "蝴蝶", BaseURL: "hudbt.hust.edu.cn", DownloadPage: "download.php?id={}&passkey={passkey}"},
	}

	hostSites := []pluginsdk.SiteSummary{
		{ID: 83, Name: "动漫花园", Domain: "dmhy.org", Enabled: true, Public: false}, // even if Public=false, must NOT shadow u2.dmhy.org!
		{ID: 6, Name: "幼儿园", Domain: "u2.dmhy.org", Enabled: true, Public: false},
		{ID: 43, Name: "朋友", Domain: "keepfrds.com", Enabled: true},
		{ID: 61, Name: "猫站", Domain: "pterclub.net", Enabled: true},
		{ID: 79, Name: "彩虹岛", Domain: "ptchdbits.co", Enabled: true},
		{ID: 42, Name: "蝴蝶", Domain: "hamsters.space", Enabled: false},
	}

	// dmhy.org MUST NOT falsely match u2.dmhy.org
	if m, ok := MatchIYUUSiteSummary(hostSites[0], iyuuSites); ok {
		t.Fatalf("dmhy.org falsely matched IYUU site %+v", m)
	}
	// u2.dmhy.org MUST match SID 37
	if m, ok := MatchIYUUSiteSummary(hostSites[1], iyuuSites); !ok || m.ID != "37" {
		t.Fatalf("u2.dmhy.org match=%+v ok=%v want SID 37", m, ok)
	}
	// Reverse match for SID 37 MUST pick ID 6 (幼儿园), NOT ID 83 (动漫花园)
	if hs, ok := matchLocalHostSite(iyuuSites["37"], hostSites); !ok || hs.ID != 6 {
		t.Fatalf("matchLocalHostSite(37)=%+v ok=%v want ID 6", hs, ok)
	}
	// keepfrds.com <-> pt.keepfrds.com
	if m, ok := MatchIYUUSiteSummary(hostSites[2], iyuuSites); !ok || m.ID != "1" {
		t.Fatalf("keepfrds match=%+v ok=%v want SID 1", m, ok)
	}
	// pterclub.net <-> pterclub.com
	if m, ok := MatchIYUUSiteSummary(hostSites[3], iyuuSites); !ok || m.ID != "6" {
		t.Fatalf("pterclub match=%+v ok=%v want SID 6", m, ok)
	}
	// ptchdbits.co (彩虹岛) <-> chdbits.co (彩虹岛)
	if m, ok := MatchIYUUSiteSummary(hostSites[4], iyuuSites); !ok || m.ID != "25" {
		t.Fatalf("chdbits match=%+v ok=%v want SID 25", m, ok)
	}
	// hamsters.space (蝴蝶) <-> hudbt (蝴蝶)
	if m, ok := MatchIYUUSiteSummary(hostSites[5], iyuuSites); !ok || m.ID != "67" {
		t.Fatalf("hudbt match=%+v ok=%v want SID 67", m, ok)
	}
}

func TestIYUUClientBatchFallbackRateLimitAndSignature(t *testing.T) {
	var reportCalls, indexCalls, sigCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/reseed/sites/index":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"sites": []map[string]any{
					{"id": 1, "site": "demo", "nickname": "DemoPT", "base_url": "https://demo.example.org", "download_page": "download.php?id={id}&passkey={passkey}"},
					{"id": 7, "site": "hdhome", "nickname": "家园", "base_url": "hdhome.org", "download_page": "download.php?id={}&uid={uid}&hash={hash}"},
				}},
			})
		case "/reseed/sites/reportExisting":
			n := reportCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"sid_sha1": "sidsha-" + strconv.Itoa(int(n))}})
		case "/reseed/sites/signature":
			sigCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"signString": "uid=99&downhash=SIGNED123", "expires_in": 1800}})
		case "/reseed/index/index":
			n := indexCalls.Add(1)
			if n == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 400, "msg": "时间戳已过期"})
				return
			}
			if n == 2 {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 404, "msg": "未查询到可辅种数据"})
				return
			}
			if n == 3 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"aaaa": map[string]any{"torrent": []map[string]any{{"sid": 1, "torrent_id": 42, "info_hash": "bbbb"}}},
					},
				})
				return
			}
			w.Header().Set("Retry-After", "120")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 429, "msg": "86400秒时间窗口内的次数500已耗尽"})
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

	// Cooperative site signature with TTL caching
	sig1, err := cli.GetSiteSignature(context.Background(), "99", "7")
	sig2, err2 := cli.GetSiteSignature(context.Background(), "99", "7")
	if err != nil || err2 != nil || sig1 != "uid=99&downhash=SIGNED123" || sig1 != sig2 || sigCalls.Load() != 1 {
		t.Fatalf("signature cache failed: sig1=%q sig2=%q err=%v calls=%d", sig1, sig2, err, sigCalls.Load())
	}

	// 429 triggers local rate-limit cooldown
	_, _, code429 := cli.GetSeedInfo(context.Background(), []string{"cccc"})
	if code429 != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", code429)
	}
	if limited, _, _ := cli.RateLimitStatus(); !limited {
		t.Fatalf("expected RateLimitStatus=true after 429")
	}
}

func TestQBittorrentClientV5StreamingHybridAndTargetedLookup(t *testing.T) {
	torBytes, wantHash := makeTestTorrent("qbtest.mkv")
	var gotStopped, gotAuth, removedTempTag, deletedGlobalTag, fullScanDuringAdd atomic.Bool
	var loginHit atomic.Bool
	var tempTag atomic.Value
	tempTag.Store("")
	var inAddPhase atomic.Bool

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
			_, _ = w.Write([]byte("v5.1.2"))
		case "/api/v2/torrents/add":
			_ = r.ParseMultipartForm(4 << 20)
			if r.FormValue("stopped") == "true" && r.FormValue("paused") == "true" {
				gotStopped.Store(true)
			}
			for _, tg := range strings.Split(r.FormValue("tags"), ",") {
				if strings.HasPrefix(tg, "mpiyuu-") {
					tempTag.Store(tg)
				}
			}
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			q := r.URL.Query()
			if inAddPhase.Load() && q.Get("tag") == "" && q.Get("hashes") == "" {
				fullScanDuringAdd.Store(true)
			}
			if q.Get("hashes") == wantHash && tempTag.Load().(string) == "" {
				_ = json.NewEncoder(w).Encode([]map[string]any{})
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"hash": "v2trunc000000000000000000000000000000000", "infohash_v1": wantHash,
					"name": "qbtest.mkv", "save_path": "/downloads", "tags": "辅种," + tempTag.Load().(string),
					"state": "stoppedUP", "progress": 1.0, "total_size": 1024, "completed": 1024,
				},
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

	qb5 := NewQBClient(DownloaderConfig{Name: "qb5", Type: "qbittorrent", URL: srv.URL, APIKey: "qb5-key"})
	if ver, err := qb5.Test(context.Background()); err != nil || ver != "v5.1.2" || !gotAuth.Load() {
		t.Fatalf("qb5 Test failed: ver=%q err=%v auth=%v", ver, err, gotAuth.Load())
	}

	// Verify BEP-52 SeedHash prefers infohash_v1
	items, err := qb5.ListTorrents(context.Background(), nil)
	if err != nil || len(items) != 1 || items[0].SeedHash() != wantHash {
		t.Fatalf("hybrid SeedHash failed: items=%+v err=%v", items, err)
	}

	inAddPhase.Store(true)
	h, dup, err := qb5.AddTorrent(context.Background(), torBytes, AddTorrentOptions{SavePath: "/downloads", Tags: []string{"辅种"}, Paused: true, ReuseSavePath: true})
	inAddPhase.Store(false)
	if err != nil || dup || h == "" || !gotStopped.Load() || !removedTempTag.Load() || !deletedGlobalTag.Load() {
		t.Fatalf("qb5 AddTorrent failed: h=%q dup=%v err=%v stopped=%v rm=%v del=%v", h, dup, err, gotStopped.Load(), removedTempTag.Load(), deletedGlobalTag.Load())
	}
	if fullScanDuringAdd.Load() {
		t.Fatalf("QBClient.AddTorrent triggered a full torrent scan instead of targeted ?tag= lookup!")
	}
	if err := qb5.StartTorrents(context.Background(), []string{wantHash}); err != nil {
		t.Fatalf("qb5 StartTorrents failed: %v", err)
	}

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
	corrupted := string([]byte("d8:announce10:http://a/1\xff\xfe4:infoe"))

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

func TestSiteFetchRelativePathAPIChannelAndEphemeralPasskey(t *testing.T) {
	torA, hashA := makeTestTorrent("ep_a.mkv")
	torB, hashB := makeTestTorrent("ep_b.mkv")
	torMT, hashMT := makeTestTorrent("mt_c.mkv")

	dlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/download.php" && r.URL.Query().Get("passkey") == "abcdef0123456789abcdef0123456789":
			if r.URL.Query().Get("id") == "101" {
				_, _ = w.Write(torA)
				return
			}
			if r.URL.Query().Get("id") == "102" {
				_, _ = w.Write(torB)
				return
			}
		case r.URL.Path == "/signed-mt":
			_, _ = w.Write(torMT)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer dlSrv.Close()

	var detailsHits, apiHits atomic.Int32
	dir := t.TempDir()
	hostSock := filepath.Join(dir, "host.sock")
	mux := http.NewServeMux()
	mux.HandleFunc("/host/v1/sites/fetch", func(w http.ResponseWriter, r *http.Request) {
		var req pluginsdk.SiteFetchRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		// Enforce Neo-Go strict rule: web calls MUST use relative paths (never bare-domain absolute URL!).
		if req.Target != pluginsdk.SiteFetchTargetAPI && strings.HasPrefix(req.URL, "http") {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(pluginsdk.APIResponse{Success: false, Message: "同域校验拦截"})
			return
		}
		if req.SiteID == 24 { // tjupt details page
			detailsHits.Add(1)
			_ = json.NewEncoder(w).Encode(pluginsdk.SiteFetchResponse{
				StatusCode: http.StatusOK,
				FinalURL:   dlSrv.URL + "/details.php",
				Body:       `<a href="` + dlSrv.URL + `/download.php?id=101">dl</a><a href="` + dlSrv.URL + `/download.php?id=101&passkey=abcdef0123456789abcdef0123456789">dl_pk</a>`,
			})
			return
		}
		if req.SiteID == 3 && req.Target == pluginsdk.SiteFetchTargetAPI { // M-Team API channel
			apiHits.Add(1)
			_ = json.NewEncoder(w).Encode(pluginsdk.SiteFetchResponse{
				StatusCode: http.StatusOK,
				Body:       `{"code":"0","data":"` + dlSrv.URL + `/signed-mt"}`,
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	hl, _ := net.Listen("unix", hostSock)
	hs := &http.Server{Handler: mux}
	go func() { _ = hs.Serve(hl) }()
	defer func() { _ = hs.Close(); _ = hl.Close() }()

	p := NewPlugin()
	p.host = pluginsdk.NewHostClient(hostSock, "tok")
	p.httpClient = dlSrv.Client()

	// 1) First tjupt torrent scrapes details.php via relative URL, learns www/dlSrv base & ephemeral passkey
	tjuSite := pluginsdk.SiteSummary{ID: 24, Name: "北洋园", Domain: "tjupt.org", Enabled: true, HasCookie: true}
	tjuIYUU := IYUUSite{ID: "5", Site: "tjupt", Nickname: "北洋园", BaseURL: "tjupt.org", DownloadPage: "download.php?id={}&passkey={passkey}", DetailsPage: "details.php?id={}"}
	res1, errMsg, _ := p.resolveCandidateTorrentURLs(context.Background(), tjuSite, nil, tjuIYUU, IYUUSeedCandidate{SID: "5", TorrentID: "101", InfoHash: hashA}, nil, "ep_a", false)
	if errMsg != "" || len(res1.URLs) == 0 || res1.NeedsCookie {
		t.Fatalf("tjupt #1 resolve failed: res=%+v err=%q", res1, errMsg)
	}
	raw1, derr, _, _ := p.fetchTorrentBinary(context.Background(), tjuSite, res1.URLs[0], res1.NeedsCookie)
	if derr != "" || len(raw1) == 0 {
		t.Fatalf("tjupt #1 download failed: err=%q", derr)
	}

	// 2) Second tjupt torrent MUST reuse ephemeral passkey without hitting details.php a second time!
	res2, errMsg, _ := p.resolveCandidateTorrentURLs(context.Background(), tjuSite, nil, tjuIYUU, IYUUSeedCandidate{SID: "5", TorrentID: "102", InfoHash: hashB}, nil, "ep_b", false)
	if errMsg != "" || !res2.UsedEphemeralPasskey || detailsHits.Load() != 1 {
		t.Fatalf("tjupt #2 expected ephemeral passkey reuse: res=%+v err=%q detailsHits=%d", res2, errMsg, detailsHits.Load())
	}
	raw2, derr, _, _ := p.fetchTorrentBinary(context.Background(), tjuSite, res2.URLs[0], res2.NeedsCookie)
	if derr != "" || len(raw2) == 0 {
		t.Fatalf("tjupt #2 download failed: err=%q", derr)
	}

	// 3) M-Team via Neo-Go v1.0.9 SiteFetch API channel (no SiteOverride APIKey needed!)
	mtSite := pluginsdk.SiteSummary{ID: 3, Name: "馒头", Domain: "m-team.cc", Enabled: true, Schema: "MTorrent", HasAPIKey: true}
	mtIYUU := IYUUSite{ID: "3", Site: "m-team", Nickname: "馒头", BaseURL: "api.m-team.cc", DownloadPage: "api/torrent/genDlToken"}
	resMT, errMsg, _ := p.resolveCandidateTorrentURLs(context.Background(), mtSite, nil, mtIYUU, IYUUSeedCandidate{SID: "3", TorrentID: "555", InfoHash: hashMT}, nil, "mt_c", false)
	if errMsg != "" || resMT.Mode != "host_api" || apiHits.Load() != 1 {
		t.Fatalf("m-team host_api failed: res=%+v err=%q apiHits=%d", resMT, errMsg, apiHits.Load())
	}
	rawMT, derr, _, _ := p.fetchTorrentBinary(context.Background(), mtSite, resMT.URLs[0], resMT.NeedsCookie)
	if derr != "" || len(rawMT) == 0 {
		t.Fatalf("m-team download failed: err=%q", derr)
	}
}

func TestEndToEndDryRunRealRunSiteTestAndConcurrentHealth(t *testing.T) {
	dir := t.TempDir()
	hostSock := filepath.Join(dir, "host.sock")
	pluginSock := filepath.Join(dir, "plugin.sock")
	token := "tok-iyuu-uds"

	srcTor, srcHash := makeTestTorrent("source.mkv")
	_ = srcTor
	tgtTor, tgtHash := makeTestTorrent("target_seed.mkv")
	failHash := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"

	// Mock PT site for passkey direct download + details page
	ptSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/download.php" && r.URL.Query().Get("id") == "9001" && r.URL.Query().Get("passkey") == "pk1234567890abcdef1234567890abcd" {
			_, _ = w.Write(tgtTor)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ptSrv.Close()

	// Mock IYUU server returning 1 valid candidate + 1 failing candidate
	iyuuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/reseed/sites/index":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"sites": []map[string]any{
					{"id": 1, "site": "demo", "nickname": "DemoPT", "base_url": "demo.test", "download_page": "download.php?id={}&passkey={passkey}", "details_page": "details.php?id={}"},
				}},
			})
		case "/reseed/sites/reportExisting":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"sid_sha1": "sid-sha1-ok"}})
		case "/reseed/index/index":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					srcHash: map[string]any{"torrent": []map[string]any{
						{"sid": 1, "torrent_id": 9001, "info_hash": tgtHash},
						{"sid": 1, "torrent_id": 9002, "info_hash": failHash},
					}},
				},
			})
		}
	}))
	defer iyuuSrv.Close()

	// Mock qBittorrent
	var addedCount atomic.Int32
	qbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/app/version":
			_, _ = w.Write([]byte("v5.1.2"))
		case "/api/v2/torrents/info":
			q := r.URL.Query()
			if q.Get("hashes") == tgtHash && addedCount.Load() == 0 {
				_ = json.NewEncoder(w).Encode([]map[string]any{})
				return
			}
			if q.Get("tag") != "" || q.Get("hashes") == tgtHash {
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"hash": tgtHash, "name": "target_seed.mkv", "save_path": "/downloads", "tags": "辅种," + q.Get("tag"), "state": "stoppedUP", "progress": 1.0, "total_size": 1024, "completed": 1024},
				})
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"hash": srcHash, "name": "source.mkv", "save_path": "/downloads", "tags": "已整理", "state": "stalledUP", "progress": 1.0, "total_size": 1024, "completed": 1024},
			})
		case "/api/v2/torrents/add":
			addedCount.Add(1)
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/removeTags", "/api/v2/torrents/deleteTags", "/api/v2/torrents/start", "/api/v2/torrents/recheck":
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer qbSrv.Close()

	// Mock Neo-Go host (verifies /host/v1/downloaders is NEVER called by /status!)
	var hostDownloaderCalls atomic.Int32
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
		_ = json.NewEncoder(w).Encode(map[string]any{"sites": []pluginsdk.SiteSummary{{ID: 1, Name: "DemoPT", Domain: "demo.test", Enabled: true, HasCookie: true}}})
	})
	hostMux.HandleFunc("/host/v1/sites/fetch", func(w http.ResponseWriter, r *http.Request) {
		var req pluginsdk.SiteFetchRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		_ = json.NewEncoder(w).Encode(pluginsdk.SiteFetchResponse{
			StatusCode: http.StatusOK,
			FinalURL:   ptSrv.URL + "/",
			Body:       "<html><body>ok</body></html>",
		})
	})
	hostMux.HandleFunc("/host/v1/metadata/options", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(pluginsdk.MetadataOptionsResponse{Downloaders: []string{"qb"}})
	})
	hostMux.HandleFunc("/host/v1/downloaders", func(w http.ResponseWriter, _ *http.Request) {
		hostDownloaderCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"downloaders": []pluginsdk.DownloaderSnapshot{}})
	})
	hl, _ := net.Listen("unix", hostSock)
	hs := &http.Server{Handler: hostMux}
	go func() { _ = hs.Serve(hl) }()
	defer func() { _ = hs.Close(); _ = hl.Close() }()

	plugin := NewPlugin()
	plugin.iyuuAPIBase = iyuuSrv.URL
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

	cli := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{DialContext: func(c context.Context, _, _ string) (net.Conn, error) {
			return net.Dial("unix", pluginSock)
		}},
	}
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

	// Init with secrets + override pointing to mock PT server
	resp := do(http.MethodPost, "/_internal/init", pluginsdk.InitRequest{
		PluginID:         "IYUUAutoSeed",
		StorageNamespace: "IYUUAutoSeed",
		Config: map[string]any{
			"enabled":    true,
			"skipverify": false,
			"auto_start": true,
			"token":      "IYUU-SECRET",
			"downloader_configs": []map[string]any{
				{"name": "qb", "type": "qbittorrent", "url": qbSrv.URL, "password": "pw-secret", "enabled": true},
			},
			"site_overrides": []map[string]any{
				{"domain": "demo.test", "url": ptSrv.URL, "passkey": "pk1234567890abcdef1234567890abcd", "url_join_https": true},
			},
		},
	})
	_ = resp.Body.Close()
	if _, leaked := savedCfg["token"]; leaked {
		t.Fatalf("IYUU token leaked into PluginConfig")
	}

	// Concurrent health probe loop to catch ANY deadlock immediately
	healthCtx, stopHealth := context.WithCancel(context.Background())
	healthErrCh := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(30 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-healthCtx.Done():
				return
			case <-ticker.C:
				req, _ := http.NewRequest(http.MethodGet, "http://plugin/_internal/health", nil)
				req.Header.Set(pluginsdk.HeaderPluginToken, token)
				r, err := cli.Do(req)
				if err != nil {
					select {
					case healthErrCh <- err:
					default:
					}
					return
				}
				_ = r.Body.Close()
			}
		}
	}()

	// 1) Test /_proxy/site/test (previously deadlocked!)
	resp = do(http.MethodPost, "/_proxy/site/test", map[string]any{"site_id": 1, "domain": "demo.test"})
	var stResp pluginsdk.APIResponse
	_ = json.NewDecoder(resp.Body).Decode(&stResp)
	_ = resp.Body.Close()
	if !stResp.Success {
		t.Fatalf("site/test failed: %+v", stResp)
	}

	// 2) Test Dry-Run (previously deadlocked on first candidate!)
	resp = do(http.MethodPost, "/_proxy/run", map[string]any{"dry_run": true, "sync": true})
	var dryResp struct {
		Success bool           `json:"success"`
		Data    RunHistoryItem `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&dryResp)
	_ = resp.Body.Close()
	if !dryResp.Success || dryResp.Data.Status != "completed" || !dryResp.Data.DryRun || dryResp.Data.Counts.Success != 2 {
		t.Fatalf("dry-run unexpected result: %+v", dryResp)
	}
	if addedCount.Load() != 0 {
		t.Fatalf("dry-run must NEVER add torrents to downloader, got %d", addedCount.Load())
	}
	if plugin.roundSeq != 0 {
		t.Fatalf("dry-run must NOT increment roundSeq, got %d", plugin.roundSeq)
	}

	// 3) Check /_proxy/status: dry_run must NOT count as fail, and /host/v1/downloaders MUST NOT be called!
	resp = do(http.MethodGet, "/_proxy/status", nil)
	var statusResp struct {
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&statusResp)
	_ = resp.Body.Close()
	recSum, _ := statusResp.Data["recent_summary"].(map[string]any)
	if recSum["fail"].(float64) != 0 || recSum["dry_run"].(float64) != 2 {
		t.Fatalf("dry_run miscounted in recent_summary: %+v", recSum)
	}
	if hostDownloaderCalls.Load() != 0 {
		t.Fatalf("/status must NOT call /host/v1/downloaders, got %d calls", hostDownloaderCalls.Load())
	}

	// 4) Test Real Run (1 success + 1 failure — BOTH previously deadlocked!)
	resp = do(http.MethodPost, "/_proxy/run", map[string]any{"dry_run": false, "sync": true})
	var realResp struct {
		Success bool           `json:"success"`
		Data    RunHistoryItem `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&realResp)
	_ = resp.Body.Close()
	if !realResp.Success || realResp.Data.Status != "completed" || realResp.Data.Counts.Success != 1 || realResp.Data.Counts.Fail != 1 {
		t.Fatalf("real run unexpected result: %+v", realResp)
	}
	if addedCount.Load() != 1 {
		t.Fatalf("expected 1 added torrent, got %d", addedCount.Load())
	}

	// 5) Test OnCron returns promptly (async, never blocks!)
	cronStart := time.Now()
	resp = do(http.MethodPost, "/_internal/cron/IYUUAutoSeed", nil)
	_ = resp.Body.Close()
	if time.Since(cronStart) > 2*time.Second {
		t.Fatalf("OnCron blocked instead of returning asynchronously")
	}

	// Wait briefly for async cron run to finish before stopping
	for i := 0; i < 40 && plugin.running.Load(); i++ {
		time.Sleep(25 * time.Millisecond)
	}

	stopHealth()
	select {
	case err := <-healthErrCh:
		t.Fatalf("concurrent /_internal/health failed (possible deadlock!): %v", err)
	default:
	}

	// Secret masking & circuit breaker check
	resp = do(http.MethodPut, "/_proxy/config", map[string]any{
		"token": SecretKeepSentinel,
		"downloader_configs": []map[string]any{
			{"name": "qb", "type": "qbittorrent", "url": qbSrv.URL, "password": SecretKeepSentinel, "enabled": true},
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
		plugin.mu.Lock()
		plugin.roundSeq = r
		plugin.siteDown["bad.test"] = "credential"
		plugin.mu.Unlock()
		it := RunHistoryItem{}
		plugin.escalateSiteFailures(&it)
	}
	plugin.mu.RLock()
	held := plugin.siteHeldLocked("bad.test")
	plugin.mu.RUnlock()
	if !held {
		t.Fatalf("expected bad.test to be held after %d rounds", SiteHoldAfterRnds)
	}
	resp = do(http.MethodPost, "/_proxy/site/unhold", map[string]any{"domain": "bad.test"})
	_ = resp.Body.Close()
	plugin.mu.RLock()
	heldAfter := plugin.siteHeldLocked("bad.test")
	plugin.mu.RUnlock()
	if heldAfter {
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

func TestEvaluateSiteProbeResponseAndLoginDetection(t *testing.T) {
	cases := []struct {
		name       string
		resp       *pluginsdk.SiteFetchResponse
		wantOK     bool
		wantHealth string
	}{
		{
			name: "logged_in_nexusphp",
			resp: &pluginsdk.SiteFetchResponse{
				StatusCode: 200,
				FinalURL:   "https://www.tjupt.org/v2/",
				Body:       `<html><body><a href="logout.php">Logout</a><a href="usercp.php">CP</a></body></html>`,
			},
			wantOK:     true,
			wantHealth: "ok",
		},
		{
			name: "login_php_redirect_200",
			resp: &pluginsdk.SiteFetchResponse{
				StatusCode: 200,
				FinalURL:   "https://www.skyey2.com/login.php",
				Body:       `<html><body><form action="takelogin.php"><input type="password" name="password"></form></body></html>`,
			},
			wantOK:     false,
			wantHealth: "credential",
		},
		{
			name: "inline_login_form_without_redirect",
			resp: &pluginsdk.SiteFetchResponse{
				StatusCode: 200,
				FinalURL:   "https://example.org/",
				Body:       `<html><body><form method="post" action="takelogin.php"><input type="password" name="password"></form></body></html>`,
			},
			wantOK:     false,
			wantHealth: "credential",
		},
		{
			name: "cloudflare_challenge",
			resp: &pluginsdk.SiteFetchResponse{
				StatusCode: 200,
				FinalURL:   "https://example.org/",
				Body:       `<html><title>Just a moment...</title>cf-browser-verification</html>`,
			},
			wantOK:     false,
			wantHealth: "down",
		},
		{
			name: "http_403",
			resp: &pluginsdk.SiteFetchResponse{
				StatusCode: 403,
				FinalURL:   "https://example.org/",
				Body:       `Forbidden`,
			},
			wantOK:     false,
			wantHealth: "credential",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, health, _, note := evaluateSiteProbeResponse(tc.resp)
			if ok != tc.wantOK || health != tc.wantHealth {
				t.Fatalf("got ok=%v health=%q note=%q, want ok=%v health=%q", ok, health, note, tc.wantOK, tc.wantHealth)
			}
		})
	}
}

func TestDryRunDeduplicatesSameTargetAcrossMultipleSources(t *testing.T) {
	const (
		src1 = "1111111111111111111111111111111111111111"
		src2 = "2222222222222222222222222222222222222222"
		tgt  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	iyuuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/reseed/sites/index":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"sites": []map[string]any{
						{"id": 52, "site": "skyeysnow", "nickname": "天雪", "base_url": "skyey2.com", "download_page": "download.php?id={}&passkey={passkey}", "details_page": "forum.php?mod=viewthread&tid={}", "is_https": 2},
					},
				},
			})
		case "/reseed/sites/reportExisting":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"sid_sha1": "s"}})
		case "/reseed/index/index":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					src1: map[string]any{"torrent": []map[string]any{{"sid": 52, "torrent_id": 2575, "info_hash": tgt}}},
					src2: map[string]any{"torrent": []map[string]any{{"sid": 52, "torrent_id": 2575, "info_hash": tgt}}},
				},
			})
		}
	}))
	defer iyuuSrv.Close()

	qbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"hash": src1, "name": "SameShow", "save_path": "/data", "state": "uploading", "progress": 1.0, "size": 1024},
				{"hash": src2, "name": "SameShow", "save_path": "/data", "state": "uploading", "progress": 1.0, "size": 1024},
			})
		}
	}))
	defer qbSrv.Close()

	plugin := NewPlugin()
	plugin.iyuuAPIBase = iyuuSrv.URL
	plugin.cfg.Enabled = true
	plugin.secrets.Token = "TOK"
	plugin.secrets.Downloaders = []DownloaderConfig{{Name: "qb", Type: "qbittorrent", URL: qbSrv.URL, Enabled: true}}
	plugin.secrets.SiteOverrides = []SiteOverride{{Domain: "skyey2.com", Passkey: "pk1234567890abcdef1234567890abcd"}}

	res := plugin.runAutoSeed(context.Background(), runOptions{Trigger: "manual", DryRun: true})
	if res.Status != "completed" {
		t.Fatalf("expected completed, got %+v", res)
	}
	if res.Counts.Total != 2 || res.Counts.Success != 1 || res.Counts.Exist != 1 || res.Counts.RealTotal != 1 {
		t.Fatalf("expected deduplicated dry-run (total=2, realtotal=1, success=1, exist=1), got %+v", res.Counts)
	}
	if len(plugin.records) != 1 {
		t.Fatalf("expected exactly 1 dry_run record, got %d", len(plugin.records))
	}
}
