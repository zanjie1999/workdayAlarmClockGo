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
	"sync"
	"syscall"
	"time"

	"workdayAlarmClock/player"
	"workdayAlarmClock/xiaozhi/core"
)

// execSink streams TTS PCM to the system's existing aplay/tinyplay tools.
type execSink struct {
	device   string
	log      func(string)
	ch       chan audioPacket
	mu       sync.Mutex
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	rate     int
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
}

type audioPacket struct {
	pcm  []int16
	rate int
}

func newExecSink(device string, logf func(string)) *execSink {
	if logf == nil {
		logf = func(string) {}
	}
	s := &execSink{device: device, log: logf, ch: make(chan audioPacket, 64), stop: make(chan struct{}), done: make(chan struct{})}
	go s.loop()
	return s
}

func (s *execSink) Play(pcm []int16, rate int) error {
	if len(pcm) == 0 {
		return nil
	}
	packet := audioPacket{pcm: append([]int16(nil), pcm...), rate: rate}
	select {
	case s.ch <- packet:
	default:
		select {
		case <-s.ch:
			s.log("播放队列已满，丢弃一包")
		default:
		}
		select {
		case s.ch <- packet:
		default:
		}
	}
	return nil
}

func (s *execSink) loop() {
	defer close(s.done)
	defer s.closePlayer()
	for {
		select {
		case <-s.stop:
			return
		case packet := <-s.ch:
			if err := s.writePacket(packet); err != nil {
				s.log("外部播放器写入失败：" + err.Error())
			}
		}
	}
}

func (s *execSink) writePacket(p audioPacket) error {
	s.mu.Lock()
	if s.cmd != nil && s.rate != p.rate {
		s.killLocked()
	}
	if s.cmd == nil {
		if err := s.startPlayer(p.rate); err != nil {
			s.mu.Unlock()
			return err
		}
	}
	stdin := s.stdin
	s.mu.Unlock()
	buf := make([]byte, len(p.pcm)*2)
	for i, sample := range p.pcm {
		binary.LittleEndian.PutUint16(buf[i*2:], uint16(sample))
	}
	_, err := stdin.Write(buf)
	if err != nil {
		s.mu.Lock()
		s.killLocked()
		s.mu.Unlock()
	}
	return err
}

func (s *execSink) startPlayer(rate int) error {
	var cmd *exec.Cmd
	if filepath.Base(player.ShellPlayer) == "tinyplay" {
		cmd = exec.Command(player.ShellPlayer, "-", "-i", "wav")
	} else {
		playerName := player.ShellPlayer
		if filepath.Base(playerName) == "alsa" || playerName == "" {
			playerName = "aplay"
		}
		cmd = exec.Command(playerName, "-q", "-D", s.device, "-t", "raw", "-f", "S16_LE", "-c", "1", "-r", strconv.Itoa(rate))
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		_ = stdin.Close()
		return err
	}
	if filepath.Base(player.ShellPlayer) == "tinyplay" {
		// tinyplay's stdin mode expects a WAV header before the raw samples.
		header := make([]byte, 44)
		copy(header[0:4], "RIFF")
		binary.LittleEndian.PutUint32(header[4:8], ^uint32(0))
		copy(header[8:12], "WAVE")
		copy(header[12:16], "fmt ")
		binary.LittleEndian.PutUint32(header[16:20], 16)
		binary.LittleEndian.PutUint16(header[20:22], 1)
		binary.LittleEndian.PutUint16(header[22:24], 1)
		binary.LittleEndian.PutUint32(header[24:28], uint32(rate))
		binary.LittleEndian.PutUint32(header[28:32], uint32(rate*2))
		binary.LittleEndian.PutUint16(header[32:34], 2)
		binary.LittleEndian.PutUint16(header[34:36], 16)
		copy(header[36:40], "data")
		binary.LittleEndian.PutUint32(header[40:44], ^uint32(0))
		if _, err = stdin.Write(header); err != nil {
			_ = cmd.Process.Kill()
			_ = stdin.Close()
			_ = cmd.Wait()
			return err
		}
	}
	s.cmd, s.stdin, s.rate = cmd, stdin, rate
	return nil
}

func (s *execSink) killLocked() {
	if s.stdin != nil {
		_ = s.stdin.Close()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
		_ = s.cmd.Wait()
	}
	s.cmd, s.stdin, s.rate = nil, nil, 0
}

func (s *execSink) closePlayer() { s.mu.Lock(); s.killLocked(); s.mu.Unlock() }

func (s *execSink) Flush() {
	for {
		select {
		case <-s.ch:
		default:
			goto drained
		}
	}
drained:
	s.mu.Lock()
	s.killLocked()
	s.mu.Unlock()
}

func (s *execSink) Pending() int { return len(s.ch) }

func (s *execSink) Close() {
	s.stopOnce.Do(func() { close(s.stop); s.mu.Lock(); s.killLocked(); s.mu.Unlock() })
	<-s.done
}

type execCapture struct {
	device  string
	backend string
	ch      int
	rate    int
	cmd     *exec.Cmd
	stdout  io.ReadCloser
	// src 是实际交给上层的流。tinycap 用 FIFO 接出来，还要先剥掉 WAV 头，
	// 所以读取点不能直接写 stdout。
	src      io.Reader
	fifo     string // tinycap 的 FIFO，close 时删掉；arecord 为空
	log      func(string)
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
}

// openExecCapture 按启动时指定的播放器挑录音工具：
// tinyplay 配 TinyALSA 的 tinycap，其余（aplay、未指定）用 alsa-utils 的 arecord。
func openExecCapture(device string, logf func(string)) (*execCapture, error) {
	if filepath.Base(player.ShellPlayer) == "tinyplay" {
		return openTinyCapCapture(logf)
	}
	return openArecordCapture(device, logf)
}

func openArecordCapture(device string, logf func(string)) (*execCapture, error) {
	if logf == nil {
		logf = func(string) {}
	}
	path, err := exec.LookPath("arecord")
	if err != nil {
		return nil, errors.New("找不到 arecord，请安装 alsa-utils")
	}
	if device == "" {
		device = "default"
	}
	cmd := exec.Command(path, "-q", "-D", device, "-t", "raw", "-f", "S16_LE", "-c", "1", "-r", "16000")
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("打开 arecord 输出失败：%w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("启动 arecord 失败：%w", err)
	}
	s := &execCapture{device: device, backend: "arecord", ch: 1, rate: 16000, cmd: cmd, stdout: stdout, src: stdout, log: logf, stop: make(chan struct{}), done: make(chan struct{})}
	logf(fmt.Sprintf("麦克风已打开：arecord %s 1 声道 16000 Hz", device))
	return s, nil
}

// tinycap 只能往文件里写（而且带 44 字节 WAV 头），所以要一个 FIFO 把它接成流。
// 声卡/设备走 TinyALSA 默认的 0,0，和 tinyplay 播放时一致。
func openTinyCapCapture(logf func(string)) (*execCapture, error) {
	if logf == nil {
		logf = func(string) {}
	}
	const rate, channels, bits = 16000, 1, 16
	path, err := exec.LookPath("tinycap")
	if err != nil {
		return nil, errors.New("找不到 tinycap，请安装 TinyALSA 工具")
	}
	fifo, err := makeFIFO()
	if err != nil {
		return nil, fmt.Errorf("创建采集 FIFO 失败：%w", err)
	}
	cmd := exec.Command(path, fifo, "-c", strconv.Itoa(channels), "-r", strconv.Itoa(rate), "-b", strconv.Itoa(bits))
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		_ = os.Remove(fifo)
		return nil, fmt.Errorf("启动 tinycap 失败：%w", err)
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
	s := &execCapture{backend: "tinycap", ch: channels, rate: rate, cmd: cmd, stdout: stdout, src: src, fifo: fifo, log: logf, stop: make(chan struct{}), done: make(chan struct{})}
	logf(fmt.Sprintf("麦克风已打开：tinycap %d 声道 %d Hz", channels, rate))
	return s, nil
}

func (c *execCapture) start(onFrame func([]int16, float64)) {
	go func() {
		defer close(c.done)
		defer c.cmd.Wait()
		buf := make([]byte, core.FrameSamples*2)
		for {
			_, err := io.ReadFull(c.src, buf)
			if err != nil {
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
			frame := make([]int16, core.FrameSamples)
			for i := range frame {
				frame[i] = int16(binary.LittleEndian.Uint16(buf[i*2:]))
			}
			// 公共处理层：静默/打断判定要的是处理前的电平，所以由它一起返回
			rawRMS := processCaptureFrame(frame)
			select {
			case <-c.stop:
				return
			default:
				onFrame(frame, rawRMS)
			}
		}
	}()
}

func (c *execCapture) close() {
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

// makeFIFO 建一个唯一的 FIFO 路径：CreateTemp 拿名字，删掉之后改建成 FIFO。
func makeFIFO() (string, error) {
	f, err := os.CreateTemp("", "xiaozhi-cap-*.fifo")
	if err != nil {
		return "", err
	}
	name := f.Name()
	_ = f.Close()
	if err := os.Remove(name); err != nil {
		return "", err
	}
	if err := syscall.Mkfifo(name, 0o600); err != nil {
		return "", err
	}
	return name, nil
}

// openFIFORead 打开 FIFO 读端会一直阻塞到有人来写。tinycap 起不来时就没
// 有人写，所以超时后自己开一个写端把阻塞解开，避免会话线程卡死在打开上。
func openFIFORead(path string) (io.ReadCloser, error) {
	type openResult struct {
		file *os.File
		err  error
	}
	done := make(chan openResult, 1)
	go func() {
		f, err := os.OpenFile(path, os.O_RDONLY, 0)
		done <- openResult{file: f, err: err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			return nil, fmt.Errorf("打开采集 FIFO 失败：%w", r.err)
		}
		return r.file, nil
	case <-time.After(3 * time.Second):
		if w, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = w.Close()
		}
		if r := <-done; r.file != nil {
			_ = r.file.Close()
		}
		return nil, errors.New("tinycap 没有打开采集 FIFO")
	}
}

// stripWAVHeader tinycap 写的是 WAV，开头 44 字节是头。认出来就跳过；
// 认不出来（有些版本只在结尾补头）就把这 12 字节原样还给上层当音频。
func stripWAVHeader(r io.Reader) (io.Reader, error) {
	const headerBytes = 44
	head := make([]byte, 12)
	if _, err := io.ReadFull(r, head); err != nil {
		return nil, err
	}
	if string(head[0:4]) == "RIFF" && string(head[8:12]) == "WAVE" {
		if _, err := io.ReadFull(r, make([]byte, headerBytes-len(head))); err != nil {
			return nil, err
		}
		return r, nil
	}
	return io.MultiReader(bytes.NewReader(head), r), nil
}

func killCmd(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
}

func (c *execCapture) Backend() string { return c.backend }

func (c *execCapture) Channels() int { return c.ch }

var _ core.AudioIO = (*audioIO)(nil)
