package main

import (
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

var (
	secretQueryRe = regexp.MustCompile(`(?i)((?:passkey|torrent_pass|authkey|downhash|sign|credential|rsskey|uid|token|apikey|api_key|auth|key)=)[^&\s"'<>]*`)
	longHexRe     = regexp.MustCompile(`[0-9a-fA-F]{32,40}`)
	hostPrefixRe  = regexp.MustCompile(`(?i)^(?:https?:)?//[^/]+`)
	htmlTagRe     = regexp.MustCompile(`<[^>]+>`)
	htmlScriptRe  = regexp.MustCompile(`(?is)<(?:script|style).*?</(?:script|style)>|<!--.*?-->`)
	spaceRe       = regexp.MustCompile(`\s+`)
	cfChalRe      = regexp.MustCompile(`(?i)Just a moment\.\.\.|_cf_chl_opt|cf-browser-verification|cf_chl_`)
	jsonMsgRe     = regexp.MustCompile(`(?i)"(?:message|msg|error)"\s*:\s*"([^"]{1,200})"`)
	statusCNRe    = regexp.MustCompile(`(?:状态码[：:]\s*|HTTP\s*)(\d{3})`)
	utf8ReplBytes = []byte{0xEF, 0xBF, 0xBD}
)

// MaybeDecompress attempts up to two layers of gzip/bzip2 decompression.
func MaybeDecompress(raw []byte) []byte {
	cur := raw
	for i := 0; i < 2; i++ {
		if len(cur) < 3 {
			break
		}
		switch {
		case cur[0] == 0x1f && cur[1] == 0x8b:
			gr, err := gzip.NewReader(bytes.NewReader(cur))
			if err != nil {
				return cur
			}
			out, err := io.ReadAll(io.LimitReader(gr, 32<<20))
			_ = gr.Close()
			if err != nil {
				return cur
			}
			cur = out
		case cur[0] == 'B' && cur[1] == 'Z' && cur[2] == 'h':
			br := bzip2.NewReader(bytes.NewReader(cur))
			out, err := io.ReadAll(io.LimitReader(br, 32<<20))
			if err != nil {
				return cur
			}
			cur = out
		default:
			return cur
		}
	}
	return cur
}

// LooksLikeErrorPage reports whether raw bytes appear to be HTML, XML, JSON, or empty.
func LooksLikeErrorPage(raw []byte) bool {
	data := MaybeDecompress(raw)
	if len(data) == 0 {
		return true
	}
	limit := len(data)
	if limit > 4096 {
		limit = 4096
	}
	head := strings.ToLower(strings.TrimSpace(string(data[:limit])))
	return strings.HasPrefix(head, "<!doctype") ||
		strings.HasPrefix(head, "<html") ||
		strings.HasPrefix(head, "<?xml") ||
		strings.HasPrefix(head, "{") ||
		strings.HasPrefix(head, "[")
}

// HasUTF8Replacement reports whether the slice contains the Unicode replacement character bytes.
func HasUTF8Replacement(raw []byte) bool {
	return bytes.Contains(raw, utf8ReplBytes)
}

// TorrentInfoHash validates a bencoded .torrent payload and computes its SHA-1 info_hash hex string.
func TorrentInfoHash(raw []byte) (string, error) {
	data := MaybeDecompress(raw)
	if len(data) == 0 {
		return "", errors.New("未下载到种子数据")
	}
	if data[0] != 'd' {
		return "", errors.New("种子数据有误（非 bencode 字典）")
	}
	pos := 1
	for pos < len(data) {
		if data[pos] == 'e' {
			return "", errors.New("种子缺少 info 字典")
		}
		colon := bytes.IndexByte(data[pos:], ':')
		if colon <= 0 {
			return "", errors.New("种子 bencode 键格式无效")
		}
		keyLen, err := strconv.Atoi(string(data[pos : pos+colon]))
		if err != nil || keyLen < 0 {
			return "", errors.New("种子 bencode 键长度无效")
		}
		keyStart := pos + colon + 1
		keyEnd := keyStart + keyLen
		if keyEnd > len(data) {
			return "", errors.New("种子 bencode 键越界")
		}
		key := data[keyStart:keyEnd]
		valStart := keyEnd
		valEnd, err := bencodeEnd(data, valStart)
		if err != nil {
			return "", err
		}
		if bytes.Equal(key, []byte("info")) {
			sum := sha1.Sum(data[valStart:valEnd])
			return hex.EncodeToString(sum[:]), nil
		}
		pos = valEnd
	}
	return "", errors.New("种子 bencode 结构不完整")
}

func bencodeEnd(data []byte, pos int) (int, error) {
	if pos >= len(data) {
		return 0, errors.New("bencode 提前结束")
	}
	switch data[pos] {
	case 'i':
		end := bytes.IndexByte(data[pos:], 'e')
		if end <= 1 {
			return 0, errors.New("bencode 整数无效")
		}
		return pos + end + 1, nil
	case 'l', 'd':
		depth := 0
		i := pos
		for i < len(data) {
			c := data[i]
			switch {
			case c == 'l' || c == 'd':
				depth++
				i++
			case c == 'e':
				depth--
				i++
				if depth == 0 {
					return i, nil
				}
			case c == 'i':
				end := bytes.IndexByte(data[i:], 'e')
				if end <= 1 {
					return 0, errors.New("bencode 嵌套整数无效")
				}
				i += end + 1
			case c >= '0' && c <= '9':
				colon := bytes.IndexByte(data[i:], ':')
				if colon <= 0 {
					return 0, errors.New("bencode 嵌套字符串无效")
				}
				n, err := strconv.Atoi(string(data[i : i+colon]))
				if err != nil || n < 0 {
					return 0, errors.New("bencode 字符串长度无效")
				}
				i = i + colon + 1 + n
				if i > len(data) {
					return 0, errors.New("bencode 字符串越界")
				}
			default:
				return 0, fmt.Errorf("bencode 非法字符: %q", c)
			}
		}
		return 0, errors.New("bencode 容器未闭合")
	default:
		if data[pos] >= '0' && data[pos] <= '9' {
			colon := bytes.IndexByte(data[pos:], ':')
			if colon <= 0 {
				return 0, errors.New("bencode 字符串无效")
			}
			n, err := strconv.Atoi(string(data[pos : pos+colon]))
			if err != nil || n < 0 {
				return 0, errors.New("bencode 字符串长度无效")
			}
			end := pos + colon + 1 + n
			if end > len(data) {
				return 0, errors.New("bencode 字符串越界")
			}
			return end, nil
		}
		return 0, fmt.Errorf("bencode 非法起始字节: %q", data[pos])
	}
}

// SanitizeProbeReason extracts a short readable diagnostic excerpt without leaking secrets.
func SanitizeProbeReason(text string) string {
	if cfChalRe.MatchString(text) {
		return "Cloudflare 人机校验拦截"
	}
	if m := jsonMsgRe.FindStringSubmatch(text); len(m) > 1 {
		return RedactReason(m[1])
	}
	cleaned := htmlScriptRe.ReplaceAllString(text, " ")
	cleaned = htmlTagRe.ReplaceAllString(cleaned, " ")
	cleaned = spaceRe.ReplaceAllString(strings.TrimSpace(cleaned), " ")
	return RedactReason(cleaned)
}

// RedactReason masks sensitive query values and 32-40 hex hashes, truncating to 120 runes.
func RedactReason(text string) string {
	out := secretQueryRe.ReplaceAllString(text, "${1}<redacted>")
	out = longHexRe.ReplaceAllString(out, "<redacted>")
	runes := []rune(out)
	if len(runes) > 120 {
		return string(runes[:120])
	}
	return out
}

// MaskURL strips host and masks credential query parameters for diagnostic display.
func MaskURL(raw string) string {
	out := secretQueryRe.ReplaceAllString(strings.TrimSpace(raw), "${1}<masked>")
	out = hostPrefixRe.ReplaceAllString(out, "")
	if len(out) > 180 {
		return out[:180]
	}
	return out
}

// ExtractHTTPStatus extracts an HTTP status code from a failure message string.
func ExtractHTTPStatus(msg string) int {
	m := statusCNRe.FindStringSubmatch(msg)
	if len(m) > 1 {
		if n, err := strconv.Atoi(m[1]); err == nil {
			return n
		}
	}
	return 0
}
