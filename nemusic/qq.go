/*
 * QQ音乐 歌单与播放地址解析
 * 只做「取歌单 id 列表」和「取单曲播放地址」两件事，其余交给前端直连代理
 * zyyme 20261103
 */

package nemusic

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"workdayAlarmClock/conf"

	"github.com/zanjie1999/httpme"
)

const (
	// 歌单详情
	qqPlaylistAPI = "https://c.y.qq.com/qzone/fcg-bin/fcg_ucc_getcdinfo_byids_cp.fcg"
	// 播放地址 vkey 接口
	qqMusicuAPI = "https://u.y.qq.com/cgi-bin/musicu.fcg"
	// 搜索接口，一次尽量多要。n 给到 100 接口直接返回错误，60 以上都只给60首
	qqSearchAPI   = "https://c.y.qq.com/soso/fcgi-bin/client_search_cp"
	qqSearchLimit = 90
	// 免登录的搜索建议接口，旧搜索接口 500 或未登录 QQ 时兜底用，只返回几首歌
	qqSmartboxAPI = "https://c.y.qq.com/splcloud/fcgi-bin/smartbox_new.fcg"
	qqReferer     = "https://y.qq.com/"
	// vkey 接口要求带 guid，固定值即可
	qqGUID = "10000"
)

// qqSource QQ音乐实现
type qqSource struct{}

// CachePrefix QQ音乐的缓存文件前缀，避免和网易云的数字 id 撞名
func (qqSource) CachePrefix() string { return "qq_" }

// qqQuality 音质档位对应的文件名前缀和扩展名，接口按后缀返回对应容器
func qqQuality(quality string) (prefix, ext string) {
	switch quality {
	case "exhigh":
		return "M800", ".mp3"
	case "lossless", "hires":
		return "F000", ".flac"
	default:
		return "M500", ".mp3"
	}
}

func (qqSource) MusicURL(id, quality string) (string, error) {
	if id == "" {
		return "", fmt.Errorf("歌曲id为空")
	}
	return qqSongURL(id, quality, QQCookieUin(conf.Cfg.Cookie))
}

type qqComm struct {
	Uin    string `json:"uin"`
	Format string `json:"format"`
	Ct     int    `json:"ct"`
	Cv     int    `json:"cv"`
}

type qqVkeyParam struct {
	GUID      string   `json:"guid"`
	SongMid   []string `json:"songmid"`
	SongType  []int    `json:"songtype"`
	Uin       string   `json:"uin"`
	LoginFlag int      `json:"loginflag"`
	Platform  string   `json:"platform"`
	Filename  []string `json:"filename"`
}

type qqVkeyReq struct {
	Module string      `json:"module"`
	Method string      `json:"method"`
	Param  qqVkeyParam `json:"param"`
}

type qqMusicuRequest struct {
	Comm qqComm    `json:"comm"`
	Req0 qqVkeyReq `json:"req_0"`
}

type qqMusicuResponse struct {
	Req0 struct {
		Code int `json:"code"`
		Data struct {
			Sip        []string `json:"sip"`
			Midurlinfo []struct {
				Purl     string `json:"purl"`
				Filename string `json:"filename"`
			} `json:"midurlinfo"`
		} `json:"data"`
	} `json:"req_0"`
}

// qqSongURL 请求 vkey 接口拿播放地址
func qqSongURL(mid, quality, uin string) (string, error) {
	if uin == "" {
		uin = "0"
	}
	prefix, ext := qqQuality(quality)
	body := qqMusicuRequest{
		Comm: qqComm{Uin: uin, Format: "json", Ct: 24, Cv: 0},
		Req0: qqVkeyReq{
			Module: "vkey.GetVkeyServer",
			Method: "CgiGetVkey",
			Param: qqVkeyParam{
				GUID:      qqGUID,
				SongMid:   []string{mid},
				SongType:  []int{0},
				Uin:       uin,
				LoginFlag: 1,
				Platform:  "20",
				Filename:  []string{prefix + mid + mid + ext},
			},
		},
	}
	headers := httpme.Header{
		"Referer": qqReferer,
		"Cookie":  conf.Cfg.Cookie,
	}
	resp, err := httpme.Httpme().PostJson(qqMusicuAPI, headers, body)
	if err != nil {
		return "", fmt.Errorf("请求接口出错: %w", err)
	}
	var j qqMusicuResponse
	if err := resp.Json(&j); err != nil {
		return "", fmt.Errorf("接口返回解析失败: %w", err)
	}
	if j.Req0.Code != 0 {
		return "", fmt.Errorf("接口返回异常: %d", j.Req0.Code)
	}
	if len(j.Req0.Data.Midurlinfo) == 0 {
		return "", fmt.Errorf("接口没有返回歌曲信息")
	}
	item := j.Req0.Data.Midurlinfo[0]
	if item.Purl == "" {
		return "", fmt.Errorf("没有拿到播放地址，可能需要VIP或没有版权")
	}
	sip := ""
	if len(j.Req0.Data.Sip) > 0 {
		sip = j.Req0.Data.Sip[0]
	}
	return sip + item.Purl, nil
}

// qqSearch 搜索歌曲：登录了 QQ 先走完整搜索接口，未登录或接口出错时改用免登录的搜索建议接口
func qqSearch(keyword string) ([]string, []string, error) {
	if strings.TrimSpace(conf.Cfg.Cookie) != "" && QQCookieUin(conf.Cfg.Cookie) != "" {
		ids, names, err := qqSearchLegacy(keyword)
		if err == nil {
			return ids, names, nil
		}
		log.Println("QQ音乐搜索接口出错，改用免登录接口:", err)
	}
	return qqSmartboxSearch(keyword)
}

func qqSearchLegacy(keyword string) ([]string, []string, error) {
	target := qqSearchAPI + "?w=" + url.QueryEscape(keyword) + "&p=1&n=" + strconv.Itoa(qqSearchLimit) +
		"&format=json&cr=1&t=0"
	resp, err := httpme.Httpme().GetStream(target, httpme.Header{
		"Referer": qqReferer,
		"Cookie":  conf.Cfg.Cookie,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("请求搜索接口出错: %w", err)
	}
	defer resp.R.Body.Close()
	if resp.R.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("搜索接口状态异常: %s", resp.R.Status)
	}
	var j qqSearchResp
	if err := json.NewDecoder(resp.R.Body).Decode(&j); err != nil {
		return nil, nil, fmt.Errorf("搜索返回解析失败: %w", err)
	}
	if j.Code != 0 {
		return nil, nil, fmt.Errorf("搜索接口返回异常: %d", j.Code)
	}
	ids := make([]string, 0, len(j.Data.Song.List))
	names := make([]string, 0, len(j.Data.Song.List))
	for _, s := range j.Data.Song.List {
		if s.SongMid == "" {
			continue
		}
		singers := make([]string, 0, len(s.Singer))
		for _, a := range s.Singer {
			singers = append(singers, a.Name)
		}
		ids = append(ids, s.SongMid)
		names = append(names, songLabel(s.SongName, singers))
	}
	if len(ids) == 0 {
		return nil, nil, fmt.Errorf("没有搜到歌曲")
	}
	return ids, names, nil
}

func qqSmartboxSearch(keyword string) ([]string, []string, error) {
	target := qqSmartboxAPI + "?is_xml=0&format=json&key=" + url.QueryEscape(keyword) +
		"&g_tk=5381&loginUin=0&hostUin=0&inCharset=utf8&outCharset=utf-8&notice=0&platform=yqq.json&needNewCode=0"
	resp, err := httpme.Httpme().GetStream(target, httpme.Header{
		"Referer": qqReferer,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("请求搜索建议接口出错: %w", err)
	}
	defer resp.R.Body.Close()
	if resp.R.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("搜索建议接口状态异常: %s", resp.R.Status)
	}
	var j qqSmartboxResp
	if err := json.NewDecoder(resp.R.Body).Decode(&j); err != nil {
		return nil, nil, fmt.Errorf("搜索建议返回解析失败: %w", err)
	}
	if j.Code != 0 {
		return nil, nil, fmt.Errorf("搜索建议接口返回异常: %d", j.Code)
	}
	list := j.Data.Song.ItemList
	ids := make([]string, 0, len(list))
	names := make([]string, 0, len(list))
	for _, s := range list {
		if s.Mid == "" {
			continue
		}
		ids = append(ids, s.Mid)
		names = append(names, songLabel(s.Name, strings.Split(s.Singer, "/")))
	}
	if len(ids) == 0 {
		return nil, nil, fmt.Errorf("没有搜到歌曲")
	}
	return ids, names, nil
}

type qqSmartboxResp struct {
	Code int `json:"code"`
	Data struct {
		Song struct {
			ItemList []struct {
				Mid    string `json:"mid"`
				Name   string `json:"name"`
				Singer string `json:"singer"`
			} `json:"itemlist"`
		} `json:"song"`
	} `json:"data"`
}

type qqSearchResp struct {
	Code int `json:"code"`
	Data struct {
		Song struct {
			List []struct {
				SongMid  string `json:"songmid"`
				SongName string `json:"songname"`
				Singer   []struct {
					Name string `json:"name"`
				} `json:"singer"`
			} `json:"list"`
		} `json:"song"`
	} `json:"data"`
}

// Search 搜索歌曲，取第一页
func (qqSource) Search(keyword string) ([]string, []string, error) {
	return qqSearch(keyword)
}

// SongInfo 查单首歌名和封面：详情接口带 album.mid，封面按 QQ 音乐固定的专辑图地址拼
func (qqSource) SongInfo(id string) (SongMeta, error) {
	return qqSongInfo(id)
}

// SongInfos 批量查歌名和封面：QQ 详情接口一次只认一个 songmid，逐个查，失败的跳过
func (qqSource) SongInfos(ids []string) (map[string]SongMeta, error) {
	out := make(map[string]SongMeta, len(ids))
	var lastErr error
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		m, err := qqSongInfo(id)
		if err != nil {
			lastErr = err
			continue
		}
		if m.Name == "" && m.Cover == "" {
			continue
		}
		out[id] = m
	}
	if len(out) == 0 && lastErr != nil {
		return out, lastErr
	}
	return out, nil
}

type qqSongInfoResp struct {
	Code int `json:"code"`
	Data []struct {
		Mid    string `json:"mid"`
		Name   string `json:"name"`
		Singer []struct {
			Name string `json:"name"`
		} `json:"singer"`
		Album struct {
			Mid string `json:"mid"`
		} `json:"album"`
	} `json:"data"`
}

// qqSongCoverURL QQ 音乐专辑封面固定地址，albummid 为空就没有封面
func qqSongCoverURL(albumMid string) string {
	albumMid = strings.TrimSpace(albumMid)
	if albumMid == "" {
		return ""
	}
	return "https://y.gtimg.cn/music/photo_new/T002R300x300M000" + albumMid + ".jpg"
}

// qqSongInfo 请求单曲详情，拿歌名和专辑 mid 拼封面
func qqSongInfo(mid string) (SongMeta, error) {
	mid = strings.TrimSpace(mid)
	if mid == "" {
		return SongMeta{}, fmt.Errorf("歌曲id为空")
	}
	target := qqSongDetailAPI + "?songmid=" + url.QueryEscape(mid) + "&format=json&platform=yqq&inCharset=utf8&outCharset=utf-8"
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return SongMeta{}, fmt.Errorf("构造歌曲详情请求失败: %w", err)
	}
	req.Header.Set("Referer", qqReferer)
	req.Header.Set("Cookie", conf.Cfg.Cookie)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return SongMeta{}, fmt.Errorf("请求歌曲详情出错: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return SongMeta{}, fmt.Errorf("读取歌曲详情失败: %w", err)
	}
	var j qqSongInfoResp
	if err := json.Unmarshal(body, &j); err != nil {
		return SongMeta{}, fmt.Errorf("歌曲详情解析失败: %w", err)
	}
	if j.Code != 0 || len(j.Data) == 0 {
		return SongMeta{}, fmt.Errorf("没查到歌曲信息，code=%d", j.Code)
	}
	item := j.Data[0]
	meta := SongMeta{Cover: qqSongCoverURL(item.Album.Mid)}
	if item.Name != "" {
		singers := make([]string, 0, len(item.Singer))
		for _, a := range item.Singer {
			singers = append(singers, a.Name)
		}
		meta.Name = songLabel(item.Name, singers)
	}
	return meta, nil
}

func (qqSource) PlayList(id string) ([]string, []string, string, bool) {
	ids, names, name, err := qqPlayListIDs(id)
	if err == nil && len(ids) > 0 {
		saveListCache(id, ids)
		return ids, names, name, false
	}
	if err != nil {
		log.Println("QQ音乐获取歌单出错", err)
	}
	if cached, ok := loadListCache(id); ok {
		return cached, nil, "缓存", true
	}
	if name != "" {
		return []string{}, nil, name, false
	}
	return []string{}, nil, "无法播放", false
}

type qqCDInfo struct {
	Code   int `json:"code"`
	CDList []struct {
		DissName string `json:"dissname"`
		SongNum  int    `json:"songnum"`
		SongList []struct {
			SongMid  string `json:"songmid"`
			SongName string `json:"songname"`
			Singer   []struct {
				Name string `json:"name"`
			} `json:"singer"`
		} `json:"songlist"`
	} `json:"cdlist"`
}

// qqPlayListIDs 歌单详情，流式解码取歌曲 mid 和歌名
func qqPlayListIDs(id string) ([]string, []string, string, error) {
	target := qqPlaylistAPI + "?type=1&json=1&utf8=1&onlysong=0&format=json&disstid=" + url.QueryEscape(id) +
		"&g_tk=5381&loginUin=0&hostUin=0&inCharset=utf8&outCharset=utf-8&notice=0&platform=yqq.json&needNewCode=0"
	resp, err := httpme.Httpme().GetStream(target, httpme.Header{
		"Referer": qqReferer,
		"Cookie":  conf.Cfg.Cookie,
	})
	if err != nil {
		return nil, nil, "", err
	}
	defer resp.R.Body.Close()
	if resp.R.StatusCode != http.StatusOK {
		return nil, nil, "", fmt.Errorf("接口状态异常: %s", resp.R.Status)
	}
	var j qqCDInfo
	if err := json.NewDecoder(resp.R.Body).Decode(&j); err != nil {
		return nil, nil, "", fmt.Errorf("解析歌单失败: %w", err)
	}
	if len(j.CDList) == 0 {
		return nil, nil, "", fmt.Errorf("歌单不存在或没有权限 code=%d", j.Code)
	}
	cd := j.CDList[0]
	ids := make([]string, 0, len(cd.SongList))
	names := make([]string, 0, len(cd.SongList))
	for _, s := range cd.SongList {
		if s.SongMid == "" {
			continue
		}
		singers := make([]string, 0, len(s.Singer))
		for _, a := range s.Singer {
			singers = append(singers, a.Name)
		}
		ids = append(ids, s.SongMid)
		names = append(names, songLabel(s.SongName, singers))
	}
	return ids, names, cd.DissName, nil
}

// QQCookieUin 从 cookie 里取QQ号，取不到返回空串
func QQCookieUin(cookie string) string {
	raw := cookieValue(cookie, "uin", "qqmusic_uin", "p_uin", "ptui_loginuin", "luin")
	// 网页版 cookie 里 uin 带个 o 前缀并且左补0，比如 o0123456789 其实是 123456789
	raw = strings.TrimPrefix(strings.TrimSpace(raw), "o")
	raw = digitsOnly(raw)
	raw = strings.TrimLeft(raw, "0")
	return raw
}

var (
	// 网页版是 ryqq 或 ryqq_v2，手机分享页是 taoge.html?...&id=，两种都认
	qqPlaylistRe = regexp.MustCompile(`(?:playlist/|taoge\.html[^#]*?[?&]id=|disstid=)(\d+)`)
	qqSongRe     = regexp.MustCompile(`(?:songDetail/|songmid=)([0-9A-Za-z]{8,20})`)
	qqMidRe      = regexp.MustCompile(`^[0-9A-Za-z]{8,20}$`)
	qqShortRe    = regexp.MustCompile(`(https?://)?c6\.y\.qq\.com/[^\s"'<>，。；、)）]+`)
)

func (qqSource) ParsePlaylistID(raw string) string {
	if m := qqShortRe.FindStringSubmatch(raw); m != nil {
		if url := followShortLink(m[0]); url != "" {
			raw = url
		}
	}
	if m := qqPlaylistRe.FindStringSubmatch(raw); m != nil {
		return m[1]
	}
	return raw
}

func (qqSource) ParseSongID(raw string) string {
	if m := qqShortRe.FindStringSubmatch(raw); m != nil {
		if url := followShortLink(m[0]); url != "" {
			raw = url
		}
	}
	if m := qqSongRe.FindStringSubmatch(raw); m != nil {
		return m[1]
	}
	if qqMidRe.MatchString(raw) {
		return raw
	}
	return raw
}
