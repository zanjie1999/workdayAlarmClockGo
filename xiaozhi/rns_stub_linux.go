//go:build linux && !app && (!cgo || !alsa)

package xiaozhi

import (
	"context"
	"errors"
)

type wakeWatcher struct{}

func rnsWakeAvailable() bool { return false }
func startWakeWatcher(context.Context, func(string), func(), bool) *wakeWatcher {
	return &wakeWatcher{}
}
func (*wakeWatcher) Stop() {}
func stopFrontEndServer()  {}
func rnsAvailable() bool   { return false }
func startRNSCapture(func([]int16, float64), func(string)) error {
	return errors.New("RNS 四麦前端仅支持 ALSA/cgo 构建")
}
func stopRNSCapture() {}
