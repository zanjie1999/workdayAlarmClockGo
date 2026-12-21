//go:build linux && !app && (!cgo || !alsa)

package xiaozhi

import "errors"

// openWomicALSACapture48k 非 ALSA 构建不会走到（useBuiltinALSA 为 false），占位保证编译。
func openWomicALSACapture48k(string, func(string)) (captureSource, error) {
	return nil, errors.New("内置 ALSA 未启用")
}
