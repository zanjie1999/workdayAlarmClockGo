//go:build linux && !app

package xiaozhi

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"workdayAlarmClock/player"
)

// WO Mic 兜底 48k 采集（纯 Go 采集命令版）：
// 跟随播放器选择：tinyplay 配 tinycap，其余用 arecord，参数 -r 48000。
// arecord 统一套 ALSA plug：前后都是 48k 时 plug 直通不重采样，设备不支持 48k 才由 ALSA 转；
// plug 也打不开时退回 16000Hz，直接按 16k 发给电脑。
// 每 60ms 过一遍 processWoMicFrame（自动增益按「WoMic自动增益」开关），再拆成 3 个 20ms 帧交给 WO Mic。

// womicPlugDevice 给采集设备套一层 ALSA plug：前后参数一致时直通，设备不支持目标采样率时才重采样。
func womicPlugDevice(device string) string {
	if device == "" {
		device = "default"
	}
	if strings.HasPrefix(device, "plug:") || strings.HasPrefix(device, "plughw:") {
		return device
	}
	return "plug:" + device
}

func womicDeviceOrDefault(device string) string {
	if device == "" {
		return "default"
	}
	return device
}

// openWomic48kCapture 打开 48k 单声道采集：内置 ALSA 构建走 ALSA，其余走 arecord / tinycap。
func openWomic48kCapture(device string, logf func(string)) (captureSource, error) {
	if useBuiltinALSA() {
		return openWomicALSACapture48k(device, logf)
	}
	return openWomicExecCapture48k(device, logf)
}

type womicExecCapture struct {
	backend  string
	rate     int
	cmd      *exec.Cmd
	stdout   io.ReadCloser
	src      io.Reader
	fifo     string
	log      func(string)
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
	waitCh   chan error
}

func openWomicExecCapture48k(device string, logf func(string)) (captureSource, error) {
	if logf == nil {
		logf = func(string) {}
	}
	if filepath.Base(player.ShellPlayer) == "tinyplay" {
		src, err := openWomicTinyCapRate(48000, logf)
		if err == nil {
			return src, nil
		}
		logf("tinycap 48k 打开失败，改用 16000Hz：" + err.Error())
		src16, err16 := openWomicTinyCapRate(16000, logf)
		if err16 != nil {
			return nil, fmt.Errorf("tinycap 48k 失败（%v），16000Hz 也失败（%v）", err, err16)
		}
		return src16, nil
	}
	// arecord 统一套 plug 请求 48k：两边都是 48k 时 plug 不重采样，设备不支持 48k 才由 ALSA 转
	plugDev := womicPlugDevice(device)
	src, err := startWomicArecord(plugDev, 48000, logf)
	if err == nil {
		return src, nil
	}
	logf("arecord plug 48k 打开失败，改用 16000Hz：" + err.Error())
	src16, err16 := startWomicArecord(womicDeviceOrDefault(device), 16000, logf)
	if err16 != nil {
		return nil, fmt.Errorf("arecord 48k 失败（%v），16000Hz 也失败（%v）", err, err16)
	}
	return src16, nil
}

func startWomicArecord(device string, rate int, logf func(string)) (*womicExecCapture, error) {
	path, err := exec.LookPath("arecord")
	if err != nil {
		return nil, errors.New("找不到 arecord，请安装 alsa-utils")
	}
	cmd := exec.Command(path, "-q", "-D", device, "-t", "raw", "-f", "S16_LE", "-c", "1", "-r", strconv.Itoa(rate))
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("打开 arecord 输出失败：%w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("启动 arecord %d 失败：%w", rate, err)
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	// 等第一字节确认设备真的打开了：打开失败时 arecord 会直接退出
	first := make([]byte, 1)
	firstCh := make(chan error, 1)
	go func() {
		_, err := io.ReadFull(stdout, first)
		firstCh <- err
	}()
	select {
	case werr := <-waitCh:
		_ = stdout.Close()
		return nil, fmt.Errorf("arecord 打开 %s 失败：%v", device, werr)
	case rerr := <-firstCh:
		if rerr != nil {
			_ = stdout.Close()
			_ = cmd.Process.Kill()
			<-waitCh
			return nil, fmt.Errorf("arecord 打开 %s 失败：%v", device, rerr)
		}
	case <-time.After(2 * time.Second):
		_ = stdout.Close()
		_ = cmd.Process.Kill()
		<-waitCh
		return nil, fmt.Errorf("arecord 打开 %s 超时", device)
	}

	logf(fmt.Sprintf("麦克风已打开：arecord %s 1 声道 %d Hz", device, rate))
	return &womicExecCapture{
		backend: fmt.Sprintf("arecord%dk", rate/1000), rate: rate,
		cmd: cmd, stdout: stdout, src: io.MultiReader(bytes.NewReader(first), stdout),
		log: logf, stop: make(chan struct{}), done: make(chan struct{}), waitCh: waitCh,
	}, nil
}

func openWomicTinyCapRate(rate int, logf func(string)) (*womicExecCapture, error) {
	path, err := exec.LookPath("tinycap")
	if err != nil {
		return nil, errors.New("找不到 tinycap，请安装 TinyALSA 工具")
	}
	fifo, err := makeFIFO()
	if err != nil {
		return nil, fmt.Errorf("创建采集 FIFO 失败：%w", err)
	}
	cmd := exec.Command(path, fifo, "-c", "1", "-r", strconv.Itoa(rate), "-b", "16")
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		_ = os.Remove(fifo)
		return nil, fmt.Errorf("启动 tinycap %d 失败：%w", rate, err)
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	stdout, err := openFIFORead(fifo)
	if err != nil {
		_ = cmd.Process.Kill()
		<-waitCh
		_ = os.Remove(fifo)
		return nil, err
	}
	src, err := stripWAVHeader(stdout)
	if err != nil {
		_ = stdout.Close()
		_ = cmd.Process.Kill()
		<-waitCh
		_ = os.Remove(fifo)
		return nil, fmt.Errorf("读取 tinycap 数据失败：%w", err)
	}
	logf(fmt.Sprintf("麦克风已打开：tinycap 1 声道 %d Hz", rate))
	return &womicExecCapture{
		backend: fmt.Sprintf("tinycap%dk", rate/1000), rate: rate,
		cmd: cmd, stdout: stdout, src: src, fifo: fifo,
		log: logf, stop: make(chan struct{}), done: make(chan struct{}), waitCh: waitCh,
	}, nil
}

func (c *womicExecCapture) start(onFrame func([]int16, float64)) {
	go func() {
		defer close(c.done)
		frameSamples := c.rate * 60 / 1000
		chunkSamples := c.rate * 20 / 1000
		buf := make([]byte, frameSamples*2)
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
			frame := make([]int16, frameSamples)
			for i := range frame {
				frame[i] = int16(binary.LittleEndian.Uint16(buf[i*2:]))
			}
			rawRMS := processWoMicFrame(frame)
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
		}
	}()
}

func (c *womicExecCapture) close() {
	c.stopOnce.Do(func() {
		close(c.stop)
		_ = c.stdout.Close()
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
		if c.fifo != "" {
			_ = os.Remove(c.fifo)
		}
		if c.waitCh != nil {
			select {
			case <-c.waitCh:
			case <-time.After(time.Second):
			}
		}
	})
	<-c.done
}

func (c *womicExecCapture) Backend() string { return c.backend }

func (c *womicExecCapture) Rate() int { return c.rate }

func (c *womicExecCapture) Channels() int { return 1 }
