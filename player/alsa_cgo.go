//go:build linux && cgo && alsa && !app

package player

/*
#cgo linux LDFLAGS: -lasound
#include <alsa/asoundlib.h>
#include <errno.h>
#include <stdlib.h>
#include <stdio.h>
#include <stdint.h>
#include <strings.h>
#include <string.h>

// 某些交叉构建用的 libasound 是 --without-versioned 编出来的，链接产物里
// snd_pcm_hw_params_* 的引用不带符号版本；运行时会绑到最早的 ALSA_0.9 旧 ABI：
// set_rate_near 的 val 按值传、get_rate 走返回值，于是 48000 被当成指针值选到
// PA_RATE_MAX(384000)，get_rate 又把方向值 0 写进 val。直接调带唯一名字的内部
// 符号，在带版本和不带版本的 libasound 上都是同一套新 ABI，其他设备不受影响。
extern int __snd_pcm_hw_params_set_rate_near(snd_pcm_t *pcm, snd_pcm_hw_params_t *params, unsigned int *val, int *dir);
extern int __snd_pcm_hw_params_get_rate(const snd_pcm_hw_params_t *params, unsigned int *val, int *dir);
extern int __snd_pcm_hw_params_set_period_time_near(snd_pcm_t *pcm, snd_pcm_hw_params_t *params, unsigned int *val, int *dir);
extern int __snd_pcm_hw_params_set_buffer_time_near(snd_pcm_t *pcm, snd_pcm_hw_params_t *params, unsigned int *val, int *dir);
extern int __snd_pcm_hw_params_get_period_size(const snd_pcm_hw_params_t *params, snd_pcm_uframes_t *val, int *dir);
extern int __snd_pcm_hw_params_get_buffer_size(const snd_pcm_hw_params_t *params, snd_pcm_uframes_t *val);

typedef struct {
	snd_pcm_t *pcm;
	unsigned int frame_bytes;
	// 驱动实际给的缓冲帧数。请求的 40000us 常被向上取整到周期边界
	// (实测能到 78-85ms)，排队基准必须用它，否则目标会低于真实地板。
	unsigned long buffer_frames;
	// 欠载次数。卡顿期间声卡空转，时间轴已经被吃掉，这个数用来解释
	// "为什么不该再按卡顿时长补丢"。
	unsigned long xruns;
	// 设备实际生效的采样率，和 set_rate_near 请求的可能不一样。
	unsigned int rate;
	// 1 表示设备吃不下流的采样率，外面套了一层 plug 做重采样。
	int resampled;
} wa_alsa_pcm;

// 出错时用来定位是哪一步挂的：错误信息里带上最后执行的那一步。
static const char *g_wa_step = "-";
// 设置完参数、以及 hw_params 之后各自读到的采样率，用来确认插件到底认成了多少。
static unsigned int g_wa_rate_near = 0;
static unsigned int g_wa_rate_before = 0;
static unsigned int g_wa_rate_after = 0;
static unsigned long g_wa_sizeof = 0;

static const char *wa_alsa_step(void) {
	return g_wa_step;
}

static unsigned int wa_alsa_rate_near(void) {
	return g_wa_rate_near;
}

static unsigned int wa_alsa_rate_before(void) {
	return g_wa_rate_before;
}

static unsigned int wa_alsa_rate_after(void) {
	return g_wa_rate_after;
}

static unsigned long wa_alsa_sizeof(void) {
	return g_wa_sizeof;
}

#define WA_TRY(step, expr) do { \
	g_wa_step = (step); \
	if ((err = (expr)) < 0) goto done; \
} while (0)

static int wa_alsa_configure(snd_pcm_t *pcm, unsigned int rate, unsigned int channels, unsigned long *buffer_frames, unsigned int *actual_rate) {
	int err = 0;
	// 这里不用 alloca：参数对象的大小由运行库决定，堆上分配更好排查，
	// 也避免和交叉编译出来的栈帧打交道。多加一截余量，防止某些版本
	// snd_pcm_hw_params_sizeof() 报小了导致写越界。
	size_t need = snd_pcm_hw_params_sizeof();
	g_wa_sizeof = (unsigned long)need;
	if (need < 4096) {
		need = 4096;
	}
	snd_pcm_hw_params_t *hw = (snd_pcm_hw_params_t *)calloc(1, need);
	if (hw == NULL) {
		return -ENOMEM;
	}

	WA_TRY("hw_any", snd_pcm_hw_params_any(pcm, hw));
	WA_TRY("hw_access", snd_pcm_hw_params_set_access(pcm, hw, SND_PCM_ACCESS_RW_INTERLEAVED));
	WA_TRY("hw_format", snd_pcm_hw_params_set_format(pcm, hw, SND_PCM_FORMAT_S16_LE));
	WA_TRY("hw_channels", snd_pcm_hw_params_set_channels(pcm, hw, channels));

	unsigned int actual_rate_v = rate;
	int dir = 0;
	WA_TRY("hw_rate", __snd_pcm_hw_params_set_rate_near(pcm, hw, &actual_rate_v, &dir));
	g_wa_rate_near = actual_rate_v;

	unsigned int period_time = 10000;
	dir = 0;
	WA_TRY("hw_period_time", __snd_pcm_hw_params_set_period_time_near(pcm, hw, &period_time, &dir));
	unsigned int buffer_time = 40000;
	dir = 0;
	WA_TRY("hw_buffer_time", __snd_pcm_hw_params_set_buffer_time_near(pcm, hw, &buffer_time, &dir));

	{
		unsigned int check = 0;
		if (__snd_pcm_hw_params_get_rate(hw, &check, &dir) >= 0) {
			g_wa_rate_before = check;
		}
	}

	WA_TRY("hw_params", snd_pcm_hw_params(pcm, hw));

	// hw_params 之后，有些插件不会把实际生效的参数写回传进去的对象（这台设备的
	// pulse 就是，rate 读回来是 0）。所以先用 current 从 PCM 上重新取一份，
	// 取不到才沿用 set_rate_near 给的值，免得把 0 当成"设备不支持"。
	snd_pcm_uframes_t period_size = 0;
	snd_pcm_uframes_t buffer_size = 0;
	{
		unsigned int cur_rate = 0;
		if (snd_pcm_hw_params_current(pcm, hw) >= 0) {
			if (__snd_pcm_hw_params_get_rate(hw, &cur_rate, &dir) >= 0 && cur_rate > 0) {
				actual_rate_v = cur_rate;
			}
			__snd_pcm_hw_params_get_period_size(hw, &period_size, &dir);
			__snd_pcm_hw_params_get_buffer_size(hw, &buffer_size);
		}
		g_wa_rate_after = cur_rate;
	}
	if (period_size == 0) {
		period_size = (snd_pcm_uframes_t)(rate / 100);
	}
	if (buffer_size == 0) {
		buffer_size = period_size * 4;
	}
	*actual_rate = actual_rate_v;
	*buffer_frames = (unsigned long)buffer_size;

	snd_pcm_sw_params_t *sw;
	snd_pcm_sw_params_alloca(&sw);
	WA_TRY("sw_current", snd_pcm_sw_params_current(pcm, sw));
	WA_TRY("sw_avail_min", snd_pcm_sw_params_set_avail_min(pcm, sw, period_size));
	WA_TRY("sw_start", snd_pcm_sw_params_set_start_threshold(pcm, sw, buffer_size));
	WA_TRY("sw_stop", snd_pcm_sw_params_set_stop_threshold(pcm, sw, buffer_size));
	WA_TRY("sw_params", snd_pcm_sw_params(pcm, sw));

done:
	free(hw);
	return err;
}

// wa_alsa_open 打开声卡。设备不吃流的采样率、自己又不重采样时（PulseAudio 插件、
// 只认 48k 的编解码器都这样），再套一层 plug 重开一次；还不行就报错，
// 不硬着头皮放——那种情况声音会整体加速/变调。
static wa_alsa_pcm *wa_alsa_open(unsigned int rate, unsigned int channels, const char *device, int *err, unsigned int *actual_rate) {
	wa_alsa_pcm *ctx = (wa_alsa_pcm *)calloc(1, sizeof(*ctx));
	if (ctx == NULL) {
		*err = -ENOMEM;
		return NULL;
	}
	*actual_rate = 0;
	g_wa_step = "open";
	*err = snd_pcm_open(&ctx->pcm, device, SND_PCM_STREAM_PLAYBACK, 0);
	if (*err < 0) {
		free(ctx);
		return NULL;
	}
	unsigned long buffer_frames = 0;
	unsigned int got = 0;
	g_wa_step = "configure";
	*err = wa_alsa_configure(ctx->pcm, rate, channels, &buffer_frames, &got);
	if (*err < 0) {
		snd_pcm_close(ctx->pcm);
		free(ctx);
		return NULL;
	}
	*actual_rate = got;
	ctx->rate = got;

	if (got != rate) {
		snd_pcm_t *plug = NULL;
		unsigned long plug_frames = 0;
		unsigned int plug_rate = 0;
		if (strncmp(device, "plug:", 5) != 0) {
			char plug_name[256];
			snprintf(plug_name, sizeof(plug_name), "plug:%s", device);
			g_wa_step = "plug_open";
			if (snd_pcm_open(&plug, plug_name, SND_PCM_STREAM_PLAYBACK, 0) >= 0) {
				g_wa_step = "plug_configure";
				if (wa_alsa_configure(plug, rate, channels, &plug_frames, &plug_rate) >= 0 && plug_rate == rate) {
					snd_pcm_close(ctx->pcm);
					ctx->pcm = plug;
					// rate 保留设备原本的值，日志里要报"设备只给多少"，不是 plug 表面的值
					ctx->resampled = 1;
					ctx->frame_bytes = channels * sizeof(int16_t);
					ctx->buffer_frames = plug_frames;
					return ctx;
				}
				snd_pcm_close(plug);
			}
		}
		snd_pcm_close(ctx->pcm);
		free(ctx);
		g_wa_step = "rate_mismatch";
		*err = -EINVAL;
		return NULL;
	}

	ctx->frame_bytes = channels * sizeof(int16_t);
	ctx->buffer_frames = buffer_frames;
	return ctx;
}

// 驱动实际给的缓冲帧数，0 表示未知。
static unsigned long wa_alsa_buffer_frames(wa_alsa_pcm *ctx) {
	if (ctx == NULL) {
		return 0;
	}
	return ctx->buffer_frames;
}

// 设备实际生效的采样率。
static unsigned int wa_alsa_rate(wa_alsa_pcm *ctx) {
	if (ctx == NULL) {
		return 0;
	}
	return ctx->rate;
}

// 1 表示设备吃不下流的采样率，外面套了一层 plug 重采样。
static int wa_alsa_resampled(wa_alsa_pcm *ctx) {
	if (ctx == NULL) {
		return 0;
	}
	return ctx->resampled;
}

static long wa_alsa_write(wa_alsa_pcm *ctx, void *data, unsigned long frames) {
	unsigned long written = 0;
	char *ptr = (char *)data;
	while (written < frames) {
		snd_pcm_sframes_t n = snd_pcm_writei(ctx->pcm, ptr + written * ctx->frame_bytes, frames - written);
		if (n < 0) {
			if ((int)n == -EPIPE) {
				ctx->xruns++;
			}
			n = snd_pcm_recover(ctx->pcm, (int)n, 1);
			if (n < 0) {
				return n;
			}
			continue;
		}
		if (n == 0) {
			continue;
		}
		written += (unsigned long)n;
	}
	return (long)written;
}

// 累计欠载次数，用来解释"卡顿期间时间轴已经被吃掉"。
static unsigned long wa_alsa_xruns(wa_alsa_pcm *ctx) {
	if (ctx == NULL) {
		return 0;
	}
	return ctx->xruns;
}

static const char *wa_alsa_error(long err) {
	return snd_strerror((int)err);
}

// 已写进驱动、还没播出来的帧数(声卡侧排队)。ALSA 自己知道这个数，
// 比 aplay 那边靠管道积压猜要准。查不到(比如刚 xrun)返回 -1。
static long wa_alsa_delay(wa_alsa_pcm *ctx) {
	if (ctx == NULL || ctx->pcm == NULL) {
		return -1;
	}
	snd_pcm_sframes_t delay = 0;
	if (snd_pcm_delay(ctx->pcm, &delay) < 0 || delay < 0) {
		return -1;
	}
	return (long)delay;
}

static void wa_alsa_drop(wa_alsa_pcm *ctx) {
	if (ctx != NULL && ctx->pcm != NULL) {
		snd_pcm_drop(ctx->pcm);
	}
}

static void wa_alsa_close(wa_alsa_pcm *ctx, int drain) {
	if (ctx == NULL) {
		return;
	}
	if (ctx->pcm != NULL) {
		if (drain) {
			snd_pcm_drain(ctx->pcm);
		} else {
			snd_pcm_drop(ctx->pcm);
		}
		snd_pcm_close(ctx->pcm);
	}
	free(ctx);
}

static snd_mixer_elem_t *wa_alsa_find_named_mixer_elem(snd_mixer_t *mixer) {
	static const char *preferred[] = {
		"Master Playback Volume",
		"PCM Playback Volume",
		"Speaker Playback Volume",
		"Master",
		"PCM",
		"Speaker",
	};
	snd_mixer_elem_t *elem;
	int i;
	for (i = 0; i < (int)(sizeof(preferred) / sizeof(preferred[0])); i++) {
		for (elem = snd_mixer_first_elem(mixer); elem != NULL; elem = snd_mixer_elem_next(elem)) {
			if (!snd_mixer_selem_is_active(elem) || !snd_mixer_selem_has_playback_volume(elem)) {
				continue;
			}
			if (strcasecmp(snd_mixer_selem_get_name(elem), preferred[i]) == 0) {
				return elem;
			}
		}
	}
	return NULL;
}

// 只有在所有 ctl 设备里都找不到常见名字时才退回“第一个能改音量的控件”，
// 免得在 pulse 这种设备上误改 hw:0 的 PCM_TOTAL_* 之类无关控件。
static snd_mixer_elem_t *wa_alsa_find_mixer_elem(snd_mixer_t *mixer) {
	snd_mixer_elem_t *elem = wa_alsa_find_named_mixer_elem(mixer);
	if (elem != NULL) {
		return elem;
	}
	for (elem = snd_mixer_first_elem(mixer); elem != NULL; elem = snd_mixer_elem_next(elem)) {
		if (snd_mixer_selem_is_active(elem) && snd_mixer_selem_has_playback_volume(elem)) {
			return elem;
		}
	}
	return NULL;
}

// 音量ctl要和播放用的设备一致：播放走 pulse 时，音量在 pulse 的 Master 上，
// hw:0 里根本没有 Master。先试播放设备，再试 default，最后才是 hw:<card>。
static int wa_alsa_open_mixer(snd_mixer_t **out, const char *device) {
	const char *candidates[3];
	int count = 0;
	char card_name[32];
	int card = -1;

	if (device != NULL && device[0] != '\0') {
		candidates[count++] = device;
	}
	candidates[count++] = "default";
	if (snd_card_next(&card) >= 0 && card >= 0) {
		snprintf(card_name, sizeof(card_name), "hw:%d", card);
		candidates[count++] = card_name;
	}

	snd_mixer_t *fallback_mixer = NULL;
	int i;
	for (i = 0; i < count; i++) {
		snd_mixer_t *mixer = NULL;
		if (snd_mixer_open(&mixer, 0) < 0) {
			continue;
		}
		if (snd_mixer_attach(mixer, candidates[i]) < 0 ||
		    snd_mixer_selem_register(mixer, NULL, NULL) < 0 ||
		    snd_mixer_load(mixer) < 0) {
			snd_mixer_close(mixer);
			continue;
		}
		if (wa_alsa_find_named_mixer_elem(mixer) != NULL) {
			if (fallback_mixer != NULL) {
				snd_mixer_close(fallback_mixer);
			}
			*out = mixer;
			return 0;
		}
		if (fallback_mixer == NULL) {
			fallback_mixer = mixer;
		} else {
			snd_mixer_close(mixer);
		}
	}
	if (fallback_mixer != NULL) {
		*out = fallback_mixer;
		return 0;
	}
	return -ENODEV;
}

static int wa_alsa_mixer_set(const char *device, long percent) {
	snd_mixer_t *mixer = NULL;
	int err = wa_alsa_open_mixer(&mixer, device);
	if (err < 0) {
		return err;
	}
	snd_mixer_elem_t *elem = wa_alsa_find_mixer_elem(mixer);
	if (elem == NULL) {
		snd_mixer_close(mixer);
		return -ENODEV;
	}
	long min = 0;
	long max = 0;
	err = snd_mixer_selem_get_playback_volume_range(elem, &min, &max);
	if (err >= 0) {
		long value = min + (max - min) * percent / 100;
		err = snd_mixer_selem_set_playback_volume_all(elem, value);
	}
	snd_mixer_close(mixer);
	return err;
}

static int wa_alsa_mixer_change(const char *device, long delta) {
	snd_mixer_t *mixer = NULL;
	int err = wa_alsa_open_mixer(&mixer, device);
	if (err < 0) {
		return err;
	}
	snd_mixer_elem_t *elem = wa_alsa_find_mixer_elem(mixer);
	if (elem == NULL) {
		snd_mixer_close(mixer);
		return -ENODEV;
	}
	long min = 0;
	long max = 0;
	long current = 0;
	err = snd_mixer_selem_get_playback_volume_range(elem, &min, &max);
	if (err >= 0) {
		err = snd_mixer_selem_get_playback_volume(elem, SND_MIXER_SCHN_FRONT_LEFT, &current);
	}
	if (err >= 0) {
		long value = current + (max - min) * delta / 100;
		if (value < min) value = min;
		if (value > max) value = max;
		err = snd_mixer_selem_set_playback_volume_all(elem, value);
	}
	snd_mixer_close(mixer);
	return err;
}
*/
import "C"

import (
	"bufio"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/hajimehoshi/go-mp3"
)

var (
	alsaPCMmu      sync.Mutex
	alsaCurrentPCM *C.wa_alsa_pcm
	alsaConfigOnce sync.Once
)

// alsaMusicStream 音乐播放这一条流的设备句柄。
//
// 暂停时要把整条流关掉、把设备让给别的程序（小智的 TTS、唤醒提示音都在同一张
// 卡上开流，暂停但不断句柄时它们只会拿到 EBUSY）；恢复后按原来的采样率重新
// 打开。关句柄必须等当前这块 writei 写完，否则会写到已经释放的句柄上，所以写
// 和关都放在这把锁下面。
//
// 每条流一个实例：切歌时新旧两条流可能短暂重叠，句柄不能共用。
type alsaMusicStream struct {
	mu   sync.Mutex
	pcm  *C.wa_alsa_pcm
	rate int
	ch   int
}

var (
	alsaMusicRegMu  sync.Mutex
	alsaActiveMusic *alsaMusicStream
)

func setActiveMusic(m *alsaMusicStream) {
	alsaMusicRegMu.Lock()
	alsaActiveMusic = m
	alsaMusicRegMu.Unlock()
}

func clearActiveMusic(m *alsaMusicStream) {
	alsaMusicRegMu.Lock()
	if alsaActiveMusic == m {
		alsaActiveMusic = nil
	}
	alsaMusicRegMu.Unlock()
}

func activeMusic() *alsaMusicStream {
	alsaMusicRegMu.Lock()
	defer alsaMusicRegMu.Unlock()
	return alsaActiveMusic
}

func ensureALSAConfig() {
	alsaConfigOnce.Do(func() {
		if os.Getenv("ALSA_CONFIG_PATH") != "" {
			return
		}
		if _, err := os.Stat("/usr/share/alsa/alsa.conf"); err == nil {
			return
		}
		if _, err := os.Stat("/etc/asound.conf"); err == nil {
			_ = os.Setenv("ALSA_CONFIG_PATH", "/etc/asound.conf")
		}
	})
}

func alsaBackendAvailable() bool {
	ensureALSAConfig()
	if matches, _ := filepath.Glob("/dev/snd/pcmC*D*p"); len(matches) == 0 {
		return false
	}
	for _, path := range []string{
		"/lib/libasound.so.2",
		"/lib64/libasound.so.2",
		"/usr/lib/libasound.so.2",
		"/usr/lib64/libasound.so.2",
		"/usr/lib32/libasound.so.2",
	} {
		if _, err := os.Stat(path); err == nil {
			return true
		}
	}
	return false
}

// openALSAPCM 打开声卡。设备自己不吃流的采样率时，C 层会套一层 plug 重采样，
// 这里只负责把实际速率翻成日志和错误信息，别让"速度快得离谱"这种问题再静默发生。
func openALSAPCM(rate, channels int) (*C.wa_alsa_pcm, error) {
	device := C.CString(alsaDevice())
	defer C.free(unsafe.Pointer(device))
	var openErr C.int
	var actual C.uint
	pcm := C.wa_alsa_open(C.uint(rate), C.uint(channels), device, &openErr, &actual)
	if pcm == nil {
		step := C.GoString(C.wa_alsa_step())
		if got := int(actual); got > 0 && got != rate {
			return nil, fmt.Errorf("alsa open %s: %s（step=%s，流 %dHz 设备 %dHz %dch，plug 重采样也没起来）",
				alsaDevice(), C.GoString(C.wa_alsa_error(C.long(openErr))), step, rate, got, channels)
		}
		return nil, fmt.Errorf("alsa open %s: %s（step=%s，流 %dHz %dch，get_rate 原始值=%d）",
			alsaDevice(), C.GoString(C.wa_alsa_error(C.long(openErr))), step, rate, channels, uint32(actual))
	}
	if C.wa_alsa_resampled(pcm) != 0 {
		log.Printf("alsa: 设备不支持 %dHz，已用 plug 层重采样（设备实际 %dHz）", rate, uint(C.wa_alsa_rate(pcm)))
	}
	log.Printf("alsa: %s 请求 %dHz，set_rate_near 返回=%d，对象里=%d，hw_params 后=%d，sizeof=%d", alsaDevice(), rate,
		uint(C.wa_alsa_rate_near()), uint(C.wa_alsa_rate_before()), uint(C.wa_alsa_rate_after()), uint(C.wa_alsa_sizeof()))
	return pcm, nil
}

func alsaPlayURL(url string) error {
	ensureALSAConfig()
	stream, err := openMP3(url)
	if err != nil {
		return err
	}
	if playbackCanceled(url) || !setPCMStream(url, stream) {
		_ = stream.Close()
		return fmt.Errorf("playback canceled")
	}
	defer func() {
		_ = stream.Close()
		clearPCMStream(stream)
	}()

	// 先用流头和 HTTP Content-Length 探测总时长，再把同一个 reader 交给解码器。
	// Peek 不消费数据；若服务端没有 Xing/Info 头，则用 Content-Length 和码率估算。
	br := bufio.NewReaderSize(stream, 64*1024)
	SetDurationMs(probeStream(br, streamSize(stream)))
	decoder, err := mp3.NewDecoder(br)
	if err != nil {
		return fmt.Errorf("decode mp3: %w", err)
	}
	SetPCMRate(decoder.SampleRate())

	music := &alsaMusicStream{rate: decoder.SampleRate(), ch: 2}
	if err := music.ensure(); err != nil {
		return err
	}
	setActiveMusic(music)
	completed := false
	defer func() { music.release(completed) }()
	defer clearActiveMusic(music)

	readBuffer := make([]byte, 64*1024)
	pending := make([]byte, 0, 4)
	// EQ 按当前流的采样率重算系数，并清掉上一条流残留的滤波状态。
	// 实例每条流只取一次(GetEQ 走 sync.Once)，Process 仍然每块调用：
	// 里面只是一次原子读加一个分支，比省掉的那次整块拷贝便宜得多，
	// 而且这样播放中途打开均衡器能立刻生效。
	eq := GetEQ()
	eq.SetSampleRate(decoder.SampleRate())
	ResetEQState()
	for {
		// 暂停就先把设备让出去：只停写不关句柄的话，这条流照样独占着声卡，
		// 小智的 TTS 和唤醒提示音都打不开。解码器位置留在内存里，恢复后
		// 接着写同一块，不需要重新 seek。
		if IsPaused && !playbackCanceled(url) {
			music.release(false)
		}
		for IsPaused && !playbackCanceled(url) {
			time.Sleep(50 * time.Millisecond)
		}
		if playbackCanceled(url) {
			return fmt.Errorf("playback canceled")
		}

		n, readErr := decoder.Read(readBuffer)
		if n > 0 {
			// 稳态下每块本身就是整帧，直接原地处理原地写，不再整块拷一遍。
			// 只有解码器把一帧劈开时，才把不足一帧的残渣攒到下一块一起送。
			if len(pending) == 0 {
				aligned := n / 4 * 4
				if aligned > 0 {
					if err := music.writeBlock(url, eq, readBuffer[:aligned], 4); err != nil {
						return err
					}
				}
				pending = append(pending[:0], readBuffer[aligned:n]...)
			} else {
				pending = append(pending, readBuffer[:n]...)
				aligned := len(pending) / 4 * 4
				if aligned > 0 {
					if err := music.writeBlock(url, eq, pending[:aligned], 4); err != nil {
						return err
					}
					pending = append(pending[:0], pending[aligned:]...)
				}
			}
		}
		if readErr == io.EOF {
			completed = true
			return nil
		}
		if readErr != nil {
			return fmt.Errorf("read decoded pcm: %w", readErr)
		}
	}
}

func alsaPlayPCMStream(r io.Reader, rate, channels int, remoteAddr string) error {
	ensureALSAConfig()
	pcm, err := openALSAPCM(rate, channels)
	if err != nil {
		return err
	}
	alsaPCMmu.Lock()
	alsaCurrentPCM = pcm
	alsaPCMmu.Unlock()

	completed := false
	var writer *alsaWriter
	defer func() {
		if writer != nil {
			writer.close()
		}
		alsaPCMmu.Lock()
		if alsaCurrentPCM == pcm {
			alsaCurrentPCM = nil
		}
		alsaPCMmu.Unlock()
		C.wa_alsa_close(pcm, C.int(boolInt(completed)))
	}()

	frameBytes := channels * 2
	// EQ 按当前流的采样率重算系数，并清掉上一条流残留的滤波状态。
	// 写线程独占调用 Process，避免两条协程同时改滤波状态。
	eq := GetEQ()
	eq.SetSampleRate(rate)
	ResetEQState()
	// 用驱动实际给的缓冲当排队基准：请求 40000us 常被向上取整到周期边界
	// (实测 78-85ms)，写死 40ms 会让目标低于真实地板，跳读永远在触发。
	bufferBytes := int64(C.wa_alsa_buffer_frames(pcm)) * int64(frameBytes)
	if bufferBytes <= 0 {
		bufferBytes = msBytes(rate, frameBytes, pcmSinkBufferMs)
	}
	queue := newPCMQueue(rate, frameBytes, bufferBytes)
	queue.backend = "alsa"
	defer queue.clearPCMStats()
	// 原来是 64KB(≈370ms)：wa_alsa_write 是全量阻塞写，一次塞 370ms 进声卡缓冲，
	// 要塞 300 多毫秒，这期间进程根本腾不出手去丢包。
	readBuffer := make([]byte, msBytes(rate, frameBytes, pcmReadChunkMs))
	pending := make([]byte, 0, len(readBuffer)+frameBytes)
	emptyReads := 0
	// 写线程独占 snd_pcm_writei；128 块 ≈ 1.9 秒的 channel 吸收写入抖动，
	// 满了就阻塞读循环形成背压，等价 aplay 管道写满时的行为。
	writer = newALSAWriter(pcm, eq, frameBytes, rate, 128)
	src := pcmSource{
		socket: func() int64 { return unreadBytes(remoteAddr) },
		sink:   func() int64 { return writer.queuedBytes() },
	}
	log.Printf("alsa: 实时流 %dHz %d声道，声卡缓冲 %dms，目标排队 %dms",
		rate, channels, queue.ms(bufferBytes), queue.ms(queue.target))
	for {
		n, skip, readErr := queue.step(r, readBuffer, src)
		if count := writer.xruns.Load(); count > queue.xruns {
			queue.xruns = count
		}
		if err, ok := writer.writeErr.Load().(error); ok {
			return err
		}
		if n > 0 {
			emptyReads = 0
		}
		if skip {
			// 追赶丢的也是流里的字节，必须和稳态一样按帧拼接：Read 返回多少字节
			// 是随机的，n 不是 frameBytes 的整数倍时，扔掉的余数会让之后所有数据的
			// 帧边界整体错位——左右声道交错，听起来就是白噪音。
			if len(pending) == 0 {
				aligned := n / frameBytes * frameBytes
				pending = append(pending[:0], readBuffer[aligned:n]...)
			} else {
				pending = append(pending, readBuffer[:n]...)
				aligned := len(pending) / frameBytes * frameBytes
				pending = append(pending[:0], pending[aligned:]...)
			}
		} else if n > 0 {
			// 稳态下每块本身就是整帧，直接原地处理原地写，不再整块拷一遍。
			// 只有上游把一帧劈开时，才把不足一帧的残渣攒到下一块一起送。
			// 投递前必须拷一份：readBuffer 下一轮会被 r.Read 覆盖，
			// 而写线程是异步消费这块数据的。
			if len(pending) == 0 {
				aligned := n / frameBytes * frameBytes
				if aligned > 0 {
					chunk := append([]byte(nil), readBuffer[:aligned]...)
					if err := writer.write(chunk); err != nil {
						return err
					}
					queue.writtenBytes += int64(aligned)
				}
				pending = append(pending[:0], readBuffer[aligned:n]...)
			} else {
				pending = append(pending, readBuffer[:n]...)
				aligned := len(pending) / frameBytes * frameBytes
				if aligned > 0 {
					chunk := append([]byte(nil), pending[:aligned]...)
					if err := writer.write(chunk); err != nil {
						return err
					}
					queue.writtenBytes += int64(aligned)
					pending = append(pending[:0], pending[aligned:]...)
				}
			}
		}
		if n == 0 && readErr == nil {
			emptyReads++
			if emptyReads >= 100 {
				return io.ErrNoProgress
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				if len(pending) != 0 {
					return fmt.Errorf("incomplete PCM frame: received %d trailing bytes, expected a multiple of %d", len(pending), frameBytes)
				}
				completed = true
				return nil
			}
			return fmt.Errorf("read PCM stream: %w", readErr)
		}
	}
}

// ensure 确保这条流拿到设备；每首歌开始时调一次。
func (m *alsaMusicStream) ensure() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ensureLocked()
}

// ensureLocked 暂停期间句柄是 nil，恢复后按原来的采样率/声道数重新打开。
// 调用方必须持有 m.mu。
func (m *alsaMusicStream) ensureLocked() error {
	if m.pcm != nil {
		return nil
	}
	pcm, err := openALSAPCM(m.rate, m.ch)
	if err != nil {
		return err
	}
	m.pcm = pcm
	alsaPCMmu.Lock()
	alsaCurrentPCM = pcm
	alsaPCMmu.Unlock()
	return nil
}

// release 把设备让出去。暂停、切歌、结束都走这里；
// drain 为 true 时先把声卡缓冲里剩下的音频播完再关。
func (m *alsaMusicStream) release(drain bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	pcm := m.pcm
	if pcm == nil {
		return
	}
	m.pcm = nil
	alsaPCMmu.Lock()
	if alsaCurrentPCM == pcm {
		alsaCurrentPCM = nil
	}
	alsaPCMmu.Unlock()
	C.wa_alsa_close(pcm, C.int(boolInt(drain)))
}

// writeBlock 把一块按帧对齐的 PCM 过完 EQ 再交给声卡。
// 调用方保证 len(data) 是 frameBytes 的整数倍且非 0。
//
// 暂停期间这一块会一直卡在锁里等，不会被丢掉：恢复后设备拿回来接着写，
// 听感上是"从暂停那一刻继续"，而不是跳掉一小段。
func (m *alsaMusicStream) writeBlock(url string, eq *EQ, data []byte, frameBytes int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for IsPaused && !playbackCanceled(url) {
		m.mu.Unlock()
		time.Sleep(50 * time.Millisecond)
		m.mu.Lock()
	}
	if playbackCanceled(url) {
		return fmt.Errorf("playback canceled")
	}
	if err := m.ensureLocked(); err != nil {
		return err
	}
	eq.Process(data)
	frames := C.ulong(len(data) / frameBytes)
	written := C.wa_alsa_write(m.pcm, unsafe.Pointer(&data[0]), frames)
	if written < 0 {
		return fmt.Errorf("alsa write: %s", C.GoString(C.wa_alsa_error(C.long(written))))
	}
	// 进度按"真正交给声卡的字节数"算，暂停时写循环会停，计数自然停
	AddPlayedBytes(int64(len(data)))
	return nil
}

// alsaQueuedBytes 返回声卡侧当前排队的字节数，查不到就按缓冲满来估。
func alsaQueuedBytes(pcm *C.wa_alsa_pcm, frameBytes, rate int) int64 {
	delay := C.wa_alsa_delay(pcm)
	if delay < 0 {
		return msBytes(rate, frameBytes, pcmSinkBufferMs)
	}
	return int64(delay) * int64(frameBytes)
}

// alsaWriter 把 snd_pcm_writei 关在独占的 OS 线程里。
//
// 内置 ALSA 直接打开 default 时，厂商 aeq 插件的 10 段 biquad 和 writei 的
// 阻塞都跑在调用方线程上。在弱 CPU 的单核设备上，这会拖住读 socket 的循环，
// 数据堆在内核接收缓冲，触发追赶和 xrun。这里用独立 goroutine + LockOSThread
// 承担写入，读循环只管投递数据块，两者之间用有界 channel 传递，
// 效果等同于 aplay 子进程的进程隔离。
type alsaWriter struct {
	pcm        *C.wa_alsa_pcm
	eq         *EQ
	frameBytes int
	rate       int
	in         chan []byte
	stop       chan struct{}
	done       chan struct{}

	// 写线程采样、读线程只读，原子访问。
	delayBytes atomic.Int64
	pending    atomic.Int64 // 已投递到 channel、还没写进声卡的字节
	xruns      atomic.Int64
	writeErr   atomic.Value // error
}

func newALSAWriter(pcm *C.wa_alsa_pcm, eq *EQ, frameBytes, rate int, queueBlocks int) *alsaWriter {
	w := &alsaWriter{
		pcm:        pcm,
		eq:         eq,
		frameBytes: frameBytes,
		rate:       rate,
		in:         make(chan []byte, queueBlocks),
		stop:       make(chan struct{}),
		done:       make(chan struct{}),
	}
	// 还没写过时按"缓冲满"估，避免第一块之前 delay=0 让 fix() 的 target 过低。
	w.delayBytes.Store(msBytes(rate, frameBytes, pcmSinkBufferMs))
	go w.loop()
	return w
}

// queuedBytes 返回声卡侧排队：channel 里没写的 + 已写进声卡没播的。
// 主循环投递时就给 writtenBytes 记账了，这段必须算进 sink，否则 queued 会漏。
func (w *alsaWriter) queuedBytes() int64 {
	return w.pending.Load() + w.delayBytes.Load()
}

// loop 独占一个 OS 线程写声卡，与主循环解耦。
func (w *alsaWriter) loop() {
	defer close(w.done)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	for {
		select {
		case <-w.stop:
			return
		case data := <-w.in:
			w.eq.Process(data)
			frames := C.ulong(len(data) / w.frameBytes)
			n := C.wa_alsa_write(w.pcm, unsafe.Pointer(&data[0]), frames)
			w.pending.Add(-int64(len(data)))
			if n < 0 {
				w.writeErr.Store(fmt.Errorf("alsa write: %s", C.GoString(C.wa_alsa_error(C.long(n)))))
				return
			}
			AddPlayedBytes(int64(len(data)))
			// 每次写完采样一次声卡排队和欠载，主循环只读快照。
			w.delayBytes.Store(alsaQueuedBytes(w.pcm, w.frameBytes, w.rate))
			w.xruns.Store(int64(C.wa_alsa_xruns(w.pcm)))
		}
	}
}

// write 投递一块按帧对齐的 PCM。channel 满时阻塞，形成背压。
func (w *alsaWriter) write(data []byte) error {
	// 先记账再投递：写线程取走后会减。select 失败（停止/出错）时把账减回。
	n := int64(len(data))
	w.pending.Add(n)
	select {
	case <-w.done:
		w.pending.Add(-n)
		if err, ok := w.writeErr.Load().(error); ok {
			return err
		}
		return fmt.Errorf("alsa writer stopped")
	case <-w.stop:
		w.pending.Add(-n)
		return fmt.Errorf("alsa writer stopped")
	case w.in <- data:
		return nil
	}
}

// close 停止写线程并等待退出。必须在 C.wa_alsa_close 之前调用。
func (w *alsaWriter) close() {
	close(w.stop)
	<-w.done
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func alsaCancelPlayback() {
	alsaPCMmu.Lock()
	defer alsaPCMmu.Unlock()
	if alsaCurrentPCM != nil {
		C.wa_alsa_drop(alsaCurrentPCM)
	}
}

// alsaPausePlayback 暂停即让出设备。光停写不关句柄的话，这条流仍然独占着
// 声卡，小智的 TTS 只会拿到 EBUSY——这正是一暂停就发不出声的原因。
func alsaPausePlayback() error {
	if m := activeMusic(); m != nil {
		m.release(false)
	}
	return nil
}

func alsaResumePlayback() error {
	return nil
}

func alsaSetVolume(value string) error {
	ensureALSAConfig()
	volume, err := parseALSAVolume(value)
	if err != nil {
		return err
	}
	device := C.CString(alsaDevice())
	defer C.free(unsafe.Pointer(device))
	if mixerErr := C.wa_alsa_mixer_set(device, C.long(volume*100)); mixerErr < 0 {
		return fmt.Errorf("alsa mixer set: %s", C.GoString(C.wa_alsa_error(C.long(mixerErr))))
	}
	return nil
}

func alsaChangeVolume(value string) error {
	ensureALSAConfig()
	trimmed := strings.TrimSpace(value)
	delta := 1.0
	if strings.HasSuffix(trimmed, "%-") {
		delta = -1
		trimmed = strings.TrimSuffix(trimmed, "%-")
	} else if strings.HasSuffix(trimmed, "%+") {
		trimmed = strings.TrimSuffix(trimmed, "%+")
	} else {
		return alsaSetVolume(trimmed)
	}
	amount, err := strconv.ParseFloat(trimmed, 64)
	if err != nil {
		return fmt.Errorf("invalid ALSA volume %q: %w", value, err)
	}
	device := C.CString(alsaDevice())
	defer C.free(unsafe.Pointer(device))
	if mixerErr := C.wa_alsa_mixer_change(device, C.long(delta*amount)); mixerErr < 0 {
		return fmt.Errorf("alsa mixer change: %s", C.GoString(C.wa_alsa_error(C.long(mixerErr))))
	}
	return nil
}

func parseALSAVolume(value string) (float64, error) {
	trimmed := strings.TrimSpace(strings.TrimSuffix(value, "%"))
	percent, err := strconv.ParseFloat(trimmed, 64)
	if err != nil || percent < 0 || percent > 100 {
		return 0, fmt.Errorf("invalid ALSA volume %q", value)
	}
	return percent / 100, nil
}
