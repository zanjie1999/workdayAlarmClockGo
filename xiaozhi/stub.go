//go:build !linux || app

package xiaozhi

import (
	"context"
	"workdayAlarmClock/app"
)

// 这个文件覆盖非 Linux 和 Android App 形态。
// 界面照常能显示设置项，但点开始会直接给出"不可用"，不会静默失败。
// 小智本体不在这里跑：唤醒/停止一律通过管道交给 Android 端处理。

// Available 当前编译形态下功能是否可用。
func Available() bool { return false }

// Running 永远不在运行。
func Running() bool { return false }

// Current 返回一个空状态，页面照常能渲染。
func Current() Status { return Status{State: "idle"} }

// Start 直接返回不可用。
func Start(Options) error { return ErrUnavailable }

// Stop 通过管道让 Android 端停止小智。
func Stop() { app.SendLocal("AISTOP") }

// Trigger 不可用。
func Trigger() bool { return false }

// Wake 通过管道让 Android 端启动小智。
func Wake() bool {
	app.SendLocal("AI")
	return true
}

// HandleStopKey 非 Linux 形态不接管 stop 键。
func HandleStopKey() bool { return false }

// OnPlaybackStart 非 Linux 形态的小智不在本地跑，用不上。
func OnPlaybackStart() {}

// CheckActivation 直接返回不可用。
func CheckActivation(context.Context, Options) (ActivationResult, error) {
	return ActivationResult{}, ErrUnavailable
}
