//go:build linux && !app && (!cgo || !alsa)

package xiaozhi

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"

	"workdayAlarmClock/player"
	"workdayAlarmClock/xiaozhi/core"
)

// playbackSink streams TTS PCM to the system's existing aplay/tinyplay tools.
type playbackSink struct {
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

func defaultAudioBackend() string { return "arecord" }

func newPlaybackSink(device string, logf func(string)) *playbackSink {
	if logf == nil {
		logf = func(string) {}
	}
	s := &playbackSink{device: device, log: logf, ch: make(chan audioPacket, 64), stop: make(chan struct{}), done: make(chan struct{})}
	go s.loop()
	return s
}

func (s *playbackSink) Play(pcm []int16, rate int) error {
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

func (s *playbackSink) loop() {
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

func (s *playbackSink) writePacket(p audioPacket) error {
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

func (s *playbackSink) startPlayer(rate int) error {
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

func (s *playbackSink) killLocked() {
	if s.stdin != nil {
		_ = s.stdin.Close()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
		_ = s.cmd.Wait()
	}
	s.cmd, s.stdin, s.rate = nil, nil, 0
}

func (s *playbackSink) closePlayer() { s.mu.Lock(); s.killLocked(); s.mu.Unlock() }

func (s *playbackSink) Flush() {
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

func (s *playbackSink) Pending() int { return len(s.ch) }

func (s *playbackSink) Close() {
	s.stopOnce.Do(func() { close(s.stop); s.mu.Lock(); s.killLocked(); s.mu.Unlock() })
	<-s.done
}

type captureSource struct {
	device   string
	backend  string
	ch       int
	rate     int
	cmd      *exec.Cmd
	stdout   io.ReadCloser
	log      func(string)
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
}

func openCapture(device string, logf func(string)) (*captureSource, error) {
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
	s := &captureSource{device: device, backend: "arecord", ch: 1, rate: 16000, cmd: cmd, stdout: stdout, log: logf, stop: make(chan struct{}), done: make(chan struct{})}
	logf(fmt.Sprintf("麦克风已打开：arecord %s 1 声道 16000 Hz", device))
	return s, nil
}

func (c *captureSource) start(onFrame func([]int16)) {
	go func() {
		defer close(c.done)
		defer c.cmd.Wait()
		buf := make([]byte, core.FrameSamples*2)
		for {
			_, err := io.ReadFull(c.stdout, buf)
			if err != nil {
				select {
				case <-c.stop:
					return
				default:
				}
				if err != io.EOF && err != io.ErrUnexpectedEOF {
					c.log("arecord 采集结束：" + err.Error())
				}
				return
			}
			frame := make([]int16, core.FrameSamples)
			for i := range frame {
				frame[i] = int16(binary.LittleEndian.Uint16(buf[i*2:]))
			}
			select {
			case <-c.stop:
				return
			default:
				onFrame(frame)
			}
		}
	}()
}

func (c *captureSource) close() {
	c.stopOnce.Do(func() {
		close(c.stop)
		_ = c.stdout.Close()
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
	})
	<-c.done
}

var _ core.AudioIO = (*audioIO)(nil)
