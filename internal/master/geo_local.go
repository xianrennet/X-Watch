// Package master 本地 ip2region 归属地库（xdb v2/v3），IPv4 / IPv6 各一份。
// 官方新版把数据拆成 ip2region_v4.xdb 与 ip2region_v6.xdb 两个文件，需要分别指定；
// 两个库各自全量加载进内存，查询按 IP 族选库；全离线，未启用或未命中则不显示归属地。
// 绑定源码已 vendor 到 internal/thirdparty/ip2region（纯标准库，无外部模块依赖）。
package master

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"x-watch/internal/thirdparty/ip2region"
)

const (
	geoLibFileV4   = "ip2region_v4.xdb"
	geoLibFileV6   = "ip2region_v6.xdb"
	geoLibMaxBytes = 128 << 20 // 官方 v4 库约 11MB、v6 库更大，留足余量
)

// geoLibSlot 单个 IP 族库的状态。ip2region.Searcher 非线程安全，加载与查询共用 geoLocal.mu。
type geoLibSlot struct {
	searcher *ip2region.Searcher
	path     string
	size     int64
	segs     int64 // 索引段数（EndIndexPtr-StartIndexPtr)/14，用于「库已就绪」展示
	loadedAt time.Time
	ipVer    int    // 4 / 6
	dbVer    string // xdb 结构版本，如 "2.0" / "3.0"
	created  string // 库文件生成日期
}

type geoLocalState struct {
	mu        sync.Mutex
	v4        geoLibSlot
	v6        geoLibSlot
	lastErr   string // 最近一次操作失败原因（成功时清空）
	hits      int64  // 本地库命中次数
	fallbacks int64  // 本地库未命中的次数
}

var geoLocal geoLocalState

func normalizeGeoFamily(f string) string {
	switch strings.ToLower(strings.TrimSpace(f)) {
	case "v4", "ipv4", "4":
		return "v4"
	case "v6", "ipv6", "6":
		return "v6"
	case "all", "both", "*":
		return "all"
	default:
		return "auto" // 由文件头自动识别
	}
}

func geoLibFileName(family string) string {
	if family == "v6" {
		return geoLibFileV6
	}
	return geoLibFileV4
}

// clearGeoCache 换库/停用后清空服务端归属地缓存，让后续查询立刻采用新数据源。
func clearGeoCache() {
	geoMu.Lock()
	geoCache = map[string]geoEntry{}
	geoMu.Unlock()
}

func setGeoLibErr(err error) error {
	geoLocal.mu.Lock()
	geoLocal.lastErr = err.Error()
	geoLocal.mu.Unlock()
	return err
}

func closeGeoSlot(s *geoLibSlot) {
	if s.searcher != nil {
		s.searcher.Close()
	}
	*s = geoLibSlot{} // slot 内不含锁，整体赋值安全
}

func disableGeoLib(family string) {
	geoLocal.mu.Lock()
	if family == "v4" || family == "all" {
		closeGeoSlot(&geoLocal.v4)
	}
	if family == "v6" || family == "all" {
		closeGeoSlot(&geoLocal.v6)
	}
	geoLocal.lastErr = ""
	geoLocal.mu.Unlock()
	clearGeoCache()
	log.Printf("[geo] 已停用 %s 本地 ip2region 库，该族 IP 归属地不再显示", family)
}

// loadGeoLocal 加载（path 为空则停用）指定族的本地 xdb，返回实际生效的族。
// family 可为 v4 / v6 / all（停用全部）/ auto（按文件头自动识别）。
// 采用「先校验成功再替换」策略：失败不会卸掉当前正在使用的库。
func loadGeoLocal(family, path string) (string, error) {
	fam := normalizeGeoFamily(family)
	p := strings.TrimSpace(path)

	if p == "" {
		if fam == "auto" {
			fam = "all"
		}
		disableGeoLib(fam)
		return fam, nil
	}

	b, err := os.ReadFile(p)
	if err != nil {
		return fam, setGeoLibErr(fmt.Errorf("读取库文件失败：%w", err))
	}
	hdr, err := ip2region.LoadHeaderFromBuff(b)
	if err != nil {
		return fam, setGeoLibErr(fmt.Errorf("不是有效的 xdb 库：%w", err))
	}
	ver, err := ip2region.VersionFromHeader(hdr)
	if err != nil {
		return fam, setGeoLibErr(fmt.Errorf("不支持的 xdb 版本：%w", err))
	}
	detected := "v4"
	if ver.Id == ip2region.IPv6VersionNo {
		detected = "v6"
	}
	if fam != "auto" && fam != "all" && fam != detected {
		return fam, setGeoLibErr(fmt.Errorf("该文件是 IPv%s 库，请到「IPv%s 库」一栏指定（IPv4 用 %s，IPv6 用 %s）",
			map[string]string{"v4": "4", "v6": "6"}[detected],
			map[string]string{"v4": "4", "v6": "6"}[detected],
			geoLibFileV4, geoLibFileV6))
	}
	fam = detected

	// 关键结构校验：避免损坏/截断的文件在查询时越界 panic
	if hdr.EndIndexPtr == 0 || hdr.StartIndexPtr >= hdr.EndIndexPtr || uint64(hdr.EndIndexPtr) >= uint64(len(b)) {
		return fam, setGeoLibErr(fmt.Errorf("xdb 索引区越界（文件不完整或不是 ip2region 数据文件）"))
	}
	sr, err := ip2region.NewWithBuffer(ver, b)
	if err != nil {
		return fam, setGeoLibErr(fmt.Errorf("初始化查询器失败：%w", err))
	}
	// 试查一次：内容损坏的库会在 Search 内越界 panic，这里提前拦截
	probe := "1.2.4.8"
	if ver.Id == ip2region.IPv6VersionNo {
		probe = "2400:3200::1"
	}
	if !safeSearch(sr, probe) {
		sr.Close()
		return fam, setGeoLibErr(fmt.Errorf("xdb 内容校验失败（索引不可读），请确认使用官方 %s / %s 数据文件",
			geoLibFileV4, geoLibFileV6))
	}

	created := ""
	if hdr.CreatedAt > 0 {
		created = time.Unix(int64(hdr.CreatedAt), 0).Format("2006-01-02")
	}

	geoLocal.mu.Lock()
	slot := &geoLocal.v4
	if fam == "v6" {
		slot = &geoLocal.v6
	}
	if slot.searcher != nil {
		slot.searcher.Close()
	}
	slot.searcher = sr
	slot.path = p
	slot.size = int64(len(b))
	slot.segs = int64(hdr.EndIndexPtr-hdr.StartIndexPtr) / 14 // xdb 索引项固定 14 字节
	slot.loadedAt = time.Now()
	slot.ipVer = ver.Id
	slot.dbVer = fmt.Sprintf("%d.0", hdr.Version)
	slot.created = created
	geoLocal.lastErr = ""
	geoLocal.mu.Unlock()

	clearGeoCache()
	log.Printf("[geo] 已加载 IPv%s 本地库: %s (%d bytes, xdb %s)", strings.TrimPrefix(fam, "v"), p, len(b), slot.dbVer)
	return fam, nil
}

// safeSearch 包住可能越界 panic 的 Search（防御损坏的 xdb）。
func safeSearch(sr *ip2region.Searcher, ip string) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	_, err := sr.Search(ip)
	return err == nil
}

// queryGeoLocalEx 本地库查询，返回「国家 省 市 [运营商]」与实际查询的 IP 族；
// 未启用/未命中返回空串（该 IP 归属地显示为未知）。
func queryGeoLocalEx(ip string) (text, family string) {
	v, err := ip2region.VersionFromIP(ip)
	if err != nil {
		return "", ""
	}
	geoLocal.mu.Lock()
	defer geoLocal.mu.Unlock()
	var slot *geoLibSlot
	if v.Id == ip2region.IPv4VersionNo {
		slot, family = &geoLocal.v4, "4"
	} else {
		slot, family = &geoLocal.v6, "6"
	}
	if slot.searcher == nil {
		return "", family
	}
	defer func() {
		if recover() != nil { // 坏库也不拖垮服务，降级到线上
			text, family = "", ""
		}
	}()
	raw, err := slot.searcher.Search(ip)
	if err != nil {
		return "", ""
	}
	return formatGeoRegion(raw), family
}

// queryGeoLocal 供 geo.go 的查询链调用。
func queryGeoLocal(ip string) string {
	t, _ := queryGeoLocalEx(ip)
	return t
}

// formatGeoRegion 把 ip2region 的地域串整理成展示文本。
// 老版 xdb 2.0 为「国家|区域|省|市|运营商」，新版 xdb 3.0 在末尾多带两位 ISO 国家代码；
// 0 / 空 / 「未知」代表该段无数据，相邻重复（如省=市）只保留一次；保留地址视为未命中。
func formatGeoRegion(raw string) string {
	if raw == "" {
		return ""
	}
	parts := make([]string, 0, 5)
	for _, seg := range strings.Split(raw, "|") {
		seg = strings.TrimSpace(seg)
		if seg == "" || seg == "0" || seg == "未知" {
			continue
		}
		// 内网 / 保留地址：新版库返回 Reserved，不当作归属地
		if strings.EqualFold(seg, "Reserved") || strings.Contains(seg, "内网") {
			return ""
		}
		// 末尾两位 ISO 3166-1 国家代码（CN / US / JP…），展示时略去
		if isISOCountryCode(seg) {
			continue
		}
		if len(parts) > 0 && parts[len(parts)-1] == seg {
			continue
		}
		parts = append(parts, seg)
	}
	return strings.Join(parts, " ")
}

func isISOCountryCode(s string) bool {
	if len(s) != 2 {
		return false
	}
	for _, c := range strings.ToUpper(s) {
		if c < 'A' || c > 'Z' {
			return false
		}
	}
	return true
}

func geoLibSlotInfo(s *geoLibSlot, defVer int) map[string]any {
	m := map[string]any{
		"enabled":    s.searcher != nil,
		"path":       UIPath(s.path), // 界面只展示相对程序目录的相对路径
		"size":       s.size,
		"segs":       s.segs,
		"ip_version": defVer,
	}
	if s.searcher != nil {
		m["ip_version"] = s.ipVer
		m["db_version"] = s.dbVer
		m["created"] = s.created
		if !s.loadedAt.IsZero() {
			m["loaded_at"] = s.loadedAt.Format("2006-01-02 15:04:05")
		}
	}
	return m
}

// geoLibStatus 返回设置页展示用的状态：两个槽位各自独立，附带服务端已缓存的归属地条数。
func geoLibStatus() map[string]any {
	geoMu.Lock()
	cached := len(geoCache)
	geoMu.Unlock()

	geoLocal.mu.Lock()
	defer geoLocal.mu.Unlock()
	return map[string]any{
		"enabled":   geoLocal.v4.searcher != nil || geoLocal.v6.searcher != nil,
		"v4":        geoLibSlotInfo(&geoLocal.v4, 4),
		"v6":        geoLibSlotInfo(&geoLocal.v6, 6),
		"cached":    cached,
		"hits":      geoLocal.hits,
		"fallbacks": geoLocal.fallbacks,
		"error":     geoLocal.lastErr,
	}
}

// recordGeoHit / recordGeoFallback 统计本地库命中与未命中的次数，供设置页「命中 / 未命中」展示。
func recordGeoHit() {
	geoLocal.mu.Lock()
	geoLocal.hits++
	geoLocal.mu.Unlock()
}

func recordGeoFallback() {
	geoLocal.mu.Lock()
	geoLocal.fallbacks++
	geoLocal.mu.Unlock()
}

// autoDetectGeoLibs 未配置路径的族自动检测主控数据目录下的默认库文件：
// 存在即保存路径并加载（用户手动放入即用）；缺失时保持未启用，
// 由设置页提示官方下载地址。库文件不内置、不随包分发、不由程序释放。
func (s *Server) autoDetectGeoLibs() {
	if s.cfg == nil || s.store == nil {
		return
	}
	for _, fam := range []string{"v4", "v6"} {
		s.store.Lock()
		p := strings.TrimSpace(s.store.Data.Settings.IP2RegionPathV4)
		if fam == "v6" {
			p = strings.TrimSpace(s.store.Data.Settings.IP2RegionPathV6)
		}
		s.store.Unlock()
		if p != "" {
			continue
		}
		def := filepath.Join(s.cfg.ResolveDataDir(), geoLibFileName(fam))
		if st, err := os.Stat(def); err != nil || st.IsDir() {
			continue
		}
		s.saveGeoLibPath(fam, def)
		if _, err := loadGeoLocal(fam, def); err != nil {
			log.Printf("[geo] 自动加载数据目录 IPv%s 库失败（该族归属地显示未知）: %v", strings.TrimPrefix(fam, "v"), err)
		} else {
			log.Printf("[geo] 已自动启用数据目录中的 IPv%s 库: %s", strings.TrimPrefix(fam, "v"), def)
		}
	}
}

func (s *Server) saveGeoLibPath(family, p string) {
	s.store.Lock()
	switch normalizeGeoFamily(family) {
	case "v4":
		s.store.Data.Settings.IP2RegionPathV4 = p
	case "v6":
		s.store.Data.Settings.IP2RegionPathV6 = p
	case "all":
		s.store.Data.Settings.IP2RegionPathV4 = ""
		s.store.Data.Settings.IP2RegionPathV6 = ""
	}
	s.store.Data.Settings.IP2RegionPath = "" // 旧版单库字段，迁移后不再使用
	s.store.Unlock()
}

// ---------- HTTP 接口 ----------

// resolveGeoPath 把界面填写的相对库路径还原为绝对路径（基准：程序目录）。
// 兼容旧版「相对数据目录」的写法：程序目录下找不到而数据目录下存在时，自动回退到数据目录。
func (s *Server) resolveGeoPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	abs := ResolveUIPath(p)
	if !filepath.IsAbs(p) && !winVolumeRel.MatchString(filepath.ToSlash(p)) {
		if _, err := os.Stat(abs); err != nil {
			alt := filepath.Join(s.cfg.ResolveDataDir(), filepath.FromSlash(p))
			if alt != abs {
				if st, err2 := os.Stat(alt); err2 == nil && !st.IsDir() {
					return filepath.Clean(alt)
				}
			}
		}
	}
	return filepath.Clean(abs)
}

// geoPathInfo 解析库文件路径（相对路径基于程序目录），返回相对展示路径、文件是否存在与体积。
// 设置页用它把默认地址填进输入框，并在库文件缺失时提示「文件不存在」。
func (s *Server) geoPathInfo(p string) map[string]any {
	abs := s.resolveGeoPath(p)
	info := map[string]any{"path": UIPath(abs), "exists": false, "size": int64(0)}
	if abs != "" {
		if st, err := os.Stat(abs); err == nil && !st.IsDir() {
			info["exists"] = true
			info["size"] = st.Size()
		}
	}
	return info
}

// handleGeoLibCheck GET 校验单个路径是否存在。只读接口，授权只读降级时也能正常提示。
func (s *Server) handleGeoLibCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		fail(w, 405, "method not allowed")
		return
	}
	writeJSON(w, 200, s.geoPathInfo(r.URL.Query().Get("path")))
}

// handleGeoLib GET 双库状态 / POST 设置库文件路径（family=v4|v6|all|auto，path 为空表示停用）。
func (s *Server) handleGeoLib(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		// 运行中放入 data 目录的库文件也能即放即用：读取状态前先做一次默认检测
		// （幂等：已配置或已加载的族自动跳过），避免「文件已就绪但库未启用」需重启。
		s.autoDetectGeoLibs()
		st := geoLibStatus()
		st["defaults"] = map[string]any{
			// 默认库始终落在数据目录，这里先转成相对程序目录的展示路径，
			// 保证输入框里出现的也是相对路径（如 data/ip2region_v4.xdb）。
			"v4": s.geoPathInfo(UIPath(filepath.Join(s.cfg.ResolveDataDir(), geoLibFileV4))),
			"v6": s.geoPathInfo(UIPath(filepath.Join(s.cfg.ResolveDataDir(), geoLibFileV6))),
		}
		// 库文件不内置、不随包分发；缺失时由设置页引导用户手动下载后放入 data 目录。
		st["download_urls"] = map[string]string{
			"v4": geoLibFetchV4URL,
			"v6": geoLibFetchV6URL,
		}
		writeJSON(w, 200, st)
	case http.MethodPost:
		var req struct {
			Family string `json:"family"`
			Path   string `json:"path"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			fail(w, 400, "bad json: "+err.Error())
			return
		}
		fam := normalizeGeoFamily(req.Family)
		p := s.resolveGeoPath(req.Path)
		actual, err := loadGeoLocal(fam, p)
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		s.saveGeoLibPath(actual, p)
		writeJSON(w, 200, geoLibStatus())
	default:
		fail(w, 405, "method not allowed")
	}
}

// handleGeoLibUpload 上传 xdb 到主控数据目录，按文件头识别 v4/v6 后放入对应槽位。
// 也接受显式 family 字段；不匹配时拒绝，避免把 v6 库装到 v4 槽。
func (s *Server) handleGeoLibUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, geoLibMaxBytes+(1<<20))
	if err := r.ParseMultipartForm(geoLibMaxBytes); err != nil {
		fail(w, 400, "解析上传失败："+err.Error())
		return
	}
	f, _, err := r.FormFile("file")
	if err != nil {
		fail(w, 400, "未收到库文件")
		return
	}
	defer f.Close()
	fam := normalizeGeoFamily(r.FormValue("family"))

	dir := s.cfg.ResolveDataDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fail(w, 500, "创建数据目录失败："+err.Error())
		return
	}
	tmp := filepath.Join(dir, ".ip2region-upload.tmp")
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		fail(w, 500, "写入临时文件失败："+err.Error())
		return
	}
	n, copyErr := io.Copy(out, io.LimitReader(f, geoLibMaxBytes+1))
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmp)
		fail(w, 500, "保存文件失败")
		return
	}
	if n > geoLibMaxBytes {
		_ = os.Remove(tmp)
		fail(w, 400, fmt.Sprintf("文件过大（%.1f MB），上限 %d MB", float64(n)/(1<<20), geoLibMaxBytes/(1<<20)))
		return
	}
	if n < ip2region.HeaderInfoLength {
		_ = os.Remove(tmp)
		fail(w, 400, "文件过小，不是有效的 xdb 库")
		return
	}
	// 先用临时文件校验，失败则丢弃，绝不破坏当前已启用的库
	actual, err := loadGeoLocal(fam, tmp)
	if err != nil {
		_ = os.Remove(tmp)
		fail(w, 400, "库文件无效："+err.Error())
		return
	}
	dst := filepath.Join(dir, geoLibFileName(actual))
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		disableGeoLib(actual)
		fail(w, 500, "替换库文件失败："+err.Error())
		return
	}
	if _, err := loadGeoLocal(actual, dst); err != nil { // 以正式路径重新加载，保证状态里的路径正确
		fail(w, 500, err.Error())
		return
	}
	s.saveGeoLibPath(actual, dst)
	writeJSON(w, 200, geoLibStatus())
}

// handleGeoLibTest 查询单个 IP，返回归属地文本与来源（本地 IPv4 / IPv6 库），不写缓存。
func (s *Server) handleGeoLibTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	var req struct {
		IP string `json:"ip"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "bad json: "+err.Error())
		return
	}
	ip := resolveGeoIP(strings.TrimSpace(req.IP))
	if ip == "" {
		fail(w, 400, "请输入 IP 或域名")
		return
	}
	start := time.Now()
	// 严格只用本地 ip2region 库（全离线），未命中给出明确提示，不访问线上接口。
	text, source, family := "", "", ""
	if t, fam := queryGeoLocalEx(ip); t != "" {
		text, source, family = t, "本地 IPv"+fam+" 库", fam
	} else {
		source = "未命中"
	}
	writeJSON(w, 200, map[string]any{
		"ip": ip, "text": text, "source": source, "family": family,
		"elapsed": time.Since(start).String(),
	})
}

// 官方 ip2region 数据源（master 分支 raw 文件），在线获取时从此拉取。
const (
	geoLibFetchV4URL = "https://raw.githubusercontent.com/lionsoul2014/ip2region/refs/heads/master/data/ip2region_v4.xdb"
	geoLibFetchV6URL = "https://raw.githubusercontent.com/lionsoul2014/ip2region/refs/heads/master/data/ip2region_v6.xdb"
)

// handleGeoLibFetch POST 在线获取官方 ip2region xdb（v4 / v6），下载到主控数据目录并加载。
// 与上传走同一套「先校验再替换」逻辑，失败时绝不破坏当前已启用的库。
func (s *Server) handleGeoLibFetch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	var req struct {
		Family string `json:"family"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "bad json: "+err.Error())
		return
	}
	fam := normalizeGeoFamily(req.Family)
	if fam != "v4" && fam != "v6" {
		fail(w, 400, "仅支持 v4 / v6")
		return
	}
	url := geoLibFetchV4URL
	if fam == "v6" {
		url = geoLibFetchV6URL
	}

	client := &http.Client{Timeout: 180 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		fail(w, 502, "下载失败："+err.Error())
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fail(w, 502, fmt.Sprintf("下载失败：HTTP %d", resp.StatusCode))
		return
	}

	dir := s.cfg.ResolveDataDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fail(w, 500, "创建数据目录失败："+err.Error())
		return
	}
	tmp := filepath.Join(dir, ".ip2region-fetch.tmp")
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		fail(w, 500, "写入临时文件失败："+err.Error())
		return
	}
	n, copyErr := io.Copy(out, io.LimitReader(resp.Body, geoLibMaxBytes+1))
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmp)
		fail(w, 500, "保存文件失败")
		return
	}
	if n > geoLibMaxBytes {
		_ = os.Remove(tmp)
		fail(w, 400, fmt.Sprintf("文件过大（%.1f MB），上限 %d MB", float64(n)/(1<<20), geoLibMaxBytes/(1<<20)))
		return
	}
	if n < ip2region.HeaderInfoLength {
		_ = os.Remove(tmp)
		fail(w, 400, "文件过小，不是有效的 xdb 库")
		return
	}
	// 先用临时文件校验，失败则丢弃，绝不破坏当前已启用的库
	actual, err := loadGeoLocal(fam, tmp)
	if err != nil {
		_ = os.Remove(tmp)
		fail(w, 400, "库文件无效："+err.Error())
		return
	}
	dst := filepath.Join(dir, geoLibFileName(actual))
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		disableGeoLib(actual)
		fail(w, 500, "替换库文件失败："+err.Error())
		return
	}
	if _, err := loadGeoLocal(actual, dst); err != nil { // 以正式路径重新加载，保证状态里的路径正确
		fail(w, 500, err.Error())
		return
	}
	s.saveGeoLibPath(actual, dst)
	writeJSON(w, 200, geoLibStatus())
}
