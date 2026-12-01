//go:build linux && cgo && alsa && !app

package xiaozhi

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"workdayAlarmClock/player"
)

// 厂商四麦前端服务：它自己把麦克风数据喂给 libvoice_trigger（唤醒词"小度小度"），
// 每次命中就把 /usr/data/wakeup_count 加一。
//
// 唤醒事件为什么先读这个文件、而不是用音频回调里那两个整数：回调签名和 samples
// 语义已经反汇编确认过（samples 是样本数），但第 3、4 个 int 到底是角度、VAD 还是
// 唤醒标志还没确认。计数文件是厂商自己写的，语义无歧义，先用它保证唤醒能用；
// 每次命中会顺手把最近一次回调的两个整数打进日志，对一次就能认出唤醒标志，
// 认出来之后这里就可以撤掉，少一个跨进程文件依赖。
const (
	frontEndBinary   = "/usr/bin/four_mic_front_end_alg_server"
	wakeupCountFile  = "/usr/data/wakeup_count"
	wakePollInterval = 200 * time.Millisecond
)

// wakeWatcher 唤醒监听。只在有厂商前端的设备上才起得来。
type wakeWatcher struct {
	ctx                   context.Context
	log                   func(string)
	onWake                func()
	disableDuringPlayback bool

	stop chan struct{}
	done chan struct{}
	once sync.Once
}

// frontEndProc 是我们自己拉起来的四麦前端进程；本来就在跑的话为 nil。
var frontEndProc struct {
	mu  sync.Mutex
	cmd *exec.Cmd
}

// rnsWakeAvailable 这台机器有没有可用的唤醒链路。
func rnsWakeAvailable() bool {
	if _, err := os.Stat(frontEndBinary); err != nil {
		return false
	}
	if _, err := os.Stat("/dev/mic"); err != nil {
		return false
	}
	return true
}

func startWakeWatcher(ctx context.Context, logf func(string), onWake func(), disableDuringPlayback bool) *wakeWatcher {
	if logf == nil {
		logf = func(string) {}
	}
	w := &wakeWatcher{
		ctx: ctx,
		log: logf, onWake: onWake, disableDuringPlayback: disableDuringPlayback,
		stop: make(chan struct{}), done: make(chan struct{}),
	}
	go w.loop()
	return w
}

// ensureFrontEndServer 没在跑就把四麦前端拉起来（采集和唤醒共用这一个进程）。
func ensureFrontEndServer(logf func(string)) error {
	frontEndProc.mu.Lock()
	defer frontEndProc.mu.Unlock()
	if processRunning() {
		if logf != nil {
			logf("四麦前端已在运行，直接复用")
		}
		return nil
	}
	if frontEndProc.cmd != nil {
		return nil
	}
	cmd := exec.Command(frontEndBinary)
	if err := cmd.Start(); err != nil {
		return err
	}
	frontEndProc.cmd = cmd
	if logf != nil {
		logf("已启动四麦前端 pid=" + strconv.Itoa(cmd.Process.Pid))
	}
	// 必须 Wait，否则子进程退出后会留僵尸
	go func() {
		_ = cmd.Wait()
		frontEndProc.mu.Lock()
		if frontEndProc.cmd == cmd {
			frontEndProc.cmd = nil
		}
		frontEndProc.mu.Unlock()
	}()
	return nil
}

// stopFrontEndServer 关闭四麦前端并解除客户端回调，释放系统音频服务。
func stopFrontEndServer() {
	stopRNSCapture()
	frontEndProc.mu.Lock()
	if frontEndProc.cmd != nil && frontEndProc.cmd.Process != nil {
		_ = frontEndProc.cmd.Process.Kill()
		frontEndProc.cmd = nil
	}
	for _, pid := range frontEndPIDs() {
		if proc, err := os.FindProcess(pid); err == nil {
			_ = proc.Kill()
		}
	}
	frontEndProc.mu.Unlock()

	// 服务重启后需要重新向前端注册采集回调。
	rnsCapture.mu.Lock()
	rnsCapture.started = false
	rnsCapture.mu.Unlock()
}

func frontEndPIDs() []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var pids []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil || len(cmdline) == 0 {
			continue
		}
		program := strings.SplitN(string(cmdline), "\x00", 2)[0]
		if filepath.Base(program) == filepath.Base(frontEndBinary) {
			pids = append(pids, pid)
		}
	}
	return pids
}

func (w *wakeWatcher) loop() {
	defer close(w.done)
	serviceOn := false
	initialized := false
	last := int64(0)
	nextStartAttempt := time.Time{}
	ticker := time.NewTicker(wakePollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-w.ctx.Done():
			return
		case <-w.stop:
			return
		case <-ticker.C:
			// 音乐播放和 /aplay 实时流都算"在播"：实时流是外部推 PCM 过来，
			// 不碰播放器的 IsStop/IsPaused，只能看实时流指标里的 active。
			playing := (!player.IsStop && !player.IsPaused) || player.PCMStreamStats().Active
			wantService := !w.disableDuringPlayback || sessionActive.Load() || !playing
			if !initialized {
				initialized = true
				if !wantService {
					stopFrontEndServer()
					w.log("播放中，已关闭四麦前端与语音唤醒")
				}
			}
			if wantService && !serviceOn && time.Now().After(nextStartAttempt) {
				if err := ensureFrontEndServer(w.log); err != nil {
					w.log("启动四麦前端失败：" + err.Error())
					nextStartAttempt = time.Now().Add(2 * time.Second)
					continue
				}
				serviceOn = true
				last = readWakeCount()
			}
			if !wantService && serviceOn {
				stopFrontEndServer()
				serviceOn = false
				w.log("播放中，已关闭四麦前端与语音唤醒")
				continue
			}
			if !serviceOn {
				continue
			}
			if !processRunning() {
				serviceOn = false
				nextStartAttempt = time.Time{}
				continue
			}
			cur := readWakeCount()
			if cur > last {
				last = cur
				// 顺手带上音频回调最近一次的整数，用来确认参数语义
				a, b := lastCallbackInts()
				w.log("检测到唤醒（最近回调 a=" + strconv.Itoa(a) + " b=" + strconv.Itoa(b) + "）")
				if w.onWake != nil {
					w.onWake()
				}
			} else if cur < last {
				// 服务重启过会把计数清零，跟着回落
				last = cur
			}
		}
	}
}

// Stop 停止语音唤醒监听；服务生命周期由小智会话和播放状态管理。
func (w *wakeWatcher) Stop() {
	w.once.Do(func() { close(w.stop) })
	<-w.done
}

// readWakeCount 读唤醒计数，读不到按 0 算。
func readWakeCount() int64 {
	raw, err := os.ReadFile(wakeupCountFile)
	if err != nil {
		return 0
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return 0
	}
	return v
}

// processRunning 扫 /proc 找同名进程，避免依赖 pgrep 这种不一定有的工具。
func processRunning() bool {
	return len(frontEndPIDs()) > 0
}
