//go:build !linux || app

package xiaozhi

// StartWoMic 非 Linux 或 Android App 形态不提供本机 WO Mic 服务
// （Android 端由 App 的 Kotlin 实现负责）。
func StartWoMic(WoMicOptions) error { return ErrUnavailable }

// StopWoMic 空实现。
func StopWoMic() {}
