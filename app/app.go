/*
 * App通信管道
 * zyyme 20250913
 * v1.0
 */

package app

import (
	"encoding/json"
	"fmt"
	"log"
	"net"
	urlpkg "net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"workdayAlarmClock/conf"

	"golang.org/x/net/ipv4"
)

// 开播指令留的提前量，让设备能提前在暂停态调度到点开播（LOAD 等 2 秒后再发 1 秒后的时间，总等待仍是 3 秒）
const syncStartLead = time.Second * 2

var broadcastAddr *net.UDPAddr
var WolBroadcastAddr *net.UDPAddr

// 初始化广播地址，复用一下给wol
func Init() {
	var err error
	broadcastIp, err := getBroadcastAddress()
	if err != nil {
		log.Println("警告: 无法获取广播地址，使用有限广播地址:", err)
		broadcastAddr = &net.UDPAddr{
			IP:   net.IPv4(255, 255, 255, 255),
			Port: 25525,
		}
		WolBroadcastAddr = &net.UDPAddr{
			IP:   net.IPv4(255, 255, 255, 255),
			Port: 9,
		}
	} else {
		broadcastAddr = &net.UDPAddr{
			IP:   broadcastIp,
			Port: 25525,
		}
		WolBroadcastAddr = &net.UDPAddr{
			IP:   broadcastIp,
			Port: 9,
		}
	}
}

// 发送给app
func Send(s string) {
	if conf.Cfg.BroadcastMode {
		// 依然会通过管道发送一次，保证能收到，1秒内的重复内容会被忽略
		fmt.Println(s)
		SendBroadcast(s)
	} else {
		fmt.Println(s)
	}
}

func SendLocal(s string) {
	if conf.IsApp || conf.IsLvgl {
		fmt.Println(s)
	}
}

// SendEQ 把均衡器配置发给 app（Android 端收到 EQ 行后实时更新）
func SendEQ(eq conf.EQSettings) {
	if !conf.IsApp {
		return
	}
	if b, err := json.Marshal(eq); err == nil {
		SendLocal("EQ " + string(b))
	}
}

// 播放url
func PlayUrl(url string) {
	if conf.Cfg.BroadcastMode {
		// 缓存文件改走主控的 /music/，本机和从机都用同一个 http 地址：
		// 同一串走本机管道和广播，Android 那边靠 cmdLastMsg 才能把本机收到的广播去重
		if u := cacheHTTPURL(url); u != "" {
			url = u
		}
		Send("LOAD " + url)
		time.Sleep(time.Second * 2)
		// 带绝对时间的开播指令：T 时刻 0 偏移的设备应位于曲目 0ms，
		// 各设备按 现在时间 - T + 自己的偏移 算该从哪播（晚了/没准备好就追进度）
		Send("PLAYAT " + strconv.FormatInt(time.Now().Add(syncStartLead).UnixMilli(), 10))
	} else {
		Send("PLAY " + url)
	}
}

// cacheHTTPURL 本地缓存文件转成主控的 http 地址（/music 挂在 SavePath 根目录），不是缓存目录里的文件返回空
func cacheHTTPURL(url string) string {
	if conf.Cfg.SavePath == "" {
		return ""
	}
	if strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") {
		return ""
	}
	if st, err := os.Stat(url); err != nil || st.IsDir() {
		return ""
	}
	rel, err := filepath.Rel(filepath.Clean(conf.Cfg.SavePath), filepath.Clean(url))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return ""
	}
	ip, err := GetLocalIP()
	if err != nil {
		return ""
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for i, p := range parts {
		parts[i] = urlpkg.PathEscape(p)
	}
	return "http://" + ip + conf.Port + "/music/" + strings.Join(parts, "/")
}

// 发送广播
func SendBroadcast(s string) {
	if broadcastAddr == nil {
		Init()
	}

	// 设置UDP连接
	conn, err := net.DialUDP("udp4", nil, broadcastAddr)
	if err != nil {
		log.Println("无法创建UDP连接:", err)
	}
	defer conn.Close()

	// 允许广播
	pconn := ipv4.NewPacketConn(conn)
	pconn.SetTTL(1) // 限制在局域网内

	// 发送消息 发两次成功率更高
	_, _ = conn.Write([]byte(s))
	_, err = conn.Write([]byte(s))
	if err != nil {
		log.Println("发送失败:", err)
	}

	log.Println("广播", s, "到", broadcastAddr.String())
}

// 获取本地ip
func GetLocalIP() (string, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return "设备ip", err
	}

	for _, iface := range interfaces {
		// 检查接口状态：是否启动且非回环
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}

		// 获取接口上的地址列表
		addrs, err := iface.Addrs()
		if err != nil {
			log.Printf("Error getting addresses for interface %s: %v\n", iface.Name, err)
			continue
		}

		for _, addr := range addrs {
			var ip net.IP
			// 类型断言，处理 *net.IPNet 和 *net.IPAddr
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			default:
				continue
			}

			// 跳过回环地址和IPv6地址
			if ip.IsLoopback() || ip.To4() == nil {
				continue
			}
			// 跳过链路本地地址
			if ip.IsLinkLocalUnicast() {
				continue
			}

			return ip.String(), nil
		}
	}
	return "设备ip", fmt.Errorf("no suitable IPv4 address found")
}

// 获取广播地址
func getBroadcastAddress() (net.IP, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}

	for _, iface := range interfaces {
		// 只处理启用且非回环的接口
		if iface.Flags&net.FlagUp != 0 && iface.Flags&net.FlagLoopback == 0 {
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}

			for _, addr := range addrs {
				// 检查是否为IP网络地址
				if ipnet, ok := addr.(*net.IPNet); ok {
					// 检查是否为IPv4地址
					if ipnet.IP.To4() != nil {
						// 计算广播地址
						ip := ipnet.IP.To4()
						mask := ipnet.Mask
						broadcast := make(net.IP, len(ip))
						for i := range ip {
							broadcast[i] = ip[i] | ^mask[i]
						}
						return broadcast, nil
					}
				}
			}
		}
	}

	return nil, fmt.Errorf("未找到合适的网络接口")
}
