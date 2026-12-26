//go:build linux && !app

package xiaozhi

import (
	"math"
	"sync/atomic"

	"workdayAlarmClock/conf"
)

// 上行自动增益，和 Android 端 xiaozhi/AutoGain.kt 是同一套参数和取舍。
//
// 裸麦在多数板子上不给增益，16bit 下电平能低到 -40dBFS，而走过四麦前端的机器
// 又是满刻度，同一份代码在不同板子上送上去的电平能差 30dB。这里按**说话段的响度**
// 把电平拉到统一目标：
//
//   - 只在判为语音的帧更新增益，安静时不把底噪一起顶上去（普通峰值 AGC 的通病）；
//   - 噪声底掉下去立刻跟、往上爬极慢，风扇/空调这种稳态噪声会被认成底噪；
//   - 升慢降快：要好听是反过来的，但这里的目标是峰值安全，不是听感；
//   - 只提不降（增益 >= 0dB），压峰值交给末端软限幅——硬削在 Opus 里会炸；
//   - 帧内过渡：升增益铺满整帧听不出台阶，降增益 5ms 内压到位（60ms 一帧取 1/4）；
//   - 放大后的噪声底封顶（噪声底 + 增益 <= agcNoiseCeilingDB），安静段底噪不会被同一份
//     人声增益一起顶到人声那么响；数字静音帧（采集启动/降噪垫的 0）不参与噪声底跟踪，
//     否则噪声底会瞬间掉到 -120dB，后面的正常底噪全被误判成语音、增益直接顶满。
const (
	// agcTargetDB 语音段目标电平（dBFS）。ASR 端 -20~-26 都吃得下
	agcTargetDB = -22.0
	// agcMaxGainDB 最大提升，裸麦可能只有 -40dBFS，得留够
	agcMaxGainDB = 30.0
	// agcRiseStepDB 每帧最多升多少（60ms 一帧 = Android 20ms 那档 1.5dB 的三倍，75dB/s）
	agcRiseStepDB = 4.5
	// agcFallStepDB 每帧最多降多少（9dB/60ms = 150dB/s，对齐 Android 的 3dB/20ms）。
	agcFallStepDB = 9.0
	// agcNoiseRiseDB 噪声底每帧最多爬多少（60ms 一帧 → 约 1dB/s）
	agcNoiseRiseDB = 0.06
	// agcSpeechMarginDB 高于噪声底多少 dB 才算有人在说话
	agcSpeechMarginDB = 6.0
	// agcPeakCeilingDB 输出峰值上限。每帧用"天花板 - 本帧峰值"反推最大可用增益，
	// 留 3dB 余量给帧内过渡和 Opus 的编码过冲
	agcPeakCeilingDB = -3.0
	// agcNoiseCeilingDB 放大后的噪声底上限（dBFS RMS）。配合 agcTargetDB=-22，
	// 保证安静段底噪至少比人声低 18dB
	agcNoiseCeilingDB = -40.0
	// agcNoiseTrackGateDB 低于这个电平（dBFS RMS）的帧当作数字静音，不参与噪声底跟踪和语音判定
	agcNoiseTrackGateDB = -90.0
	// agcSoftKnee 软限幅拐点，约 -1.4dBFS
	agcSoftKnee = 0.85
	// agcSilenceDB 静音帧的电平下限，避免 log(0)
	agcSilenceDB = -120.0
)

// autoGain 是有状态的：增益和噪声底要跨帧累积。
// 只在采集线程上用，不需要锁；换一轮采集时 Reset。
type autoGain struct {
	gainDb     float64
	appliedDb  float64
	noiseFloor float64
	started    bool
	// framePeakDb 本帧峰值（dBFS），peakDB 每帧算一次，给峰值钳制用
	framePeakDb float64
	// converged 第一次收敛前直接跳到目标值，会话开头第一句不该被爬坡闷掉半截
	converged bool
}

// Reset 清空所有状态，新一轮采集从零开始。
func (a *autoGain) Reset() { *a = autoGain{framePeakDb: agcSilenceDB} }

// process 按这一帧的原始电平更新增益，再原地改写采样。
func (a *autoGain) process(pcm []int16, rawRMS float64) {
	level := agcSilenceDB
	if rawRMS > 0 {
		if db := 20 * math.Log10(rawRMS/32768.0); db > agcSilenceDB {
			level = db
		}
	}
	a.framePeakDb = peakDB(pcm)
	a.update(level)
	a.apply(pcm)
}

// peakDB 这一帧的峰值折算成 dBFS，钳制用的就是它（RMS 只知道平均，抓不到瞬态过载）。
func peakDB(pcm []int16) float64 {
	peak := 0
	for _, v := range pcm {
		p := int(v)
		if p < 0 {
			p = -p
		}
		if p > peak {
			peak = p
		}
	}
	if peak < 1 {
		return agcSilenceDB
	}
	return 20 * math.Log10(float64(peak)/32768.0)
}

func (a *autoGain) update(level float64) {
	// 数字静音（采集刚启动、降噪模型预热垫的零）不能用来当噪声底：
	// 否则噪声底会瞬间掉到 -120dB，之后的正常底噪全被当成语音，增益直接顶满
	if level > agcNoiseTrackGateDB {
		// 噪声底：变低立刻跟上，变高每帧只爬一点点。
		// 这样"一直有声音"不会把底噪慢慢顶到人声的位置，句间一停顿又回到真实值。
		if !a.started {
			a.noiseFloor = level
			a.started = true
		} else if level < a.noiseFloor {
			a.noiseFloor = level
		} else {
			a.noiseFloor = math.Min(level, a.noiseFloor+agcNoiseRiseDB)
		}
		// 只有明显高于噪声底才当人在说话，安静段不参与增益计算
		if level > a.noiseFloor+agcSpeechMarginDB {
			target := agcTargetDB - level
			if target < 0 {
				target = 0
			} else if target > agcMaxGainDB {
				target = agcMaxGainDB
			}
			switch {
			case !a.converged:
				a.gainDb = target
				a.converged = true
			case target > a.gainDb:
				a.gainDb = math.Min(target, a.gainDb+agcRiseStepDB)
			default:
				a.gainDb = math.Max(target, a.gainDb-agcFallStepDB)
			}
		}
		// 噪声底天花板：放大后的底噪不许越过 agcNoiseCeilingDB，
		// 配合人声目标 agcTargetDB，安静段底噪至少比人声低 18dB
		byNoise := agcNoiseCeilingDB - a.noiseFloor
		if byNoise < 0 {
			byNoise = 0
		} else if byNoise > agcMaxGainDB {
			byNoise = agcMaxGainDB
		}
		if byNoise < a.gainDb {
			a.gainDb = byNoise
		}
	}
	// 峰值钳制：不管这一帧被判成语音还是音乐，乘上增益之后的峰值都不许越过天花板
	byPeak := agcPeakCeilingDB - a.framePeakDb
	if byPeak < 0 {
		byPeak = 0
	} else if byPeak > agcMaxGainDB {
		byPeak = agcMaxGainDB
	}
	if byPeak < a.gainDb {
		a.gainDb = byPeak
	}
}

func (a *autoGain) apply(pcm []int16) {
	from := math.Pow(10, a.appliedDb/20)
	to := math.Pow(10, a.gainDb/20)
	a.appliedDb = a.gainDb
	if from == 1 && to == 1 {
		return
	}
	// 降增益是"快攻"：1/4 帧就压到位，剩下大半个帧已经是新增益。
	// 整帧线性下降的话钳制要到帧尾才生效，开头那一截还是会顶。
	rampSamples := len(pcm)
	if to < from {
		rampSamples = len(pcm) / 4
		if rampSamples < 1 {
			rampSamples = 1
		}
	}
	step := 0.0
	if len(pcm) > 0 {
		step = (to - from) / float64(rampSamples)
	}
	gain := from
	for i, v := range pcm {
		if i < rampSamples {
			gain += step
		}
		pcm[i] = toPCM16(float64(v) / 32768 * gain)
	}
}

// toPCM16 归一化浮点转 int16，顺带做软限幅。
func toPCM16(v float64) int16 {
	v = softLimit(v) * 32767
	switch {
	case v >= 32767:
		return 32767
	case v <= -32768:
		return -32768
	}
	return int16(math.Round(v))
}

// softLimit 拐点以上用 tanh 压过去，既不会硬削也不会无止境地顶上去。
func softLimit(v float64) float64 {
	m := math.Abs(v)
	if m <= agcSoftKnee {
		return v
	}
	over := (m - agcSoftKnee) / (1 - agcSoftKnee)
	shaped := agcSoftKnee + (1-agcSoftKnee)*math.Tanh(over)
	if v < 0 {
		return -shaped
	}
	return shaped
}

var (
	// captureAGC 采集侧的增益状态，跟采集同生命周期
	captureAGC autoGain
	// captureAGCOn 开关，配置里读一次，采集线程每帧 Load
	captureAGCOn atomic.Bool
)

// beginCapture 新一轮采集开始时调用：按配置决定开不开，增益状态清零。
// 打断恢复那条路（采集没停）走不到这里，增益状态自然保留。
func beginCapture() {
	captureAGC.Reset()
	captureAGCOn.Store(conf.Cfg.Xiaozhi.AutoGain)
}

// processCaptureFrame 采集帧的统一入口，所有后端在交帧之前都必须过这里。
//
// 放在这里的理由：它在**任何消费者之前**。以后加语音唤醒，直接从同一个入口取帧，
// 拿到的自然就是增益后的音频；上行也会是同一份，不会出现"唤醒听原始、对话听增益"。
//
// 返回值是处理**前**的 RMS（int16 采样单位），会话的静默和打断判定用的就是它：
// 那些阈值是按原始电平标定的（interruptMinRMS = 300），跟着增益走的话，
// 底噪被一起抬高之后静默就再也判不出来。
func frameRMS(frame []int16) float64 {
	var sum float64
	for _, v := range frame {
		f := float64(v)
		sum += f * f
	}
	if len(frame) == 0 {
		return 0
	}
	return math.Sqrt(sum / float64(len(frame)))
}

func processCaptureFrame(frame []int16) float64 {
	rawRMS := frameRMS(frame)
	if captureAGCOn.Load() {
		captureAGC.process(frame, rawRMS)
	}
	return rawRMS
}

var (
	// womicAGC WO Mic 兜底采集独立的增益状态，不跟小智采集共用
	womicAGC   autoGain
	womicAGCOn atomic.Bool
)

// setWoMicAutoGain 同步 WoMic 自动增益开关，并重置增益状态。
func setWoMicAutoGain(on bool) {
	womicAGC.Reset()
	womicAGCOn.Store(on)
}

// processWoMicFrame WO Mic 兜底采集的独立增益入口：只按「WoMic自动增益」开关生效，
// 返回值是处理前的 RMS，与 processCaptureFrame 保持一致。
func processWoMicFrame(frame []int16) float64 {
	rawRMS := frameRMS(frame)
	if womicAGCOn.Load() {
		womicAGC.process(frame, rawRMS)
	}
	return rawRMS
}

// onOff 只给日志用。
func onOff(v bool) string {
	if v {
		return "开"
	}
	return "关"
}
