//go:build linux && cgo && alsa && !app

package xiaozhi

import (
	"fmt"
	"sync"
)

// openWomicALSACapture48k 内置 ALSA 版本：直接按 48k 单声道打开采集设备。
func openWomicALSACapture48k(device string, logf func(string)) (captureSource, error) {
	if logf == nil {
		logf = func(string) {}
	}
	pcm, err := openALSA(device, true, 48000, 1)
	if err != nil {
		return nil, err
	}
	if pcm.rate != 48000 {
		actual := pcm.rate
		pcm.close()
		return nil, fmt.Errorf("采集设备不支持 48000Hz（实际 %dHz）", actual)
	}
	logf(fmt.Sprintf("麦克风已打开：%s %d 声道 %d Hz", device, pcm.ch, pcm.rate))
	return &womicALSACapture48k{
		pcm: pcm, log: logf, stop: make(chan struct{}), done: make(chan struct{}),
	}, nil
}

type womicALSACapture48k struct {
	pcm      *alsaPCM
	log      func(string)
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
}

func (c *womicALSACapture48k) start(onFrame func([]int16, float64)) {
	go func() {
		defer close(c.done)
		readBuf := make([]int16, womicFallbackSamples) // 20ms @48k
		frame := make([]int16, 0, womicCapture48kFrame)
		for {
			select {
			case <-c.stop:
				return
			default:
			}
			n, err := c.pcm.read(readBuf)
			if err != nil {
				c.log("采集出错：" + err.Error())
				return
			}
			if n <= 0 {
				continue
			}
			frames := n / c.pcm.ch
			for i := 0; i < frames; i++ {
				var sum int32
				for k := 0; k < c.pcm.ch; k++ {
					sum += int32(readBuf[i*c.pcm.ch+k])
				}
				frame = append(frame, int16(sum/int32(c.pcm.ch)))
				if len(frame) == womicCapture48kFrame {
					rawRMS := processCaptureFrame(frame)
					for off := 0; off < len(frame); off += womicFallbackSamples {
						chunk := make([]int16, womicFallbackSamples)
						copy(chunk, frame[off:off+womicFallbackSamples])
						select {
						case <-c.stop:
							return
						default:
							onFrame(chunk, rawRMS)
						}
					}
					frame = frame[:0]
				}
			}
		}
	}()
}

func (c *womicALSACapture48k) close() {
	c.stopOnce.Do(func() { close(c.stop) })
	<-c.done
	c.pcm.close()
}

func (c *womicALSACapture48k) Backend() string { return "alsa48k" }

func (c *womicALSACapture48k) Channels() int { return 1 }
