//go:build linux && !app

// Package xiaozhi 把 core 里的协议逻辑接到真实设备上：
// 管连接生命周期、OTA 配对、麦克风与喇叭、Opus 编解码。
//
// Linux 非 App 形态使用真实实现；其他平台由 stub.go 提供空实现。
package xiaozhi

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"workdayAlarmClock/app"
	"workdayAlarmClock/conf"
	"workdayAlarmClock/player"
	"workdayAlarmClock/xiaozhi/core"
)

var (
	mu      sync.Mutex
	status  = Status{State: "idle"}
	cancel  context.CancelFunc
	running bool
	// trigger 手动开始一轮对话的信号，唤醒词命中发的也是这个
	trigger chan struct{}
	// interruptCh 会话中的打断信号；Trigger 在会话进行时往这里发
	interruptCh chan struct{}
	// endRound 当前这轮的"收场"信号，播放器一开始放歌就往里发
	endRound chan struct{}
	// stopRound 当前这轮的"立刻结束"信号，智能启停在聆听时按结束走这里
	stopRound chan struct{}
	// sessionActive 当前是否有一轮对话在跑，唤醒进来时据此决定是"开始"还是"打断"
	sessionActive atomic.Bool
	// pendingChime 唤醒后还欠一声「咚叮」。音乐在唤醒时通常还占着声卡，
	// 得等 runOnce 把它让出去之后再播。
	pendingChime atomic.Bool
)

// Available 当前编译形态下功能是否可用（stub 里恒为 false）。
func Available() bool { return true }

// Running 是否正在运行。
func Running() bool {
	mu.Lock()
	defer mu.Unlock()
	return running
}

// Current 取状态快照。
func Current() Status {
	mu.Lock()
	defer mu.Unlock()
	return status
}

func update(fn func(*Status)) {
	mu.Lock()
	defer mu.Unlock()
	fn(&status)
	status.UpdatedAt = time.Now().Unix()
}

func setState(s core.State) {
	update(func(st *Status) {
		st.State = s.String()
		if s == core.StateIdle {
			st.ActivationCode = ""
			st.ActivationMessage = ""
		}
	})
	// 状态提示推到外壳那行：连接中 / 正在听。
	// app.Send 会走 UDP 广播，放在锁外面发。
	echoState(s.String())
}

// echoState 挑出需要提示的状态刷到 ECHO 行上。
// thinking/speaking 那行归 echoText 的对话文本管，这里不碰。
func echoState(state string) {
	switch state {
	case "connecting":
		app.Send("ECHO 连接中…")
	case "listening":
		app.Send("ECHO 正在听…")
	}
}

// Start 启动后台会话（已经在跑就先停）。
// 这个函数只负责拉起线程，真正的连接结果看 Current()。
func Start(opts Options) error {
	Stop()

	// 设备身份必须稳定，否则每次都会被服务端当成新设备。
	// 只覆盖身份字段，其余仍用调用方传进来的配置。
	conf.EnsureXiaozhiIdentity()
	opts.Cfg = conf.NormalizeXiaozhi(opts.Cfg)
	opts.Cfg.DeviceMac = conf.Cfg.Xiaozhi.DeviceMac
	opts.Cfg.ClientId = conf.Cfg.Xiaozhi.ClientId
	womicConfigureInput(opts.ALSAInput)

	ctx, cancelFn := context.WithCancel(context.Background())
	trig := make(chan struct{}, 1)
	intr := make(chan struct{}, 1)

	mu.Lock()
	cancel = cancelFn
	trigger = trig
	interruptCh = intr
	running = true
	mu.Unlock()

	update(func(st *Status) {
		*st = Status{State: "idle", Running: true, UpdatedAt: time.Now().Unix()}
	})

	go func() {
		defer func() {
			mu.Lock()
			running = false
			interruptCh = nil
			mu.Unlock()
			update(func(st *Status) {
				st.Running = false
				if st.State != "error" {
					st.State = "idle"
				}
			})
		}()
		runLoop(ctx, opts, trig, intr)
	}()
	return nil
}

// Trigger 开始一轮对话；如果已经在对话中，就等同于打断。
// 唤醒词命中走的都是这里；页面上的 /ai 和设备上的 stop 键走 Wake，
// 开着「触发智能启停」时由 Wake 按会话状态分流到结束或打断。
// 后台没在跑（没启用）时返回 false，调用方应该先 Start。
func Trigger() bool {
	mu.Lock()
	ch := trigger
	intr := interruptCh
	isRunning := running
	mu.Unlock()
	if !isRunning || ch == nil {
		return false
	}
	if sessionActive.Load() {
		if intr != nil {
			select {
			case intr <- struct{}{}:
			default:
			}
		}
		return true
	}
	// 所有"开始一轮"的入口（/ai、页面按钮、stop 键、唤醒词）都要有那声「咚叮」，
	// 统一在这里记账，由 runOnce 在把设备让出来之后播。
	pendingChime.Store(true)
	select {
	case ch <- struct{}{}:
	default:
		// 已经有一个待处理的触发了，不重复排队
	}
	return true
}

// Wake 开始一轮对话；会话中则打断。后台尚未运行时按当前配置启动。
// 开了「触发智能启停」时改走 wakeSmart，按会话状态决定是开始、结束还是打断。
func Wake() bool {
	if !conf.Cfg.Xiaozhi.Enabled {
		return false
	}
	if conf.Cfg.Xiaozhi.SmartTrigger {
		return wakeSmart()
	}
	if Trigger() {
		return true
	}
	if err := Start(Options{Cfg: conf.Cfg.Xiaozhi, Version: conf.Version}); err != nil {
		log.Println("小智启动失败", err)
		return false
	}
	return Trigger()
}

// wakeSmart 「触发智能启停」下的手动触发：
// 待机时开始一轮，聆听时结束这一轮，其他状态（思考中/播报中/握手中）打断。
func wakeSmart() bool {
	if smartTrigger() {
		return true
	}
	if err := Start(Options{Cfg: conf.Cfg.Xiaozhi, Version: conf.Version}); err != nil {
		log.Println("小智启动失败", err)
		return false
	}
	return smartTrigger()
}

// smartTrigger 按当前会话状态决定动作；后台没在跑时返回 false，由调用方负责拉起。
func smartTrigger() bool {
	mu.Lock()
	ch := trigger
	intr := interruptCh
	stopCh := stopRound
	isRunning := running
	mu.Unlock()
	if !isRunning || ch == nil {
		return false
	}
	if !sessionActive.Load() {
		// 没有会话在跑：和原来一样开始一轮，同样有那声「咚叮」
		pendingChime.Store(true)
		select {
		case ch <- struct{}{}:
		default:
			// 已经有一个待处理的触发了，不重复排队
		}
		return true
	}
	// 正在聆听：按键是"结束"，不是打断——这一轮到此为止
	if Current().State == core.StateListening.String() {
		if stopCh != nil {
			select {
			case stopCh <- struct{}{}:
			default:
			}
		}
		return true
	}
	// 其他状态（连接中/握手中/思考中/播报中）：打断，回到聆听
	if intr != nil {
		select {
		case intr <- struct{}{}:
		default:
		}
	}
	return true
}

// HandleStopKey 设备上的 stop 键：没在放音乐时当小智的唤醒/打断键用。
//   - 正在对话：开着「触发智能启停」时聆听=结束、其他状态=打断，否则打断
//   - 没在对话且没放音乐：开始一轮（后台没跑就先拉起来）
//   - 正在放音乐：返回 false，交给原来的 stop 逻辑
//
// 闹钟结束后的天气播报期间 IsStop 也是 true（播放循环靠 IsPlayWeather 放行），
// 但那会儿确实在出声，按键应当是"停止"而不是唤醒小智。
func HandleStopKey() bool {
	if !conf.Cfg.Xiaozhi.Enabled {
		return false
	}
	if sessionActive.Load() {
		return Wake()
	}
	if !player.IsStop || player.IsPlayWeather {
		return false
	}
	return Wake()
}

// OnPlaybackStart 播放器开始播放任何地址时调用（PlayUrl / 继续播放）：
// 这一轮对话到此为止，正在听的要直接停下来，别等静默超时。
// 不在会话里就什么都不做。
func OnPlaybackStart() {
	if !sessionActive.Load() {
		return
	}
	mu.Lock()
	ch := endRound
	mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
		// 已经排着一个收场信号了，不重复排队
	}
}

// Stop 停止后台会话，可重复调用。
func Stop() {
	mu.Lock()
	cancelFn := cancel
	cancel = nil
	wasRunning := running
	running = false
	mu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}
	// 结束四麦前端，避免小智停止后音频服务继续占用资源。
	stopFrontEndServer()
	if wasRunning {
		update(func(st *Status) {
			st.State = "idle"
			st.ActivationCode = ""
			st.ActivationMessage = ""
			st.Running = false
		})
	}
}

// runLoop 后台主循环。
//
// 开了语音唤醒：常驻等唤醒，命中才开始连（和 Android 的待机监听一致）；
// 若启用播放时关闭唤醒，则音乐播放期间暂停四麦服务。
// 一轮说完回到等待，不自动重连。
// 没开唤醒、或这台机器没有唤醒引擎：什么都不做，等手动触发（/ai、按键、页面）。
func runLoop(ctx context.Context, opts Options, trig chan struct{}, interrupt chan struct{}) {
	logf := func(s string) { log.Println("小智：", s) }
	// 不管因为什么退出（停止、出错、正常收场），都把自己拉起来的四麦前端收掉，
	// 否则它会一直挂在后台吃 30%+ 的单核。
	defer stopFrontEndServer()

	waitWake := false
	if opts.Cfg.WakeEnabled {
		if rnsWakeAvailable() {
			wake := startWakeWatcher(ctx, logf, func() {
				if sessionActive.Load() {
					// 会话进行中，音乐早就让出去了，提示音直接在这儿播
					go playWakeChime(logf)
					signalInterrupt(ctx, interrupt)
					return
				}
				// 音乐可能还占着设备，记下来，由 runOnce 在暂停音乐之后补播
				pendingChime.Store(true)
				signalTrigger(ctx, trig)
			}, opts.Cfg.DisableWakeDuringPlayback)
			defer wake.Stop()
			waitWake = true
			if opts.Cfg.DisableWakeDuringPlayback &&
				((!player.IsStop && !player.IsPaused) || player.PCMStreamStats().Active) {
				logf("音乐播放中，语音唤醒暂时关闭")
			} else {
				logf("语音唤醒监听已启动，等待「小度小度」")
			}
		} else {
			logf("这台设备没有唤醒引擎，语音唤醒不启动")
		}
	}

	// OTA 下发的连接配置缓存在进程内：和 Android 一样，配对/绑定之后
	// 正常的唤醒不用每次再问一遍 OTA。
	var cache endpointCache
	attempts := 0
	for {
		if ctx.Err() != nil {
			return
		}

		// 待机：等唤醒或手动触发。启动时不自己开一轮，没勾唤醒/没引擎也等在这。
		select {
		case <-ctx.Done():
			return
		case <-trig:
		}

		var endpoint core.Endpoint
		usedCache := false
		if strings.TrimSpace(opts.Cfg.Token) == "" && cache.valid(opts.Cfg.DeviceMac) {
			endpoint = core.Endpoint{URL: cache.ws, Token: cache.token}
			usedCache = true
			logf("复用上次 OTA 下发的连接配置，跳过 OTA")
		} else {
			ep, err := resolveEndpoint(ctx, opts.Cfg, opts.Version, opts.BoardName)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				update(func(st *Status) { st.Error = err.Error() })
				log.Println("小智：", err)
				attempts++
				if attempts > maxReconnect {
					if waitWake {
						logf(fmt.Sprintf("连续失败 %d 次，等下次唤醒再试", attempts))
						attempts = 0
						cache = endpointCache{}
						continue
					}
					return
				}
				if !sleepCtx(ctx, retryDelay(attempts)) {
					return
				}
				continue
			}
			endpoint = ep
			if strings.TrimSpace(opts.Cfg.Token) == "" {
				cache = endpointCache{ws: ep.URL, token: ep.Token, mac: opts.Cfg.DeviceMac}
			}
		}

		err := runOnce(ctx, opts, endpoint, interrupt)
		if !waitWake {
			// 没开唤醒时，这个进程只在会话期间有用；会话一结束就收掉，
			// 重连时 startRNSCapture 会自己再拉起来。
			stopFrontEndServer()
		}
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			// 正常收场（服务端 goodbye / 关闭连接 / 静默超时）
			attempts = 0
			update(func(st *Status) {
				st.State = "idle"
				st.ActivationCode = ""
				st.ActivationMessage = ""
			})
			if !waitWake {
				return
			}
			continue
		}

		// 拿缓存配置没连上：多半服务端换了 token，丢掉缓存下次重新问 OTA
		if usedCache {
			cache = endpointCache{}
			logf("缓存配置连不上，下次重新问 OTA")
		}
		update(func(st *Status) { st.Error = err.Error() })
		log.Println("小智会话结束：", err)
		attempts++
		if attempts > maxReconnect {
			if waitWake {
				logf(fmt.Sprintf("连续失败 %d 次，等下次唤醒再试", attempts))
				attempts = 0
				cache = endpointCache{}
				continue
			}
			return
		}
		if !sleepCtx(ctx, retryDelay(attempts)) {
			return
		}
	}
}

// maxReconnect 一轮会话里最多连续重试几次，和 Android 的 MAX_RECONNECT 一致。
const maxReconnect = 5

// endpointCache 进程内缓存的 OTA 连接配置，换 MAC 即失效。
type endpointCache struct {
	ws    string
	token string
	mac   string
}

func (c endpointCache) valid(mac string) bool {
	return c.ws != "" && c.mac == mac
}

// retryDelay 1s、2s、4s… 最多 16s。
func retryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := time.Second << uint(attempt-1)
	if d > 16*time.Second {
		d = 16 * time.Second
	}
	return d
}

// signalInterrupt 让正在进行的这轮把话停掉、重新听。
func signalInterrupt(ctx context.Context, ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	case <-ctx.Done():
	default:
	}
}

// signalTrigger 往触发通道丢一次信号，正在跑就不重复排队。
func signalTrigger(ctx context.Context, ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	case <-ctx.Done():
	default:
	}
}

// resolveEndpoint 决定这次连哪儿。
// 与 Android 的 resolveEndpointAndConnect 一致：填了 Token 就直接连设置里的 ws 地址，
// 只有没 Token 时才走 OTA（官方服务器换连接地址 / 拿配对码）。
func resolveEndpoint(ctx context.Context, cfg conf.XiaozhiSettings, version, board string) (core.Endpoint, error) {
	if strings.TrimSpace(cfg.Token) != "" {
		return core.Endpoint{URL: cfg.WsUrl, Token: cfg.Token}, nil
	}
	if strings.TrimSpace(board) == "" {
		board = boardName()
	}
	client := &core.OtaClient{
		OtaURL:     conf.XiaozhiOtaDefault,
		DeviceMac:  cfg.DeviceMac,
		ClientID:   cfg.ClientId,
		AppVersion: version,
		BoardName:  board,
		Log:        func(s string) { log.Println("小智 OTA：", s) },
	}
	body := client.Body()

	res, err := client.Request(ctx, body)
	if err != nil {
		return core.Endpoint{}, err
	}
	// 和 Android 的 interpret 一致：先看有没有 activation 段。
	// 未绑定时 OTA 会同时下发 websocket（token=test-token）和 activation，
	// 只看 WsURL 非空会把未绑定当成已绑定，直接连 test-token 必然失败。
	if res.Activation == nil && res.WsURL != "" {
		return core.Endpoint{URL: res.WsURL, Token: res.Token}, nil
	}
	if res.Activation == nil {
		return core.Endpoint{}, errors.New("OTA 没给连接地址，也没给配对码")
	}

	// 未绑定：把配对码抛给页面，然后开始轮询
	update(func(st *Status) {
		st.ActivationCode = res.Activation.Code
		st.ActivationMessage = res.Activation.Message
		st.State = "pairing"
	})
	log.Println("小智：等待配对，配对码", res.Activation.Code)

	res, err = client.PollActivation(ctx, body, 3*time.Second, func(code, msg string) {
		update(func(st *Status) {
			st.ActivationCode = code
			st.ActivationMessage = msg
		})
		log.Println("小智：配对码更新为", code)
	})
	if err != nil {
		return core.Endpoint{}, err
	}
	if res.WsURL == "" {
		return core.Endpoint{}, errors.New("配对完成但没拿到连接地址")
	}
	update(func(st *Status) {
		st.ActivationCode = ""
		st.ActivationMessage = ""
	})
	return core.Endpoint{URL: res.WsURL, Token: res.Token}, nil
}

// CheckActivation 主动问一次服务端：这台设备绑定了没有。
// 已绑定返回 Activated；没绑定返回配对码，用户拿它去网页输入。
func CheckActivation(ctx context.Context, opts Options) (ActivationResult, error) {
	conf.EnsureXiaozhiIdentity()
	cfg := conf.NormalizeXiaozhi(opts.Cfg)
	cfg.DeviceMac = conf.Cfg.Xiaozhi.DeviceMac
	cfg.ClientId = conf.Cfg.Xiaozhi.ClientId

	// 与 Android 的 requestActivation 一致：填了 Token 就不需要激活。
	if strings.TrimSpace(cfg.Token) != "" {
		return ActivationResult{Activated: true, Message: "已配置 Token，无需激活"}, nil
	}

	board := opts.BoardName
	if strings.TrimSpace(board) == "" {
		board = boardName()
	}
	client := &core.OtaClient{
		OtaURL:     conf.XiaozhiOtaDefault,
		DeviceMac:  cfg.DeviceMac,
		ClientID:   cfg.ClientId,
		AppVersion: opts.Version,
		BoardName:  board,
	}
	res, err := client.Request(ctx, client.Body())
	if err != nil {
		return ActivationResult{}, err
	}
	// 与 Android 的 interpret 完全一致：先判 activation 段。
	// 官方 OTA 对未绑定设备也会下发 websocket 段（token=test-token），
	// 若先判 WsURL 非空，任何设备都会显示"已激活"。
	if res.Activation != nil {
		return ActivationResult{Code: res.Activation.Code, Message: res.Activation.Message}, nil
	}
	if res.WsURL != "" {
		return ActivationResult{Activated: true}, nil
	}
	return ActivationResult{}, errors.New("OTA 没给连接地址，也没给配对码")
}

// runOnce 跑一次完整会话，期间按配置暂停音乐。
func runOnce(ctx context.Context, opts Options, endpoint core.Endpoint, interrupt <-chan struct{}) error {
	audio, err := newAudioIO(opts.ALSAOutput, opts.ALSAInput, func(s string) { log.Println("小智音频：", s) })
	if err != nil {
		return err
	}

	paused := false
	// 恢复音乐必须排在 audio.Close 之后：会话结束时小智的 TTS sink 还握着声卡，
	// 这时候去开音乐只会拿到 EBUSY，歌就再也回不来了。defer 是后进先出，
	// 所以这条要登记在 audio.Close 之前。
	defer func() {
		// 只恢复我们自己暂停的；本来就没播的不能让它突然唱起来
		if paused && !player.IsStop {
			player.Resume()
		}
		// 会话结束，把 ECHO 行还给正在播的歌名
		app.Send("ECHO " + player.NowPlaying)
	}()
	defer audio.Close()

	sessionActive.Store(true)
	defer sessionActive.Store(false)

	// 这一轮专属的收场通道：播放器开始放歌（任何地址）就发一下，
	// 正在听直接停、正在说等这句说完。通道跟着会话走，不会串到下一轮去。
	endCh := make(chan struct{}, 1)
	mu.Lock()
	endRound = endCh
	mu.Unlock()
	defer func() {
		mu.Lock()
		if endRound == endCh {
			endRound = nil
		}
		mu.Unlock()
	}()

	// 这一轮专属的"立刻结束"通道：智能启停在聆听时按一下就走这里，
	// 和播放器触发的收场分开——它不等这一句说完。
	stopCh := make(chan struct{}, 1)
	mu.Lock()
	stopRound = stopCh
	mu.Unlock()
	defer func() {
		mu.Lock()
		if stopRound == stopCh {
			stopRound = nil
		}
		mu.Unlock()
	}()

	update(func(st *Status) { st.Backend = audio.Backend() })

	if opts.Cfg.PauseMedia && !player.IsStop && !player.IsPaused {
		player.Pause()
		paused = true
	}
	// 唤醒提示音放在这儿：唤醒回调里播的时候音乐还占着设备，必然没声。
	// 等到这里音乐已经让出去了，才播得响。
	if pendingChime.Swap(false) {
		playWakeChime(func(s string) { log.Println("小智音频：", s) })
	}

	deps := core.Deps{
		Audio:   audio,
		Tools:   deviceTools{},
		Version: opts.Version,
		Log:     func(s string) { log.Println("小智：", s) },
		OnState: setState,
		OnText: func(kind, text string) {
			update(func(st *Status) {
				st.LastKind = kind
				st.LastText = text
			})
			echoText(kind, text)
		},
		NewEncoder: func() (core.Encoder, error) {
			return newOpusEncoder(core.UploadSampleRate, core.UploadChannels, 16000, 5)
		},
		NewDecoder: func(rate int) (core.Decoder, error) {
			return newOpusDecoder(rate)
		},
	}

	return core.Run(ctx, core.Options{
		Endpoint:         endpoint,
		Mode:             conf.XiaozhiMode,
		AutoContinue:     opts.Cfg.AutoContinue,
		SilenceTimeoutMs: opts.Cfg.SilenceTimeoutMs,
		DeviceID:         opts.Cfg.DeviceMac,
		ClientID:         opts.Cfg.ClientId,
		Interrupt:        interrupt,
		EndRound:         endCh,
		StopRound:        stopCh,
		TalkInterrupt:    opts.Cfg.TalkInterrupt,
	}, deps)
}

// echoText 把对话推到外壳的 ECHO 行上显示。
// 识别到的话前面挂"你："；小智的回复服务端是一段一段发的，来一段就刷一段，
// 不拼接、不加前缀——外壳那行只有一条，刷最新那段就对了。
func echoText(kind, text string) {
	line := strings.TrimSpace(text)
	if line == "" {
		return
	}
	switch kind {
	case "stt":
		app.Send("ECHO 你：" + line)
	case "tts":
		app.Send("ECHO " + line)
	}
}

// boardName 上报给服务端的板子名，优先读 /etc/hostname。
func boardName() string {
	raw, err := os.ReadFile("/etc/hostname")
	if err == nil {
		if s := strings.TrimSpace(string(raw)); s != "" {
			return s
		}
	}
	return "generic"
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// audioIO 把采集和播放拼成 core.AudioIO。
type audioIO struct {
	sink     playbackSink
	src      captureSource
	deviceIn string
	srcMu    sync.Mutex
	backend  string
	// rns 当前采集是不是走的厂商四麦前端
	rns bool
}

func newAudioIO(deviceOut, deviceIn string, logf func(string)) (*audioIO, error) {
	if deviceOut == "" {
		deviceOut = "default"
	}
	if deviceIn == "" {
		deviceIn = "default"
	}
	return &audioIO{
		sink:     newPlaybackSink(deviceOut, logf),
		deviceIn: deviceIn,
		backend:  defaultAudioBackend(),
	}, nil
}

// Backend 报告采集后端名字，给页面显示。
func (a *audioIO) Backend() string { return a.backend }

func (a *audioIO) StartCapture(onFrame func([]int16, float64)) error {
	a.srcMu.Lock()
	defer a.srcMu.Unlock()
	if a.rns {
		return nil
	}
	if a.src != nil {
		return nil
	}
	// 新一轮采集：增益状态从零开始。打断恢复那条路（采集没停）走不到这里，
	// 增益自然保留，不会每次挂回来都跳一下。
	beginCapture()
	// 小智要开麦了：先同步停掉 WO Mic 的兜底采集把麦克风让出来
	womicBeforeXiaozhiCapture()

	logf := func(s string) { log.Println("小智音频：", s) }
	logf("自动增益=" + onOff(conf.Cfg.Xiaozhi.AutoGain))

	// 小智的每帧上行音频顺便旁路一份给 WO Mic 服务（拷贝/入队，不阻塞采集）
	wrapped := func(pcm []int16, rawRMS float64) {
		womicTapFrame(pcm)
		onFrame(pcm, rawRMS)
	}

	// 有厂商四麦前端就用它：波束、降噪、AEC 都在那边做完了，音质比裸麦好一截
	if rnsAvailable() {
		if err := startRNSCapture(wrapped, logf); err != nil {
			logf("接四麦前端失败，退回系统录音：" + err.Error())
		} else {
			a.rns = true
			a.backend = "rns(4mic)"
			return nil
		}
	}

	src, err := openCapture(a.deviceIn, logf)
	if err != nil {
		womicOnXiaozhiCaptureEnded()
		return err
	}
	a.src = src
	a.backend = fmt.Sprintf("%s(%dch)", src.Backend(), src.Channels())
	src.start(wrapped)
	return nil
}

func (a *audioIO) StopCapture() {
	a.srcMu.Lock()
	defer a.srcMu.Unlock()
	if a.rns {
		stopRNSCapture()
		a.rns = false
		womicOnXiaozhiCaptureEnded()
		return
	}
	if a.src == nil {
		return
	}
	a.src.close()
	a.src = nil
	womicOnXiaozhiCaptureEnded()
}

func (a *audioIO) Play(pcm []int16, rate int) error { return a.sink.Play(pcm, rate) }
func (a *audioIO) Flush()                           { a.sink.Flush() }
func (a *audioIO) Pending() int                     { return a.sink.Pending() }

// Close 会话结束时收尾。
func (a *audioIO) Close() {
	a.StopCapture()
	a.sink.Close()
}
