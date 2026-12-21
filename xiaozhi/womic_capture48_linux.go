//go:build linux && !app

package xiaozhi

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"workdayAlarmClock/player"
)

// WO Mic 兜底 48k 采集（纯 Go 采集命令版）：
// 跟随播放器选择：tinyplay 配 tinycap，其余用 arecord，参数 -r 48000。
// 每 60ms（2880 样本）过一次 processCaptureFrame（自动增益同小智配置），
// 再拆成 3 个 20ms 帧（960 样本）交给 WO Mic。

const (
	womicCapture48kRate     = 48000
	womicCapture48kFrame    = womicCapture48kRate * 60 / 1000 // 2880 样本 = 60ms
	womicCapture48kFrameLen = womicCapture48kFrame * 2        // 5760 字节
)

// openWomic48kCapture 打开 48k 单声道采集：内置 ALSA 构建走 ALSA，其余走 arecord / tinycap。
func openWomic48kCapture(device string, logf func(string)) (captureSource, error) {
	if useBuiltinALSA() {
		return openWomicALSACapture48k(device, logf)
	}
	return openWomicExecCapture48k(device, logf)
}

type womicExecCapture48k struct {
	backend  string
	cmd      *exec.Cmd
	stdout   io.ReadCloser
	src      io.Reader
	fifo     string
	log      func(string)
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
}

func openWomicExecCapture48k(device string, logf func(string)) (captureSource, error) {
	if logf == nil {
		logf = func(string) {}
	}
	if filepath.Base(player.ShellPlayer) == "tinyplay" {
		return openWomicTinyCap48k(logf)
	}
	path, err := exec.LookPath("arecord")
	if err != nil {
		return nil, errors.New("找不到 arecord，请安装 alsa-utils")
	}
	if device == "" {
		device = "default"
	}
	cmd := exec.Command(path, "-q", "-D", device, "-t", "raw", "-f", "S16_LE", "-c", "1", "-r", "48000")
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("打开 arecord 输出失败：%w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("启动 arecord 48k 失败：%w", err)
	}
	logf(fmt.Sprintf("麦克风已打开：arecord %s 1 声道 48000 Hz", device))
	return &womicExecCapture48k{
		backend: "arecord48k", cmd: cmd, stdout: stdout, src: stdout,
		log: logf, stop: make(chan struct{}), done: make(chan struct{}),
	}, nil
}

func openWomicTinyCap48k(logf func(string)) (captureSource, error) {
	path, err := exec.LookPath("tinycap")
	if err != nil {
		return nil, errors.New("找不到 tinycap，请安装 TinyALSA 工具")
	}
	fifo, err := makeFIFO()
	if err != nil {
		return nil, fmt.Errorf("创建采集 FIFO 失败：%w", err)
	}
	cmd := exec.Command(path, fifo, "-c", "1", "-r", "48000", "-b", "16")
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		_ = os.Remove(fifo)
		return nil, fmt.Errorf("启动 tinycap 48k 失败：%w", err)
	}
	stdout, err := openFIFORead(fifo)
	if err != nil {
		killCmd(cmd)
		_ = os.Remove(fifo)
		return nil, err
	}
	src, err := stripWAVHeader(stdout)
	if err != nil {
		_ = stdout.Close()
		killCmd(cmd)
		_ = os.Remove(fifo)
		return nil, fmt.Errorf("读取 tinycap 数据失败：%w", err)
	}
	logf("麦克风已打开：tinycap 1 声道 48000 Hz")
	return &womicExecCapture48k{
		backend: "tinycap48k", cmd: cmd, stdout: stdout, src: src, fifo: fifo,
		log: logf, stop: make(chan struct{}), done: make(chan struct{}),
	}, nil
}

func (c *womicExecCapture48k) start(onFrame func([]int16, float64)) {
	go func() {
		defer close(c.done)
		defer c.cmd.Wait()
		buf := make([]byte, womicCapture48kFrameLen)
		for {
			if _, err := io.ReadFull(c.src, buf); err != nil {
				select {
				case <-c.stop:
					return
				default:
				}
				if err != io.EOF && err != io.ErrUnexpectedEOF {
					c.log(c.backend + " 采集结束：" + err.Error())
				}
				return
			}
			frame := make([]int16, womicCapture48kFrame)
			for i := range frame {
				frame[i] = int16(binary.LittleEndian.Uint16(buf[i*2:]))
			}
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
		}
	}()
}

func (c *womicExecCapture48k) close() {
	c.stopOnce.Do(func() {
		close(c.stop)
		_ = c.stdout.Close()
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
		if c.fifo != "" {
			_ = os.Remove(c.fifo)
		}
	})
	<-c.done
}

func (c *womicExecCapture48k) Backend() string { return c.backend }

func (c *womicExecCapture48k) Channels() int { return 1 }
