//go:build linux && !app

package xiaozhi

import (
	"math"
	"time"
)

// 唤醒提示音：880Hz 55ms → 20ms 静音 → 1320Hz 85ms，和 Android 的「咚叮」一致。
const chimeRate = 16000

// WO Mic 电脑端连上后的「嘟」：900Hz / 300ms 单音，和 Android 侧参数一致。
const (
	womicChimeHz = 900.0
	womicChimeMs = 300
)

func buildTone(hz float64, ms int) []int16 {
	n := chimeRate * ms / 1000
	fade := chimeRate * 6 / 1000
	out := make([]int16, n)
	for i := 0; i < n; i++ {
		v := math.Sin(2*math.Pi*hz*float64(i)/chimeRate) * 0.35
		// 两端淡入淡出，防爆音
		if i < fade {
			v *= float64(i) / float64(fade)
		}
		if n-i-1 < fade {
			v *= float64(n-i-1) / float64(fade)
		}
		out[i] = int16(v * 32767)
	}
	return out
}

func buildWakeChime() []int16 {
	first := buildTone(880, 55)
	gap := make([]int16, chimeRate*20/1000)
	second := buildTone(1320, 85)
	out := make([]int16, 0, len(first)+len(gap)+len(second))
	out = append(out, first...)
	out = append(out, gap...)
	out = append(out, second...)
	return out
}

func buildWomicChime() []int16 {
	return buildTone(womicChimeHz, womicChimeMs)
}

// playWakeChime 唤醒命中时播一下。用独立的播放 sink，播完就关；
// 会话正在播报时会和 TTS 混在一起（Android 也是这么做的）。
func playWakeChime(logf func(string)) {
	playChimePCM(buildWakeChime(), logf)
}

// playWomicChime WO Mic 电脑端连接成功时播一声「嘟」。
func playWomicChime(logf func(string)) {
	playChimePCM(buildWomicChime(), logf)
}

func playChimePCM(pcm []int16, logf func(string)) {
	sink := newPlaybackSink("default", logf)
	if err := sink.Play(pcm, chimeRate); err != nil {
		sink.Close()
		return
	}
	// 等播放线程把这包取走，再多留一点让声卡排空，最后才关。
	// 直接 Sleep 固定时间再 Close 有概率在队列还没被消费时就关掉，音就没了。
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && sink.Pending() > 0 {
		time.Sleep(20 * time.Millisecond)
	}
	// 300ms 的「嘟」要比 160ms 的唤醒音多留一点排空时间
	durationMs := len(pcm) * 1000 / chimeRate
	if durationMs > 150 {
		time.Sleep(time.Duration(durationMs) * time.Millisecond)
	} else {
		time.Sleep(150 * time.Millisecond)
	}
	sink.Close()
}
