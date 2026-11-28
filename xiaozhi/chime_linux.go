//go:build linux && cgo && alsa && !app

package xiaozhi

import (
	"math"
	"time"
)

// 唤醒提示音：880Hz 55ms → 20ms 静音 → 1320Hz 85ms，和 Android 的「咚叮」一致。
const chimeRate = 16000

func buildWakeChime() []int16 {
	tone := func(hz float64, ms int) []int16 {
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

	first := tone(880, 55)
	gap := make([]int16, chimeRate*20/1000)
	second := tone(1320, 85)
	out := make([]int16, 0, len(first)+len(gap)+len(second))
	out = append(out, first...)
	out = append(out, gap...)
	out = append(out, second...)
	return out
}

// playWakeChime 唤醒命中时播一下。用独立的播放 sink，播完就关；
// 会话正在播报时会和 TTS 混在一起（Android 也是这么做的）。
func playWakeChime(logf func(string)) {
	sink := newPlaybackSink("default", logf)
	if err := sink.Play(buildWakeChime(), chimeRate); err != nil {
		sink.Close()
		return
	}
	// 等播放线程把这包取走，再多留一点让声卡排空，最后才关。
	// 直接 Sleep 固定时间再 Close 有概率在队列还没被消费时就关掉，音就没了。
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && sink.Pending() > 0 {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)
	sink.Close()
}
