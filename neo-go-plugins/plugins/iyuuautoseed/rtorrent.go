package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// RTorrentClient provides minimal XML-RPC support for rTorrent.
type RTorrentClient struct {
	cfg    DownloaderConfig
	client *http.Client
}

func NewRTorrentClient(cfg DownloaderConfig) *RTorrentClient {
	return &RTorrentClient{
		cfg:    cfg,
		client: newDownloaderHTTPClient(cfg.InsecureTLS, 25*time.Second, nil),
	}
}

func (r *RTorrentClient) Type() string { return "rtorrent" }

func (r *RTorrentClient) xmlRPC(ctx context.Context, body string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.cfg.URL, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "text/xml")
	if r.cfg.Username != "" || r.cfg.Password != "" {
		req.SetBasicAuth(r.cfg.Username, r.cfg.Password)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("rTorrent XML-RPC 连接失败: %w", err)
	}
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	_ = resp.Body.Close()
	if rerr != nil {
		return nil, rerr
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("rTorrent XML-RPC HTTP %d", resp.StatusCode)
	}
	if bytes.Contains(raw, []byte("<fault>")) {
		return nil, fmt.Errorf("rTorrent XML-RPC 返回错误: %s", RedactReason(string(raw)))
	}
	return raw, nil
}

func xmlEsc(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

func (r *RTorrentClient) Test(ctx context.Context) (string, error) {
	body := `<?xml version="1.0"?><methodCall><methodName>system.client_version</methodName><params/></methodCall>`
	raw, err := r.xmlRPC(ctx, body)
	if err != nil {
		return "", err
	}
	var res struct {
		Value string `xml:"params>param>value>string"`
	}
	_ = xml.Unmarshal(raw, &res)
	if res.Value == "" {
		return "rtorrent", nil
	}
	return res.Value, nil
}

func (r *RTorrentClient) ListTorrents(ctx context.Context, hashes []string) ([]TorrentItem, error) {
	body := `<?xml version="1.0"?><methodCall><methodName>d.multicall2</methodName><params>` +
		`<param><value><string></string></value></param>` +
		`<param><value><string>main</string></value></param>` +
		`<param><value><string>d.hash=</string></value></param>` +
		`<param><value><string>d.name=</string></value></param>` +
		`<param><value><string>d.directory=</string></value></param>` +
		`<param><value><string>d.size_bytes=</string></value></param>` +
		`<param><value><string>d.complete=</string></value></param>` +
		`<param><value><string>d.state=</string></value></param>` +
		`<param><value><string>d.custom1=</string></value></param>` +
		`</params></methodCall>`
	raw, err := r.xmlRPC(ctx, body)
	if err != nil {
		return nil, err
	}
	filter := make(map[string]struct{}, len(hashes))
	for _, h := range hashes {
		filter[strings.ToLower(strings.TrimSpace(h))] = struct{}{}
	}
	var resp struct {
		Rows []struct {
			Values []struct {
				Str string `xml:"string"`
				I8  int64  `xml:"i8"`
				I4  int64  `xml:"i4"`
			} `xml:"array>data>value"`
		} `xml:"params>param>value>array>data>value"`
	}
	if err := xml.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("解析 rTorrent XML-RPC 列表失败: %w", err)
	}
	out := make([]TorrentItem, 0, len(resp.Rows))
	for _, row := range resp.Rows {
		if len(row.Values) < 7 {
			continue
		}
		h := strings.ToLower(row.Values[0].Str)
		if len(filter) > 0 {
			if _, ok := filter[h]; !ok {
				continue
			}
		}
		size := row.Values[3].I8
		if size == 0 {
			size = row.Values[3].I4
		}
		complete := row.Values[4].I8 == 1 || row.Values[4].I4 == 1
		active := row.Values[5].I8 == 1 || row.Values[5].I4 == 1
		var tags []string
		for _, t := range strings.Split(row.Values[6].Str, ",") {
			if s := strings.TrimSpace(t); s != "" {
				tags = append(tags, s)
			}
		}
		state := "stopped"
		prog := 0.0
		if complete {
			prog = 100
			if active {
				state = "seeding"
			}
		} else if active {
			state = "active"
		}
		out = append(out, TorrentItem{
			Hash:        h,
			Name:        row.Values[1].Str,
			SavePath:    row.Values[2].Str,
			Tags:        tags,
			Size:        size,
			State:       state,
			Progress:    prog,
			CanSeed:     complete && !active,
			IsSeeding:   complete,
			CompletedOK: complete,
		})
	}
	return out, nil
}

func (r *RTorrentClient) AddTorrent(ctx context.Context, torrentBytes []byte, opts AddTorrentOptions) (string, bool, error) {
	method := "load.raw"
	if !opts.Paused {
		method = "load.raw_start"
	}
	var cmds strings.Builder
	if opts.SavePath != "" {
		fmt.Fprintf(&cmds, `<param><value><string>d.directory.set="%s"</string></value></param>`, xmlEsc(opts.SavePath))
	}
	if len(opts.Tags) > 0 {
		fmt.Fprintf(&cmds, `<param><value><string>d.custom1.set="%s"</string></value></param>`, xmlEsc(strings.Join(opts.Tags, ",")))
	}
	body := fmt.Sprintf(`<?xml version="1.0"?><methodCall><methodName>%s</methodName><params>`+
		`<param><value><string></string></value></param>`+
		`<param><value><base64>%s</base64></value></param>%s</params></methodCall>`,
		method, base64.StdEncoding.EncodeToString(torrentBytes), cmds.String())
	if _, err := r.xmlRPC(ctx, body); err != nil {
		return "", false, err
	}
	h, _ := TorrentInfoHash(torrentBytes)
	return h, false, nil
}

func (r *RTorrentClient) StartTorrents(ctx context.Context, hashes []string) error {
	for _, h := range hashes {
		body := fmt.Sprintf(`<?xml version="1.0"?><methodCall><methodName>d.start</methodName><params><param><value><string>%s</string></value></param></params></methodCall>`, xmlEsc(strings.ToUpper(h)))
		if _, err := r.xmlRPC(ctx, body); err != nil {
			return err
		}
	}
	return nil
}

func (r *RTorrentClient) RecheckTorrents(ctx context.Context, hashes []string) error {
	for _, h := range hashes {
		body := fmt.Sprintf(`<?xml version="1.0"?><methodCall><methodName>d.check_hash</methodName><params><param><value><string>%s</string></value></param></params></methodCall>`, xmlEsc(strings.ToUpper(h)))
		if _, err := r.xmlRPC(ctx, body); err != nil {
			return err
		}
	}
	return nil
}
