//go:build linux && cgo && alsa && !app

package xiaozhi

import (
	"fmt"
	"runtime"
	"sync"
)

// openWomicALSACapture48k 内置 ALSA 版本：
// 套 plug 按 48k 单声道打开（两边都是 48k 时 plug 直通不重采样，设备不支持 48k 才由 ALSA 转），
// plug 也打不开就退回 16000Hz 直接采集。
//
// ALSA 的 PCM 句柄（尤其 plug -> pulse 这条）必须在同一个 OS 线程里打开和读写：
// 跨线程读写会直接卡死在 snd_pcm_readi（实测打开后换线程读会一直不返回）。
// 所以开句柄和读循环都放在同一个 LockOSThread 的 goroutine 里完成。
func openWomicALSACapture48k(device string, logf func(string)) (captureSource, error) {
	if logf == nil {
		logf = func(string) {}
	}
	c := &womicALSACapture{
		log:     logf,
		onFrame: make(chan func([]int16, float64), 1),
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	type openResult struct {
		err error
	}
	resCh := make(chan openResult, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(c.done)

		pcm, rate, backend, err := openWomicALSA48kPCM(device, logf)
		if err != nil {
			resCh <- openResult{err: err}
			return
		}
		c.rate = rate
		c.backend = backend
		resCh <- openResult{}

		var onFrame func([]int16, float64)
		select {
		case onFrame = <-c.onFrame:
		case <-c.stop:
			pcm.close()
			return
		}
		c.readLoop(pcm, onFrame)
		pcm.close()
	}()
	if res := <-resCh; res.err != nil {
		return nil, res.err
	}
	return c, nil
}

// openWomicALSA48kPCM 在当前线程打开采集：先 plug 48k，不行退 16k。
func openWomicALSA48kPCM(device string, logf func(string)) (*alsaPCM, int, string, error) {
	plugDev := womicPlugDevice(device)
	pcm, err := openWomicALSAAtRate(plugDev, 48000)
	if err == nil {
		logf(fmt.Sprintf("麦克风已打开：%s %d 声道 %d Hz（plug）", plugDev, pcm.ch, pcm.rate))
		return pcm, 48000, "alsa48k", nil
	}
	logf("alsa plug 48k 打开失败，改用 16000Hz：" + err.Error())
	dev16 := womicDeviceOrDefault(device)
	pcm16, err16 := openWomicALSAAtRate(dev16, 16000)
	if err16 != nil {
		return nil, 0, "", fmt.Errorf("alsa 48k 失败（%v），16000Hz 也失败（%v）", err, err16)
	}
	logf(fmt.Sprintf("麦克风已打开：%s %d 声道 %d Hz", dev16, pcm16.ch, pcm16.rate))
	return pcm16, 16000, "alsa16k", nil
}

// openWomicALSAAtRate 按指定采样率打开采集，并确认实际生效采样率就是请求值，避免拿别的采样率当目标采样率编码。
func openWomicALSAAtRate(device string, rate int) (*alsaPCM, error) {
	pcm, err := openALSA(device, true, rate, 1)
	if err != nil {
		return nil, err
	}
	if pcm.rate != rate {
		actual := pcm.rate
		pcm.close()
		return nil, fmt.Errorf("采集设备不支持 %dHz（实际 %dHz）", rate, actual)
	}
	return pcm, nil
}

type womicALSACapture struct {
	log      func(string)
	rate     int
	backend  string
	onFrame  chan func([]int16, float64)
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
}

func (c *womicALSACapture) readLoop(pcm *alsaPCM, onFrame func([]int16, float64)) {
	chunkSamples := c.rate * 20 / 1000
	frameSamples := c.rate * 60 / 1000
	readBuf := make([]int16, chunkSamples)
	frame := make([]int16, 0, frameSamples)
	for {
		select {
		case <-c.stop:
			return
		default:
		}
		n, err := pcm.read(readBuf)
		if err != nil {
			c.log("采集出错：" + err.Error())
			return
		}
		if n <= 0 {
			continue
		}
		frames := n / pcm.ch
		for i := 0; i < frames; i++ {
			var sum int32
			for k := 0; k < pcm.ch; k++ {
				sum += int32(readBuf[i*pcm.ch+k])
			}
			frame = append(frame, int16(sum/int32(pcm.ch)))
			if len(frame) == frameSamples {
				rawRMS := processCaptureFrame(frame)
				for off := 0; off < len(frame); off += chunkSamples {
					chunk := make([]int16, chunkSamples)
					copy(chunk, frame[off:off+chunkSamples])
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
}

func (c *womicALSACapture) start(onFrame func([]int16, float64)) {
	select {
	case c.onFrame <- onFrame:
	case <-c.stop:
	}
}

func (c *womicALSACapture) close() {
	c.stopOnce.Do(func() { close(c.stop) })
	<-c.done
}

func (c *womicALSACapture) Backend() string { return c.backend }

func (c *womicALSACapture) Rate() int { return c.rate }

func (c *womicALSACapture) Channels() int { return 1 }
