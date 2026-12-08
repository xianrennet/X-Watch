// Package master 版本更新检测：定时拉取官方 update.xml，与当前版本比对。
package master

import (
	"encoding/xml"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"x-watch/internal/common"
)

// updateCheckURL 官方更新清单地址（主地址）。
// 该地址编译进主控二进制、写死在程序内部：不读取 x-watch.yaml / 环境变量 / 设置页，
// 也不提供 API 覆盖，避免被配置篡改指向伪造清单。如需更换请修改本常量后重新编译。
const updateCheckURL = "http://www.pbnas.com/developer/x-watch/update.xml"

// updateFallbackURL 官方更新清单保底地址。
// 主地址拉取失败（域名不可达/HTTP 非 200/解析失败）时自动改用本地址重试，
// 同样为编译期常量，不可被配置覆盖；两地址应部署相同内容的 update.xml。
const updateFallbackURL = "http://www.xianren.net/developer/x-watch/update.xml"

// updateManifestURLs 更新清单地址列表：主地址在前，保底地址在后。
func updateManifestURLs() []string {
	return []string{updateCheckURL, updateFallbackURL}
}

// updateXML 更新清单结构（兼容两种字段命名）：
//
//	<Update>
//	  <LatestVersion>1.1.2</LatestVersion>
//	  <UpdateLog>更新说明</UpdateLog>
//	  <DownloadUrl>https://.../X-Watch-v1.1.2.zip</DownloadUrl>
//	  <Tips>...</Tips>
//	  <UpdateTips>...</UpdateTips>
//	</Update>
//
// 也兼容小写 <version>/<url>/<notes>/<date> 形式。
//
// v2.0.1 起新增三类扩展节点（旧字段仍向后兼容，扩展节点缺失时自动回退）：
//
//	<RulesSync>   规则在线同步源（Url/Version/Date）
//	<SigLibSync>  特征库在线同步源（Url/Version/Date）
//	<Downloads>   按系统类型分类的更新包地址：
//	  <All><Url>全量包地址</Url></All>
//	  <Windows><Amd64><Master>..</Master><Agent>..</Agent></Amd64>...</Windows>
//	  <Linux><Amd64>..</Amd64><Arm64>..</Arm64></Linux>
//	  <MacOS>..</MacOS>
//	</Downloads>
//
// 解析时优先取 Downloads 中与本机 GOOS/GOARCH 匹配的 Master 地址，
// 其次回退 All 全量包地址，最后回退顶层 DownloadUrl。
type updateXML struct {
	LatestVersion string         `xml:"LatestVersion"`
	Version       string         `xml:"version"`
	DownloadURL   string         `xml:"DownloadUrl"`
	URL           string         `xml:"url"`
	UpdateLog     string         `xml:"UpdateLog"`
	UpdateTips    string         `xml:"UpdateTips"`
	Notes         string         `xml:"notes"`
	Tips          string         `xml:"Tips"`
	Date          string         `xml:"date"`
	RulesSync     *syncSourceXML `xml:"RulesSync"`
	SigLibSync    *syncSourceXML `xml:"SigLibSync"`
	Downloads     *downloadsXML  `xml:"Downloads"`
}

// syncSourceXML 在线同步源（规则库 / 特征库）。
type syncSourceXML struct {
	URL     string `xml:"Url"`
	Version string `xml:"Version"`
	Date    string `xml:"Date"`
}

// archDL 某系统某架构下的更新包地址（Master 主控 / Agent 探测端）。
type archDL struct {
	Master string `xml:"Master"`
	Agent  string `xml:"Agent"`
}

// osDL 某系统类型的下载地址，按 CPU 架构分类。
type osDL struct {
	Amd64 *archDL `xml:"Amd64"`
	Arm64 *archDL `xml:"Arm64"`
	X86   *archDL `xml:"X86"`
}

// downloadsXML 按系统类型分类的更新地址信息。
type downloadsXML struct {
	All     *syncSourceXML `xml:"All"` // 全量发布包
	Windows *osDL          `xml:"Windows"`
	Linux   *osDL          `xml:"Linux"`
	MacOS   *osDL          `xml:"MacOS"`
}

// state 转为 API 返回的同步源信息。
func (s *syncSourceXML) state() *SyncSource {
	if s == nil {
		return nil
	}
	st := &SyncSource{
		URL:     strings.TrimSpace(s.URL),
		Version: strings.TrimSpace(s.Version),
		Date:    strings.TrimSpace(s.Date),
	}
	if st.URL == "" && st.Version == "" && st.Date == "" {
		return nil
	}
	return st
}

// pickArch 按当前 CPU 架构取对应条目，未命中时回退 amd64。
func (d *osDL) pickArch() *archDL {
	if d == nil {
		return nil
	}
	switch runtime.GOARCH {
	case "arm64":
		if d.Arm64 != nil {
			return d.Arm64
		}
	case "386":
		if d.X86 != nil {
			return d.X86
		}
	}
	return d.Amd64
}

// osDownloadURL 按 本机系统类型/架构 选取更新包地址：
// Downloads 中匹配系统+架构的 Master 地址 → All 全量包 → 空串（由调用方回退旧字段）。
func (ux *updateXML) osDownloadURL() string {
	if ux.Downloads == nil {
		return ""
	}
	var od *osDL
	switch runtime.GOOS {
	case "windows":
		od = ux.Downloads.Windows
	case "linux":
		od = ux.Downloads.Linux
	case "darwin":
		od = ux.Downloads.MacOS
	}
	if ab := od.pickArch(); ab != nil && strings.TrimSpace(ab.Master) != "" {
		return strings.TrimSpace(ab.Master)
	}
	if ux.Downloads.All != nil {
		return strings.TrimSpace(ux.Downloads.All.URL)
	}
	return ""
}

// resolve 归一化字段：优先取官方清单字段名，回退到通用小写字段；
// 下载地址优先取按系统分类的 Downloads 节点，其次顶层 DownloadUrl/url。
func (ux *updateXML) resolve() (version, url, notes string) {
	version = strings.TrimSpace(ux.LatestVersion)
	if version == "" {
		version = strings.TrimSpace(ux.Version)
	}
	url = strings.TrimSpace(ux.DownloadURL)
	if url == "" {
		url = strings.TrimSpace(ux.URL)
	}
	if u := ux.osDownloadURL(); u != "" {
		url = u
	}
	notes = strings.TrimSpace(ux.UpdateLog)
	if notes == "" {
		notes = strings.TrimSpace(ux.Notes)
	}
	if notes == "" {
		notes = strings.TrimSpace(ux.Tips)
	}
	return
}

// SyncSource 在线同步源信息（规则库 / 特征库，API 返回）。
type SyncSource struct {
	URL     string `json:"url"`
	Version string `json:"version,omitempty"`
	Date    string `json:"date,omitempty"`
}

// UpdateState 更新检测结果（API 返回）。
type UpdateState struct {
	Current    string      `json:"current"`
	Latest     string      `json:"latest"`
	HasUpdate  bool        `json:"has_update"`
	URL        string      `json:"url"`
	Notes      string      `json:"notes"`
	Date       string      `json:"date"`
	RulesSync  *SyncSource `json:"rules_sync,omitempty"`  // 规则在线同步源
	SigLibSync *SyncSource `json:"siglib_sync,omitempty"` // 特征库在线同步源
	Source     string      `json:"source,omitempty"`      // 实际命中的清单地址（主地址失败时为保底地址）
	OK         bool        `json:"ok"`                    // 最近一次检查是否成功拿到清单
	Error      string      `json:"error"`                 // 失败原因（清单未上线/网络错误等）
	CheckedAt  time.Time   `json:"checked_at"`
}

// updateWatcher 后台每 24 小时自动检查一次更新（启动 30 秒后先查一次）。
func (s *Server) updateWatcher() {
	time.Sleep(30 * time.Second)
	s.checkUpdate()
	t := time.NewTicker(24 * time.Hour)
	defer t.Stop()
	for range t.C {
		s.checkUpdate()
	}
}

// checkUpdate 拉取并解析 update.xml，比对版本后缓存结果。
// 主地址失败时自动改用保底地址重试；两地址都失败才算检查失败。
func (s *Server) checkUpdate() UpdateState {
	var ux updateXML
	st := UpdateState{Current: Version()}
	src, err := fetchManifest(updateManifestURLs(), &ux)
	if err != nil {
		// 对外只给一句友好提示（具体地址与状态码仅写进程日志），
		// 前端会把「未拿到清单」按「已是最新版本」展示；
		// 用 logfQuiet 避免这类周期性失败刷进「系统日志」页面（ERROR 行）。
		st.Error = "暂时无法获取更新信息"
		logfQuiet("[update] 检查更新失败: %s", stripURLs(err.Error()))
	} else {
		version, url, notes := ux.resolve()
		st.OK = true
		st.Latest = version
		st.URL = url
		st.Notes = notes
		st.Date = strings.TrimSpace(ux.Date)
		st.RulesSync = ux.RulesSync.state()
		st.SigLibSync = ux.SigLibSync.state()
		st.Source = src
		st.HasUpdate = compareVersions(version, Version()) > 0
		if st.HasUpdate {
			// 日志只记版本变化，不打印清单/下载地址。
			log.Printf("[update] 发现新版本: v%s → v%s", Version(), st.Latest)
		}
	}
	st.CheckedAt = time.Now()

	s.updMu.Lock()
	s.upd = st
	s.updMu.Unlock()
	return st
}

// fetchManifest 依次尝试清单地址，返回首个成功地址；全部失败时返回合并错误。
func fetchManifest(urls []string, ux *updateXML) (string, error) {
	var errs []string
	for i, u := range urls {
		err := fetchParse(u, ux)
		if err == nil {
			if i > 0 {
				// 回退属于内部细节，只留进程日志且不打印地址，也不进「系统日志」页面。
				logfQuiet("[update] 主清单地址不可用，已回退保底地址")
			}
			return u, nil
		}
		// 错误里只保留「主地址/保底地址」角色，不出现具体 URL。
		errs = append(errs, manifestLabel(i)+": "+stripURLs(err.Error()))
		// 重试前重置，避免残留上一个地址的解析结果
		*ux = updateXML{}
	}
	return "", fmt.Errorf("全部地址不可用（%s）", strings.Join(errs, "；"))
}

// manifestLabel 用「主地址 / 保底地址」指代清单，避免在日志与错误中出现具体 URL。
func manifestLabel(i int) string {
	if i > 0 {
		return "保底地址"
	}
	return "主地址"
}

// urlPattern 匹配 http(s) 地址（到空白、引号或常见中英文分隔符为止）。
var urlPattern = regexp.MustCompile(`https?://[^\s"'<>，。；、）)】]+`)

// stripURLs 把文本中的具体 URL 替换为「清单地址」，用于日志与错误文案脱敏：
// 用户只需要知道「没拿到清单」，不需要看到内部地址与端口。
func stripURLs(s string) string {
	return urlPattern.ReplaceAllString(s, "清单地址")
}

// fetchParse 拉取更新清单并解析。
func fetchParse(url string, ux *updateXML) error {
	c := &http.Client{Timeout: 8 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("清单不可用（HTTP %d）", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return err
	}
	if err := xml.Unmarshal(body, ux); err != nil {
		return err
	}
	if version, _, _ := ux.resolve(); version == "" {
		return fmt.Errorf("清单中缺少版本号")
	}
	return nil
}

// updateState 返回缓存的检测结果（从未检查过时先同步查一次）。
func (s *Server) updateState() UpdateState {
	s.updMu.Lock()
	st := s.upd
	s.updMu.Unlock()
	if st.Current == "" {
		return s.checkUpdate()
	}
	return st
}

// Version 返回当前版本号。
func Version() string { return common.Version }

// handleUpdate GET：返回最近一次检测结果；POST：立即重新检查。
func (s *Server) handleUpdate(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, 200, s.updateState())
	case http.MethodPost:
		writeJSON(w, 200, s.checkUpdate())
	default:
		fail(w, 405, "method not allowed")
	}
}

// compareVersions 比较 "1.2.3" 形式的版本号：a>b 返回 1，a<b 返回 -1，相等返回 0。
// 支持 v 前缀与预发布后缀（如 1.1.2-beta，视为等于 1.1.2，不触发升级）；
// 非数字段按字符串比较；位数不足视为 0。
func compareVersions(a, b string) int {
	as := strings.Split(strings.TrimPrefix(strings.TrimSpace(a), "v"), ".")
	bs := strings.Split(strings.TrimPrefix(strings.TrimSpace(b), "v"), ".")
	n := len(as)
	if len(bs) > n {
		n = len(bs)
	}
	for i := 0; i < n; i++ {
		av, bv := "0", "0"
		if i < len(as) {
			av = as[i]
		}
		if i < len(bs) {
			bv = bs[i]
		}
		// 去掉预发布后缀：1.1.2-beta → 1.1.2
		if k := strings.IndexByte(av, '-'); k >= 0 {
			av = av[:k]
		}
		if k := strings.IndexByte(bv, '-'); k >= 0 {
			bv = bv[:k]
		}
		an, aerr := strconv.Atoi(av)
		bn, berr := strconv.Atoi(bv)
		if aerr == nil && berr == nil {
			if an != bn {
				return sign(an - bn)
			}
			continue
		}
		if c := strings.Compare(av, bv); c != 0 {
			return c
		}
	}
	return 0
}

func sign(x int) int {
	switch {
	case x > 0:
		return 1
	case x < 0:
		return -1
	}
	return 0
}
