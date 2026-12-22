package xiaozhi

// WoMicDefaultPort WO Mic 协议默认控制端口（TCP 控制 + UDP 音频都尽量用它）
const WoMicDefaultPort = 8125

// WoMicOptions WO Mic 兼容服务启动参数。
type WoMicOptions struct {
	// Port 控制端口，<=0 用 WoMicDefaultPort
	Port int
	// InputDevice 兜底采集用的 ALSA / arecord 设备名，空用 default
	InputDevice string
	// AutoGain 兜底采集的自动增益，独立于小智的自动增益
	AutoGain bool
}
