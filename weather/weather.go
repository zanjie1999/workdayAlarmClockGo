/*
 * 天气
 * zyyme 20231120
 * v1.0
 */

package weather

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"strconv"
	"strings"
	"workdayAlarmClock/app"
	"workdayAlarmClock/conf"

	"github.com/zanjie1999/httpme"
)

// 没查到
var errNoResult = errors.New("没有结果")

// GetCityCode 用市/区名查询天气代码
func GetCityCode(q string) (string, string, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return "", "", errNoResult
	}
	code, ref, err := searchCityCode(q)
	if err == nil {
		return code, ref, nil
	}
	if err != errNoResult {
		return "", "", err
	}
	if s := strings.Trim(q, "区县市"); s != q && s != "" {
		if code, ref, err = searchCityCode(s); err == nil {
			return code, ref, nil
		}
	}
	return "", "", errNoResult
}

// searchCityCode 查天气网的城市搜索接口
func searchCityCode(q string) (string, string, error) {
	resp, err := httpme.Get("https://toy1.weather.com.cn/search", httpme.Params{"cityname": q}, httpme.Header{"Referer": "http://www.weather.com.cn/"})
	if err != nil {
		log.Println("GetCityCode 请求出错", err)
		return "", "", err
	}
	t := resp.Text()
	log.Println("GetCityCode:", t)
	j, err := parseCitySearch(t)
	if err != nil {
		log.Println("GetCityCode 解析出错", err)
		return "", "", err
	}
	// 结果里混着街道/乡镇（12位）和景点（带字母），这些代码查不到天气，
	// 所以取第一个9位的城市代码
	for _, item := range j {
		ref := item["ref"]
		code := strings.Split(ref, "~")[0]
		if isCityCode(code) {
			return code, ref, nil
		}
	}
	return "", "", errNoResult
}

// parseCitySearch 取出返回里的城市列表。
// 正常返回是 ([{...}])，没结果或接口抽风时只有一个 () 或 ([])，
// 以前按位置切 [1:len-1] 会切出空串，报 unexpected end of JSON input
func parseCitySearch(t string) ([]map[string]string, error) {
	start, end := strings.Index(t, "["), strings.LastIndex(t, "]")
	if start == -1 || end <= start {
		return nil, errNoResult
	}
	var j []map[string]string
	if err := json.Unmarshal([]byte(t[start:end+1]), &j); err != nil {
		return nil, err
	}
	return j, nil
}

// isCityCode 城市代码是9位数字；街道/乡镇12位、景点带字母，天气页都查不到
func isCityCode(code string) bool {
	if len(code) != 9 {
		return false
	}
	for _, c := range code {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func GetWeatherApi(code string) (map[string]string, map[string]string, string, string, error) {
	if code != "" {
		resp, err := httpme.Get("http://d1.weather.com.cn/weather_index/"+code+".html", httpme.Header{
			"Referer":    "http://www.weather.com.cn/html/weather/" + code + ".html",
			"User-Agent": "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1",
		})
		if err != nil {
			log.Println("GetWeather 请求出错", err)
			return nil, nil, "", "", err
		}
		if resp.R.Request.URL.Path == "/other/weather_error_404.html" {
			return nil, nil, "", "", errors.New("code错误")
		}

		// 如果code不对会炸无法判断
		str := resp.Text()

		// 今天天气
		// indexStart := strings.Index(str, "weatherinfo\":")
		// indexEnd := strings.Index(str, "};var alarmDZ")
		// jsonCityDZ := str[indexStart+13 : indexEnd]
		// fmt.Println("GetWeather weatherinfo", jsonCityDZ)

		// 20260819当天天气文字描述没了(比如晴转多云)
		// indexStart := strings.Index(str, "\"weather\":\"")
		// indexEnd := strings.Index(str, "\",\"wd\"")
		// weather := str[indexStart+11 : indexEnd]

		// 预警
		indexStart := strings.Index(str, "\"w9\":\"")
		indexEnd := strings.Index(str, "\",\"w10\"")
		alarm := ""
		if indexStart != -1 && indexEnd != -1 {
			alarm = str[indexStart+6 : indexEnd]
		}
		log.Println("GetWeather alarm", alarm)

		// 名字 当前气温 天气 日期
		indexStart = strings.Index(str, "dataSK =")
		indexEnd = strings.Index(str, ";var dataZS")
		if indexStart == -1 || indexEnd == -1 || indexEnd <= indexStart {
			return nil, nil, "", "", errors.New("天气数据解析失败")
		}
		jsonDataSK := str[indexStart+8 : indexEnd]
		log.Println("GetWeather sk", jsonDataSK)

		// 5天预报只取今天
		indexStart = strings.Index(str, "\"f\":[")
		// jsonFC := str[indexStart+4 : len(str)-1]
		indexEnd = strings.Index(str, ",{\"fa")
		if indexStart == -1 || indexEnd == -1 || indexEnd <= indexStart {
			return nil, nil, "", "", errors.New("天气数据解析失败")
		}
		jsonFC := str[indexStart+5 : indexEnd]
		log.Println("GetWeather fc", jsonFC)

		// 图标转文字
		weatherMap := map[string]string{
			"00": "晴",
			"01": "多云",
			"02": "阴",
			"03": "阵雨",
			"04": "雷阵雨",
			"05": "雷阵雨伴有冰雹",
			"06": "雨夹雪",
			"07": "小雨",
			"08": "中雨",
			"09": "大雨",
			"10": "暴雨",
			"11": "大暴雨",
			"12": "特大暴雨",
			"13": "阵雪",
			"14": "小雪",
			"15": "中雪",
			"16": "大雪",
			"17": "暴雪",
			"18": "雾",
			"19": "冻雨",
			"20": "沙尘暴",
			"21": "小到中雨",
			"22": "中到大雨",
			"23": "大到暴雨",
			"24": "暴雨到大暴雨",
			"25": "大暴雨到特大暴雨",
			"26": "小到中雪",
			"27": "中到大雪",
			"28": "大到暴雪",
			"29": "浮尘",
			"30": "扬沙",
			"31": "强沙尘暴",
			"32": "霾",
		}
		if len(jsonFC) < 19 {
			return nil, nil, "", "", errors.New("天气数据解析失败")
		}
		fa := jsonFC[7:9]
		fb := jsonFC[17:19]
		var weather string
		if fa == fb {
			weather = weatherMap[fa]
		} else {
			weather = weatherMap[fa] + "转" + weatherMap[fb]
		}
		log.Println("GetWeather weather", weather)

		var sk, fc map[string]string
		err = json.Unmarshal([]byte(jsonFC), &fc)
		if err != nil {
			return sk, fc, weather, alarm, err
		}
		err = json.Unmarshal([]byte(jsonDataSK), &sk)
		if err != nil {
			return sk, fc, weather, alarm, err
		}
		return sk, fc, weather, alarm, nil
	}
	return nil, nil, "", "", errors.New("没有code查什么？")
}

func GetWeather(code string) string {
	if code == "" {
		code = conf.Cfg.WeatherCityCode
	}
	if code != "" {
		sk, fc, weather, alarm, err := GetWeatherApi(code)
		if err == nil {
			// 更新cfg中的天气
			if sk["date"] != conf.Cfg.Today {
				// 过了一天
				conf.Cfg.Lastday = conf.Cfg.Today
				conf.Cfg.LastdayFc = conf.Cfg.TodayFc
				conf.Cfg.LastdayFd = conf.Cfg.TodayFd
				conf.Cfg.Today = sk["date"]
				conf.Cfg.TodayFc, _ = strconv.Atoi(fc["fc"])
				conf.Cfg.TodayFd, _ = strconv.Atoi(fc["fd"])
				conf.Save()
			} else {
				// 更新计算缓存但不保存
				conf.Cfg.TodayFc, _ = strconv.Atoi(fc["fc"])
				conf.Cfg.TodayFd, _ = strconv.Atoi(fc["fd"])
			}

			msg := "今天是" + sk["date"] + "，" + sk["cityname"] + weather + "，" + fc["fc"] + "到" + fc["fd"] + "度，"
			if conf.Cfg.TodayFc > conf.Cfg.LastdayFc {
				msg += fmt.Sprintf("最高比昨天高%d度，", conf.Cfg.TodayFc-conf.Cfg.LastdayFc)
			} else if conf.Cfg.TodayFc < conf.Cfg.LastdayFc {
				msg += fmt.Sprintf("最高比昨天低%d度，", conf.Cfg.LastdayFc-conf.Cfg.TodayFc)
			}
			if conf.Cfg.TodayFd > conf.Cfg.LastdayFd {
				msg += fmt.Sprintf("最低比昨天高%d度，", conf.Cfg.TodayFd-conf.Cfg.LastdayFd)
			} else if conf.Cfg.TodayFd < conf.Cfg.LastdayFd {
				msg += fmt.Sprintf("最低比昨天低%d度，", conf.Cfg.LastdayFd-conf.Cfg.TodayFd)
			}

			feels := feelsLike(sk)
			msg += "现在" + sk["weather"] + "，" + sk["temp"] + "度，体感" + feels + "度。" + alarm
			// 给android返回当前天气
			app.SendLocal("WEATHER " + sk["weather"] + sk["temp"] + "℃(" + feels + "℃)")
			// xx区发布雷雨大风红色预警信号 之类的信息
			app.SendLocal("WEATHERAL " + shortAlarm(alarm))
			return msg
		} else {
			// 错误已经输出过一次了
			return ""
		}
	}
	return ""
}

// 体感温度
// 用 Steadman 表观温度（气温+湿度+风速）
func feelsLike(sk map[string]string) string {
	t, ok := leadingNumber(sk["temp"])
	rh, hasRh := leadingNumber(sk["sd"])
	if !ok || !hasRh {
		return "诶嘿"
	}
	// 解析不了（比如“微风”）就当没风
	wind, _ := leadingNumber(sk["wse"])
	// e 是水汽压（hPa），风速换算成 m/s
	e := rh / 100 * 6.105 * math.Exp(17.27*t/(237.7+t))
	feels := t + 0.33*e - 0.70*(wind/3.6) - 4.00
	s := fmt.Sprintf("%.1f", feels)
	if s == "-0.0" {
		return "0"
	}
	return strings.TrimSuffix(s, ".0")
}

// leadingNumber 取字符串开头的数字，比如 "69%"、"10km/h"、"-3.6"
func leadingNumber(s string) (float64, bool) {
	i := 0
	if i < len(s) && (s[i] == '-' || s[i] == '+') {
		i++
	}
	for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.') {
		i++
	}
	f, err := strconv.ParseFloat(s[:i], 64)
	return f, err == nil
}

// 气象预警类型（中国气象局预警信号 + 国家预警发布中心常见类型），用来切掉标题里的区域名
var alarmTypeKeywords = []string{
	"雷雨大风", "森林火险", "道路结冰", "中小河流洪水", "地质灾害", "城市内涝", "电线积冰",
	"台风", "暴雨", "暴雪", "寒潮", "大风", "沙尘暴", "高温", "干旱", "雷电", "冰雹",
	"霜冻", "大雾", "霾", "寒冷", "灰霾", "低温", "冰冻", "山洪", "强降温",
}

func shortAlarm(s string) string {
	// 【咩咩区雷雨大风黄色预警信号】受北方向移近的雷雨云团影响，预计未来2-3小时我区有雷雨，并伴有6到8级阵风和短时强降水，咩咩区气象台于1月30日23时15分发布雷雨大风黄色预警信号，请注意防御局地雷击、短时大风、短时强降水及其导致的次生灾害。（预警信息来源：国家预警信息发布中心）
	// 【咩咩区森林火险黄色预警信号升级为橙色】近期天气干燥，森林火险气象等级高，森林火灾易发生，咩咩区气象台于1月2日12时34分将森林火险黄色预警信号升级为森林火险橙色预警信号，请注意森林防火和用火用电安全。（预警信息来源：国家预警信息发布中心）
	// 【咩咩区寒冷黄色预警信号】预计，19日受较强冷空气影响，我区日平均气温将下降至12℃以下，咩咩区气象台于12月18日17时01分发布寒冷黄色预警信号，请注意防寒保暖。（预警信息来源：国家预警信息发布中心）
	if s == "" {
		return ""
	}
	// 标题
	a, b := strings.Index(s, "【"), strings.Index(s, "】")
	if a == -1 || b == -1 || b < a+len("【") {
		return s
	}
	// 区域名（xx区/xx市/xx县/xx旗/xx盟…）后面紧跟预警类型，从预警类型开始截
	inner := s[a+len("【") : b]
	best := -1
	for _, kw := range alarmTypeKeywords {
		if i := strings.Index(inner, kw); i > 0 && (best == -1 || i < best) {
			best = i
		}
	}
	if best > 0 {
		inner = inner[best:]
	}
	title := "【" + inner + "】"

	// 标题之后的内容，兼容有没有“预计”、正文里带不带日期等写法
	rest := s[b+len("】"):]

	// 发布单位：定位到“气象台（于）”
	stationIdx := strings.Index(rest, "气象台于")
	if stationIdx == -1 {
		stationIdx = strings.Index(rest, "气象台")
	}

	// 描述：标题之后到发布单位之前；有“预计”时从“预计”开始，去掉前面的铺垫
	const cutset = "，,。；;、 \t\r\n"
	descEnd := len(rest)
	if stationIdx != -1 {
		// “气象台”前面还有区域名，再往前才是分隔标点
		descEnd = stationIdx
		if i := strings.LastIndexAny(rest[:stationIdx], cutset); i != -1 {
			descEnd = i
		}
	}
	desc := strings.Trim(rest[:descEnd], cutset)
	if p := strings.Index(desc, "预计"); p > 0 {
		desc = desc[p:]
	}

	return title + desc
}
