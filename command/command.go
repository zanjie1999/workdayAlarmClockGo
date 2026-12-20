// Package command 是播放器与闹钟的命令入口。
//
// go shellInput() 从 stdin 读的、Android 通过管道写进来的、小智语音通过 MCP 下发的，
// 走的都是这里的同一套实现——三边行为必须一致，所以逻辑只能有一份。
package command

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"workdayAlarmClock/alarm"
	"workdayAlarmClock/app"
	"workdayAlarmClock/conf"
	"workdayAlarmClock/nemusic"
	"workdayAlarmClock/player"
)

var (
	aiWake func() bool
	aiStop func()
)

// SetAIHandlers 注册小智动作，避免 command 与 xiaozhi 形成循环依赖。
func SetAIHandlers(wake func() bool, stop func()) {
	aiWake = wake
	aiStop = stop
}

// 语音下发的命令白名单，和 Android 端 XiaozhiPlayerCommands 完全一致。
//
// 必须白名单：模型的输出等于外部输入，放任它随便拼字符串就等于把整台设备的
// 控制权交出去（`rm`、`touch`、`exit` 这些 shell 命令只留在本地 shell 里）。
const (
	maxStopMinutes      = 1440
	maxIDLength         = 64
	maxURLLength        = 2048
	maxAlarmTypesLength = 64
	maxKeywordLength    = 64
)

// Parse 校验并归一化一条语音命令。第二个返回值 false 表示不认识，不下发。
func Parse(raw string) (string, bool) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "", false
	}
	parts := strings.FieldsFunc(text, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	if len(parts) == 0 {
		return "", false
	}
	keyword := strings.ToLower(parts[0])

	switch keyword {
	case "1key", "pause", "resume", "volp", "volm", "next", "prev", "alarmlist", "nowplay", "ai", "aistop", "like":
		if len(parts) != 1 {
			return "", false
		}
		return keyword, true

	case "stop":
		switch len(parts) {
		case 1:
			return "stop", true
		case 2:
			minutes, err := strconv.Atoi(parts[1])
			if err != nil || minutes < 1 || minutes > maxStopMinutes {
				return "", false
			}
			return "stop " + strconv.Itoa(minutes), true
		}
		return "", false

	case "vol":
		if len(parts) != 2 {
			return "", false
		}
		value, err := strconv.Atoi(parts[1])
		if err != nil || value < 1 || value > 100 {
			return "", false
		}
		return "vol " + strconv.Itoa(value), true

	case "playmusic", "playlist":
		if len(parts) != 2 || !isSafeID(parts[1]) {
			return "", false
		}
		return keyword + " " + parts[1], true

	case "play":
		if len(parts) != 2 || !isHTTPURL(parts[1]) {
			return "", false
		}
		return "play " + parts[1], true

	case "search":
		// 关键词是模型给的任意文本，只限长度、挡掉控制字符，剩下原样交给搜索接口
		keyword, ok := normalizeKeyword(strings.Join(parts[1:], " "))
		if !ok {
			return "", false
		}
		return "search " + keyword, true

	case "wol":
		mac, ok := normalizeKeyword(strings.Join(parts[1:], ""))
		if !ok {
			return "", false
		}
		return "wol " + mac, true

	case "alarmadd", "alarmdel":
		if len(parts) != 3 {
			return "", false
		}
		hhmm, ok := normalizeAlarmTime(parts[1])
		if !ok {
			return "", false
		}
		types, ok := normalizeAlarmTypes(parts[2])
		if !ok {
			return "", false
		}
		return keyword + " " + hhmm + " " + types, true
	}
	return "", false
}

// normalizeAlarmTime 归一化成 4 位 HHmm，顺手吃掉 07:30 这种写法。
func normalizeAlarmTime(s string) (string, bool) {
	digits := strings.NewReplacer(":", "", "：", "").Replace(s)
	if len(digits) != 4 {
		return "", false
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return "", false
		}
	}
	return digits, true
}

// normalizeAlarmTypes 只查字符，具体取值（1-11 / 月日）交给 alarm 包判断。
func normalizeAlarmTypes(s string) (string, bool) {
	if s == "" || len(s) > maxAlarmTypesLength {
		return "", false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && c != ',' {
			return "", false
		}
	}
	return s, true
}

// normalizeKeyword 搜索关键词：空、超长、带控制字符都不收
func normalizeKeyword(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" || len([]rune(s)) > maxKeywordLength {
		return "", false
	}
	for _, c := range s {
		if c < 0x20 || c == 0x7f {
			return "", false
		}
	}
	return s, true
}

// isSafeID 歌曲/歌单 id 只允许字母数字和 _ -，挡住能拼出第二条命令的东西。
func isSafeID(id string) bool {
	if id == "" || len(id) > maxIDLength {
		return false
	}
	for _, c := range id {
		ok := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

func isHTTPURL(url string) bool {
	if len(url) > maxURLLength {
		return false
	}
	lower := strings.ToLower(url)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return false
	}
	for _, c := range url {
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			return false
		}
	}
	return true
}

// Run 执行一条命令，返回一句给调用方看的结果；返回空串表示不认识这条命令。
//
// 输出的副作用（app.Send / 打印）和以前 shell 里的行为一模一样，
// 只是额外把结果文本返回出去，好让语音那边能回一句话。
func Run(cmd string) string {
	switch cmd {
	case "stop":
		// 天气播报期间 IsStop 也是 true，但那会儿确实在出声，该停天气不是唤醒小智
		if player.IsStop && !player.IsPlayWeather && aiWake != nil && aiWake() {
			return "已唤醒小智"
		}
		player.Stop()
		return "已停止播放"
	case "ai":
		if aiWake != nil && aiWake() {
			return "已唤醒小智"
		}
		return "小智未启用或启动失败"
	case "aistop":
		if aiStop != nil {
			aiStop()
		}
		return "已停止小智"
	case "pause":
		player.Pause()
		return "已暂停"
	case "resume":
		player.Resume()
		return "已继续播放"
	case "volp":
		player.VolUp()
		return "音量已加大"
	case "volm":
		player.VolDown()
		return "音量已减小"
	case "next":
		app.Send(player.NextN(1))
		return "已切到下一首"
	case "prev":
		app.Send(player.Prev())
		return "已切回上一首"
	case "1key":
		app.Send(player.Me1Key())
		return "开始播放默认歌单"
	case "play":
		// 没有参数时：没在播就一键播放，暂停了就继续，否则暂停
		if player.IsStop {
			player.Me1Key()
			return "开始播放"
		}
		if player.IsPaused {
			player.Resume()
			return "已继续播放"
		}
		player.Pause()
		return "已暂停"
	case "alarmlist":
		out := alarm.ListJSON()
		app.SendLocal(out)
		return out
	case "nowplay":
		if player.IsStop {
			app.SendLocal("当前没有播放")
			return "当前没有播放"
		}
		out := "正在播放: " + player.NowPlaying
		app.SendLocal(out)
		return out
	case "like":
		// 收藏当前这首：没有正在播的歌（或放的是本地文件/链接）就没法收藏
		id := player.NowId
		if id == "" {
			return "当前没有正在播放的歌曲"
		}
		if err := nemusic.Like(id, player.NowPlaying); err != nil {
			return "收藏失败: " + err.Error()
		}
		if player.NowPlaying != "" {
			return "已收藏 " + player.NowPlaying
		}
		return "已收藏"
	}

	switch {
	case strings.HasPrefix(cmd, "qlist"):
		// qlist <rev> <start>：外壳拉待播放列表一页（固定 15 条），回复走 stdout
		// QLIST <rev> <first> <total> / QITEM <index> <name...> ×≤15 / QEND <rev>
		fields := strings.Fields(cmd)
		rev, start := 0, 0
		if len(fields) > 1 {
			rev, _ = strconv.Atoi(fields[1])
		}
		if len(fields) > 2 {
			start, _ = strconv.Atoi(fields[2])
		}
		player.QueuePipeReplyList(rev, start)
		return "ok"
	case strings.HasPrefix(cmd, "qjump"):
		// qjump <rev> <index>：点了待播放列表里绝对下标 index 的那一行
		fields := strings.Fields(cmd)
		ok := false
		if len(fields) > 2 {
			rev, err1 := strconv.Atoi(fields[1])
			index, err2 := strconv.Atoi(fields[2])
			if err1 == nil && err2 == nil {
				ok = player.QueueJump(rev, index)
			}
		}
		rev, first, total := player.QueueState()
		state := strconv.Itoa(rev) + " " + strconv.Itoa(first) + " " + strconv.Itoa(total)
		if ok {
			app.SendLocal("QJUMP OK " + state)
		} else {
			app.SendLocal("QJUMP FAIL " + state)
		}
		return "ok"
	case strings.HasPrefix(cmd, "play "):
		player.ClearFM()
		player.ClearQueueCurrent()
		player.PlayUrl(cmd[5:])
		return "开始播放链接"
	case strings.HasPrefix(cmd, "vol "):
		player.SetVol(cmd[4:])
		return "音量已设为 " + cmd[4:]
	case strings.HasPrefix(cmd, "playlist "):
		out := player.PlayNePlaylist(cmd[9:], false)
		fmt.Println("播放歌单", out)
		return "开始播放歌单"
	case strings.HasPrefix(cmd, "playmusic "):
		player.PlayNeMusic(cmd[10:], false)
		return "开始播放歌曲"
	case strings.HasPrefix(cmd, "search "):
		out := player.PlaySearch(cmd[7:])
		fmt.Println(out)
		return out
	case strings.HasPrefix(cmd, "stop "):
		minF, err := strconv.ParseFloat(cmd[5:], 64)
		if err != nil {
			return "定时停止需要分钟数"
		}
		if minF > 0 {
			player.StopUnix = time.Now().Unix() + int64(minF*60)
			out := "将在 " + cmd[5:] + " 分钟后停止播放"
			fmt.Println(out)
			return out
		}
		player.StopUnix = 0
		return "已取消定时停止"
	case strings.HasPrefix(cmd, "wol "):
		mac := strings.TrimSpace(cmd[4:])
		out := "已广播唤醒包 " + mac
		if err := SendWOL(mac); err != nil {
			out = "唤醒失败: " + err.Error()
		}
		fmt.Println(out)
		return out
	case strings.HasPrefix(cmd, "alarmadd "):
		hhmm, typeS := alarm.Args(cmd[9:])
		if !alarm.Add(hhmm, typeS) {
			return "闹钟参数不合法"
		}
		return "已添加闹钟 " + hhmm
	case strings.HasPrefix(cmd, "alarmdel "):
		hhmm, typeS := alarm.Args(cmd[9:])
		if !alarm.DelTypes(hhmm, typeS) {
			return "闹钟不存在或类型对不上"
		}
		return "已删除闹钟 " + hhmm
	}
	return ""
}

// wol网络唤醒
func SendWOL(mac string) error {
	hw, err := net.ParseMAC(mac)
	if err != nil || len(hw) != 6 {
		return fmt.Errorf("MAC地址不合法")
	}
	packet := append(bytes.Repeat([]byte{0xff}, 6), bytes.Repeat(hw, 16)...)
	if app.WolBroadcastAddr == nil {
		app.Init()
	}
	conn, err := net.DialUDP("udp", nil, app.WolBroadcastAddr)
	if err != nil {
		app.Init()
		return fmt.Errorf("无法连接广播地址: %v", err)
	}
	defer conn.Close()
	_, err = conn.Write(packet)
	if err != nil {
		return fmt.Errorf("发送唤醒包失败: %v", err)
	}
	return nil
}

// Status 设备状态，一行紧凑 JSON，直接当 MCP 工具结果返回。
// 键名和 Android 端 deviceStatusJson 一致；读不到的字段给 -1。
func Status() string {
	battery := -1
	charging := false
	if raw, err := os.ReadFile("/sys/class/power_supply/battery/capacity"); err == nil {
		if v, perr := strconv.Atoi(strings.TrimSpace(string(raw))); perr == nil {
			battery = v
		}
	}
	if raw, err := os.ReadFile("/sys/class/power_supply/battery/status"); err == nil {
		s := strings.ToLower(strings.TrimSpace(string(raw)))
		charging = s == "charging" || s == "full"
	}

	screen := "off"
	brightness := -1
	if raw, err := os.ReadFile("/sys/class/backlight/pwm-backlight.0/brightness"); err == nil {
		if v, perr := strconv.Atoi(strings.TrimSpace(string(raw))); perr == nil {
			brightness = v
			if v > 0 {
				screen = "on"
			}
		}
	}

	ip, _ := app.GetLocalIP()

	playing := !player.IsStop && !player.IsPaused

	status := map[string]any{
		"battery":        battery,
		"charging":       charging,
		"screen":         screen,
		"brightness":     brightness,
		"ip":             ip,
		"storageFreeMB":  freeStorageMB(),
		"memFreeMB":      freeMemMB(),
		"cpuCores":       cpuCores(),
		"cpuLoadPercent": cpuLoadPercent(),
		"cpuMaxFreqMHz":  cpuMaxFreqMHz(),
		"time":           time.Now().Format("2006-01-02 15:04") + " " + weekdayCN(time.Now()),
		"playing":        playing,
		"version":        conf.Version,
		"volume":         player.NowVol,
	}
	return jsonLine(status)
}

// ---------------- CPU 状态（MCP 设备状态用） ----------------

var (
	cpuCoresOnce  sync.Once
	cpuCoresValue = -1
	cpuFreqOnce   sync.Once
	cpuFreqValue  = -1
)

// cpuLoadPercent 最近一秒的 CPU 占用百分比：当场读两次 /proc/stat（中间 sleep 1 秒）算差值。
func cpuLoadPercent() int {
	lastTotal, lastBusy, ok := readCPUTimes()
	if !ok {
		return -1
	}
	time.Sleep(time.Second)
	total, busy, ok := readCPUTimes()
	// 计数器回绕时 busy 可能变小，这种差值不能拿来算
	if !ok || total <= lastTotal || busy < lastBusy {
		return -1
	}
	return int((busy - lastBusy) * 100 / (total - lastTotal))
}

// readCPUTimes 读 /proc/stat 第一行 → 总时间、忙时间（jiffies，只看差值）。
// 只取到第 8 列（steal），guest/guest_nice 已经算在 user/nice 里，再加会重复。
func readCPUTimes() (total, busy uint64, ok bool) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0, false
	}
	line := string(raw)
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	fields := strings.Fields(line)
	if len(fields) < 5 || fields[0] != "cpu" {
		return 0, 0, false
	}
	var sum, idle uint64
	for i := 1; i < len(fields) && i <= 8; i++ {
		v, _ := strconv.ParseUint(fields[i], 10, 64)
		sum += v
		if i == 3 || i == 4 { // idle + iowait
			idle += v
		}
	}
	if sum == 0 {
		return 0, 0, false
	}
	return sum, sum - idle, true
}

// cpuCores 物理核数：/sys/devices/system/cpu/present，读不到退 runtime.NumCPU。
func cpuCores() int {
	cpuCoresOnce.Do(func() {
		if raw, err := os.ReadFile("/sys/devices/system/cpu/present"); err == nil {
			cpuCoresValue = parseCPUList(strings.TrimSpace(string(raw)))
		}
		if cpuCoresValue <= 0 {
			cpuCoresValue = runtime.NumCPU()
		}
	})
	return cpuCoresValue
}

// parseCPUList 解析 "0-3" → 4，"0-1,4-5" → 4，"0" → 1；解析不出来给 -1。
func parseCPUList(raw string) int {
	if raw == "" {
		return -1
	}
	count := 0
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		from, to, isRange := strings.Cut(part, "-")
		if !isRange {
			if _, err := strconv.Atoi(part); err != nil {
				return -1
			}
			count++
			continue
		}
		a, err1 := strconv.Atoi(strings.TrimSpace(from))
		b, err2 := strconv.Atoi(strings.TrimSpace(to))
		if err1 != nil || err2 != nil || b < a {
			return -1
		}
		count += b - a + 1
	}
	if count <= 0 {
		return -1
	}
	return count
}

// cpuMaxFreqMHz 最高主频（MHz）：直接读最后一个核的 cpuinfo_max_freq。
// 大小核的编号是"小核在前、大核在后"，最后一个就是最大核；
// 那个节点没有（部分内核只导出小核的 policy）再往前一个个试，全都没有给 -1。
func cpuMaxFreqMHz() int {
	cpuFreqOnce.Do(func() {
		cores := cpuCores()
		nodes := []string{"cpuinfo_max_freq", "scaling_max_freq"}
		for index := cores - 1; index >= 0; index-- {
			for _, node := range nodes {
				raw, err := os.ReadFile(fmt.Sprintf("/sys/devices/system/cpu/cpu%d/cpufreq/%s", index, node))
				if err != nil {
					continue
				}
				khz, perr := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
				if perr != nil || khz <= 0 {
					continue
				}
				cpuFreqValue = int(khz / 1000)
				return
			}
		}
	})
	return cpuFreqValue
}

// jsonLine 拼一行紧凑 JSON，键按字母序，方便肉眼对比。
func jsonLine(m map[string]any) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Quote(k))
		b.WriteByte(':')
		switch v := m[k].(type) {
		case string:
			b.WriteString(strconv.Quote(v))
		case int:
			b.WriteString(strconv.Itoa(v))
		case bool:
			if v {
				b.WriteString("true")
			} else {
				b.WriteString("false")
			}
		default:
			b.WriteString("null")
		}
	}
	b.WriteByte('}')
	return b.String()
}

func weekdayCN(t time.Time) string {
	return [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}[int(t.Weekday())]
}

// freeMemMB 读 /proc/meminfo 的 MemAvailable（老内核没有就退回 MemFree）。
func freeMemMB() int {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return -1
	}
	var free, avail int
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "MemAvailable:":
			avail, _ = strconv.Atoi(fields[1])
		case "MemFree:":
			free, _ = strconv.Atoi(fields[1])
		}
	}
	kb := avail
	if kb == 0 {
		kb = free
	}
	if kb == 0 {
		return -1
	}
	return kb / 1024
}

// freeStorageMB 取应用目录所在分区的剩余空间。
func freeStorageMB() int {
	return freeSpaceMB(conf.Cfg.SavePath)
}
