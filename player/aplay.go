//go:build linux && !app

package player

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hajimehoshi/go-mp3"
	"github.com/zanjie1999/httpme"
)

var (
	pcmStreamMu sync.Mutex
	pcmStream   io.ReadCloser
)

const pcmNetworkRetryLimit = 2

type reconnectingHTTPStream struct {
	mu            sync.Mutex
	url           string
	body          io.ReadCloser
	offset        int64
	contentLength int64
	retries       int
	pendingErr    error
	closed        bool
}

func newReconnectingHTTPStream(url string) (*reconnectingHTTPStream, error) {
	resp, err := requestMP3Stream(url, 0)
	if err != nil {
		return nil, err
	}
	return &reconnectingHTTPStream{
		url:           url,
		body:          resp.Body,
		contentLength: responseTotalLength(resp),
	}, nil
}

// TotalSize 供 streamSize 用：CBR 估算总时长要靠它（-1 表示服务端没给）
func (s *reconnectingHTTPStream) TotalSize() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.contentLength
}

func (s *reconnectingHTTPStream) Read(p []byte) (int, error) {
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return 0, io.ErrClosedPipe
		}
		body := s.body
		readErr := s.pendingErr
		s.pendingErr = nil
		s.mu.Unlock()

		if readErr == nil {
			n, err := body.Read(p)
			s.mu.Lock()
			s.offset += int64(n)
			if n > 0 && err != nil {
				s.pendingErr = err
			}
			closed := s.closed
			s.mu.Unlock()
			if n > 0 {
				return n, nil
			}
			if err == nil {
				return 0, nil
			}
			if closed {
				return 0, err
			}
			readErr = err
		}

		if readErr == io.EOF && s.downloadComplete() {
			return 0, io.EOF
		}
		for {
			if !s.canReconnect() {
				return 0, readErr
			}
			if err := s.reconnect(readErr); err != nil {
				readErr = err
				continue
			}
			break
		}
	}
}

func (s *reconnectingHTTPStream) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	body := s.body
	s.mu.Unlock()
	return body.Close()
}

func (s *reconnectingHTTPStream) downloadComplete() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.contentLength >= 0 && s.offset >= s.contentLength
}

func (s *reconnectingHTTPStream) canReconnect() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && s.retries < pcmNetworkRetryLimit
}

func (s *reconnectingHTTPStream) reconnect(cause error) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return io.ErrClosedPipe
	}
	s.retries++
	attempt := s.retries
	offset := s.offset
	s.mu.Unlock()

	log.Printf("网络播放中断，已读取 %d 字节，重连 (%d/%d): %v", offset, attempt, pcmNetworkRetryLimit, cause)
	resp, err := requestMP3Stream(s.url, offset)
	if err != nil {
		return err
	}
	partial := resp.StatusCode == http.StatusPartialContent
	if partial && !strings.HasPrefix(resp.Header.Get("Content-Range"), "bytes "+strconv.FormatInt(offset, 10)+"-") {
		resp.Body.Close()
		return fmt.Errorf("unexpected content range: %s", resp.Header.Get("Content-Range"))
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		resp.Body.Close()
		return io.ErrClosedPipe
	}
	oldBody := s.body
	s.body = resp.Body
	s.pendingErr = nil
	if total := responseTotalLength(resp); total >= 0 {
		s.contentLength = total
	}
	s.mu.Unlock()
	oldBody.Close()

	if !partial && offset > 0 {
		if _, err = io.CopyN(io.Discard, resp.Body, offset); err != nil {
			return fmt.Errorf("skip %d downloaded bytes: %w", offset, err)
		}
	}
	return nil
}

func defaultShellPlayer() string {
	if alsaBackendAvailable() {
		return "alsa"
	}
	for _, player := range []string{"aplay", "tinyplay"} {
		if path, err := exec.LookPath(player); err == nil {
			return path
		}
	}
	return "aplay"
}

func usePCMPlayer() bool {
	name := filepath.Base(ShellPlayer)
	return name == "alsa" || name == "aplay" || name == "tinyplay" || name == "kindle"
}

func isKindle() bool {
	return filepath.Base(ShellPlayer) == "kindle"
}

func isTinyPlay() bool {
	return filepath.Base(ShellPlayer) == "tinyplay"
}

func isDirectALSA() bool {
	return filepath.Base(ShellPlayer) == "alsa"
}

// aplayPipe 音乐播放用的 aplay 子进程，可以杀掉再重建。
//
// 为什么要重建：ALSA 的播放设备是独占的，暂停时只要 fd 还在，别的程序
// （小智的 TTS、唤醒提示音）拿到的就是 EBUSY。而 aplay 没有"只让出设备、
// 不结束播放"的能力——SIGSTOP 只是冻住进程，fd 照样开着——所以只能杀掉。
type aplayPipe struct {
	rate int

	mu     sync.Mutex
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	paused bool
	resume chan struct{}
	closed bool
}

var (
	musicPipeMu sync.Mutex
	musicPipe   *aplayPipe
)

func newAplayPipe(rate int) *aplayPipe {
	return &aplayPipe{rate: rate}
}

func setMusicPipe(p *aplayPipe) {
	musicPipeMu.Lock()
	musicPipe = p
	musicPipeMu.Unlock()
}

func clearMusicPipe(p *aplayPipe) {
	musicPipeMu.Lock()
	if musicPipe == p {
		musicPipe = nil
	}
	musicPipeMu.Unlock()
}

func activeMusicPipe() *aplayPipe {
	musicPipeMu.Lock()
	defer musicPipeMu.Unlock()
	return musicPipe
}

// Write 暂停时先让出设备：杀掉子进程，然后卡在这里等恢复。
// 恢复后用同一块数据重建子进程，所以这一块音频不会丢。
func (p *aplayPipe) Write(b []byte) (int, error) {
	for {
		p.mu.Lock()
		for p.paused {
			wait := p.resume
			p.mu.Unlock()
			<-wait
			p.mu.Lock()
		}
		if p.closed {
			p.mu.Unlock()
			return 0, io.ErrClosedPipe
		}
		if p.cmd == nil {
			if err := p.startLocked(); err != nil {
				p.mu.Unlock()
				return 0, err
			}
		}
		stdin := p.stdin
		p.mu.Unlock()

		n, err := stdin.Write(b)
		if err == nil {
			return n, nil
		}
		p.mu.Lock()
		p.killLocked()
		paused := p.paused
		p.mu.Unlock()
		if paused {
			// 是我们为了暂停杀掉的，不是真失败；恢复后把这一块重写一遍
			continue
		}
		return n, err
	}
}

func (p *aplayPipe) startLocked() error {
	cmd := pcmCommand(p.rate)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := startUnixCmd(cmd); err != nil {
		_ = stdin.Close()
		return err
	}
	p.cmd, p.stdin = cmd, stdin
	return nil
}

func (p *aplayPipe) killLocked() {
	if p.stdin != nil {
		_ = p.stdin.Close()
		p.stdin = nil
	}
	if p.cmd != nil {
		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		_ = p.cmd.Wait()
		clearUnixCmd(p.cmd)
		p.cmd = nil
	}
}

// Pause 让出设备：子进程直接杀掉。
func (p *aplayPipe) Pause() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.paused || p.closed {
		return
	}
	p.paused = true
	p.resume = make(chan struct{})
	p.killLocked()
}

// Resume 放行写线程；下一块写入时会按同一套参数重建子进程。
func (p *aplayPipe) Resume() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.paused {
		return
	}
	p.paused = false
	if p.resume != nil {
		close(p.resume)
		p.resume = nil
	}
}

// Stop 正常收尾：关掉管道让 aplay 把缓冲里剩下的音频播完，再回收进程。
// 暂停时子进程已经没了，直接返回。
func (p *aplayPipe) Stop() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.paused = false
	if p.resume != nil {
		close(p.resume)
		p.resume = nil
	}
	if p.cmd == nil {
		return nil
	}
	if p.stdin != nil {
		_ = p.stdin.Close()
		p.stdin = nil
	}
	err := p.cmd.Wait()
	clearUnixCmd(p.cmd)
	p.cmd = nil
	return err
}

func pcmURL(url string) error {
	if isDirectALSA() {
		return alsaPlayURL(url)
	}
	stream, err := openMP3(url)
	if err != nil {
		return err
	}
	if playbackCanceled(url) {
		stream.Close()
		return fmt.Errorf("playback canceled")
	}
	if !setPCMStream(url, stream) {
		stream.Close()
		return fmt.Errorf("playback canceled")
	}
	defer func() {
		stream.Close()
		clearPCMStream(stream)
	}()
	if playbackCanceled(url) {
		return fmt.Errorf("playback canceled")
	}

	// 时长要在解码前探：Peek 不消费流，探完把同一个 reader 交给解码器
	br := bufio.NewReaderSize(stream, 64*1024)
	SetDurationMs(probeStream(br, streamSize(stream)))

	decoder, err := mp3.NewDecoder(br)
	if err != nil {
		return fmt.Errorf("decode mp3: %w", err)
	}
	SetPCMRate(decoder.SampleRate())
	// aplay 走一条可以随时释放的管道。暂停时只把设备让出去是不够的——
	// SIGSTOP 冻住的进程照样占着 fd——必须把子进程杀掉，恢复时按同一套参数
	// 重建，接着喂同一个解码器。代价是丢弃管道+声卡缓冲里那 ~100ms。
	// tinyplay/kindle 没有重建流程（tinyplay 每次都要重发 WAV 头），保持原样。
	var pipe *aplayPipe
	var writer io.Writer
	var cmd *exec.Cmd
	var stdin io.WriteCloser
	if filepath.Base(ShellPlayer) == "aplay" {
		pipe = newAplayPipe(decoder.SampleRate())
		if IsPaused {
			pipe.Pause()
		}
		setMusicPipe(pipe)
		defer clearMusicPipe(pipe)
		writer = pipe
	} else {
		cmd = pcmCommand(decoder.SampleRate())
		stdin, err = cmd.StdinPipe()
		if err != nil {
			return err
		}
		if err = startUnixCmd(cmd); err != nil {
			return err
		}
		if IsPaused {
			_ = signalUnixCmd(syscall.SIGSTOP)
		}
		writer = stdin
	}

	var copyErr error
	if isTinyPlay() {
		const (
			channels      = uint16(2)
			bitsPerSample = uint16(16)
			headerSize    = uint32(44)
		)
		blockAlign := channels * bitsPerSample / 8
		maxDataSize := (^uint32(0) - (headerSize - 8)) / uint32(blockAlign) * uint32(blockAlign)
		header := make([]byte, headerSize)
		copy(header[0:4], "RIFF")
		binary.LittleEndian.PutUint32(header[4:8], headerSize-8+maxDataSize)
		copy(header[8:12], "WAVE")
		copy(header[12:16], "fmt ")
		binary.LittleEndian.PutUint32(header[16:20], 16)
		binary.LittleEndian.PutUint16(header[20:22], 1)
		binary.LittleEndian.PutUint16(header[22:24], channels)
		binary.LittleEndian.PutUint32(header[24:28], uint32(decoder.SampleRate()))
		binary.LittleEndian.PutUint32(header[28:32], uint32(decoder.SampleRate())*uint32(blockAlign))
		binary.LittleEndian.PutUint16(header[32:34], blockAlign)
		binary.LittleEndian.PutUint16(header[34:36], bitsPerSample)
		copy(header[36:40], "data")
		binary.LittleEndian.PutUint32(header[40:44], maxDataSize)
		_, copyErr = writer.Write(header)
	}
	if copyErr == nil {
		// 包一层计数器：写进管道的字节数就是播放位置（暂停时管道堵塞，计数自然停）
		copyErr = copyWithEQ(&pcmCounter{w: writer}, decoder, decoder.SampleRate())
	}

	if pipe != nil {
		waitErr := pipe.Stop()
		if playbackCanceled(url) {
			return fmt.Errorf("playback canceled")
		}
		if waitErr != nil {
			return waitErr
		}
		return copyErr
	}

	closeErr := stdin.Close()
	waitErr := cmd.Wait()
	clearUnixCmd(cmd)
	if playbackCanceled(url) {
		return fmt.Errorf("playback canceled")
	}
	if waitErr != nil {
		return waitErr
	}
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func playbackCanceled(url string) bool {
	return (IsStop && !IsPlayWeather) || NowUrl != url
}

// copyWithEQ 把解码后的 MP3 PCM 写进播放器管道，顺便过一遍 EQ。
// EQ 未启用时退化成普通的 io.Copy，不多占一块缓冲。
func copyWithEQ(dst io.Writer, src io.Reader, sampleRate int) error {
	if !EQActive() {
		_, err := io.Copy(dst, src)
		return err
	}
	eq := GetEQ()
	eq.SetSampleRate(sampleRate)
	ResetEQState()

	// 按帧对齐的缓冲：一个立体声 S16 帧 4 字节
	const frameBytes = 4
	buf := make([]byte, 16*1024)
	var tail []byte
	for {
		n, readErr := src.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if len(tail) > 0 {
				chunk = append(tail, chunk...)
				tail = nil
			}
			aligned := len(chunk) / frameBytes * frameBytes
			if aligned > 0 {
				eq.Process(chunk[:aligned])
				if _, err := dst.Write(chunk[:aligned]); err != nil {
					return err
				}
			}
			// 不足一帧的尾巴留到下一块，避免滤波器状态被半个采样打乱
			if aligned < len(chunk) {
				tail = append([]byte(nil), chunk[aligned:]...)
			}
		}
		if readErr != nil {
			if readErr == io.EOF && len(tail) > 0 {
				// 收尾的残余字节原样送出，不处理
				_, _ = dst.Write(tail)
			}
			if readErr == io.EOF {
				return nil
			}
			return readErr
		}
	}
}

func pcmCommand(sampleRate int) *exec.Cmd {
	rate := strconv.Itoa(sampleRate)
	if isKindle() {
		return exec.Command("/usr/bin/gst-launch",
			"filesrc", "location=/dev/stdin",
			"!", "audio/x-raw-int,",
			"endianness=(int)1234,",
			"signed=(boolean)true,",
			"width=(int)16,",
			"depth=(int)16,",
			"rate=(int)"+rate+",",
			"channels=(int)2",
			"!", "queue", "!", "mixersink",
		)
	}
	if isTinyPlay() {
		return exec.Command(ShellPlayer, "-", "-i", "wav")
	}
	return exec.Command(ShellPlayer, "-q", "-D", alsaDevice(), "-t", "raw", "-f", "S16_LE", "-c", "2", "-r", rate)
}

func openMP3(url string) (io.ReadCloser, error) {
	if isNetworkURL(url) {
		return newReconnectingHTTPStream(url)
	}
	return os.Open(url)
}

func requestMP3Stream(url string, offset int64) (*http.Response, error) {
	header := httpme.Header{"Accept-Encoding": "identity"}
	if offset > 0 {
		header["Range"] = "bytes=" + strconv.FormatInt(offset, 10) + "-"
	}
	resp, err := httpme.GetStream(url, header)
	if err != nil {
		return nil, err
	}
	if resp.R.StatusCode < http.StatusOK || resp.R.StatusCode >= http.StatusMultipleChoices {
		resp.R.Body.Close()
		return nil, fmt.Errorf("download status: %s", resp.R.Status)
	}
	return resp.R, nil
}

func responseTotalLength(resp *http.Response) int64 {
	if resp.StatusCode != http.StatusPartialContent {
		return resp.ContentLength
	}
	contentRange := resp.Header.Get("Content-Range")
	slash := strings.LastIndexByte(contentRange, '/')
	if slash < 0 || slash == len(contentRange)-1 {
		return -1
	}
	total, err := strconv.ParseInt(contentRange[slash+1:], 10, 64)
	if err != nil {
		return -1
	}
	return total
}

func setPCMStream(url string, stream io.ReadCloser) bool {
	pcmStreamMu.Lock()
	defer pcmStreamMu.Unlock()
	if (IsStop && !IsPlayWeather) || NowUrl != url {
		return false
	}
	if pcmStream != nil {
		_ = pcmStream.Close()
	}
	pcmStream = stream
	return true
}

func clearPCMStream(stream io.ReadCloser) {
	pcmStreamMu.Lock()
	defer pcmStreamMu.Unlock()
	if pcmStream == stream {
		pcmStream = nil
	}
}

func cancelPlatformPlayback() {
	if isDirectALSA() {
		alsaCancelPlayback()
	}
	pcmStreamMu.Lock()
	defer pcmStreamMu.Unlock()
	if pcmStream != nil {
		_ = pcmStream.Close()
		pcmStream = nil
	}
}

func pausePlatformPlayback() error {
	if isDirectALSA() {
		return alsaPausePlayback()
	}
	// aplay：SIGSTOP 不释放 fd，必须杀掉子进程才算真让出设备
	if p := activeMusicPipe(); p != nil {
		p.Pause()
		return nil
	}
	return signalUnixCmd(syscall.SIGSTOP)
}

func resumePlatformPlayback() error {
	if isDirectALSA() {
		return alsaResumePlayback()
	}
	if p := activeMusicPipe(); p != nil {
		p.Resume()
		return nil
	}
	return signalUnixCmd(syscall.SIGCONT)
}

func setPlatformVolume(value string) error {
	if isKindle() {
		return nil
	}
	if isDirectALSA() {
		return alsaSetVolume(value)
	}
	value = strings.TrimSuffix(value, "%") + "%"
	if isTinyPlay() {
		return runTinyMixer(value)
	}
	return runAmixer(value)
}

func changePlatformVolume(value string) error {
	if isKindle() {
		return nil
	}
	if isDirectALSA() {
		return alsaChangeVolume(value)
	}
	if isTinyPlay() {
		return runTinyMixer(value)
	}
	return runAmixer(value)
}

func runTinyMixer(value string) error {
	mixer := "tinymix"
	if playerPath, err := exec.LookPath(ShellPlayer); err == nil {
		if absolutePath, absErr := filepath.Abs(playerPath); absErr == nil {
			sibling := filepath.Join(filepath.Dir(absolutePath), "tinymix")
			if path, lookErr := exec.LookPath(sibling); lookErr == nil {
				mixer = path
			} else if path, lookErr = exec.LookPath("tinymix"); lookErr == nil {
				mixer = path
			}
		}
	}
	output, err := exec.Command(mixer, "controls").CombinedOutput()
	if err != nil {
		return commandOutputError(mixer+" controls", err, output)
	}

	preferred := []string{
		"Master Playback Volume",
		"PCM Playback Volume",
		"Speaker Playback Volume",
		"Master",
		"PCM",
		"Speaker",
		"DAC",
		"Digital",
		"Power Amplifier",
		"DAC LINEOUT",
	}
	var lastErr error
	for _, name := range preferred {
		for _, line := range strings.Split(string(output), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 4 {
				continue
			}
			if _, err := strconv.Atoi(fields[0]); err != nil {
				continue
			}
			values, err := strconv.Atoi(fields[2])
			if err != nil || values < 1 || strings.Join(fields[3:], " ") != name {
				continue
			}
			args := []string{"set", name}
			for i := 0; i < values; i++ {
				args = append(args, value)
			}
			setOutput, setErr := exec.Command(mixer, args...).CombinedOutput()
			if setErr == nil {
				return nil
			}
			lastErr = commandOutputError(mixer+" set "+name, setErr, setOutput)
		}
	}
	if lastErr != nil {
		return lastErr
	}
	return fmt.Errorf("tinymix: no Master/PCM/Speaker volume control")
}

func commandOutputError(command string, err error, output []byte) error {
	message := strings.TrimSpace(string(output))
	if message == "" {
		return fmt.Errorf("%s: %w", command, err)
	}
	return fmt.Errorf("%s: %w: %s", command, err, message)
}

func runAmixer(value string) error {
	var lastErr error
	for _, control := range []string{"Master", "PCM", "Speaker", "DAC", "Digital", "Power Amplifier", "DAC LINEOUT"} {
		if err := exec.Command("amixer", "-q", "sset", control, value).Run(); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	return fmt.Errorf("amixer Master/PCM/Speaker: %w", lastErr)
}

// ScheduleDefaultVolume 启动后延迟一会儿再把系统音量设成默认值：
// Linux 开机后混音器通常停在满格，等声卡/音频服务就绪后再设才有效。
// 等待期间如果已经开始出声（闹钟、手动点播），就不再覆盖当前音量。
func ScheduleDefaultVolume(value string) {
	go func() {
		time.Sleep(10 * time.Second)
		if IsAlarm || !IsStop {
			return
		}
		SetVol(value)
	}()
}
