package main

import (
	"bytes"
	"crypto/aes"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	cloud189AccountType  = "02"
	cloud189AppID        = "9317140619"
	cloud189ClientType   = "10020"
	cloud189QRClientType = "1"
	cloud189Version      = "7.2.4.0"
	cloud189PC           = "TELEPC"
	cloud189ChannelID    = "web_cloud.189.cn"
	cloud189ReturnURL    = "https://m.cloud.189.cn/zhuanti/2020/loginErrorPc/index.html"

	defaultCloud189WebURL    = "https://cloud.189.cn"
	defaultCloud189AuthURL   = "https://open.e.189.cn"
	defaultCloud189APIURL    = "https://api.cloud.189.cn"
	defaultCloud189UploadURL = "https://upload.cloud.189.cn"
)

var urlPathRe = regexp.MustCompile(`://[^/]+((/[^/\s?#]+)*)`)

func newRequestID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func randomInt(maxVal int64) int64 {
	if maxVal <= 0 {
		return 0
	}
	n, err := rand.Int(rand.Reader, big.NewInt(maxVal))
	if err != nil {
		return time.Now().UnixNano() % maxVal
	}
	return n.Int64()
}

func clientSuffix() map[string]string {
	return map[string]string{
		"clientType": cloud189PC,
		"version":    cloud189Version,
		"channelId":  cloud189ChannelID,
		"rand":       fmt.Sprintf("%d_%d", randomInt(1e5), randomInt(1e10)),
	}
}

func signatureOfHmac(sessionSecret, sessionKey, operate, fullURL, dateOfGMT, param string) string {
	urlPath := ""
	if m := urlPathRe.FindStringSubmatch(fullURL); len(m) >= 2 {
		urlPath = m[1]
	}
	mac := hmac.New(sha1.New, []byte(sessionSecret))
	data := fmt.Sprintf("SessionKey=%s&Operate=%s&RequestURI=%s&Date=%s", sessionKey, operate, urlPath, dateOfGMT)
	if param != "" {
		data += "&params=" + param
	}
	mac.Write([]byte(data))
	return strings.ToUpper(hex.EncodeToString(mac.Sum(nil)))
}

func aesECBEncrypt(data, key string) (string, error) {
	block, err := aes.NewCipher([]byte(key))
	if err != nil {
		return "", err
	}
	bs := block.BlockSize()
	pad := bs - len(data)%bs
	padded := append([]byte(data), bytes.Repeat([]byte{byte(pad)}, pad)...)
	out := make([]byte, len(padded))
	for i := 0; i < len(padded); i += bs {
		block.Encrypt(out[i:i+bs], padded[i:i+bs])
	}
	return strings.ToUpper(hex.EncodeToString(out)), nil
}

func getHTTPDateStr() string {
	return time.Now().UTC().Format(http.TimeFormat)
}

func format189Date(t time.Time) string {
	return t.Format("2006-01-0215:04:05.000")
}

type encryptedParams map[string]string

func (p encryptedParams) Encode() string {
	if len(p) == 0 {
		return ""
	}
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(p[k])
	}
	return b.String()
}

func parse189UploadHeader(raw string) map[string]string {
	out := make(map[string]string)
	for _, part := range strings.Split(raw, "&") {
		if k, v, ok := strings.Cut(part, "="); ok {
			out[k] = v
		}
	}
	return out
}

func cloud189PartSize(fileSize int64) int64 {
	const mb = 1024 * 1024
	const gb = 1024 * mb
	switch {
	case fileSize > 40*gb:
		return 50 * mb
	case fileSize > 20*gb:
		return 20 * mb
	default:
		return 10 * mb
	}
}

func md5HexUpper(s string) string {
	sum := md5.Sum([]byte(s))
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

func parse189Time(raw string) int64 {
	s := strings.TrimSpace(strings.Trim(raw, `"`))
	if s == "" {
		return 0
	}
	s = strings.ReplaceAll(s, "\u202f", " ")
	s = strings.ReplaceAll(s, "\u00a0", " ")
	cnLoc := time.FixedZone("CST", 8*3600)
	for _, cand := range []string{s, s + " +08"} {
		for _, layout := range []string{
			"2006-01-02 15:04:05 -07",
			"Jan 2, 2006 3:04:05 PM -07",
			"Jan 2, 2006, 3:04:05 PM -07",
			time.RFC3339,
		} {
			if t, err := time.ParseInLocation(layout, cand, cnLoc); err == nil {
				return t.Unix()
			}
		}
	}
	return 0
}

func addQueryParams(rawURL string, params map[string]string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	q := u.Query()
	for k, v := range params {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}
