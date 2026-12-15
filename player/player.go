/*
 * 播放器
 * zyyme 20230630
 * v1.0
 */

package player

import (
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"workdayAlarmClock/app"
	"workdayAlarmClock/conf"
	"workdayAlarmClock/nemusic"
	"workdayAlarmClock/weather"

	"github.com/zanjie1999/httpme"
)

var (
	// 是否停止播放
	IsStop = true
	// 是否暂停播放
	IsPaused = false
	// 当前的播放列表
	PlayListId = ""
	PlayList   = []string{}
	// 播放列表对应的歌名，和 PlayList 同下标一一对应，没名字的位置是空串
	PlayNames     = []string{}
	IsAlarm       = false
	IsPlayWeather = false
	UnixCmd       *exec.Cmd
	unixCmdMu     sync.Mutex
	NowUrl        = ""
	PrevUrl       = ""
	NowId         = ""
	PrevId        = ""
	NowPlaying    = ""
	LoopMode      = false
	// 私人FM：当前是不是无限续播，以及闹钟场景下取不到下一批时要不要放兜底曲目
	isFMPlaylist    = false
	fmAlarmFallback = false
	// 开始播放和定时结束时间
	StartUnix int64 = 0
	StopUnix  int64 = 0
	// Resolve the local player only for standalone Linux builds. Android app
	// mode delegates playback to the host app and must not probe executables
	// during package initialization (Android blocks faccessat2).
	ShellPlayer = ""
	PrevRdmFlag = false
	SkipAlarm   = 0

	// playbackStartHook 播放器开始出声时的回调，由小智注册（player 不能反向依赖它）
	playbackStartHook func()
)

// SetPlaybackStartHook 注册"开始播放"回调，传 nil 取消。
func SetPlaybackStartHook(fn func()) { playbackStartHook = fn }

// notifyPlaybackStart 告诉外面播放器开始出声了。
func notifyPlaybackStart() {
	if playbackStartHook != nil {
		playbackStartHook()
	}
}

// InitDefaultShellPlayer resolves the local command-line player. It is kept
// out of package initialization so Android app mode never calls exec.LookPath.
func InitDefaultShellPlayer() {
	if ShellPlayer == "" {
		ShellPlayer = defaultShellPlayer()
	}
	if alsaDeviceName == "" && strings.TrimSpace(os.Getenv("ALSA_DEVICE")) == "" {
		alsaDeviceName = detectALSADevice()
	}
	log.Println("ALSA device:", alsaDevice())
}

// echoSong 把当前曲目名推给外壳显示（外壳的时钟页那行就是 ECHO 的内容）。
// 查不到名字时发 fallback，保证那行永远有东西显示：
func echoSong(id string, fallback string) {
	NowPlaying = strings.TrimSpace(nemusic.SongName(id))
	if NowPlaying == "" {
		app.Send("ECHO " + fallback)
		return
	}
	app.Send("ECHO " + NowPlaying)
}

// clearFM 清掉私人FM续播状态，切到普通播放时一定要调用
func clearFM() {
	isFMPlaylist = false
	fmAlarmFallback = false
}

// ClearFM 供外部直接播放URL等入口清状态用
func ClearFM() { clearFM() }

// loadFMBatch 私人FM放完一批再取一批，追加到当前列表尾部，不打断正在播的歌
func loadFMBatch() bool {
	ids, names, err := nemusic.FMPlayList()
	if err != nil {
		log.Println("获取私人FM下一批失败", err)
		return false
	}
	if len(ids) == 0 {
		log.Println("私人FM下一批为空")
		return false
	}
	PlayList = append(PlayList, ids...)
	// 名字列表和 id 列表对不齐就整批不填，后面按老文案回退
	if len(names) == len(ids) && len(PlayNames) == len(PlayList)-len(ids) {
		PlayNames = append(PlayNames, names...)
	}
	return true
}

// 上一首 或一键者播放指定歌单
// 第一次按上一首键会放上一曲（如果有)，第二次会顺序播放歌单，第三次会随机播放歌单（如果没有放完一首）
func Prev() string {
	if PrevUrl != "" {
		PrevRdmFlag = false
	}
	if PrevRdmFlag {
		app.Send("ECHO 随机播放列表")
		PrevRdmFlag = false
		NowUrl = ""
		PrevUrl = ""
		NowId = ""
		// PlayNePlaylist(conf.Cfg.DefPlayListId, true)
		// return "随机播放歌单" + conf.Cfg.DefPlayListId
		// 不重新获取 直接随机当前播放列表
		rand.Seed(time.Now().UnixNano())
		rand.Shuffle(len(PlayList), func(i, j int) {
			PlayList[i], PlayList[j] = PlayList[j], PlayList[i]
		})
		Next()
		return "随机播放列表"
	} else if PrevUrl != "" {
		// 回上一首：能查到名字就显示名字，查不到还是"上一首"
		echoSong(PrevId, "上一首")
		if len(PlayList) == 0 {
			PlayList = []string{NowUrl}
		} else if NowId != "" {
			PlayList = append([]string{NowId}, PlayList...)
		} else {
			PlayList = append([]string{NowUrl}, PlayList...)
		}
		// 不清空的话会永远在这一首和上一首循环 变相清空PrevUrl
		NowUrl = ""
		NowId = ""
		if PrevId != "" && conf.AppProto() {
			app.Send("SONGID " + PrevId + " " + conf.Cfg.MusicApi)
		}
		PlayUrl(PrevUrl)
		return "上一首"
	} else {
		app.Send("ECHO 播放歌单" + conf.Cfg.DefPlayListId)
		// 不清空就会在播放歌单和上一首之间循环
		NowUrl = ""
		PrevUrl = ""
		NowId = ""
		if strings.HasPrefix(conf.Cfg.DefPlayListId, "http") {
			PlayUrl(conf.Cfg.DefPlayListId)
			return "播放默认URL" + conf.Cfg.DefPlayListId
		} else {
			PlayNePlaylist(conf.Cfg.DefPlayListId, false)
			return "播放默认歌单" + conf.Cfg.DefPlayListId
		}
	}
}

// 下一首
func Next() string {
	for {
		if StopUnix != 0 && StopUnix <= time.Now().Unix() {
			StopUnix = 0
			log.Println("定时停止")
			Stop()
			return "定时停止"
		}
		if LoopMode && NowUrl != "" {
			PlayUrl(NowUrl)
			return NowUrl
		}
		// 私人FM这一批都取出来播了，再取下一批；取不到就按普通列表结束/兜底
		if isFMPlaylist && len(PlayList) == 0 {
			if !loadFMBatch() {
				if IsAlarm && fmAlarmFallback {
					LoopMode = true
					PlayList = append(PlayList, "http://127.0.0.1"+conf.Port+"/music.mp3")
					fmAlarmFallback = false
				}
				clearFM()
			}
		}
		if IsAlarm && NowId != "" {
			// 保存闹钟放过的记录
			log.Println("闹钟记录", NowId)
			conf.Cfg.NePlayed = append(conf.Cfg.NePlayed, NowId)
		}
		if len(PlayList) > 0 {
			now := PlayList[0]
			PlayList = append([]string(nil), PlayList[1:]...)
			// 歌名列表和 PlayList 同下标，同步弹掉
			nowName := ""
			if len(PlayNames) > 0 {
				nowName = PlayNames[0]
				PlayNames = append([]string(nil), PlayNames[1:]...)
			}
			if now == "" {
				log.Println("不是播放列表怎么有空的播放项目？")
				continue
			}
			// 外壳那行显示曲名，取代原来的"待播放 N"/"正在播放"。
			// 歌单接口自带的歌名优先（QQ/酷狗），没有再单独查（网易云），
			// 都拿不到由 echoSong 退回老文案。
			fallback := "正在播放"
			if len(PlayList) > 0 {
				fallback = "待播放 " + strconv.Itoa(len(PlayList))
			}
			if nowName != "" {
				NowPlaying = nowName
				app.Send("ECHO " + nowName)
			} else {
				echoSong(now, fallback)
			}
			if len(now) > 3 && (now[:4] == "http" || now[0] == '.' || now[0] == '/' || now[1] == ':') {
				PlayUrl(now)
				return now
			} else {
				if conf.AppProto() {
					app.Send("SONGID " + now + " " + conf.Cfg.MusicApi)
				}
				u := nemusic.MusicUrl(now)
				if u != "" {
					PlayUrl(u)
					NowId = now
					return u
				}
			}
		} else {
			Stop()
			log.Println("停止播放")
			return "停止播放"
		}
	}
}

// 连按 next 时一次跳 n 首：中间 n-1 首直接弹出列表，不查URL不播放，最后一首走 Next()
func NextN(n int) string {
	if n < 2 {
		return Next()
	}
	if LoopMode && NowUrl != "" {
		// 单曲循环没有下一首，跳多少都是这首
		return Next()
	}
	// 跳过的歌没真正播放，不记入闹钟的已播记录
	for i := 0; i < n-1 && len(PlayList) > 0; i++ {
		PlayList = append([]string(nil), PlayList[1:]...)
		// 歌名列表和 PlayList 同下标，同步弹掉
		if len(PlayNames) > 0 {
			PlayNames = append([]string(nil), PlayNames[1:]...)
		}
	}
	return Next()
}

// 一键急停按钮 自动控制播放停止
func Me1Key() string {
	if IsStop {
		return PlayNePlaylist(conf.Cfg.DefPlayListId, false)
	} else {
		Stop()
		return "stop"
	}
}

// 播放歌单
func PlayNePlaylist(id string, random bool) string {
	// 在播放任意歌单后，按上一首来随机
	PrevRdmFlag = true
	LoopMode = false
	PlayListId = id
	isFMPlaylist = nemusic.IsFMID(id)
	ids, names, name, _ := nemusic.PlayList(id)
	if random {
		// 打乱歌单，名字列表和 id 列表在同一个 swap 里同步换位，保证同下标对应
		rand.Seed(time.Now().UnixNano())
		if len(names) == len(ids) {
			rand.Shuffle(len(ids), func(i, j int) {
				ids[i], ids[j] = ids[j], ids[i]
				names[i], names[j] = names[j], names[i]
			})
		} else {
			// 名字列表对不齐就只打乱 id，歌名交给单独查兜底
			rand.Shuffle(len(ids), func(i, j int) {
				ids[i], ids[j] = ids[j], ids[i]
			})
			names = nil
		}
	}
	PlayList = ids
	PlayNames = names
	if isFMPlaylist && len(ids) == 0 {
		// 第一批都没拿到就别续播了，走原来的停止/兜底
		clearFM()
	}
	Next()
	return name
}

// 播放歌曲id列表 由前端解析
func PlayNeMusicList(ids []string, id string, random bool) {
	// 在播放任意歌单后，按上一首来随机
	PrevRdmFlag = true
	LoopMode = false
	clearFM()
	PlayListId = id
	if random {
		// 打乱歌单，这里没有对应歌名，清空名字列表交给单独查
		rand.Seed(time.Now().UnixNano())
		rand.Shuffle(len(ids), func(i, j int) {
			ids[i], ids[j] = ids[j], ids[i]
		})
	}
	PlayList = ids
	PlayNames = nil
	Next()
}

// 搜索歌曲并播放：第一页结果整个塞进播放列表，从第一首开始放，
// 前面几首要是 VIP 没版权，Next() 拿不到地址会自己顺延到下一首
func PlaySearch(keyword string) string {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return "搜索关键词为空"
	}
	ids, names, err := nemusic.SearchSongs(keyword)
	if err != nil {
		log.Println("搜索歌曲出错", keyword, err)
		return "搜索失败: " + err.Error()
	}
	if len(ids) == 0 {
		return "没有搜到歌曲"
	}
	// 搜索结果按顺序播，不做单曲循环也不走私人FM续播
	PrevRdmFlag = false
	LoopMode = false
	clearFM()
	PlayListId = ""
	PlayList = ids
	// 名字列表和 id 列表对不齐就整批不填，回退到单独查歌名
	if len(names) == len(ids) {
		PlayNames = names
	} else {
		PlayNames = nil
	}
	Next()
	// 前面几首可能都因为 VIP/没版权拿不到地址，播到的是第几首以播放器的状态为准
	if NowPlaying != "" {
		return "开始播放 " + NowPlaying
	}
	if IsStop {
		return "搜索结果都放不了"
	}
	return "开始播放搜索结果"
}

// 播放歌曲
func PlayNeMusic(id string, loopMode bool) {
	// 在播放任意歌单后，按上一首来随机
	PrevRdmFlag = true
	LoopMode = loopMode
	clearFM()
	if conf.AppProto() {
		app.Send("SONGID " + id + " " + conf.Cfg.MusicApi)
	}
	echoSong(id, "正在播放")
	url := nemusic.MusicUrl(id)
	if url != "" {
		PlayUrl(url)
	}
}

// 预下载播报的天气
func DownWeather() {
	os.Remove("weather.mp3")
	os.Remove("weather2.mp3")
	msg := weather.GetWeather("")
	if msg != "" {
		downloadFile("https://dds.dui.ai/runtime/v1/synthesize?voiceId=cyangfp&speed=1&volume=100&audioType=mp3&text="+url.QueryEscape(msg), "weather2.mp3")
		os.Rename("weather2.mp3", "weather.mp3")
	}

}

// 播放url音乐
func PlayUrl(url string) {
	// 进度是按"曲"算的：StartUnix 是整个会话的起点，切歌和单曲循环都不会重置它
	ResetProgress()
	if StartUnix == 0 {
		StartUnix = time.Now().Unix()
		if conf.Cfg.MuteWhenStop && !IsPlayWeather && !IsAlarm {
			SetVol(conf.Cfg.VolDefault)
		}
	}
	IsStop = false
	IsPaused = false
	PrevId = NowId
	PrevUrl = NowUrl
	NowUrl = url
	// 一开始播就把消息发出去：小智那边的这一轮要立刻收场、把声卡让出来
	notifyPlaybackStart()
	if conf.IsApp {
		app.PlayUrl(url)
	} else {
		if conf.IsLvgl {
			// LVGL得知道播放开始了
			app.Send("RESUME")
		}
		go UnixPlayUrl(url)
	}
}

func Stop() {
	app.Send("ECHO 工作咩闹钟")
	NowPlaying = ""
	LoopMode = false
	clearFM()
	PrevRdmFlag = false
	PrevId = NowId
	PrevUrl = NowUrl
	NowUrl = ""
	PlayListId = ""
	StartUnix = 0
	StopUnix = 0
	ResetProgress()
	// 保存闹钟播放记录
	if IsAlarm && NowId != "" {
		if len(conf.Cfg.NePlayed) < 1 || conf.Cfg.NePlayed[len(conf.Cfg.NePlayed)-1] != NowId {
			conf.Cfg.NePlayed = append(conf.Cfg.NePlayed, NowId)
		}
		log.Println("闹钟保存，已播放", len(conf.Cfg.NePlayed))
		conf.Save()
		NowId = ""
	}
	NowId = ""
	PlayList = []string{}
	IsPaused = false
	if conf.AppProto() {
		app.Send("STOP")
	}
	if !conf.IsApp {
		cancelPlatformPlayback()
		killUnixCmd()
	}
	// 默认 闹钟结束并且天气播放结束时结束闹钟
	isStopAlarm := !IsAlarm && IsPlayWeather
	if IsAlarm {
		IsAlarm = false
		IsPlayWeather = true
		// 结束闹钟时播放天气
		if stat, err := os.Stat("weather.mp3"); err == nil && stat.Size() > 0 {
			if conf.IsApp {
				PlayUrl("./weather.mp3")
			} else {
				PlayUrl("http://127.0.0.1" + conf.Port + "/weather.mp3")
			}
			// 万一放不了,需要保证会真正停止
			time.AfterFunc(time.Second*120, func() {
				if IsPlayWeather {
					Stop()
				}
			})
			isStopAlarm = false
		} else {
			// 没有天气播报，直接结束闹钟
			isStopAlarm = true
		}
	}
	// 真正的结束闹钟
	if isStopAlarm {
		IsPlayWeather = false
		if conf.Cfg.MuteWhenStop {
			SetVol("0")
		} else {
			SetVol(conf.Cfg.VolDefault)
		}
		PrevUrl = ""
		if conf.AppProto() {
			app.Send("ALARMSTOP")
		}
	} else if conf.Cfg.MuteWhenStop {
		SetVol("0")
	}
	IsStop = true
}

// 设置音量
func SetVol(per string) {
	log.Println("设置音量", per, "%")
	if conf.IsApp {
		app.SendLocal("VOL " + per)
		if v, err := strconv.Atoi(per); err == nil {
			setNowVol(v)
		}
		return
	}
	if err := setPlatformVolume(per); err != nil {
		log.Println("设置音量失败", err)
		return
	}
	// 本地音量改成功后记下来：lvgl 模式要让外壳回显，暂停恢复也要用
	if v, err := strconv.Atoi(per); err == nil {
		setNowVol(v)
	}
}

// 暂停 闹钟时重定向到停止
func Pause() {
	if IsStop || IsPaused {
		return
	}
	if IsAlarm || IsPlayWeather {
		Stop()
		return
	}
	IsPaused = true
	notePause()
	if conf.AppProto() {
		app.Send("PAUSE")
	}
	if !conf.IsApp {
		if err := pausePlatformPlayback(); err != nil {
			log.Println("暂停播放失败", err)
		}
	}
}

// 恢复 未播放时重定向到1key
func Resume() {
	if IsStop {
		Me1Key()
		return
	}
	if !IsPaused {
		return
	}
	IsPaused = false
	noteResume()
	// 继续播放也是"开始出声"，同样把这一轮收掉
	notifyPlaybackStart()
	if conf.AppProto() {
		app.Send("RESUME")
	}
	if !conf.IsApp {
		if err := resumePlatformPlayback(); err != nil {
			log.Println("恢复播放失败", err)
		}
	}
}

func VolUp() {
	if conf.AppProto() {
		app.Send("VOLP")
	}
	if conf.IsApp {
		setNowVol(NowVol + 1)
		return
	}
	if err := changePlatformVolume("5%+"); err != nil {
		log.Println("增加音量失败", err)
		return
	}
	setNowVol(NowVol + 5)
}

func VolDown() {
	if conf.AppProto() {
		app.Send("VOLM")
	}
	if conf.IsApp {
		setNowVol(NowVol - 1)
		return
	}
	if err := changePlatformVolume("5%-"); err != nil {
		log.Println("降低音量失败", err)
		return
	}
	setNowVol(NowVol - 5)
}

// 去重
func filterList(in, filter []string) []string {
	filterMap := make(map[string]struct{})
	for _, id := range filter {
		filterMap[id] = struct{}{}
	}
	var out []string
	for _, id := range in {
		if _, exists := filterMap[id]; !exists {
			out = append(out, id)
		}
	}
	return out
}

func filterListHasCache(in []string) []string {
	filterMap := make(map[string]struct{})
	files, err := os.ReadDir(conf.Cfg.SavePath)
	if err != nil {
		fmt.Println("读取缓存目录出错:", err)
		return []string{}
	}
	for _, file := range files {
		// 文件名是缓存主名，带平台前缀
		filterMap[strings.SplitN(file.Name(), ".", 2)[0]] = struct{}{}
	}
	var out []string
	for _, id := range in {
		// 各平台缓存文件名不同，统一用 CacheBase 换算
		if _, exists := filterMap[nemusic.CacheBase(id)]; exists {
			out = append(out, id)
		}
	}
	return out
}

// 播放闹钟音乐 时间到时调用
func PlayAlarm() {
	app.Send("ECHO 闹钟")
	if SkipAlarm > 0 {
		SkipAlarm--
		log.Println("跳过闹钟")
		return
	}
	IsAlarm = true
	if conf.AppProto() {
		app.Send("ALARM")
	}
	SetVol(conf.Cfg.VolAlarm)
	// 预下载天气信息
	go DownWeather()
	PlayList = []string{}
	isFM := nemusic.IsFMID(conf.Cfg.NePlayListId)
	isFMPlaylist = isFM
	fmAlarmFallback = isFM
	if strings.HasPrefix(conf.Cfg.NePlayListId, "http") {
		log.Println("闹钟歌单配置的是URL，播放", conf.Cfg.NePlayListId)
		clearFM()
		PlayUrl(conf.Cfg.NePlayListId)
		return
	}
	ids, fmNames, _, isCache := nemusic.PlayList(conf.Cfg.NePlayListId)
	// 定时停止闹钟
	StopUnix = time.Now().Unix() + int64(conf.Cfg.AlarmTime*60)
	if len(ids) == 0 {
		// 兜底
		log.Println("获取不到歌单，播放默认歌曲")
		clearFM()
		LoopMode = true
		PlayUrl("http://127.0.0.1" + conf.Port + "/music.mp3")
		return
	} else {
		if isCache {
			// 放的是缓存，那要筛选出缓存有的
			ids = filterListHasCache(ids)
			log.Println("使用缓存，可播放", len(ids))
			if len(ids) == 0 {
				log.Println("没有可用缓存，播放默认歌曲")
				LoopMode = true
				PlayUrl("http://127.0.0.1" + conf.Port + "/music.mp3")
				return
			}
		}
		// 私人FM是无限列表，不会放完，跳过去重/重置，只管记录已播放
		if !isFM {
			// 放完一次了 重置
			if len(conf.Cfg.NePlayed)+1 >= len(ids) {
				log.Println("闹钟歌单，共", len(ids), "，重置已播放")
				conf.Cfg.NePlayed = []string{}
			} else {
				log.Println("闹钟歌单，共", len(ids), "，已播放", len(conf.Cfg.NePlayed))
				ids = filterList(ids, conf.Cfg.NePlayed)
				if len(ids) == 0 {
					log.Println("虽然不知道为什么但是为空了，播放默认歌曲")
					conf.Cfg.NePlayed = []string{}
					clearFM()
					LoopMode = true
					PlayUrl("http://127.0.0.1" + conf.Port + "/music.mp3")
					return
				}
			}
		}
		rand.Seed(time.Now().UnixNano())
		if isFM && len(fmNames) == len(ids) {
			rand.Shuffle(len(ids), func(i, j int) {
				ids[i], ids[j] = ids[j], ids[i]
				fmNames[i], fmNames[j] = fmNames[j], fmNames[i]
			})
		} else {
			rand.Shuffle(len(ids), func(i, j int) {
				ids[i], ids[j] = ids[j], ids[i]
			})
		}
		// 万一歌单里的歌曲都放不了呢。FM 的兜底留到下一批取不到时再放，
		// 否则会插在两批中间。
		if isFM {
			PlayList = append([]string(nil), ids...)
		} else {
			PlayList = append(ids, "http://127.0.0.1"+conf.Port+"/music.mp3")
		}
		// 普通闹钟歌单有筛选和随机，名字列表对不上，清空交给回退文案；
		// FM 的名字是接口自带的，跟着一起打乱就能直接显示
		if isFM {
			PlayNames = fmNames
		} else {
			PlayNames = nil
		}
		if len(PlayList) == 0 {
			// 你该不是在拿咩咩寻开心吧
			log.Println("这歌单没一首能放的！你该不是在拿咩咩寻开心吧！")
			LoopMode = true
			PlayList = append(PlayList, "http://127.0.0.1"+conf.Port+"/music.mp3")
		}
		conf.Save()
		Next()
	}
}

// 是网络地址还是本地文件，本地文件不该走下载逻辑
func isNetworkURL(url string) bool {
	return strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://")
}

// 下载文件 细想一下之前为什么之前要写个curl，直接用http咩不更好
func downloadFile(url string, filename string) error {
	var err error
	for i := 0; i < 5; i++ {
		resp, e := httpme.GetStream(url)
		if e != nil {
			err = e
		} else if resp.R.StatusCode != 200 {
			err = fmt.Errorf("HTTP %s", resp.R.Status)
			resp.R.Body.Close()
		} else {
			file, e := os.Create(filename)
			if e != nil {
				resp.R.Body.Close()
				return e
			}
			_, err = io.Copy(file, resp.R.Body)
			resp.R.Body.Close()
			if closeErr := file.Close(); err == nil {
				err = closeErr
			}
			if err == nil {
				return nil
			}
			os.Remove(filename)
		}
		log.Println("下载文件失败，重试中", err)
		if i < 4 {
			time.Sleep(time.Second * 10)
		}
	}
	return err
}

// beep库 win 和linux alsa可以用 android不行
// func BeepPlayUrl(url string) {
// 	request, err := http.NewRequest("GET", url, nil)
// 	if err != nil {
// 		log.Println(err)
// 	}
// 	client := &http.Client{}
// 	response, err := client.Do(request)
// 	if err != nil {
// 		log.Println(err)
// 	}
// 	defer response.Body.Close()
// 	// 读取文件流播放
// 	streamer, format, err := mp3.Decode(response.Body)
// 	if err != nil {
// 		log.Println(err)
// 	}
// 	defer streamer.Close()
// 	speaker.Init(format.SampleRate, format.SampleRate.N(time.Second/10))
// 	app.Send("music length :", streamer.Len())
// 	speaker.Play(streamer)
// 	select {}
// }

// Linux 优先使用直接 ALSA，没有时回退到 aplay/tinyplay；命令行指定播放器时沿用指定值。
func UnixPlayUrl(url string) {
	log.Println("start play:" + url)
	if NowUrl != url {
		return
	}
	cancelPlatformPlayback()
	killUnixCmd()
	if usePCMPlayer() {
		if err := pcmURL(url); err != nil {
			if !IsStop && NowUrl == url {
				log.Println(ShellPlayer+" error:", err)
				// 放不出来就跳下一首，单曲循环时不重试，免得原地打转
				if !LoopMode {
					Next()
				}
			}
			return
		}
		if !IsStop && NowUrl == url || IsPlayWeather {
			log.Println("end play:" + url)
			Next()
		}
		return
	}
	pwd, _ := os.Getwd()
	var err error
	var cmd *exec.Cmd
	if strings.Contains(ShellPlayer, "meMp3Player") {
		// 使用 咩MP3播放器 的时候，无需下载，直接播放音频流
		log.Println("shell: ", ShellPlayer, url)
		cmd = exec.Command(ShellPlayer, url)
	} else if !isNetworkURL(url) {
		// 本地文件直接交给播放器，不用走 downloadFile 去 HTTP 拉
		SetDurationMs(probeMP3File(url))
		log.Println("shell: ", ShellPlayer, url)
		cmd = exec.Command(ShellPlayer, url)
	} else {
		err = downloadFile(url, pwd+"/play.mp3")
		if err != nil {
			log.Println("download error:" + err.Error())
			return
		}
		SetDurationMs(probeMP3File(pwd + "/play.mp3"))

		log.Println("shell: ", ShellPlayer, pwd+"/play.mp3")
		cmd = exec.Command(ShellPlayer, pwd+"/play.mp3")
	}
	err = startUnixCmd(cmd)
	if err != nil {
		log.Println("run " + ShellPlayer + " error:" + err.Error())
		return
	}
	err = cmd.Wait()
	clearUnixCmd(cmd)
	if err != nil {
		log.Println("wait", ShellPlayer, " error:"+err.Error())
		// 还是当前这首说明真放不出来，跳过；被切歌打断的不要动
		if !IsStop && NowUrl == url && !LoopMode {
			Next()
		}
		return
	}
	if !IsStop && NowUrl == url || IsPlayWeather {
		// 相等说明不是被外部中断是放完了或者类似mac的open那样不阻塞的
		// time.Sleep(time.Second)
		// os.Remove("play.mp3")
		// // err = os.Remove("play.mp3")
		// // for err != nil {
		// // 	// 文件被占用即为正在播放
		// // 	time.Sleep(time.Second)
		// // 	err = os.Remove("play.mp3")
		// // }
		// 不删吧留着吧不差这点存储空间
		log.Println("end play:" + url)
		Next()
	}
}

func startUnixCmd(cmd *exec.Cmd) error {
	unixCmdMu.Lock()
	defer unixCmdMu.Unlock()
	if err := cmd.Start(); err != nil {
		return err
	}
	UnixCmd = cmd
	return nil
}

func signalUnixCmd(sig os.Signal) error {
	unixCmdMu.Lock()
	defer unixCmdMu.Unlock()
	if UnixCmd == nil || UnixCmd.Process == nil {
		return nil
	}
	return UnixCmd.Process.Signal(sig)
}

func killUnixCmd() {
	unixCmdMu.Lock()
	cmd := UnixCmd
	UnixCmd = nil
	unixCmdMu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Signal(syscall.SIGINT)
	_ = cmd.Process.Kill()
}

func clearUnixCmd(cmd *exec.Cmd) {
	unixCmdMu.Lock()
	defer unixCmdMu.Unlock()
	if UnixCmd == cmd {
		UnixCmd = nil
	}
}

// 不太行 于是写了个app
// func AndroidPlayUrl(url string) {
// 	cmd := exec.Command("curl -L -k " + url + " > /sdcard/1.mp3")
// 	err := cmd.Start()
// 	if err != nil {
// 		log.Println("run curl error:" + err.Error())
// 		// return
// 	}
// 	err = cmd.Wait()
// 	if err != nil {
// 		log.Println("wait curl error:" + err.Error())
// 		// return
// 	}
// 	cmd = exec.Command("am start -a android.intent.action.VIEW -t audio/mp3 -d \"file:///sdcard/1.mp3\"")
// 	err = cmd.Start()
// 	if err != nil {
// 		log.Println("run am error:" + err.Error())
// 		return
// 	}
// 	err = cmd.Wait()
// 	if err != nil {
// 		log.Println("wait am error:" + err.Error())
// 		return
// 	}
// }
