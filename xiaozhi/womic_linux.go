//go:build linux && !app

package xiaozhi

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thesyncim/gopus"

	"workdayAlarmClock/conf"
)

// WO Mic 兼容服务（Linux 侧）：
// 官方 PC 客户端 + 虚拟声卡驱动照常用，设备这边冒充官方手机端。
//
// 协议（社区逆向，全部明文大端）：
//   - TCP 8125 控制：[1B cmd][4B BE len][payload]
//     0x65 版本检查 -> 回 65 00000002 00 04
//     0x66 编码配置 -> payload [codec][rateIdx][客户端 UDP 端口 4B]，回 66 00000001 00
//     0x67 开始采集 -> 回 67 00000001 00，开始往客户端 UDP 端口发音频
//     0x68 停止采集；0x69 心跳（无应答，只重置超时）
//   - UDP 音频（设备 -> 电脑）：11 字节头
//     [04 00][len 2B = 总长-4][seq 2B][时间戳 4B(ms)][05] + 裸 Opus 包
//
// 音频链路：
//   - 小智会话采集（ALSA / arecord / tinycap / 四麦前端）在跑时，直接从它交给上行的同一份
//     处理后 PCM 旁路一份（60ms 16k 帧，拆成 20ms 后按 16k Opus 编码）；
//     小智开始采集前先让兜底采集让出麦克风，结束后再自动接回。
//   - 小智没占麦时，兜底采集默认开 48kHz 单声道（arecord / tinycap / 内置 ALSA，自动增益按「WoMic自动增益」开关），
//     直接按 48k Opus 编码；48k 打不开时先用 ALSA plug 转 48k，plug 也不行就退到 16k 采集按 16k Opus 发。
//     有四麦前端且开了语音唤醒时优先接四麦前端（16k）。
//   - 不重采样、不强制 Opus 带宽：16k 来源就 16k Opus，48k 来源就 48k Opus。
//   - 发送节拍自适应：默认直通；观测到帧间空窗 >45ms（60ms 成帧 / 采集攒批）就按
//     最大空窗动态攒预缓冲，再按 20ms 左右节拍平滑发送。

const (
	womicTapRate         = 16000
	womicTapFrameSamples = 320 // 20ms @ 16k
	womicTapBitrate      = 24000
	womicFallbackRate    = 48000
	womicFallbackSamples = 960 // 20ms @ 48k
	womicFallbackBitrate = 48000
	womicFrameMs         = 20
	womicComplexity      = 2
	womicQueueCapacity   = 40
	womicHeartbeat       = 6 * time.Second

	womicBurstGapThreshold = 45 * time.Millisecond
	womicLowWater          = 6
	womicHighWater         = 16

	womicModeDirect = 1
	womicModeBursty = 2
)

var (
	womicLifecycleMu sync.Mutex
	womicActive      atomic.Pointer[womicServer]

	womicInputMu  sync.Mutex
	womicInputDev = "default"
)

// womicConfigureInput 小智启动时把它的采集设备名同步过来，WO Mic 兜底采集复用同一个设备。
func womicConfigureInput(device string) {
	if device == "" {
		device = "default"
	}
	womicInputMu.Lock()
	womicInputDev = device
	womicInputMu.Unlock()
}

func womicCurrentInput() string {
	womicInputMu.Lock()
	defer womicInputMu.Unlock()
	return womicInputDev
}

func womicLogf(format string, args ...any) {
	log.Printf("WoMic："+format+"\n", args...)
}

func (s *womicServer) log(msg string) { womicLogf("%s", msg) }

type womicFrame struct {
	samples []int16 // 20ms 单声道 PCM：16k 时 320 样本，48k 时 960 样本
	rate    int     // 16000 或 48000
}

type womicServer struct {
	port     int
	stopOnce sync.Once
	ctrlStop chan struct{}
	ctrlDone chan struct{}

	// ---- 协议 / 当前客户端 / 推流状态（mu 保护） ----
	mu            sync.Mutex
	running       bool
	listener      net.Listener
	client        net.Conn
	clientIP      net.IP
	clientUDPPort int
	streaming     bool
	streamGen     int
	streamStop    chan struct{}
	heartbeatAt   time.Time
	udpConn       *net.UDPConn
	writeMu       sync.Mutex // 控制回复与 USB 模式音频帧共用 TCP 连接，写操作互斥
	pcmQueue      chan womicFrame

	// ---- 到达节奏统计（arrivalMu 保护） ----
	arrivalMu  sync.Mutex
	statFrames int64
	statLast   time.Time
	gapRing    [12]time.Duration
	gapIndex   int
	gapCount   int

	// ---- 兜底采集与麦克风协调（micMu 保护；持 micMu 时可再取 mu，反向不允许） ----
	micMu                 sync.Mutex
	fallback              captureSource
	xiaozhiCapturing      bool
	suppressFallbackUntil time.Time
	fallbackRetryAt       time.Time
}

// womicTapFrame 小智会话采集线程每 60ms 调一次（16k 960 样本，已过自动增益）。
// 拆成 3 个 20ms 帧入队，只做拷贝，不能阻塞采集线程。
func womicTapFrame(pcm []int16) {
	s := womicActive.Load()
	if s == nil {
		return
	}
	s.tapFrame16k(pcm)
}

// womicBeforeXiaozhiCapture 小智马上要开自己的采集：同步停掉并交出兜底采集的麦克风。
func womicBeforeXiaozhiCapture() {
	if s := womicActive.Load(); s != nil {
		s.beforeXiaozhiCapture()
	}
}

// womicOnXiaozhiCaptureEnded 小智采集结束（或启动失败）：清标记，稍后自动接回兜底采集。
func womicOnXiaozhiCaptureEnded() {
	if s := womicActive.Load(); s != nil {
		s.onXiaozhiCaptureEnded()
	}
}

// StartWoMic 启动 WO Mic 兼容服务。已启动且端口相同时为幂等操作。
func StartWoMic(opts WoMicOptions) error {
	womicLifecycleMu.Lock()
	defer womicLifecycleMu.Unlock()

	port := opts.Port
	if port <= 0 {
		port = WoMicDefaultPort
	}
	device := opts.InputDevice
	if device != "" {
		womicConfigureInput(device)
	}
	setWoMicAutoGain(opts.AutoGain)
	if cur := womicActive.Load(); cur != nil {
		if cur.port == port {
			return nil
		}
		womicActive.Store(nil)
		cur.stop()
	}

	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		womicLogf("服务启动失败：%v", err)
		return err
	}
	s := &womicServer{
		port:     port,
		ctrlStop: make(chan struct{}),
		ctrlDone: make(chan struct{}),
	}
	s.mu.Lock()
	s.running = true
	s.listener = ln
	s.mu.Unlock()
	womicActive.Store(s)
	go s.acceptLoop(ln)
	go s.controlLoop()
	womicLogf("请用WoMic官方的电脑客户端Wi-Fi模式连接左上角IP，端口%d", port)
	return nil
}

// StopWoMic 停止 WO Mic 兼容服务，可重复调用。
func StopWoMic() {
	womicLifecycleMu.Lock()
	s := womicActive.Swap(nil)
	womicLifecycleMu.Unlock()
	if s != nil {
		s.stop()
	}
}

func (s *womicServer) stop() {
	s.stopOnce.Do(func() { close(s.ctrlStop) })
	<-s.ctrlDone

	s.mu.Lock()
	s.running = false
	ln := s.listener
	s.listener = nil
	client := s.client
	s.client = nil
	s.clientIP = nil
	s.clientUDPPort = 0
	s.streaming = false
	s.streamGen++
	if s.streamStop != nil {
		close(s.streamStop)
		s.streamStop = nil
	}
	s.pcmQueue = nil
	udp := s.udpConn
	s.udpConn = nil
	s.mu.Unlock()

	if ln != nil {
		_ = ln.Close()
	}
	if client != nil {
		_ = client.Close()
	}
	if udp != nil {
		_ = udp.Close()
	}
	s.stopFallback()
	womicLogf("服务已停止")
}

func (s *womicServer) stopRequested() bool {
	select {
	case <-s.ctrlStop:
		return true
	default:
		return false
	}
}

func (s *womicServer) acceptLoop(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		s.attachClient(conn)
	}
}

func (s *womicServer) attachClient(conn net.Conn) {
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	ip := remoteIPv4(conn.RemoteAddr())
	s.mu.Lock()
	old := s.client
	s.client = conn
	s.clientIP = ip
	s.clientUDPPort = 0
	s.mu.Unlock()

	if old != nil {
		_ = old.Close()
		s.stopStreaming("新的客户端接入")
		s.log("新的客户端接入，已断开旧连接")
	}
	s.stopFallback()
	s.log(fmt.Sprintf("电脑客户端已连接 %s", ip.String()))
	go s.clientLoop(conn)
}

func remoteIPv4(addr net.Addr) net.IP {
	if addr == nil {
		return net.IPv4zero
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		host = addr.String()
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return net.IPv4zero
	}
	if v4 := ip.To4(); v4 != nil {
		return v4
	}
	return ip
}

func (s *womicServer) clientLoop(conn net.Conn) {
	defer func() {
		_ = conn.Close()
		s.onClientClosed(conn)
	}()
	reader := bufio.NewReader(conn)
	for {
		header := make([]byte, 5)
		if _, err := io.ReadFull(reader, header); err != nil {
			return
		}
		cmd := header[0]
		n := binary.BigEndian.Uint32(header[1:5])
		if n > 64*1024 {
			s.log(fmt.Sprintf("收到非法控制帧长度 %d", n))
			return
		}
		payload := make([]byte, n)
		if n > 0 {
			if _, err := io.ReadFull(reader, payload); err != nil {
				return
			}
		}
		s.handleCommand(conn, cmd, payload)
	}
}

func (s *womicServer) onClientClosed(conn net.Conn) {
	s.mu.Lock()
	current := s.client == conn
	if current {
		s.client = nil
		s.clientIP = nil
		s.clientUDPPort = 0
	}
	s.mu.Unlock()
	if current {
		s.stopStreaming("电脑客户端断开")
		s.log("电脑客户端已断开")
	}
}

func (s *womicServer) handleCommand(conn net.Conn, cmd byte, payload []byte) {
	switch cmd {
	case 0x65:
		s.log("客户端版本检查")
		s.reply(conn, 0x65, []byte{0x00, 0x04})

	case 0x66:
		if len(payload) < 6 {
			s.log(fmt.Sprintf("0x66 配置长度不对 %d", len(payload)))
			s.reply(conn, 0x66, []byte{0x00})
			return
		}
		codec := payload[0]
		rateIdx := payload[1]
		port := int(binary.BigEndian.Uint32(payload[2:6]))
		s.mu.Lock()
		if s.client == conn {
			s.clientUDPPort = port
		}
		s.mu.Unlock()
		s.log(fmt.Sprintf("编码配置 codec=%d 采样率档=%d 客户端UDP端口=%d", codec, rateIdx, port))
		s.reply(conn, 0x66, []byte{0x00})

	case 0x67:
		// USB 模式音频和 0x67 回复共用 TCP 连接，先回包再启动发送，避免音频帧抢在回复前面
		s.reply(conn, 0x67, []byte{0x00})
		started := s.startStreaming()
		if started {
			s.log("开始采集并发送音频")
			go playWomicChime(func(msg string) { womicLogf("%s", msg) })
		}

	case 0x68:
		s.stopStreaming("电脑端停止采集")

	case 0x69:
		s.mu.Lock()
		s.heartbeatAt = time.Now().Add(womicHeartbeat)
		s.mu.Unlock()

	default:
		s.log(fmt.Sprintf("忽略未知指令 0x%02x（长度 %d）", cmd, len(payload)))
	}
}

func (s *womicServer) reply(conn net.Conn, cmd byte, payload []byte) {
	frame := make([]byte, 5+len(payload))
	frame[0] = cmd
	binary.BigEndian.PutUint32(frame[1:5], uint32(len(payload)))
	copy(frame[5:], payload)
	s.writeMu.Lock()
	_, err := conn.Write(frame)
	s.writeMu.Unlock()
	if err != nil && !s.stopRequested() {
		s.log(fmt.Sprintf("回复指令 0x%02x 失败：%v", cmd, err))
	}
}

func (s *womicServer) ensureUDPLocked() *net.UDPConn {
	if s.udpConn != nil {
		return s.udpConn
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: s.port})
	if err != nil {
		conn, err = net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	}
	if err != nil {
		s.log("UDP 端口创建失败：" + err.Error())
		return nil
	}
	s.udpConn = conn
	return conn
}

func (s *womicServer) startStreaming() bool {
	s.mu.Lock()
	var (
		gen    int
		stopCh chan struct{}
		q      chan womicFrame
		ip     net.IP
		port   int
		udp    *net.UDPConn
		conn   net.Conn
	)
	if !s.running {
		s.mu.Unlock()
		return false
	}
	ip = s.clientIP
	port = s.clientUDPPort
	conn = s.client
	if conn == nil {
		s.mu.Unlock()
		return false
	}
	// 0x66 上报端口为 0 是 USB 模式：音频直接走 TCP 控制连接，不需要 UDP socket
	if port > 0 {
		if ip == nil {
			s.mu.Unlock()
			return false
		}
		udp = s.ensureUDPLocked()
		if udp == nil {
			s.mu.Unlock()
			return false
		}
	}
	if s.streamStop != nil {
		close(s.streamStop)
		s.streamStop = nil
	}
	s.resetArrivalLocked()
	q = make(chan womicFrame, womicQueueCapacity)
	s.pcmQueue = q
	s.streamGen++
	gen = s.streamGen
	stopCh = make(chan struct{})
	s.streamStop = stopCh
	s.streaming = true
	s.heartbeatAt = time.Now().Add(womicHeartbeat)
	s.mu.Unlock()

	go s.senderLoop(gen, stopCh, q, udp, conn, ip, port)
	return true
}

func (s *womicServer) stopStreaming(reason string) {
	s.mu.Lock()
	if !s.streaming {
		s.mu.Unlock()
		return
	}
	s.streaming = false
	s.streamGen++
	if s.streamStop != nil {
		close(s.streamStop)
		s.streamStop = nil
	}
	s.pcmQueue = nil
	s.mu.Unlock()
	s.log(fmt.Sprintf("停止发送音频（%s）", reason))
	s.stopFallback()
}

func (s *womicServer) isStreaming() bool {
	s.mu.Lock()
	v := s.streaming
	s.mu.Unlock()
	return v
}

func (s *womicServer) isStreamingGen(gen int) bool {
	s.mu.Lock()
	v := s.running && s.streaming && s.streamGen == gen
	s.mu.Unlock()
	return v
}

// heartbeatExpired 检查当前推流是否超过 6 秒没收到 0x69；超时就停发并返回 true。
func (s *womicServer) heartbeatExpired(gen int) bool {
	s.mu.Lock()
	if !s.streaming || s.streamGen != gen {
		s.mu.Unlock()
		return true
	}
	if time.Now().Before(s.heartbeatAt) {
		s.mu.Unlock()
		return false
	}
	s.streaming = false
	s.streamGen++
	if s.streamStop != nil {
		close(s.streamStop)
		s.streamStop = nil
	}
	s.pcmQueue = nil
	s.mu.Unlock()
	s.log("6 秒未收到客户端心跳，停止发送音频")
	s.stopFallback()
	return true
}

// ---------------------------------------------------------------- 采集

func (s *womicServer) tapFrame16k(pcm []int16) {
	s.tapFrames(pcm, womicTapFrameSamples, womicTapRate)
}

// tapFrame48k 兜底 48k 采集线程每 20ms 调一次（960 样本，已过自动增益）。
func (s *womicServer) tapFrame48k(pcm []int16) {
	s.tapFrames(pcm, womicFallbackSamples, womicFallbackRate)
}

func (s *womicServer) tapFrames(pcm []int16, frameSamples, rate int) {
	s.mu.Lock()
	if !s.streaming || s.pcmQueue == nil {
		s.mu.Unlock()
		return
	}
	q := s.pcmQueue
	s.mu.Unlock()
	if len(pcm) < frameSamples {
		return
	}
	now := time.Now()
	for off := 0; off+frameSamples <= len(pcm); off += frameSamples {
		chunk := make([]int16, frameSamples)
		copy(chunk, pcm[off:off+frameSamples])
		s.enqueueFrame(q, womicFrame{samples: chunk, rate: rate}, now)
	}
}

func (s *womicServer) enqueueFrame(q chan womicFrame, frame womicFrame, now time.Time) {
	s.noteArrival(now)
	select {
	case q <- frame:
	default:
		select {
		case <-q:
		default:
		}
		select {
		case q <- frame:
		default:
		}
	}
}

func (s *womicServer) noteArrival(now time.Time) {
	s.arrivalMu.Lock()
	if s.statFrames > 0 {
		gap := now.Sub(s.statLast)
		if gap >= 0 && gap <= time.Second {
			s.gapRing[s.gapIndex] = gap
			s.gapIndex = (s.gapIndex + 1) % len(s.gapRing)
			if s.gapCount < len(s.gapRing) {
				s.gapCount++
			}
		}
	}
	s.statFrames++
	s.statLast = now
	s.arrivalMu.Unlock()
}

func (s *womicServer) resetArrivalLocked() {
	s.arrivalMu.Lock()
	s.statFrames = 0
	s.statLast = time.Time{}
	s.gapIndex = 0
	s.gapCount = 0
	for i := range s.gapRing {
		s.gapRing[i] = 0
	}
	s.arrivalMu.Unlock()
}

func (s *womicServer) arrivalMaxGap() time.Duration {
	s.arrivalMu.Lock()
	defer s.arrivalMu.Unlock()
	var max time.Duration
	for i := 0; i < s.gapCount; i++ {
		if s.gapRing[i] > max {
			max = s.gapRing[i]
		}
	}
	return max
}

// requiredPrebufferFrames 突发模式下按最大到达空窗算预缓冲：ceil(空窗/20ms)+4 帧，限制 7~16 帧。
// 例：60ms 成帧空隙 -> 7 帧（140ms）。
func requiredPrebufferFrames(maxGap time.Duration) int {
	gapFrames := int((maxGap + womicFrameMs*time.Millisecond - 1) / (womicFrameMs * time.Millisecond))
	n := gapFrames + 4
	if n < 7 {
		n = 7
	}
	if n > 16 {
		n = 16
	}
	return n
}

// ---------------------------------------------------------------- 兜底采集与麦克风协调

func (s *womicServer) controlLoop() {
	defer close(s.ctrlDone)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctrlStop:
			return
		case now := <-ticker.C:
			s.maintainFallback(now)
		}
	}
}

// maintainFallback 由 100ms 定时器驱动：没有小智采集在跑、又在推流时，用同一套采集后端开兜底麦。
func (s *womicServer) maintainFallback(now time.Time) {
	s.micMu.Lock()
	defer s.micMu.Unlock()
	if s.fallback != nil && (!s.isStreaming() || s.xiaozhiCapturing) {
		s.fallback.close()
		s.fallback = nil
		s.log("停止兜底采集")
	}
	if !s.isStreaming() || s.xiaozhiCapturing {
		return
	}
	if s.fallback != nil {
		return
	}
	if now.Before(s.suppressFallbackUntil) || now.Before(s.fallbackRetryAt) {
		return
	}
	beginCapture()
	// 1) 开了小智语音唤醒且有四麦前端的设备：待机时前端服务本来就在跑、占着麦克风，
	// 直接接它的输出（和会话采集共用同一个 consumer）最稳，不跟它抢 /dev/mic。
	if rnsAvailable() && conf.Cfg.Xiaozhi.Enabled && conf.Cfg.Xiaozhi.WakeEnabled {
		if rerr := startRNSCapture(func(pcm []int16, _ float64) {
			s.tapFrame16k(pcm)
		}, func(msg string) { s.log(msg) }); rerr == nil {
			s.fallback = womicRNSSource{}
			s.log("16k 兜底麦克风已就绪（rns(4mic)）")
			return
		} else {
			s.log("接入四麦前端失败，改用系统录音：" + rerr.Error())
		}
	}
	// 2) 普通兜底：优先 48k 单声道采集（48k 打不开时内部会走 plug，再不行走 16k），按实际采样率 Opus 发送
	if src48, err48 := openWomic48kCapture(womicCurrentInput(), func(msg string) { s.log(msg) }); err48 == nil {
		s.fallback = src48
		rate := womicFallbackRate
		if rs, ok := src48.(interface{ Rate() int }); ok && rs.Rate() > 0 {
			rate = rs.Rate()
		}
		if rate == womicTapRate {
			src48.start(func(pcm []int16, _ float64) {
				s.tapFrame16k(pcm)
			})
		} else {
			src48.start(func(pcm []int16, _ float64) {
				s.tapFrame48k(pcm)
			})
		}
		s.log(fmt.Sprintf("%dk 兜底麦克风已就绪（%s）", rate/1000, src48.Backend()))
		return
	} else {
		s.log("打开 48k 兜底麦克风失败，改用 16k 采集：" + err48.Error())
	}
	// 3) 48k 打不开（老设备/工具不支持）就退回原 16k 采集
	src, err := openCapture(womicCurrentInput(), func(msg string) { s.log(msg) })
	if err != nil {
		s.fallbackRetryAt = now.Add(3 * time.Second)
		s.log("打开兜底麦克风失败：" + err.Error())
		return
	}
	s.fallback = src
	src.start(func(pcm []int16, _ float64) {
		s.tapFrame16k(pcm)
	})
	s.log(fmt.Sprintf("16k 兜底麦克风已就绪（%s）", src.Backend()))
}

// womicRNSSource 四麦前端待机复用：start 的时候已经通过 startRNSCapture 接好，
// close 只把 consumer 摘掉，不杀前端服务（它归小智唤醒的 wakeWatcher 管）。
type womicRNSSource struct{}

func (womicRNSSource) start(func([]int16, float64)) {}
func (womicRNSSource) close()                       { stopRNSCapture() }
func (womicRNSSource) Backend() string              { return "rns(4mic)" }
func (womicRNSSource) Channels() int                { return 1 }

func (s *womicServer) stopFallback() {
	s.micMu.Lock()
	if s.fallback != nil {
		s.fallback.close()
		s.fallback = nil
		s.log("停止兜底采集")
	}
	s.micMu.Unlock()
}

func (s *womicServer) beforeXiaozhiCapture() {
	s.micMu.Lock()
	s.xiaozhiCapturing = true
	s.suppressFallbackUntil = time.Now().Add(1500 * time.Millisecond)
	if s.fallback != nil {
		s.fallback.close()
		s.fallback = nil
		s.log("小智要用麦克风，暂停兜底采集")
	}
	s.micMu.Unlock()
}

func (s *womicServer) onXiaozhiCaptureEnded() {
	s.micMu.Lock()
	s.xiaozhiCapturing = false
	s.suppressFallbackUntil = time.Now().Add(300 * time.Millisecond)
	s.micMu.Unlock()
}

// ---------------------------------------------------------------- 发送线程（自适应节拍）

type womicOpusEncoder struct {
	enc *gopus.Encoder
}

func newWomicEncoder(sampleRate, bitrate, frameSamples int) (*womicOpusEncoder, error) {
	enc, err := gopus.NewEncoder(gopus.EncoderConfig{
		SampleRate:  sampleRate,
		Channels:    1,
		Application: gopus.ApplicationVoIP,
	})
	if err != nil {
		return nil, err
	}
	if err = enc.SetBitrate(bitrate); err == nil {
		err = enc.SetComplexity(womicComplexity)
	}
	if err == nil {
		err = enc.SetBitrateMode(gopus.BitrateModeVBR)
	}
	if err == nil {
		err = enc.SetFrameSize(frameSamples)
	}
	if err == nil {
		err = enc.SetExpertFrameDuration(gopus.ExpertFrameDuration20Ms)
	}
	if err != nil {
		return nil, err
	}
	return &womicOpusEncoder{enc: enc}, nil
}

func (e *womicOpusEncoder) encode(pcm []int16) ([]byte, bool) {
	out := make([]byte, 1500)
	n, err := e.enc.EncodeInt16(pcm, out)
	if err != nil || n <= 0 {
		return nil, false
	}
	return out[:n], true
}

func (s *womicServer) senderLoop(gen int, stopCh <-chan struct{}, queue <-chan womicFrame, udp *net.UDPConn, conn net.Conn, ip net.IP, port int) {
	// 16k 帧用 16k 编码器、48k 帧用 48k 编码器；不重采样、不强制带宽，交给 Opus 按输入采样率自动选
	enc16, err := newWomicEncoder(womicTapRate, womicTapBitrate, womicTapFrameSamples)
	if err != nil {
		s.log("Opus 16k 编码器创建失败：" + err.Error())
		s.stopStreaming("Opus 编码器创建失败")
		return
	}
	enc48, err := newWomicEncoder(womicFallbackRate, womicFallbackBitrate, womicFallbackSamples)
	if err != nil {
		s.log("Opus 48k 编码器创建失败：" + err.Error())
		s.stopStreaming("Opus 编码器创建失败")
		return
	}
	var (
		mode       = womicModeDirect
		primed     bool
		nextSend   time.Time
		pending    *womicFrame
		seq        int
		tsMs       int
		sendWarned bool
	)
	emit := func(frame womicFrame) {
		encoder := enc16
		if frame.rate == womicFallbackRate {
			encoder = enc48
		}
		opus, ok := encoder.encode(frame.samples)
		if !ok {
			return
		}
		if s.sendAudioPacket(gen, udp, conn, ip, port, opus, seq, tsMs) {
			seq = (seq + 1) & 0xFFFF
			tsMs += womicFrameMs
		} else if !sendWarned && s.isStreamingGen(gen) {
			sendWarned = true
			s.log("音频发送失败，请检查网络")
		}
	}
	stopped := func() bool {
		select {
		case <-stopCh:
			return true
		default:
			return false
		}
	}

	for {
		if stopped() || !s.isStreamingGen(gen) {
			return
		}
		if s.heartbeatExpired(gen) {
			return
		}

		if mode == womicModeDirect {
			if s.arrivalMaxGap() > womicBurstGapThreshold {
				mode = womicModeBursty
				primed = false
				continue
			}
			var frame *womicFrame
			if pending != nil {
				frame = pending
				pending = nil
			} else {
				select {
				case <-stopCh:
					return
				case f := <-queue:
					frame = &f
				case <-time.After(100 * time.Millisecond):
					continue
				}
			}
			// 等帧期间统计可能已刷新：若这是攒批的第一帧，保留它转突发模式
			if s.arrivalMaxGap() > womicBurstGapThreshold {
				pending = frame
				mode = womicModeBursty
				primed = false
				continue
			}
			emit(*frame)
			continue
		}

		// 突发模式：先攒按观测空窗算出来的预缓冲，再按 20ms 左右节拍一帧一帧发
		if !primed {
			need := requiredPrebufferFrames(s.arrivalMaxGap())
			backlog := len(queue)
			if pending != nil {
				backlog++
			}
			if backlog < need {
				select {
				case <-stopCh:
					return
				case <-time.After(10 * time.Millisecond):
				}
				continue
			}
			primed = true
			nextSend = time.Now()
		}
		if wait := time.Until(nextSend); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-stopCh:
				timer.Stop()
				return
			case <-timer.C:
			}
			continue
		}
		var (
			frame   womicFrame
			got     bool
			starved bool
		)
		if pending != nil {
			frame = *pending
			pending = nil
			got = true
		} else {
			select {
			case frame = <-queue:
				got = true
			default:
			}
		}
		if !got {
			select {
			case <-stopCh:
				return
			case frame = <-queue:
				starved = true
			case <-time.After(100 * time.Millisecond):
				continue
			}
		}
		emit(frame)

		backlog := len(queue)
		interval := 20 * time.Millisecond
		switch {
		case backlog >= womicHighWater:
			interval = 17500 * time.Microsecond
		case backlog <= womicLowWater:
			interval = 21500 * time.Microsecond
		}
		after := time.Now()
		if starved {
			nextSend = after.Add(interval)
		} else {
			scheduled := nextSend.Add(interval)
			if after.Sub(scheduled) > 60*time.Millisecond {
				nextSend = after.Add(interval)
			} else {
				nextSend = scheduled
			}
		}
	}
}

func (s *womicServer) sendAudioPacket(gen int, udp *net.UDPConn, conn net.Conn, ip net.IP, port int, opus []byte, seq, tsMs int) bool {
	if !s.isStreamingGen(gen) {
		return false
	}
	total := 11 + len(opus)
	pkt := make([]byte, total)
	pkt[0] = 0x04
	pkt[1] = 0x00
	binary.BigEndian.PutUint16(pkt[2:4], uint16(total-4))
	binary.BigEndian.PutUint16(pkt[4:6], uint16(seq))
	binary.BigEndian.PutUint32(pkt[6:10], uint32(tsMs))
	pkt[10] = 0x05
	copy(pkt[11:], opus)
	if port == 0 {
		// USB 模式：音频帧直接写进同一条 TCP 控制连接
		if conn == nil {
			return false
		}
		s.writeMu.Lock()
		_, err := conn.Write(pkt)
		s.writeMu.Unlock()
		return err == nil
	}
	if udp == nil {
		return false
	}
	_, err := udp.WriteToUDP(pkt, &net.UDPAddr{IP: ip, Port: port})
	return err == nil
}
