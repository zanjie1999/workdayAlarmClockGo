/*
 * 音乐来源Api入口
 * zyyme 20230630
 * v2.0
 */

package nemusic

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"workdayAlarmClock/app"
	"workdayAlarmClock/conf"
)

// fmPlaylistID 歌单 id 填这个值就播私人FM，不是固定列表所以不写 .list 缓存
const fmPlaylistID = "fm"

// IsFMID 判断歌单 id 是不是私人FM（大小写和首尾空格不敏感）
func IsFMID(id string) bool {
	return strings.EqualFold(strings.TrimSpace(id), fmPlaylistID)
}

// FMPlayList 从当前音乐来源取一批私人FM歌曲，带接口返回的歌名。
func FMPlayList() ([]string, []string, error) {
	provider, ok := Current().(FMProvider)
	if !ok {
		return nil, nil, fmt.Errorf("当前音乐来源不支持私人FM")
	}
	return provider.FMPlayList()
}

// 歌单列表
func PlayList(id string) ([]string, []string, string, bool) {
	// 私人FM是无限列表，每次只取一批，不能走普通歌单缓存
	if IsFMID(id) {
		ids, names, err := FMPlayList()
		if err != nil {
			log.Println("获取私人FM失败", err)
			return []string{}, nil, "无法播放", false
		}
		return ids, names, "私人FM", false
	}
	// 填的是路径就当本地歌单，不请求接口也不写 .list 缓存，各平台通用
	if isLocalPath(id) {
		return LocalPlayList(id)
	}
	return Current().PlayList(id)
}

// 获取音乐播放地址 不一定能放先检查下
func MusicUrl(id string) string {
	// 本地缓存
	if conf.Cfg.SavePath != "" {
		cacheFile := conf.Cfg.SavePath + CacheBase(id) + ".mp3"
		if stat, err := os.Stat(cacheFile); err == nil && stat.Size() > 0 {
			log.Println("播放缓存", cacheFile)
			return cacheFile
		}
	}
	if conf.Cfg.MusicQuality == "" {
		conf.Cfg.MusicQuality = "standard"
	}
	log.Println("获取地址 音质", conf.Cfg.MusicQuality)
	url, err := Current().MusicURL(id, conf.Cfg.MusicQuality)
	if err != nil {
		log.Println("获取歌曲地址出错", err)
		return ""
	}
	if url == "" {
		log.Println("获取歌曲地址失败")
		return ""
	}
	log.Println("获取歌曲地址成功")
	if conf.Cfg.SavePath == "" {
		return url
	}
	removed, err := removeOldestMp3IfFull(conf.Cfg.SavePath, conf.Cfg.CacheLimit)
	if err != nil {
		log.Println("清理缓存失败，跳过缓存下载", err)
		return url
	}
	if removed != "" {
		log.Println("缓存达到上限，删除最旧文件", removed)
	}
	// 下载用时较长，先暂停
	if conf.IsApp {
		app.SendLocal("PAUSE")
	}
	cacheFile := conf.Cfg.SavePath + CacheBase(id) + ".mp3"
	log.Println("开始下载到", cacheFile)
	if err := downloadTo(url, cacheFile); err != nil {
		log.Println("下载出错", err)
		return url
	}
	return cacheFile
}

func removeOldestMp3IfFull(savePath string, limitMB int64) (string, error) {
	const bytesPerMB int64 = 1024 * 1024
	if limitMB <= 0 || limitMB > (1<<63-1)/bytesPerMB {
		return "", fmt.Errorf("缓存上限无效: %d MB", limitMB)
	}

	entries, err := os.ReadDir(savePath)
	if err != nil {
		return "", fmt.Errorf("读取缓存目录失败: %w", err)
	}

	var totalSize int64
	var oldestPath string
	var oldestTime time.Time
	for _, entry := range entries {
		if !strings.EqualFold(filepath.Ext(entry.Name()), ".mp3") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return "", fmt.Errorf("读取缓存文件信息失败 %s: %w", entry.Name(), err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		totalSize += info.Size()
		if oldestPath == "" || info.ModTime().Before(oldestTime) {
			oldestPath = filepath.Join(savePath, entry.Name())
			oldestTime = info.ModTime()
		}
	}

	if totalSize < limitMB*bytesPerMB {
		return "", nil
	}
	if oldestPath == "" {
		return "", fmt.Errorf("缓存已达到上限，但没有可清理的MP3文件")
	}
	if err := os.Remove(oldestPath); err != nil {
		return "", fmt.Errorf("删除最旧缓存文件失败 %s: %w", oldestPath, err)
	}
	return oldestPath, nil
}

// 下载歌单缓存
func PlaylistDownload(id string) {
	if conf.Cfg.SavePath == "" {
		log.Println("你还没配置缓存目录")
		return
	}
	ids, _, name, _ := PlayList(id)
	log.Println("开始下载列表", id, name)
	for i, v := range ids {
		log.Println(len(ids), "/", i+1, v)
		MusicUrl(v)
	}
}

// ---------------------------------------------------------------- 歌曲附加信息

// songMetaCache 歌曲附加信息缓存（歌名、封面）：一次会话里同一首只查一次
// （查到东西才缓存，失败下次还能重试）。循环播放同一首时不会重复发请求。
var songMetaCache sync.Map // id -> SongMeta

// 本地路径和直链没有平台歌曲信息，不查也不缓存
func validMetaID(id string) bool {
	id = strings.TrimSpace(id)
	return id != "" && !isLocalPath(id) && !strings.HasPrefix(id, "http")
}

func cachedMeta(id string) (SongMeta, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return SongMeta{}, false
	}
	if v, ok := songMetaCache.Load(id); ok {
		return v.(SongMeta), true
	}
	return SongMeta{}, false
}

// storeMeta 合并写入：新查到的非空字段覆盖旧值，空字段不清掉已经缓存的。
func storeMeta(id string, m SongMeta) {
	id = strings.TrimSpace(id)
	if id == "" || (m.Name == "" && m.Cover == "") {
		return
	}
	if old, ok := cachedMeta(id); ok {
		if m.Name == "" {
			m.Name = old.Name
		}
		if m.Cover == "" {
			m.Cover = old.Cover
		}
	}
	songMetaCache.Store(id, m)
}

// CachedSongMeta 只读附加信息缓存，不触发网络；没有返回 false。
func CachedSongMeta(id string) (SongMeta, bool) { return cachedMeta(id) }

// CachedSongName 只读曲名缓存，不触发网络；没有返回空串。
func CachedSongName(id string) string {
	m, _ := cachedMeta(id)
	return m.Name
}

// CachedSongCover 只读封面缓存，不触发网络；没有返回空串。
func CachedSongCover(id string) string {
	m, _ := cachedMeta(id)
	return m.Cover
}

// SongName 取当前来源的曲名，供外壳的 ECHO 显示。
// 来源不支持 / 查询失败 / 本地路径 / 直链一律返回空串，调用方据此退回老文案
// （"待播放 N" / "正在播放"），不能因为查不到名字影响播放。
func SongName(id string) string {
	id = strings.TrimSpace(id)
	if !validMetaID(id) {
		return ""
	}
	if m, ok := cachedMeta(id); ok && m.Name != "" {
		return m.Name
	}
	infoer, ok := Current().(SongInfoer)
	if !ok {
		return "" // 这个平台没实现
	}
	info, err := infoer.SongInfo(id)
	if err != nil {
		log.Println("获取歌曲名出错", id, err)
		return ""
	}
	storeMeta(id, info)
	return CachedSongName(id)
}

// SongCover 取当前来源的歌曲封面图地址，查不到返回空串。
// 来源不支持 / 查询失败 / 本地路径 / 直链一律返回空串，不能因为封面影响播放。
func SongCover(id string) string {
	id = strings.TrimSpace(id)
	if !validMetaID(id) {
		return ""
	}
	if m, ok := cachedMeta(id); ok && m.Cover != "" {
		return m.Cover
	}
	infoer, ok := Current().(SongInfoer)
	if !ok {
		return ""
	}
	info, err := infoer.SongInfo(id)
	if err != nil {
		log.Println("获取歌曲封面出错", id, err)
		return ""
	}
	storeMeta(id, info)
	return CachedSongCover(id)
}

// SongNames 批量查曲名：先查缓存，剩下的按 SongNameBatch 个一组问平台；
// 平台没有批量能力就退回逐首 SongName。查到的写缓存（顺带拿到的封面一起存），
// 查不到的留空下次还能重试。
func SongNames(ids []string) map[string]string {
	out := make(map[string]string, len(ids))
	seen := make(map[string]struct{}, len(ids))
	pending := make([]string, 0, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if !validMetaID(id) {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if name := CachedSongName(id); name != "" {
			out[id] = name
			continue
		}
		pending = append(pending, id)
	}
	if len(pending) == 0 {
		return out
	}
	infoer, ok := Current().(BatchSongInfoer)
	if !ok {
		for _, id := range pending {
			if name := SongName(id); name != "" {
				out[id] = name
			}
		}
		return out
	}
	mergeGot := func(got map[string]SongMeta) {
		for id, m := range got {
			storeMeta(id, m)
			if name := CachedSongName(id); name != "" {
				out[id] = name
			}
		}
	}
	for len(pending) > 0 {
		n := SongNameBatch
		if len(pending) < n {
			n = len(pending)
		}
		chunk := pending[:n]
		pending = pending[n:]
		got, err := infoer.SongInfos(chunk)
		if err != nil {
			log.Println("批量获取歌曲信息出错", err)
		}
		if len(got) > 0 {
			mergeGot(got)
		}
	}
	return out
}

func trimLabel(s string, maxRunes int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= maxRunes {
		return string(r)
	}
	return string(r[:maxRunes])
}
