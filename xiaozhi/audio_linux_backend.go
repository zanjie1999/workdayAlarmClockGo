//go:build linux && !app

package xiaozhi

import (
	"path/filepath"

	"workdayAlarmClock/player"
)

// 小智的音频后端跟着启动时指定的播放器走，和主播放器保持一致：
//   - 内置 ALSA 构建、且没指定别的播放器（ShellPlayer == "alsa"）：用内置 ALSA
//   - 指定了 aplay / tinyplay 之类：播放走指定的播放器，录音走 arecord / tinycap
//
// 内置 ALSA 的构造函数只有 cgo+alsa 构建里才有，那边在 init 里把下面两个钩子填上；
// 没有它的构建它们是 nil，自然全走外部命令。选择逻辑只留这一份。

// playbackSink TTS 播放。
type playbackSink interface {
	Play(pcm []int16, rate int) error
	Flush()
	Pending() int
	Close()
}

// captureSource 麦克风采集。
type captureSource interface {
	start(onFrame func([]int16))
	close()
	Backend() string
	Channels() int
}

var (
	alsaSinkFactory    func(device string, logf func(string)) playbackSink
	alsaCaptureFactory func(device string, logf func(string)) (captureSource, error)
)

// useBuiltinALSA 只有"有内置 ALSA + 启动时没指定别的播放器"才走内置实现。
func useBuiltinALSA() bool {
	return alsaSinkFactory != nil && filepath.Base(player.ShellPlayer) == "alsa"
}

func newPlaybackSink(device string, logf func(string)) playbackSink {
	if useBuiltinALSA() {
		return alsaSinkFactory(device, logf)
	}
	return newExecSink(device, logf)
}

func openCapture(device string, logf func(string)) (captureSource, error) {
	if useBuiltinALSA() {
		return alsaCaptureFactory(device, logf)
	}
	c, err := openExecCapture(device, logf)
	if err != nil {
		return nil, err
	}
	return c, nil
}

func defaultAudioBackend() string {
	if useBuiltinALSA() {
		return "alsa"
	}
	return "arecord"
}
