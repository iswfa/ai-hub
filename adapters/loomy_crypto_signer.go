package adapters

// 签名与 RSA 加密 —— 照抄 loomy2api/signer.py 与 crypto.py。
// 只用于调**账号服务**（登录 / userinfo / logout）；调模型网关不需要签名。

import (
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"
)

// ---- signer.py ----

// loomyEscape 按 RFC3986 转义；服务端还会额外转义 !'()* 这几个字符。
func loomyEscape(v string) string {
	out := url.QueryEscape(v)
	out = strings.ReplaceAll(out, "+", "%20")
	for _, p := range [][2]string{{"!", "%21"}, {"'", "%27"}, {"(", "%28"}, {")", "%29"}, {"*", "%2A"}} {
		out = strings.ReplaceAll(out, p[0], p[1])
	}
	return out
}

func loomyContentMD5(body string) string {
	if body == "" {
		return ""
	}
	sum := md5.Sum([]byte(body))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func loomyEscapedPath(path string) string {
	p := path
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if len(p) > 1 && strings.HasSuffix(p, "/") {
		p = p[:len(p)-1]
	}
	segs := strings.Split(p, "/")
	for i, s := range segs {
		if s != "" {
			segs[i] = loomyEscape(s)
		}
	}
	return strings.Join(segs, "/")
}

func loomyEscapedQuery(params map[string]string) string {
	if len(params) == 0 {
		return ""
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, loomyEscape(k)+"="+loomyEscape(params[k]))
	}
	return strings.Join(parts, "&")
}

// loomyCanonicalized 取 x-* 头，返回 (signedHeaders, canonicalized)。
func loomyCanonicalized(headers map[string]string) (string, string) {
	picked := map[string]string{}
	for k, v := range headers {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-") {
			picked[lk] = strings.TrimSpace(v)
		}
	}
	if len(picked) == 0 {
		return "", ""
	}
	keys := make([]string, 0, len(picked))
	for k := range picked {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k + ":" + picked[k] + "\n")
	}
	return strings.Join(keys, ";"), strings.TrimSuffix(b.String(), "\n")
}

// loomyStringToSign 是 9 行拼接（最后两行即使为空也必须保留，不能省）。
func loomyStringToSign(method, path string, query map[string]string, body, contentType, date, nonce string, custom map[string]string) string {
	signed, canonical := loomyCanonicalized(custom)
	return strings.Join([]string{
		strings.ToUpper(method),
		loomyEscapedPath(path),
		loomyEscapedQuery(query),
		loomyContentMD5(body),
		contentType,
		date,
		nonce,
		signed,
		canonical,
	}, "\n")
}

// loomyBuildHeaders 生成账号服务一次请求的完整头（含 HMAC-SHA1 签名）。
func loomyBuildHeaders(keyID, keySecret, method, path, body string) map[string]string {
	date := time.Now().UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT")
	nonce := newUUID()
	sts := loomyStringToSign(method, path, nil, body, "application/json", date, nonce, nil)

	mac := hmac.New(sha1.New, []byte(keySecret))
	mac.Write([]byte(sts))
	signature := base64.StdEncoding.EncodeToString(mac.Sum(nil))

	h := map[string]string{
		"Authorization": "account " + keyID + ":" + signature,
		"Date":          date,
		"Nonce":         nonce,
		"Content-Type":  "application/json",
	}
	if md5b := loomyContentMD5(body); md5b != "" {
		h["Content-MD5"] = md5b
	}
	return h
}

// newUUID 生成 v4 UUID（不引第三方包）。
func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	const hexc = "0123456789abcdef"
	out := make([]byte, 36)
	p := 0
	for i, v := range b {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			out[p] = '-'
			p++
		}
		out[p] = hexc[v>>4]
		out[p+1] = hexc[v&0x0f]
		p += 2
	}
	return string(out)
}

// readRand 是 crypto/rand.Read 的别名（账号模块共用）。
func readRand(b []byte) (int, error) { return rand.Read(b) }

// ---- crypto.py：RSA/PKCS#1 v1.5 加密密码 ----

// loomyRSAEncrypt 用服务端下发的 DER 公钥（SubjectPublicKeyInfo，base64）加密明文。
// Python 用 pow() 手搓，Go 直接调标准库，等价。
func loomyRSAEncrypt(pubkeyDERB64, plaintext string) (string, error) {
	for len(pubkeyDERB64)%4 != 0 { // 客户端给的 base64 常缺 padding
		pubkeyDERB64 += "="
	}
	der, err := base64.StdEncoding.DecodeString(pubkeyDERB64)
	if err != nil {
		return "", fmt.Errorf("公钥 base64 解码失败：%w", err)
	}
	pub, err := parseRSAPublicKey(der)
	if err != nil {
		return "", err
	}
	enc, err := rsa.EncryptPKCS1v15(rand.Reader, pub, []byte(plaintext))
	if err != nil {
		return "", fmt.Errorf("RSA 加密失败：%w", err)
	}
	return base64.StdEncoding.EncodeToString(enc), nil
}

// parseRSAPublicKey 兼容 PKIX DER、PEM 包装、PKCS1 三种形态。
func parseRSAPublicKey(der []byte) (*rsa.PublicKey, error) {
	if k, err := x509.ParsePKIXPublicKey(der); err == nil {
		if pub, ok := k.(*rsa.PublicKey); ok {
			return pub, nil
		}
		return nil, fmt.Errorf("公钥不是 RSA")
	}
	if blk, _ := pem.Decode(der); blk != nil {
		if k, err := x509.ParsePKIXPublicKey(blk.Bytes); err == nil {
			if pub, ok := k.(*rsa.PublicKey); ok {
				return pub, nil
			}
		}
		if pub, err := x509.ParsePKCS1PublicKey(blk.Bytes); err == nil {
			return pub, nil
		}
	}
	if pub, err := x509.ParsePKCS1PublicKey(der); err == nil {
		return pub, nil
	}
	return nil, fmt.Errorf("无法解析 RSA 公钥")
}
