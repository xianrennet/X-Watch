package master

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"x-watch/internal/common"
)

// TestUIPagesRoutes 六个导航页、共享资源与入口跳转页都必须可直接访问，
// 版本号由当前二进制注入，未知路径返回 404。
func TestUIPagesRoutes(t *testing.T) {
	files := fstest.MapFS{}
	page := `<html><head><script>window.XW_VERSION='{{VERSION}}';</script></head><body data-page="dash">v{{VERSION}}</body></html>`
	for _, name := range []string{
		"index.html", "overview.html", "agents.html", "tasks.html",
		"incidents.html", "alerts.html", "settings.html", "about.html", "logs.html",
		"common.css", "app.js",
	} {
		files[name] = &fstest.MapFile{Data: []byte(page)}
	}
	s := &Server{ui: files, cfg: &Config{}}

	cases := map[string]string{
		"/":               "text/html; charset=utf-8",
		"/overview.html":  "text/html; charset=utf-8",
		"/agents.html":    "text/html; charset=utf-8",
		"/tasks.html":     "text/html; charset=utf-8",
		"/incidents.html": "text/html; charset=utf-8",
		"/alerts.html":    "text/html; charset=utf-8",
		"/settings.html":  "text/html; charset=utf-8",
		"/about.html":     "text/html; charset=utf-8",
		"/logs.html":      "text/html; charset=utf-8",
		"/common.css":     "text/css; charset=utf-8",
		"/app.js":         "application/javascript; charset=utf-8",
	}
	for path, ct := range cases {
		rec := httptest.NewRecorder()
		s.handleUI(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s 返回 %d", path, rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != ct {
			t.Fatalf("%s Content-Type = %q, want %q", path, got, ct)
		}
		if !strings.Contains(rec.Body.String(), "v"+common.Version) || strings.Contains(rec.Body.String(), "{{VERSION}}") {
			t.Fatalf("%s 版本号未注入: %s", path, rec.Body.String())
		}
		if strings.HasSuffix(path, ".html") || path == "/" {
			if !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
				t.Fatalf("%s 缺少禁用缓存头", path)
			}
		} else {
			etag := rec.Header().Get("ETag")
			// CSS/JS 也禁用强缓存（no-store + 每次按 ETag 校验），避免升级后浏览器用旧前端
			if etag == "" || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
				t.Fatalf("%s 缺少静态资源缓存头（应 no-store + ETag）", path)
			}
			req2 := httptest.NewRequest(http.MethodGet, path, nil)
			req2.Header.Set("If-None-Match", etag)
			rec2 := httptest.NewRecorder()
			s.handleUI(rec2, req2)
			if rec2.Code != http.StatusNotModified {
				t.Fatalf("%s ETag 未命中 304，实际 %d", path, rec2.Code)
			}
		}
	}
	for _, path := range []string{"/nope.html", "/api/notfound", "/common.css.map"} {
		rec := httptest.NewRecorder()
		s.handleUI(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s 应返回 404，实际 %d", path, rec.Code)
		}
	}
}

// TestUIRealPagesIsolation 校验真实前端：每个导航入口都是独立 HTML 文档，
// 只含自己的内容、共享 CSS/JS，且导航链接全部落在服务端白名单里。
func TestUIRealPagesIsolation(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("缺少前端文件 %s: %v", name, err)
		}
		return string(b)
	}
	for _, name := range []string{
		"index.html", "login.html", "common.css", "app.js",
		"overview.html", "agents.html", "tasks.html",
		"incidents.html", "alerts.html", "settings.html", "about.html", "logs.html",
	} {
		read(name)
	}

	idx := read("index.html")
	if !strings.Contains(idx, "/overview.html") {
		t.Fatal("入口页未跳转到 /overview.html")
	}
	appjs := read("app.js")
	for _, marker := range []string{"const PAGE =", "const NEED_OVERVIEW", "function renderTab()"} {
		if !strings.Contains(appjs, marker) {
			t.Fatalf("app.js 缺少 %s", marker)
		}
	}
	// 任务弹窗节点勾选区支持按标签筛选（仅隐藏显示，不取消已勾选）
	for _, marker := range []string{"function fillAgentGroupFilters", "function filterTaskAgents", "data-group=\"", "lab.style.display==='none'"} {
		if !strings.Contains(appjs, marker) {
			t.Fatalf("app.js 缺少节点按标签筛选逻辑 %s", marker)
		}
	}
	if strings.Contains(appjs, "a.dataset.tab") || strings.Contains(appjs, "tab-'+t") {
		t.Fatal("app.js 仍残留 SPA 切换逻辑")
	}

	pages := map[string]string{
		"overview.html":  "dash",
		"agents.html":    "agents",
		"tasks.html":     "tasks",
		"incidents.html": "incidents",
		"alerts.html":    "alerts",
		"settings.html":  "settings",
		"logs.html":      "logs",
	}
	hrefRe := regexp.MustCompile(`href="(/(?:overview|agents|tasks|incidents|alerts|settings|about|logs)\.html)"`)
	others := map[string]bool{
		"dash": false, "agents": false, "tasks": false,
		"incidents": false, "alerts": false, "settings": false,
		"about": false, "logs": false,
	}
	if uiFiles["/logs.html"] != "logs.html" {
		t.Fatal("服务端页面白名单缺少 /logs.html")
	}
	if !strings.Contains(read("about.html"), `href="/logs.html"`) {
		t.Fatal("关于页缺少系统日志入口")
	}

	for file, page := range pages {
		html := read(file)
		if !strings.Contains(html, `<body data-page="`+page+`">`) {
			t.Fatalf("%s 缺少 data-page=%s", file, page)
		}
		if !strings.Contains(html, `id="tab-`+page+`"`) {
			t.Fatalf("%s 缺少 tab-%s 容器", file, page)
		}
		if regexp.MustCompile(`id="tab-` + page + `"[^>]*display:none`).MatchString(html) {
			t.Fatalf("%s 的本页内容被 display:none 隐藏（page=%s）", file, page)
		}
		if !strings.Contains(html, `href="/common.css"`) || !strings.Contains(html, `src="/app.js"`) {
			t.Fatalf("%s 未引用共享 CSS/JS", file)
		}
		if !strings.Contains(html, "{{VERSION}}") {
			t.Fatalf("%s 缺少版本号占位符", file)
		}
		if strings.Contains(html, "<style>") {
			t.Fatalf("%s 仍内嵌样式，未使用共享 CSS", file)
		}
		hrefs := hrefRe.FindAllStringSubmatch(html, -1)
		if len(hrefs) != 8 {
			t.Fatalf("%s 导航链接数 = %d，期望 8", file, len(hrefs))
		}
		if !strings.Contains(html, `href="/logs.html"`) {
			t.Fatalf("%s 缺少系统日志入口", file)
		}
		for _, m := range hrefs {
			if _, ok := uiFiles[m[1]]; !ok {
				t.Fatalf("%s 导航链接 %s 不在服务端白名单", file, m[1])
			}
		}
		// 每页只保留自己的 tab 容器，不能把其它页内容一起塞进来
		for other := range others {
			if other != page && strings.Contains(html, `id="tab-`+other+`"`) {
				t.Fatalf("%s 不应包含其它页面的 tab-%s 内容", file, other)
			}
		}
	}
}

// TestUIIPv6PingTaskUI 回归：任务弹窗提供 IPv6 Ping 快捷项，选中后只列出支持 IPv6 的
// 节点并按 v6 逻辑保存；互拨弹窗选择「仅 IPv6」时同样过滤参与节点。
func TestUIIPv6PingTaskUI(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("缺少前端文件 %s: %v", name, err)
		}
		return string(b)
	}
	html := read("tasks.html")
	for _, marker := range []string{
		`<option value="ping">ICMP Ping (IPv4)</option>`,
		`<option value="ping6">ICMP Ping (IPv6)</option>`,
		`<option value="tcp6">TCP 端口 (IPv6)</option>`,
		`<option value="http6">HTTP(S) (IPv6)</option>`,
		`<option value="dns6">DNS 解析 (IPv6)</option>`,
		`id="tfV6Hint"`, `id="mfV6Hint"`,
		`class="form-grid tform"`, `class="task-foot"`, `class="lab-bar"`,
		`id="mfIPVersion" onchange="mfIPVersionChanged()"`,
		`class="qk-pop" id="qkDns"`, `class="qk-pop" id="qkHttp"`,
		`<th class="ctr" style="width:60px;max-width:60px">当前时延</th>`, // 任务列表当前时延列
	} {
		if !strings.Contains(html, marker) {
			t.Fatalf("tasks.html 缺少 IPv6 Ping 界面标记 %s", marker)
		}
	}
	// 其余页面的互拨弹窗副本同样必须去掉旧类型下拉、带 IPv6 选择与统一底栏
	for _, page := range []string{"agents.html", "alerts.html", "incidents.html", "overview.html", "settings.html"} {
		h := read(page)
		for _, bad := range []string{`id="mfType"`, `id="mfPortField"`, `id="mfPathField"`} {
			if strings.Contains(h, bad) {
				t.Fatalf("%s 仍存在旧的互拨弹窗字段 %s", page, bad)
			}
		}
		for _, good := range []string{`id="mfIPVersion"`, `class="task-foot"`} {
			if !strings.Contains(h, good) {
				t.Fatalf("%s 缺少新的互拨弹窗标记 %s", page, good)
			}
		}
	}
	js := read("app.js")
	for _, marker := range []string{
		`function agentHasV6`, `function renderTaskAgentChecks`,
		`function mfIPVersionChanged`,
		`function taskTypeText`, `function taskTypeTitle`, `function taskUIType`,
		`?'-v6':'-v4'`, `ICMP Ping (IPv6)`, `TCP 端口 (IPv6)`, `DNS 解析 (IPv6)`, `Mbps`,
		`const fam6=uiType.endsWith('6')`,
		`type: baseType`,
		`ip_version: fam6?'ipv6':''`,
		`$('tfType').value=(t?.ip_version==='ipv6')?(rawType+'6'):rawType`,
		`type:'ping', ip_version:$('mfIPVersion').value`,
		`function quickBaidu(kind, fam)`, `function qkToggle(ev, id)`,
		`class="ag-res-cell res-clickable" onclick="viewNode('${a.id}')"`,
		`function setupAutoRefresh`, `function setAutoRefresh`,
		`xwAutoRefreshSec`, `class="ar-sel" onchange="setAutoRefresh(this.value)"`,
		`function tickClock`, `getFullYear()}-${p(d.getMonth()+1)}-${p(d.getDate())}`,
	} {
		if !strings.Contains(js, marker) {
			t.Fatalf("app.js 缺少 IPv6 Ping 逻辑 %s", marker)
		}
	}
	if !strings.Contains(read("common.css"), `.ag-res-cell.res-clickable{cursor:pointer}`) {
		t.Fatal("common.css 缺少资源列可点击样式")
	}
	if !strings.Contains(read("common.css"), `.pg-filter .ar-wrap{margin-left:auto`) {
		t.Fatal("common.css 缺少自动刷新控件靠右样式")
	}
	if strings.Contains(js, "Mb/s") {
		t.Fatal("节点当前速率仍残留 Mb/s 旧单位")
	}
	// 回程探测列表头与下拉框居中
	if !strings.Contains(read("agents.html"), `<th class="ctr">回程探测`) {
		t.Fatal("agents.html 回程探测表头未居中")
	}
	if !strings.Contains(read("common.css"), `body select.ag-rp{display:block;margin:0 auto`) {
		t.Fatal("common.css 回程探测下拉框未居中")
	}
}

// TestUIReverseHelpMatchesOptions 回归：回程探测帮助文案必须与节点下拉的
// 「跟随 / 公网 / 关闭」三个选项一一对应，不能残留旧称（设为开启/出口自动跟随/跟随全局）。
func TestUIReverseHelpMatchesOptions(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("缺少前端文件 %s: %v", name, err)
		}
		return string(b)
	}
	js := read("app.js")
	start := strings.Index(js, "  reverse: `<b>回程探测</b>")
	if start < 0 {
		t.Fatal("app.js 缺少回程探测帮助文案")
	}
	end := strings.Index(js[start:], "  retention:")
	if end < 0 {
		t.Fatal("回程探测帮助文案未正确结束")
	}
	help := js[start : start+end]
	for _, label := range []string{`<b>跟随</b>`, `<b>公网</b>`, `<b>关闭</b>`} {
		if !strings.Contains(help, label) {
			t.Fatalf("回程探测帮助文案缺少选项 %s", label)
		}
	}
	for _, stale := range []string{`<b>设为开启</b>`, `<b>出口自动跟随</b>`, `<b>跟随全局</b>`} {
		if strings.Contains(help, stale) {
			t.Fatalf("回程探测帮助文案残留旧选项名 %s", stale)
		}
	}
	if !strings.Contains(js, `<option value="auto"${rp==='auto'?' selected':''}>跟随</option>`) ||
		!strings.Contains(js, `<option value="on"${rp==='on'?' selected':''}>公网</option>`) ||
		!strings.Contains(js, `<option value="off"${rp==='off'?' selected':''}>关闭</option>`) {
		t.Fatal("节点回程探测下拉选项不是 跟随/公网/关闭")
	}
}

// TestUIMtrPickModalSize 回归：手动采集 MTR 的方向选择弹窗需要足够宽、行高舒适，
// 避免被末尾的全局 24px 按钮规则压扁。
func TestUIMtrPickModalSize(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	b, err := os.ReadFile(filepath.Join(dir, "common.css"))
	if err != nil {
		t.Fatalf("缺少 common.css: %v", err)
	}
	css := string(b)
	for _, marker := range []string{
		`.modal.mtr-pick{width:760px`,
		`body .mtr-pick-list button{display:flex`,
		`height:auto;min-height:56px`,
	} {
		if !strings.Contains(css, marker) {
			t.Fatalf("common.css 缺少 MTR 弹窗尺寸样式 %s", marker)
		}
	}
	html, err := os.ReadFile(filepath.Join(dir, "tasks.html"))
	if err != nil {
		t.Fatalf("缺少 tasks.html: %v", err)
	}
	if !strings.Contains(string(html), `<div class="modal-mask" id="mtrPickMask"><div class="modal mtr-pick" id="mtrPickModal">`) {
		t.Fatal("tasks.html MTR 方向选择弹窗未按预期使用 .mtr-pick 类")
	}
}

// TestUIChartSingleSharesMultiStyle 回归：单节点大图与多节点合并图必须共用
// 同一套上下双图渲染（相同配色/刻度/面积/说明），不能退回旧版散点+蓝色面积图。
func TestUIChartSingleSharesMultiStyle(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	b, err := os.ReadFile(filepath.Join(dir, "app.js"))
	if err != nil {
		t.Fatalf("缺少 app.js: %v", err)
	}
	js := string(b)
	for _, marker := range []string{
		`function renderMultiChart(prefixHtml=''){`,
		`renderMultiChart(info);`,
		`VC.agents = [{id:agentID, name:(p&&p.agent)||agentID}];`,
		`悬停查看该时刻的时延与丢包`,
		`class="chartbox mc-box"`,
		`class="mc-cap"`,
		`class="legend mc-legend"`,
		`const COLORS=mcPalette();`,
		`const MC_COLORS_LIGHT=`,
		`msAreas+=`, `lossAreas+=`,
		`fill="url(#${gMs})"`, `fill="url(#${gLoss})"`,
		`<b>${esc(a.name)}</b> <em>时延</em>`,
		`ms <em>丢包</em>`,
		`stroke-width="1.2" stroke-opacity=".95"`,
		`stroke-width="1.1" stroke-opacity=".92"`,
		`detailed?'mc-tip':'mc-tip mc-tip-compact'`,
	} {
		if !strings.Contains(js, marker) {
			t.Fatalf("app.js 缺少统一图表渲染标记 %s", marker)
		}
	}
	for _, stale := range []string{
		`? scatterChart(pts,boxW,130`,
		`<div class="chartbox">${mrtgChart(`,
		`↑ 丢包率趋势（绿=正常，黄=部分丢包，红=失败；悬停查看单次详情）`,
		`蓝色面积），红色竖带=失败采样`,
		`msDots`, `lossDots`, `lastMsDots`, `lastLossDots`,
		`msGlows`, `lossGlows`, `msBars`, `lossBars`, `barSpans`,
		`fill="url(#${bgId})"`, `filter="url(#${glowId})"`,
	} {
		if strings.Contains(js, stale) {
			t.Fatalf("app.js 仍残留旧版单节点图样式 %s", stale)
		}
	}
	cssB, err := os.ReadFile(filepath.Join(dir, "common.css"))
	if err != nil {
		t.Fatalf("缺少 common.css: %v", err)
	}
	css := string(cssB)
	for _, marker := range []string{
		`.chartbox.mc-box{position:relative`,
		`.mc-cap{display:flex`,
		`.mc-legend{background:transparent`,
		`.mc-legend span{display:inline;background:none;border:0;border-radius:0;padding:0}`,
		`.gtip.mc-tip{min-width:286px`,
		`html[data-theme="light"] .chartbox.mc-box`,
	} {
		if !strings.Contains(css, marker) {
			t.Fatalf("common.css 缺少高级图表样式 %s", marker)
		}
	}
	if strings.Contains(css, `padding:3px 9px;border-radius:999px;`) {
		t.Fatal("图例仍残留胶囊样式")
	}
}

// TestUIAutoRefreshPauseOnPopup 回归：弹窗打开时自动刷新必须暂停，
// 否则列表重绘会清掉弹窗内用户已选择的项目。
func TestUIAutoRefreshPauseOnPopup(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	b, err := os.ReadFile(filepath.Join(dir, "app.js"))
	if err != nil {
		t.Fatalf("缺少 app.js: %v", err)
	}
	js := string(b)
	for _, marker := range []string{
		`function tipTargetName(t){`,
		`t.target.startsWith('node:')`,
		`function hasOpenPopup(){`,
		`document.querySelector('.modal-mask.show')`,
		`.dashSel:checked,.tkSel:checked,.agSel:checked,.incSel:checked,.alertSel:checked`, // 勾选行时暂停自动刷新
		`if(hasOpenPopup()) return;`,
		`const driftSec = a.online ? (Math.abs(a.clock_offset_ms||0)/1000) : 0;`, // 节点时间异常检测
		`driftSec>5?'warn':'ok'`,                   // 偏差超 5 秒「在线」变黄
		`节点时间异常，差`,                                 // 悬浮提示含差多少秒
		`function agentIPv4Lines(a){`,              // 地址展示口径：公网 ip 只显示一行
		`isIpLiteral(a.ip) && !isPrivIPText(a.ip)`, // ip 本身公网时只显示公网
	} {
		if !strings.Contains(js, marker) {
			t.Fatalf("app.js 缺少弹窗暂停刷新逻辑 %s", marker)
		}
	}
}

// TestUIChartTooltipStyle 回归：图表悬浮卡统一为单节点详情样式（同底色/标签/字段），
// 且向上翻转时必须夹在视口内，不能出现顶部被裁切。
func TestUIChartTooltipStyle(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	b, err := os.ReadFile(filepath.Join(dir, "app.js"))
	if err != nil {
		t.Fatalf("缺少 app.js: %v", err)
	}
	js := string(b)
	for _, marker := range []string{
		`y=Math.max(8,Math.min(y,innerHeight-r.height-8));`,
		`agentIPv4Lines(ag).forEach`, // 图表提示含节点 IP（公网 ip 只显示一行公网）
		`['解析 IP',`,
		`'探测结果'`,
		`MAX_TIP_NODES=12`,
		`rows.push(['sec','目标信息'],`,
		`另有 ${tipHidden} 个节点未显示`,
		`tipGeoIps=tipGeoIps.concat(geoWanted(tipIPs));`,
	} {
		if !strings.Contains(js, marker) {
			t.Fatalf("app.js 缺少图表提示样式/定位标记 %s", marker)
		}
	}
	cssB, err := os.ReadFile(filepath.Join(dir, "common.css"))
	if err != nil {
		t.Fatalf("缺少 common.css: %v", err)
	}
	css := string(cssB)
	for _, marker := range []string{
		`.gtip.mc-tip{min-width:286px;padding:9px 13px}`,
		`.gtip.mc-tip .row{gap:18px}`,
	} {
		if !strings.Contains(css, marker) {
			t.Fatalf("common.css 缺少统一提示样式 %s", marker)
		}
	}
	if strings.Contains(css, `.gtip.mc-tip{background:linear-gradient`) {
		t.Fatal("图表提示仍使用与详情卡不同的渐变背景")
	}
}

// TestUIAgentAddrLabelWidth 回归：节点地址列标签固定 3 字宽且不换行，避免标签文字被挤成两行；
// 列表里「公网出口」简写为「公网」（详情弹窗保持全称）。
func TestUIAgentAddrLabelWidth(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "cmd", "master", "web", "common.css"))
	if err != nil {
		t.Fatalf("缺少 common.css: %v", err)
	}
	css := string(b)
	if !strings.Contains(css, `.ag-addr-k{flex-shrink:0;width:40px;`) {
		t.Fatal("common.css 节点地址标签未固定为 3 字宽（width:40px）")
	}
	if !strings.Contains(css, `body[data-page="agents"] .ag-addr-k{width:40px;`) {
		t.Fatal("common.css agents 页地址标签未固定为 3 字宽（width:40px）")
	}
	if !strings.Contains(css, `.ag-addr-k{flex-shrink:0;width:40px;font-size:10px;color:var(--dim);white-space:nowrap}`) {
		t.Fatal("common.css 地址标签缺少 white-space:nowrap（会换行）")
	}
	jsB, err := os.ReadFile(filepath.Join("..", "..", "cmd", "master", "web", "app.js"))
	if err != nil {
		t.Fatalf("缺少 app.js: %v", err)
	}
	js := string(jsB)
	if !strings.Contains(js, `x.label==='公网出口'?'公网':x.label`) {
		t.Fatal("节点列表未把「公网出口」简写为「公网」")
	}
}

// TestUITrendTimeSync 回归：总览绿条与大图时间轴必须按当前时间推进，离线无数据显示灰色，
// 不能停留在最后一次有数据的时间（旧版按数据点个数右对齐 / 用数据点时间戳当轴）。
func TestUITrendTimeSync(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	b, err := os.ReadFile(filepath.Join(dir, "app.js"))
	if err != nil {
		t.Fatalf("缺少 app.js: %v", err)
	}
	js := string(b)
	for _, marker := range []string{
		`function hbStrip(pts, taskID, agentID, intervalSec){`,
		`const iv=Math.max(Number(intervalSec)||60,1)*1000;`,
		`const now=serverNow(), left=now-30*iv;`, // 用服务器时间基准，避免浏览器时钟不准
		`const s=Math.floor((p.ts-left)/iv);`,
		"if(!p) return `<i class=\"n\" data-nodta=\"1\" data-ts=\"${t0}\"></i>`;", // 无数据灰色（悬停提示"节点无数据"+具体时间）
		`showTip(e,'节点无数据'`,                                                       // 灰色格子悬停提示
		`['时间',rng]`,                                                              // 灰格提示带该格具体时间段
		`['时间',fmtCell(+c.dataset.ts)]`,                                           // 红格兜底提示带具体时间
		`showTip(e,'探测失败'`,                                                        // 红色格子找不到数据点时的兜底提示
		`if(!ptTip(e,hb.dataset.task,hb.dataset.agent,+c.dataset.ts)){`,
		`hbStrip(t.history[p.agent_id], t.id, p.agent_id, t.interval_sec)`,
		`const latCell = (()=>{`, // 任务列表「当前时延」列取 overview 最近采样
		`所有节点平均时延`,               // 单胶囊：平均时延
		`存在执行节点最近一次拨测失败`,         // 单胶囊：任一节点异常显示「异常」
		`colspan:12`,                     // 新增标签列后空表占位列数同步 +1（原 11）
		`function badgeFor(p, offline){`, // 离线节点状态徽章变灰
		`if(offline) return '<span class="badge off" title="节点离线，暂无新数据">无数据</span>';`,
		`badgeFor(p, onlineMap&&onlineMap[p.agent_id]===false)`,
		`let tsMin=TR.from||0, tsMax=TR.to||serverNow();`, // 大图轴用服务器时间窗而非数据点
		`if(!tsMin) tsMin=tsMax-1800*1000;`,               // 无数据回退到最近 30 分钟，杜绝 08:00
		"${all.length?`峰值 ${fmt(max)}`:'无数据'}",
	} {
		if !strings.Contains(js, marker) {
			t.Fatalf("app.js 缺少时间同步标记 %s", marker)
		}
	}
	for _, stale := range []string{
		`const h = (pts||[]).slice(-30);`,
		`i < 30-h.length ? null : h[i-(30-h.length)]`,
		`let tsMin=0,tsMax=0;\n  for(const p of all)`,
	} {
		if strings.Contains(js, stale) {
			t.Fatalf("app.js 仍残留旧版时间不同步逻辑 %s", stale)
		}
	}
	ovB, err := os.ReadFile(filepath.Join(dir, "overview.html"))
	if err != nil {
		t.Fatalf("缺少 overview.html: %v", err)
	}
	if !strings.Contains(string(ovB), `<th>近30分钟趋势</th>`) {
		t.Fatal("overview.html 总览表头未改为「近30分钟趋势」")
	}
	// 服务器时间基准：前端必须用 server_time 对齐，不能只用浏览器 Date.now()，
	// 否则浏览器时钟不准时数据点全落到 30 格窗口外，出现「在线但监控无数据」。
	for _, marker := range []string{
		`function serverNow(){`,
		`const st=Number((G.overview||{}).server_time||0);`,
		`return st+Math.max(0,Date.now()-base.local);`,
	} {
		if !strings.Contains(js, marker) {
			t.Fatalf("app.js 缺少服务器时间基准标记 %s", marker)
		}
	}
}

// TestOverviewServerTime 回归：overview 必须下发 server_time，供前端对齐时间基准。
func TestOverviewServerTime(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "internal", "common", "types.go"))
	if err != nil {
		t.Fatalf("缺少 types.go: %v", err)
	}
	if !strings.Contains(string(b), `ServerTime int64          `+"`"+`json:"server_time"`) {
		t.Fatal("Overview 缺少 server_time 字段")
	}
	srv, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatalf("缺少 server.go: %v", err)
	}
	if !strings.Contains(string(srv), `ServerTime: time.Now().UnixMilli()`) {
		t.Fatal("handleOverview 未填充 ServerTime")
	}
}

// TestUIResetAgentIDConfirmNoLegacyHint 回归：重置节点 ID 的确认框不再提示
// 「需节点侧 Agent 为 v2.0.4 及以上」这类旧版要求文字（升级防护已内置）。
func TestUIResetAgentIDConfirmNoLegacyHint(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	b, err := os.ReadFile(filepath.Join(dir, "app.js"))
	if err != nil {
		t.Fatalf("缺少 app.js: %v", err)
	}
	js := string(b)
	for _, stale := range []string{`需节点侧 Agent`, `旧版节点请先`, `远程升级」再重置`} {
		if strings.Contains(js, stale) {
			t.Fatalf("重置节点 ID 确认框仍残留旧版提示 %s", stale)
		}
	}
}

// TestUIPagesSharedOverlays 回归：所有加载共享 app.js 的导航页都必须提供
// 图表 tooltip / 帮助弹窗 / toast 三个浮层容器。缺少 #hpop 时 app.js 的全局
// click 监听会在 hideHelp() 抛空指针，且「关于」页的「版本更新」帮助问号点不开。
func TestUIPagesSharedOverlays(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("缺少前端文件 %s: %v", name, err)
		}
		return string(b)
	}
	for _, page := range []string{
		"overview.html", "agents.html", "tasks.html", "incidents.html",
		"alerts.html", "settings.html", "logs.html", "about.html",
	} {
		h := read(page)
		for _, marker := range []string{`id="gtip"`, `id="hpop"`, `id="toast"`, `src="/app.js"`} {
			if !strings.Contains(h, marker) {
				t.Fatalf("%s 缺少共享浮层容器/引用 %s", page, marker)
			}
		}
	}
	// 版本更新卡片不保留帮助问号与说明浮层（已按需求去除）
	if strings.Contains(read("about.html"), `helpPop(event,'update')`) {
		t.Fatal("关于页不应再保留版本更新帮助问号")
	}
	if strings.Contains(read("app.js"), "update: `<b>版本更新</b>") {
		t.Fatal("app.js HELP 中不应再保留已移除的版本更新说明")
	}
	js := read("app.js")
	for _, marker := range []string{
		`const pop=$('hpop'); if(!pop) return;`,
		`const p=$('hpop'); if(p){`,
		`const t=$('gtip'); if(t) t.style.display='none';`,
		`const tip = $('gtip'); if(!tip) return;`,
	} {
		if !strings.Contains(js, marker) {
			t.Fatalf("app.js 缺少浮层空值保护 %s", marker)
		}
	}
	if strings.Contains(js, `已开启自动刷新（10 秒）`) {
		t.Fatal("日志页自动刷新提示仍写死 10 秒，与实际间隔不一致")
	}
}

// TestUIPagesTaskModalChannelChecks 回归：任务编辑 / 互拨弹窗在各页面都有独立副本，
// 告警渠道多选字段必须同步存在于每一份副本中，防止只改 tasks.html 造成其他页面缺失。
func TestUIPagesTaskModalChannelChecks(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".html") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		h := string(b)
		if strings.Contains(h, `id="taskMask"`) && !strings.Contains(h, `id="tfChannels"`) {
			t.Fatalf("%s 有任务编辑弹窗但缺少告警渠道多选字段 tfChannels", name)
		}
		if strings.Contains(h, `id="taskMask"`) && !strings.Contains(h, `value="ping6"`) {
			t.Fatalf("%s 任务编辑弹窗类型下拉缺少 IPv6 选项（ping6），副本与 tasks.html 漂移", name)
		}
		if strings.Contains(h, `id="meshMask"`) && !strings.Contains(h, `id="mfChannels"`) {
			t.Fatalf("%s 有互拨弹窗但缺少告警渠道多选字段 mfChannels", name)
		}
		if strings.Contains(h, `id="tfChannels"`) && strings.Contains(h, "仅列出已配置的渠道") {
			t.Fatalf("%s 渠道标签仍是旧文案「仅列出已配置的渠道」，副本与 tasks.html 漂移", name)
		}
		if strings.Contains(h, `id="tfDNS"`) && !strings.Contains(h, `placeholder="如 2400:3200::1，留空用系统 DNS"`) {
			t.Fatalf("%s DNS 服务器示例仍是 IPv4，DNS 解析 (IPv6) 任务需显示 IPv6 示例", name)
		}
		// 执行节点/拨测目标勾选区必须支持按标签筛选（副本与 tasks.html 同步）
		if strings.Contains(h, `id="tfSources"`) && !strings.Contains(h, `id="tfSourcesFilter"`) {
			t.Fatalf("%s 执行节点勾选区缺少标签筛选下拉 tfSourcesFilter", name)
		}
		if strings.Contains(h, `id="tfTargets"`) && !strings.Contains(h, `id="tfTargetsFilter"`) {
			t.Fatalf("%s 拨测目标勾选区缺少标签筛选下拉 tfTargetsFilter", name)
		}
	}
}

// TestUITaskDNSPlaceholderFollowsFamily 回归：切换 DNS 解析 (IPv6) 时，
// 指定 DNS 服务器的占位示例必须切换为 IPv6 地址。
func TestUITaskDNSPlaceholderFollowsFamily(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	b, err := os.ReadFile(filepath.Join(dir, "app.js"))
	if err != nil {
		t.Fatalf("缺少 app.js: %v", err)
	}
	js := string(b)
	for _, marker := range []string{
		`dnsEl.placeholder = fam6?'如 2400:3200::1，留空用系统 DNS':'如 223.5.5.5，留空用系统 DNS';`,
		`id="tfDNSHint"`,
	} {
		found := strings.Contains(js, marker)
		if !found && strings.HasPrefix(marker, `id=`) {
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if strings.HasSuffix(e.Name(), ".html") {
					h, _ := os.ReadFile(filepath.Join(dir, e.Name()))
					if strings.Contains(string(h), marker) {
						found = true
						break
					}
				}
			}
		}
		if !found {
			t.Fatalf("缺少 DNS 地址族联动标记 %s", marker)
		}
	}
}

// TestUIPagesNoChartPickModal 回归：任务列表「查看图形」直接在同图对比所有节点，
// 不应再保留旧的「选择节点」弹窗及其调用。
func TestUIPagesNoChartPickModal(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".html") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), `id="chartPickMask"`) {
			t.Fatalf("%s 仍保留旧的选择节点弹窗 chartPickMask", e.Name())
		}
	}
	js, err := os.ReadFile(filepath.Join(dir, "app.js"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(js), "chartPickMask") {
		t.Fatal("app.js 仍引用旧的选择节点弹窗 chartPickMask")
	}
	if !strings.Contains(string(js), "function renderMultiChart") {
		t.Fatal("app.js 缺少多节点合并图渲染函数 renderMultiChart")
	}
}

// TestUISystemTimeSync 回归：设置页必须有系统时间同步（NTP）卡片与完整选项，
// 前端要有保存/立即同步交互，避免 NTP 功能在页面改版时被误删。
func TestUISystemTimeSync(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	html, err := os.ReadFile(filepath.Join(dir, "settings.html"))
	if err != nil {
		t.Fatalf("缺少 settings.html: %v", err)
	}
	// 时间同步卡片必须位于「监控默认参数与数据保留」卡片下方
	defaultsIdx := strings.Index(string(html), `监控默认参数与数据保留`)
	tsIdx := strings.Index(string(html), `<h2>系统时间同步`)
	if defaultsIdx < 0 || tsIdx < 0 || tsIdx < defaultsIdx {
		t.Fatal("系统时间同步卡片必须位于监控默认参数卡片下方")
	}
	for _, marker := range []string{
		`系统时间同步`,
		`id="tsMode"`, `内置NTP服务器`,
		`id="tsTZ"`, `跟随系统（不修改）`,
		`id="tsServer"`,
		`中国国家授时中心时间服务器`, `阿里云NTP时间服务器`, `腾讯云NTP时间服务器`,
		`百度NTP时间服务器`, `国际NTP时间服务器`, `自定义`,
		`id="tsInterval"`, `min="1" max="1440"`, `value="720"`,
		`id="tsEnabled"`, `启用自动同步`,
		`id="tsAgentEnabled"`, `节点时间同步`, `上次同步`,
		`立即同步`,
	} {
		if !strings.Contains(string(html), marker) {
			t.Fatalf("settings.html 缺少时间同步选项 %s", marker)
		}
	}
	js, err := os.ReadFile(filepath.Join(dir, "app.js"))
	if err != nil {
		t.Fatalf("缺少 app.js: %v", err)
	}
	for _, marker := range []string{
		`function tsServerChanged(){`,
		`function tsToggleChanged(){`,
		`function tsAgentToggleChanged(){}`,
		`agent_time_sync_enabled:$('tsAgentEnabled')?$('tsAgentEnabled').checked:false`,
		`async function saveTimeSync(){`,
		`async function timeSyncNow(){`,
		`api('/api/v1/timesync',{method:'POST'})`,
		"timesync: `",
	} {
		if !strings.Contains(string(js), marker) {
			t.Fatalf("app.js 缺少时间同步交互 %s", marker)
		}
	}
	// 节点列表「时间校准」按钮：手动下发校时指令 + 节点详情展示校时状态
	for _, marker := range []string{
		`onclick="syncAgentTime(`,
		`async function syncAgentTime(id,name){`,
		`api('/api/v1/agent/timesync'`,
		`系统时钟偏差`,
	} {
		if !strings.Contains(string(js), marker) {
			t.Fatalf("app.js 缺少节点时间校准交互 %s", marker)
		}
	}
	// 探测结果提示「ping 包数」不显示「总」字
	if strings.Contains(string(js), `总 ping 包数`) {
		t.Fatal("探测结果不应出现「总 ping 包数」，应为「ping 包数」")
	}
	if !strings.Contains(string(js), `'ping 包数'`) {
		t.Fatal("app.js 缺少「ping 包数」文案")
	}
	// 开关轨道必须可见：.field label{display:block} 与 body input[type=checkbox] 会覆盖默认样式
	css, err := os.ReadFile(filepath.Join(dir, "common.css"))
	if err != nil {
		t.Fatalf("缺少 common.css: %v", err)
	}
	for _, marker := range []string{
		`.field .ts-toggle{display:inline-flex;align-items:center;gap:8px;height:24px`,
		`body .field .ts-toggle input[type="checkbox"]`,
		`.field .ts-toggle .ts-track{display:block`,
		`.ts-node-sync{display:inline-flex`,
		`body .ts-node-sync input`,
	} {
		if !strings.Contains(string(css), marker) {
			t.Fatalf("common.css 缺少时间同步开关样式 %s", marker)
		}
	}
}

// TestUIWebSocketTransportBadge 回归：节点列表必须显示 WS/HTTP 通道标记，
// 且 WS 协议、双栈兜底、指令去重等实现不可被后续改动移除。
func TestUIWebSocketTransportBadge(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	js, err := os.ReadFile(filepath.Join(dir, "app.js"))
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{
		`ag-tp ${a.transport==='ws'?'ws':'http'}`,
		`WebSocket 主通道`,
		`HTTP 轮询兜底`,
	} {
		if !strings.Contains(string(js), marker) {
			t.Errorf("app.js 缺少通道标记 %s", marker)
		}
	}
	css, err := os.ReadFile(filepath.Join(dir, "common.css"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(css), ".ag-tp.ws{") || !strings.Contains(string(css), ".ag-tp.http{") {
		t.Errorf("common.css 缺少 WS/HTTP 通道标记样式")
	}
}

// TestUIDeletedNodeBadgeText 回归：节点异常标记必须落在对应的时延胶囊上（badgeFor 依据
// node_deleted），状态列顶部不得再单独显示删除徽章；总览/任务管理页任务名旁均为「节点异常」。
func TestUIDeletedNodeBadgeText(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	js, err := os.ReadFile(filepath.Join(dir, "app.js"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(js)
	for _, marker := range []string{
		`if(p.node_deleted) return '<span class="badge bad" title="节点异常，该节点不再上报数据（其余节点正常）">节点异常</span>'`,
		`title="${esc('节点异常：'+deleted.join('、'))}">节点异常</span>`,
		`title="节点异常：${esc(deleted.join('、'))}，已移除相关节点，任务继续在其余节点执行">节点异常</span>`,
		`esc('节点异常：'+deleted.join('、'))+'">节点异常</span>`,
	} {
		if !strings.Contains(text, marker) {
			t.Errorf("app.js 缺少节点异常文案标记 %s", marker)
		}
	}
	// 状态列顶部不得再有单独的删除徽章（deletedNote 已删除）
	if strings.Contains(text, `deletedNote`) {
		t.Errorf("app.js 状态列仍残留单独的 deletedNote 徽章，应改为在对应胶囊显示")
	}
	for _, stale := range []string{`异常 · 节点已删除`, `该任务已停止下发`} {
		if strings.Contains(text, stale) {
			t.Errorf("app.js 仍残留旧文案 %s", stale)
		}
	}
}

// TestUIRemoteWriteExport 回归：设置页须含 remote write 配置卡片与保存/测试函数，
// 主界面须含 sticky 表头让开导航栏的 top:65px 样式。
func TestUIRemoteWriteExport(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	js, err := os.ReadFile(filepath.Join(dir, "app.js"))
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{
		`function rwToggleChanged()`,
		`function rwRenderStatus(`,
		`async function saveRemoteWrite()`,
		`async function testRemoteWrite()`,
		`/api/v1/remotewrite`,
		`remote_write_state`,
	} {
		if !strings.Contains(string(js), marker) {
			t.Errorf("app.js 缺少 remote write 函数/标记 %s", marker)
		}
	}
	html, err := os.ReadFile(filepath.Join(dir, "settings.html"))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{`id="rwEnabled"`, `id="rwURL"`, `id="rwToken"`, `id="rwInterval"`, `id="rwBadge"`} {
		if !strings.Contains(string(html), id) {
			t.Errorf("settings.html 缺少 remote write 配置项 %s", id)
		}
	}
	// sticky 表头须让开 65px 导航栏，避免向上滚动时被遮挡
	css, err := os.ReadFile(filepath.Join(dir, "common.css"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(css), "position:sticky;top:65px") {
		t.Errorf("common.css 表头 sticky top 应为 65px（让开导航栏），否则滚动时遮挡")
	}
}

// TestLicenseFullyRemoved 回归：授权体系已整体移除——界面与页面资源不再出现
// 任何授权/许可信息，主控源码不再包含 license 端点与授权逻辑，避免功能回潜。
func TestLicenseFullyRemoved(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !(strings.HasSuffix(name, ".html") || strings.HasSuffix(name, ".js") || strings.HasSuffix(name, ".css")) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		text := strings.ToLower(string(b))
		for _, stale := range []string{"licbadge", "licnotice", "liccode", "installlicense", "removelicense", "/api/v1/license", "xw1-", "机器指纹", "评估模式", "测试授权"} {
			if strings.Contains(text, stale) {
				t.Errorf("%s 仍残留授权相关内容 %q", name, stale)
			}
		}
	}
	// 主控源码：不再注册 license 路由、不再有授权判定逻辑
	for _, src := range []string{"server.go", "alert.go", "syslog.go"} {
		b, err := os.ReadFile(filepath.Join(".", src))
		if err != nil {
			t.Fatal(err)
		}
		text := strings.ToLower(string(b))
		for _, stale := range []string{"license", "licmgr", "licensereadonly", "licensnotifyblockedreason"} {
			if strings.Contains(text, stale) {
				t.Errorf("%s 仍残留授权逻辑 %q", src, stale)
			}
		}
	}
}

// TestAlertChannelOptionalSecretsAndSplitSubjects 回归：企业微信/飞书须有可选密钥输入，
// 邮件主题须拆分为故障告警与恢复通知两类，并在预览弹窗分别展示。
func TestAlertChannelOptionalSecretsAndSplitSubjects(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	html, err := os.ReadFile(filepath.Join(dir, "settings.html"))
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{
		`id="setWecomSecret"`, `id="setFeishuSecret"`,
		`id="setSubjectTpl"`, `id="setRecoverSubjectTpl"`,
		`id="tplPreviewSubj"`, `id="tplPreviewRecoverSubj"`,
		`>机器人地址</label>`,
	} {
		if !strings.Contains(string(html), marker) {
			t.Errorf("settings.html 缺少配置项 %s", marker)
		}
	}
	js, err := os.ReadFile(filepath.Join(dir, "app.js"))
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{
		`s.wecom_secret`, `wecom_secret:`, `s.feishu_secret`, `feishu_secret:`,
		`s.alert_recover_subject_tpl`, `alert_recover_subject_tpl:`, `defRecoverSubj`,
	} {
		if !strings.Contains(string(js), marker) {
			t.Errorf("app.js 缺少配置读写标记 %s", marker)
		}
	}
}

// TestUIGroupMarkers 回归：节点 / 任务表格的标签列、标签筛选与设置入口必须齐全。
// 任务弹窗在六个页面都有副本，任何一处遗漏都会导致从该页面新建任务时丢失标签。
func TestUIGroupMarkers(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for _, c := range []struct{ page, marker string }{
		{"agents.html", `data-k="group"`},
		{"tasks.html", `data-k="group"`},
		{"overview.html", `data-k="group"`},
	} {
		if !strings.Contains(read(c.page), c.marker) {
			t.Errorf("%s 缺少标签列表头 %s", c.page, c.marker)
		}
	}
	for _, page := range []string{"agents.html", "alerts.html", "incidents.html", "overview.html", "settings.html", "tasks.html"} {
		h := read(page)
		if !strings.Contains(h, `id="tfGroup"`) || !strings.Contains(h, `id="tfGroupList"`) {
			t.Errorf("%s 的任务弹窗缺少标签输入框 / 候选列表", page)
		}
		// 标签候选必须是自定义紧凑下拉（原生 datalist 字号无法调小）
		if !strings.Contains(h, `id="tfGroupList" class="tg-pop"`) {
			t.Errorf("%s 的标签候选列表未使用自定义紧凑下拉 tg-pop", page)
		}
		if strings.Contains(h, `<datalist id="tfGroupList"`) {
			t.Errorf("%s 的标签候选回退为原生 datalist（字号过大）", page)
		}
	}
	if !strings.Contains(read("tasks.html"), `id="bsSetGroup"`) || !strings.Contains(read("tasks.html"), `id="bsGroup"`) {
		t.Error("tasks.html 批量设置弹窗缺少标签设置入口")
	}
	// 批量标签按钮：节点页、任务页、总览页均应有独立入口
	for _, page := range []string{"agents.html", "tasks.html", "overview.html"} {
		if !strings.Contains(read(page), `batchSetGroup(`) {
			t.Errorf("%s 缺少批量设置标签按钮", page)
		}
	}
	// 标签列居中 + 宽度 50px：三处表头均带 ctr 与 50px 约束
	for _, page := range []string{"agents.html", "tasks.html", "overview.html"} {
		h := read(page)
		if !strings.Contains(h, `class="ctr sortable" data-k="group"`) && !strings.Contains(h, `data-k="group" onclick="dashSort('group')"`) {
			t.Errorf("%s 标签列表头未居中", page)
		}
	}
	js := read("app.js")
	for _, marker := range []string{
		`function pgGroupOptions`, `function pgGroupGet`, `function groupCellHtml`,
		`async function editGroupCell`, `async function batchSetGroup`, `function clearSelByCls`,
		`'/api/v1/agent/group'`, `set_group:true`,
		`group: ($('tfGroup')?.value||'').trim()`, `id:'group',label:'标签'`,
		// 标签候选自定义紧凑下拉
		`function buildTagSuggestions`, `function tgRender`, `function tgPick`, `_tagSuggestions`,
		// 标签编辑/批量设置时可选已有标签
		`function collectGroups`, `function askGroup`, `gp-chips`, `const g=await askGroup`, `const g = await askGroup`,
	} {
		if !strings.Contains(js, marker) {
			t.Errorf("app.js 缺少标签逻辑 %s", marker)
		}
	}
	css := read("common.css")
	if !strings.Contains(css, `.ag-group.empty`) {
		t.Error("common.css 缺少标签徽章样式")
	}
	if !strings.Contains(css, `.tg-pop.show`) || !strings.Contains(css, `.tg-pop button`) {
		t.Error("common.css 缺少标签候选紧凑下拉 tg-pop 样式")
	}
	if !strings.Contains(css, `width:50px;padding:2px 3px`) {
		t.Error("common.css 标签徽章应固定宽度 50px 并居中")
	}
	if !strings.Contains(js, `function groupColorVars`) {
		t.Error("app.js 缺少标签配色逻辑 groupColorVars")
	}
	if !strings.Contains(css, `var(--gc-b,var(--border))`) || !strings.Contains(css, `border-radius:3px`) {
		t.Error("common.css 标签徽章应带颜色且圆角收小")
	}
}
