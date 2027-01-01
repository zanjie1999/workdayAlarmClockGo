# 工作咩闹钟  
社畜的一天从美好的音乐开始  

<img width="240" height="240" src="https://github.com/user-attachments/assets/de4e9f0b-16ed-4e68-a8eb-b9f039b12f64" />

**使用 Go 重构的跨平台智能音箱后端**  
原项目是 [工作日闹钟](https://github.com/zanjie1999/workdayAlarmClock)，从2017年用Python2写出来后，使用Python3重构，现在使用Golang重构，最大的原因是想适配Android  

工作日闹钟（法定节假日、调休、大小周、指定日期等规则）｜小智AI语音助手｜网易云音乐、QQ音乐、酷狗音乐与网络电台｜局域网音视频串流（电脑音箱 / 麦克风 / 显示器、全屋同步播放）｜WebDAV轻NAS文件管理

支持 Linux、Android、Windows、macOS 等多平台，其中 Linux 和 Android 适配最好；Android 之外的设备还可以用 [LVGL 图形界面](https://github.com/zanjie1999/workdayAlarmClock-lvgl) 获得按键/触摸屏界面，并针对低配置设备做了资源优化。

<img width="700" alt="image" src="https://github.com/user-attachments/assets/f4a2a611-f8cc-4765-8978-5b811d867dda" />

### 技术亮点
- 基于 Go 实现跨平台服务端，另还有Android和LVGL壳。
- 涉及音频输出适配，包括 ALSA、TinyALSA、GStreamer 等。
- 局域网音频串流实测端到端延迟最高约 100ms。
- 3 台性能差距悬殊，不同系统，不同CPU架构的设备连续播放 1.5 小时仍能保持同步。
- 部分硬件的特殊适配，如 Android 摄像头云台控制，音箱LED灯板等。

### 这个程序将解决传统闹钟的几个问题：
1. 在节假日调休的情况下，该响的时候不响不该响的时候响
2. 闹钟铃声千篇一律，天天一样，容易听腻
3. 闹钟时间不够长，声音不够大，容易睡过头
4. 小爱音响断网后闹钟不会响
5. 闹钟随机音乐不能放我喜欢的歌
6. 随机播放重复概率过高
7. 无法设置指定日期的闹钟
8. 无大小周支持

### 核心功能
- **灵活的工作日规则**：支持法定节假日、调休补班、大小周等复杂排班规则，自动计算闹钟时间。
- **个性化音乐闹钟**：支持网易云音乐、QQ音乐、酷狗等音乐播放方式，也能播放网络电台和本地文件，每天可以使用不同的闹钟铃声，让每天从不同的音乐开始。
- **AI 语音助手**：接入小智 AI（Linux、Android），支持语音唤醒、对话与打断。
- **跨平台运行**：使用 Go 重构服务端，支持 Linux、Android、Windows、macOS 等多种运行环境，其中 Linux 和 Android 适配最好。
- **WebDAV 文件管理**：支持通过 WebDAV 管理音乐等文件资源。
- **局域网音频串流**：将手机、电视盒子等设备变成电脑的网络音箱，支持多设备同步播放。
- **局域网视频串流**：支持局域网音视频传输及相关设备控制功能。
- **低资源运行**：针对骁龙 210 等低配置设备进行资源优化，Android 环境内存占用约 47MB。

## 功能介绍
### 闹钟设置
设置选项都很直观，如果没搞懂，可以看[哔哩哔哩 郑羊羊 的视频](https://space.bilibili.com/9992930/lists/9305328)  
<img width="700" alt="image" src="https://github.com/user-attachments/assets/30dd302e-1fd0-4f35-aa72-2d2386aa485f" />

#### 关于“上一首”按钮的特殊说明
在没有播放记录时，会播放设置的默认歌单，再按一次则随机播放  
在有播放记录时，会播放上一首，再按一次播放设置的默认歌单，再按一次则随机播放  
在Android支持多媒体物理按键控制，逻辑相同  
其中一说宝宝的鼻子是停止按钮，叮咚play的勿扰按钮短按暂停长按停止

#### 天气播报
会在每次闹钟停止后（手动停止或播放完自动停止），播报今天的天气和前一天的温度差，以便决定穿什么衣服  
你需要手动在闹钟设置中输入天气代码的框中输入你的区/市，并点击右边的查询按钮，保存设置后尝试点击“测试获取天气”来检查是否能正常使用  
因配额资源有限，请勿将我的语音合成api用于其他用途，谢谢合作，否则将会取消这一功能

#### 音频缓存
可以在没有网络的时候播放之前播放过的歌曲  
设置了缓存目录后，并且重启启动后，可以在 `/music` 对缓存进行浏览  
可以在闹钟设置中配置缓存上限（默认1024MB），如果缓存达到上限，会先删除最旧的一个mp3
歌单会优先使用网络的，歌曲则会优先播放缓存的，在切换音质后需要清理缓存才能播放目标音质的音频  
另外增加了 `/sdcard` 路径，用于访问Android设备的sdcard中的文件  

#### 播放本地文件
歌单输入框除了可以填歌单id，也可以填 `./` 或 `/` 开头的路径（Windows 盘符如 `C:/` 也行）
填目录就扫描该目录（含子目录）下的所有文件当作歌单，填文件路径就只放那一个

#### 全屋同步播放
实现了一个很酷的功能，可以让局域网所有工作咩闹钟设备同时放一样的音乐，也可以叫UDP广播群控  
只需要在闹钟设置中想作为主机的设备上勾选 `全屋同步播放主机` 即刻  
由于配置不一样的配置的设备处理的速度不一样，所以你可能需要在闹钟设置中配置 `同步偏移`  
单位是ms毫秒（1秒=1000毫秒），数字越大，将越早开始播放，数字越小（可以为负数）  
说小米垃圾是有原因的，os1系统的k60pro播放音频的速度居然比骁龙625 miui10的红米note4x还慢了710ms  

### 我的歌单
可以用Cookie登录各平台账户，实现点击即放的播放控制  
登录后，在任意可以输入歌单id的地方输入 `fm` 即可播放私人FM，甚至可以作为闹钟  
<img width="1280" height="800" alt="image" src="https://github.com/user-attachments/assets/40ef7d94-d976-49d2-bcc7-8df90c97ad1e" />

### WebDAV
`/music` 和 `/sdcard` 支持简易WebDAV，可以当小网盘用，直接挂载后拖文件进去  
支持 `OPTIONS`、`PROPFIND`、`MKCOL`、`PUT`、`DELETE`、`MOVE`、`COPY`  
```
# 上传
curl -T 歌曲.mp3 http://127.0.0.1:8080/music/歌曲.mp3
# 删除
curl -X DELETE http://127.0.0.1:8080/music/歌曲.mp3
# 建目录
curl -X MKCOL http://127.0.0.1:8080/music/sub/
# 重命名/移动（Windows新建文件夹很抽象，是先创建再重命名的）
curl -X MOVE -H "Destination: http://127.0.0.1:8080/music/新名字.mp3" http://127.0.0.1:8080/music/歌曲.mp3
# 复制
curl -X COPY -H "Destination: http://127.0.0.1:8080/music/歌曲2.mp3" http://127.0.0.1:8080/music/歌曲.mp3
# 看目录（Depth 0 只看自己，Depth 1 列一层）
curl -X PROPFIND -H "Depth: 1" http://127.0.0.1:8080/music/
```  
Windows可以直接在资源管理器地址栏输入比如 `\\192.168.1.152@8080\music` 访问，macOS等则需要挂载 `http://192.168.1.152:8080/music` 映射网络驱动器时也需要使用http开头的

注意写入 `/music` 的文件同样参与缓存上限淘汰，可能被自动清理  

### Linux和Android端当电脑的音箱(就像AirPlay那样)
Linux 上可以向 `/aplay` 发送原始 `s16le` PCM 音频，支持`POST`和`PUT`和`GET`。并用`aplay`播放。默认格式为44100Hz、双声道，也可通过 `rate` 和 `channels` 参数指定

Windows直接用上位机 [loopbackPost](https://github.com/zanjie1999/loopbackPost)  
macOS直接用上位机 [loopbackPost-mac]([https://github.com/zanjie1999/loopbackPost](https://github.com/zanjie1999/loopbackPost-mac))  
延迟比雷鸟显示器的耳机孔延迟还低  

或者用ffmpeg和curl（采集设备名按本机情况替换）：
```cmd
ffmpeg -f dshow -i audio="立体声混音 (Realtek High Definition Audio)" -acodec pcm_s16le -ar 44100 -ac 2 -f s16le - | curl.exe -T - "http://192.168.1.147:8080/aplay?rate=44100&channels=2"
```

### 作为电脑麦克风（WoMic麦克风）
兼容WoMic的电脑端，但可以提供更好的音质，并且能与小智AI语音唤醒共用麦克风  
在Web端的“小智AI”设置中中勾选“WoMic麦克风”即可开启，然后直接用电脑端端Wo Mic Client连接即可，连接后会有“嘟”的提示音  

### Linux和Android端当电脑的显示器
其实就是把画面刷到fb0，简单粗暴，无需任何依赖就能直接显示，缺点是没有硬件加速，比较吃音箱CPU，支持双缓冲，小分辨率下丝滑  
只要把mjpg的画面推到 `/fb` 就可以了，fb0的详细信息可以通过 `/fbinfo` 获取到  

如果设备的fb尺寸大于屏幕尺寸，可以用 `FB_WIDTH` 和 `FB_HEIGHT` 覆盖分辨率。例如fb0为1280x600但屏幕为1280x480时，可设置：  
```sh
FB_WIDTH=1280 FB_HEIGHT=480 ./workdayAlarmClock-linux-arm
```
显示端mjpg与fb尺寸相同将直接显示，否则将居中显示  

Windows直接用上位机 [displayPost](https://github.com/zanjie1999/displayPost)  
无需计算再手动计算分辨率，延迟更低（本来还有虚拟显示器的设计但又懒得写了，你可以自己用lddDisplay虚拟一个）  

<details>
<summary>或者用ffmpeg和curl</summary>
    
在macOS下，你需要先获取当前要采集设备的列表：  
```
ffmpeg -f avfoundation -list_devices true -i ""
```
然后找到你要的设备，换掉-i的4，以及改下这里272x272的分辨率和ip：  
```
ffmpeg -f avfoundation -thread_queue_size 128 -framerate 10 -fflags nobuffer -flags low_delay -probesize 32 -analyzeduration 0 -i "4:none" -vf "scale=272:272:force_original_aspect_ratio=decrease:flags=fast_bilinear,pad=272:272:(ow-iw)/2:(oh-ih)/2:black" -vsync passthrough -q:v 8 -flush_packets 1 -avioflags direct -f mpjpeg pipe:1 | curl --http1.1 -H "Content-Type: multipart/x-mixed-replace; boundary=ffmpeg" -T - "http://192.168.1.165:8880/fb"
```

在Windows下：
使用DXGI采集 `output_idx=0` 就是第1个显示器，有两处分辨率需要修改 `scale=480:320` 和 `pad=480:320`  

比如任你说音箱这个480x320的屏:  
```
ffmpeg -f lavfi -i "ddagrab=output_idx=0:framerate=30:draw_mouse=1" -vf "hwdownload,format=bgra,scale=480:320:force_original_aspect_ratio=decrease:flags=fast_bilinear,pad=480:320:(ow-iw)/2:(oh-ih)/2:black" -q:v 8 -flush_packets 1 -f mpjpeg pipe:1 | curl.exe --http1.1 -H "Content-Type: multipart/x-mixed-replace; boundary=ffmpeg" -T - "http://192.168.1.154/fb"
```
比如AKU的屏128x160转90度
```
ffmpeg -f lavfi -i "ddagrab=output_idx=0:framerate=30:draw_mouse=1" -vf "hwdownload,format=bgra,scale=160:128:force_original_aspect_ratio=decrease:flags=fast_bilinear,pad=160:128:(ow-iw)/2:(oh-ih)/2:black,transpose=2" -q:v 8 -f mpjpeg pipe:1 | curl.exe --http1.1 -H "Content-Type: multipart/x-mixed-replace; boundary=ffmpeg" -T - "http://192.168.1.144/fb"
```
比如Kindle Voyage等高分屏机器
```
ffmpeg -f lavfi -i "ddagrab=output_idx=0:framerate=30:draw_mouse=1" -vf "hwdownload,format=bgra,transpose=1,scale=1072:1448:force_original_aspect_ratio=decrease:flags=fast_bilinear,pad=1072:1448:(ow-iw)/2:(oh-ih)/2:black,format=gray" -pix_fmt gray -q:v 8 -flush_packets 1 -f mpjpeg pipe:1 | curl.exe --http1.1 -H "Content-Type: multipart/x-mixed-replace; boundary=ffmpeg" -T - "http://192.168.2.195:8080/fb"
```

</details>

### 小智AI
仅Linux端，通用版本暂不具备语音唤醒功能，而RNS音响的版本支持4麦克风降噪和语音唤醒，你也可以自行交叉编译开启cgo的完整版本  
可以发送http请求到 `/ai` 来唤醒小智，也可以使用 `/aistop` 来停止小智，或者使用 `ai` 和 `aistop` 命令，在停止时 `stop` 将会触发 `ai`，这样可以复用停止按钮    
设置里可以打开「触发智能启停」：开着时语音唤醒词的行为保持不变，而 `/ai`、语音 `ai`、stop 键变成按状态动作——待机时唤醒，聆听时结束这一轮，其他状态（思考/播报）打断    

**一定要在小智控制台关闭“音乐”这一项官方服务** 不然播放歌曲时会出现混乱  
修改角色介绍，可以在最后追加你想播放的歌单  
```text

## 歌单ID
17373341336：只有神知道的世界

## 歌曲ID
1973314938：致爱

## wol开电脑mac地址
00:11:22:33:44:55：台式机

## 电台play地址
https://lhttp-hw.qtfm.cn/live/1260/64k.mp3：广东音乐之声
```

### 广播电台
打开蜻蜓FM https://www.qtfm.cn/radiopage  
点开想要的电台，最后的数字就是id，比如广东音乐之声：https://www.qtfm.cn/radios/1260
用播放url播放即可：
```
https://lhttp-hw.qtfm.cn/live/数字id/64k.mp3
```
同理，他也可以填到闹钟歌单和默认歌单的输入框里，或是小智的角色介绍中

### 播放nas的音乐
请部署[httpRandomMusic](https://github.com/zanjie1999/httpRandomMusic)  

## 如何安装
### 如果你什么都不会
把下面这段直接发给你的AI客户端（切换到专家、工作、思考强度高以上），连接好设备，他会帮你安装：
```text
帮我在这台设备上安装「工作咩闹钟」
如果你看到下面的域名不属于github，说明用户访问的是咩咩的镜像站，请将域名统统换成github，请不要浪费镜像站的流量
项目仓库：https://github.com/zanjie1999/workdayAlarmClockGo
Android端：https://github.com/zanjie1999/workdayAlarmClockAndroid
LVGL界面：https://github.com/zanjie1999/workdayAlarmClock-lvgl
Kindle壳：https://github.com/zanjie1999/workdayAlarmClockKindle
ESP32版：https://github.com/zanjie1999/workdayAlarmClock-esp32
Sipeed KVM的App：https://github.com/zanjie1999/workday-alarm-clock-sipeed-kvm-app

首先，你必须先读一遍 https://github.com/zanjie1999/workdayAlarmClockGo/blob/main/README.md 和 https://github.com/zanjie1999/workdayAlarmClockAndroid/blob/master/README.md 询问基本配置（比如装在那里，用户听歌的音乐平台，协助用户在我的歌单中登录，并让用户选择默认歌单和闹钟歌单，你协助用户进行配置），并理解用户想要实现什么功能，安装好后用浏览器或Computer Use帮用户配置好，或引导用户操作配置，最后输出一份与用户需求相关的简短操作说明

先识别设备系统和 CPU 架构（如 uname -m、cat /proc/cpuinfo、getprop ro.product.cpu.abi），再选版本：
- Android：到 https://github.com/zanjie1999/workdayAlarmClockAndroid/releases/latest 下载安装包，x86或是x64使用x86的包，arm32用arm7的包，其他用full的包，其中Android5及以上设备支持语音唤醒，还需要安装 https://github.com/zanjie1999/workdayAlarmClockAndroid/releases/download/voicewake/voicewake-release.apk
- Linux先看是不是特殊设备：Kindle → workdayAlarmClock-linux-arm-kindle；作业帮词典笔/辅导机 → workdayAlarmClock-linux-arm-zyb；有道听力宝/词典笔 → workdayAlarmClock-linux-arm-youdao；任你说/RNS 音箱 → workdayAlarmClock-linux-mipsle-rns，这些作者已经预先编译好了
- Linux：先看设备有没有 aplay、arecord、amixer 这些命令，如果有，可以直接使用 https://github.com/zanjie1999/workdayAlarmClockGo/releases/latest 中对应架构的linux二进制文件，如果没有，需要使用内置的alsa支持，则需要开启cgo带alsa编译
- 其他平台：到 https://github.com/zanjie1999/workdayAlarmClockGo/releases/latest 找对应的二进制文件或者直接编译

Android 用 adb install -r 安装 apk，如果没有adb，或是设备无法安装app，可以尝试将app放到系统分区
下载后在合适的位置创建一个名为 workdayAlarmClock 的目录，把二进制文件放到目录中，不要修改文件名，可以写一个脚本，先cd切换到当前目录再运行，所有的配置和文件会保存在启动时目录
Linux 下载后 chmod +x，后台运行用：./workdayAlarmClock-linux-xxx </dev/null >/dev/null 2>&1 &
Android之外的系统，如果需要图形界面时再装 LVGL：把LVGL二进制放到 workdayAlarmClock/lvgl/ 下并重命名为 wac，运行 wac 时会根据环境变量启动主程序，具体可以看lvgl仓库的README.md
启动后在浏览器打开 http://设备IP:8080 配置

不要安装与设备架构不匹配的版本，如果拿不到设备信息或权限，先告诉用户设备型号和系统信息
```

### 手动安装
#### 如果你想在没有nohup的系统下在后台运行，你需要这样启动，不然会被系统杀掉
```
./workdayAlarmClock-linux-arm </dev/null >/dev/null 2>&1 &
```


Android使用 [App](https://github.com/zanjie1999/workdayAlarmClockAndroid)  

[Linux LVGL界面](https://github.com/zanjie1999/workdayAlarmClock-lvgl) 支持按键和触摸屏  

Linux 的 CGO 构建会优先使用直接 ALSA；纯 Go 构建使用 ALSA 的 `aplay`，找不到时自动回退到 TinyALSA 的 `tinyplay`。程序会流式解码 MP3。

如果设备的音频输出设备不对，可通过环境变量指定 ALSA 设备，例如 `ALSA_DEVICE=sysdefault` 或 `ALSA_DEVICE=sysdefault:CARD=rv1106acodec`，可以通过 `aplay -L` 查看可用的设备列表

使用 `CGO_ENABLED=1` 在 Linux 上编译时，如果检测到 `libasound.so.2` 和 `/dev/snd/pcmC*D*p`，程序会默认直接调用 ALSA 播放和调节音量，不需要 `aplay`、`amixer`。编译环境需要 ALSA 开发头文件和库：
```
CGO_ENABLED=1 go build
```
没有 ALSA 开发环境时，使用默认的纯 Go 构建，程序会继续使用 `aplay` 或 `tinyplay`。

如需强制使用 TinyALSA，可以在启动时指定 `tinyplay` 或其完整路径：
```
./workdayAlarmClock-linux-arm tinyplay
# 或
./workdayAlarmClock-linux-arm /usr/bin/tinyplay
```

Buildroot 使用 TinyALSA 时需要启用库和工具：
```
BR2_PACKAGE_TINYALSA=y
BR2_PACKAGE_TINYALSA_TOOLS=y
```
TinyALSA 使用默认声卡和设备 `0,0`，并要求 `tinyplay`、`tinymix` 采用 TinyALSA 2.0.0 的命令行语法。目标声卡需要原生支持音频文件的采样率，因为 TinyALSA 不负责重采样。

Kindle 使用系统自带的 GStreamer 播放，程序会直接将解码后的 PCM 交给 `/usr/bin/gst-launch` 和 `mixersink`，不需要安装播放器，音量由 Kindle 系统管理。

其他平台也可以使用 [meMp3Player](https://github.com/zanjie1999/meMp3Player) 作为播放器使用。
即这样启动 `workdayAlarmClock 你的播放器路径`  
比如 `workdayAlarmClock ./meMp3Player`

也可以安装 sox，或者使用你喜欢的播放器。  
Linux: `包管理器比如apt或者yum等 install sox`  
macOS: `brew install sox`  

Windows随便找个播放器基本都能用，比如`meMp3Player`，需要播放时阻塞，放完自动退出的那种
Windows：这样启动 `workdayAlarmClock 你的播放器路径`  

暂停支持 Android、Linux ALSA 和 Kindle；音量控制支持 Android 与 Linux ALSA，Kindle 使用系统音量

打开同局域网任意设备的浏览器，访问 `http://你的设备ip地址:8080`  
点击 闹钟设置 根据说明进行设置  
对浏览器没有要求，ie5即使关闭js也能实现基础的功能  
另外有关于指定日期闹钟的设置，你可以使用半角逗号`,`进行分隔，一次性输入多个日期，比如，8月3日和12月11日，就输入`0803,1211`  

因v13修改了闹钟存储方式来支持同时间多闹钟，以及指定日期闹钟，你可根据当月排班来设置闹钟，因此从低版本更新到v13之后的版本，需要手动删除所有闹钟再更新

v18.5开始允许在默认歌单和闹钟歌单id的位置输入流媒体的URL，比如你可以输入一个当地新闻广播的流媒体地址，让每天早上的闹钟播放的是当地的新闻

v43.0增加自动更新，不再需要繁琐的手动替换了

v56.0增加私人FM支持，登录后，在任意歌单id输入框输入fm即可播放私人FM，甚至可以作为闹钟

## 指令
除了直接在shell输入，还可以直接在访问地址后拼接，使用GET请求调用，如 `http://127.0.0.1:8080/1key`
```shell
# 停止播放
stop
# 暂停
pause
# 恢复播放
resume
# 播放URL
play URL
# 切换暂停、恢复
play
# 设置音量
vol 数字
# 音量加
volp
# 音量减
volm
# 下一首
next
# 上一首
prev
# 退出
exit
# 一键播放歌单、停止
1key
# 唤醒或打断小智
ai
# 停止小智
aistop
# 停止音乐；音乐已停止时等同于 ai
stop
# 定时停止
stop 分钟数
# 播放歌单id
playlist 7668635210
# 播放歌曲
playmusic 2604307454
# 搜索歌曲并播放（当前音乐平台，搜索结果第一页作为播放列表，从第一首开始，播不了的会自动顺延）
search 晴天
# 收藏当前正在播放的歌曲（加进账号里"我喜欢"的歌单）
like
# 查询闹钟 返回一行json如 {"alarms":[{"time":"0730","types":["1","6"]}]}
alarmlist
# 添加闹钟 时间为HHmm，类型用半角逗号分隔 1法定工作日 2法定休息日 3仅一次 4每天 5周日 6周一 7周二 8周三 9周四 10周五 11周六，4位数字是某月某日
alarmadd 0730 1,6
# 删除闹钟 参数同上，只删掉对得上的类型
alarmdel 0730 1,6
# 测试闹钟
testalarm
# 创建文件
touch 文件名
# 删除文件
rm 文件名
# 设置缓存路径 路径为null则关闭，不传则输出当前值
savepath 路径
# 获取ip地址
ip
# 检查GitHub上是否有新版本
checkupdate
# 更新到最新版本（下载替换后自动重启）
update
# 获取系统信息
sysinfo
# wol网络唤醒
wol MAC地址
```

## 特殊设备适配
### 作业帮w80博学版等Linux词典笔
先用`connmanctl`把wifi连一下  
```
enable wifi
agent on
scan wifi
services
# 会输出扫描到的wifi
connect 复制名字右侧那串
# 输入密码按回车就连上了
quit
```
下载直接运行`workdayAlarmClock-linux-arm`就可以
```
mkdir /home/root/workdayAlarmClock
cd /home/root/workdayAlarmClock
curl -L -o workdayAlarmClock-linux-arm https://github.com/zanjie1999/workdayAlarmClockGo/releases/latest/download/workdayAlarmClock-linux-arm
chmod +x workdayAlarmClock-linux-arm

cat << SPARKLE > /home/root/workdayAlarmClock/start.sh
#!/bin/sh
cd /home/root/workdayAlarmClock
./workdayAlarmClock-linux-arm aplay </dev/null >/dev/null 2>&1 &
SPARKLE

chmod +x /home/root/workdayAlarmClock/start.sh

# 直接启动
/home/root/workdayAlarmClock/start.sh
```
增加开机启动
```
mount -o rw,remount /
printf '%s\n' \
'#!/bin/sh' \
'case "$1" in' \
'  start)' \
'    cd /home/root/workdayAlarmClock || exit 1' \
'    start-stop-daemon --start --background --exec /usr/bin/env /home/root/workdayAlarmClock/start.sh' \
'    ;;' \
'  stop)' \
'    start-stop-daemon --stop --exec /home/root/workdayAlarmClock/workdayAlarmClock-linux-arm' \
'    ;;' \
'esac' \
'exit 0' \
> /etc/init.d/workdayAlarmClock

chmod +x /etc/init.d/workdayAlarmClock
ln -s /etc/init.d/workdayAlarmClock /etc/rcS.d/S90workdayAlarmClock
# 然后就可以用 /etc/init.d/workdayAlarmClock start 来启动了
```

### 作业帮辅导机B010
注意屏幕分辨率是1280x480,fb的大小比屏幕会大一点  
方法跟上方一样,如果需要当显示器,还需要关掉weston释放drm显示通道（我真的懒得写wayland实现了)  
```
/etc/init.d/weston stop
```
那启动脚本可以这样写  
其中control_engine掌管按键和熄屏  
```
cat << 'SPARKLE' > /home/root/workdayAlarmClock/start.sh
#!/bin/sh
sh -c 'sleep 20; ps|grep -E "z03|Z03|control_engine"|awk "{system(\"kill -9 \"\$1)}"' &
/etc/init.d/weston stop
cd /home/root/workdayAlarmClock
killall workdayAlarmClock-linux-arm
FB_WIDTH=480 FB_HEIGHT=1280 ./workdayAlarmClock-linux-arm aplay </dev/null >/dev/null 2>&1 &
SPARKLE

chmod +x /home/root/workdayAlarmClock/start.sh

# 这样直接运行就能关掉作业帮的ui,当个屏用
/home/root/workdayAlarmClock/start.sh
```
如果你想开机就不启动作业帮的ui
```
rm /etc/rc5.d/S96zybz03qt-init /etc/rc5.d/S09weston
```
还原也很简单
```
cd /etc/rc5.d
ln -s ../init.d/zybz03qt-init S96zybz03qt-init
ln -s ../init.d/weston S09weston
```


### Kindle
下载方式同上，运行命令不一样
```
./workdayAlarmClock-linux-arm kindle
```

### AKU音箱
支持LVGL，具体安装方法请看[workdayAlarmClock-lvgl](https://github.com/zanjie1999/workdayAlarmClock-lvgl)  
支持语音唤醒，具体安装方法请看[aku-voicewake-btspeaker](https://github.com/zanjie1999/aku-voicewake-btspeaker)，Web的语音唤醒开关是无效的  

先配置好网络  
```
cat << SPARKLE > /etc/wifi/wpa_supplicant.conf
ctrl_interface=/etc/wifi/sockets
update_config=1
country=US

network={
    ssid="wifi名字纯英文"
    psk="wifi密码"
    key_mgmt=WPA-PSK
}
SPARKLE

# 开机连wifi
sed -i '/^exit 0/i \ifconfig wlan0 up; wpa_supplicant -B -i wlan0 -c /etc/wifi/wpa_supplicant.conf; udhcpc -i wlan0 &' /etc/rc.local

```

下载并添加到开机启动  

首先你需要先在Releases手动下载 `workdayAlarmClock-linux-arm`
然后在adb shell中运行
```
mkdir /root/workdayAlarmClock
```

开个cmd或者终端,不要adb shell
```
adb push 把下载的文件拖进来 /root/workdayAlarmClock/workdayAlarmClock-linux-arm
```

回去继续
```
chmod +x /root/workdayAlarmClock/workdayAlarmClock-linux-arm

cat << SPARKLE > /root/workdayAlarmClock/start.sh
#!/bin/sh
cd /root/workdayAlarmClock
./workdayAlarmClock-linux-arm </dev/null >/dev/null 2>&1 &
SPARKLE

chmod +x /root/workdayAlarmClock/start.sh

# 加到开机启动
sed -i '/^exit 0/i /root/workdayAlarmClock/start.sh' /etc/rc.local

# 直接启动
/root/workdayAlarmClock/start.sh
```

让音量键可以调音量，因为太反人类了右边做成了音量加，暂停再按可以切歌
```
cat << 'SPARKLE' > /root/workdayAlarmClock/volKey.sh
#!/bin/sh
while true; do
    HEX=$(dd if=/dev/input/event1 bs=16 count=1 2>/dev/null | hexdump -v -e '16/1 "%02x "')
    case "$HEX" in
        *"01 00 72 00 01 00 00 00"*)
            wget -qO- 127.0.0.1:8080/volpn >/dev/null 2>&1 || amixer set Master 5%+ >/dev/null 2>&1
            ;;
        *"01 00 73 00 01 00 00 00"*)
            wget -qO- 127.0.0.1:8080/volmp >/dev/null 2>&1 || amixer set Master 5%- >/dev/null 2>&1
            ;;
    esac
done
SPARKLE

chmod +x /root/workdayAlarmClock/volKey.sh
sed -i '/^exit 0/i /root/workdayAlarmClock/volKey.sh &' /etc/rc.local
```

顶部按键实现1key
```
cat << 'SPARKLE' > /root/workdayAlarmClock/pwrKey.sh
#!/bin/sh
while true; do
    HEX=$(dd if=/dev/input/event0 bs=16 count=1 2>/dev/null | hexdump -v -e '16/1 "%02x "')
    case "$HEX" in
        *"01 00 74 00 01 00 00 00"*)
            wget -qO- 127.0.0.1:8080/play >/dev/null 2>&1 
            ;;
    esac
done
SPARKLE

chmod +x /root/workdayAlarmClock/pwrKey.sh
sed -i '/^exit 0/i /root/workdayAlarmClock/volKey.sh &' /etc/rc.local
```

屏幕显示时间  
<details>
<summary>纯shell暴力实现, 有点长, 点击展开</summary>

```
cat << 'SPARKLE' > /root/workdayAlarmClock/timeDisplay.sh
#!/bin/sh

FB=/dev/fb0

LC_ALL=C
export LC_ALL

draw_time() {
    TIME_TEXT=$1

    awk -v value="$TIME_TEXT" '
    BEGIN {
        mask["0"] = "abcdef"
        mask["1"] = "bc"
        mask["2"] = "abdeg"
        mask["3"] = "abcdg"
        mask["4"] = "bcfg"
        mask["5"] = "acdfg"
        mask["6"] = "acdefg"
        mask["7"] = "abc"
        mask["8"] = "abcdefg"
        mask["9"] = "abcdfg"

        # 128x320 framebuffer包含两个128x160页面
        for (py = 0; py < 160; py++) {
            row = ""
            page_y = py % 160

            for (px = 0; px < 128; px++) {
                on = 0

                # 每行只使用前120个像素
                if (px < 120) {
                    # 物理120x160旋转为视觉160x120
                    x = 159 - page_y
                    y = px
                    on = clock_pixel(x, y, value)
                }

                if (on)
                    row = row "\\377\\377\\377"
                else
                    row = row "\\000\\000\\000"
            }

            print row
        }
    }

    function clock_pixel(x, y, text, n, dx, dy, digit) {
        # 冒号的两个方块点
        if (x >= 77 && x < 84) {
            if ((y >= 40 && y < 47) ||
                (y >= 73 && y < 80))
                return 1
        }

        # 四个数字
        if (x >= 8 && x < 35) {
            n = 0
            dx = x - 8
        } else if (x >= 39 && x < 66) {
            n = 1
            dx = x - 39
        } else if (x >= 94 && x < 121) {
            n = 2
            dx = x - 94
        } else if (x >= 125 && x < 152) {
            n = 3
            dx = x - 125
        } else {
            return 0
        }

        dy = y - 18

        if (dy < 0 || dy >= 84)
            return 0

        digit = substr(text, n + 1, 1)
        return digit_pixel(dx, dy, mask[digit])
    }

    function digit_pixel(x, y, segments) {
        width = 27
        height = 84
        thick = 5
        middle = 39

        if (index(segments, "a") &&
            y < thick &&
            x >= thick && x < width - thick)
            return 1

        if (index(segments, "b") &&
            x >= width - thick &&
            y >= thick && y < middle)
            return 1

        if (index(segments, "c") &&
            x >= width - thick &&
            y >= middle + thick && y < height - thick)
            return 1

        if (index(segments, "d") &&
            y >= height - thick &&
            x >= thick && x < width - thick)
            return 1

        if (index(segments, "e") &&
            x < thick &&
            y >= middle + thick && y < height - thick)
            return 1

        if (index(segments, "f") &&
            x < thick &&
            y >= thick && y < middle)
            return 1

        if (index(segments, "g") &&
            y >= middle && y < middle + thick &&
            x >= thick && x < width - thick)
            return 1

        return 0
    }
    ' |
    while IFS= read -r ROW; do
        printf '%b' "$ROW"
    done > "$FB"
}

while true; do
    CURRENT_TIME=$(date +%I%M)
    draw_time "$CURRENT_TIME"

    NOW=$(date +%s)
    sleep $((60 - NOW % 60))
done
SPARKLE

chmod +x /root/workdayAlarmClock/timeDisplay.sh
sed -i '/^exit 0/i nice -n 19 /root/workdayAlarmClock/timeDisplay.sh &' /etc/rc.local
/root/workdayAlarmClock/timeDisplay.sh &
```
</details>


### 任你说DSVD(移动定制小度小屏音箱)
支持LVGL，具体安装方法请看[workdayAlarmClock-lvgl](https://github.com/zanjie1999/workdayAlarmClock-lvgl)  

他没有aplay和amixer，于是我改了下加了直接用cgo调用alsa的功能，编译环境非常复杂，编译了11次，弄了一晚上终于成功了
联网
```
cat << SPARKLE > /etc/wifi/wpa_supplicant.conf
ctrl_interface=/var/run/wpa_supplicant
update_config=1
country=GB

network={
ssid="名称"
psk="密码"
key_mgmt=WPA-PSK
}
SPARKLE
sync
reboot

```
等他重启完wifi就连上了  

补全alsa (之前是直接带alsa支持编译,发现更新太麻烦了,那不如给他补全了)
```
wget -O /usr/bin/aplay https://github.com/zanjie1999/workdayAlarmClockGo/releases/download/29.3/aplay
chmod +x /usr/bin/aplay
```

下载安装
```
mkdir /usr/data/workdayAlarmClock
wget -O /usr/data/workdayAlarmClock/workdayAlarmClock-linux-mipsle https://github.com/zanjie1999/workdayAlarmClockGo/releases/latest/download/workdayAlarmClock-linux-mipsle
chmod +x /usr/data/workdayAlarmClock/workdayAlarmClock-linux-mipsle
```

顶部按键实现1key
```
cat << 'SPARKLE' > /usr/data/workdayAlarmClock/playKey.sh
#!/bin/sh
while true; do
    HEX=$(dd if=/dev/input/event0 bs=16 count=1 2>/dev/null | hexdump -v -e '16/1 "%02x "')
    case "$HEX" in
        *"01 00 67 00 01 00 00 00"*)
            wget -qO- 127.0.0.1:8080/play >/dev/null 2>&1 
            ;;
        *"01 00 a9 00 01 00 00 00"*)
            wget -qO- 127.0.0.1:8080/1key >/dev/null 2>&1 
            ;;
        *"01 00 73 00 01 00 00 00"*)
            wget -qO- 127.0.0.1:8080/volpn >/dev/null 2>&1 
            ;;
        *"01 00 72 00 01 00 00 00"*)
            wget -qO- 127.0.0.1:8080/volmp >/dev/null 2>&1 
            ;;
    esac
done
SPARKLE

chmod +x /usr/data/workdayAlarmClock/playKey.sh
```

加到开机启动  
其中 `echo 10 > /sys/class/backlight/pwm-backlight.0/brightness` 是调亮度的, 最大255   
```
printf '%s\n' \
'#!/bin/sh' \
'case "$1" in' \
'  start)' \
'    cd /usr/data/workdayAlarmClock || exit 1' \
'    /usr/data/workdayAlarmClock/playKey.sh &' \
'    echo 10 > /sys/class/backlight/pwm-backlight.0/brightness' \
'    start-stop-daemon --start --background --exec /usr/data/workdayAlarmClock/workdayAlarmClock-linux-mipsle' \
'    ;;' \
'  stop)' \
'    start-stop-daemon --stop --exec /usr/data/workdayAlarmClock/workdayAlarmClock-linux-mipsle' \
'    ;;' \
'esac' \
'exit 0' \
> /etc/init.d/S99workdayAlarmClock

chmod +x /etc/init.d/S99workdayAlarmClock
```

另外顺便提一下，更换 `/etc/alarm_res/res1/background1.png` 可以更换壁纸，因为是TN屏，建议使用亮色图片

### 有道听力宝和词典笔
在E6Pro和A7Pro上测试通过
首先adb有密码,需要用winhex打开rootfs,找到 `VERIFIED=`，从V开始的位置改成 `65 78 69 74 0A` 剩下的右键编辑填充用 `20` 填充了,然后刷回去  
设置 关于 法律监管 里面的字点个十几次能开adb  
没法开机启动,因为rootfs是只读的  
下载一个最新的 `workdayAlarmClock-linux-arm` 放到u盘的`MTP\Favorite\workdayAlarmClock` 没有目录就新建  
再到 https://github.com/zanjie1999/workdayAlarmClockGo/releases/tag/38.4 下载aplay和amixer一起放进去  
```
cat << SPARKLE > /userdisk/Favorite/workdayAlarmClock/start.sh
#!/bin/sh
/etc/init.d/S99input-event-daemon stop
cd /userdisk/Favorite/workdayAlarmClock
./workdayAlarmClock-linux-arm </dev/null >/dev/null 2>&1 &
SPARKLE
chmod +x /userdisk/Favorite/workdayAlarmClock/*
```
其中S99input-event-daemon是控制屏幕超时和自动关机的  
然后你每次就可以直接运行
```
/userdisk/Favorite/workdayAlarmClock/start.sh
```
如果你想当显示器,在词典笔上还需要关掉他的miniapp,释放drm显示通道  
```
ps|grep -E 'runDictPen|miniapp'|awk '{system("kill -9 "$1)}'
```
启动完了线可以拔掉,屏幕喇叭都不错,用来给电脑当显示器和音箱实在是太妙了  
实现开机启动,可以写到文件`/userdisk/skip_re/skip_login.sh`
```
mkdir -p /userdisk/skip_re
cat << SPARKLE > /userdisk/skip_re/skip_login.sh
#!/bin/sh
printf 'usb_mtp_en\nusb_adb_en\n' > /tmp/.usb_config
/usr/bin/S98usbdevice restart
sleep 15
/userdisk/Favorite/workdayAlarmClock/start.sh
SPARKLE
chmod +x /userdisk/skip_re/skip_login.sh
```


## Home Assistant 接入
把下面这段贴进 `configuration.yaml`，把 `192.168.1.23` 换成设备的实际地址，然后重启 HA。

```yaml
rest:
  - resource: http://192.168.1.23:8080/status
    scan_interval: 15
    sensor:
      - name: wac_status
        value_template: "{% if value_json.isAlarm %}闹钟{% elif value_json.isStop %}停止{% elif value_json.isPaused %}暂停{% else %}播放{% endif %}"
        json_attributes:
          - isStop
          - isPaused
          - isAlarm
          - isWorkDay
          - nowPlaying
          - batLevel
          - volume
          - version

template:
  - sensor:
      - name: wac_battery
        unit_of_measurement: "%"
        device_class: battery
        state_class: measurement
        state: "{{ state_attr('sensor.wac_status','batLevel') | int(0) }}"
      - name: wac_volume
        unit_of_measurement: "%"
        icon: mdi:volume-high
        state: "{{ state_attr('sensor.wac_status','volume') | int(0) }}"
      - name: wac_now_playing
        state: "{{ state_attr('sensor.wac_status','nowPlaying') or '未播放' }}"
  - binary_sensor:
      - name: wac_alarm_ringing
        state: "{{ state_attr('sensor.wac_status','isAlarm') | bool(false) }}"
      - name: wac_playing
        state: "{{ not (state_attr('sensor.wac_status','isStop') | bool(true)) and not (state_attr('sensor.wac_status','isPaused') | bool(false)) }}"
      - name: wac_workday
        icon: mdi:briefcase
        state: "{{ state_attr('sensor.wac_status','isWorkDay') | bool(false) }}"

rest_command:
  wac_ai:         { url: "http://192.168.1.23:8080/ai" }
  wac_aistop:     { url: "http://192.168.1.23:8080/aistop" }
  wac_1key:       { url: "http://192.168.1.23:8080/1key" }
  wac_play:       { url: "http://192.168.1.23:8080/play" }
  wac_stop:       { url: "http://192.168.1.23:8080/stop" }
  wac_pause:      { url: "http://192.168.1.23:8080/pause" }
  wac_resume:     { url: "http://192.168.1.23:8080/resume" }
  wac_next:       { url: "http://192.168.1.23:8080/next" }
  wac_prev:       { url: "http://192.168.1.23:8080/prev" }
  wac_volume:     { url: "http://192.168.1.23:8080/vol?vol={{ vol }}" }
  wac_test_alarm: { url: "http://192.168.1.23:8080/testAlarm" }
  wac_playlist:   { url: "http://192.168.1.23:8080/playlist?id={{ id }}" }
  wac_playmusic:  { url: "http://192.168.1.23:8080/playmusic?id={{ id }}" }
  wac_playurl:    { url: "http://192.168.1.23:8080/play?url={{ url }}" }
  wac_search:     { url: "http://192.168.1.23:8080/search?q={{ q }}" }
  wac_like:       { url: "http://192.168.1.23:8080/like" }
```

`wac_volume` 用法是在自动化或脚本里调 `rest_command.wac_volume`，`data` 传 `vol: 40`。  

### /status 字段

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `isStop` / `isPaused` / `isAlarm` | bool | 已停止 / 已暂停 / 闹钟正在响 |
| `isWorkDay` | bool | 今天需要工作吗 |
| `nowPlaying` / `nowId` | string | 正在播放的歌曲名 / 歌曲id |
| `volume` | int | 当前音量 0-100 |
| `batLevel` | string | 电量百分比字符串，没有电池的设备是空 |
| `skipAlarm` | int | 将会跳过几次闹钟 |
| `nowUrl` / `prevUrl` | string | 当前 / 上一首的播放地址 |
| `startUnix` / `stopUnix` | int | 开始播放的时间戳 / 定时停止的时间戳 |
| `version` / `isApp` | string / bool | 版本号 / 是否跑在 Android 壳里 |


### 协议 咩License
使用此项目视为您已阅读并同意遵守 [此LICENSE](https://github.com/zanjie1999/LICENSE)   
Using this project is deemed to indicate that you have read and agreed to abide by [this LICENSE](https://github.com/zanjie1999/LICENSE)   
