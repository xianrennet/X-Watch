/* X-Watch 网络态势大屏 · 数据 + 地图渲染
   数据：/api/v1/overview（节点/任务/告警） + /api/v1/geo（节点归属地）
   地图：ECharts + 内嵌中国 GeoJSON（含台湾省与九段线） */
(function(){
  'use strict';
  const $ = id => document.getElementById(id);
  const esc = s => String(s==null?'':s).replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  const S = { chart:null, geoLoaded:false, mapMode:'china', nameMapZh:null, worldZoom:1, overview:null, nodes:[], tasks:[], timer:null, loadSeq:0 };
  const MAP_KEY = 'xw_screen_map_mode'; // 地图模式偏好：china / world（默认 china）
  const SLOW_MS = 100; // 平均时延 > 100ms 视为「延迟大」（黄色）
  const isPingType = t => { const v=String(t||'').toLowerCase(); return v==='ping'||v==='ping6'; };

  // ---------- 工具 ----------
  function pad(n){ return n<10?'0'+n:''+n; }
  function fmtTime(ts){ if(!ts) return '--'; const d=new Date(ts); return pad(d.getHours())+':'+pad(d.getMinutes())+':'+pad(d.getSeconds()); }
  function tickClock(){ const d=new Date(); $('scClock').textContent = d.getFullYear()+'-'+pad(d.getMonth()+1)+'-'+pad(d.getDate())+' '+pad(d.getHours())+':'+pad(d.getMinutes())+':'+pad(d.getSeconds()); }
  async function api(path){
    const r = await fetch(path);
    if(r.status===401){ location.href='/login'; throw new Error('未登录'); }
    const j = await r.json().catch(()=>({}));
    if(!r.ok) throw new Error(j.error||('HTTP '+r.status));
    return j;
  }

  // ---------- 数据加载 ----------
  async function load(){
    const seq = ++S.loadSeq;
    try{
      const ov = await api('/api/v1/overview');
      if(seq!==S.loadSeq) return;
      S.overview = ov;
      const agents = ov.agents||[];
      const tasks = ov.tasks||[];

      // 地图定位严格按节点公网 IP：public_ip → public_ip6 → addr 连接来源，绝不用内网互拨 IP。
      // 内网节点（无公网出口）在地图上不落点，但在左侧列表仍显示，避免误定位到错误城市。
      const pubIP = {}; // agent.id -> 用于定位的公网 IP
      const ips = [];
      agents.forEach(a=>{
        const ip = pickPublicIP(a);
        pubIP[a.id] = ip;
        if(ip && !ips.includes(ip)) ips.push(ip);
      });
      // 飞线按 ping 任务、节点到节点：还需要「目标端」IP 的归属地坐标。
      // 目标端来源：① 节点互拨 node:<id> → 该节点自身的公网定位 IP；
      //             ② 外部域名/IP（ping 百度等）→ 探测节点上报的 resolved_ip（实际连接 IP，CDN 下各节点不同）。
      // 这些 IP 与节点 IP 一起批量查本地 ip2region，避免逐个请求。
      tasks.forEach(t=>{
        if(!isPingType(t.type) || t.enabled===false) return;
        const target = String(t.target||'');
        if(target.indexOf('node:')===0){
          const tid = target.slice(5);
          if(tid && !pubIP[tid]){ // 目标节点可能不在 agents（已删除）：找不到定位 IP 则飞线跳过该任务
            const ta = agents.find(a=>a.id===tid);
            const tip = ta ? pickPublicIP(ta) : '';
            if(tip && !ips.includes(tip)) ips.push(tip);
          } else if(pubIP[tid] && !ips.includes(pubIP[tid])){
            ips.push(pubIP[tid]);
          }
          return;
        }
        // 目标本身若是公网 IP（如 ping 223.5.5.5），直接查它的归属地作为终点落点。
        if(isGlobalIP(target) && !ips.includes(target)) ips.push(target);
        (t.probes||[]).forEach(p=>{
          if(p.node_deleted) return;
          // resolved_ip 可能为多个（逗号分隔），全部收集，用作外部目标的实际连接 IP。
          String(p.resolved_ip||'').split(',').forEach(s=>{
            const ip = s.trim().replace(/^\[|\]$/g,'');
            if(ip && !ips.includes(ip)) ips.push(ip);
          });
        });
      });
      let geo = {};
      if(ips.length){
        // 归属地查询严格走本地 ip2region 库（全离线），与「监控设置 → IP 归属库」加载的库一致。
        // 不限制 IP 数量：按每批 100 个分批查询，直到全部查完（避免 URL 过长），合并结果。
        try{
          for(let i=0;i<ips.length;i+=100){
            if(seq!==S.loadSeq) return;
            const part = ips.slice(i,i+100);
            const r = await api('/api/v1/geo?ips='+encodeURIComponent(part.join(',')));
            if(r && typeof r==='object') Object.assign(geo, r);
          }
        }catch(_){ }
      }
      if(seq!==S.loadSeq) return;

      // 组装节点（带坐标）：仅用公网 IP 归属地解析坐标
      S.nodes = agents.map(a=>{
        const ip = pubIP[a.id]||'';
        const text = ip ? (geo[ip]||'') : '';
        const coord = window.XW_geoToCoord(text);
        return { id:a.id, name:a.name||a.hostname||a.id, ip:ip||'', innerIP:a.ip||'', online:!!a.online,
                 group:a.group||'', os:a.os||'', text:text, coord:coord, version:a.version||'',
                 cpu:a.sysinfo&&a.sysinfo.cpu_model||'', uptime:a.sysinfo&&a.sysinfo.uptime_sec||0 };
      });
      // 组装任务（带各节点探测状态）
      // 飞线只画 ping 任务：一个任务由多个执行节点拨测 → 每个「在线且已定位」的执行节点各画一条线到目标，
      // 即一条任务多条线、呈现多节点汇聚到同一目标的效果。每条线的目标端独立解析：
      //   node:互拨→目标节点坐标（所有线指向该节点）；外部目标→该节点本次实际连接 IP(resolved_ip) 归属地，
      //   未命中则回退到目标本身（公网 IP）或任一节点的 resolved_ip 归属地，避免整条任务无线可画。
      S.tasks = tasks.map(t=>{
        const probes = t.probes||[];
        const active = probes.filter(p=>!p.node_deleted && p.has_data);
        const bad = active.some(p=>!p.ok);
        const avg = active.length ? active.reduce((s,p)=>s+(p.avg_ms||0),0)/active.length : 0;
        const type = t.type||'ping';
        const target = String(t.target||'');
        // 外部目标兜底坐标：目标本身是公网 IP 时按其归属地落点
        let fallbackCoord = null, fallbackLabel = '';
        if(isPingType(type) && target.indexOf('node:')!==0 && isGlobalIP(target)){
          const txt = geo[target]||'';
          const c = txt ? window.XW_geoToCoord(txt) : null;
          if(c){ fallbackCoord = c; fallbackLabel = target+(txt?(' · '+txt.replace(/^中国\s*/,'')):''); }
        }
        // node:互拨：所有线共享目标节点坐标
        let meshCoord = null, meshLabel = '';
        if(isPingType(type) && target.indexOf('node:')===0){
          const tn = S.nodes.find(n=>n.id===target.slice(5));
          if(tn && tn.coord){ meshCoord = tn.coord; meshLabel = tn.name; }
        }
        // 每个执行节点一条线（仅 ping、启用任务）
        const lines = [];
        if(isPingType(type) && t.enabled!==false){
          probes.forEach(p=>{
            if(p.node_deleted) return;
            const srcNode = S.nodes.find(n=>n.id===p.agent_id);
            if(!srcNode || !srcNode.online || !srcNode.coord) return;
            let dst = null, dstLabel = '';
            if(meshCoord){ dst = meshCoord; dstLabel = meshLabel; }
            else {
              // 该节点本次实际连接 IP（resolved_ip）→ 归属地落点（CDN 下各节点不同）
              const rips = String(p.resolved_ip||'').split(',').map(s=>s.trim().replace(/^\[|\]$/g,'')).filter(Boolean);
              for(const rip of rips){
                const txt = geo[rip]||'';
                const c = txt ? window.XW_geoToCoord(txt) : null;
                if(c){ dst = c; dstLabel = rip+(txt?(' · '+txt.replace(/^中国\s*/,'')):''); break; }
              }
              if(!dst && fallbackCoord){ dst = fallbackCoord; dstLabel = fallbackLabel; }
            }
            if(!dst) return;
            if(srcNode.coord[0]===dst[0] && srcNode.coord[1]===dst[1]) return; // 同点不画
            const st = !p.has_data ? 'ok' : (!p.ok ? 'bad' : ((p.avg_ms||0)>SLOW_MS ? 'slow' : 'ok'));
            lines.push({ src:srcNode.coord, dst:dst, srcName:srcNode.name, dstLabel:dstLabel, st:st,
                         ms:(p.avg_ms||0), hasData:!!p.has_data, ok:!!p.ok, taskName:t.name||t.id });
          });
          // 若所有节点 resolved_ip 都未命中且目标无兜底坐标，尝试任一节点的 resolved_ip（避免整任务无线）
          if(!lines.length){
            for(const p of active){
              const rips = String(p.resolved_ip||'').split(',').map(s=>s.trim().replace(/^\[|\]$/g,'')).filter(Boolean);
              const rip = rips.find(r=>{ const c=geo[r]?window.XW_geoToCoord(geo[r]):null; return !!c; });
              if(!rip) continue;
              const sn = S.nodes.find(n=>n.id===p.agent_id && n.online && n.coord);
              if(!sn) continue;
              const txt = geo[rip]||'';
              const c = window.XW_geoToCoord(txt);
              if(c && !(c[0]===sn.coord[0] && c[1]===sn.coord[1])){
                lines.push({ src:sn.coord, dst:c, srcName:sn.name, dstLabel:rip+(txt?(' · '+txt.replace(/^中国\s*/,'')):''),
                             st:!p.ok?'bad':((p.avg_ms||0)>SLOW_MS?'slow':'ok'), ms:(p.avg_ms||0), hasData:!!p.has_data,
                             ok:!!p.ok, taskName:t.name||t.id });
              }
            }
          }
        }
        return { id:t.id, name:t.name||t.id, type:type, target:target, alias:String(t.target_alias||'').trim(),
                 // 节点互拨目标用目标节点名显示（而非 node:节点ID）；外部目标为空
                 targetName:meshLabel,
                 interval:t.interval_sec||0,
                 enabled:t.enabled!==false, probes:probes, bad:bad, avg:avg, active:active.length,
                 okCount:active.filter(p=>p.ok).length, lines:lines };
      });
      renderStats();
      renderNodeList();
      renderTaskList();
      renderMap();
      $('scUpdated').textContent = fmtTime(Date.now());
    }catch(e){
      if(seq===S.loadSeq){ $('mapTip').textContent = '加载失败：'+(e.message||e); }
    }
  }
  // 严格公网 IP 判定（IPv4 / IPv6）：内网 / CGNAT / 环回 / 链路本地 / ULA / 组播均不算公网。
  function isGlobalIP(ip){
    ip = String(ip||'').trim().replace(/^\[|\]$/g,'');
    if(!ip) return false;
    if(ip.indexOf(':')>=0){ // IPv6
      const s = ip.toLowerCase();
      if(s==='::1'||s==='::') return false;
      if(/^f[cd]/.test(s)) return false;        // ULA fc00::/7
      if(/^fe[89ab]/.test(s)) return false;     // 链路本地 fe80::/10
      if(/^::ffff:/.test(s)){                   // IPv4-mapped
        const m = s.match(/^::ffff:(\d+\.\d+\.\d+\.\d+)$/);
        return m ? isGlobalIP(m[1]) : false;
      }
      return /^[0-9a-f:]+$/.test(s);
    }
    const m = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(ip);
    if(!m) return false;
    const p = [+m[1],+m[2],+m[3],+m[4]];
    if(p.some(x=>x>255)) return false;
    if(p[0]===0||p[0]===10||p[0]===127) return false;
    if(p[0]===192&&p[1]===168) return false;
    if(p[0]===172&&p[1]>=16&&p[1]<=31) return false;
    if(p[0]===169&&p[1]===254) return false;
    if(p[0]===100&&p[1]>=64&&p[1]<=127) return false; // CGNAT
    if(p[0]===192&&p[1]===0&&p[2]===0) return false;
    if(p[0]===198&&(p[1]===18||p[1]===19)) return false;
    if(p[0]>=224) return false; // 组播 / 保留
    return true;
  }
  // 节点定位 IP：严格只取公网地址，绝不用内网互拨 IP（a.ip）。
  // 优先级：主控观测的公网出口(public_ip) → IPv6 公网出口(public_ip6) → 连接来源地址(addr，去端口)。
  function pickPublicIP(a){
    const candidates = [a.public_ip, a.public_ip6];
    if(a.addr){ // addr 形如 "1.2.3.4:12345" 或 "[2001:db8::1]:12345"
      const ad = String(a.addr).trim();
      if(ad.indexOf('[')===0){ const e=ad.indexOf(']'); if(e>0) candidates.push(ad.slice(1,e)); }
      else { candidates.push(ad.split(':')[0]); }
    }
    for(const ip of candidates){ if(isGlobalIP(ip)) return String(ip).trim(); }
    return '';
  }

  // ---------- 统计卡 ----------
  function renderStats(){
    const on = S.nodes.filter(n=>n.online).length;
    const enTasks = S.tasks.filter(t=>t.enabled).length;
    // 活动告警：最近 10 条告警中的 fail 类型（recover 视为已恢复）
    const recent = (S.overview&&S.overview.alerts||[]).slice(0,10);
    const alerts = recent.filter(a=>a.type==='fail').length;
    const latencies = S.tasks.filter(t=>t.enabled && t.avg>0).map(t=>t.avg);
    const avg = latencies.length ? (latencies.reduce((a,b)=>a+b,0)/latencies.length) : 0;
    $('stNodes').textContent = on;
    $('stNodesSub').textContent = '共 '+S.nodes.length+' 个';
    $('stTasks').textContent = S.tasks.length;
    $('stTasksSub').textContent = '已启用 '+enTasks;
    $('stAlerts').textContent = alerts;
    $('stAvg').textContent = avg ? avg.toFixed(1) : '--';
  }

  // ---------- 左侧节点列表 ----------
  function renderNodeList(){
    const box = $('nodeList');
    if(!S.nodes.length){ box.innerHTML='<div class="sc-empty">暂无节点</div>'; $('nodeCount').textContent='0'; return; }
    const sorted = S.nodes.slice().sort((a,b)=> (b.online-a.online) || a.name.localeCompare(b.name,'zh'));
    box.innerHTML = sorted.map(n=>{
      const st = n.online?'on':'off';
      let loc = '位置未知';
      if(n.text) loc = n.text.replace(/^中国\s*/,'').replace(/\s+/g,' ').slice(0,18);
      else if(!n.ip) loc = '内网节点（无公网出口，地图不落点）';
      const ipShow = n.ip ? n.ip : (n.innerIP||'--');
      return '<div class="sc-item" onclick="XWScreen.focusNode(\''+esc(n.id)+'\')">'
        + '<div class="sc-item-row"><span class="dot '+st+'"></span><span class="sc-item-name" title="'+esc(n.name)+'">'+esc(n.name)+'</span>'
        + '<span class="sc-item-tag '+(n.online?'ok':'off')+'">'+(n.online?'在线':'离线')+'</span></div>'
        + '<div class="sc-item-meta">'+esc(loc)+' · '+esc(ipShow)+'</div></div>';
    }).join('');
    $('nodeCount').textContent = S.nodes.length;
  }

  // ---------- 右侧任务列表 ----------
  function renderTaskList(){
    const box = $('taskList');
    if(!S.tasks.length){ box.innerHTML='<div class="sc-empty">暂无任务</div>'; $('taskCount').textContent='0'; return; }
    const rank = t => !t.enabled?2 : (t.bad?0:1);
    const sorted = S.tasks.slice().sort((a,b)=> rank(a)-rank(b) || a.name.localeCompare(b.name,'zh'));
    box.innerHTML = sorted.map(t=>{
      let cls='ok', label='正常';
      if(!t.enabled){ cls='pau'; label='停用'; }
      else if(t.bad){ cls='bad'; label='异常'; }
      const target = t.target.length>18 ? t.target.slice(0,18)+'…' : t.target;
      const latency = t.avg ? t.avg.toFixed(1)+'ms' : '--';
      return '<div class="sc-item" onclick="XWScreen.focusTask(\''+esc(t.id)+'\')">'
        + '<div class="sc-item-row"><span class="dot '+cls+'"></span><span class="sc-item-name" title="'+esc(t.name)+'">'+esc(t.name)+'</span>'
        + '<span class="sc-item-tag '+cls+'">'+label+'</span></div>'
        + '<div class="sc-item-meta">'+esc(target)+' · '+esc(latency)+' · '+t.okCount+'/'+t.active+' 节点正常</div></div>';
    }).join('');
    $('taskCount').textContent = S.tasks.length;
  }

  // ---------- 地图 ----------
  async function initChart(){
    if(S.chart) return;
    S.chart = echarts.init($('scMap'), null, {renderer:'canvas'});
    // GeoJSON 走主控静态资源（同一来源、全离线，无在线地图/key）
    // 中国地图与世界地图同时注册，切换时只改 geo.map，风格（配色/光点/飞线）完全一致。
    // country-name-zh.json：国家英文名→中文名映射，全球地图标签/悬浮全部显示中文。
    const [chinaJson, worldJson, nameMapZh] = await Promise.all([
      fetch('/vendor/china.json').then(r=>r.json()),
      fetch('/vendor/world.json').then(r=>r.json()),
      fetch('/vendor/country-name-zh.json').then(r=>r.json())
    ]);
    echarts.registerMap('china', chinaJson);
    echarts.registerMap('world', worldJson);
    S.nameMapZh = nameMapZh;
    S.geoLoaded = true;
    S.chart.on('click', p=>{
      if(p.data && p.data.xwType==='node') showNode(p.data.id);
      else if(p.data && p.data.xwType==='task') showTask(p.data.id);
    });
    window.addEventListener('resize', ()=>{ if(!S.chart) return; S.chart.resize(); if(S.mapMode==='world'){ S.worldZoom=calcWorldZoom(); S.chart.setOption({geo:{zoom:S.worldZoom}}); } });
    // 全屏切换时重绘
    document.addEventListener('fullscreenchange', ()=>{ setTimeout(()=>{ if(!S.chart) return; S.chart.resize(); if(S.mapMode==='world'){ S.worldZoom=calcWorldZoom(); S.chart.setOption({geo:{zoom:S.worldZoom}}); } },120); });
  }

  const PALETTE = ['#0e2a4a','#103357','#123f63','#15496e','#183f64','#1b4d72','#123a5c','#16456b','#1a5278','#1f5a80'];
  // 全球地图按容器宽度铺满的缩放倍数（world.json 宽高比约 2.58:1）
  function calcWorldZoom(){
    const el = S.chart ? S.chart.getDom() : null;
    const cw = (el&&el.clientWidth)||1200, ch = (el&&el.clientHeight)||600;
    return Math.min(3, Math.max(1, cw/(0.96*Math.min(cw,ch))));
  }
  // 全球地图只显示前 10 大国的国名（面积排行），其余国家标签留空，避免过密；
  // 悬停任意国家仍会高亮并显示其中文名。
  const WORLD_TOP_COUNTRIES = new Set(['俄罗斯','加拿大','中国','美国','巴西','澳大利亚','印度','阿根廷','哈萨克斯坦','阿尔及利亚']);
  function renderMap(){
    if(!S.chart || !S.geoLoaded) return;
    if(S.mapMode==='world') S.worldZoom = calcWorldZoom();
    const located = S.nodes.filter(n=>n.coord);

    // 飞线：严格按监测任务——只画 ping 任务；一个任务由多个执行节点拨测 → 每个节点各一条线到目标，
    // 呈现多节点汇聚到同一目标（如 ping 223.5.5.5）。线状态按该节点该次探测：红失败 / 黄延迟>100ms / 绿正常。
    // ECharts lines 的 coords 必须是 [[lng,lat],[lng,lat]] 坐标数组，不能是对象。
    const lineGroups = { ok:[], slow:[], bad:[] };
    S.tasks.forEach(t=>{
      if(!isPingType(t.type) || t.enabled===false) return;
      (t.lines||[]).forEach(l=>{
        lineGroups[l.st].push({ coords:[l.src, l.dst], name:l.srcName+' → '+(l.dstLabel||t.name), line:{...l, task:t} });
      });
    });
    // 三组飞线：正常绿 / 延迟黄 / 失败红，线体与流动光点同色系；trailLength:0 去拖尾
    const lineSeries = [
      { st:'ok',   line:'#15803d', dot:'#22c55e' },
      { st:'slow', line:'#a16207', dot:'#f59e0b' },
      { st:'bad',  line:'#b91c1c', dot:'#ef4444' }
    ].map(g=>({
      type:'lines', coordinateSystem:'geo', z:2, silent:false,
      effect:{ show:true, period:5, trailLength:0, symbol:'circle', symbolSize:4, color:g.dot },
      lineStyle:{ color:g.line, width:1.2, opacity:.5, curveness:.22 },
      data:lineGroups[g.st]
    }));

    // 节点光点：在线青色、有异常任务红色、离线灰色。任务状态通过节点光点颜色体现，
    // 不在地图上单独撒任务点（任务目标无真实坐标，撒点会误导）。
    // 节点光点颜色只反映在线状态：在线绿、离线红；任务失败不再改变节点颜色（仅飞线着色）。
    const nodePts = located.map(n=>{
      return { name:n.name, value:[n.coord[0],n.coord[1], n.online?0:1],
               xwType:'node', id:n.id, node:n,
               itemStyle:{ color: n.online?'#22c55e':'#ef4444' } };
    });
    // 飞线终点目标点：显示「目标别名」；别名留空则显示该任务的目标地址。
    // CDN 场景：同一 ping 任务各节点 resolved_ip 不同 → 多个落点多个目标点，全部共用任务别名。
    // 按坐标+显示名去重；同落点（多 IP 归属地相同）聚合实际连接 IP 到同一点，tooltip 中可区分。
    const targetPts = [];
    const seenTarget = {};
    // 节点坐标集合：目标点若落在某节点上（典型是节点互拨任务），其别名标签会与白色节点名重叠。
    // 这类目标点只保留节点名，隐藏别名文字（菱形与 hover 详情仍保留）。
    const nodeCoordKeys = {};
    located.forEach(n=>{ nodeCoordKeys[n.coord[0].toFixed(3)+','+n.coord[1].toFixed(3)] = 1; });
    S.tasks.forEach(t=>{
      if(!isPingType(t.type) || t.enabled===false) return;
      // 显示名优先级：别名 > 互拨目标节点名 > 目标地址（避免 node:节点ID 直接上屏）
      const label = String(t.alias||'').trim() || String(t.targetName||'').trim() || String(t.target||'').trim();
      if(!label) return;
      (t.lines||[]).forEach(l=>{
        const key = l.dst[0].toFixed(3)+','+l.dst[1].toFixed(3)+'|'+label;
        const ipLabel = String(l.dstLabel||'').trim();
        if(seenTarget[key]){
          // 同落点：共用别名，但记录全部实际连接 IP，hover 可看到每个 CDN 节点解析出的 IP
          const pt = seenTarget[key];
          if(ipLabel && pt.dstLabels.indexOf(ipLabel)<0) pt.dstLabels.push(ipLabel);
          return;
        }
        // 目标落点与某节点重合（节点互拨）时隐藏别名文字，避免与节点名重叠；菱形/hover 保留。
        const hideLabel = !!nodeCoordKeys[l.dst[0].toFixed(3)+','+l.dst[1].toFixed(3)];
        const pt = { name:label, value:[l.dst[0],l.dst[1]], xwType:'target', alias:label, hideLabel:hideLabel,
                     target:t.targetName||t.target, taskName:t.name, dstLabels:ipLabel?[ipLabel]:[],
                     itemStyle:{ color:'#fbbf24' } };
        seenTarget[key] = pt;
        targetPts.push(pt);
      });
    });
    // 省会城市参照点：小灰点 + 小字城市名，作为空间参照，不参与交互
    const capitals = [];
    const capMap = window.XW_PROVINCE_CAPITAL||{};
    const seen = {};
    Object.keys(capMap).forEach(p=>{
      const name = capMap[p];
      if(seen[name] || !window.XW_CITIES[name]) return;
      seen[name] = 1;
      capitals.push({ name:name, value:window.XW_CITIES[name] });
    });

    const option = {
      backgroundColor:'transparent',
      tooltip:{ trigger:'item', className:'sc-tip', formatter:p=>{
        if(p.data && p.data.xwType==='node'){
          const n=p.data.node;
          return '<b>'+esc(n.name)+'</b> <span style="color:'+(n.online?'#22c55e':'#ef4444')+'">'+(n.online?'● 在线':'● 离线')+'</span>'
            +'<div class="row"><span>位置</span><span>'+esc(n.text||(n.ip?'归属地未知':'内网节点，未定位'))+'</span></div>'
            +'<div class="row"><span>公网IP</span><span>'+esc(n.ip||'无')+'</span></div>'
            +(n.innerIP?'<div class="row"><span>内网IP</span><span>'+esc(n.innerIP)+'</span></div>':'')
            +'<div class="row"><span>系统</span><span>'+esc(n.os||'--')+'</span></div>'
            +'<div class="row"><span>标签</span><span>'+esc(n.group||'无标签')+'</span></div>';
        }
        // 飞线终点目标点：显示别名（节点名称）与真实目标地址；同别名多落点时列出各节点实际解析 IP
        if(p.data && p.data.xwType==='target'){
          const ips=p.data.dstLabels||[];
          return '<b>'+esc(p.data.alias||p.name)+'</b> <span style="color:#fbbf24">◆ 目标</span>'
            +'<div class="row"><span>目标地址</span><span>'+esc(p.data.target||'--')+'</span></div>'
            +(ips.length?'<div class="row"><span>解析IP</span><span>'+esc(ips.join('、'))+'</span></div>':'')
            +'<div class="row"><span>任务</span><span>'+esc(p.data.taskName||'--')+'</span></div>';
        }
        // 飞线：一条线对应「某执行节点 → 目标」，hover 展示该节点的状态与实际目标 IP
        if(p.data && p.data.line){
          const l=p.data.line, t=l.task;
          const st=!l.hasData?'无数据':(l.ok?'正常':'异常');
          const color=!l.hasData?'#94a3b8':(l.ok?'#22c55e':'#ef4444');
          return '<b>'+esc(t?t.name:l.taskName)+'</b> <span style="color:'+color+'">● '+st+'</span>'
            +'<div class="row"><span>起点</span><span>'+esc(l.srcName||'--')+'</span></div>'
            +'<div class="row"><span>目标</span><span>'+esc(l.dstLabel||t.target||'--')+'</span></div>'
            +'<div class="row"><span>时延</span><span>'+(l.hasData?l.ms.toFixed(1)+'ms':'--')+'</span></div>';
        }
        return esc(p.name||'');
      }},
      geo:{
        // 中国/全球切换：仅换底图与视野，配色/光点/飞线风格完全一致
        // nameMap：全球模式下国家名全部转中文（含中国台湾等规范称谓）
        map: S.mapMode==='world' ? 'world' : 'china', roam:true,
        zoom: S.mapMode==='world' ? S.worldZoom : 1.18,
        layoutCenter:['50%', S.mapMode==='world'?'55%':'58%'], layoutSize:'96%',
        ...(S.mapMode==='world' && S.nameMapZh ? { nameMap:S.nameMapZh } : {}),
        itemStyle:{ areaColor:'#0d2b4d', borderColor:'rgba(56,189,248,.45)', borderWidth:.8 },
        label:{ show:true, color:'#8fb3d9', fontSize:10, textShadowBlur:4, textShadowColor:'#04121f',
                formatter:p=>{
                  const n = String(p.name||'');
                  if(!n) return '';
                  if(S.mapMode==='world') return WORLD_TOP_COUNTRIES.has(n) ? n : '';
                  if(n.indexOf('JD')>=0) return '';
                  return n.replace(/(省|市|自治区|特别行政区|壮族|回族|维吾尔|自治区)/g,'');
                } },
        emphasis:{ itemStyle:{ areaColor:'#1a4b7a' }, label:{ show:true, color:'#e6f4ff', fontWeight:'bold' } },
        select:{ disabled:true }
      },
      series:[
        ...lineSeries,
        // 省会参照点只在中国地图显示（全球模式下它们会挤在亚洲一角，失去参照意义）
        ...(S.mapMode==='world' ? [] : [{ type:'scatter', coordinateSystem:'geo', z:2, silent:true, symbolSize:3.5, data:capitals,
          itemStyle:{ color:'rgba(150,180,215,.85)', shadowBlur:5, shadowColor:'rgba(34,211,238,.5)' } }]),
        // 目标别名点：菱形金色，label 显示别名（节点名称），hover 看真实目标地址
        { type:'scatter', coordinateSystem:'geo', z:5, symbol:'diamond', symbolSize:11, data:targetPts,
          itemStyle:{ color:'#fbbf24', shadowBlur:8, shadowColor:'rgba(251,191,36,.7)' },
          labelLayout:{ moveOverlap:'shiftY' },
          label:{ show:true, position:'top', distance:5, color:'#ffe6a8', fontSize:11, fontWeight:600,
                  textShadowBlur:4, textShadowColor:'#04121f',
                  // 与节点重合的目标点（节点互拨）隐藏别名文字，只显示白色节点名；菱形与 hover 详情保留。
                  formatter:p=>{ const d=p.data||{}; return d.hideLabel ? '' : String(d.alias||p.name||d.target||''); } } },
        { type:'effectScatter', coordinateSystem:'geo', z:4, rippleEffect:{ brushType:'stroke', scale:3.2, period:3.5 },
          symbolSize:9, data:nodePts.map(d=>({...d,symbolSize:d.value[2]>0?12:9})),
          labelLayout:{ moveOverlap:'shiftY' },
          label:{ show:true, position:'top', distance:5, color:'#cfe6ff', fontSize:10, fontWeight:600,
                  textShadowBlur:4, textShadowColor:'#04121f',
                  formatter:p=>{ const s=String(p.name||''); return s.length>10?s.slice(0,10)+'…':s; } } }
      ]
    };
    S.chart.setOption(option, true);
    // 底部说明文字不再显示（用户要求）；仅保留异常时的错误提示。
    $('mapTip').textContent = '';
  }
  function hash(s){ let h=0; for(let i=0;i<String(s).length;i++){ h=(h*31+String(s).charCodeAt(i))|0; } return Math.abs(h); }

  // ---------- 交互 ----------
  function showNode(id){
    const n = S.nodes.find(x=>x.id===id); if(!n) return;
    const tasks = S.tasks.filter(t=>t.probes.some(p=>p.agent_id===id));
    const rows = tasks.map(t=>[t.name, !t.enabled?'停用':(t.bad?'异常':'正常')]);
    $('modalTitle').textContent = n.name;
    $('modalBody').innerHTML = kv([
      ['状态', n.online?'在线':'离线'],['标签', n.group||'无标签'],
      ['位置', n.text||(n.ip?'归属地未知':'内网节点，未定位')],
      ['公网IP', n.ip||'无'],['内网IP', n.innerIP||'--'],
      ['系统', n.os||'--'],['版本', n.version||'--'],
      ['CPU', n.cpu||'--']
    ]) + (tasks.length
      ? '<div style="margin-top:8px;color:#7d92b5;font-size:11px">关联任务（'+tasks.length+'）</div>' + kv(rows)
      : '<div class="kv"><span>关联任务</span><span>无</span></div>');
    $('scModal').classList.add('show');
  }
  function showTask(id){
    const t = S.tasks.find(x=>x.id===id); if(!t) return;
    const rows = t.probes.filter(p=>!p.node_deleted).map(p=>{
      const n = S.nodes.find(x=>x.id===p.agent_id);
      return [n?n.name:p.agent_id, p.has_data?(p.ok?((p.avg_ms||0).toFixed(1)+'ms'):'异常'):'无数据'];
    });
    $('modalTitle').textContent = t.name;
    $('modalBody').innerHTML = kv([['状态',!t.enabled?'停用':(t.bad?'异常':'正常')],['目标',t.target],['类型',t.type.toUpperCase()],['间隔',t.interval+'s']].concat(rows));
    $('scModal').classList.add('show');
  }
  function kv(pairs){ return pairs.map(p=>'<div class="kv"><span>'+esc(p[0])+'</span><span>'+esc(p[1])+'</span></div>').join(''); }
  window.closeModal = function(){ $('scModal').classList.remove('show'); };

  window.scMapZoom = function(d){ if(S.chart) S.chart.dispatchAction({type:'geoRoam',zoom:d}); };
  window.scMapReset = function(){ if(!S.chart) return; if(S.mapMode==='world') S.worldZoom = calcWorldZoom(); S.chart.setOption({geo:{zoom:(S.mapMode==='world'?S.worldZoom:1.18),center:null}}); };
  // 中国/全球地图切换：默认中国，偏好记忆到 localStorage；仅重绘地图不改数据
  window.setMapMode = function(mode){
    mode = (mode==='world') ? 'world' : 'china';
    if(mode===S.mapMode) return;
    S.mapMode = mode;
    try{ localStorage.setItem(MAP_KEY, mode); }catch(_){ }
    document.querySelectorAll('#scMapSwitch button').forEach(b=>b.classList.toggle('on', b.dataset.map===mode));
    renderMap();
  };
  // 整页全屏：等同浏览器 F11（铺满屏幕、隐藏地址栏），不再单独给地图做元素全屏。
  // JS 安全限制无法真正触发 F11 快捷键，改用 Fullscreen API 对整个文档全屏，效果一致。
  window.toggleFullscreen = function(){
    const el = document.documentElement;
    if(!document.fullscreenElement){
      (el.requestFullscreen||el.webkitRequestFullscreen||el.msRequestFullscreen||function(){}).call(el);
    }else{
      (document.exitFullscreen||document.webkitExitFullscreen||document.msExitFullscreen||function(){}).call(document);
    }
  };
  document.addEventListener('fullscreenchange', ()=>{
    $('scFullBtn').classList.toggle('on', !!document.fullscreenElement);
    $('scFullBtn').textContent = document.fullscreenElement?'⛶ 退出全屏':'⛶ 全屏';
  });

  // ---------- 自动刷新间隔 ----------
  const REFRESH_KEY = 'xw_screen_refresh_sec';
  function applyRefreshTimer(sec){
    if(S.timer){ clearInterval(S.timer); S.timer = null; }
    if(sec > 0) S.timer = setInterval(load, sec*1000);
  }
  // 顶部下拉切换：0=暂停；记忆到 localStorage，下次打开大屏沿用
  window.setRefreshInterval = function(){
    const sel = $('scRefreshSel');
    const sec = sel ? Math.max(0, parseInt(sel.value,10)||0) : 15;
    applyRefreshTimer(sec);
    try{ localStorage.setItem(REFRESH_KEY, String(sec)); }catch(_){ }
  };

  // 对外暴露给列表点击
  window.XWScreen = {
    focusNode: showNode,
    focusTask: showTask,
    refresh: load
  };

  // ---------- 启动 ----------
  tickClock(); setInterval(tickClock, 1000);
  // 恢复上次地图模式（默认中国），按钮高亮同步
  (function initMapMode(){
    let mode = 'china';
    try{ const v = localStorage.getItem(MAP_KEY); if(v==='world'||v==='china') mode=v; }catch(_){ }
    S.mapMode = mode;
    document.querySelectorAll('#scMapSwitch button').forEach(b=>b.classList.toggle('on', b.dataset.map===mode));
  })();
  initChart().then(load).catch(e=>{ $('mapTip').textContent='地图组件加载失败：'+(e.message||e); });
  // 恢复上次选择的刷新间隔（选项不存在时回落 15 秒）
  (function initRefresh(){
    let sec = 15;
    try{ const v = localStorage.getItem(REFRESH_KEY); if(v!==null) sec = Math.max(0, parseInt(v,10)||0); }catch(_){ }
    const sel = $('scRefreshSel');
    if(sel){
      if(!sel.querySelector('option[value="'+sec+'"]')) sec = 15;
      sel.value = String(sec);
    }
    applyRefreshTimer(sec);
  })();
})();
