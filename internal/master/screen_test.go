package master

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestScreenUIFilesRegistered 大屏页面与资源必须在 UI 白名单中，否则主控 404。
func TestScreenUIFilesRegistered(t *testing.T) {
	for _, p := range []string{
		"/screen.html", "/screen.css", "/screen.js", "/screen-cities.js",
		"/vendor/echarts.min.js", "/vendor/china.json", "/vendor/world.json", "/vendor/country-name-zh.json",
	} {
		if _, ok := uiFiles[p]; !ok {
			t.Errorf("uiFiles 缺少大屏资源 %s", p)
		}
	}
	// JSON 资源需要正确 MIME，否则浏览器可能拒绝解析
	if !strings.Contains(readWebGo("server.go"), `strings.HasSuffix(name, ".json")`) {
		t.Error("server.go 缺少 .json 的 Content-Type 处理")
	}
}

// TestScreenAssetsMarkers 大屏前端必须具备地图、全屏、状态面板与合规地图数据。
func TestScreenAssetsMarkers(t *testing.T) {
	rd := func(name string) string {
		b, err := os.ReadFile(filepath.Join("..", "..", "cmd", "master", "web", name))
		if err != nil {
			t.Fatalf("读取 %s 失败: %v", name, err)
		}
		return string(b)
	}
	html := rd("screen.html")
	for _, m := range []string{
		`/vendor/echarts.min.js`, `/screen.js`, `/screen-cities.js`,
		`id="scMap"`, `toggleFullscreen()`, `id="nodeList"`, `id="taskList"`,
		// 中国/全球地图切换（默认中国）
		`id="scMapSwitch"`, `setMapMode('china')`, `setMapMode('world')`,
	} {
		if !strings.Contains(html, m) {
			t.Errorf("screen.html 缺少 %s", m)
		}
	}
	js := rd("screen.js")
	for _, m := range []string{
		`/api/v1/overview`, `/api/v1/geo`, `/vendor/china.json`, `/vendor/world.json`, `/vendor/country-name-zh.json`,
		`echarts.registerMap('china'`, `echarts.registerMap('world'`, `effectScatter`, `type:'lines'`,
		// 全球地图：国家名中文映射 + 按容器宽度铺满的缩放 + 只显示前 10 大国国名
		`S.nameMapZh`, `nameMap:S.nameMapZh`, `function calcWorldZoom`, `S.worldZoom`,
		`WORLD_TOP_COUNTRIES`, `'哈萨克斯坦'`, `'阿尔及利亚'`,
		// 归属地查询不限制 IP 数量：前端分批 100 个查完，标签用错开而非隐藏（避免全部消失）
		`i+=100`, `ips.slice(i,i+100)`, `labelLayout:{ moveOverlap:'shiftY' }`,
		// 地图切换：默认 china、模式记忆、仅重绘不改数据
		`mapMode:'china'`, `window.setMapMode`, `MAP_KEY`, `S.mapMode==='world' ? 'world' : 'china'`,
		`requestFullscreen`, `XW_geoToCoord`,
		// 定位严格按公网 IP：绝不回退到内网互拨 IP（a.ip），支持 IPv6 出口与来源地址兜底
		`function isGlobalIP`, `function pickPublicIP`, `a.public_ip6`, `const text = ip ? (geo[ip]||'') : ''`,
		// 自动刷新间隔可选 + 记忆偏好；飞线拖尾已关闭（trailLength:0）
		`window.setRefreshInterval`, `applyRefreshTimer`, `REFRESH_KEY`, `setInterval(load, sec*1000)`,
		`trailLength:0`,
		// 飞线按状态着色：正常绿 / 延迟黄 / 失败红（分组 series）
		`const SLOW_MS = 100`, `const lineGroups = { ok:[], slow:[], bad:[] }`,
		`{ st:'ok',   line:'#15803d', dot:'#22c55e' }`,
		`{ st:'slow', line:'#a16207', dot:'#f59e0b' }`,
		`{ st:'bad',  line:'#b91c1c', dot:'#ef4444' }`, `...lineSeries`,
		// 飞线严格按 ping 监测任务：一个任务多个执行节点 → 每个节点各一条线，只画 ping，外部目标按该节点实际连接 IP 定位
		`const isPingType`, `v==='ping'||v==='ping6'`, `if(!isPingType(t.type) || t.enabled===false) return;`,
		`p.resolved_ip`, `target.indexOf('node:')===0`, `const lines = [];`, `probes.forEach(p=>{`,
		`(t.lines||[]).forEach(l=>{`, `lineGroups[l.st].push`, `p.data.line`,
		// 目标别名：大屏飞线终点显示别名，别名留空回退为任务目标地址
		`t.target_alias`, `xwType:'target'`, `const targetPts = [];`, `seenTarget`, `symbol:'diamond'`,
		`String(t.alias||'').trim() || String(t.targetName||'').trim() || String(t.target||'').trim()`,
		`dstLabels:ipLabel?[ipLabel]:[]`, `pt.dstLabels.indexOf(ipLabel)<0`, `esc(ips.join('、'))`,
		`d.hideLabel ? '' : String(d.alias||p.name||d.target||'')`, `nodeCoordKeys`, `hideLabel:hideLabel`, `targetName:meshLabel`, `t.targetName||t.target`,
		// 节点光点颜色只看在线：在线绿、离线红，不再按任务失败着色
		`n.online?'#22c55e':'#ef4444'`,
	} {
		if !strings.Contains(js, m) {
			t.Errorf("screen.js 缺少 %s", m)
		}
	}
	// 回归：飞线不得再退回「在线节点两两连线」（与监测任务无关、线数爆炸）
	if strings.Contains(js, `for(let j=i+1;j<onNodes.length;j++)`) || strings.Contains(js, `在线节点两两连线`) {
		t.Error("screen.js 飞线退回节点两两连线逻辑，应按 ping 任务一条任务一条线")
	}
	if !strings.Contains(html, `id="scRefreshSel"`) || !strings.Contains(html, `onchange="setRefreshInterval()"`) {
		t.Error("screen.html 缺少自动刷新间隔选择控件")
	}
	if !strings.Contains(rd("screen.css"), `.sc-refresh select`) {
		t.Error("screen.css 缺少刷新选择控件样式")
	}
	// 回归：旧的「内网 IP 兜底定位」写法不得再出现（它会把节点错定位到内网归属/无法定位）
	if strings.Contains(js, `isPub(a.public_ip)?a.public_ip`) || strings.Contains(js, `(a.public_ip||a.ip)`) {
		t.Error("screen.js 仍存在用内网 IP 兜底定位的错误逻辑")
	}
	// 回归：飞线拖尾不得恢复为长尾迹（多条飞线尾迹叠加形成大片扇形条纹）
	if strings.Contains(js, `trailLength:.4`) {
		t.Error("screen.js 飞线拖尾被恢复为长尾迹")
	}
	// 回归：节点光点颜色不得再按任务失败着色（bad?'#ef4444':'#22d3ee'）
	if strings.Contains(js, `bad?'#ef4444':'#22d3ee'`) {
		t.Error("screen.js 节点光点仍按任务失败着色，应只看在线状态：在线绿、离线红")
	}
	// 合规：地图数据必须含台湾省与九段线（100000_JD）
	cities := rd("screen-cities.js")
	if !strings.Contains(cities, `'台北'`) || !strings.Contains(cities, `XW_PROVINCE_CAPITAL`) {
		t.Error("screen-cities.js 缺少台湾/省会坐标映射")
	}
	geo, err := os.ReadFile(filepath.Join("..", "..", "cmd", "master", "web", "vendor", "china.json"))
	if err != nil {
		t.Fatalf("读取 china.json 失败: %v", err)
	}
	g := string(geo)
	if !strings.Contains(g, "台湾省") || !strings.Contains(g, "100000_JD") {
		t.Error("china.json 缺少台湾省或九段线，不符合地图合规要求")
	}
	// 全球坐标表：含海外国家/城市，且香港/台湾/澳门不在世界表中单列（作为中国的一部分）
	if !strings.Contains(cities, `XW_WORLD_PLACES`) || !strings.Contains(cities, `'美国'`) || !strings.Contains(cities, `'东京'`) {
		t.Error("screen-cities.js 缺少全球坐标表 XW_WORLD_PLACES")
	}
	// ip2region 海外归属地返回英文（如 "United States California Google LLC"），必须有英文坐标表与优先级解析
	if !strings.Contains(cities, `XW_WORLD_EN`) || !strings.Contains(cities, `'united states'`) ||
		!strings.Contains(cities, `'california'`) || !strings.Contains(cities, `window.XW_geoToCoord`) {
		t.Error("screen-cities.js 缺少英文地名坐标表 XW_WORLD_EN")
	}
	// 世界地图 GeoJSON 必须离线内置，且能被 ECharts 注册（FeatureCollection + China）
	world, err := os.ReadFile(filepath.Join("..", "..", "cmd", "master", "web", "vendor", "world.json"))
	if err != nil {
		t.Fatalf("读取 world.json 失败: %v", err)
	}
	w := string(world)
	if !strings.Contains(w, `"FeatureCollection"`) || !strings.Contains(w, `"China"`) {
		t.Error("world.json 不是有效世界地图 GeoJSON（缺 FeatureCollection / China）")
	}
	// 国家名中文映射必须离线内置，且中国相关称谓符合规范
	zh, err := os.ReadFile(filepath.Join("..", "..", "cmd", "master", "web", "vendor", "country-name-zh.json"))
	if err != nil {
		t.Fatalf("读取 country-name-zh.json 失败: %v", err)
	}
	z := string(zh)
	if !strings.Contains(z, `"China": "中国"`) {
		t.Error("country-name-zh.json 缺少 China→中国 映射")
	}
	if !strings.Contains(z, `"Taiwan": "中国台湾"`) {
		t.Error("country-name-zh.json 台湾称谓不符合规范（应为中国台湾）")
	}
}

// TestScreenNavEntry 所有业务页导航必须包含大屏入口。
func TestScreenNavEntry(t *testing.T) {
	for _, p := range []string{"overview.html", "agents.html", "tasks.html", "incidents.html", "alerts.html", "settings.html", "logs.html", "about.html"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "cmd", "master", "web", p))
		if err != nil {
			t.Fatalf("读取 %s 失败: %v", p, err)
		}
		if !strings.Contains(string(b), `href="/screen.html"`) {
			t.Errorf("%s 导航缺少大屏入口", p)
		}
	}
}

func readWebGo(name string) string {
	b, err := os.ReadFile(name)
	if err != nil {
		return ""
	}
	return string(b)
}
