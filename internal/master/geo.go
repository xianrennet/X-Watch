// Package master IP 归属地查询：优先查本地 ip2region 库（见 geo_local.go），未启用或未收录时
// 再代理线上第三方 IP 库（太平洋电脑网 / 淘宝 / ip-api）。支持域名解析，带内存缓存，
// 避免浏览器跨域限制与第三方接口限流。
package master

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
)

const geoTTL = 12 * time.Hour // 同一 IP 归属地缓存时长

type geoEntry struct {
	text string
	at   time.Time
}

var (
	geoMu    sync.Mutex
	geoCache = map[string]geoEntry{}
	geoHTTP  = &http.Client{Timeout: 6 * time.Second}
)

// handleGeo 批量查询 IP 归属地：GET /api/v1/geo?ips=1.1.1.1,2.2.2.2
// 返回 {"1.1.1.1":"中国 陕西省 西安市"}；查询失败返回空串。
// 严格只用本地 ip2region 库（全离线），未命中返回空串，不访问任何线上接口。
func (s *Server) handleGeo(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimSpace(r.URL.Query().Get("ips"))
	if raw == "" {
		writeJSON(w, 200, map[string]string{})
		return
	}
	// 不限制 IP 数量：任务/节点再多也全部查询，前端已分批请求避免 URL 过长。
	ips := make([]string, 0, 16)
	seen := map[string]bool{}
	for _, ip := range strings.Split(raw, ",") {
		ip = strings.TrimSpace(ip)
		if ip == "" || seen[ip] {
			continue
		}
		seen[ip] = true
		ips = append(ips, ip)
	}

	out := make(map[string]string, len(ips))
	var todo []string
	geoMu.Lock()
	for _, ip := range ips {
		if e, okc := geoCache[ip]; okc && time.Since(e.at) < geoTTL {
			out[ip] = e.text
			continue
		}
		todo = append(todo, ip)
	}
	geoMu.Unlock()

	// 并发查询（最多 8 路），单个失败不影响整体
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, ip := range todo {
		wg.Add(1)
		go func(ip string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			text := queryGeo(resolveGeoIP(ip))
			mu.Lock()
			out[ip] = text
			mu.Unlock()
			if text != "" && text != "未知" {
				geoMu.Lock()
				geoCache[ip] = geoEntry{text: text, at: time.Now()}
				geoMu.Unlock()
			}
		}(ip)
	}
	wg.Wait()
	writeJSON(w, 200, out)
}

// queryGeo 归属地查询总入口：严格只用本地 ip2region 库（全离线），不再回退线上接口。
// 未启用本地库或未命中时返回空串——调用方（大屏落点/界面归属地）据此显示「未知」，
// 保证项目内所有 IP 归属地查询来源一致、内网离线环境可用。线上接口保留仅作历史兼容，
// 不再进入任何查询链路。
func queryGeo(ip string) string {
	if t := queryGeoLocal(ip); t != "" {
		recordGeoHit()
		return t
	}
	recordGeoFallback()
	return ""
}

// queryGeoOnline 依次尝试多个线上 IP 库，返回「国家 省 市 [运营商]」文本。
// 太平洋库对国内运营商 IP（电信/联通/移动）最准确，优先使用；淘宝兜底；ip-api 处理境外。
func queryGeoOnline(ip string) string {
	if t := geoByPconline(ip); t != "" {
		return t
	}
	if t := geoByTaobao(ip); t != "" {
		return t
	}
	if t := geoByIPAPI(ip); t != "" {
		return t
	}
	return "未知"
}

// resolveGeoIP 支持域名输入：解析出 IPv4 后再查归属地；已是 IP 直接返回。
func resolveGeoIP(s string) string {
	if net.ParseIP(s) != nil {
		return s
	}
	if addrs, err := net.LookupIP(strings.TrimSpace(s)); err == nil {
		for _, a := range addrs { // 优先 IPv4
			if v4 := a.To4(); v4 != nil {
				return v4.String()
			}
		}
		if len(addrs) > 0 {
			return addrs[0].String()
		}
	}
	return s
}

func geoGet(u string, gbk bool) ([]byte, error) {
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return nil, err
	}
	// 太平洋等接口会 403 非浏览器 UA / 带Referer 的请求，统一用浏览器 UA、不带 Referer
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36")
	resp, err := geoHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, err
	}
	if gbk {
		if utf8, _, err2 := transform.Bytes(simplifiedchinese.GBK.NewDecoder(), b); err2 == nil {
			b = utf8
		}
	}
	return b, nil
}

// geoByTaobao 淘宝 IP 库（国内准确度高，UTF-8 JSON）。
func geoByTaobao(ip string) string {
	u := "https://ip.taobao.com/outGetIpInfo?accessKey=alibaba-inc&ip=" + url.QueryEscape(ip)
	b, err := geoGet(u, false)
	if err != nil {
		return ""
	}
	var r struct {
		Code int `json:"code"`
		Data struct {
			Country string `json:"country"`
			Region  string `json:"region"`
			City    string `json:"city"`
		} `json:"data"`
	}
	if json.Unmarshal(b, &r) != nil || r.Code != 0 {
		return ""
	}
	parts := make([]string, 0, 3)
	for _, p := range []string{r.Data.Country, r.Data.Region, r.Data.City} {
		p = strings.TrimSpace(p)
		if p == "" || p == "0" {
			continue
		}
		// 省名去重（country=中国, region=陕西, city=西安 时无需处理）
		if len(parts) > 0 && parts[len(parts)-1] == p {
			continue
		}
		parts = append(parts, p)
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " ")
}

// geoByPconline 太平洋电脑网 IP 库（GBK JSON，含 addr 完整地址）。
func geoByPconline(ip string) string {
	u := "https://whois.pconline.com.cn/ipJson.jsp?json=true&ip=" + url.QueryEscape(ip)
	b, err := geoGet(u, true)
	if err != nil {
		return ""
	}
	var r struct {
		Pro  string `json:"pro"`
		City string `json:"city"`
		Addr string `json:"addr"`
		Err  string `json:"err"`
	}
	if json.Unmarshal(b, &r) != nil {
		return ""
	}
	if strings.TrimSpace(r.Addr) != "" {
		return strings.TrimSpace(strings.ReplaceAll(r.Addr, "  ", " "))
	}
	parts := make([]string, 0, 3)
	for _, p := range []string{"中国", r.Pro, r.City} {
		p = strings.TrimSpace(p)
		if p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) <= 1 {
		return ""
	}
	return strings.Join(parts, " ")
}

// geoByIPAPI 备用：ip-api.com 中文结果（境外 IP 精度尚可）。
func geoByIPAPI(ip string) string {
	u := fmt.Sprintf("http://ip-api.com/json/%s?lang=zh-CN&fields=status,country,regionName,city", url.QueryEscape(ip))
	b, err := geoGet(u, false)
	if err != nil {
		return ""
	}
	var r struct {
		Status     string `json:"status"`
		Country    string `json:"country"`
		RegionName string `json:"regionName"`
		City       string `json:"city"`
	}
	if json.Unmarshal(b, &r) != nil || r.Status != "success" {
		return ""
	}
	parts := make([]string, 0, 3)
	for _, p := range []string{r.Country, r.RegionName, r.City} {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " ")
}
