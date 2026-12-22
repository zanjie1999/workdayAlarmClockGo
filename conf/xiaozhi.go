package conf

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
)

// 小智（xiaozhi）语音助手的配置，对应 json 里的 xiaozhi 字段。
//
// 默认关闭：这是可选功能，关着的时候它不占内存也不占麦克风。
// 公共行为与 Android 端的 XiaozhiConfig 对齐，并保留 Go/Linux 设备专属选项。
type XiaozhiSettings struct {
	// Enabled 总开关，开启后后台自动连接并监听
	Enabled bool `json:"enabled"`
	// WsUrl WebSocket 地址，页面里给用户填的就是这个；填了 Token 就直接连它
	WsUrl string `json:"wsUrl"`
	// Token 手动指定时的鉴权 token，正常由 OTA 下发
	Token string `json:"token"`
	// DeviceMac 设备身份，服务端按它认设备；空表示还没生成
	DeviceMac string `json:"deviceMac"`
	// ClientId 客户端身份，同样是首次生成后固定
	ClientId string `json:"clientId"`
	// AutoContinue 一轮说完后自动继续听，直到静默超时
	AutoContinue bool `json:"autoContinue"`
	// SilenceTimeoutMs 静默多久结束会话（毫秒）
	SilenceTimeoutMs int `json:"silenceTimeoutMs"`
	// PauseMedia 会话期间暂停正在放的音乐，避免外放糊住麦克风
	PauseMedia bool `json:"pauseMedia"`
	// AutoGain 上行自动增益：裸麦电平偏低时按说话段的响度补增益，压住忽大忽小。
	// 采集帧的统一处理层，在唤醒和上行之前生效
	AutoGain bool `json:"autoGain"`
	// WakeEnabled 语音唤醒开关；关掉后只能手动开始会话
	WakeEnabled bool `json:"wakeEnabled"`
	// WoMicEnabled WO Mic 麦克风兼容服务（Linux 本机 8125 端口，官方电脑客户端可当麦克风用）
	WoMicEnabled bool `json:"womicEnabled"`
	// WoMicAutoGain WoMic 兜底采集的自动增益，独立于小智的自动增益
	WoMicAutoGain bool `json:"womicAutoGain"`
	// DisableWakeDuringPlayback 播放音乐时暂停四麦前端，暂停或停止后恢复
	DisableWakeDuringPlayback bool `json:"disableWakeDuringPlayback"`
	// TalkInterrupt 播报中检测到有人说话就打断，重新聆听
	TalkInterrupt bool `json:"talkInterrupt"`
	// SmartTrigger 触发智能启停：/ai、语音 ai、stop 键按会话状态决定动作——
	// 待机时开始一轮，聆听时结束这一轮，其他状态打断。
	// 不影响语音唤醒词那条路，它的行为始终是待机开始、会话中打断。
	SmartTrigger bool `json:"smartTrigger"`
}

const (
	XiaozhiOtaDefault = "https://api.tenclass.net/xiaozhi/ota/"
	XiaozhiWsDefault  = "wss://api.tenclass.net/xiaozhi/v1/"
	// XiaozhiWakeWord 唤醒词固定为"小度小度"：用的是音箱自带的模型，不能改
	XiaozhiWakeWord    = "小度小度"
	XiaozhiDevLanguage = "zh-CN"
)

// 会话行为固定值：对外不开放，跟 Android 的默认值保持一致
const (
	// XiaozhiMode 会话模式，官方协议里的 auto
	XiaozhiMode = "auto"
)

// DefaultXiaozhi 默认配置：关闭、走官方服务器、自动模式。
func DefaultXiaozhi() XiaozhiSettings {
	return XiaozhiSettings{
		Enabled:                   false,
		WsUrl:                     XiaozhiWsDefault,
		Token:                     "",
		DeviceMac:                 "",
		ClientId:                  "",
		AutoContinue:              true,
		SilenceTimeoutMs:          8000,
		PauseMedia:                true,
		AutoGain:                  true,
		WakeEnabled:               false,
		WoMicEnabled:              false,
		WoMicAutoGain:             false,
		DisableWakeDuringPlayback: false,
		TalkInterrupt:             false,
		SmartTrigger:              false,
	}
}

// NormalizeXiaozhi 只做格式归一化，不替缺失字段补默认值——
// 这是新功能，配置由 DefaultXiaozhi 生成，没有旧配置要兼容。
func NormalizeXiaozhi(x XiaozhiSettings) XiaozhiSettings {
	out := x

	out.WsUrl = NormalizeXiaozhiWsUrl(x.WsUrl)
	out.DeviceMac = NormalizeXiaozhiMac(x.DeviceMac)
	out.Token = strings.TrimSpace(x.Token)
	out.ClientId = strings.TrimSpace(x.ClientId)
	return out
}

// NormalizeXiaozhiWsUrl 照 Android 的 normalizeWsUrl：
// http(s) 换成 ws(s)，没写协议头按 wss，主机后没有路径就补个斜杠。
// ws 地址是用户唯一要填的服务端地址，空值时回落到官方默认。
func NormalizeXiaozhiWsUrl(raw string) string {
	url := strings.TrimSpace(raw)
	if url == "" {
		return XiaozhiWsDefault
	}
	lower := strings.ToLower(url)
	switch {
	case strings.HasPrefix(lower, "https://"):
		url = "wss://" + url[len("https://"):]
	case strings.HasPrefix(lower, "http://"):
		url = "ws://" + url[len("http://"):]
	case strings.HasPrefix(lower, "wss://"), strings.HasPrefix(lower, "ws://"):
	default:
		url = "wss://" + url
	}
	if i := strings.Index(url, "://"); i >= 0 {
		if !strings.Contains(url[i+3:], "/") {
			url += "/"
		}
	}
	return url
}

// NormalizeXiaozhiMac 统一成小写冒号分隔；为空则返回空（由 EnsureXiaozhiIdentity 生成）。
func NormalizeXiaozhiMac(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	v = strings.ReplaceAll(v, "-", ":")
	return v
}

// NewXiaozhiMac 生成一个随机 MAC 当设备身份：
// 首字节置本地管理位、清组播位，保证是合法的单播本地地址。
// 不读真实网卡——读不到，而且同一台机器刷两次固件会撞车。
func NewXiaozhiMac() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "02:00:00:00:00:01"
	}
	b[0] = (b[0] & 0xFC) | 0x02
	return fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x", b[0], b[1], b[2], b[3], b[4], b[5])
}

// NewXiaozhiClientID 生成一个随机 UUID v4 当客户端身份。
func NewXiaozhiClientID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "00000000-0000-4000-8000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// EnsureXiaozhiIdentity 保证设备身份存在，缺失就生成并写回配置。
// 身份必须稳定，否则每次连接都会被服务端当成一台新设备，配对码也会变。
func EnsureXiaozhiIdentity() bool {
	changed := false
	if NormalizeXiaozhiMac(Cfg.Xiaozhi.DeviceMac) == "" {
		Cfg.Xiaozhi.DeviceMac = NewXiaozhiMac()
		changed = true
	}
	if Cfg.Xiaozhi.ClientId == "" {
		Cfg.Xiaozhi.ClientId = NewXiaozhiClientID()
		changed = true
	}
	if changed {
		Save()
	}
	return changed
}
