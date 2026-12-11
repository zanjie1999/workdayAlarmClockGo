/*
 * QQ音乐 收藏（加入"我喜欢"）
 * 网页端写接口只接受 u6.y.qq.com/cgi-bin/musics.fcg 的加密请求：
 *   请求体用 AES-GCM 加密后 base64，URL 上带 sign 和 encoding=ag-1
 *   sign = sha1(明文) 取十六进制，头尾各取 8 位、中间 20 字节异或扰码后 base64
 *   g_tk = hash33(cookie 里的 qqmusic_key)，算错会被当成未登录
 *   响应体是用固定密钥循环异或的 JSON
 * zyyme 20261211
 */

package nemusic

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"workdayAlarmClock/conf"
)

const (
	// 网页端最新的加密接口
	qqWriteAPI = "https://u6.y.qq.com/cgi-bin/musics.fcg"
	// 单曲详情，用来把 songmid 换成数字 songId
	qqSongDetailAPI = "https://c.y.qq.com/v8/fcg-bin/fcg_play_single_song.fcg"
)

// 加密用的固定密钥，解密响应用循环异或
var (
	qqAGRequestKey  = []byte{0xbd, 0x30, 0x5f, 0x10, 0xd0, 0xff, 0x74, 0xb6, 0xef, 0x54, 0xda, 0xb8, 0x35, 0xb5, 0xe1, 0xcf}
	qqAGResponseKey = []byte{0x7a, 0x3f, 0x8c, 0x1d, 0x5e, 0x9b, 0x2f, 0x0a, 0x6c, 0x4d, 0x7e, 0x8b, 0x1f, 0x3a, 0x5c, 0x9d, 0x0e, 0x2b, 0x6f, 0x4a, 0x81}
	// sign 中间段的异或扰码
	qqSignScramble = []int{89, 39, 179, 150, 218, 82, 58, 252, 177, 52, 186, 123, 120, 64, 242, 133, 143, 161, 121, 179}
	// sign 头尾从 sha1 十六进制里取的位号，成对出现就是按字节取
	qqSignPart1 = []int{6, 7, 2, 3, 12, 13, 34, 35}
	qqSignPart2 = []int{32, 33, 24, 25, 16, 17, 10, 11}
)

// qqSign 计算 sign，返回形如 zzc5db90a65yp6... 的小写串
func qqSign(payload string) string {
	sum := sha1.Sum([]byte(payload))
	h := strings.ToUpper(hex.EncodeToString(sum[:]))
	var sb strings.Builder
	sb.WriteString("zzc")
	for _, i := range qqSignPart1 {
		sb.WriteByte(h[i])
	}
	part3 := make([]byte, 20)
	for i, v := range qqSignScramble {
		b, _ := hex.DecodeString(h[i*2 : i*2+2])
		part3[i] = byte(v) ^ b[0]
	}
	// 网页端会把 base64 里的 \ / + = 去掉，这里保持一致
	b64 := base64.StdEncoding.EncodeToString(part3)
	b64 = strings.NewReplacer("\\", "", "/", "", "+", "", "=", "").Replace(b64)
	sb.WriteString(b64)
	for _, i := range qqSignPart2 {
		sb.WriteByte(h[i])
	}
	return strings.ToLower(sb.String())
}

// qqEncrypt 请求体加密：AES-GCM，随机 nonce 拼在密文前面一起 base64
func qqEncrypt(plain string) (string, error) {
	block, err := aes.NewCipher(qqAGRequestKey)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, 12)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(gcm.Seal(nonce, nonce, []byte(plain), nil)), nil
}

// qqDecryptResponse 响应用固定密钥循环异或
func qqDecryptResponse(raw []byte) string {
	out := make([]byte, len(raw))
	for i := range raw {
		out[i] = raw[i] ^ qqAGResponseKey[i%len(qqAGResponseKey)]
	}
	return string(out)
}

// qqHash33 cookie 转 g_tk 的老算法
func qqHash33(s string) int64 {
	var h uint32 = 5381
	for _, c := range []byte(s) {
		h += (h << 5) + uint32(c)
	}
	return int64(h & 0x7fffffff)
}

// qqSongID 单曲详情里取数字 songId，写入接口只认这个
func qqSongID(mid string) (int64, error) {
	target := qqSongDetailAPI + "?songmid=" + mid + "&format=json&platform=yqq&inCharset=utf8&outCharset=utf-8"
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return 0, fmt.Errorf("构造歌曲详情请求失败: %w", err)
	}
	req.Header.Set("Referer", qqReferer)
	req.Header.Set("Cookie", conf.Cfg.Cookie)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return 0, fmt.Errorf("请求歌曲详情出错: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, fmt.Errorf("读取歌曲详情失败: %w", err)
	}
	var j struct {
		Code int `json:"code"`
		Data []struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &j); err != nil {
		return 0, fmt.Errorf("歌曲详情解析失败: %w", err)
	}
	if j.Code != 0 || len(j.Data) == 0 || j.Data[0].ID <= 0 {
		return 0, fmt.Errorf("没查到歌曲信息，code=%d", j.Code)
	}
	return j.Data[0].ID, nil
}

// Favorite 加入"我喜欢"
func (qqSource) Favorite(id, name string) error {
	return qqAddFavorite(id)
}

// qqAddFavorite 把 songmid 对应的歌加进"我喜欢"（dirId=201）
func qqAddFavorite(mid string) error {
	if mid == "" {
		return fmt.Errorf("歌曲id为空")
	}
	cookie := conf.Cfg.Cookie
	uin := QQCookieUin(cookie)
	key := cookieValue(cookie, "qqmusic_key", "qm_keyst")
	if uin == "" || key == "" {
		return fmt.Errorf("未登录，请先填写Cookie")
	}
	songID, err := qqSongID(mid)
	if err != nil {
		return err
	}
	gtk := strconv.FormatInt(qqHash33(key), 10)
	payload := fmt.Sprintf(`{"comm":{"cv":4747474,"ct":24,"format":"json","inCharset":"utf-8","outCharset":"utf-8","notice":0,"platform":"yqq.json","needNewCode":1,"uin":%s,"g_tk_new_20200303":%s,"g_tk":%s},"req_1":{"module":"music.musicasset.PlaylistDetailWrite","method":"AddSonglist","param":{"dirId":201,"v_songInfo":[{"songType":0,"songId":%d}]}}}`, uin, gtk, gtk, songID)
	body, err := qqEncrypt(payload)
	if err != nil {
		return fmt.Errorf("加密收藏请求失败: %w", err)
	}
	target := fmt.Sprintf("%s?_=%d&encoding=ag-1&sign=%s", qqWriteAPI, time.Now().UnixMilli(), qqSign(payload))
	req, err := http.NewRequest(http.MethodPost, target, bytes.NewReader([]byte(body)))
	if err != nil {
		return fmt.Errorf("构造收藏请求失败: %w", err)
	}
	headers := map[string]string{
		"Accept":          "application/octet-stream",
		"Content-Type":    "text/plain",
		"Origin":          "https://y.qq.com",
		"Referer":         qqReferer,
		"Sec-Fetch-Site":  "same-site",
		"Sec-Fetch-Mode":  "cors",
		"Sec-Fetch-Dest":  "empty",
		"Accept-Language": "zh-CN,zh;q=0.9",
		"User-Agent":      "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36",
		"Cookie":          cookie,
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return fmt.Errorf("请求收藏接口出错: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("收藏接口状态异常: %s", resp.Status)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("读取收藏返回失败: %w", err)
	}
	text := qqDecryptResponse(raw)
	var j struct {
		Req1 struct {
			Code int `json:"code"`
			Data struct {
				Msg string `json:"msg"`
			} `json:"data"`
		} `json:"req_1"`
	}
	if err := json.Unmarshal([]byte(text), &j); err != nil {
		raw := text
		if len(raw) > 200 {
			raw = raw[:200]
		}
		return fmt.Errorf("收藏返回解析失败: %v, 内容: %s", err, raw)
	}
	switch j.Req1.Code {
	case 0:
		return nil
	case 1000:
		return fmt.Errorf("未登录或登录已失效")
	case 500026:
		// 大多是 cookie 里的 qqmusic_key 过期，g_tk 对不上
		return fmt.Errorf("收藏被拒绝，Cookie 可能已过期，请重新登录")
	default:
		return fmt.Errorf("收藏失败: %d %s", j.Req1.Code, j.Req1.Data.Msg)
	}
}
