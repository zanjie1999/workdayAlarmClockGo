/*
 * 网易云音乐接口：播放地址走 weapi，私人FM走 eapi
 * weapi 的 params 需要 AES 两次加密，encSecKey 用 RSA 加密随机密钥
 * zyyme 20261103
 */
package nemusic

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"workdayAlarmClock/conf"

	"github.com/zanjie1999/httpme"
)

const (
	// 第一次 AES 的固定密钥和固定 iv
	wyyAESKey = "0CoJUm6Qyw8W8jud"
	wyyAESIV  = "0102030405060708"
	// RSA 的公钥指数和模数
	wyyRSAExp = "10001"
	wyyRSAMod = "00e0b509f6259df8642dbc35662901477df22677ec152b5ff68ace615bb7b725152b3ab17a876aea8a5aa76d2e417629ec4ee341f56135fccf695280104e0312ecbda92557c93870114af6c9d05c4f7f0c3685b7a46bee255932575cce10b424d813cfe4875d3e82047b97ddef52741d546b8e289dc6935b3ece0462db0a22b8e7"
	// 随机密钥的字符表
	wyyKeyChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	// 获取播放地址的接口
	wyySongApi = "https://music.163.com/weapi/song/enhance/player/url/v1"
	// 收藏（加入我喜欢的音乐）接口
	wyySongLikeApi = "https://music.163.com/weapi/song/like"
	// 搜索接口，一次尽量多要，接口给多少收多少
	wyySearchApi   = "https://music.163.com/api/search/get"
	wyySearchLimit = 100
	// 私人FM走客户端的eapi链路，带PC客户端标识时一次返回3首
	wyyFMApi           = "https://interface.music.163.com/eapi/v1/radio/get"
	wyyFMPath          = "/api/v1/radio/get"
	wyyClientCookieExt = "; os=pc; appver=8.9.75"
	// 登录态刷新接口
	wyyRefreshApi  = "https://interface.music.163.com/eapi/login/token/refresh"
	wyyRefreshPath = "/api/login/token/refresh"
	// eapi 固定密钥、分隔符和摘要前后缀
	wyyEAPIKey    = "e82ckenh8dichen8"
	wyyEAPISep    = "-36cd479b6b5-"
	wyyEAPIPrefix = "nobody"
	wyyEAPIInfix  = "use"
	wyyEAPISuffix = "md5forencrypt"
)

// RSA 模数只解析一次
var wyyRSAModulus = func() *big.Int {
	n, ok := new(big.Int).SetString(wyyRSAMod, 16)
	if !ok {
		panic("网易云RSA模数解析失败")
	}
	return n
}()

type wyySongRequest struct {
	IDs        string `json:"ids"`
	CSRFToken  string `json:"csrf_token"`
	Level      string `json:"level"`
	EncodeType string `json:"encodeType"`
}

type wyySongItem struct {
	ID         int64   `json:"id"`
	URL        *string `json:"url"`
	Code       int     `json:"code"`
	Level      string  `json:"level"`
	EncodeType string  `json:"encodeType"`
	Type       string  `json:"type"`
	Message    *string `json:"message"`
}

type wyySongResponse struct {
	Code    int           `json:"code"`
	Message string        `json:"message"`
	Data    []wyySongItem `json:"data"`
}

// 请求网易云接口获取播放地址，失败返回错误
func wyySongURL(req *httpme.Request, id string, level string) (string, error) {
	csrf := csrfFromCookie(conf.Cfg.Cookie)
	body, err := json.Marshal(wyySongRequest{
		IDs:        "[" + id + "]",
		CSRFToken:  csrf,
		Level:      level,
		EncodeType: encodeTypeByLevel(level),
	})
	if err != nil {
		return "", fmt.Errorf("构造请求参数失败: %w", err)
	}
	params, encSecKey, err := weapiSign(string(body))
	if err != nil {
		return "", fmt.Errorf("加密请求参数失败: %w", err)
	}
	headers := httpme.Header{
		"Referer": "https://music.163.com/",
		"Cookie":  conf.Cfg.Cookie,
	}
	resp, err := req.Post(wyySongApi+"?csrf_token="+csrf, httpme.Datas{
		"params":    params,
		"encSecKey": encSecKey,
	}, headers)
	if err != nil {
		return "", fmt.Errorf("请求接口出错: %w", err)
	}
	var j wyySongResponse
	if err := resp.Json(&j); err != nil {
		// 出错时接口可能返回多段json，把原始内容带出来方便排查
		text := resp.Text()
		if len(text) > 200 {
			text = text[:200]
		}
		return "", fmt.Errorf("接口返回解析失败: %v, 内容: %s", err, text)
	}
	if j.Code != 200 {
		return "", fmt.Errorf("接口返回异常: %d %s", j.Code, j.Message)
	}
	if len(j.Data) == 0 {
		return "", fmt.Errorf("接口没有返回歌曲信息")
	}
	item := j.Data[0]
	if item.Code != 200 {
		msg := ""
		if item.Message != nil {
			msg = *item.Message
		}
		return "", fmt.Errorf("歌曲不可播放: %d %s", item.Code, msg)
	}
	if item.URL == nil || *item.URL == "" {
		return "", fmt.Errorf("没有拿到播放地址，可能需要VIP或没有版权")
	}
	return *item.URL, nil
}

// wyySongLike 把歌曲加进"我喜欢的音乐"。
// 老接口 /api/radio/like 对非浏览器请求会返回 -460 风控，实测只有网页版这条
// weapi 通道能稳定写入，所以这里复用 weapiSign。
func wyySongLike(id string) error {
	if digitsOnly(id) == "" {
		return fmt.Errorf("歌曲id无效")
	}
	if strings.TrimSpace(conf.Cfg.Cookie) == "" {
		return fmt.Errorf("未登录，请先填写Cookie")
	}
	csrf := csrfFromCookie(conf.Cfg.Cookie)
	body, err := json.Marshal(map[string]interface{}{
		"trackId":    id,
		"like":       "true",
		"time":       25,
		"csrf_token": csrf,
	})
	if err != nil {
		return fmt.Errorf("构造收藏参数失败: %w", err)
	}
	params, encSecKey, err := weapiSign(string(body))
	if err != nil {
		return fmt.Errorf("加密收藏参数失败: %w", err)
	}
	req := httpme.Httpme()
	req.SetTimeout(10)
	defer req.Close()
	resp, err := req.Post(wyySongLikeApi+"?csrf_token="+csrf, httpme.Datas{
		"params":    params,
		"encSecKey": encSecKey,
	}, httpme.Header{
		"Referer": "https://music.163.com/",
		"Cookie":  conf.Cfg.Cookie,
	})
	if err != nil {
		return fmt.Errorf("请求收藏接口出错: %w", err)
	}
	var j struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := resp.Json(&j); err != nil {
		text := resp.Text()
		if len(text) > 200 {
			text = text[:200]
		}
		return fmt.Errorf("收藏返回解析失败: %v, 内容: %s", err, text)
	}
	if j.Code != 200 {
		return fmt.Errorf("收藏失败: %d %s", j.Code, j.Message)
	}
	return nil
}

// eapi 签名：MD5摘要 + AES-128-ECB，结果是大写十六进制
func eapiSign(path, body string) (string, error) {
	digest := md5.Sum([]byte(wyyEAPIPrefix + path + wyyEAPIInfix + body + wyyEAPISuffix))
	plain := path + wyyEAPISep + body + wyyEAPISep + hex.EncodeToString(digest[:])
	block, err := aes.NewCipher([]byte(wyyEAPIKey))
	if err != nil {
		return "", err
	}
	data := pkcs7Pad([]byte(plain), block.BlockSize())
	out := make([]byte, len(data))
	for i := 0; i < len(data); i += block.BlockSize() {
		block.Encrypt(out[i:i+block.BlockSize()], data[i:i+block.BlockSize()])
	}
	return strings.ToUpper(hex.EncodeToString(out)), nil
}

// 私人FM：走客户端eapi链路，接口自带歌名，一次返回几首就放几首
func wyyFMPlayList() ([]string, []string, error) {
	params, err := eapiSign(wyyFMPath, "{}")
	if err != nil {
		return nil, nil, fmt.Errorf("加密私人FM请求参数失败: %w", err)
	}
	req := httpme.Httpme()
	req.SetTimeout(5)
	defer req.Close()
	headers := httpme.Header{
		"Content-Type": "application/x-www-form-urlencoded",
		"Referer":      "https://music.163.com/",
		"User-Agent":   "Mozilla/5.0 (Windows NT 10.0; Win64; x64)",
		"Cookie":       conf.Cfg.Cookie + wyyClientCookieExt,
	}
	resp, err := req.Post(wyyFMApi, httpme.Datas{"params": params}, headers)
	if err != nil {
		return nil, nil, fmt.Errorf("请求私人FM出错: %w", err)
	}
	var j wyyFMResponse
	if err := resp.Json(&j); err != nil {
		text := resp.Text()
		if len(text) > 200 {
			text = text[:200]
		}
		return nil, nil, fmt.Errorf("私人FM返回解析失败: %v, 内容: %s", err, text)
	}
	if j.Code != 200 {
		return nil, nil, fmt.Errorf("私人FM接口返回异常: %d", j.Code)
	}
	if len(j.Data) == 0 {
		return nil, nil, fmt.Errorf("私人FM接口没有返回歌曲")
	}
	ids := make([]string, 0, len(j.Data))
	names := make([]string, 0, len(j.Data))
	for _, item := range j.Data {
		if item.ID <= 0 {
			continue
		}
		ids = append(ids, strconv.FormatInt(int64(item.ID), 10))
		singers := make([]string, 0, len(item.Artists))
		for _, a := range item.Artists {
			singers = append(singers, a.Name)
		}
		names = append(names, songLabel(item.Name, singers))
	}
	if len(ids) == 0 {
		return nil, nil, fmt.Errorf("私人FM接口返回的歌曲 id 无效")
	}
	return ids, names, nil
}

// wyySearch 搜索歌曲，取第一页，歌名带上歌手方便在屏幕上区分同名歌曲
func wyySearch(keyword string) ([]string, []string, error) {
	req := httpme.Httpme()
	req.SetTimeout(10)
	defer req.Close()
	target := wyySearchApi + "?s=" + url.QueryEscape(keyword) + "&type=1&offset=0&limit=" +
		strconv.Itoa(wyySearchLimit) + "&total=true"
	resp, err := req.Get(target, httpme.Header{
		"Referer": "https://music.163.com/",
		"Cookie":  conf.Cfg.Cookie,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("请求搜索接口出错: %w", err)
	}
	var j wyySearchResponse
	if err := resp.Json(&j); err != nil {
		text := resp.Text()
		if len(text) > 200 {
			text = text[:200]
		}
		return nil, nil, fmt.Errorf("搜索返回解析失败: %v, 内容: %s", err, text)
	}
	if j.Code != 200 {
		return nil, nil, fmt.Errorf("搜索接口返回异常: %d", j.Code)
	}
	ids := make([]string, 0, len(j.Result.Songs))
	names := make([]string, 0, len(j.Result.Songs))
	for _, s := range j.Result.Songs {
		if s.ID <= 0 {
			continue
		}
		ids = append(ids, strconv.FormatInt(int64(s.ID), 10))
		singers := make([]string, 0, len(s.Artists))
		for _, a := range s.Artists {
			singers = append(singers, a.Name)
		}
		names = append(names, songLabel(s.Name, singers))
	}
	if len(ids) == 0 {
		return nil, nil, fmt.Errorf("没有搜到歌曲")
	}
	return ids, names, nil
}

type wyySearchResponse struct {
	Code   int `json:"code"`
	Result struct {
		Songs []struct {
			ID      flexInt64 `json:"id"`
			Name    string    `json:"name"`
			Artists []struct {
				Name string `json:"name"`
			} `json:"artists"`
		} `json:"songs"`
	} `json:"result"`
}

// RefreshCookie 调 eapi 刷新网易云登录态，成功后合并 Cookie 并写回配置。
// 失败时不改现有 Cookie，只返回错误给调用方记日志。
func RefreshCookie() error {
	original := strings.TrimSpace(conf.Cfg.Cookie)
	if original == "" {
		return fmt.Errorf("没有可刷新的Cookie")
	}
	params, err := eapiSign(wyyRefreshPath, "{}")
	if err != nil {
		return fmt.Errorf("加密刷新请求失败: %w", err)
	}
	form := url.Values{"params": []string{params}}.Encode()
	req, err := http.NewRequest(http.MethodPost, wyyRefreshApi, strings.NewReader(form))
	if err != nil {
		return fmt.Errorf("构造刷新请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", "https://music.163.com/")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64)")
	req.Header.Set("Cookie", original+wyyClientCookieExt)
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("请求刷新接口出错: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("刷新接口状态异常: %s", resp.Status)
	}
	var j struct {
		Code    int    `json:"code"`
		BizCode string `json:"bizCode"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&j); err != nil {
		return fmt.Errorf("解析刷新返回失败: %w", err)
	}
	if j.Code != 200 {
		return fmt.Errorf("刷新接口返回异常: %d", j.Code)
	}
	updates := make(map[string]string)
	for _, c := range resp.Cookies() {
		if c.Value == "" || c.MaxAge < 0 {
			continue
		}
		updates[c.Name] = c.Value
	}
	if len(updates) == 0 {
		return fmt.Errorf("刷新接口没有返回可用Cookie")
	}
	merged := mergeCookie(original, updates)
	if merged == original {
		log.Println("Cookie刷新成功，内容未变化")
		return nil
	}
	conf.Cfg.Cookie = merged
	conf.Save()
	log.Println("Cookie刷新成功，已写回配置")
	return nil
}

// mergeCookie 用新Cookie覆盖同名项，保留原Cookie里没被刷新的项
func mergeCookie(original string, updates map[string]string) string {
	seen := make(map[string]bool, len(updates))
	parts := make([]string, 0, len(updates)+8)
	for _, part := range strings.Split(original, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, _, ok := strings.Cut(part, "=")
		name = strings.TrimSpace(name)
		if !ok || name == "" || seen[name] {
			continue
		}
		seen[name] = true
		if value, exists := updates[name]; exists {
			parts = append(parts, name+"="+value)
		} else {
			parts = append(parts, part)
		}
	}
	newNames := make([]string, 0, len(updates))
	for name := range updates {
		if !seen[name] {
			newNames = append(newNames, name)
		}
	}
	sort.Strings(newNames)
	for _, name := range newNames {
		parts = append(parts, name+"="+updates[name])
	}
	return strings.Join(parts, "; ")
}

type wyyFMResponse struct {
	Code int `json:"code"`
	Data []struct {
		ID      flexInt64 `json:"id"`
		Name    string    `json:"name"`
		Artists []struct {
			Name string `json:"name"`
		} `json:"artists"`
	} `json:"data"`
}

// 接口必须带 encodeType，不带会返回400参数错误
// 播放链路只支持mp3，所以无损才用flac
func encodeTypeByLevel(level string) string {
	switch level {
	case "lossless", "hires":
		return "flac"
	default:
		return "mp3"
	}
}

// weapi 签名，返回 params 和 encSecKey
func weapiSign(text string) (string, string, error) {
	key, err := randKey(16)
	if err != nil {
		return "", "", err
	}
	first, err := aesEncryptCBC([]byte(text), wyyAESKey, wyyAESIV)
	if err != nil {
		return "", "", err
	}
	params, err := aesEncryptCBC([]byte(first), key, wyyAESIV)
	if err != nil {
		return "", "", err
	}
	encSecKey, err := rsaEncrypt(reverseString(key))
	if err != nil {
		return "", "", err
	}
	return params, encSecKey, nil
}

// AES-CBC 加密，PKCS7 补齐后返回标准 base64（不带换行）
func aesEncryptCBC(plainText []byte, key string, iv string) (string, error) {
	block, err := aes.NewCipher(to16Bytes(key))
	if err != nil {
		return "", err
	}
	data := pkcs7Pad(plainText, block.BlockSize())
	out := make([]byte, len(data))
	cipher.NewCBCEncrypter(block, to16Bytes(iv)).CryptBlocks(out, data)
	return base64.StdEncoding.EncodeToString(out), nil
}

// RSA 加密，返回256位hex（左侧补0）
func rsaEncrypt(text string) (string, error) {
	e, ok := new(big.Int).SetString(wyyRSAExp, 16)
	if !ok {
		return "", fmt.Errorf("RSA指数解析失败")
	}
	m := new(big.Int).SetBytes([]byte(text))
	c := new(big.Int).Exp(m, e, wyyRSAModulus)
	return fmt.Sprintf("%0256x", c), nil
}

// 生成指定长度的随机字符串
func randKey(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	out := make([]byte, n)
	for i, v := range b {
		out[i] = wyyKeyChars[int(v)%len(wyyKeyChars)]
	}
	return string(out), nil
}

// 从cookie里取 __csrf，没有返回空字符串
func csrfFromCookie(cookie string) string {
	for _, part := range strings.Split(cookie, ";") {
		part = strings.TrimSpace(part)
		if v, ok := strings.CutPrefix(part, "__csrf="); ok {
			return v
		}
	}
	return ""
}

// 密钥不足16字节时补0，超过则截断
func to16Bytes(key string) []byte {
	b := []byte(key)
	for len(b)%aes.BlockSize != 0 {
		b = append(b, 0)
	}
	return b
}

// PKCS7 补齐，整除块大小时补满一整块
func pkcs7Pad(data []byte, blockSize int) []byte {
	pad := blockSize - len(data)%blockSize
	return append(data, bytes.Repeat([]byte{byte(pad)}, pad)...)
}

// 反转字符串，用于生成 RSA 明文
func reverseString(s string) string {
	r := []rune(s)
	for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
		r[i], r[j] = r[j], r[i]
	}
	return string(r)
}

// neteaseSource 网易云音乐实现
type neteaseSource struct{}

// CachePrefix 网易云沿用原来的 <id>.mp3，不带前缀
func (neteaseSource) CachePrefix() string { return "" }

// FMPlayList 私人FM，一次取接口返回的这一批
func (neteaseSource) FMPlayList() ([]string, []string, error) {
	return wyyFMPlayList()
}

func (neteaseSource) MusicURL(id, quality string) (string, error) {
	return wyySongURL(httpme.Httpme(), id, quality)
}

// Like 加入"我喜欢的音乐"，用不到歌名
func (neteaseSource) Like(id, name string) error {
	return wyySongLike(id)
}

func (neteaseSource) PlayList(id string) ([]string, []string, string, bool) {
	ids, names, name, err := wyyPlayListIDs(id)
	if err == nil {
		saveListCache(id, ids)
		// n=30 时接口顺带带回前 30 条完整曲目，名字已经按 id 对到 names 里；其余位置是空串
		return ids, names, name, false
	}
	log.Println("获取歌单信息出错", err)
	// 接口不通时放缓存，断网闹钟也能响
	if cached, ok := loadListCache(id); ok {
		return cached, nil, "缓存", true
	}
	return []string{}, nil, "无法播放", false
}

// Search 搜索歌曲，取第一页
func (neteaseSource) Search(keyword string) ([]string, []string, error) {
	return wyySearch(keyword)
}

// SongInfo 查单首歌名和封面，走批量接口只带一个 id
func (neteaseSource) SongInfo(id string) (SongMeta, error) {
	m, err := neteaseSongInfos([]string{id})
	if err != nil {
		return SongMeta{}, err
	}
	return m[strings.TrimSpace(id)], nil
}

// SongInfos 批量查歌名和封面：song/detail 的 ids 参数本身就是数组，一次最多 SongNameBatch 个 id。
// 返回按 id 映射的结果（响应可能乱序、无效 id 会缺席，所以不能按下标对）。
func (neteaseSource) SongInfos(ids []string) (map[string]SongMeta, error) {
	return neteaseSongInfos(ids)
}

var (
	// 批量查名请求串行化 + 最小间隔：快速翻页时预取和当前页别并发重复打接口，
	// 网易云短时间内请求多了会回 code 406
	neteaseNameMu   sync.Mutex
	neteaseNameLast time.Time
)

const neteaseNameMinGap = 200 * time.Millisecond

func neteaseSongInfos(ids []string) (map[string]SongMeta, error) {
	out := make(map[string]SongMeta, len(ids))
	wanted := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" || !neteaseNumericRe.MatchString(id) {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		wanted = append(wanted, id)
	}
	if len(wanted) == 0 {
		return out, nil
	}
	neteaseNameMu.Lock()
	defer neteaseNameMu.Unlock()
	// 拿到锁后再看一次缓存：前一个请求可能刚查完同一批。
	// 只有歌名和封面都有才跳过，缺封面时仍要再查一次。
	nums := make([]string, 0, len(wanted))
	for _, id := range wanted {
		if m, ok := cachedMeta(id); ok && m.Name != "" && m.Cover != "" {
			out[id] = m
			continue
		}
		nums = append(nums, id)
	}
	if len(nums) == 0 {
		return out, nil
	}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			time.Sleep(300 * time.Millisecond)
		}
		if wait := neteaseNameMinGap - time.Since(neteaseNameLast); wait > 0 {
			time.Sleep(wait)
		}
		neteaseNameLast = time.Now()
		got, err := neteaseMetaRequest(nums)
		if err == nil {
			for id, m := range got {
				out[id] = m
			}
			return out, nil
		}
		lastErr = err
		log.Println("批量查歌曲信息失败", err)
	}
	return out, lastErr
}

func neteaseMetaRequest(nums []string) (map[string]SongMeta, error) {
	out := make(map[string]SongMeta, len(nums))
	req := httpme.Httpme()
	// 只等 3 秒：这个名字/封面用来刷列表和当前播放，卡住会拖慢切歌和翻页
	req.SetTimeout(3)
	defer req.Close()
	resp, err := req.Get("https://music.163.com/api/song/detail?ids="+url.QueryEscape("["+strings.Join(nums, ",")+"]"), httpme.Header{
		"Referer": "https://music.163.com/",
		"Cookie":  conf.Cfg.Cookie,
	})
	if err != nil {
		return nil, fmt.Errorf("请求歌曲详情出错: %w", err)
	}
	var j wyySongDetail
	if err := resp.Json(&j); err != nil {
		return nil, fmt.Errorf("解析歌曲详情失败: %w", err)
	}
	if j.Code != 200 {
		return nil, fmt.Errorf("接口返回异常: %d", j.Code)
	}
	if len(j.Songs) == 0 {
		return nil, fmt.Errorf("接口没有返回歌曲信息")
	}
	for _, song := range j.Songs {
		if song.ID <= 0 {
			continue
		}
		var meta SongMeta
		if song.Name != "" {
			artists := song.Artists
			if len(artists) == 0 {
				artists = song.Ar
			}
			singers := make([]string, 0, len(artists))
			for _, a := range artists {
				singers = append(singers, a.Name)
			}
			meta.Name = songLabel(song.Name, singers)
		}
		meta.Cover = strings.TrimSpace(song.Album.PicURL)
		if meta.Cover == "" {
			meta.Cover = strings.TrimSpace(song.Al.PicURL)
		}
		if meta.Name != "" || meta.Cover != "" {
			out[strconv.FormatInt(song.ID, 10)] = meta
		}
	}
	return out, nil
}

// song/detail 的歌名在 songs[].name，封面在 album.picUrl；
// 歌手字段有两个版本：老接口叫 artists，v3 叫 ar；封面字段同理 album / al，都收着
type wyySongDetail struct {
	Code  int `json:"code"`
	Songs []struct {
		ID      int64  `json:"id"`
		Name    string `json:"name"`
		Artists []struct {
			Name string `json:"name"`
		} `json:"artists"`
		Ar []struct {
			Name string `json:"name"`
		} `json:"ar"`
		Album struct {
			PicURL string `json:"picUrl"`
		} `json:"album"`
		Al struct {
			PicURL string `json:"picUrl"`
		} `json:"al"`
	} `json:"songs"`
}

// wyyPlayListIDs 歌单详情接口
// n=30 只多带回前 30 条完整曲目（够待播放列表当前页 + 预取下一页），
// trackIds 始终是全量；不要调大到 1000，整包 JSON 太大，弱设备解析吃不消
func wyyPlayListIDs(id string) ([]string, []string, string, error) {
	// 带个Cookie可以直接放私人雷达
	resp, err := httpme.Httpme().GetStream("https://music.163.com/api/v6/playlist/detail?n=30&id="+id, httpme.Header{"Cookie": conf.Cfg.Cookie})
	if err != nil {
		return nil, nil, "", err
	}
	defer resp.R.Body.Close()
	if resp.R.StatusCode != http.StatusOK {
		return nil, nil, "", fmt.Errorf("接口状态异常: %s", resp.R.Status)
	}
	var j wyyPlayListDetail
	if err := json.NewDecoder(resp.R.Body).Decode(&j); err != nil {
		return nil, nil, "", fmt.Errorf("解析歌单失败: %w", err)
	}
	if j.Code != 200 {
		return nil, nil, "", fmt.Errorf("接口返回异常: %d %s", j.Code, j.Message)
	}
	ids := make([]string, len(j.Playlist.TrackIDs))
	for i, v := range j.Playlist.TrackIDs {
		ids[i] = strconv.FormatInt(v.ID, 10)
	}
	// tracks 的顺序/数量不保证和 trackIds 对得上，名字按 id 映射回填
	known := make(map[string]string, len(j.Playlist.Tracks))
	for _, t := range j.Playlist.Tracks {
		if t.ID <= 0 || t.Name == "" {
			continue
		}
		singers := make([]string, 0, len(t.Ar))
		for _, a := range t.Ar {
			singers = append(singers, a.Name)
		}
		idStr := strconv.FormatInt(t.ID, 10)
		label := songLabel(t.Name, singers)
		known[idStr] = label
		storeMeta(idStr, SongMeta{Name: label})
	}
	names := make([]string, len(ids))
	for i, idStr := range ids {
		names[i] = known[idStr]
	}
	return ids, names, j.Playlist.Name, nil
}

type wyyPlayListDetail struct {
	Code     int    `json:"code"`
	Message  string `json:"message"`
	Playlist struct {
		Name     string `json:"name"`
		TrackIDs []struct {
			ID int64 `json:"id"`
		} `json:"trackIds"`
		Tracks []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
			Ar   []struct {
				Name string `json:"name"`
			} `json:"ar"`
		} `json:"tracks"`
	} `json:"playlist"`
}

// 链接解析用的正则，包级只编译一次
var (
	neteaseNumericRe   = regexp.MustCompile(`^\d+$`)
	neteaseShortLinkRe = regexp.MustCompile(`(https?://)?163cn\.tv/[^\s"'<>，。；、)）]+`)
	neteasePlaylistRe  = regexp.MustCompile(`playlist\?[^#]*?id=(\d+)`)
	neteaseSongRe      = regexp.MustCompile(`song\?[^#]*?id=(\d+)`)
)

func (neteaseSource) ParsePlaylistID(raw string) string {
	return parseNeteaseID(raw, neteasePlaylistRe)
}

func (neteaseSource) ParseSongID(raw string) string { return parseNeteaseID(raw, neteaseSongRe) }

// parseNeteaseID 裸数字直接用，163cn.tv 短链跟随跳转，其它链接里抠 id=
func parseNeteaseID(s string, re *regexp.Regexp) string {
	if neteaseNumericRe.MatchString(s) {
		return s
	}
	if m := neteaseShortLinkRe.FindStringSubmatch(s); m != nil {
		if url := followShortLink(m[0]); url != "" {
			s = url
		}
	}
	if m := re.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return s
}

// followShortLink 跟随短链跳转，返回最终地址，失败返回空
func followShortLink(url string) string {
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		url = "https://" + url
	}
	resp, err := httpme.Httpme().GetStream(url)
	if err != nil {
		log.Println("解析短链失败", err)
		return ""
	}
	resp.R.Body.Close()
	if resp.R.Request == nil || resp.R.Request.URL == nil {
		return ""
	}
	return resp.R.Request.URL.String()
}
