/* 导航的每个入口都是独立 HTML 文档：本页只加载 / 只渲染自己的数据。
   任一页面渲染卡住时被限制在该文档内，其它页面仍可从地址栏或直接访问打开。 */
const PAGE = document.body.dataset.page || 'dash';
const NEED_OVERVIEW = (PAGE==='dash'||PAGE==='agents'||PAGE==='tasks');
/* 版本号由主控输出页面时注入，避免硬编码后升级仍显示旧值 */
const XW_VER = (window.XW_VERSION||'').indexOf('{{')<0 ? (window.XW_VERSION||'') : '';
document.querySelectorAll('.js-ver').forEach(el=>{ if(XW_VER) el.textContent='v'+XW_VER; });
let G = {agents:[],tasks:[],overview:null,token:'',adminUser:''};
const $ = id => document.getElementById(id);
const esc = s => (s??'').toString().replace(/[&<>"]/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;'}[c]));

/* ===== 通用客户端分页：每页 10/20/30/50/100 可选，可翻页，带统计 =====
   各列表页把「排序后的全量行」交给 pgRender(key, allRows, rowHtmlFn, opt)，
   本组件负责切片、渲染当前页 tbody、生成统计与翻页栏。翻页/改每页条数只重绘当前页。 */
const PG_SIZES=[10,20,30,50,100];
/* 每页条数是全局偏好：任意列表页选定后写入 localStorage，所有页面（含刷新/重新打开）沿用。 */
const PG_SIZE_KEY='xw_page_size';
function pgSavedSize(){
  try{
    const v=parseInt(localStorage.getItem(PG_SIZE_KEY),10);
    if(PG_SIZES.indexOf(v)>=0) return v;
  }catch(e){}
  return 0;
}
function pgSaveSize(n){
  try{ localStorage.setItem(PG_SIZE_KEY,String(n)); }catch(e){}
}
const PGS={}; // key -> {page,size,all,rowHtml,tbody,bar,empty,colspan,after}
function pgState(key,defSize){
  if(!PGS[key]){
    const saved=pgSavedSize();
    PGS[key]={page:1,size:saved||defSize||20,raw:[],all:[],rowHtml:null,tbody:'',bar:'',empty:'',colspan:1,after:null,customDraw:null,lf:null};
  }
  return PGS[key];
}
function pgRender(key,allRows,rowHtmlFn,opt){
  const st=pgState(key,defSizeOf(opt));
  opt=opt||{};
  st.raw=allRows||[];        // 未筛选全量
  st.all=pgApplyFilter(st);  // 筛选后参与分页
  if(rowHtmlFn) st.rowHtml=rowHtmlFn;
  if(opt.tbody) st.tbody=opt.tbody;
  if(opt.bar) st.bar=opt.bar;
  if(opt.filterBar){ st.filterBar=opt.filterBar; pgDrawFilterBar(key); }
  if(opt.empty!=null) st.empty=opt.empty;
  if(opt.colspan) st.colspan=opt.colspan;
  if(opt.after!==undefined) st.after=opt.after;
  if(opt.customDraw!==undefined) st.customDraw=opt.customDraw;
  if(opt.resetPage) st.page=1; // 筛选/排序变化时可强制回第一页
  const pages=Math.max(1,Math.ceil(st.all.length/st.size));
  if(st.page>pages) st.page=pages;
  if(st.page<1) st.page=1;
  drawPg(key);
}
function defSizeOf(opt){ return (opt&&opt.defSize)||20; }

/* ===== 通用列表筛选：搜索框 + 若干下拉筛选，与分页共用筛选后结果 =====
   各页在 pgRender 前调用 pgFilter(key,cfg) 注册/更新配置：
   cfg.text(row) -> 用于关键词匹配的字符串；cfg.filters=[{id,label,options:[{v,t}],get(row)}]
   筛选状态存在 PGS[key].lf.q（关键词）与 .lf.sel[id]（各下拉值），页面刷新不丢失（同一文档内）。 */
function pgFilter(key,cfg){
  const st=pgState(key);
  if(!st.lf) st.lf={cfg:null,q:'',sel:{}};
  st.lf.cfg=cfg;
  // 清掉已不存在的筛选项值
  const ids=(cfg&&cfg.filters||[]).map(f=>f.id);
  Object.keys(st.lf.sel).forEach(k=>{ if(ids.indexOf(k)<0) delete st.lf.sel[k]; });
  pgDrawFilterBar(key);
}
function pgApplyFilter(st){
  const lf=st.lf, cfg=lf&&lf.cfg;
  let rows=st.raw||[];
  if(!cfg) return rows;
  const q=(lf.q||'').trim().toLowerCase();
  if(q && typeof cfg.text==='function'){
    rows=rows.filter(r=>String(cfg.text(r)??'').toLowerCase().indexOf(q)>=0);
  }
  (cfg.filters||[]).forEach(f=>{
    const v=lf.sel[f.id];
    if(v && v!=='__all__' && typeof f.get==='function'){
      rows=rows.filter(r=>String(f.get(r))===v);
    }
  });
  return rows;
}
function pgDrawFilterBar(key,force){
  const st=PGS[key]; if(!st||!st.lf||!st.lf.cfg) return;
  const bar=$(st.filterBar||''); if(!bar) return;
  const cfg=st.lf.cfg, lf=st.lf;
  // 已渲染且筛选值未变则不重建，避免轮询刷新打断正在输入的搜索框
  const oldQ=bar.querySelector('.pg-search');
  if(force!==true && oldQ && oldQ.value===(lf.q||'')) return;
  const q=lf.q||'';
  let html=`<input type="text" class="pg-search" value="${esc(q)}" placeholder="${esc(cfg.placeholder||'搜索…')}" oninput="pgOnSearch('${key}',this.value)" title="输入关键词筛选当前列表">`;
  (cfg.filters||[]).forEach(f=>{
    const cur=lf.sel[f.id]||'__all__';
    const opts=(f.options||[]).map(o=>`<option value="${esc(o.v)}"${o.v===cur?' selected':''}>${esc(o.t)}</option>`).join('');
    html+=`<select class="pg-fsel" onchange="pgOnSel('${key}','${f.id}',this.value)" title="${esc(f.label)}">${opts}</select>`;
  });
  html+=`<button class="pg-fclear" onclick="pgClearFilter('${key}')" title="清空搜索与筛选">清空筛选</button>`;
  // 刷新控件组（靠右，全局记住）：当前档合并进选项文案，手动刷新按钮放右侧
  html+=`<span class="ar-wrap">`
    +`<select class="ar-sel" onchange="setAutoRefresh(this.value)" title="页面自动刷新间隔（记住选择）">`
    +`<option value="5"${AUTO_REFRESH_SEC===5?' selected':''}>自动刷新/5秒</option>`
    +`<option value="10"${AUTO_REFRESH_SEC===10?' selected':''}>自动刷新/10秒</option>`
    +`<option value="30"${AUTO_REFRESH_SEC===30?' selected':''}>自动刷新/30秒</option>`
    +`<option value="0"${AUTO_REFRESH_SEC===0?' selected':''}>手动刷新</option>`
    +`</select>`
    +`<button class="ar-btn" onclick="manualRefresh(this)" title="立即手动刷新"><span>⟳</span></button>`
    +`</span>`;
  bar.innerHTML=html;
}
function pgOnSearch(key,v){
  const st=PGS[key]; if(!st||!st.lf) return;
  st.lf.q=v; st.page=1; st.all=pgApplyFilter(st); drawPg(key);
}
function pgOnSel(key,id,v){
  const st=PGS[key]; if(!st||!st.lf) return;
  st.lf.sel[id]=v; st.page=1; st.all=pgApplyFilter(st); drawPg(key);
}
function pgClearFilter(key){
  const st=PGS[key]; if(!st||!st.lf) return;
  st.lf.q=''; st.lf.sel={}; st.page=1; st.all=pgApplyFilter(st); drawPg(key); pgDrawFilterBar(key,true);
}
function drawPg(key){
  const st=PGS[key]; if(!st) return;
  const total=st.all.length, pages=Math.max(1,Math.ceil(total/st.size));
  const page=Math.max(1,Math.min(st.page,pages)); st.page=page;
  const from=(page-1)*st.size, to=Math.min(from+st.size,total);
  const slice=st.all.slice(from,to);
  if(typeof st.customDraw==='function'){
    st.customDraw(slice,from,to,st);
  }else{
    const body=$(st.tbody);
    if(body){
      body.innerHTML = slice.length && st.rowHtml
        ? slice.map(st.rowHtml).join('')
        : `<tr><td colspan="${st.colspan}" class="muted" style="text-align:center;padding:18px">${st.empty||'暂无数据'}</td></tr>`;
    }
  }
  const bar=$(st.bar);
  if(bar){
    const szOpts=PG_SIZES.map(n=>`<option value="${n}"${n===st.size?' selected':''}>${n}</option>`).join('');
    const first=page<=1, last=page>=pages;
    bar.innerHTML=`<div class="pg-info">共 <b>${total}</b> 条 · 显示 ${total?from+1:0}-${to} · 第 ${page}/${pages} 页</div>`
      +`<div class="pg-ctrl"><button class="pg-btn" onclick="pgGo('${key}',1)" ${first?'disabled':''} title="首页">«</button>`
      +`<button class="pg-btn" onclick="pgGo('${key}',${page-1})" ${first?'disabled':''} title="上一页">‹</button>`
      +`<span class="pg-num">${page} / ${pages}</span>`
      +`<button class="pg-btn" onclick="pgGo('${key}',${page+1})" ${last?'disabled':''} title="下一页">›</button>`
      +`<button class="pg-btn" onclick="pgGo('${key}',${pages})" ${last?'disabled':''} title="末页">»</button>`
      +`<span class="pg-size">每页 <select onchange="pgSize('${key}',this.value)">${szOpts}</select> 条</span></div>`;
  }
  if(typeof st.after==='function') st.after();
}
function pgGo(key,n){
  const st=PGS[key]; if(!st) return;
  const pages=Math.max(1,Math.ceil(st.all.length/st.size));
  st.page=Math.max(1,Math.min(n,pages));
  drawPg(key);
}
function pgSize(key,v){
  const st=PGS[key]; if(!st) return;
  const n=parseInt(v,10);
  st.size=(PG_SIZES.indexOf(n)>=0)?n:20;
  st.page=1;
  pgSaveSize(st.size);
  drawPg(key);
}
function pgReset(key){ const st=PGS[key]; if(st){ st.page=1; drawPg(key); } }
/* 界面中所有涉及文件的路径统一显示相对路径（基准：程序目录，如 x-watch.yaml、data/ip2region_v4.xdb）。
   后端接口已返回相对路径；这里兜底清洗历史 localStorage / 旧缓存里残留的绝对路径，
   保证输入框和授权卡片里不出现 C:\... 或 /opt/... 这类服务器绝对路径。 */
function uiPath(v){
  v=String(v??'').trim().replace(/\\/g,'/');
  if(!v) return '';
  const isAbs=/^[A-Za-z]:\//.test(v)||v.charAt(0)==='/';
  if(!isAbs) return v;
  const i=v.toLowerCase().lastIndexOf('/data/');
  if(i>=0) return v.slice(i+1);
  const seg=v.split('/').filter(Boolean);
  return seg.length?seg[seg.length-1]:'';
}
/* ===== 日夜切换：localStorage 持久化，刷新/重开保持 ===== */
function applyTheme(t){
  const dark = t==='dark';
  document.documentElement.dataset.theme = dark?'dark':'light';
  try{ localStorage.setItem('xs_theme', dark?'dark':'light'); }catch(e){}
  const m=document.getElementById('icMoon'), s=document.getElementById('icSun'), b=document.getElementById('themeBtn');
  if(m) m.style.display = dark?'none':'';
  if(s) s.style.display = dark?'':'none';
  if(b) b.title = dark?'切换到日间模式':'切换到夜间模式';
}
function toggleTheme(){
  applyTheme(document.documentElement.dataset.theme==='dark' ? 'light' : 'dark');
}
applyTheme(document.documentElement.dataset.theme==='light' ? 'light' : 'dark');
// 中间省略：超长地址保留首尾，中间用 … 代替（完整内容走可复制的 data-tip 浮窗）
function midEll(s,max){
  s=(s??'').toString(); max=max||22;
  if(s.length<=max) return s;
  const head=Math.ceil(max*0.6), tail=Math.max(1,max-head-1);
  return s.slice(0,head)+'…'+s.slice(s.length-tail);
}
// 总览「目标」列：服务端给出「节点名 (公网出口 IP)」/「节点名 (IP)」/纯地址。
// IPv6 地址很长，按宽度把括号内 IP 中间省略、整格不换行；完整值放 title 供悬停查看。
function resolvedHtml(s){
  s=(s??'').toString();
  if(!s) return '-';
  const m=s.match(/^(.*)\s+\((.*)\)$/);
  if(m){
    const name=m[1], inner=m[2];
    const pm=inner.match(/^(公网出口\s+)(.*)$/);
    const label=pm?pm[1]:'';
    const ip=pm?pm[2]:inner;
    return `<span class="resolved-cell" title="${esc(s)}"><span class="rn">${esc(name)}</span> (${esc(label)}${esc(midEll(ip,22))})</span>`;
  }
  return `<span class="resolved-cell" title="${esc(s)}">${esc(midEll(s,44))}</span>`;
}
// 判断是否私网 IPv4（RFC1918 / CGNAT / 环回）或私网 IPv6（ULA / 链路本地 / 环回）
function isPrivIP(ip){
  ip=(ip||'').trim();
  if(ip.includes(':')){
    const s=ip.replace(/^\[|\]$/g,'').toLowerCase();
    return s==='::1' || /^f[cd]/.test(s) || /^fe[89ab]/.test(s) || s==='::';
  }
  return isPrivIPText(ip) || /^100\.(6[4-9]|[7-9]\d|1[01]\d|12[0-7])\./.test(ip);
}
function toast(msg){const t=$('toast');t.textContent=msg;t.style.display='block';setTimeout(()=>t.style.display='none',2500)}
function show(id){
  const el=$(id); if(!el) return;
  el.classList.add('show');
  // 弹窗内容包一层滚动区，顶部关闭/刷新按钮留在 .modal 上，滚动时始终可见。
  const m=el.firstElementChild;
  if(m && m.classList && m.classList.contains('modal') && !m.querySelector('.modal-scroll')){
    const body=document.createElement('div'); body.className='modal-scroll';
    Array.from(m.children).forEach(ch=>{
      if(ch.classList && (ch.classList.contains('modal-x')||ch.classList.contains('modal-refresh'))) return;
      body.appendChild(ch);
    });
    m.appendChild(body);
  }
}
function hide(id){$(id).classList.remove('show')}
/* 弹窗/帮助浮层打开，或表格有勾选行时暂停页面自动刷新，避免表格重绘导致已选项目丢失 */
function hasOpenPopup(){
  if(document.querySelector('.modal-mask.show')) return true;
  const hp=$('hpop'); if(hp&&hp.style.display==='block') return true;
  // 任一行的多选框被勾选：暂停刷新，保住用户当前勾选（重绘会丢勾选状态）
  return !!document.querySelector('.dashSel:checked,.tkSel:checked,.agSel:checked,.incSel:checked,.alertSel:checked');
}
function fmtTime(s){if(!s)return '-';return new Date(s).toLocaleString('zh-CN',{hour12:false})}
function fmtTimeShort(ts){const d=new Date(ts);return String(d.getHours()).padStart(2,'0')+':'+String(d.getMinutes()).padStart(2,'0')}

// 点击左上角品牌区返回监控总览（独立页面，直接跳转）
function goDash(){ location.href='/overview.html'; }

async function api(path,opt){
  // 超时保护：任何请求挂住都不能让调用方（尤其是 refresh 的合并 Promise）永远等下去。
  // opt.timeout 可覆盖（毫秒）；传 0 表示不超时，供下载 IP 库等长任务使用。
  opt = opt || {};
  const timeoutMs = opt.timeout === undefined ? 15000 : opt.timeout;
  const fetchOpt = {...opt}; delete fetchOpt.timeout;
  const ctl = (timeoutMs > 0 && typeof AbortController!=='undefined') ? new AbortController() : null;
  const timer = ctl ? setTimeout(()=>ctl.abort(), timeoutMs) : null;
  try{
    const r = await fetch(path, ctl ? {...fetchOpt, signal:ctl.signal} : fetchOpt);
    if(r.status===401){ location.href='/login'; throw new Error('未登录'); }
    const j = await r.json().catch(()=>({}));
    if(!r.ok) throw new Error(j.error||('HTTP '+r.status));
    return j;
  }catch(e){
    if(e && e.name==='AbortError') throw new Error('请求超时（15 秒），请检查主控网络后重试');
    throw e;
  }finally{
    if(timer) clearTimeout(timer);
  }
}
function logout(){ fetch('/api/v1/logout',{method:'POST'}).finally(()=>location.href='/login'); }

/* 页面自动刷新间隔：5 / 10 / 30 秒，0=手动。记住用户选择 */
let AUTO_REFRESH_SEC = (()=>{ const v=parseInt(localStorage.getItem('xwAutoRefreshSec')||'',10); return [0,5,10,30].indexOf(v)>=0?v:10; })();
let AUTO_REFRESH_TIMER = null;
function setupAutoRefresh(){
  if(AUTO_REFRESH_TIMER){ clearInterval(AUTO_REFRESH_TIMER); AUTO_REFRESH_TIMER=null; }
  if(AUTO_REFRESH_SEC<=0) return; // 手动模式：不自动轮询，靠 ⟳ 刷新按钮
  AUTO_REFRESH_TIMER = setInterval(()=>{
    if(PAGE==='logs'&&!LOG.auto) return; // 日志页独立开关
    if(hasOpenPopup()) return; // 弹窗打开时暂停刷新，保住弹窗内已选项目/输入
    refresh();
  }, AUTO_REFRESH_SEC*1000);
}
function setAutoRefresh(sec){
  sec=parseInt(sec,10);
  if([0,5,10,30].indexOf(sec)<0) sec=10;
  AUTO_REFRESH_SEC=sec;
  try{ localStorage.setItem('xwAutoRefreshSec', String(sec)); }catch(e){}
  document.querySelectorAll('.ar-sel').forEach(s=>{ s.value=String(sec); });
  setupAutoRefresh();
  toast(sec===0?'已切换为手动刷新（点 ⟳ 刷新）':`自动刷新：每 ${sec} 秒`);
}

/* 刷新合并：轮询若上一轮还没回来就复用同一个 Promise，避免任务多时请求堆积。
   force=true 用于「删除/操作后立即刷新」：即使上一轮卡住也要重新拉一次，
   否则页面会一直显示旧数据（表现为删掉节点后列表里还在）。

   关键：仅靠 force 重新发起请求还不够——删除前已经发出、但尚未返回的旧 overview
   请求仍会在稍后落地，用「含被删节点」的旧数据覆盖新数据并重绘，表现为节点删不掉、
   点节点名又提示「不存在」（数据在有无之间抖动）。因此引入请求代数 REFRESH_GEN：
   只有最新发起的那一轮才允许写 G.overview / 重绘，过期响应一律丢弃。 */
let REFRESH_P = null;
let REFRESH_GEN = 0;
function refresh(force){
  if(REFRESH_P && !force) return REFRESH_P;
  const gen = ++REFRESH_GEN;
  REFRESH_P = doRefresh(gen).finally(()=>{ if(gen===REFRESH_GEN) REFRESH_P=null; });
  return REFRESH_P;
}
async function doRefresh(gen){
  // 设置信息独立并行拉取，不阻塞本页首屏；每个页面只等自己需要的数据。
  const settingsP = api('/api/v1/settings').catch(e=>{ console.error(e); return null; }).then(s=>{
    if(s){
      G.token = s.token||'';
      G.adminUser = s.admin_user||'admin';
      G.settings = s; // 缓存，供设置页 / 任务弹窗使用
      const fv = $('footVer'); if(fv && s.master_version) fv.textContent = 'v'+s.master_version;
      if(PAGE==='settings') renderSettings(s);
    }
    return s;
  });
  try{
    if(NEED_OVERVIEW){
      const ov = await api('/api/v1/overview');
      // 过期响应直接丢弃：删除后发起的新一轮刷新才是权威数据，
      // 不能让删除前发出、延迟返回的旧请求把已删节点重新画回列表。
      if(gen !== REFRESH_GEN) return;
      G.overview = ov;
      renderTab();
      // 预取各节点最近一次解析 IP 的归属地：仅总览页会打开大图 / 悬停详情
      if(PAGE==='dash'){
        const allResolved = geoWanted((ov.tasks||[]).flatMap(t=>(t.probes||[]).flatMap(p=>splitResolvedIPs(p.resolved_ip))));
        if(allResolved.length) lookupGeo(allResolved.slice(0,50));
      }
    }else{
      renderTab(); // 事件 / 告警 / 设置页完全不依赖 overview，立即渲染
    }
    // settingsP 自带 catch 且会自行回填界面，不参与刷新的关键路径：
    // 过去 await settingsP 会让 /api/v1/settings 一慢就把 REFRESH_P 挂住，
    // 此后所有刷新（含删除后的刷新）都复用这个未完成的 Promise，列表永远不更新。
  }catch(e){console.error(e)}
}

/* 手动刷新：立即重新拉取数据，按钮短暂置灰防连点 */
async function manualRefresh(btn){
  if(btn){btn.disabled=true;btn.classList.add('spinning');}
  await refresh();
  setTimeout(()=>{ if(btn){btn.disabled=false;btn.classList.remove('spinning');} },600);
}

/* 按需渲染：只渲染当前激活的标签页，任务多时避免整页重绘卡顿 */
const CURTAB = PAGE;
function renderTab(){
  const ov = G.overview;
  if(CURTAB==='dash'){
    if(!ov) return; renderStats(ov); renderDashTasks(ov);
  }else if(CURTAB==='agents'){
    if(!ov) return; renderAgents(ov);
  }else if(CURTAB==='tasks'){
    loadTasks();
  }else if(CURTAB==='incidents'){
    loadIncidents();
  }else if(CURTAB==='alerts'){
    loadAlerts();
  }else if(CURTAB==='logs'){
    loadLogs();
  }
}

/* Agent 接入令牌：设置接口只返回掩码，明文需管理员确认后单独获取并临时显示 */
let TOKEN_REVEAL_UNTIL = 0;
let TOKEN_REVEAL_TIMER = null;
function remaskToken(){
  const el = $('setToken'); if(!el) return;
  el.type = 'password';
  el.value = (G.settings && G.settings.token) || '';
  TOKEN_REVEAL_UNTIL = 0;
  if(TOKEN_REVEAL_TIMER){ clearTimeout(TOKEN_REVEAL_TIMER); TOKEN_REVEAL_TIMER = null; }
}
async function fetchPlainToken(){
  if(!confirm('确认获取 Agent 接入令牌明文？此操作会记入系统日志。')) return null;
  try{ return (await api('/api/v1/settings/token',{method:'POST'})).token || ''; }
  catch(e){ toast('获取失败：'+e.message); return null; }
}
async function revealToken(){
  const plain = await fetchPlainToken(); if(plain === null) return;
  const el = $('setToken'); if(!el) return;
  el.type = 'text'; el.value = plain;
  TOKEN_REVEAL_UNTIL = Date.now() + 60000;
  if(TOKEN_REVEAL_TIMER) clearTimeout(TOKEN_REVEAL_TIMER);
  TOKEN_REVEAL_TIMER = setTimeout(remaskToken, 61000);
  toast('令牌临时显示 60 秒，之后自动遮蔽');
}
async function copyToken(){
  const plain = await fetchPlainToken(); if(plain === null || !plain) return;
  await copyText(plain);
}
function renderSettings(s){
  if(!$('setWebhook')) return; // 仅监控设置页有该表单
  // 正在编辑设置输入框时跳过回填，避免 10s 刷新覆盖输入内容
  if(document.activeElement && document.activeElement.closest && document.activeElement.closest('#tab-settings')) return;
  $('setWebhook').value = s.webhook_url||'';
    $('setSystem').value = s.system_name||'';
    if(Date.now() > TOKEN_REVEAL_UNTIL){
      if($('setToken')) $('setToken').type = 'password';
      $('setToken').value = s.token||'';
    }
    $('setAdminUser').value = s.admin_user||'admin';
    $('setConfigPath').value = uiPath(s.config_path||'x-watch.yaml');
    $('setRevPub').checked = !!s.reverse_public;
    $('setRetention').value = s.retention_days>0?s.retention_days:7;
    $('setLoss').value = s.loss_threshold||0;
    $('setPingCount').value = s.ping_count>0?s.ping_count:10;
    $('setInterval').value = s.default_interval>0?s.default_interval:60;
    G.defInterval = s.default_interval>0?s.default_interval:60;
    G.defaults = {
      interval: G.defInterval,
      loss: s.loss_threshold||0,
      latency: s.default_latency>0?s.default_latency:3000,
      ssl: s.default_ssl_days||0,
      fail: s.default_fail>0?s.default_fail:3,
      ok: s.default_ok>0?s.default_ok:2,
    };
    $('setLatency').value = G.defaults.latency;
    $('setSSL').value = G.defaults.ssl;
    $('setFail').value = G.defaults.fail;
    $('setOk').value = G.defaults.ok;
    $('setChWecom').checked = !!s.alert_wecom;
    $('setChDing').checked = !!s.alert_dingtalk;
    $('setChFeishu').checked = !!s.alert_feishu;
    $('setChEmail').checked = !!s.alert_email;
    $('setChCustom').checked = !!s.alert_custom;
    [['chBoxWecom',!!s.alert_wecom],['chBoxDing',!!s.alert_dingtalk],['chBoxFeishu',!!s.alert_feishu],['chBoxEmail',!!s.alert_email],['chBoxCustom',!!s.alert_custom]]
      .forEach(([id,on])=>{const b=$(id); if(b)b.classList.toggle('on',on);});
    if($('setWecomSecret')) $('setWecomSecret').value = s.wecom_secret||'';
    $('setDingURL').value = s.dingtalk_url||'';
    $('setDingSecret').value = s.dingtalk_secret||'';
    $('setFeishuURL').value = s.feishu_url||'';
    if($('setFeishuSecret')) $('setFeishuSecret').value = s.feishu_secret||'';
    $('setCustomURL').value = s.custom_url||'';
    $('setSMTPHost').value = s.smtp_host||'';
    $('setSMTPPort').value = s.smtp_port||'';
    $('setSMTPUser').value = s.smtp_user||'';
    $('setSMTPPass').value = s.smtp_pass||'';
    $('setEmailFrom').value = s.email_from||'';
    $('setEmailTo').value = s.email_to||'';
    // 邮件 TLS：显式值优先，否则按端口推断（465=隐式TLS，其余=STARTTLS）
    let etls = s.email_tls||'';
    if(etls!=='implicit' && etls!=='starttls'){ etls = (parseInt(s.smtp_port)===465)?'implicit':'starttls'; }
    $('setTLSImplicit').checked = etls==='implicit';
    $('setTLSStarttls').checked = etls==='starttls';
    $('setSkipVerify').checked = !!s.email_skip_verify;
    $('setTplIssue').value = s.alert_tpl_issue||'';
    $('setTplRecover').value = s.alert_tpl_recover||'';
    $('setSubjectTpl').value = s.alert_subject_tpl||'';
    if($('setRecoverSubjectTpl')) $('setRecoverSubjectTpl').value = s.alert_recover_subject_tpl||'';
    // 系统时间同步（NTP）
    if($('tsServer')){
      $('tsServer').value = s.time_sync_server||'default';
      $('tsCustom').value = s.time_sync_custom||'';
      $('tsInterval').value = s.time_sync_interval>0?s.time_sync_interval:720;
      $('tsTZ').value = s.time_sync_tz||'';
      $('tsEnabled').checked = !!s.time_sync_enabled;
      $('tsEnabledText').textContent = $('tsEnabled').checked?'开启':'关闭';
      if($('tsAgentEnabled')) $('tsAgentEnabled').checked = !!s.agent_time_sync_enabled;
      tsServerChanged();
      tsRenderStatus(s);
    }
    // Prometheus / VictoriaMetrics remote write 导出
    if($('rwEnabled')){
      $('rwEnabled').checked=!!s.remote_write_enabled;
      $('rwEnabledText').textContent=$('rwEnabled').checked?'开启':'关闭';
      $('rwURL').value=s.remote_write_url||'';
      $('rwToken').value=s.remote_write_token||'';
      $('rwInterval').value=s.remote_write_interval>0?s.remote_write_interval:30;
      rwRenderStatus(s);
    }
}

// NTP 服务器下拉：选「自定义」时显示地址输入框
function tsServerChanged(){
  const wrap=$('tsCustomWrap'); if(!wrap||!$('tsServer')) return;
  wrap.style.display = $('tsServer').value==='custom'?'block':'none';
}
// 时间同步开关文字
function tsToggleChanged(){ const el=$('tsEnabledText'); if(el) el.textContent=$('tsEnabled').checked?'开启':'关闭'; }
// 节点时间同步开关：与主控同步配置一起保存，无额外文字状态。
function tsAgentToggleChanged(){}
// 回填同步状态（来自 settings 的状态字段），始终显示上次同步时间记录。
function tsRenderStatus(s){
  const badge=$('tsBadge'), detail=$('tsDetail');
  if(!badge||!s) return;
  const last=s.time_sync_last_at||'';
  if(last){
    const ok=!!s.time_sync_last_ok;
    badge.className='badge '+(ok?'ok':'bad');
    badge.textContent=ok?'已同步':'同步失败';
    const off=s.time_sync_offset_ms||0;
    detail.innerHTML=`上次同步：<b>${esc(last)}</b>${ok?` · 时钟偏差 <b>${off} ms</b>`:` · ${esc(s.time_sync_last_err||'未知错误')}`}`;
  }else{
    badge.className='badge off'; badge.textContent='未同步';
    detail.innerHTML='上次同步：<b>无记录</b> · 尚未执行过同步，点击「立即同步」试一次。';
  }
}
// ===== Prometheus / VictoriaMetrics remote write 导出 =====
function rwToggleChanged(){ const el=$('rwEnabledText'); if(el) el.textContent=$('rwEnabled').checked?'开启':'关闭'; }
function rwRenderStatus(s){
  const badge=$('rwBadge'), detail=$('rwDetail');
  if(!badge||!s) return;
  const st=s.remote_write_state||{};
  const sent=st.sent||0, queue=st.queue||0, dropped=st.dropped||0;
  if(st.last_at_ms){
    const ok=!!st.last_ok;
    badge.className='badge '+(ok?'ok':'bad');
    badge.textContent=ok?'导出正常':'导出失败';
    const t=new Date(st.last_at_ms).toLocaleString('zh-CN',{hour12:false});
    detail.innerHTML=`上次推送：<b>${esc(t)}</b> · 已发送 <b>${sent}</b> 条 · 队列 <b>${queue}</b>${dropped?` · 已丢弃 <b>${dropped}</b>`:''}${st.last_err?` · <span style="color:var(--red)">${esc(st.last_err)}</span>`:''}`;
  }else{
    badge.className='badge off'; badge.textContent=st.queue>0?'待推送':'未启用';
    detail.innerHTML=`导出状态：尚未推送 · 队列 <b>${queue}</b> 条样本（启用后按间隔推送）`;
  }
}
// 保存导出配置（单独保存，局部更新，不影响其它设置）
async function saveRemoteWrite(){
  const iv=parseInt($('rwInterval').value,10);
  if(isNaN(iv)||iv<5||iv>86400){ toast('导出间隔须为 5-86400 秒'); return; }
  const url=$('rwURL').value.trim();
  if($('rwEnabled').checked && !url){ toast('启用导出时须填写写入地址'); return; }
  if(url && !/^https?:\/\//i.test(url)){ toast('写入地址须以 http:// 或 https:// 开头'); return; }
  try{
    await api('/api/v1/settings',{method:'PUT',headers:{'Content-Type':'application/json'},
      body:JSON.stringify({remote_write_enabled:$('rwEnabled').checked,remote_write_url:url,
        remote_write_token:$('rwToken').value.trim(),remote_write_interval:iv})});
    toast('导出设置已保存');
  }catch(e){ toast('保存失败：'+e.message); }
}
// 立即推送测试：先保存当前配置，再触发一次推送并回报结果
async function testRemoteWrite(){
  await saveRemoteWrite();
  const btn=event&&event.target; if(btn){ btn.disabled=true; btn.textContent='推送中…'; }
  try{
    const r=await api('/api/v1/remotewrite',{method:'POST'});
    toast(r&&r.ok?`已推送 ${r.sent||0} 条样本`:('推送失败：'+((r&&r.error)||'未知错误')));
  }catch(e){ toast('推送失败：'+e.message); }
  finally{ if(btn){ btn.disabled=false; btn.textContent='立即推送测试'; } }
}
// 保存时间同步配置（单独保存，不影响其它设置）
async function saveTimeSync(){
  const iv=parseInt($('tsInterval').value,10);
  if(isNaN(iv)||iv<1||iv>1440){ toast('同步间隔须为 1-1440 分钟'); return; }
  const server=$('tsServer').value, custom=$('tsCustom').value.trim();
  if(server==='custom'&&!custom){ toast('请填写自定义 NTP 地址'); return; }
  try{
    await api('/api/v1/settings',{method:'PUT',headers:{'Content-Type':'application/json'},
      body:JSON.stringify({time_sync_enabled:$('tsEnabled').checked,time_sync_server:server,time_sync_custom:custom,
        time_sync_interval:iv,time_sync_tz:$('tsTZ').value,
        agent_time_sync_enabled:$('tsAgentEnabled')?$('tsAgentEnabled').checked:false})});
    toast('时间同步设置已保存');
  }catch(e){ toast('保存失败：'+e.message); }
}
// 立即执行一次同步
async function timeSyncNow(){
  const btn=$('tsBtn'); if(btn){ btn.disabled=true; btn.textContent='同步中…'; }
  try{
    const r=await api('/api/v1/timesync',{method:'POST'});
    const badge=$('tsBadge');
    if(badge){ badge.className='badge '+(r.ok?'ok':'bad'); badge.textContent=r.ok?'已同步':'同步失败'; }
    const detail=$('tsDetail');
    if(detail) detail.innerHTML=`上次同步：<b>${esc(new Date().toLocaleString('zh-CN',{month:'2-digit',day:'2-digit',hour:'2-digit',minute:'2-digit',second:'2-digit'}))}</b> · ${esc(r.msg||'')}${r.offset_ms?` · 偏差 <b>${r.offset_ms} ms</b>`:''}`;
    const withNodes = !!($('tsAgentEnabled') && $('tsAgentEnabled').checked);
    toast(r.ok ? ('同步成功'+(withNodes?'，已同时下发节点校时':'')) : ('同步失败：'+(r.msg||'')));
  }catch(e){ toast('同步失败：'+e.message); }
  finally{ if(btn){ btn.disabled=false; btn.textContent='立即同步'; } refresh(); }
}

function renderStats(ov){
  if(!$('stats')) return; // 仅监控总览页
  const online = (ov.agents||[]).filter(a=>a.online).length;
  let alerting = 0, total = 0;
  (ov.tasks||[]).forEach(t=>(t.probes||[]).forEach(p=>{total++; if(p.alerting) alerting++;}));
  const ic = (bg,st) => `<span class="ic" style="background:${bg};${st?'':''}">${st}</span>`;
  const SV = {
    node:'<svg viewBox="0 0 24 24" stroke="#3b6ef6"><rect x="3" y="4" width="18" height="7" rx="2"/><rect x="3" y="13" width="18" height="7" rx="2"/><line x1="7" y1="7.5" x2="7" y2="7.51"/><line x1="7" y1="16.5" x2="7" y2="16.51"/></svg>',
    task:'<svg viewBox="0 0 24 24" stroke="#8b5cf6"><path d="M3 12h4l2.5-7 4 14 2.5-7H21"/></svg>',
    alert:'<svg viewBox="0 0 24 24" stroke="#ef4444"><path d="M12 3 2.5 20h19L12 3z"/><line x1="12" y1="10" x2="12" y2="14.5"/></svg>',
    bell:'<svg viewBox="0 0 24 24" stroke="#f59e0b"><path d="M6 9a6 6 0 1 1 12 0c0 5 2 6.2 2 6.2H4S6 14 6 9z"/><path d="M10 19.5a2 2 0 0 0 4 0"/></svg>'
  };
  $('stats').innerHTML = `
    <div class="stat">${ic('rgba(59,110,246,.12)',SV.node)}<div class="txt"><div class="num">${online}<span class="muted" style="font-size:13px;font-weight:500"> / ${(ov.agents||[]).length}</span></div><div class="label">监控节点（在线/全部）</div></div></div>
    <div class="stat">${ic('rgba(139,92,246,.12)',SV.task)}<div class="txt"><div class="num">${(ov.tasks||[]).length}</div><div class="label">拨测任务</div></div></div>
    <div class="stat">${ic('rgba(239,68,68,.10)',SV.alert)}<div class="txt"><div class="num" style="color:${alerting?'var(--bad)':'inherit'}">${alerting}</div><div class="label">告警中探测项</div></div></div>
    <div class="stat">${ic('rgba(245,158,11,.12)',SV.bell)}<div class="txt"><div class="num">${(ov.alerts||[]).length}</div><div class="label">累计告警</div></div></div>`;
}

/* ---------- IP 归属地（客户端查询并缓存，展示在节点表与节点卡片） ---------- */
G.geo = {};
try{ G.geo = JSON.parse(localStorage.getItem('geo3')||'{}'); }catch(_){ }
function isPrivIPText(ip){
  return /^(10\.|127\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.|169\.254\.|0\.|::1|f[cd][0-9a-f]:)/i.test(ip);
}
/* 是否 IPv6 字面量：仅十六进制与冒号组成（方括号形式自动剥壳）；URL/域名因含 . 或字母必为假 */
function isIPv6Text(s){
  s=(s||'').trim();
  if(s.includes('[')){ const a=s.indexOf('['), b=s.indexOf(']'); if(a<0||b<a) return false; s=s.slice(a+1,b); }
  return s.includes(':') && /^[0-9a-fA-F:]+$/.test(s);
}
/* 是否 IP 字面量（IPv4 点分或 IPv6） */
function isIpLiteral(s){
  return isIPv6Text(s) || /^(?:\d{1,3}\.){3}\d{1,3}$/.test((s||'').trim());
}
/* 从目标（URL / host:port / 裸 IP）提取 IP 字面量；域名返回空串 */
function ipLiteralFrom(s){
  s=(s||'').trim();
  const m=s.match(/^[a-zA-Z][\w+.-]*:\/\/([^/?#]+)/);
  let host=m?m[1]:s.split('/')[0];
  if(host.includes('[')){ const a=host.indexOf('['), b=host.indexOf(']'); return b>a?host.slice(a+1,b):''; }
  host=host.split('@').pop().split(':')[0];
  return /^(?:\d{1,3}\.){3}\d{1,3}$/.test(host)?host:'';
}
/* 只有公网 IPv4 才查归属地；私网 / 域名都不发起查询 */
function isGeoPublicV4(ip){
  ip=(ip||'').trim();
  return /^(?:\d{1,3}\.){3}\d{1,3}$/.test(ip) && !isPrivIPText(ip);
}
/* 是否公网 IPv6（可参与归属地查询）：排除回环 / ULA / 链路本地 / 组播 */
function isPublicV6(ip){
  ip=(ip||'').trim().replace(/^\[|\]$/g,'').toLowerCase();
  if(!isIPv6Text(ip)) return false;
  if(isPrivIP(ip)) return false;
  return !/^ff/.test(ip);
}
/* 参与归属地查询的地址：公网 IPv4 + 公网 IPv6（v6 走本地 v6 库（全离线，未启用则不显示）） */
function isGeoQueryable(ip){ return isGeoPublicV4(ip) || isPublicV6(ip); }
function geoText(ip){
  if(!ip) return '';
  if(isIPv6Text(ip)){
    if(isPrivIP(ip)) return '内网地址';
    return G.geo[ip]||'';   // 公网 IPv6：命中本地 v6 库时返回归属地，未命中则不显示
  }
  if(!/^(?:\d{1,3}\.){3}\d{1,3}$/.test((ip||'').trim())) return '';   // 域名/URL 等非 IP：不查归属地
  if(isPrivIPText(ip)) return '内网地址';
  return G.geo[ip]||'';
}
function geoSpan(ip){
  const g = geoText(ip);
  return g?` <span class="geo">${esc(g)}</span>`:'';
}
/* 节点 IPv4 展示口径：ip 本身是公网地址时只显示一行「公网」（内网=公网，避免重复）；
   ip 是私网地址时保持「内网 IP + 公网出口」两行。返回 [{label,ip,tip}]，供列表/详情/提示各处复用。 */
function agentIPv4Lines(a){
  if(!a) return [];
  if(a.ip && isIpLiteral(a.ip) && !isPrivIPText(a.ip)) return [{label:'公网', ip:a.ip, tip:'公网 IP'}];
  return [{label:'内网', ip:a.ip||'-', tip:'内网 IP'}, {label:'公网出口', ip:a.public_ip||'-', tip:'公网出口'}];
}
/* 解析 IP（resolved_ip）展示收敛：CDN 等解析出多个地址时只保留 1 个公网 IPv4，
   有 IPv6 时再保留 1 个 IPv6；没有公网 IPv4 时保留 1 个内网 IPv4 以显示「内网地址」。
   公网 IPv4 与公网 IPv6 均标注归属地（严格走本地 ip2region 离线库，手动放置于 data 目录），内网地址标注「内网地址」。 */
function splitResolvedIPs(s){
  const seen=new Set(), v4pub=[], v4priv=[], v6=[];
  (s||'').split(/[,，\s]+/).filter(Boolean).forEach(raw=>{
    const ip=raw.trim(); if(!ip||seen.has(ip)) return;
    seen.add(ip);
    if(isIPv6Text(ip)){ v6.push(ip); return; }
    if(!/^(?:\d{1,3}\.){3}\d{1,3}$/.test(ip)) return;
    (isPrivIPText(ip)?v4priv:v4pub).push(ip);
  });
  return [v4pub[0]||v4priv[0]||'', v6[0]||''].filter(Boolean);
}
function ipGeoHtml(ip){
  ip=(ip||'').trim();
  if(isIPv6Text(ip)){
    if(isPrivIP(ip)) return `${esc(ip)} <span class="geo">内网地址</span>`;
    const g = geoText(ip);
    if(g) return `${esc(ip)} <span class="geo">${esc(g)}</span>`;
    if(isPublicV6(ip)) return `${esc(ip)} <span class="geo">…</span>`;
    return esc(ip);
  }
  const g = geoText(ip);
  if(g) return `${esc(ip)} <span class="geo">${esc(g)}</span>`;
  if(isGeoPublicV4(ip)) return `${esc(ip)} <span class="geo">…</span>`;
  return esc(ip);
}
function geoWanted(ips){
  return [...new Set((ips||[]).filter(isGeoQueryable))];
}
// 批量查询归属地（经主控服务端代理：严格走本地 ip2region v4/v6 库（全离线），未命中显示未知，避开跨域与限流）；返回是否有新增
async function lookupGeo(ips){
  const need = geoWanted(ips).filter(ip=>G.geo[ip]===undefined);
  if(!need.length) return false;
  try{
    const d = await (await fetch('/api/v1/geo?ips='+encodeURIComponent(need.join(',')))).json();
    // v6 未命中（如未启用本地 v6 库）记为空串：不显示归属地，且不再重复查询；v4 维持「未知」提示
    need.forEach(ip=>{ const t=(d&&d[ip])||''; G.geo[ip] = t || (isIPv6Text(ip)?'':'未知'); });
  }catch(_){ return false; }
  try{ localStorage.setItem('geo3',JSON.stringify(G.geo)); }catch(_){ }
  return true;
}
/* 节点状态表排序 */
let AG_SORT={key:'',dir:1};
function agSort(key){ toggleSort(AG_SORT,key); renderAgents(G.overview); }
function ipCmp(x,y){
  const px=String(x||'').split('.').map(Number), py=String(y||'').split('.').map(Number);
  for(let i=0;i<4;i++){ const d=(px[i]||0)-(py[i]||0); if(d) return d; }
  return 0;
}
/* 默认排序规则：数字 → 字母 → 其他符号 → 中文（中文内部按拼音） */
function chRank(ch){
  const c=ch.codePointAt(0);
  if(c>=48&&c<=57) return 0;                      // 数字
  if(c>=65&&c<=90||c>=97&&c<=122) return 1;       // 英文字母
  if(c>=0x4E00&&c<=0x9FFF) return 3;              // 中文
  return 2;                                       // 其他符号居中
}
function cmpName(x,y){
  x=(x??'').toString(); y=(y??'').toString();
  let i=0, j=0;
  while(i<x.length&&j<y.length){
    const cx=x[i], cy=y[j], rx=chRank(cx), ry=chRank(cy);
    if(rx!==ry) return rx-ry;
    if(rx===0){ // 连续数字段按数值比较：2 < 9 < 10
      let e=i; while(e<x.length&&chRank(x[e])===0)e++;
      let f=j; while(f<y.length&&chRank(y[f])===0)f++;
      const nx=Number(x.slice(i,e)), ny=Number(y.slice(j,f));
      if(nx!==ny) return nx-ny;
      i=e; j=f; continue;
    }
    if(cx!==cy){
      if(rx===3) return x.slice(i).localeCompare(y.slice(j),'zh');
      return x.charCodeAt(i)-y.charCodeAt(j);
    }
    i++; j++;
  }
  return (x.length-i)-(y.length-j);
}
function sortAgents(agents,st){
  if(!st.key) return [...(agents||[])].sort((a,b)=>cmpName(a.name,b.name));
  const dir=st.dir;
  return [...(agents||[])].sort((a,b)=>{
    const k=st.key;
    if(k==='ip'||k==='public_ip') return ipCmp(a[k],b[k])*dir;
    if(k==='online'){
      const d=(b.online?1:0)-(a.online?1:0); // 在线优先
      if(d) return d*dir;
      return (Date.parse(a.last_seen||'')||0)-(Date.parse(b.last_seen||'')||0) > 0 ? dir : -dir;
    }
    if(k==='last_seen') return ((Date.parse(a.last_seen||'')||0)-(Date.parse(b.last_seen||'')||0))*dir;
    return String(a[k]||'').localeCompare(String(b[k]||''),'zh')*dir;
  });
}

function renderAgents(ov){
  if(!$('agentRows')) return; // 仅节点状态页
  const curVer = (G.settings&&G.settings.master_version)||'';
  pgFilter('agents',{
    placeholder:'搜索节点名 / IP / 标签 / 系统版本…',
    text:a=>[a.name,a.ip,a.ip6,a.public_ip,a.public_ip6,a.group||'',a.os,a.version].join(' '),
    filters:[{id:'online',label:'在线状态',options:[{v:'__all__',t:'全部状态'},{v:'1',t:'在线'},{v:'0',t:'离线'}],get:a=>a.online?'1':'0'},
      {id:'group',label:'标签',options:pgGroupOptions(ov.agents),get:pgGroupGet}]
  });
  pgRender('agents', sortAgents(ov.agents,AG_SORT), a=>{
    const rp = a.reverse_public===true?'on':a.reverse_public===false?'off':'auto';
    const outdated = curVer && a.version && a.version!==curVer;
    const isLatest = !!(curVer && a.version && a.version===curVer);
    const verTxt = a.version ? `v${esc(a.version)}` : '<span class="muted">旧版</span>';
    const osFull = `${a.os||'-'} ${a.version?'v'+a.version:'旧版'}${outdated?' ⬆':''}`;
    // 资源 / 当前速率：直接用心跳上报的 SysInfo，不必点进节点详情
    const s = a.sysinfo || null;
    const pct = (u,t)=> t>0 ? Math.min(Math.max(u/t*100,0),100) : 0;
    const pCpu = Number(s&&s.cpu_percent)||0;
    const pMem = pct(Number(s&&s.mem_used)||0, Number(s&&s.mem_total)||0);
    const pDsk = pct((Number(s&&s.disk_total)||0)-(Number(s&&s.disk_free)||0), Number(s&&s.disk_total)||0);
    const bar = (p,kind)=>`<span class="ag-res-bar"><i class="${kind}${p>=90?' hot':p>=70?' warm':''}" style="width:${p.toFixed(1)}%"></i></span>`;
    const rx = Number(s&&s.net_rx_rate)||0, tx = Number(s&&s.net_tx_rate)||0;
    // 速率紧凑显示放右侧独立列（参考 btop）：≥1Mbps 显示 M，否则显示 K（Kbps），悬浮提示给完整值
    const fmtNet = r=>{ const m=r*8/1e6; return m>=1 ? m.toFixed(2)+'M' : m>=0.005 ? Math.round(m*1000)+'K' : '0K'; };
    const rateTxt = (rx||tx)
      ? `<span class="dn" data-tip="下行 ${(rx*8/1e6).toFixed(2)} Mbps">↓ ${fmtNet(rx)}</span><span class="up" data-tip="上行 ${(tx*8/1e6).toFixed(2)} Mbps">↑ ${fmtNet(tx)}</span>`
      : '<span class="muted">-</span>';
    // 资源区布局：左侧 CPU / 内存 / 硬盘三条，右侧下行 / 上行速率独立一列
    const row = (label,p,kind)=>`<div class="ag-res-row"><span class="ag-res-k">${label}</span>${bar(p,kind)}<span class="ag-res-v">${p.toFixed(1)}%</span></div>`;
    const resCell = s ? `<div class="ag-res"><div class="ag-res-bars">${row('CPU',pCpu,'')}${row('内存',pMem,'r-ram')}${row('硬盘',pDsk,'r-dsk')}</div><div class="ag-res-net">${rateTxt}</div></div>` : '<span class="muted">-</span>';
    // 地址列：ip 本身是公网地址时只显示公网一行（内网=公网，避免重复）；ip 是私网时保留「内网+公网」两行。每行独立复制。
    const addrLine = (label,ip,tip)=>`<div class="ip-line"><span class="ag-addr-k">${label}</span><div class="ag-addr-v ellip" data-tip="${tip}：${esc(ip||'-')}">${ip&&ip!=='-'?esc(midEll(ip,20)):'<span class="muted">-</span>'}</div>${ipCopyBtn(ip&&ip!=='-'?ip:'',tip)}</div>`;
    // 节点列表标签固定两字/统一宽度：公网出口在列表里简写为「公网」（详情弹窗保持全称）
    const v4Line = agentIPv4Lines(a).map(x=>addrLine(x.label==='公网出口'?'公网':x.label,x.ip,x.tip)).join('');
    const v6 = a.public_ip6 || a.ip6 || '';
    const addrCell = `<div class="ag-addrs">${v4Line}${(a.ip6||a.public_ip6)?addrLine('IPv6',v6,'IPv6 地址'):''}</div>`;
    // 时间异常检测：主控每次心跳都记录节点系统时钟偏差（clock_offset_ms，实时检测），
    // 在线且偏差超过 5 秒时「在线」变黄色并悬浮提示差多少秒，提醒执行时间校准。
    const driftSec = a.online ? (Math.abs(a.clock_offset_ms||0)/1000) : 0;
    const driftTip = driftSec>5 ? ` title="节点时间异常，差 ${driftSec.toFixed(1)} 秒，请同步（可在操作列点「时间校准」图标）"` : '';
    return `<tr>
    <td class="ctr"><input type="checkbox" class="agSel" value="${a.id}" onchange="updateSelBar('agSel')"></td>
    <td><b class="rowname nlink" onclick="viewNode('${a.id}')" title="点击查看机器信息卡片（含主机名）">${esc(a.name)}</b>${a.transport?`<span class="ag-tp ${a.transport==='ws'?'ws':'http'}" data-tip="通信通道：${a.transport==='ws'?'WebSocket 主通道':'HTTP 轮询兜底'}">${a.transport==='ws'?'WS':'HTTP'}</span>`:''}</td>
    <td class="ctr">${groupCellHtml(a.group,a.id,a.name,'agent')}</td>
    <td class="muted">${addrCell}</td>
    <td class="muted" style="max-width:180px"><div class="col180 ellip" data-tip="系统 / 版本：${esc(osFull)}"${outdated?' style="color:var(--warn)"':''}>${esc(midEll(osFull,20))}</div></td>
    <td class="ag-res-cell res-clickable" onclick="viewNode('${a.id}')" title="点击查看节点详情">${resCell}</td>
    <td class="ctr"><select class="ag-rp${rp==='auto'?'':' set'}" title="${rp==='auto'?'跟随：使用设置页的全局开关':rp==='on'?'公网：强制使用公网地址做回程探测':'关闭：不使用公网地址做回程探测'}" onchange="setAgentReverse('${a.id}',this.value)">
      <option value="auto"${rp==='auto'?' selected':''}>跟随</option>
      <option value="on"${rp==='on'?' selected':''}>公网</option>
      <option value="off"${rp==='off'?' selected':''}>关闭</option>
    </select></td>
    <td class="ctr"><div class="ag-status-cell"><span class="badge ${a.online?(driftSec>5?'warn':'ok'):'off'}"${driftTip}>${a.online?'在线':'离线'}</span><span class="muted">${fmtTime(a.last_seen)}</span></div></td>
    <td class="ag-note-td"><div class="ag-note${a.note?'':' empty'}" onclick="editNote(this)" data-id="${a.id}" data-name="${esc(a.name)}" data-note="${esc(a.note||'')}" data-tip="${a.note?'备注：'+esc(a.note)+'（点击编辑）':'点击添加备注'}">${a.note?esc(a.note):'＋'}</div></td>
    <td style="white-space:nowrap">
      <button class="ibtn ag-act danger" onclick="deleteAgent('${a.id}','${esc(a.name)}')" title="卸载删除：节点自动停止服务、删除程序与数据" aria-label="卸载删除"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 6h18M8 6V4h8v2M6 6l1 14h10l1-14M10 10v7M14 10v7"/></svg></button>
      <button class="ibtn ag-act${outdated?' ag-up':''}" onclick="upgradeAgent('${a.id}','${esc(a.name)}')" title="${isLatest?'重新下发当前版本 Agent 并刷新程序':'下发升级指令：节点自动下载新版 Agent 并重启'}" aria-label="${isLatest?'刷新':'升级'}"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M20 11a8 8 0 1 0-2 6M20 5v6h-6"/></svg></button>
      <button class="ibtn ag-act" onclick="renameAgent('${a.id}','${esc(a.name)}')" title="重命名节点" aria-label="重命名"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 20h9M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4z"/></svg></button>
      <button class="ibtn ag-act" onclick="resetAgentID('${a.id}','${esc(a.name)}')" title="重置节点 ID：节点下次心跳生成新 ID，任务与监控历史自动迁移" aria-label="重置节点 ID"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="1 4 1 10 7 10"/><path d="M3.5 15a9 9 0 1 0 2.1-9.4L1 10"/></svg></button>
      <button class="ibtn ag-act" onclick="syncAgentTime('${a.id}','${esc(a.name)}')" title="时间校准：立即下发 NTP 校时指令，节点下次心跳执行并回执结果（需节点具管理员/root 权限）" aria-label="时间校准"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="9"/><polyline points="12 7 12 12 15.5 14"/></svg></button>
    </td></tr>`;
  }, {tbody:'agentRows',bar:'agentsPager',filterBar:'agentsFilter',empty:'暂无节点，点击右上角「添加监控节点」',colspan:10,after:()=>updateSortArrows('agentHead',AG_SORT)});
  // 升级 / 刷新按钮：始终可用（版本号不变但主控内嵌 Agent 可能已更新），附带待升级数量供参考
  const ags = ov.agents||[];
  const oldCnt = ags.filter(a=>curVer && (!a.version || a.version!==curVer)).length;
  const bu = $('btnUpgradeAll');
  if(bu){
    bu.disabled = false;
    bu.textContent = oldCnt ? `⬆ 升级 / 刷新全部节点（待升级 ${oldCnt}）` : `⬆ 升级 / 刷新全部节点（${ags.length}）`;
    bu.title = oldCnt ? `给全部节点下发升级 / 刷新指令（其中 ${oldCnt} 个为旧版本）` : '全部节点已是最新版本，仍可重新下发内嵌 Agent 刷新程序';
  }
  // 卸载记录：有则显示"清除卸载记录"，避免误以为节点丢失
  const rb = $('btnClearRemoved');
  if(rb){
    const rm = ov.removed||0;
    rb.style.display = rm ? '' : 'none';
    rb.textContent = `清除卸载记录（${rm}）`;
  }
}
async function upgradeAgent(id,name){
  if(!confirm(`确定升级 / 刷新节点「${name}」的 Agent？\n\n节点将下载主控当前内嵌的 Agent（同版本也可用于刷新程序）、替换自身并重启，约 10 秒内不上报数据。`)) return;
  try{
    const r = await api('/api/v1/agent/upgrade',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({id})});
    toast(r.queued ? '升级指令已下发，节点将在下次心跳（≤5 秒）执行' : '节点不存在');
  }catch(e){ toast('升级失败：'+e.message); }
}
async function resetAgentID(id,name){
  if(!confirm(`确定重置节点「${name}」的节点 ID？\n\n节点将在下次心跳（≤5 秒）生成新 ID 并重新上线，该节点的任务与监控历史会自动迁移到新 ID，无需重启节点。\n适用于克隆机器 ID 冲突、需要更换节点身份等场景。`)) return;
  try{
    await api('/api/v1/agent/reset-id',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({id})});
    toast(`重置指令已下发，「${name}」将在下次心跳时启用新节点 ID`);
  }catch(e){ toast('重置失败：'+e.message); }
}
async function syncAgentTime(id,name){
  if(!confirm(`确定对节点「${name}」执行时间校准？\n\n主控将立即下发 NTP 校时指令，节点在下次心跳（≤5 秒）与设置的 NTP 服务器同步系统时钟，并回执校时结果（需节点具备管理员/root 权限）。`)) return;
  try{
    const r=await api('/api/v1/agent/timesync',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({id})});
    toast(r.queued ? `校时指令已下发，「${name}」将在下次心跳执行；结果可在节点详情查看` : '节点不存在');
  }catch(e){ toast('校时下发失败：'+e.message); }
}
async function upgradeAllAgents(){
  const ags=(G.overview&&G.overview.agents)||[];
  if(!ags.length) return toast('暂无节点');
  // 版本号不变但主控内嵌 Agent 可能已更新（如新增按节点上报实际探测 IP），
  // 因此不再按版本过滤，允许对所有节点重新下发程序；离线节点在下次心跳执行。
  if(!confirm(`确定给 ${ags.length} 个节点下发 Agent 刷新指令？\n\n节点会下载主控当前内嵌的 Agent 并重启，约 10 秒内不上报数据。`)) return;
  try{
    const r = await api('/api/v1/agent/upgrade',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({ids:ags.map(a=>a.id)})});
    toast(`已下发刷新指令：${r.queued} 个节点（在线 ${r.online}）`);
    refresh();
  }catch(e){ toast('升级失败：'+e.message); }
}
async function renameAgent(id,cur){
  const name = prompt('重命名节点（留空恢复为 Agent 上报名称）：', cur);
  if(name===null) return;
  try{
    await api('/api/v1/agent/rename',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({id,name:name.trim()})});
    toast(name.trim()?'已重命名为「'+name.trim()+'」':'已恢复 Agent 上报名称');
    refresh();
  }catch(e){toast('失败：'+e.message)}
}

// 编辑节点备注：点击列表「备注」单元格弹出输入框，留空清除；列表按宽度自动省略，悬浮看全文
async function editNote(el){
  const id=el.dataset.id, name=el.dataset.name, cur=el.dataset.note||'';
  const note = prompt(`节点「${name}」的备注描述（留空清除，最多 200 字）：`, cur);
  if(note===null) return;
  try{
    await api('/api/v1/agent/note',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({id,note:note.trim()})});
    toast(note.trim()?'备注已保存':'备注已清除');
    refresh();
  }catch(e){toast('失败：'+e.message)}
}
/* ===== 标签（节点 / 拨测任务共用） =====
   标签取值来自数据本身，不预设枚举；空值统一显示「无标签」并参与筛选。 */
function pgGroupOptions(list){
  const names=new Set();
  (list||[]).forEach(x=>{const g=String((x&&x.group)||'').trim(); if(g) names.add(g);});
  const opts=[{v:'__all__',t:'全部标签'},{v:'__none__',t:'无标签'}];
  [...names].sort((a,b)=>cmpName(a,b)).forEach(g=>opts.push({v:g,t:g}));
  return opts;
}
function pgGroupGet(x){ const g=String((x&&x.group)||'').trim(); return g||'__none__'; }
/* 由标签名生成稳定色相：同一标签名在所有节点/任务上颜色一致，刷新后不变。
   用字符串 hash 取模 360，跳过过于接近红/橙的区间以保证在明暗主题都清晰。 */
function groupColorVars(g){
  if(!g) return '';
  let h=0;
  for(let i=0;i<g.length;i++) h=(h*31+g.charCodeAt(i))>>>0;
  let hue=h%360;
  if(hue<20||hue>340) hue=(hue+40)%360; // 避开纯红，保证辨识度
  return `--gc:hsl(${hue},62%,46%);--gc-b:hsl(${hue},58%,62%);--gc-bg:hsl(${hue},70%,50%,.10)`;
}
function groupCellHtml(group,id,name,kind){
  const g=String(group||'').trim();
  return `<span class="ag-group${g?'':' empty'}" style="${groupColorVars(g)}" data-id="${esc(id)}" data-name="${esc(name)}" data-group="${esc(g)}" data-kind="${kind}" onclick="editGroupCell(this)" data-tip="${g?'标签：'+esc(g)+'（点击修改）':'点击设置标签'}">${g?esc(g):'＋'}</span>`;
}
// 收集当前所有节点/任务已有的标签（去重、排序）；标签编辑弹窗与任务弹窗候选共用。
function collectGroups(){
  const set=new Set();
  (((G.overview&&G.overview.agents)||[]).concat(G.tasks||[],((G.overview&&G.overview.tasks)||[]))).forEach(x=>{if(x&&x.group) set.add(String(x.group).trim());});
  return [...set].filter(Boolean).sort(cmpName);
}
/* 标签选择弹窗：输入框（自由输入/留空清除）+ 已有标签 chips（点击即填）。
   返回 Promise<string|null>：null=取消，字符串（可能为空）=确定。JS 动态创建，覆盖所有页面。 */
function askGroup(title,cur){
  return new Promise(resolve=>{
    const groups=collectGroups();
    let mask=document.getElementById('groupPickMask');
    if(!mask){
      mask=document.createElement('div');
      mask.className='modal-mask'; mask.id='groupPickMask';
      mask.innerHTML='<div class="modal" id="groupPickModal" style="width:520px;max-width:94vw;padding:20px 24px">'
        +'<h3 id="gpTitle">设置标签</h3>'
        +'<div class="field"><label>标签名（留空 = 无标签，最多 32 字）</label><input id="gpInput" placeholder="输入新标签或从下方选择" autocomplete="off" maxlength="32"></div>'
        +'<div id="gpExisting" style="margin-top:12px"></div>'
        +'<div class="actions"><button type="button" class="btn sm" id="gpCancel">取消</button>'
        +'<button type="button" class="btn sm" id="gpClear">清除标签</button>'
        +'<button type="button" class="btn primary sm" id="gpSave">保存</button></div></div>';
      document.body.appendChild(mask);
      mask.addEventListener('click',e=>{ if(e.target===mask && mask._finish) mask._finish(null); });
      document.getElementById('gpCancel').onclick=()=>mask._finish&&mask._finish(null);
      document.getElementById('gpClear').onclick=()=>mask._finish&&mask._finish('');
      document.getElementById('gpSave').onclick=()=>mask._finish&&mask._finish(document.getElementById('gpInput').value.trim());
      document.getElementById('gpInput').addEventListener('keydown',e=>{ if(e.key==='Enter'&&mask._finish) mask._finish(document.getElementById('gpInput').value.trim()); });
    }
    function finish(v){
      mask.classList.remove('show');
      mask._finish=null;
      document.removeEventListener('keydown',onKey);
      resolve(v);
    }
    mask._finish=finish;
    function onKey(e){ if(e.key==='Escape') finish(null); }
    document.getElementById('gpTitle').textContent=title;
    const inp=document.getElementById('gpInput'); inp.value=cur||'';
    const ex=document.getElementById('gpExisting');
    if(groups.length){
      ex.innerHTML='<div class="muted" style="font-size:11px;margin-bottom:6px">已有标签（点击填入）</div>'
        +'<div class="gp-chips">'+groups.map(g=>`<button type="button" class="gp-chip" style="${groupColorVars(g)}" data-g="${esc(g)}">${esc(g)}</button>`).join('')+'</div>';
      ex.querySelectorAll('.gp-chip').forEach(b=>{ b.onclick=()=>{ inp.value=b.dataset.g; inp.focus(); }; });
    }else{ ex.innerHTML='<div class="muted" style="font-size:11px">暂无已有标签，可直接输入新标签名</div>'; }
    mask.classList.add('show');
    document.addEventListener('keydown',onKey);
    setTimeout(()=>{ inp.focus(); inp.select(); },0);
  });
}
async function editGroupCell(el){
  const id=el.dataset.id, name=el.dataset.name, kind=el.dataset.kind, cur=el.dataset.group||'';
  const g=await askGroup(`「${name}」的标签`,cur);
  if(g===null) return;
  const val=g.trim();
  try{
    if(kind==='agent'){
      await api('/api/v1/agent/group',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({id,group:val})});
    }else{
      await api('/api/v1/tasks/batch',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({action:'patch',ids:[id],fields:{set_group:true,group:val}})});
    }
    toast(val?('标签已设为「'+val+'」'):'标签已清除');
    refresh(); if(kind==='task') loadTasks();
  }catch(e){toast('失败：'+e.message)}
}
function clearSelByCls(cls,allId){
  document.querySelectorAll('.'+cls).forEach(x=>x.checked=false);
  const a=$(allId); if(a){a.checked=false; a.indeterminate=false;}
  updateSelBar(cls);
}
/* 批量设置标签：对当前勾选的节点 / 任务统一设置（留空 = 清除）。
   任务的勾选框在总览页为 dashSel、任务页为 tkSel，按页面与兜底顺序取。 */
async function batchSetGroup(kind){
  const isAgent = kind==='agent';
  let cls = isAgent ? 'agSel' : (PAGE==='dash' ? 'dashSel' : 'tkSel');
  let ids = selIDs(cls);
  if(!ids.length && !isAgent) ids = selIDs(PAGE==='dash' ? 'tkSel' : 'dashSel');
  if(!ids.length) return toast('请先勾选'+(isAgent?'节点':'任务'));
  const g = await askGroup(`给选中的 ${ids.length} 个${isAgent?'节点':'任务'}设置标签`, '');
  if(g===null) return;
  const val = g.trim();
  try{
    let affected = ids.length;
    if(isAgent){
      const r = await api('/api/v1/agent/group',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({ids,group:val})});
      affected = r.affected ?? ids.length;
      if(typeof agClearSel==='function') agClearSel();
    }else{
      const r = await api('/api/v1/tasks/batch',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({action:'patch',ids,fields:{set_group:true,group:val}})});
      affected = r.affected ?? ids.length;
      if(PAGE==='dash' && typeof dashClearSel==='function') dashClearSel();
      else clearSelByCls('tkSel','tkSelAll');
    }
    toast(`已给 ${affected} 个${isAgent?'节点':'任务'}${val?('设为「'+val+'」'):'清除标签'}`);
    refresh(); if(!isAgent && typeof loadTasks==='function') loadTasks();
  }catch(e){toast('失败：'+e.message)}
}
async function deleteAgent(id,name){
  if(!confirm(`卸载删除节点「${name}」？\n\n节点会自动停止服务、删除 Agent 程序与数据，并从列表移除，不会再自动上线。\n主控侧同时清理其拨测数据与任务引用。`)) return;
  try{
    await api('/api/v1/agent/delete?id='+encodeURIComponent(id),{method:'DELETE'});
    toast('已下发卸载指令，节点已立即从列表移除；离线节点上线后自动清理程序');
    // 本地乐观更新：先直接从内存数据里剔除该节点并立即重绘，
    // 用户无需等待网络往返就能看到节点消失；同时关闭可能开着的该节点详情弹窗。
    if(G.overview && Array.isArray(G.overview.agents)){
      G.overview.agents = G.overview.agents.filter(a=>a.id!==id);
      if(NODE_INFO_ID===id && $('nodeInfoMask')) $('nodeInfoMask').classList.remove('show');
      renderTab();
    }
    // 强制刷新：绕过可能被挂住的旧 REFRESH_P，与服务端对齐最终状态。
    // 请求代数保证删除前发出的旧响应即使晚到也不会覆盖这次的剔除结果。
    await refresh(true);
  }catch(e){toast('失败：'+e.message)}
}
async function clearRemoved(){
  const n=(G.overview&&G.overview.removed)||0;
  if(!n) return toast('没有卸载记录');
  if(!confirm(`清除 ${n} 条卸载记录？\n\n清除后这些节点 ID 可以重新接入主控（程序已卸载的机器重新安装即可）。`)) return;
  try{
    const r=await api('/api/v1/agent/removed',{method:'DELETE'});
    toast(`已清除 ${r.cleared} 条卸载记录`);
    refresh();
  }catch(e){toast('失败：'+e.message)}
}
/* ---------- 节点批量操作 ---------- */
async function batchUpgradeAgents(){
  const ids=selIDs('agSel'); if(!ids.length) return toast('请先勾选节点');
  if(!confirm(`确定给选中的 ${ids.length} 个节点下发 Agent 刷新 / 升级指令？\n\n节点会下载主控当前内嵌的 Agent 并重启，约 10 秒内不上报数据。`)) return;
  try{
    const r=await api('/api/v1/agent/upgrade',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({ids})});
    toast(`已下发刷新指令：${r.queued} 个节点`);
    agClearSel(); refresh();
  }catch(e){toast('升级失败：'+e.message)}
}
async function batchDeleteAgents(){
  const ids=selIDs('agSel'); if(!ids.length) return toast('请先勾选节点');
  if(!confirm(`确定卸载删除选中的 ${ids.length} 个节点？\n\n节点会自动停止服务、删除 Agent 程序与数据，并从列表移除，不会再自动上线；主控侧同时清理其拨测数据与任务引用。`)) return;
  try{
    for(const id of ids){ await api('/api/v1/agent/delete?id='+encodeURIComponent(id),{method:'DELETE'}); }
    toast(`已下发 ${ids.length} 个节点的卸载指令`);
    // 与单个删除一致：本地立即剔除并关闭已删节点的详情弹窗，再与服务端对齐。
    if(G.overview && Array.isArray(G.overview.agents)){
      const set=new Set(ids);
      G.overview.agents = G.overview.agents.filter(a=>!set.has(a.id));
      if(set.has(NODE_INFO_ID) && $('nodeInfoMask')) $('nodeInfoMask').classList.remove('show');
      renderTab();
    }
    agClearSel(); await refresh(true);
  }catch(e){toast('失败：'+e.message)}
}
function agClearSel(){
  document.querySelectorAll('.agSel').forEach(x=>x.checked=false);
  const a=$('agSelAll'); if(a){a.checked=false; a.indeterminate=false;}
  updateSelBar('agSel');
}
async function setAgentReverse(id,mode){
  try{
    await api('/api/v1/agent/reverse',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({id,mode})});
    toast(mode==='auto'?'已设为跟随全局':mode==='on'?'已开启公网回程探测':'已关闭公网回程探测');
  }catch(e){toast('设置失败：'+e.message)}
}

/* ---------- 节点机器信息卡片（点击节点名弹出） ---------- */
function fmtBytes(b){
  if(!b||b<=0) return '-';
  const u=['B','KB','MB','GB','TB']; let i=0;
  while(b>=1024&&i<u.length-1){b/=1024;i++;}
  return b.toFixed(i===0||b>=100?0:1)+' '+u[i];
}
function fmtUptime(sec){
  if(!sec||sec<=0) return '-';
  const d=Math.floor(sec/86400), h=Math.floor(sec%86400/3600), m=Math.floor(sec%3600/60);
  return (d?d+' 天 ':'')+((d||h)?h+' 小时 ':'')+m+' 分钟';
}
// 虚拟化与电池状态的中文标签（对标 Beszel 的运行环境标识）
const VIRT_LB={physical:'物理机',kvm:'KVM 虚拟机',vmware:'VMware 虚拟机',hyperv:'Hyper-V 虚拟机',
  virtualbox:'VirtualBox 虚拟机',xen:'Xen 虚拟机',qemu:'QEMU 虚拟机',parallels:'Parallels 虚拟机',
  docker:'Docker 容器',podman:'Podman 容器',esxi:'VMware ESXi',vm:'虚拟机',
  alibaba:'阿里云 ECS',tencent:'腾讯云 CVM',huawei:'华为云 ECS',volcengine:'火山引擎',baidu:'百度智能云',
  jdcloud:'京东云',ucloud:'UCloud 云',qingcloud:'青云',ctyun:'天翼云',cmcloud:'移动云',unicom:'联通云',
  oracle:'Oracle Cloud',ibm:'IBM Cloud',aws:'AWS EC2',gcp:'Google Cloud',openstack:'OpenStack'};
const BAT_LB={charging:'充电中',discharging:'放电中',full:'已充满',idle:'已接电源',unknown:'状态未知'};
// CPU 核心文案：逻辑线程数 + 物理核心数同时展示（物理核心读不到时只显示线程）。
function cpuCoreText(s){
  const th=Number(s&&s.cpu_cores)||0, ph=Number(s&&s.phys_cores)||0;
  if(!th&&!ph) return '-';
  if(ph>0&&th>0&&ph!==th) return `${th} 线程 · ${ph} 物理核心`;
  if(ph>0&&ph===th) return `${th} 核心（无超线程）`;
  return `${th||ph} 线程`;
}
// 内存条文案：3 × 16 GB · DDR4-3200 · 共 48 GB（读不到 SMBIOS 内存信息时整项隐藏）。
function memModuleText(s){
  const mods=(s&&s.mem_modules)||[];
  if(!mods.length) return '';
  const g=new Map();
  for(const m of mods){
    const gb=Math.round((Number(m.s)||0)/1073741824);
    if(gb>0) g.set(gb,(g.get(gb)||0)+1);
  }
  const parts=[...g.entries()].sort((a,b)=>a[0]-b[0]).map(([gb,n])=>`${n} 根 × ${gb} GB`);
  const sp=Math.max(...mods.map(m=>Number(m.sp)||0));
  const ty=(mods.find(m=>m.t)||{}).t||'';
  const spec=[ty,sp?`${ty?'-':''}${sp} MHz`:''].filter(Boolean).join('').replace(/^-/,'');
  return parts.join(' + ')+(spec?` · ${spec}`:'')+`<div class="ni-sub">共 ${fmtBytes(Number(s.mem_total)||0)}</div>`;
}

function niItem(k,v,extra){
  return `<div class="ni-item"${extra?` style="${extra}"`:''}><div class="ni-k">${k}</div><div class="ni-v">${v}</div></div>`;
}
function niPctCard(p,label,sub1,sub2){
  if(!isFinite(p)) p=0;
  const cls=p>=90?'bad':p>=70?'warn':'';
  return `<div class="ni-item">
    <div style="display:flex;justify-content:space-between;align-items:baseline;gap:8px">
      <span class="ni-k">${esc(label)}</span><span class="ni-v" style="margin:0">${p.toFixed(1)}%</span>
    </div>
    <div class="pbar"><i class="${cls}" style="width:${Math.min(Math.max(p,0),100).toFixed(1)}%"></i></div>
    <div class="pbar-sub"><span>${esc(sub1||'')}</span><span>${esc(sub2||'')}</span></div>
  </div>`;
}
let NODE_INFO_ID = null; // 当前节点详情弹窗对应的节点 ID，供刷新按钮重绘
function viewNode(id, force){
  const findNode=()=>((G.overview&&G.overview.agents)||[]).find(x=>x.id===id);
  let a=findNode();
  if(!a && !force){
    // 列表里点得到、数据里却找不到，多半是刚删除或数据尚未刷新到位：
    // 自动强制刷新一次再判断，避免用户手动点 ⟳ 仍反复弹「不存在」。
    refresh(true).then(()=>{
      const b=findNode();
      if(b){ viewNode(id,true); }
      else{ toast('该节点已不存在或列表尚未刷新，请点 ⟳ 刷新后重试'); }
    }).catch(()=>toast('该节点已不存在或列表尚未刷新，请点 ⟳ 刷新后重试'));
    return;
  }
  if(!a){ toast('该节点已不存在或列表尚未刷新，请点 ⟳ 刷新后重试'); return; }
  NODE_INFO_ID = id;
  const s=a.sysinfo||null;
  const fmtRate=r=>r>0?fmtBytes(Math.round(r))+'/s':'-';
  const fmtMbps=r=>r>0?(r*8/1e6).toFixed(2)+' Mbps':'-';
  let html=`<div style="display:flex;align-items:center;gap:10px;margin-bottom:14px;padding-right:150px;flex-wrap:wrap">
    <h3 style="margin:0">${esc(a.name)}</h3>
    <span class="badge ${a.online?'ok':'off'}">${a.online?'在线':'离线'}</span>
    <span class="muted" style="font-size:11px">${esc(a.hostname||'')} · Agent v${esc(a.version||'-')}</span>
  </div>`;
  if(s){
    html+=`<div class="ni-sec"><h4>🖥 运行环境</h4><div class="ni-grid">
      ${niItem('操作系统',esc(s.os_name||'-')+(s.os_version?`<div class="ni-sub">${esc(s.os_version)}</div>`:''))}
      ${niItem(/windows/i.test(s.os_name||'')?'系统版本':'内核版本',esc(s.kernel||'-'))}
      ${niItem('硬件架构',esc(s.arch||'-'))}
      ${s.hw_model?niItem('设备型号',esc(s.hw_model),'span 2'):''}
      ${niItem('CPU 型号',esc(s.cpu_model||'-'),'span 2')}
      ${niItem('CPU 核心',cpuCoreText(s))}
      ${s.cpu_freq_mhz>0?niItem('CPU 频率',s.cpu_freq_mhz.toFixed(0)+' MHz'+(s.cpu_max_freq_mhz>0?`<div class="ni-sub">最大 ${s.cpu_max_freq_mhz.toFixed(0)} MHz</div>`:'')):''}
      ${memModuleText(s)?niItem('内存条',memModuleText(s),'span 2'):''}
      ${niItem('节点 ID',`<span class="mono" style="font-size:11px">${esc(a.id)}</span>`)}
      ${agentIPv4Lines(a).map(x=>niItem(x.label,`<span class="mono" style="font-size:11px">${esc(x.ip)}</span>${geoSpan(x.ip)}`)).join('')}
      ${a.ip6?niItem('IPv6 地址',`<span class="mono" style="font-size:11px;word-break:break-all">${esc(a.ip6)}</span>`):''}
      ${a.public_ip6?niItem('IPv6 出口',`<span class="mono" style="font-size:11px;word-break:break-all">${esc(a.public_ip6)}</span>`):''}
      ${niItem('系统平台',esc(a.os||'-'))}
      ${s.virt?niItem('运行环境',esc(VIRT_LB[s.virt]||s.virt)):''}
      ${niItem('MTR 能力',a.has_mtr?'✓ 支持':'✗ 不支持')}
      ${niItem('首次接入',fmtTime(a.first_seen))}
      ${s.boot_time?niItem('启动时间',fmtTime(s.boot_time*1000)):''}
    </div></div>`;
    html+=`<div class="ni-sec"><h4>📡 运行状态</h4><div class="ni-grid">
      ${niItem('最近心跳',fmtTime(a.last_seen))}
      ${niItem('系统时钟偏差',a.clock_offset_ms?`${a.clock_offset_ms>0?'慢':'快'} ${Math.abs(a.clock_offset_ms)} ms`:'已同步（0 ms）')}
      ${a.time_sync_last_at?niItem('上次校时',`<span data-tip="${a.time_sync_last_msg?esc(a.time_sync_last_msg):''}">${esc(a.time_sync_last_at)} · ${a.time_sync_last_ok?'成功':'失败'}</span>`):''}
      ${niItem('运行时长',fmtUptime(s.uptime_sec))}
      ${niItem('进程数',s.procs>0?s.procs:'-')}
      ${(s.tcp_est||0)+(s.tcp_listen||0)+(s.tcp_tw||0)+(s.tcp_cw||0)>0?niItem('TCP 连接总数',(s.tcp_est||0)+(s.tcp_listen||0)+(s.tcp_tw||0)+(s.tcp_cw||0)):''}
      ${s.load?niItem('Load（1 / 5 / 15 分钟）',esc(s.load),'span '+(s.tcp_est||s.tcp_listen||s.tcp_tw||s.tcp_cw?'2':'4')):''}
    </div></div>`;
    html+=`<div class="ni-sec"><h4>📊 资源快照</h4><div class="ni-grid g3">`;
    if(s.cpu_percent>0) html+=niPctCard(s.cpu_percent,'CPU 使用','当前 '+s.cpu_percent.toFixed(1)+'%','');
    html+=niPctCard(s.mem_total?(s.mem_used/s.mem_total*100):0,'内存使用',
      fmtBytes(s.mem_used)+' / '+fmtBytes(s.mem_total),
      s.swap_total?('Swap 已用 '+fmtBytes(s.swap_used)+' / '+fmtBytes(s.swap_total)):'');
    html+=niPctCard(s.disk_total?((s.disk_total-s.disk_free)/s.disk_total*100):0,'磁盘使用',
      fmtBytes(s.disk_total-s.disk_free)+' / '+fmtBytes(s.disk_total),
      s.disk_count?('磁盘数量 '+s.disk_count):'');
    if(s.gpu_usage>0||s.gpu_mem_total>0){
      html+=niPctCard(s.gpu_usage||0,'GPU 使用',
        s.gpu_mem_total?('显存 '+fmtBytes(s.gpu_mem_used)+' / '+fmtBytes(s.gpu_mem_total)):(s.gpu_model||''),
        s.gpu_power>0?s.gpu_power.toFixed(0)+' W':'');
    }
    if(s.battery_state){
      html+=niPctCard(s.battery_pct>0?s.battery_pct:0,'电池电量',BAT_LB[s.battery_state]||'',s.battery_pct>=0?(s.battery_pct+'%'):'');
    }
    // 按分区明细：与上方两张趋势图（使用率 / IO）使用同一分区名，便于对照。
    if(s.disk_vols&&s.disk_vols.length){
      html+=`<div class="ni-item" style="grid-column:1/-1">
        <span class="ni-k">🗂️ 分区使用</span>
        <div class="dev-rates">${s.disk_vols.map(v=>`<span><b class="dk">${esc(v.n)}</b> ${fmtBytes(v.u||0)} / ${fmtBytes(v.t||0)}（${(v.p||0).toFixed(1)}%）</span>`).join('')}</div>
      </div>`;
    }
    if(s.net_rx||s.net_tx){
      html+=`<div class="ni-item" style="grid-column:1/-1">
        <span class="ni-k">🌐 网络流量</span>
        <div class="ni-net">
          <div class="nblock"><div class="t">实时速率</div><div class="v">↓ ${fmtMbps(s.net_rx_rate)} <small>/</small> ↑ ${fmtMbps(s.net_tx_rate)}</div></div>
          <div class="nblock"><div class="t">累计接收</div><div class="v">↓ ${fmtBytes(s.net_rx)}</div></div>
          <div class="nblock"><div class="t">累计发送</div><div class="v">↑ ${fmtBytes(s.net_tx)}</div></div>
        </div>
        ${(s.tcp_est||s.tcp_listen||s.tcp_tw||s.tcp_cw)?`<div class="tcp-chips">
          <span>ESTABLISHED<b>${s.tcp_est||0}</b></span><span>LISTEN<b>${s.tcp_listen||0}</b></span><span>TIME_WAIT<b>${s.tcp_tw||0}</b></span><span>CLOSE_WAIT<b>${s.tcp_cw||0}</b></span>
        </div>`:''}
      </div>`;
    }
    if(s.gpu_model){
      const gbits=[];
      if(s.gpu_mem_total) gbits.push(`<span><b class="dk">显存</b> ${fmtBytes(s.gpu_mem_used)} / ${fmtBytes(s.gpu_mem_total)}</span>`);
      if(s.gpu_power>0) gbits.push(`<span><b class="dk">功耗</b> ${s.gpu_power.toFixed(0)} W</span>`);
      if(s.gpu_temp>0) gbits.push(`<span><b class="dk">温度</b> ${Number(s.gpu_temp).toFixed(1)}°C</span>`);
      html+=`<div class="ni-item" style="grid-column:1/-1"><span class="ni-k">🎮 显卡</span>
        <div class="ni-v" style="font-size:12px;word-break:break-word">${esc(s.gpu_model)}</div>
        ${gbits.length?`<div class="dev-rates">${gbits.join('')}</div>`:''}</div>`;
    }
    if(s.fans&&s.fans.length){
      html+=`<div class="ni-item" style="grid-column:1/-1"><span class="ni-k">🌀 风扇转速</span>
        <div class="dev-rates">${s.fans.map(f=>`<span><b class="dk">${esc(f.n)}</b> ${f.r} RPM</span>`).join('')}</div></div>`;
    }
    html+=`</div></div>`;
    // 磁盘健康（SMART）：型号 / 健康判定 / 温度 / 通电小时 / SSD 剩余寿命。
    // Agent 未安装 smartmontools（Linux）或非管理员（Windows）时该板块整体不展示。
    if(s.disk_health&&s.disk_health.length){
      html+=`<div class="ni-sec"><h4>💿 磁盘健康（SMART）</h4><div class="ni-grid">`;
      for(const d of s.disk_health){
        const badge=d.h==='PASSED'?'<span class="badge ok">健康</span>':d.h==='FAILED'?'<span class="badge off">异常</span>':'<span class="badge">未知</span>';
        const bits=[];
        if(d.t>0) bits.push(Number(d.t).toFixed(0)+'°C');
        if(d.hr>0) bits.push('通电 '+d.hr+' 小时');
        if(d.l>0) bits.push('寿命 '+d.l+'%');
        html+=`<div class="ni-item">
          <div style="display:flex;align-items:center;justify-content:space-between;gap:6px"><span class="ni-k mono">${esc(d.n||'-')}</span>${badge}</div>
          <div class="ni-v" style="font-size:12px;word-break:break-word">${esc(d.m||'未上报型号')}</div>
          ${bits.length?`<div class="ni-sub">${esc(bits.join(' · '))}</div>`:''}
        </div>`;
      }
      html+=`</div></div>`;
    }
  }else{
    html+=`<p class="muted" style="font-size:11.5px;margin-top:0">该节点 Agent 版本较旧，未上报机器详细信息；升级节点 Agent 后可查看运行环境 / 资源快照。</p>`;
  }
  html+=`<div class="ni-sec ni-trend">
    <div class="ni-trend-hd">
      <h4>📈 历史趋势</h4>
      <div class="ni-trend-tools">
        <select id="niRangeSel" class="tr-sel" onchange="niSetRange(this.value)">
          ${Object.keys(NI_LB).map(k=>`<option value="${k}">${NI_LB[k]}</option>`).join('')}
        </select>
        <button class="btn sm" onclick="niCustomToggle()">自定义时间</button>
      </div>
    </div>
    <div class="ni-custom" id="niCustomBar">
      <span>从</span><input type="datetime-local" id="niFromDt"><span>至</span><input type="datetime-local" id="niToDt">
      <button class="btn sm primary" onclick="niCustomApply()">应用</button>
      <button class="btn sm" onclick="niCustomCancel()">取消</button>
    </div>
    <div class="trend-grid" id="niTrendBody"><div class="trend-empty">正在加载历史趋势…</div></div>
  </div>`;
  $('nodeInfoBody').innerHTML=html;
  show('nodeInfoMask');
  if(NI_TREND.agentID!==id){ NI_TREND={agentID:id,samples:[],view:[]}; force=true; }
  const sel=$('niRangeSel'); if(sel) sel.value=NI_RANGE.key;
  if($('niCustomBar')) $('niCustomBar').style.display=NI_RANGE.key==='custom'?'flex':'none';
  if(NI_RANGE.key==='rt') startNiTimer(); else stopNiTimer();
  loadNodeHistory(force===true);
  // 归属地异步查询完成后，若弹窗仍开着则重绘补上（不重复拉历史）
  if(a.public_ip) lookupGeo([a.public_ip]).then(changed=>{
    if(changed && $('nodeInfoMask').classList.contains('show')) viewNode(id,false);
  });
}
// 节点详情刷新：重新拉取最新 overview 数据并重绘弹窗（不关闭弹窗）
async function refreshNodeInfo(btn){
  if(!NODE_INFO_ID) return;
  if(btn){ btn.disabled=true; btn.classList.add('spinning'); }
  try{ await refresh(); }catch(e){ console.error(e); }
  const id = NODE_INFO_ID;
  if(id && $('nodeInfoMask') && $('nodeInfoMask').classList.contains('show')) viewNode(id,true);
  if(btn){ btn.disabled=false; btn.classList.remove('spinning'); }
}

/* ===== 节点资源历史趋势：CPU / 内存 / 网络流量 / 磁盘 IO ===== */
const NI_LB = {rt:'实时（30分钟）', '1h':'1小时', '6h':'6小时', '24h':'24小时', all:'全部（保留期）', custom:'自定义时间'};
const NI_SEC = {'1h':3600, '6h':21600, '24h':86400};
let NI_RANGE = {key:'rt', from:0, to:0};
let NI_TREND = {agentID:'', samples:[], view:[]};
let NI_TIMER = null, NI_REQ = 0;
function stopNiTimer(){ if(NI_TIMER){ clearInterval(NI_TIMER); NI_TIMER=null; } }
function startNiTimer(){
  if(NI_TIMER) return;
  NI_TIMER = setInterval(()=>{
    const mask=$('nodeInfoMask');
    if(!mask || !mask.classList.contains('show') || NI_RANGE.key!=='rt'){ stopNiTimer(); return; }
    loadNodeHistory(true);
  }, 60000);
}
function niSetRange(key){
  if(key==='custom'){
    NI_RANGE={key:'custom', from:NI_RANGE.from||serverNow()-3600*1000, to:NI_RANGE.to||0};
    const sel=$('niRangeSel'); if(sel) sel.value='custom';
    const bar=$('niCustomBar'); if(bar) bar.style.display='flex';
    const fmt=ms=>{ if(!ms) return ''; const d=new Date(ms), p=n=>String(n).padStart(2,'0');
      return `${d.getFullYear()}-${p(d.getMonth()+1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`; };
    $('niFromDt').value=fmt(NI_RANGE.from); $('niToDt').value=fmt(NI_RANGE.to);
    stopNiTimer();
    return;
  }
  NI_RANGE={key, from:key==='all'?0:(key==='rt'?serverNow()-30*60*1000:serverNow()-NI_SEC[key]*1000), to:0};
  const bar=$('niCustomBar'); if(bar) bar.style.display='none';
  if(key==='rt') startNiTimer(); else stopNiTimer();
  loadNodeHistory(true);
}
function niCustomToggle(){
  const bar=$('niCustomBar'); if(!bar) return;
  if(NI_RANGE.key==='custom'){ niSetRange('rt'); return; }
  niSetRange('custom');
}
function niCustomCancel(){
  const bar=$('niCustomBar'); if(bar) bar.style.display='none';
  niSetRange('rt');
}
function niCustomApply(){
  const fv=$('niFromDt').value, tv=$('niToDt').value;
  const f=fv?new Date(fv).getTime():0, t=tv?new Date(tv).getTime():0;
  if(fv&&isNaN(f)||tv&&isNaN(t)) return toast('请选择有效的起止时间');
  if(f&&t&&f>t) return toast('开始时间不能晚于结束时间');
  NI_RANGE={key:'custom', from:f, to:t};
  const bar=$('niCustomBar'); if(bar) bar.style.display='none';
  stopNiTimer();
  loadNodeHistory(true);
}
function niDownsample(arr,max){
  if(!arr||arr.length<=max) return arr||[];
  const step=(arr.length-1)/(max-1), out=[];
  for(let i=0;i<max;i++) out.push(arr[Math.round(i*step)]);
  return out;
}
function niNiceMax(v){
  if(!isFinite(v)||v<=0) return 1;
  for(const s of [0.1,0.25,0.5,1,2,4,8,16,32,64,128,256,512,1024]) if(v<=s) return s;
  return Math.ceil(v/1024)*1024;
}
function niFmtAxis(v,kind){
  if(kind==='pct') return v.toFixed(0)+'%';
  if(kind==='temp') return v.toFixed(0)+'°C';
  if(v===0) return '0';
  return v<1?v.toFixed(2):v.toFixed(v%1?1:0);
}
// 多设备曲线配色：网卡/硬盘按设备区分，同类设备的收发(读写)用深浅两色
const NI_DEV_COLORS=['#3b82f6','#22c55e','#f59e0b','#a855f7','#06b6d4','#ef4444','#84cc16','#ec4899','#14b8a6','#f97316','#6366f1','#a3a3a3'];
function niDevNames(pts,field){
  const names=[];
  (pts||[]).forEach(p=>(p[field]||[]).forEach(d=>{
    if(d && d.n && !names.includes(d.n)) names.push(d.n);
  }));
  return names.slice(0,12); // 与主控采样每节点最多 16 个设备保持一致
}
function niSeries(id,pts){
  pts = pts || NI_TREND.view || NI_TREND.samples || [];
  if(id==='cpu') return [{key:'cpu',label:'使用率',color:'#2f6fed',unit:'pct'}];
  if(id==='mem') return [{key:'mem',label:'使用率',color:'#22c55e',unit:'pct'}];
  if(id==='temp') return [
    {key:'ct',label:'CPU 温度',color:'#f59e0b',unit:'temp'},
    {key:'gt',label:'GPU 温度',color:'#a855f7',unit:'temp'},
    {key:'bt',label:'主板温度',color:'#06b6d4',unit:'temp'},
    {key:'dt',label:'硬盘温度',color:'#ef4444',unit:'temp'}
  ];
  if(id==='net'){
    const names=niDevNames(pts,'ni');
    if(!names.length) return [ // 兼容没有按网卡明细的老采样
      {key:'tx',label:'上行',color:'#3b82f6',unit:'mbps'},
      {key:'rx',label:'下行',color:'#22c55e',unit:'mbps'}
    ];
    return names.flatMap((n,i)=>{
      const c=NI_DEV_COLORS[i%NI_DEV_COLORS.length];
      return [
        {key:`ni_rx_${i}`,label:`${n} 下行`,color:c,unit:'mbps',field:'ni',dev:n,side:'a'},
        {key:`ni_tx_${i}`,label:`${n} 上行`,color:c,unit:'mbps',field:'ni',dev:n,side:'b',dim:true}
      ];
    });
  }
  if(id==='usage'){
    const names=niDevNames(pts,'du');
    if(!names.length) return [];
    return names.map((n,i)=>({
      key:`du_${i}`,label:n,color:NI_DEV_COLORS[i%NI_DEV_COLORS.length],
      unit:'pct',field:'du',dev:n
    }));
  }
  const names=niDevNames(pts,'di');
  if(!names.length) return [ // 兼容没有按硬盘明细的老采样
    {key:'dw',label:'写入',color:'#22c55e',mb:true,unit:'mb'},
    {key:'dr',label:'读取',color:'#3b82f6',mb:true,unit:'mb'}
  ];
  return names.flatMap((n,i)=>{
    const c=NI_DEV_COLORS[i%NI_DEV_COLORS.length];
    return [
      {key:`di_rd_${i}`,label:`${n} 读取`,color:c,mb:true,unit:'mb',field:'di',dev:n,side:'a'},
      {key:`di_wr_${i}`,label:`${n} 写入`,color:c,mb:true,unit:'mb',field:'di',dev:n,side:'b',dim:true}
    ];
  });
}
function niVal(p,s){
  let v;
  if(s.dev){
    const list=s.field==='ni'?p.ni:s.field==='du'?p.du:p.di;
    const d=(list||[]).find(x=>x && x.n===s.dev);
    v=d ? (s.field==='du' ? (d.p||0) : (d[s.side]||0)) : 0;
  }else{
    v=p[s.key]||0;
  }
  if(s.unit==='mbps') return v/125000; // B/s -> Mbps（1 Mbps = 125000 B/s）
  return s.mb ? v/1048576 : v;
}
function niStatText(v,unit){
  if(unit==='pct') return v.toFixed(1)+'%';
  if(unit==='temp') return v.toFixed(1)+'°C';
  if(unit==='mbps') return v.toFixed(2)+' Mbps';
  return v.toFixed(2)+' MB/s';
}
function niLegend(pts,id){
  const series=niSeries(id,pts).filter(s=>id!=='temp'||pts.some(p=>(p[s.key]||0)>0));
  if(!series.length) return `<div class="trend-legend muted">${id==='usage'?'暂无分区使用率数据（升级 Agent 后开始采集）':'该节点暂不支持温度采集'}</div>`;
  return `<div class="trend-legend">${series.map(s=>{
    // 温度：0 表示该时刻没读到（不是 0°C），不能计入平均/当前值
    const vals=pts.map(p=>niVal(p,s)).filter(v=>s.unit!=='temp'||v>0);
    const cur=vals[vals.length-1]||0, avg=vals.reduce((a,b)=>a+b,0)/(vals.length||1), mx=Math.max(...vals,0);
    const op=s.dim?'.6':'1';
    return `<span><i style="background:${s.color};opacity:${op}"></i><b>${esc(s.label)}</b> 当前 ${niStatText(cur,s.unit)} · 平均 ${niStatText(avg,s.unit)} · 最大 ${niStatText(mx,s.unit)}</span>`;
  }).join('')}</div>`;
}
/* 与拨测大图复用 smoothPath（PCHIP），多序列面积渐变 + 悬停命中列 */
function trendChart(pts,opts){
  const w=opts.w||520, h=opts.h||150, padL=44, padR=10, padT=10, padB=22;
  const cw=w-padL-padR, ch=h-padT-padB, base=padT+ch, kind=opts.unit||'';
  const series=niSeries(opts.id,pts);
  const all=pts.flatMap(p=>series.map(s=>niVal(p,s)));
  const max=opts.max||niNiceMax(Math.max(...all,0));
  let defs='', grid='', curves='', hits='', axis='';
  for(let g=0;g<=4;g++){
    const gy=padT+ch-ch*g/4;
    grid+=`<line x1="${padL}" y1="${gy.toFixed(1)}" x2="${w-padR}" y2="${gy.toFixed(1)}" stroke="${g===4?'var(--cg2)':'var(--cg)'}" stroke-dasharray="3 3"/>`
       +  `<text x="${padL-6}" y="${(gy+3).toFixed(1)}" font-size="9" fill="var(--muted)" text-anchor="end">${niFmtAxis(max*g/4,kind)}</text>`;
  }
  const step=cw/Math.max(pts.length-1,1);
  series.forEach(s=>{
    // 温度缺读数时后端给 0，不能直接画成 0°C——否则会出现「掉到 0 再弹回」的假尖峰。
    // 这里按断点把曲线切成多段，缺数据的地方留空（不画线、不填充）。
    const segs=[]; let cur=[];
    pts.forEach((p,i)=>{
      const v=niVal(p,s);
      if(s.unit==='temp' && v<=0){ if(cur.length) segs.push(cur); cur=[]; return; }
      cur.push([+(padL+i*step).toFixed(1), +(base-Math.min(1,v/max)*ch).toFixed(1)]);
    });
    if(cur.length) segs.push(cur);
    const gid=`niG_${opts.id}_${String(s.key).replace(/[^A-Za-z0-9]/g,'')}`;
    const op=s.dim?'.55':'1', dash=s.dim?' stroke-dasharray="4 3"':'';
    defs+=`<linearGradient id="${gid}" x1="0" y1="0" x2="0" y2="1"><stop offset="0%" stop-color="${s.color}" stop-opacity="${s.dim?'.16':'.28'}"/><stop offset="100%" stop-color="${s.color}" stop-opacity=".02"/></linearGradient>`;
    segs.forEach(seg=>{
      if(seg.length<2){
        if(seg.length===1) curves+=`<circle cx="${seg[0][0]}" cy="${seg[0][1]}" r="1.6" fill="${s.color}" fill-opacity="${op}"/>`;
        return;
      }
      const xy=seg, path=smoothPath(xy);
      curves+=`<path d="${path} L ${xy[xy.length-1][0]} ${base} L ${xy[0][0]} ${base} Z" fill="url(#${gid})" stroke="none"/>`
           +  `<path d="${path}" fill="none" stroke="${s.color}" stroke-opacity="${op}" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"${dash}/>`;
    });
  });
  if(pts.length){
    // 单个覆盖层按鼠标位置换算采样下标：避免为每张图创建数百个命中矩形，显著减少 DOM 节点。
    hits=`<rect x="${padL}" y="${padT}" width="${cw}" height="${ch}" fill="transparent" style="cursor:crosshair" data-pad="${padL}" data-step="${step}" onmousemove="niTipMove(event,'${opts.id}')" onmouseleave="hideTip()"/>`;
    for(let t=0;t<4;t++){
      const idx=Math.round(t*(pts.length-1)/3);
      const x=Math.min(Math.max(padL+idx*step-14,0),w-46);
      axis+=`<text x="${x.toFixed(0)}" y="${h-5}" font-size="9" fill="var(--muted)">${fmtTimeShort(pts[idx].ts)}</text>`;
    }
  }
  return `<svg width="${w}" height="${h}" style="display:block;overflow:hidden"><defs>${defs}</defs>`
    + `<rect x="0" y="0" width="${w}" height="${h}" fill="var(--cplot)"/>${grid}${curves}${hits}${axis}</svg>`;
}
function niTip(ev,idx,id){
  const p=NI_TREND.view[idx]; if(!p) return;
  const rows=niSeries(id,NI_TREND.view).filter(s=>id!=='temp'||(p[s.key]||0)>0).map(s=>[esc(s.label),niStatText(niVal(p,s),s.unit),'']);
  showTip(ev,fmtTime(p.ts),rows);
}
function niTipMove(ev,id){
  const r=ev.currentTarget, n=NI_TREND.view.length; if(!n) return;
  const svg=r.ownerSVGElement, box=svg.getBoundingClientRect();
  const scale=svg.viewBox.baseVal.width ? svg.viewBox.baseVal.width/box.width : 1;
  const x=(ev.clientX-box.left)*scale-Number(r.dataset.pad||0);
  const idx=Math.max(0,Math.min(n-1,Math.round(x/Number(r.dataset.step||1))));
  niTip(ev,idx,id);
}
function renderNiTrend(){
  const body=$('niTrendBody'); if(!body) return;
  if(!NI_TREND.samples.length){
    body.innerHTML='<div class="trend-empty">暂无历史采样，节点上线后每分钟自动记录一次。</div>';
    return;
  }
  const pts=niDownsample(NI_TREND.samples,320); NI_TREND.view=pts;
  // 6 个图统一两列布局（3 行 × 2 列），不再有整行宽图。
  const w=Math.max(Math.floor(((body.clientWidth||980)-14)/2)-16,420), h=150;
  const tmax=Math.max(100,Math.ceil(Math.max(...pts.flatMap(p=>[p.ct||0,p.gt||0,p.bt||0,p.dt||0]),0)/10)*10);
  const last=pts[pts.length-1], d=new Date(last.ts), p2=n=>String(n).padStart(2,'0');
  const latest=`${p2(d.getHours())}:${p2(d.getMinutes())}:${p2(d.getSeconds())}`;
  const card=(title,icon,chart,svg,wide)=>`<div class="trend-card${wide?' wide':''}">
    <div class="trend-hd"><span>${icon} ${title}</span><span class="trend-time">最新采样 ${latest}</span></div>
    <div class="trend-chart">${svg}</div>${niLegend(pts,chart)}</div>`;
  body.innerHTML=
    card('CPU 使用率','🧠','cpu',trendChart(pts,{id:'cpu',w,h,unit:'pct',max:100}))+
    card('内存使用率','💾','mem',trendChart(pts,{id:'mem',w,h,unit:'pct',max:100}))+
    card('磁盘使用率（分区/挂载点）','🗂️','usage',trendChart(pts,{id:'usage',w,h,unit:'pct',max:100}))+
    card('磁盘 I/O（MB/s，分区/挂载点）','💽','disk',trendChart(pts,{id:'disk',w,h}))+
    card('网络流量（Mbps）','🌐','net',trendChart(pts,{id:'net',w,h,unit:'mbps'}))+
    card('硬件温度（°C）','🌡️','temp',trendChart(pts,{id:'temp',w,h,unit:'temp',max:tmax}));
}
async function loadNodeHistory(force){
  const id=NODE_INFO_ID; if(!id) return;
  if(NI_TREND.agentID!==id){ NI_TREND={agentID:id,samples:[],view:[]}; force=true; }
  if(!force && NI_TREND.samples.length){ renderNiTrend(); return; }
  const req=++NI_REQ;
  // 实时档的窗口必须每次刷新向前滑动：NI_RANGE.from 初始是 0，只在 niSetRange 里赋值，
  // 之前首次打开节点详情时会把 0 当「不设下限」，后端返回最近 limit 个采样点，
  // 时间轴能横跨数小时，和「实时（30 分钟）」对不上；定时刷新时窗口也不会前移。
  if(NI_RANGE.key==='rt') NI_RANGE.from=serverNow()-30*60*1000;
  else if(NI_SEC[NI_RANGE.key]) NI_RANGE.from=serverNow()-NI_SEC[NI_RANGE.key]*1000;
  const limit=(NI_RANGE.key==='all'||NI_RANGE.key==='custom')?5000:1800;
  let q=`agent_id=${encodeURIComponent(id)}&limit=${limit}`;
  if(NI_RANGE.from) q+=`&from=${NI_RANGE.from}`;
  if(NI_RANGE.to) q+=`&to=${NI_RANGE.to}`;
  if(force && $('niTrendBody')) $('niTrendBody').innerHTML='<div class="trend-empty">正在加载历史趋势…</div>';
  try{
    const d=await api('/api/v1/agent-history?'+q);
    if(req!==NI_REQ || NODE_INFO_ID!==id || !$('nodeInfoMask').classList.contains('show')) return;
    NI_TREND.samples=d.samples||[];
    renderNiTrend();
  }catch(e){
    if(req===NI_REQ && $('niTrendBody')) $('niTrendBody').innerHTML=`<div class="trend-empty">历史数据加载失败：${esc(e.message||'')}</div>`;
  }
}

function badgeFor(p, offline){
  // 执行节点异常：在该节点对应的时延胶囊位置直接标记异常，而不是在状态列单独显示。
  if(p.node_deleted) return '<span class="badge bad" title="节点异常，该节点不再上报数据（其余节点正常）">节点异常</span>';
  // 节点离线 = 没有新数据，统一显示灰色「无数据」，不再停留在最后一次采样的绿/红状态。
  if(offline) return '<span class="badge off" title="节点离线，暂无新数据">无数据</span>';
  if(!p.has_data) return '<span class="badge off">等待数据</span>';
  if(p.alerting) return `<span class="badge bad">告警中</span>`;
  return p.ok ? `<span class="badge ok">${p.avg_ms.toFixed(1)}ms</span>`
              : `<span class="badge bad">失败</span>`;
}
/* 图表悬停详情浮窗 */
function showTip(ev, title, rows, cls){
  const tip = $('gtip'); if(!tip) return;
  tip.className = 'gtip' + (cls ? ' ' + cls : '');
  tip.innerHTML = `<div class="row gt-hd"><b>${title}</b><span></span></div>`
    + rows.map(r=>{
        if(r[0]==='sec') return `<div class="gt-sec">${r[1]}</div>`;
        const [k,v,cls]=r;
        return `<div class="row"><b>${k}</b><span class="${cls||''}">${v}</span></div>`;
      }).join('');
  tip.style.display='block'; moveTip(ev);
}
function moveTip(ev){
  const tip=$('gtip'); if(!tip||tip.style.display!=='block')return;
  const pad=14, r=tip.getBoundingClientRect();
  let x=ev.clientX+pad, y=ev.clientY+pad;
  if(x+r.width>innerWidth-8) x=ev.clientX-r.width-pad;
  if(y+r.height>innerHeight-8) y=ev.clientY-r.height-pad;
  // 卡片比可用高度还高时，"向上翻转"会把顶部推到视口外；这里强制夹回可视区域。
  x=Math.max(8,Math.min(x,innerWidth-r.width-8));
  y=Math.max(8,Math.min(y,innerHeight-r.height-8));
  tip.style.left=x+'px'; tip.style.top=y+'px';
}
function hideTip(){ const t=$('gtip'); if(t) t.style.display='none'; }
/* ---------- 可复制的地址提示：悬停被省略的内容显示全文，文字可选中复制 ---------- */
let elTipTimer=null, elTipHover=false;
function elTipEl(){
  let t=document.getElementById('elTip');
  if(!t){
    t=document.createElement('div'); t.id='elTip'; t.className='el-tip';
    t.addEventListener('mouseenter',()=>{elTipHover=true;clearTimeout(elTipTimer)});
    t.addEventListener('mouseleave',()=>{elTipHover=false;hideElTip()});
    document.body.appendChild(t);
  }
  return t;
}
function showElTip(ev,text){
  elTipHover=false; clearTimeout(elTipTimer);
  const t=elTipEl(); t.textContent=text||''; t.style.display='block'; moveElTip(ev);
}
function moveElTip(ev){
  const t=document.getElementById('elTip'); if(!t||t.style.display!=='block')return;
  const pad=12, r=t.getBoundingClientRect();
  let x=ev.clientX+pad, y=ev.clientY+pad;
  if(x+r.width>innerWidth-8) x=innerWidth-r.width-8;
  if(y+r.height>innerHeight-8) y=ev.clientY-r.height-pad;
  t.style.left=x+'px'; t.style.top=y+'px';
}
function hideElTip(){
  if(elTipHover) return;
  clearTimeout(elTipTimer);
  // 延迟隐藏，留出鼠标移到提示框上选中复制的时间
  elTipTimer=setTimeout(()=>{ if(!elTipHover){const t=document.getElementById('elTip'); if(t)t.style.display='none'} },300);
}
document.addEventListener('mouseover',e=>{
  const el=e.target&&e.target.closest?e.target.closest('[data-tip]'):null;
  if(el) showElTip(e,el.getAttribute('data-tip'));
});
document.addEventListener('mousemove',e=>{
  // 只在悬停原文时跟随鼠标；移入提示框后位置固定，方便拖动选中复制
  const el=e.target&&e.target.closest?e.target.closest('[data-tip]'):null;
  if(el) moveElTip(e);
});
document.addEventListener('mouseout',e=>{
  const el=e.target&&e.target.closest?e.target.closest('[data-tip]'):null;
  if(el) hideElTip();
});
/* ---------- 问号帮助说明（长文字统一入口，点击弹出） ---------- */
const HELP = {
  reverse: `<b>回程探测</b><br>
    · <b>适用场景</b>：节点位于 NAT/内网后（IP 为 192.168.x.x 等私网地址）时，其他节点无法直连该内网地址。<br>
    · <b>跟随</b>：使用「设置」页的全局默认开关（内网节点回程探测自动改用公网地址）。<br>
    · <b>公网</b>：节点级强制开启，其他节点访问该节点的目标自动改用其公网出口 IP——不仅回程 MTR，ping / TCP / HTTP / DNS 拨测目标也随之切换；节点自身对自己的拨测仍走内网地址。<br>
    · <b>关闭</b>：节点级强制关闭，始终使用节点的内网地址；若节点在 NAT 后无法直连，互拨会失败。<br>
    · 公网出口 IP 变化时（心跳观测 + 每 1 小时主动复查）会自动切换到新出口，无需手动调整；仅当节点持有私网地址（NAT 后）时 Agent 才检测公网出口，网卡全是公网地址的节点不检测。<br>
    · 实际使用的目标会在故障事件详情中标注；若节点与主控同处一个内网则不会切换（内网可直连）。`,
  retention: `<b>监测数据保留时长</b><br>
    · 超过保留时长的拨测结果、故障事件与告警记录会被自动清理（每小时检查一次）。<br>
    · 范围 <b>1 - 180 天</b>，默认 7 天。<br>
    · 保留越久占用磁盘越多，按需设置即可。`,
  defaults: `<b>监控默认参数</b><br>
    · 新建任务时各选项的<b>默认值</b>；任务弹窗中可单独覆盖。<br>
    · 修改并保存后，对之后新建的任务生效；已有任务可在编辑时套用。<br>
    · 延迟阈值单位 ms（默认 3000）；SSL 证书剩余天数（默认 30）；连续失败/成功次数用于告警与恢复判定。`,
  admin: `<b>管理员账号</b><br>
    · 账号与密码保存在程序目录的 <b>x-watch.yaml</b>，<b>密码以 AES-256-GCM 密文保存</b>（形如 ENC[...]）。<br>
    · 用户名：只读，需修改请编辑 x-watch.yaml 的 <b>admin_user</b> 后重启主控。<br>
    · 修改密码：在本页「修改密码」填写原密码与新密码，点<b>修改密码</b>立即生效（自动加密写入 x-watch.yaml），无需重启。<br>
    · 忘记密码时：把 x-watch.yaml 的 <b>admin_password</b> 改为明文新密码并重启，启动时会自动加密回写。`,
  loss: `<b>丢包率阈值</b><br>
    · 每轮拨测<b>快连若干包</b>（包数见「Ping 快连包数」，默认 10）统计丢包率；丢包率 ≥ 阈值即判定该轮故障，连续达标后<b>自动创建事件</b>并推送告警（<b>仅 Ping 任务</b>抓取双向 MTR）。<br>
    · 默认 <b>100%</b>（全部丢包才算故障）；设为更低（如 20）可更敏感地发现劣化。<br>
    · 恢复：丢包率回落到阈值以内后自动判定恢复并通知。<br>
    · 任务里可单独设置；未设置时使用此全局默认；<b>0 = 不判定</b>。`,
  pingcount: `<b>Ping 快连包数</b><br>
    · 每轮 Ping 拨测发送的 ICMP 包数，范围 <b>1-100</b>，默认 <b>10</b>。<br>
    · 包数越多，丢包率与时延统计越精确，但每轮耗时也越长（Linux 每包间隔约 0.2 秒）。<br>
    · 此参数为全局设置，下发到所有节点执行；保存后新任务立即生效，已在执行的轮次仍按原包数完成。`,
  interval: `<b>默认拨测间隔</b><br>
    · 新建任务未单独指定间隔时使用的默认值，默认 <b>60 秒（1 分钟）</b>，范围 5-3600 秒。<br>
    · 可在单个任务的「拨测间隔」中覆盖；修改后不影响已存在的任务。`,
  webhook: `<b>企业微信群机器人告警</b><br>
    · 获取方式：在企业微信群里右键 → 「添加群机器人」→ 复制 Webhook 地址粘贴到此处。<br>
    · 配置后可点击「发送测试告警」验证通道。<br>
    · 任务连续失败 / 恢复时会自动推送到该群。`,
  token: `<b>Agent 接入令牌</b><br>
    · 监控节点接入主控时使用的鉴权令牌（一键安装脚本已自动带上）。<br>
    · 修改后已安装的节点将无法再上报，需重新安装或同步修改节点配置。`,
  install: `<b>手动接入说明</b><br>
    · 接入仅使用 <b>Agent 接入令牌</b>（不涉及主控登录账号）。<br>
    · 手动运行示例：<span class="mono">./x-watch-agent -master ${''}主控地址 -token 令牌 -name 节点名</span><br>
    · 下载对应平台二进制后赋予执行权限即可运行；Linux 无 mtr 时 Agent 启动会自动尝试安装（需 root），OpenWrt 走 <span class="mono">opkg</span>。<br>
    · 一键安装脚本自动完成：安装 mtr / 下载 Agent / 注册开机自启（systemd、Alpine OpenRC、ESXi chkconfig、OpenWrt procd，Windows 计划任务）。<br>
    · <b>OpenWrt 路由器</b>：同一条命令按 <span class="mono">DISTRIB_ARCH</span> 自动选择 amd64 / arm64 / arm / mipsle / mips 静态二进制（MIPS 为 softfloat），程序装到 <span class="mono">/usr/bin</span>、ID 存 <span class="mono">/etc/x-watch</span>，由 procd 守护；建议 flash ≥ 32MB 或已扩展 overlay，固件需带 <span class="mono">wget</span>（busybox 自带）。mips64 / i386 target 暂无预编译包，需自行交叉编译。<br>
    · VMware ESXi：使用同一 Linux amd64 静态二进制，需开启 ESXi Shell/SSH；温度通过 IPMI 传感器采集。`,
  uninstall: `<b>卸载 Agent</b><br>
    · <b>推荐</b>：在「节点状态」点「卸载删除」，节点在下一次心跳（≤5 秒）自动停服务、删程序与数据。<br>
    · <b>手动</b>：在该机器执行下方命令（Linux 需 root，Windows 需管理员权限）。<br>
    · 卸载内容：程序文件、服务/计划任务、id 与数据目录。`,
  uninstall2: `<b>注册服务与卸载</b><br>
    · <span class="mono">-install-service</span>：按当前参数注册为系统服务并启动（Linux systemd / Windows 计划任务）。<br>
    · <span class="mono">-uninstall</span>：停止并删除服务/计划任务、程序文件；<span class="mono">-purge</span> 同时删数据。<br>
    · 需管理员/root 权限；容器无 systemd 时请用 nohup 或 supervisor 运行。`,
  alerttpl: `<b>告警文案模板</b><br>
    · 自定义推送文案，所有渠道（企业微信 / 钉钉 / 飞书 / 邮件）<b>共用一份正文模板</b>；<b>邮件标题模板</b>在「告警通知渠道 · 邮件」区单独设置。<br>
    · <b>故障 / 异常类</b>模板：用于 fail / latency / ssl / loss / offline 等异常告警；<b>恢复类</b>模板：用于 recover 通知。<br>
    · 占位符：<b>{系统名称}</b> <b>{时间}</b> <b>{类型}</b> <b>{任务}</b> <b>{节点}</b> <b>{消息}</b> <b>{详情}</b>；未写入的占位符会原样保留，便于排查。<br>
    · 留空 = 使用内置默认格式（与下方占位符示例一致）。点「<b>预览效果</b>」可用示例告警渲染占位符；「<b>恢复默认</b>」清空为内置格式。<br>
    · 各渠道统一以纯文本推送（企业微信亦按纯文本处理），文案中的 <b>**</b> 加粗标记会被自动去除，避免渠道间显示不一致。`,
  timesync: `<b>系统时间同步（NTP）</b><br>
    · 用 NTP 服务器校准<b>主控本机</b>系统时钟，避免时钟漂移导致心跳条与图表时间轴错位。<br>
    · <b>配置方式</b>：内置 NTP 服务器（纯 Go SNTP 客户端，无需安装 chrony/ntpdate）。<br>
    · <b>系统时区</b>：默认「跟随系统（不修改）」；如需修改需 root 权限。<br>
    · <b>NTP服务器</b>：内置国家授时中心 / 阿里云 / 腾讯云 / 百度 / 国际服务器，也可选「自定义」填 host 或 host:port。<br>
    · <b>启用自动同步</b>：按同步间隔（分钟，默认 720 分钟=12 小时）定时校准主控；关闭时需手动点「立即同步」。<br>
    · <b>节点时间同步</b>：勾选后，主控每次同步时间（点「立即同步」或按间隔自动同步）都会同时向所有节点下发同一 NTP 地址的校时指令，离线节点上线后自动执行；节点时钟偏差超过 30 秒时另会自动补发一次，执行后回执并记录上次同步时间。<br>
    · <b>权限说明</b>：修改系统时间需要<b>以 root / 管理员运行</b>主控或节点；权限不足会返回明确错误，查询 NTP 本身不需要特权。`,
  remotewrite: `<b>Prometheus / VictoriaMetrics 导出</b><br>
    · 可选功能：把<b>拨测结果</b>（时延 / 丢包 / 成功 / SSL 天数）与<b>节点资源</b>（CPU / 内存 / 网络 / 磁盘 / 温度）按标准 <b>remote write v1</b> 协议推送到外部时序库，用于对接 Grafana 等看板。<br>
    · <b>写入地址</b>：填完整端点，VictoriaMetrics 为 <span class="mono">http://主机:8428/api/v1/write</span>，Prometheus 为 <span class="mono">http://主机:9090/api/v1/write</span>（需启用 remote-write-receiver）。<br>
    · <b>导出间隔</b>：默认 30 秒（范围 5-86400）；未推送的样本在内存队列里累积，成功后清空，失败自动重试（队列上限 2 万条，超出丢弃最旧）。<br>
    · <b>Bearer Token</b>：目标端需要鉴权时填写，将作为 <span class="mono">Authorization: Bearer</span> 头发送；留空则不携带。<br>
    · <b>指标前缀</b>：<span class="mono">xwatch_probe_*</span> 与 <span class="mono">xwatch_node_*</span>，标签含 task_id / task_name / agent_id / agent_name / target。<br>
    · 关闭导出（默认）时完全不发起网络请求，不影响主控与节点正常监控；数据仍照常存本地 SQLite。`
};
function helpPop(ev,key){
  ev.stopPropagation();
  const pop=$('hpop'); if(!pop) return;
  if(pop.dataset.key===key && pop.style.display==='block'){ pop.style.display='none'; return; }
  pop.innerHTML=HELP[key]||''; pop.dataset.key=key; pop.style.display='block';
  const r=ev.target.getBoundingClientRect(), pr=pop.getBoundingClientRect();
  let x=Math.min(Math.max(r.left,8),innerWidth-pr.width-8), y=r.bottom+8;
  if(y+pr.height>innerHeight-8) y=r.top-pr.height-8;
  pop.style.left=x+'px'; pop.style.top=y+'px';
}
function hideHelp(){ const p=$('hpop'); if(p){ p.style.display='none'; p.dataset.key=''; } }
document.addEventListener('click',e=>{ if(!e.target.closest('.help')&&!e.target.closest('.hpop')) hideHelp(); });
/* 散点悬停：按 任务/节点/采样时间戳 查数据并展示详情（分栏式：节点信息/目标信息/拨测结果）
   注意：图表绘制的是按时段过滤后的点，索引与 t.history 不再对应，必须用 ts 查找 */
/* 丢包率统一夹取到 0~100：个别 Agent（旧版本/本地化输出解析偏差）可能上报越界值，
   不夹取会导致图表轴标注出现「丢包110%」这类不合理文字 */
function lossOf(p){
  const v = p&&p.ok ? (p.loss||0) : 100;
  return Math.max(0, Math.min(100, v));
}
/* 目标名称：互拨任务用被监测节点界面名，不能把「互拨 A→B」整条任务名塞进目标信息 */
function tipTargetName(t){
  if(t&&t.target&&t.target.startsWith('node:')){
    const id=t.target.slice(5);
    const a=((G.overview&&G.overview.agents)||[]).find(x=>x.id===id);
    return (a&&a.name)||id;
  }
  return (t&&(t.name||t.resolved||t.target))||'-';
}
function ptTip(ev,taskID,agentID,ts){
  // 返回 false = 没能展示详情（找不到任务/数据点），调用方可据此显示兜底提示。
  if(!G.overview) return false;
  const t=(G.overview.tasks||[]).find(x=>x.id===taskID); if(!t)return false;
  // 优先在完整历史里找（弹窗已拉取 /api/v1/task-history），退回概览里的最近点
  const full=(VC.full&&VC.full.length&&VC.taskID===taskID&&VC.agentID===agentID)?VC.full:null;
  const hist=t.history[agentID]||[];
  let d=(full&&full.find(x=>x.ts===ts))||hist.find(x=>x.ts===ts);
  if(!d){
    // 兜底：取时间戳最接近的点（同一秒内多条/时钟抖动）
    const near=(arr)=>{ let best=null,gap=Infinity; (arr||[]).forEach(x=>{const g=Math.abs(x.ts-ts); if(g<gap){gap=g;best=x;}}); return gap<=2000?best:null; };
    d=near(full)||near(hist);
  }
  if(!d)return false;
  const p=t.probes.find(x=>x.agent_id===agentID);
  const ag=(G.overview.agents||[]).find(a=>a.id===agentID);
  const loss=lossOf(d);
  const rows=[['sec','节点信息'],
    ['节点名称', esc(p?p.agent:agentID)],
    ['节点类型', esc(ag?(ag.os||'-'):'-')]];
  agentIPv4Lines(ag).forEach(x=>rows.push([x.label,`<span class="mono">${esc(x.ip)}${geoSpan(x.ip)}</span>`]));
  rows.push(['sec','目标信息'],
    ['目标名称', esc(tipTargetName(t))],
    ['目标地址', `<span class="mono">${esc(t.resolved||t.target)}</span>`]);
  const tipIPs = splitResolvedIPs(d.resolved_ip);
  const tipGeoIps = geoWanted(tipIPs);
  if(tipIPs.length) rows.push(['解析 IP', `<span class="mono">${tipIPs.map(ipGeoHtml).join('<br>')}</span>`]);
  if(t.type==='ping') rows.push(['IP 版本', t.ip_version==='ipv6'?'IPv6（仅 AAAA）':'IPv4 / 自动（优先 IPv4）']);
  else if(t.ip_version==='ipv4'||t.ip_version==='ipv6') rows.push(['IP 版本', t.ip_version.toUpperCase()]);
  if(t.type!=='ping') rows.push(['类型/端口', `${t.type.toUpperCase()}${t.port?' · '+t.port:''}${t.path?' · '+esc(t.path):''}`]);
  rows.push(['sec','探测结果'],
    ['丢包率', loss.toFixed(2)+' %', loss>=100?'gt-bad':(loss>0?'gt-warn':'gt-ok')]);
  if(t.type==='ping') rows.push(['ping 包数', (d.ping_count||10)+' 个']);
  rows.push(
    ['时延', d.ok?d.ms.toFixed(1)+' ms':'拨测失败', d.ok?'':'gt-bad'],
    ['状态', loss>=100?'失败':(loss>0?'部分丢包':'正常'), loss>=100?'gt-bad':(loss>0?'gt-warn':'gt-ok')]);
  if(d.ssl) rows.push(['SSL 证书', '剩余 '+d.ssl+' 天', d.ssl<=30?'gt-warn':'gt-ok']);
  if(d.extra) rows.push(['附加信息', esc(d.extra)]);
  showTip(ev, fmtTime(d.ts), rows);
  // 归属地首次查询为异步，返回后若仍是同一次悬停则原地补齐「解析 IP」行
  if(tipGeoIps.length){
    const tipEl=$('gtip'), key=`${taskID}|${agentID}|${d.ts}`;
    tipEl.dataset.geokey = key;
    lookupGeo(tipGeoIps).then(changed=>{
      if(!changed || tipEl.style.display!=='block' || tipEl.dataset.geokey!==key) return;
      const row=[...tipEl.querySelectorAll('.row')].find(x=>x.querySelector('b')&&x.querySelector('b').textContent==='解析 IP');
      const span=row&&row.querySelector('span');
      if(span) span.innerHTML=`<span class="mono">${tipIPs.map(ipGeoHtml).join('<br>')}</span>`;
    });
  }
  return true;
}
// Uptime-Kuma 风格心跳条：固定 30 格，每格代表一个采样间隔，右端=当前时间。
// 关键：按「时间槽」而非「数据点个数」对齐——节点离线后不再上报的槽位随时间推进变灰，
// 绿条不会再停留在最后一次有数据的时间；正常绿/失败红/无数据灰三种状态一目了然。
// 传入 taskID/agentID 后，每格悬停显示该次采样的完整详情（与图表弹窗同一套浮窗）。
// serverNow 返回与服务器时钟对齐的"当前时间"(毫秒)。
// overview 刷新时记下 server_time 与本地到达时刻，之后用本地经过时间推进，
// 既避免浏览器时钟不准导致数据点算到窗口外，也避免 10s 刷新间隔内时间冻结。
function serverNow(){
  const st=Number((G.overview||{}).server_time||0);
  if(!st) return Date.now();
  const base=G._srvBase||(G._srvBase={srv:st,local:Date.now()});
  if(base.srv!==st){ base.srv=st; base.local=Date.now(); } // 新一次 overview：重新对齐
  return st+Math.max(0,Date.now()-base.local);
}
function hbStrip(pts, taskID, agentID, intervalSec){
  const iv=Math.max(Number(intervalSec)||60,1)*1000; // 每格时间跨度 = 拨测间隔
  const now=serverNow(), left=now-30*iv;             // 覆盖最近 30 个间隔（用服务器时间基准）
  const slots=new Array(30).fill(null);
  (pts||[]).forEach(p=>{
    if(!p||!p.ts) return;
    const s=Math.floor((p.ts-left)/iv);
    if(s>=0&&s<30) slots[s]=p;                        // 同一间隔内多条时取最新一条
  });
  const cells=slots.map((p,i)=>{
    const t0=left+i*iv;
    if(!p) return `<i class="n" data-nodta="1" data-ts="${t0}"></i>`; // 无数据 -> 灰（悬停提示"节点无数据"+ 该格时间）
    return `<i class="${p.ok?'':'f'}" data-ts="${p.ts}"></i>`; // 正常绿 / 失败红
  });
  // 任务/节点只挂在容器上，悬停走 #taskRows 上的事件委托：
  // 任务多时避免为每格生成 3 个内联事件处理器（数万个）拖慢首屏解析。
  return `<span class="hb" data-task="${esc(taskID||'')}" data-agent="${esc(agentID||'')}" data-iv="${iv}">`+cells.join('')+'</span>';
}

/* ===== 表格排序（总览任务状态 / 任务管理共用） ===== */
let DASH_SORT={key:'',dir:1}, TM_SORT={key:'',dir:1};
function toggleSort(st,key){ if(st.key===key){ st.dir*=-1; } else { st.key=key; st.dir=1; } }
function dashSort(key){ toggleSort(DASH_SORT,key); renderDashTasks(G.overview); }
function tmSort(key){ toggleSort(TM_SORT,key); loadTasks(); }
function updateSortArrows(headId,st){
  const head=$(headId); if(!head) return;
  head.querySelectorAll('th.sortable').forEach(th=>{
    const s=th.querySelector('.sarr'); if(!s) return;
    s.textContent = th.dataset.k===st.key ? (st.dir>0?'▲':'▼') : '';
  });
}
function taskSortVal(t,key){
  switch(key){
    case 'name':    return t.name||'';
    case 'group':   return t.group||'';
    case 'type':    return t.type||'';
    case 'target':  return t.target&&t.target.startsWith('node:') ? ((G.overview&&G.overview.agents||[]).find(a=>a.id===t.target.slice(5))||{}).name||t.target : (t.resolved||t.target||'');
    case 'interval':return t.interval_sec||0;
    case 'agents':{
      const first=(t.probes||[])[0]||{};
      return first.agent||(t.sources||[])[0]||'';
    }
    default: return null;
  }
}
function sortTasks(tasks,st){
  if(!st.key) return [...(tasks||[])].sort((a,b)=>cmpName(a.name,b.name));
  const dir=st.dir;
  return [...(tasks||[])].sort((a,b)=>{
    const ka=taskSortVal(a,st.key), kb=taskSortVal(b,st.key);
    if(typeof ka==='number') return (ka-kb)*dir;
    return String(ka).localeCompare(String(kb),'zh')*dir;
  });
}

/* 总览表 incremental 渲染：10s 轮询里绝大多数行内容没变，只替换真正变化的行；
   首次/排序/任务增减时按批插入，先把前几十行画出来，避免任务多时整页长时间空白。 */
let DASH_CACHE={order:[],html:new Map(),token:0};
function dashRowHtml(t,ipMap,pubMap,onlineMap){
  const deleted = (t.issue_node_deleted||[]);
  const nameBadge = deleted.length ? `<span class="badge bad" style="margin-left:6px" title="${esc('节点异常：'+deleted.join('、'))}">节点异常</span>` : '';
  return `<tr>
    <td><input type="checkbox" class="dashSel" value="${t.id}" onchange="updateSelBar('dashSel')"></td>
    <td><b class="rowname nlink" onclick="openTaskModal('${t.id}')" title="点击编辑任务（名称/目标/间隔/节点等）">${esc(t.name)}</b>${nameBadge}</td>
    <td class="ctr">${groupCellHtml(t.group,t.id,t.name,'task')}</td>
    <td class="ctr"><span class="badge badge-type ${t.type==='ping'?'ok':'warn'}" title="${taskTypeTitle(t)}">${taskTypeText(t)}</span></td>
    <td class="muted">${resolvedHtml(t.resolved)}</td>
    <td class="muted">${t.interval_sec}s</td>
    <td class="ctr">${(t.probes||[]).map(p=>`<div class="probe-row">
      <span class="clickable" onclick="viewChart('${t.id}','${p.agent_id}')" title="查看大图">${badgeFor(p, onlineMap&&onlineMap[p.agent_id]===false)}</span></div>`).join('')}</td>
    <td>${(t.probes||[]).map(p=>`<div class="probe-row">
      <span class="clickable" onclick="viewChart('${t.id}','${p.agent_id}')" title="查看时延波动大图">${hbStrip(t.history[p.agent_id], t.id, p.agent_id, t.interval_sec)}</span></div>`).join('')}</td>
    <td class="muted">${(t.probes||[]).map(p=>{const ip=ipMap[p.agent_id]||'',pub=pubMap[p.agent_id]||'';const usePub=pub&&pub!==ip;const addr=usePub?` (公网出口 ${esc(midEll(pub,20))})`:(ip?` (${esc(midEll(ip,20))})`:'');const tip=`监测节点：${esc(p.agent)} ${esc(ip||'-')}${usePub?` (公网出口 ${esc(pub)})`:''}`;return `<div class="probe-row"><span class="pname" title="${tip}">📊 ${esc(p.agent)}<span>${addr}</span></span></div>`}).join('')}</td>
  </tr>`;
}
function dashRestoreSel(tbody,sel){
  if(!sel.size) return;
  tbody.querySelectorAll('.dashSel').forEach(x=>{ if(sel.has(x.value)) x.checked=true; });
}
function renderDashTasks(ov){
  const ipMap={}, pubMap={}, onlineMap={}; (ov.agents||[]).forEach(a=>{ipMap[a.id]=a.ip||'';pubMap[a.id]=(a.public_ip&&!isPrivIP(a.public_ip))?a.public_ip:((a.public_ip6&&!isPrivIP(a.public_ip6))?a.public_ip6:'');onlineMap[a.id]=!!a.online;});
  const tbody=$('taskRows'); if(!tbody) return; // 仅监控总览页
  const dashSrcName = id => ((ov.agents||[]).find(a=>a.id===id)||{}).name||'';
  const rows=sortTasks(ov.tasks,DASH_SORT).map(t=>[t.id,dashRowHtml(t,ipMap,pubMap,onlineMap),t]);
  pgFilter('dash',{
    placeholder:'搜索任务名 / 目标 / 标签 / 节点…',
    text:r=>[r[2].name,taskTypeFull(r[2]),r[2].ip_version||'',r[2].group||'',r[2].target,r[2].resolved,(r[2].sources||[]).map(dashSrcName).join(' ')].join(' '),
    filters:[
      {id:'type',label:'类型',options:[{v:'__all__',t:'全部类型'},{v:'ping',t:'ICMP Ping (IPv4)'},{v:'ping6',t:'ICMP Ping (IPv6)'},{v:'tcp',t:'TCP 端口 (IPv4)'},{v:'tcp6',t:'TCP 端口 (IPv6)'},{v:'http',t:'HTTP(S) (IPv4)'},{v:'http6',t:'HTTP(S) (IPv6)'},{v:'dns',t:'DNS 解析 (IPv4)'},{v:'dns6',t:'DNS 解析 (IPv6)'}],get:r=>taskUIType(r[2])},
      {id:'status',label:'状态',options:[{v:'__all__',t:'全部状态'},{v:'bad',t:'异常'},{v:'on',t:'启用'}],get:r=>(r[2].issue_node_deleted||[]).length?'bad':'on'},
      {id:'group',label:'标签',options:pgGroupOptions(ov.tasks),get:r=>pgGroupGet(r[2])}
    ]
  });
  // 分页后每页最多 100 行：对当前页 slice 仍走 DASH_CACHE 增量更新，避免 10s 轮询重绘导致大图悬停闪烁
  pgRender('dash', rows, null, {
    tbody:'taskRows', bar:'dashPager', filterBar:'dashFilter', colspan:9, empty:'暂无任务，去「拨测任务」页创建',
    customDraw:(slice)=>{
      const pageRows=slice;
      const order=pageRows.map(r=>r[0]);
      const sel=new Set([...tbody.querySelectorAll('.dashSel:checked')].map(x=>x.value));
      const sameOrder = DASH_CACHE.order.length===order.length && tbody.children.length===order.length
        && order.every((id,i)=>id===DASH_CACHE.order[i]);
      if(sameOrder){
        let changed=false;
        const trs=tbody.children;
        for(let i=0;i<pageRows.length;i++){
          if(DASH_CACHE.html.get(pageRows[i][0])!==pageRows[i][1]){ trs[i].outerHTML=pageRows[i][1]; changed=true; }
        }
        if(changed) dashRestoreSel(tbody,sel);
      }else{
        const token=++DASH_CACHE.token;
        tbody.innerHTML = pageRows.length ? '' : '<tr><td colspan="8" class="muted">暂无任务，去「拨测任务」页创建</td></tr>';
        let i=0; const CHUNK=40;
        const raf = window.requestAnimationFrame ? requestAnimationFrame : (cb=>setTimeout(cb,0));
        const append=()=>{
          if(token!==DASH_CACHE.token) return;
          tbody.insertAdjacentHTML('beforeend', pageRows.slice(i,i+CHUNK).map(r=>r[1]).join(''));
          i+=CHUNK;
          if(i<pageRows.length) raf(append);
          else { dashRestoreSel(tbody,sel); updateSelBar('dashSel'); }
        };
        append();
      }
      DASH_CACHE.order=order;
      DASH_CACHE.html=new Map(pageRows);
    },
    after:()=>{ updateSortArrows('dashHead',DASH_SORT); updateSelBar('dashSel'); }
  });
}

/* 旧版单节点图实现（scatterChart / statusChart / mrtgChart）：仅保留兼容，已无调用入口。
   大图统一使用 renderMultiChart 渲染上下双图，避免两种风格并存。 */
function mrtgChart(pts,w,h,opts,ctx){
  opts = opts||{}; ctx = ctx||{};
  if(!pts||!pts.length) return `<svg width="${w}" height="${h}" style="display:block"><rect x="0" y="0" width="${w}" height="${h-6}" rx="3" fill="var(--cplot)"/><line x1="0" y1="${h-7}" x2="${w}" y2="${h-7}" stroke="var(--cg2)" stroke-width="2"/></svg>`;
  const okPts = pts.filter(p=>p.ok);
  const maxMs = Math.max(...okPts.map(p=>p.ms), 1);
  const padT = opts.axis?14:2, padB = opts.axis?16:2, padL = 2;
  const cw = w - padL, ch = h - padT - padB;
  const n = pts.length, step = cw/Math.max(n-1,1);
  // 失败采样时延记为 -1：曲线在 0 线（基线）下方再下探 negDip 像素，与「真实时延为 0」区分。
  // negDip 受 padB 限制，保证下探后仍落在 SVG 内、不溢出/不压时间轴文字。
  const negDip = Math.min(9, Math.max(0, padB - 6));
  const yMs  = v => v<0 ? (padT + ch + negDip) : (padT + ch - (v/maxMs)*ch);
  let fails='', hits='';
  const base = (padT+ch).toFixed(1);
  // 时延获取不到（失败采样）记为负数 -1，曲线在该点下探到 0 线以下；成功采样用实际上报 ms。
  // 失败位置由红色竖带标示。
  const msRaw = pts.map(p=> p.ok ? (p.ms||0) : -1);
  pts.forEach((p,i)=>{
    const x = (padL + i*step).toFixed(1);
    if(!p.ok){
      const fw=Math.max(step,3);
      // 最后一个采样点 x=w，竖带会向右溢出绘图区：把中心夹到 [fw/2, w-fw/2] 使其完整落在图内
      const cx = Math.min(Math.max(padL+i*step, fw/2), w-fw/2);
      fails += `<rect x="${(cx-fw/2).toFixed(1)}" y="${padT}" width="${fw.toFixed(1)}" height="${ch}" fill="rgba(239,68,68,.22)"/>`;
    }
    if(ctx.taskID){
      const hw=Math.max(step,0.8);
      const hx=Math.min(Math.max(padL+i*step,hw/2), w-hw/2);
      hits += `<rect x="${(hx-hw/2).toFixed(1)}" y="${padT}" width="${hw.toFixed(2)}" height="${ch}" fill="transparent" style="cursor:pointer" onmouseenter="ptTip(event,'${ctx.taskID}','${ctx.agentID}',${p.ts})" onmousemove="moveTip(event)" onmouseleave="hideTip()"/>`;
    }
  });
  // 连续时延路径：所有采样点（含插值）一条 smoothPath，整体闭合到基线（单条子路径，无斜穿三角形问题）
  const msXY = pts.map((p,i)=>[ +(padL+i*step).toFixed(1), +yMs(msRaw[i]).toFixed(1) ]);
  const msLineHtml = msXY.length>1 ? `<path d="${smoothPath(msXY)}" fill="none" stroke="#2f6fed" stroke-width="1.2" stroke-linecap="round"/>` : '';
  const msAreaHtml = msXY.length>1 ? `<path d="${smoothPath(msXY)} L ${(padL+(pts.length-1)*step).toFixed(1)} ${base} L ${padL} ${base} Z" fill="rgba(47,107,237,.30)" stroke="none"/>` : '';
  let grid='';
  for(let g=1; g<=3; g++){
    const gy = (padT + ch - ch*g/3).toFixed(1);
    grid += `<line x1="0" y1="${gy}" x2="${w}" y2="${gy}" stroke="var(--cg)" stroke-width="1"/>`;
  }
  let axis='';
  if(opts.axis){
    const nFail = pts.length - okPts.length;
    axis = `<text x="2" y="9" font-size="9" fill="var(--muted)">${maxMs.toFixed(0)}ms</text>`
      + (nFail>0?`<text x="${w-2}" y="9" font-size="9" fill="var(--muted)" text-anchor="end">失败采样 ×${nFail}</text>`:'');
    const ticks = Math.min(4, pts.length);
    for(let t=0;t<ticks;t++){
      const idx = Math.round(t*(pts.length-1)/Math.max(ticks-1,1));
      const x = padL + idx*step;
      axis += `<text x="${Math.min(Math.max(x-14,0),w-30).toFixed(0)}" y="${h-4}" font-size="9" fill="var(--muted)">${fmtTimeShort(pts[idx].ts)}</text>`;
    }
  }
  return `<svg width="${w}" height="${h}" style="display:block;overflow:hidden">
    <rect x="0" y="${padT}" width="${w}" height="${ch}" fill="var(--cplot)"/>
    ${grid}
    ${msAreaHtml}
    ${msLineHtml}
    ${fails}${hits}${axis}</svg>`;
}
function percentile(arr,p){
  if(!arr.length) return 0;
  const s = [...arr].sort((a,b)=>a-b);
  const idx = Math.min(Math.floor(p*s.length), s.length-1);
  return s[idx];
}

/* 单调三次 Hermite 插值（Fritsch-Carlson / PCHIP）：
   采样点之间生成平滑曲线；极值点（峰顶/谷底）切线置 0 → 圆滑过渡，不再出现尖 V/尖 ∧；
   单调段用相邻斜率调和平均，并做 3×斜率限幅，保证曲线始终落在相邻两点 y 区间内（无过冲尖刺）。
   旧版 Catmull-Rom + 控制点硬钳制在深谷处会把控制点压到端点值，曲线退化成尖角，已替换。 */
function smoothPath(pts){
  if(!pts.length) return '';
  if(pts.length===1) return `M${pts[0][0].toFixed(1)} ${pts[0][1].toFixed(1)}`;
  const n=pts.length, dx=new Array(n-1), sl=new Array(n-1), m=new Array(n);
  for(let i=0;i<n-1;i++){
    dx[i]=pts[i+1][0]-pts[i][0];
    sl[i]=(pts[i+1][1]-pts[i][1])/dx[i]; // 段斜率 dy/dx
  }
  // 1) 节点切线：相邻斜率同号取调和平均，异号（极值/平台）取 0 → 圆滑峰谷
  for(let i=0;i<n;i++){
    const d0=i>0?sl[i-1]:sl[0], d1=i<n-1?sl[i]:sl[n-2];
    if(d0===0&&d1===0) m[i]=0;
    else if(d0*d1<=0) m[i]=0;
    else m[i]=2*d0*d1/(d0+d1);
  }
  // 2) 限幅：|m| <= 3*min(|d左|,|d右|)，单调段内绝不过冲
  for(let i=0;i<n;i++){
    const d0=i>0?sl[i-1]:sl[0], d1=i<n-1?sl[i]:sl[n-2];
    if(d0*d1>0){
      const lim=3*Math.min(Math.abs(d0),Math.abs(d1));
      const mm=Math.abs(m[i]);
      if(mm>lim) m[i]=(m[i]>0?1:-1)*lim;
    }else m[i]=0;
  }
  let d=`M${pts[0][0].toFixed(1)} ${pts[0][1].toFixed(1)}`;
  for(let i=0;i<n-1;i++){
    const h=dx[i];
    const c1x=pts[i][0]+h/3, c1y=pts[i][1]+m[i]*h/3;
    const c2x=pts[i+1][0]-h/3, c2y=pts[i+1][1]-m[i+1]*h/3;
    d+=` C${c1x.toFixed(1)} ${c1y.toFixed(1)} ${c2x.toFixed(1)} ${c2y.toFixed(1)} ${pts[i+1][0].toFixed(1)} ${pts[i+1][1].toFixed(1)}`;
  }
  return d;
}
/* 探测状态时间线（http / dns / tcp 等非 ping 任务）：
   这类任务没有连续丢包率概念（成功 0 / 失败 100），用绿点=成功、红点+浅红竖带=失败更直观 */
function statusChart(pts,w,h,opts,ctx){
  opts = opts||{}; ctx = ctx||{};
  if(!pts||!pts.length) return `<svg width="${w}" height="${h}" style="display:block"><rect x="0" y="0" width="${w}" height="${h}" rx="4" fill="var(--cplot)"/></svg>`;
  const padT = opts.axis?10:2, padB = opts.axis?16:2;
  const ch = h - padT - padB, n = pts.length;
  const step = w/Math.max(n,1);
  const y = (padT + ch/2).toFixed(1);
  let marks='', hits='';
  marks += `<line x1="0" y1="${y}" x2="${w}" y2="${y}" stroke="var(--cg2)"/>`;
  pts.forEach((p,i)=>{
    const x = +(i*step + step/2).toFixed(1);
    if(!p.ok){
      const fw=Math.max(step,3);
      const cx = Math.min(Math.max(i*step + step/2, fw/2), w-fw/2);
      marks += `<rect x="${(cx-fw/2).toFixed(1)}" y="${padT}" width="${fw.toFixed(1)}" height="${ch}" fill="rgba(239,68,68,.18)"/>`;
    }
    marks += `<circle cx="${x}" cy="${y}" r="3" fill="${p.ok?'#16a34a':'#ef4444'}" fill-opacity=".9" stroke="var(--cdot)" stroke-width="1" class="ptdot" style="pointer-events:none"/>`;
    if(ctx.taskID) hits += `<rect x="${(i*step).toFixed(1)}" y="${padT}" width="${Math.max(step,0.8).toFixed(2)}" height="${ch}" fill="transparent" style="cursor:pointer" onmouseenter="ptTip(event,'${ctx.taskID}','${ctx.agentID}',${p.ts})" onmousemove="moveTip(event)" onmouseleave="hideTip()"/>`;
  });
  let axis='';
  if(opts.axis){
    const ticks = Math.min(4, n);
    for(let t=0;t<ticks;t++){
      const idx = Math.round(t*(n-1)/Math.max(ticks-1,1));
      axis += `<text x="${Math.min(Math.max(idx*step-14,0),w-34).toFixed(0)}" y="${h-3}" font-size="9" fill="var(--muted)">${fmtTimeShort(pts[idx].ts)}</text>`;
    }
  }
  return `<svg width="${w}" height="${h}" style="display:block">${marks}${hits}${axis}</svg>`;
}

/* 丢包率散点图：平滑曲线连接所有采样点，绿点=正常/部分丢包，红点=完全失败，悬停显示详情 */
function scatterChart(pts,w,h,opts,ctx){
  opts = opts||{}; ctx = ctx||{};
  if(!pts||!pts.length) return `<svg width="${w}" height="${h}" style="display:block"><rect x="0" y="0" width="${w}" height="${h}" rx="4" fill="var(--cplot)"/></svg>`;
  const padT = opts.axis?10:2, padB = opts.axis?16:2;
  const ch = h - padT - padB, n = pts.length;
  const step = w/Math.max(n,1);
  let dots='', grid='', xy=[];
  [0,20,40,60,80,100].forEach(v=>{
    const y = (padT + ch - v/100*ch).toFixed(1);
    grid += `<line x1="0" y1="${y}" x2="${w}" y2="${y}" stroke="${v===0||v===100?'var(--cg2)':'var(--cg)'}"/>`
      + (opts.axis?`<text x="0" y="${+y-1}" font-size="8.5" fill="var(--muted)">${v}%</text>`:'');
  });
  pts.forEach((p,i)=>{
    const loss = lossOf(p);
    xy.push([+(i*step + step/2).toFixed(1), +(padT + ch - loss/100*ch).toFixed(1)]);
  });
  let hits='';
  pts.forEach((p,i)=>{
    const loss = lossOf(p);
    const color = loss>=100 ? '#ef4444' : (loss>0 ? '#eab308' : '#16a34a');
    dots += `<circle cx="${xy[i][0]}" cy="${xy[i][1]}" r="3" fill="${color}" fill-opacity=".9" stroke="var(--cdot)" stroke-width="1" class="ptdot" style="pointer-events:none"/>`;
    // 命中区用整列矩形：点数多时圆点会互相遮挡，只有最上面一个能响应
    if(ctx.taskID) hits += `<rect x="${(i*step).toFixed(1)}" y="${padT}" width="${Math.max(step,0.8).toFixed(2)}" height="${ch}" fill="transparent" style="cursor:pointer" onmouseenter="ptTip(event,'${ctx.taskID}','${ctx.agentID}',${p.ts})" onmousemove="moveTip(event)" onmouseleave="hideTip()"/>`;
  });
  let axis='';
  if(opts.axis){
    const ticks = Math.min(4, n);
    for(let t=0;t<ticks;t++){
      const idx = Math.round(t*(n-1)/Math.max(ticks-1,1));
      axis += `<text x="${Math.min(Math.max(idx*step-14,0),w-34).toFixed(0)}" y="${h-3}" font-size="9" fill="var(--muted)">${fmtTimeShort(pts[idx].ts)}</text>`;
    }
  }
  const line = smoothPath(xy);
  return `<svg width="${w}" height="${h}" style="display:block">${grid}<path d="${line}" fill="none" stroke="var(--cline)" stroke-width="1.5" stroke-opacity=".75" stroke-linejoin="round"/>${dots}${hits}${axis}</svg>`;
}

// 大图弹窗：监测/被监测节点信息 + 丢包散点 + MRTG 时延面积图 + 图例
let VC={taskID:'',agentID:'',range:0,full:null,mode:'single',agents:null,histories:null};
// ===== 大图时段选择面板（参考 Grafana：相对时间 / 日历锚点 / 自定义 now 表达式） =====
let TR={from:serverNow()-1800*1000,to:0,label:'30分钟',val:'30m'}; // 默认展示最近 30 分钟（服务器时间基准）
const TR_SEC={'10m':600,'15m':900,'30m':1800,'1h':3600,'3h':10800,'6h':21600,'12h':43200,'1d':86400,'3d':259200,'7d':604800,'30d':2592000};
const TR_LB={'10m':'过去 10 分钟','15m':'15分钟','30m':'30分钟','1h':'1小时','3h':'3小时','6h':'6小时','12h':'12小时','1d':'1天','3d':'3天','7d':'7天','30d':'30天'};
function trSelChanged(){
  const v=$('trSel').value;
  if(v==='custom'){
    const bar=$('trCustomBar'); bar.style.display='flex';
    const fmtDT=ms=>{ if(!ms) return ''; const d=new Date(ms);
      const p=n=>String(n).padStart(2,'0');
      return `${d.getFullYear()}-${p(d.getMonth()+1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`; };
    $('trFromDt').value=fmtDT(TR.from); $('trToDt').value=fmtDT(TR.to);
    return;
  }
  $('trCustomBar').style.display='none';
  TR.val=v;
  if(v==='rt'){ TR={from:serverNow()-300*1000,to:0,label:'最近 5 分钟',val:'rt'}; }
  else{ const lb=TR_LB[v]||v; TR={from:serverNow()-TR_SEC[v]*1000,to:0,label:lb,val:v}; }
  renderChart();
}
function trCustomCancel(){
  $('trCustomBar').style.display='none';
  $('trSel').value=TR.val||'rt';
}
function trCustomApply(){
  const fv=$('trFromDt').value, tv=$('trToDt').value;
  const f=fv?new Date(fv).getTime():0, t=tv?new Date(tv).getTime():0;
  if(fv&&isNaN(f)||tv&&isNaN(t)) return toast('请选择有效的起止时间');
  if(f&&t&&f>t) return toast('开始时间不能晚于结束时间');
  const fmt=ms=>ms?new Date(ms).toLocaleString('zh-CN',{month:'2-digit',day:'2-digit',hour:'2-digit',minute:'2-digit'}):'';
  const label=f&&t?`${fmt(f)} ~ ${fmt(t)}`:f?`${fmt(f)} 起`:t?`至 ${fmt(t)}`:'实时';
  TR={from:f,to:t,label,val:'custom'};
  renderChart();
}
function setTR(from,to,label){ TR={from,to,label}; renderChart(); }
function viewChart(taskID, agentID){
  VC.taskID=taskID; VC.agentID=agentID; VC.full=null; VC.mode='single'; VC.agents=null; VC.histories=null;
  if(TR.val==='rt'){ TR.from=serverNow()-300*1000; }            // 最近 5 分钟，每次打开重新锚定
  else if(TR.val==='custom'){ /* 自定义时段保持用户选择 */ }
  else if(TR.val&&TR_SEC[TR.val]){ TR.from=serverNow()-TR_SEC[TR.val]*1000; } // 相对时段每次打开时重新锚定
  renderChart();
  // 拉取该 任务+节点 的完整历史（最多 2880 条），支持查看最长保留期内的时段
  api(`/api/v1/task-history?task_id=${encodeURIComponent(taskID)}&agent_id=${encodeURIComponent(agentID)}`)
    .then(d=>{ if(VC.taskID===taskID&&VC.agentID===agentID){ VC.full=d.points||[]; renderChart(); } })
    .catch(()=>{});
}
function renderChart(){
  if(VC.mode==='multi') return renderMultiChart();
  const taskID=VC.taskID, agentID=VC.agentID;
  const t = (G.overview.tasks||[]).find(x=>x.id===taskID); if(!t) return;
  const p = t.probes.find(x=>x.agent_id===agentID);
  let pts = VC.full || t.history[agentID] || [];
  if($('chartRangeHint')) $('chartRangeHint').textContent = VC.full&&VC.full.length?`可回溯至 ${new Date(VC.full[0].ts).toLocaleString('zh-CN',{month:'2-digit',day:'2-digit',hour:'2-digit',minute:'2-digit'})}`:'';
  if(TR.from||TR.to){ pts=pts.filter(x=>(!TR.from||x.ts>=TR.from)&&(!TR.to||x.ts<=TR.to)); }
  const ag = (G.overview.agents||[]).find(a=>a.id===agentID);
  const tgt = t.target&&t.target.startsWith('node:') ? (G.overview.agents||[]).find(a=>'node:'+a.id===t.target) : null;
  $('chartTitle').textContent = `${t.name} / ${p?p.agent:agentID} → ${t.resolved}`;
  const oks = pts.filter(x=>x.ok);
  const cur = pts.length?pts[pts.length-1]:null;
  const avg = oks.length?oks.reduce((s,x)=>s+x.ms,0)/oks.length:0;
  const peak = oks.length?Math.max(...oks.map(x=>x.ms)):0;
  const okRate = pts.length?Math.round(oks.length/pts.length*100):0;
  // 失败采样按 100% 丢包计入口径，与散点图/面积图一致（失败点的 loss 字段本身可能为 0）
  const losses = pts.map(lossOf);
  // 图表实际覆盖的起止时刻（按已按时间窗过滤后的采样点首尾求极值，精确到秒）
  let tsMin=0, tsMax=0;
  for(const x of pts){ if(!tsMin||x.ts<tsMin) tsMin=x.ts; if(x.ts>tsMax) tsMax=x.ts; }
  const fmtFull = ms=>{
    if(!ms) return '-';
    const d=new Date(ms), p2=n=>String(n).padStart(2,'0');
    return `${d.getFullYear()}-${p2(d.getMonth()+1)}-${p2(d.getDate())} ${p2(d.getHours())}:${p2(d.getMinutes())}:${p2(d.getSeconds())}`;
  };
  // 该「任务 + 节点」最近一次探测实际连到 / 解析到的目标 IP：CDN 域名在不同节点会解析到不同地址，
  // 必须显示本节点上报的 resolved_ip，而不是主控统一解析或目标域名本身。
  let nodeIPs = '';
  for(let k=pts.length-1;k>=0;k--){ if(pts[k].resolved_ip){ nodeIPs=pts[k].resolved_ip; break; } }
  if(!nodeIPs && p && p.resolved_ip) nodeIPs = p.resolved_ip;
  const ipList = splitResolvedIPs(nodeIPs);
  // 公网 IPv4 归属地直接接在 IP 后（geoSpan），不再单独用「IP归属地」行展示
  // 实际探测地址（与主控 ResolveTargetFor 口径一致）：目标为私网且开启回程公网探测时，
  // 源≠目标节点则改走其公网出口（同族优先：IPv4 用公网 IPv4，IPv6 用公网 IPv6）
  const revOn = tgt && (tgt.reverse_public===true || (tgt.reverse_public===undefined && G.settings&&G.settings.reverse_public));
  const pubOf = x => !x?'':((x.public_ip&&!isPrivIP(x.public_ip))?x.public_ip:(x.public_ip6&&!isPrivIP(x.public_ip6)?x.public_ip6:''));
  const tgtAddr = tgt?(tgt.ip||tgt.ip6||''):'';
  const probeAddr = (tgt && agentID!==tgt.id && revOn && isPrivIP(tgtAddr) && pubOf(tgt)) ? pubOf(tgt) : tgtAddr;
  const tgtHint = (tgt && probeAddr && probeAddr!==tgtAddr)
    ? ` <span class="muted" style="font-weight:400">(实际探测IP为其公网地址：${esc(probeAddr)})</span>` : '';
  // 目标归属地优先用本节点实际探测 IP（IPv4 优先），回退到 URL 中的 IP 字面量 / 节点互拨出口
  const rawTgtIp = (!tgt ? (t.resolved||'') : '');
  const tgtIp = isIpLiteral(rawTgtIp) ? rawTgtIp : (tgt?'':ipLiteralFrom(t.target));
  const v4 = ipList.find(x=>/^(?:\d{1,3}\.){3}\d{1,3}$/.test(x));
  const geoIP = tgt ? tgtIp : (v4 || ipList[0] || tgtIp); // 节点互拨仍按对端公网出口查归属地
  // 域名 / URL 目标显示本节点实际探测 IP（多个分行、每个都标注归属地）；旧版 Agent 未上报时回退原目标并提示刷新
  const targetIPHtml = tgt
    ? `${esc(tgtAddr||(t.resolved||t.target))}${geoSpan(tgtAddr)}${tgtHint}`
    : (ipList.length
        ? ipList.map(ipGeoHtml).join('<br>')
        : (()=>{ const lit = ipLiteralFrom(t.target)||t.resolved||t.target; return isIpLiteral(lit) ? ipGeoHtml(lit) : `${esc(lit)} <span class="muted" style="font-weight:400">(未上报解析IP，请刷新节点Agent)</span>`; })());
  const info = `<div class="ci-grid">
    <div class="ci-card"><div class="ci-hd">📤 监测节点（发起拨测）</div>
      <div class="ci-row"><b>节点名称</b><span>${esc(p?p.agent:agentID)}</span></div>
      ${agentIPv4Lines(ag).map(x=>`<div class="ci-row"><b>${x.label}</b><span class="mono">${esc(x.ip)}${geoSpan(x.ip)}</span></div>`).join('')}
      ${ag&&ag.ip6?`<div class="ci-row"><b>IPv6 地址</b><span class="mono" style="word-break:break-all">${esc(ag.ip6)}${geoSpan(ag.ip6)}</span></div>`:''}
      ${ag&&ag.public_ip6&&ag.public_ip6!==ag.ip6?`<div class="ci-row"><b>IPv6 出口</b><span class="mono" style="word-break:break-all">${esc(ag.public_ip6)}${geoSpan(ag.public_ip6)}</span></div>`:''}
    </div>
    <div class="ci-card"><div class="ci-hd">📥 被监测节点（拨测目标）</div>
      <div class="ci-row"><b>目标名称</b><span>${esc(tgt?tgt.name:(t.resolved||t.target))}</span></div>
      <div class="ci-row"><b>目标 IP</b><span class="mono" style="word-break:break-all">${targetIPHtml}</span></div>
      ${tgt&&tgt.ip6&&tgt.ip6!==tgtAddr?`<div class="ci-row"><b>IPv6 地址</b><span class="mono" style="word-break:break-all">${esc(tgt.ip6)}${geoSpan(tgt.ip6)}</span></div>`:''}
      ${tgt&&tgt.public_ip&&!(tgt.ip&&!isPrivIPText(tgt.ip))?`<div class="ci-row"><b>公网出口</b><span class="mono">${esc(tgt.public_ip)}${geoSpan(tgt.public_ip)}</span></div>`:''}
      ${tgt&&tgt.public_ip6&&tgt.public_ip6!==tgt.ip6?`<div class="ci-row"><b>IPv6 出口</b><span class="mono" style="word-break:break-all">${esc(tgt.public_ip6)}${geoSpan(tgt.public_ip6)}</span></div>`:''}
    </div>
  </div>`;
  // 所有解析出的 IP 都纳入归属地批量查询（公网 IPv4 + 公网 IPv6）；已有缓存 / 私网 / 域名会被自动跳过
  const geoIps = geoWanted([ag&&ag.public_ip, ag&&ag.public_ip6, (tgt&&tgt.public_ip)||'', (tgt&&tgt.public_ip6)||'', tgtAddr||'', geoIP, ...ipList].filter(Boolean));
  if(geoIps.length) lookupGeo(geoIps).then(changed=>{ if(changed && $('chartMask').classList.contains('show')) renderChart(); });
  show('chartMask');
  // 单节点大图与多节点合并图统一走同一套渲染：配色、刻度、面积阴影、红点失败标记与悬停交互完全一致。
  // 单节点仅在前面保留「监测节点 / 被监测节点」信息卡片，标题仍保留本节点的探测目标。
  VC.agents = [{id:agentID, name:(p&&p.agent)||agentID}];
  VC.histories = {[agentID]:pts};
  renderMultiChart(info);
  if($('chartTitle')) $('chartTitle').textContent = `${t.name} / ${p?p.agent:agentID} → ${t.resolved}`;
}

/* ---------- 多选批量操作 ---------- */
function selIDs(cls){return [...document.querySelectorAll('.'+cls+':checked')].map(x=>x.value);}
function selAll(cb,cls){
  document.querySelectorAll('.'+cls).forEach(x=>x.checked=cb.checked);
  updateSelBar(cls);
}
function updateSelBar(cls){
  const all=document.querySelectorAll('.'+cls), chk=document.querySelectorAll('.'+cls+':checked');
  const allCb={tkSel:'tkSelAll',incSel:'incSelAll',alertSel:'alertSelAll',dashSel:'dashSelAll',agSel:'agSelAll'}[cls];
  if(allCb){const el=$(allCb); if(el){ el.checked=all.length>0&&chk.length===all.length; el.indeterminate=chk.length>0&&chk.length<all.length; }}
  const bar={tkSel:'batchBar',incSel:'incBatchBar',alertSel:'alertBatchBar',dashSel:'dashBatchBar',agSel:'agBatchBar'}[cls];
  const cnt={tkSel:'batchCount',incSel:'incCount',alertSel:'alertCount',dashSel:'dashCount',agSel:'agCount'}[cls];
  if(bar){const b=$(bar); if(!b) return; b.style.display=chk.length?'inline-flex':'none'; const c=cnt?$(cnt):null; if(c)c.textContent=chk.length;}
}
async function batchTasks(action){
  const ids=selIDs('tkSel'); if(!ids.length) return toast('请先勾选任务');
  const label={delete:'删除',enable:'启用',disable:'停用'}[action];
  if(action==='delete'&&!confirm(`确定删除选中的 ${ids.length} 个任务？相关拨测数据将一并清除`))return;
  try{
    const r=await api('/api/v1/tasks/batch',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({action,ids})});
    toast(`${label}完成：${r.affected} 个任务`); loadTasks(); refresh();
  }catch(e){toast('失败：'+e.message)}
}

/* 批量设置：对勾选任务统一修改告警渠道 / 拨测间隔 / 告警阈值；留空项不修改 */
function openBatchSet(){
  const ids=selIDs('tkSel'); if(!ids.length) return toast('请先勾选任务');
  const n=$('bsCount'); if(n) n.textContent=ids.length;
  ['bsInterval','bsLatency','bsLoss','bsSSL','bsFail','bsOk'].forEach(id=>{ const e=$(id); if(e) e.value=''; });
  const sc=$('bsSetChannels'); if(sc) sc.checked=false;
  bsChannelsToggle();
  show('batchSetMask');
}
function bsChannelsToggle(){
  const sc=$('bsSetChannels'); if(!sc) return;
  const w=$('bsChannelsWrap'); if(!w) return;
  w.style.display=sc.checked?'':'none';
  if(sc.checked) renderChannelChecks('bsChannels',[]);
}
function numOrUndef(id){
  const e=$(id); if(!e) return undefined;
  const v=(e.value||'').trim(); if(v==='') return undefined;
  const n=parseInt(v,10); return isNaN(n)?undefined:n;
}
async function saveBatchSet(){
  const ids=selIDs('tkSel'); if(!ids.length) return toast('请先勾选任务');
  const fields={};
  const map={bsInterval:'interval',bsLatency:'latency',bsLoss:'loss',bsSSL:'ssl',bsFail:'fail',bsOk:'ok'};
  for(const [id,key] of Object.entries(map)){ const v=numOrUndef(id); if(v!==undefined) fields[key]=v; }
  const sc=$('bsSetChannels');
  if(sc&&sc.checked){ fields.set_channels=true; fields.channels=checkedValues('bsChannels'); }
  const sg=$('bsSetGroup');
  if(sg&&sg.checked){ fields.set_group=true; fields.group=(($('bsGroup')?.value)||'').trim(); }
  if(!Object.keys(fields).length) return toast('请至少填写一项要修改的参数，或勾选「修改告警推送渠道」');
  if(!confirm(`确定把以上设置应用到选中的 ${ids.length} 个任务？留空项保持不变`)) return;
  try{
    const r=await api('/api/v1/tasks/batch',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({action:'patch',ids,fields})});
    hide('batchSetMask');
    toast(`批量设置完成：${r.affected} 个任务已更新`); loadTasks(); refresh();
  }catch(e){toast('失败：'+e.message)}
}
async function batchDel(res,cls,barId){
  const ids=selIDs(cls); if(!ids.length) return toast('请先勾选');
  if(!confirm(`确定删除选中的 ${ids.length} 条记录？`))return;
  try{
    const r=await api(`/api/v1/${res}?ids=${ids.join(',')}`,{method:'DELETE'});
    toast(`已删除 ${r.deleted} 条`); refreshTab(barId.includes('inc')?'incidents':'alerts');
  }catch(e){toast('失败：'+e.message)}
}
async function clearAll(res,msg){
  if(!confirm(msg+'此操作不可恢复。'))return;
  try{
    const r=await api(`/api/v1/${res}?all=1`,{method:'DELETE'});
    toast(`已清空 ${r.deleted} 条`);
  }catch(e){toast('失败：'+e.message)}
  refreshTab(res==='incidents'?'incidents':'alerts');
}
function refreshTab(t){
  if(t==='incidents')loadIncidents(); else loadAlerts();
}

async function dashBatchDelete(){
  const ids=selIDs('dashSel'); if(!ids.length) return toast('请先勾选任务');
  if(!confirm(`确定删除选中的 ${ids.length} 个任务？相关拨测数据将一并清除`))return;
  try{
    const r=await api('/api/v1/tasks/batch',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({action:'delete',ids})});
    toast(`删除完成：${r.affected} 个任务`);
    dashClearSel(); refresh();
  }catch(e){toast('失败：'+e.message)}
}
function dashClearSel(){
  document.querySelectorAll('.dashSel').forEach(x=>x.checked=false);
  const a=$('dashSelAll'); if(a){a.checked=false; a.indeterminate=false;}
  updateSelBar('dashSel');
}
async function loadTasks(){
  if(!$('taskMgrRows')) return; // 仅拨测任务页；其它页面保存任务后靠 refresh() 刷新本页
  const tasks = await api('/api/v1/tasks');
  G.tasks = tasks;
  const ov = G.overview||{agents:[]};
  const srcNames = id => (ov.agents.find(a=>a.id===id)||{}).name||id;
  pgFilter('tasks',{
    placeholder:'搜索任务名 / 目标 / 标签 / 执行节点…',
    text:t=>[t.name,taskTypeFull(t),t.ip_version||'',t.group||'',t.target,t.resolved,
      t.target&&t.target.startsWith('node:')?srcNames(t.target.slice(5)):'',
      (t.sources||[]).map(srcNames).join(' ')].join(' '),
    filters:[
      {id:'type',label:'类型',options:[{v:'__all__',t:'全部类型'},{v:'ping',t:'ICMP Ping (IPv4)'},{v:'ping6',t:'ICMP Ping (IPv6)'},{v:'tcp',t:'TCP 端口 (IPv4)'},{v:'tcp6',t:'TCP 端口 (IPv6)'},{v:'http',t:'HTTP(S) (IPv4)'},{v:'http6',t:'HTTP(S) (IPv6)'},{v:'dns',t:'DNS 解析 (IPv4)'},{v:'dns6',t:'DNS 解析 (IPv6)'}],get:t=>taskUIType(t)},
      {id:'status',label:'状态',options:[{v:'__all__',t:'全部状态'},{v:'on',t:'启用'},{v:'off',t:'停用'},{v:'bad',t:'异常'}],get:t=>(t.issue_node_deleted||[]).length?'bad':(t.enabled!==false?'on':'off')},
      {id:'group',label:'标签',options:pgGroupOptions(tasks),get:pgGroupGet}
    ]
  });
  pgRender('tasks', sortTasks(tasks,TM_SORT), t=>{
    const deleted = (t.issue_node_deleted||[]);
    const statusCell = deleted.length
      ? `<span class="badge bad" title="节点异常：${esc(deleted.join('、'))}，已移除相关节点，任务继续在其余节点执行">节点异常</span>`
      : `<span class="badge badge-toggle ${t.enabled!==false?'ok':'off'}" onclick="toggleTaskEnabled('${t.id}',${t.enabled===false?'true':'false'})" title="点击${t.enabled!==false?'暂停':'启用'}该任务">${t.enabled!==false?'启用':'暂停'}</span>`;
    const nodeCell = t.sources.map(src=>{
      const a=ov.agents.find(x=>x.id===src);
      return a ? `<span class="nlink" data-tip="节点 ID：${esc(a.id)}" title="节点 ID：${esc(a.id)}" onclick="viewNode('${a.id}')">${esc(a.name)}</span>`
               : `<span class="badge bad" title="节点已删除：${esc(srcNames(src))}">${esc(srcNames(src))}（已删除）</span>`;
    }).join('、');
    const targetCell = t.target&&t.target.startsWith('node:')
      ? (()=>{ const a=ov.agents.find(x=>x.id===t.target.slice(5));
          return a ? `<span class="nlink" data-tip="节点 ID：${esc(t.target)}" title="节点 ID：${esc(t.target)}" onclick="viewNode('${a.id}')">${esc(a.name)}</span>`
                   : `<span class="badge bad" data-tip="节点 ID：${esc(t.target)}">${esc(srcNames(t.target.slice(5)))}（已删除）</span>`; })()
      : `<span class="muted">${esc(t.target)}</span>`;
    // 当前时延：单胶囊。所有执行节点最近采样的平均时延；任一节点异常则直接显示「异常」
    const latCell = (()=>{
      const ovT=(G.overview&&G.overview.tasks||[]).find(x=>x.id===t.id);
      const ps=((ovT&&ovT.probes)||[]).filter(p=>!p.node_deleted&&p.has_data);
      if(!ps.length) return '<span class="muted">-</span>';
      const bad=ps.some(p=>!(p.ok&&typeof p.avg_ms==='number'));
      if(bad) return `<span class="badge bad lat" title="存在执行节点最近一次拨测失败（${ps.length} 个节点）">异常</span>`;
      const avg=ps.reduce((s,p)=>s+p.avg_ms,0)/ps.length;
      return `<span class="badge ok lat" title="所有节点平均时延（${ps.length} 个节点）">${avg.toFixed(1)}ms</span>`;
    })();
    return `<tr>
    <td><input type="checkbox" class="tkSel" value="${t.id}" onchange="updateSelBar('tkSel')"></td>
    <td><b class="rowname nlink" onclick="openTaskModal('${t.id}')" title="点击直接编辑任务（名称/目标/间隔/节点等）">${esc(t.name)}</b>${deleted.length?'<span class="badge bad" style="margin-left:6px" title="'+esc('节点异常：'+deleted.join('、'))+'">节点异常</span>':''}</td>
    <td class="ctr">${groupCellHtml(t.group,t.id,t.name,'task')}</td>
    <td class="ctr"><span class="badge badge-type ${t.type==='ping'?'ok':'warn'}" title="${taskTypeTitle(t)}">${taskTypeText(t)}</span></td>
    <td class="muted">${targetCell}</td>
    <td>${t.port||'-'}</td>
    <td>${t.interval_sec}s</td>
    <td class="muted">失败${t.fail_threshold}次 / 恢复${t.success_threshold}次</td>
    <td class="ctr">${latCell}</td>
    <td class="ctr">${statusCell}</td>
    <td class="muted">${nodeCell}</td>
    <td><div class="task-ops">
      <button class="ibtn ag-act" onclick="openTaskModal('${t.id}')" title="编辑任务（名称 / 目标 / 间隔 / 渠道等）" aria-label="编辑任务"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 20h9M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4z"/></svg></button>
      <button class="ibtn ag-act${t.enabled===false?' ag-up':''}" onclick="toggleTaskEnabled('${t.id}',${t.enabled===false?'true':'false'})" title="${t.enabled===false?'启用':'暂停'}该任务" aria-label="${t.enabled===false?'启用':'暂停'}任务">${t.enabled===false?'<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polygon points="5 3 19 12 5 21 5 3"/></svg>':'<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="6" y="4" width="4" height="16"/><rect x="14" y="4" width="4" height="16"/></svg>'}</button>
      <button class="ibtn ag-act danger" onclick="delTask('${t.id}')" title="删除该拨测任务" aria-label="删除任务"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 6h18M8 6V4h8v2M6 6l1 14h10l1-14M10 10v7M14 10v7"/></svg></button>
      <button class="ibtn ag-act" onclick="openMtrPick('${t.id}')" title="立即采集 MTR（去程 / 回程 / 双向）" aria-label="采集 MTR"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 12h4l2.5-7 4 14 2.5-7H21"/></svg></button>
      <button class="ibtn ag-act" onclick="viewTaskChart('${t.id}')" title="查看监控数据（时延 / 丢包趋势大图）" aria-label="查看监控数据"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 3v18h18"/><path d="m7 15 4-5 3 3 5-7"/></svg></button>
    </div></td>
  </tr>`;
  }, {tbody:'taskMgrRows',bar:'tasksPager',filterBar:'tasksFilter',empty:'暂无任务',colspan:12,after:()=>{updateSelBar('tkSel');updateSortArrows('tmHead',TM_SORT);}});
}

async function loadIncidents(){
  if(!$('incRows')) return; // 仅故障事件页
  const list = await api('/api/v1/incidents');
  // 非 Ping 任务按策略不采集 MTR：两列统一显示「无数据」，点击「查看」看策略说明
  const noMTR = '<span class="badge off" title="仅 ICMP Ping 任务采集双向 MTR，点击查看策略说明">无数据</span>';
  pgFilter('incidents',{
    placeholder:'搜索事件ID / 任务 / 节点 / 目标…',
    text:i=>[i.id,i.task_name,i.agent_name,i.target_name,i.target_ip].join(' '),
    filters:[
      {id:'resolved',label:'恢复状态',options:[{v:'__all__',t:'全部状态'},{v:'open',t:'未恢复'},{v:'resolved',t:'已恢复'}],get:i=>i.resolved_at?'resolved':'open'},
      {id:'mtr',label:'MTR',options:[{v:'__all__',t:'全部'},{v:'yes',t:'已采集'},{v:'no',t:'无数据'}],get:i=>i.mtr_applicable===false?'no':((i.forward_raw||i.reverse_raw)?'yes':'no')}
    ]
  });
  pgRender('incidents', list, i=>`<tr>
    <td><input type="checkbox" class="incSel" value="${i.id}" onchange="updateSelBar('incSel')"></td>
    <td class="mono">${esc(i.id)}</td><td>${esc(i.task_name)}</td><td>${esc(i.agent_name)}</td>
    <td class="muted" title="${esc(i.target_ip||i.target_name||'')}">${esc(i.target_name||'-')}</td>
    <td class="muted">${fmtTime(i.started_at)}</td>
    <td class="muted">${i.resolved_at?fmtTime(i.resolved_at):'<span style="color:var(--bad)">未恢复</span>'}</td>
    <td class="ctr">${i.mtr_applicable===false?noMTR:(i.forward_raw?'<span class="badge ok">已采集</span>':'<span class="muted">-</span>')}</td>
    <td class="ctr">${i.mtr_applicable===false?noMTR:(i.reverse_raw?'<span class="badge ok">已采集</span>':(i.reverse_expected?'<span class="badge warn">采集中</span>':'<span class="badge off">外部目标</span>'))}</td>
    <td><button class="btn sm" onclick="viewMTR('${i.id}')">查看</button></td>
  </tr>`, {tbody:'incRows',bar:'incidentsPager',filterBar:'incidentsFilter',empty:'暂无故障事件 🎉',colspan:10,after:()=>updateSelBar('incSel')});
}

async function loadAlerts(){
  if(!$('alertRows')) return; // 仅告警记录页
  const list = await api('/api/v1/alerts');
  pgFilter('alerts',{
    placeholder:'搜索任务 / 节点 / 告警内容…',
    text:a=>[a.type,a.task_name,a.agent_name,a.message].join(' '),
    filters:[
      {id:'type',label:'告警类型',options:[{v:'__all__',t:'全部类型'},{v:'fail',t:'异常'},{v:'offline',t:'离线'},{v:'recover',t:'恢复'},{v:'latency',t:'时延'},{v:'ssl',t:'证书'},{v:'loss',t:'丢包'},{v:'info',t:'MTR'}],get:a=>a.type},
      {id:'delivered',label:'推送状态',options:[{v:'__all__',t:'全部'},{v:'1',t:'已推送'},{v:'0',t:'未推送'}],get:a=>a.delivered?'1':'0'}
    ]
  });
  pgRender('alerts', list, a=>{
    const alertBadges = {fail:['bad','异常'],offline:['bad','离线'],recover:['ok','恢复'],latency:['warn','时延'],ssl:['warn','证书'],loss:['warn','丢包'],info:['warn','MTR']};
    const ab = alertBadges[a.type] || ['warn', a.type || 'MTR'];
    const typeBadge = `<span class="badge ${ab[0]}">${ab[1]}</span>`;
    return `<tr><td><input type="checkbox" class="alertSel" value="${a.id}" onchange="updateSelBar('alertSel')"></td><td class="muted">${fmtTime(a.time)}</td><td>${typeBadge}</td>
      <td>${esc(a.task_name)}</td><td>${esc(a.agent_name)}</td>
      <td style="white-space:pre-wrap;max-width:420px">${esc(a.message)}</td>
      <td>${a.delivered?'<span class="badge ok">已推送</span>':'<span class="badge off">未推送</span>'}</td></tr>`;
  }, {tbody:'alertRows',bar:'alertsPager',filterBar:'alertsFilter',empty:'暂无告警记录',colspan:7,after:()=>updateSelBar('alertSel')});
}

// MTR 查看（双向）；非 Ping 任务改为展示采集策略说明
async function viewMTR(id){
  const list = await api('/api/v1/incidents');
  const i = list.find(x=>x.id===id); if(!i) return;
  const applicable = i.mtr_applicable!==false;
  $('mtrModal').classList.toggle('policy',!applicable); // 非 Ping 策略说明用紧凑小字弹窗
  $('mtrTitle').textContent = `${applicable?'双向 MTR 详情':'MTR 采集策略'} - ${i.task_name} (${i.id})`;
  // 节点 / 目标关键信息（名称 + IP），详情与策略说明两种视图共用
  const detail = `<div class="mtr-detail">
    <div class="mtr-detail-item"><span class="mtr-detail-k">节点</span><span class="mtr-detail-v">${esc(i.agent_name||'-')}${i.agent_ip?` <span class="mtr-detail-ip">${esc(i.agent_ip)}</span>`:''}</span></div>
    <div class="mtr-detail-item"><span class="mtr-detail-k">目标</span><span class="mtr-detail-v">${esc(i.target_name||'-')}${i.target_ip&&i.target_ip!==i.target_name?` <span class="mtr-detail-ip">${esc(i.target_ip)}</span>`:''}</span></div>
    ${i.reverse_target?`<div class="mtr-detail-item full"><span class="mtr-detail-k">回程目标</span><span class="mtr-detail-v">${esc(i.reverse_target)}</span></div>`:''}
  </div>`;
  if(!applicable){
    $('mtrBody').innerHTML = detail + `<div class="mtr-policy">
      <p class="mtr-meta">节点 ${esc(i.agent_name)} · 开始 ${fmtTime(i.started_at)} · ${i.resolved_at?'已恢复 '+fmtTime(i.resolved_at):'未恢复'}</p>
      <h4>本次事件无 MTR 数据</h4>
      <p>任务不是 ICMP Ping 检测类型，按策略不下发 MTR 指令，事件列表两列显示「无数据」；这是策略性不采集，不是节点采集失败。</p>
      <h4>采集策略</h4>
      <p>仅 <b>ICMP Ping 检测任务</b>在故障触发时采集双向 MTR（源节点去程 + 互拨目标节点回程）；TCP / HTTP(S) / DNS 只记录事件并推送告警，不采集、也不会显示「采集中」。</p>
      <h4>原因与建议</h4>
      <p>MTR 基于 ICMP 路径探测，对端口连接、URL 响应、域名解析类故障无参考价值，且不少目标不响应 ICMP；需要路径诊断可为同一目标另建 Ping 任务。</p>
    </div>`;
    show('mtrMask'); return;
  }
  let html = detail + `<p class="muted" style="margin:8px 0">开始 ${fmtTime(i.started_at)} · ${i.resolved_at?'已恢复 '+fmtTime(i.resolved_at):'未恢复'}</p>`;
  html += `<h2 style="font-size:12px;margin-bottom:4px">▲ 去程（节点 → 目标）</h2>`;
  html += i.forward_raw?`<pre class="mtr">${esc(i.forward_raw)}</pre>`:'<p class="muted">采集中或不可用</p>';
  html += `<h2 style="font-size:12px;margin:10px 0 4px">▼ 回程（目标 → 节点，仅节点互拨）</h2>`;
  if(i.reverse_target) html += `<p class="muted" style="font-size:11px;margin-bottom:4px">回程探测目标：${esc(i.reverse_target)}</p>`;
  html += i.reverse_raw?`<pre class="mtr">${esc(i.reverse_raw)}</pre>`
    :(i.reverse_expected?'<p class="muted">采集中…</p>':'<p class="muted">目标为外部地址，无回程采集</p>');
  $('mtrBody').innerHTML = html;
  show('mtrMask');
}

/* ---------- 任务多节点合并图：一张图内对比所有执行节点的时延，每个节点一个颜色 ---------- */
let MC_UID=0;
const MC_COLORS=['#22d3ee','#f472b6','#a3e635','#fbbf24','#818cf8','#34d399','#fb7185','#60a5fa','#facc15','#c084fc','#2dd4bf','#f97316'];
// 浅色主题用更深的颜色，避免亮色曲线在白底上看不清
const MC_COLORS_LIGHT=['#0891b2','#db2777','#4d7c0f','#b45309','#4f46e5','#059669','#e11d48','#2563eb','#a16207','#7c3aed','#0d9488','#c2410c'];
function mcPalette(){ return document.documentElement.dataset.theme==='light' ? MC_COLORS_LIGHT : MC_COLORS; }
function mcDownsample(pts){
  if(pts.length<=400) return pts;
  const step=Math.ceil(pts.length/400), out=[];
  for(let i=0;i<pts.length;i+=step) out.push(pts[i]);
  if(out[out.length-1]!==pts[pts.length-1]) out.push(pts[pts.length-1]);
  return out;
}
// 按实际数据范围给出「好看」的刻度上限（1/2/2.5/5/10 × 10^n），避免固定 0~100 让小数值曲线贴底
function mcNiceMax(v,min){
  if(!(v>0)) return min||1;
  const exp=Math.floor(Math.log10(v)), base=Math.pow(10,exp), n=v/base;
  const m=n<=1?1:n<=2?2:n<=2.5?2.5:n<=5?5:10;
  return Math.max(min||0,m*base);
}
function renderMultiChart(prefixHtml=''){
  const tid=VC.taskID;
  const t=(G.overview&&G.overview.tasks||[]).find(x=>x.id===tid)||{};
  const agents=VC.agents||[];
  const body=$('chartBody');
  if(!body) return;
  const w=Math.max(Math.floor((body.clientWidth||900)-36),560);
  const padL=44, padR=14, padT=14, padB=22, cw=w-padL-padR;
  const hMs=200, chMs=hMs-padT-padB;      // 下图：时延
  const hLoss=160, chLoss=hLoss-padT-padB; // 上图：丢包率
  // 纯线条渲染：不画面积底色与柔光，多条曲线靠颜色区分，保持画面干净
  // 汇总当前时间窗内所有节点的采样（时间轴按真实时间戳，跨节点天然对齐）
  const all=[]; let earliest=0;
  agents.forEach(a=>{
    const src=(VC.histories&&VC.histories[a.id])||((t.history||{})[a.id])||[];
    if(src.length&&(!earliest||src[0].ts<earliest)) earliest=src[0].ts;
    src.forEach(p=>{
      if((TR.from&&p.ts<TR.from)||(TR.to&&p.ts>TR.to)) return;
      all.push({ts:p.ts,ms:p.ok?(p.ms||0):-1,loss:lossOf(p),ok:!!p.ok,aid:a.id,
        pingCount:p.ping_count||0,resolvedIP:p.resolved_ip||''});
    });
  });
  VC.multiPts=all;
  if($('chartTitle')) $('chartTitle').textContent=`${t.name||tid} · ${agents.length} 个节点同图对比`;
  if($('chartRangeHint')) $('chartRangeHint').textContent=earliest
    ?`可回溯至 ${new Date(earliest).toLocaleString('zh-CN',{month:'2-digit',day:'2-digit',hour:'2-digit',minute:'2-digit'})}`
    :'加载完整历史中…';
  const okMs=all.filter(p=>p.ok).map(p=>p.ms);
  // 刻度按实际数据自适应：时延最小 1ms，丢包最小 1%（失败采样 100% 时自然到 100）
  const maxMs=mcNiceMax(Math.max(...okMs,0),1);
  const maxLoss=mcNiceMax(Math.max(...all.map(p=>p.loss),0),1);
  // X 轴以用户选择的时间窗为准（TR.to=0 表示「现在」），而不是数据点首尾时刻：
  // 节点离线、无新上报时，时间轴仍推进到当前时刻，无数据区间自然留白，
  // 不会再停留在最后一次上报的时间造成「一直在上报」的错觉，也不会出现 ts=0 的 08:00 刻度。
  let tsMin=TR.from||0, tsMax=TR.to||serverNow();
  if(!tsMin){
    for(const p of all){ if(!tsMin||p.ts<tsMin) tsMin=p.ts; }
    if(!tsMin) tsMin=tsMax-1800*1000; // 无时间窗且完全无数据时回退到最近 30 分钟，杜绝 ts=0 的 08:00 刻度
  }
  if(!(tsMax>tsMin)) tsMax=tsMin+1;
  const span=tsMax-tsMin;
  const X=ts=>padL+(ts-tsMin)/span*cw;
  const Yms=ms=>padT+chMs-(Math.max(0,ms)/maxMs)*chMs;
  const Yloss=loss=>padT+chLoss-(Math.max(0,Math.min(maxLoss,loss))/maxLoss)*chLoss;
  const gridFor=(max,ch,fmt,label)=>{
    let g='';
    for(let i=0;i<=4;i++){
      const gy=padT+ch-ch*i/4, main=i===0||i===4;
      g+=`<line x1="${padL}" y1="${gy.toFixed(1)}" x2="${w-padR}" y2="${gy.toFixed(1)}" stroke="${main?'var(--cg2)':'var(--cg)'}" stroke-opacity="${main?'.95':'.6'}" stroke-dasharray="${main?'':'3 5'}"/>`
        +`<text x="${padL-6}" y="${(gy+3).toFixed(1)}" font-size="9.5" fill="var(--muted)" opacity=".85" text-anchor="end">${fmt(max*i/4)}</text>`;
    }
    if(label){
      g+=`<text x="${padL+8}" y="${padT+12}" font-size="9" fill="var(--muted)" opacity=".75" style="letter-spacing:1.2px">${label}</text>`
        +`<text x="${w-padR-4}" y="${padT+12}" font-size="9" fill="var(--muted)" opacity=".75" text-anchor="end">${all.length?`峰值 ${fmt(max)}`:'无数据'}</text>`;
    }
    return g;
  };
  // 与时间轴刻度对齐的淡竖向参考线，让两张图看起来是同一套仪表盘
  const vGridFor=(h,ch)=>{
    let v='';
    for(let k=0;k<=4;k++){
      const x=X(tsMin+span*k/4).toFixed(1);
      v+=`<line x1="${x}" y1="${padT}" x2="${x}" y2="${padT+ch}" stroke="var(--cg)" stroke-opacity=".45" stroke-dasharray="2 5"/>`;
    }
    return v;
  };
  const axisFor=h=>{
    let a='';
    for(let k=0;k<=4;k++){
      const x=X(tsMin+span*k/4);
      a+=`<text x="${Math.min(Math.max(x-16,0),w-60).toFixed(0)}" y="${h-5}" font-size="9" fill="var(--muted)" opacity=".85">${fmtTimeShort(tsMin+span*k/4)}</text>`;
    }
    return a;
  };
  const uid=++MC_UID;
  const COLORS=mcPalette();
  let defs='',msAreas='',lossAreas='',msLines='',lossLines='',failDots='',legend='';
  agents.forEach((a,ci)=>{
    const color=COLORS[ci%COLORS.length];
    const pts=mcDownsample(all.filter(p=>p.aid===a.id).sort((x,y)=>x.ts-y.ts));
    // 曲线图：线条下方渐变阴影，不画柱形、柔光与打点
    const gMs=`mcM${uid}_${ci}`, gLoss=`mcL${uid}_${ci}`;
    defs+=`<linearGradient id="${gMs}" x1="0" y1="0" x2="0" y2="1"><stop offset="0%" stop-color="${color}" stop-opacity=".26"/><stop offset="100%" stop-color="${color}" stop-opacity="0"/></linearGradient>`
       +`<linearGradient id="${gLoss}" x1="0" y1="0" x2="0" y2="1"><stop offset="0%" stop-color="${color}" stop-opacity=".22"/><stop offset="100%" stop-color="${color}" stop-opacity="0"/></linearGradient>`;
    // 下图：时延曲线，失败点断开（红点标在基线）
    let seg=[];
    const flush=()=>{
      if(seg.length>1){
        const xy=seg.map(p=>[+X(p.ts).toFixed(1),+Yms(p.ms).toFixed(1)]), path=smoothPath(xy), base=(padT+chMs).toFixed(1);
        msAreas+=`<path d="${path} L ${xy[xy.length-1][0]} ${base} L ${xy[0][0]} ${base} Z" fill="url(#${gMs})" stroke="none"/>`;
        msLines+=`<path d="${path}" fill="none" stroke="${color}" stroke-width="1.2" stroke-opacity=".95" stroke-linejoin="round" stroke-linecap="round"/>`;
      }
      seg=[];
    };
    pts.forEach(p=>{
      if(p.ok) seg.push(p);
      else{
        flush();
        const cx=X(p.ts).toFixed(1), cy=(padT+chMs).toFixed(1);
        failDots+=`<circle cx="${cx}" cy="${cy}" r="2" fill="#ef4444" fill-opacity=".9"/>`;
      }
    });
    flush();
    // 上图：丢包率曲线（失败采样按 100% 计，lossOf 已夹取 0~100）
    const lossXY=pts.map(p=>[+X(p.ts).toFixed(1),+Yloss(p.loss).toFixed(1)]);
    if(lossXY.length>1){
      const path=smoothPath(lossXY), base=(padT+chLoss).toFixed(1);
      lossAreas+=`<path d="${path} L ${lossXY[lossXY.length-1][0]} ${base} L ${lossXY[0][0]} ${base} Z" fill="url(#${gLoss})" stroke="none"/>`;
      lossLines+=`<path d="${path}" fill="none" stroke="${color}" stroke-width="1.1" stroke-opacity=".92" stroke-linejoin="round" stroke-linecap="round"/>`;
    }
    const vals=pts.filter(p=>p.ok).map(p=>p.ms);
    const cur=vals.length?vals[vals.length-1]:null;
    const avg=vals.length?vals.reduce((s,v)=>s+v,0)/vals.length:0;
    const mx=vals.length?Math.max(...vals):0;
    const losses=pts.map(p=>p.loss);
    const lossCur=losses.length?losses[losses.length-1]:0;
    const lossAvg=losses.length?losses.reduce((s,v)=>s+v,0)/losses.length:0;
    legend+=`<span><i class="sw" style="background:${color}"></i><b>${esc(a.name)}</b> <em>时延</em> ${cur!=null?cur.toFixed(1):'-'} / 平均 ${avg.toFixed(1)} / 最大 ${mx.toFixed(1)} ms <em>丢包</em> 当前 ${lossCur.toFixed(0)}% / 平均 ${lossAvg.toFixed(1)}%</span>`;
  });
  const hits=(h,ch)=>all.length
    ?`<rect x="${padL}" y="${padT}" width="${cw}" height="${ch}" fill="transparent" style="cursor:crosshair" data-pad="${padL}" data-cw="${cw}" data-span="${span}" data-min="${tsMin}" onmousemove="mcTipMove(event)" onmouseleave="hideTip()"/>`
    :'';
  const svgMs=`<svg width="${w}" height="${hMs}" style="display:block;overflow:hidden"><defs>${defs}</defs>${vGridFor(hMs,chMs)}${gridFor(maxMs,chMs,v=>v.toFixed(v<10?1:0),'时延 / LATENCY')}${msAreas}${msLines}${failDots}${hits(hMs,chMs)}${axisFor(hMs)}</svg>`;
  const svgLoss=`<svg width="${w}" height="${hLoss}" style="display:block;overflow:hidden"><defs>${defs}</defs>${vGridFor(hLoss,chLoss)}${gridFor(maxLoss,chLoss,v=>v.toFixed(v<10?1:0)+'%','丢包率 / LOSS')}${lossAreas}${lossLines}${hits(hLoss,chLoss)}${axisFor(hLoss)}</svg>`;
  body.innerHTML=(prefixHtml||'')
    +`<div class="chartbox mc-box">${svgLoss}</div>`
    +`<p class="mc-cap">↑ 上图：丢包率 (%)（失败采样按 100% 计）</p>`
    +`<div class="chartbox mc-box">${svgMs}</div>`
    +`<p class="mc-cap">↓ 下图：时延 (ms)，底部红点=该节点探测失败；两图横轴对齐，悬停查看该时刻的时延与丢包</p>`
    +`<div class="legend mc-legend" style="justify-content:center">${legend||'<span class="muted">当前时段暂无采样</span>'}</div>`;
}
function mcTipMove(ev){
  const r=ev.currentTarget, svg=r.ownerSVGElement, box=svg.getBoundingClientRect();
  const scale=svg.viewBox.baseVal.width?svg.viewBox.baseVal.width/box.width:1;
  const x=(ev.clientX-box.left)*scale-Number(r.dataset.pad||0);
  const span=Number(r.dataset.span||1), cw=Number(r.dataset.cw||1);
  const ts=Number(r.dataset.min)+x/cw*span;
  const agents=VC.agents||[], pts=VC.multiPts||[], rows=[];
  const colors=mcPalette();
  const t=(G.overview&&G.overview.tasks||[]).find(x=>x.id===VC.taskID)||{};
  const metas=(G.overview&&G.overview.agents)||[];
  const detailed=agents.length===1; // 单节点按详情卡片完整展示；多节点同图对比按节点一行
  let tipGeoIps=[], tipResolvedIPs=[];
  // 多节点时先列出共用的目标信息，再一行一个节点，避免 8+ 节点逐项展开导致提示卡超出屏幕
  if(!detailed){
    rows.push(['sec','目标信息'],
      ['目标名称',esc(tipTargetName(t))],
      ['目标地址',esc(t.resolved||t.target||'-')]);
  }
  const MAX_TIP_NODES=12;
  let tipShown=0, tipHidden=0;
  agents.forEach((a,ci)=>{
    let best=null,gap=Infinity;
    for(const p of pts){ if(p.aid!==a.id) continue; const g=Math.abs(p.ts-ts); if(g<gap){gap=g;best=p;} }
    if(!best||gap>120000) return;
    if(!detailed&&tipShown>=MAX_TIP_NODES){ tipHidden++; return; }
    if(!detailed) tipShown++;
    const color=colors[ci%colors.length];
    const ag=metas.find(x=>x.id===a.id)||{};
    const loss=(best.loss||0).toFixed(2)+' %';
    const ms=best.ok?`${(best.ms||0).toFixed(1)} ms`:'-';
    const count=best.pingCount?`${best.pingCount} 个`:'-';
    const status=`<span class="${best.ok?'gt-ok':'gt-bad'}">${best.ok?'正常':'失败'}</span>`;
    if(detailed){
      rows.push(['sec','节点信息']);
      rows.push(['节点名称',esc(a.name)]);
      rows.push(['节点类型',esc(ag.os||'-')]);
      agentIPv4Lines(ag).forEach(x=>rows.push([x.label,`<span class="mono">${esc(x.ip)}${geoSpan(x.ip)}</span>`]));
      rows.push(['sec','目标信息']);
      rows.push(['目标名称',esc(tipTargetName(t))]);
      rows.push(['目标地址',esc(t.resolved||t.target||'-')]);
      const tipIPs=splitResolvedIPs(best.resolvedIP);
      if(tipIPs.length){
        rows.push(['解析 IP',`<span class="mono">${tipIPs.map(ipGeoHtml).join('<br>')}</span>`]);
        tipGeoIps=tipGeoIps.concat(geoWanted(tipIPs));
        tipResolvedIPs=tipIPs;
      }
      if(t.type==='ping') rows.push(['IP 版本', t.ip_version==='ipv6'?'IPv6（仅 AAAA）':'IPv4 / 自动（优先 IPv4）']);
      else if(t.ip_version==='ipv4'||t.ip_version==='ipv6') rows.push(['IP 版本', t.ip_version.toUpperCase()]);
      rows.push(['sec','探测结果']);
      rows.push(['丢包率',loss,'mc-val']);
      rows.push(['ping 包数',count,'mc-val']);
      rows.push(['时延',ms,'mc-val']);
      rows.push(['状态',status]);
    }else{
      // 同图对比：每个节点压成一行（参考总览页字段顺序，省略包数），节点多时也能完整显示
      rows.push([`<span style="color:${color}">●</span> ${esc(a.name)}`,
        `丢包 ${loss} · ${ms} · ${best.ok?'正常':'失败'}`,'mc-val']);
    }
  });
  if(tipHidden) rows.push(['其余节点',`另有 ${tipHidden} 个节点未显示`,'muted']);
  if(!rows.length) return;
  const title=new Date(ts).toLocaleString('zh-CN',{year:'numeric',month:'2-digit',day:'2-digit',hour:'2-digit',minute:'2-digit',second:'2-digit',hour12:false});
  showTip(ev,title,rows,detailed?'mc-tip':'mc-tip mc-tip-compact');
  // 与单节点提示保持一致：解析 IP 归属地异步补齐
  if(tipGeoIps.length){
    const tipEl=$('gtip'), key=`${VC.taskID}|${VC.mode}|${ts}`;
    tipEl.dataset.geokey=key;
    lookupGeo(tipGeoIps).then(changed=>{
      if(!changed||tipEl.style.display!=='block'||tipEl.dataset.geokey!==key) return;
      const row=[...tipEl.querySelectorAll('.row')].find(x=>x.querySelector('b')&&x.querySelector('b').textContent==='解析 IP');
      const span=row&&row.querySelector('span');
      if(span) span.innerHTML=`<span class="mono">${tipResolvedIPs.map(ipGeoHtml).join('<br>')}</span>`;
    });
  }
}

/* ---------- 拨测任务操作列「查看监控数据」：所有节点同图对比，不再弹窗选节点 ---------- */
function viewTaskChart(taskId){
  const t=(G.overview&&G.overview.tasks||[]).find(x=>x.id===taskId)||(G.tasks||[]).find(x=>x.id===taskId)||{};
  const probes=t.probes||[];
  const nodes=probes.length
    ? probes.map(p=>({id:p.agent_id,name:p.agent||p.agent_id}))
    : (t.sources||[]).map(id=>{const a=(G.overview&&G.overview.agents||[]).find(x=>x.id===id);return {id:id,name:(a&&a.name)||id};});
  if(!nodes.length){ toast('该任务暂无可查看的监控数据'); return; }
  VC.taskID=taskId; VC.agentID=''; VC.full=null; VC.mode='multi';
  VC.agents=nodes; VC.histories={};
  if(TR.val==='rt') TR.from=serverNow()-300*1000;
  else if(TR.val&&TR_SEC[TR.val]) TR.from=serverNow()-TR_SEC[TR.val]*1000;
  renderChart();
  show('chartMask');
  // 概览自带每个节点最近 30 点，先渲染；再并行拉完整历史供长周期时段查看
  Promise.all(nodes.map(n=>api(`/api/v1/task-history?task_id=${encodeURIComponent(taskId)}&agent_id=${encodeURIComponent(n.id)}`)
    .then(d=>[n.id,d.points||[]]).catch(()=>[n.id,[]])))
    .then(pairs=>{
      if(VC.mode!=='multi'||VC.taskID!==taskId||!$('chartMask').classList.contains('show')) return;
      VC.histories=Object.fromEntries(pairs);
      renderChart();
    });
}

/* ---------- 手动立即采集 MTR（任务列表操作列 MTR 模态选择框） ---------- */
// 用居中模态框代替下拉菜单，彻底避开表格内的定位/裁剪问题。
let MTR_PICK_TASK = null; // 当前选择框对应的任务 ID
function openMtrPick(taskId){
  MTR_PICK_TASK = taskId;
  const t = (G.tasks||[]).find(x=>x.id===taskId)||{};
  if($('mtrPickName')) $('mtrPickName').textContent = t.name||taskId||'';
  show('mtrPickMask');
}
function pickMtrDir(direction){
  const taskId = MTR_PICK_TASK;
  hide('mtrPickMask');
  MTR_PICK_TASK = null;
  if(taskId) manualMTR(taskId, direction);
}

let MANUAL_MTR_POLL = null; // 当前轮询定时器，切换任务时清除
const MTR_DIR_LABEL = {forward:'去程（节点 → 目标）',reverse:'回程（目标 → 节点）',both:'双向（去程 + 回程）'};
async function manualMTR(taskId, direction){
  if(MANUAL_MTR_POLL){ clearTimeout(MANUAL_MTR_POLL); MANUAL_MTR_POLL=null; }
  const t = (G.tasks||[]).find(x=>x.id===taskId)||{};
  $('mtrModal').classList.remove('policy');
  $('mtrTitle').textContent = `正在发起 MTR 采集 - ${t.name||taskId}`;
  $('mtrBody').innerHTML = `<p class="muted">正在下发采集指令，请稍候…</p>`;
  show('mtrMask');
  let started;
  try{
    started = await api('/api/v1/mtr/manual',{method:'POST',headers:{'Content-Type':'application/json'},
      body:JSON.stringify({task_id:taskId,direction:direction})});
  }catch(e){ $('mtrBody').innerHTML = `<p class="badge bad">发起失败：${esc(e.message)}</p>`; return; }
  const expected = started.expected||0;
  const dirLabel = MTR_DIR_LABEL[direction]||direction;
  const note = started.note?`<p class="muted" style="font-size:11.5px">${esc(started.note)}</p>`:'';
  if(expected===0){
    $('mtrTitle').textContent = `MTR 采集 - ${t.name||taskId}`;
    $('mtrBody').innerHTML = note + `<p class="badge warn">${dirLabel}：无可采集节点，指令未下发。${started.note||''}</p>`;
    return;
  }
  $('mtrTitle').textContent = `${dirLabel} MTR - ${t.name||taskId}`;
  const deadline = Date.now()+180000; // 最多轮询 3 分钟（MTR 单次约 20-30 秒，多节点顺序执行）
  async function poll(){
    if(!$('mtrMask').classList.contains('show')) return; // 弹窗已关闭，停止轮询
    let job;
    try{ job = await api('/api/v1/mtr/manual?job_id='+encodeURIComponent(started.job_id)); }
    catch(e){
      $('mtrBody').innerHTML = note + `<p class="badge bad">查询失败：${esc(e.message)}</p>`;
      return;
    }
    const results = job.results||[];
    const done = results.length>=expected;
    const timedOut = Date.now()>=deadline;
    // 地址单元：IP + 节点名 + 公网出口（内网节点附带公网地址，便于从公网定位）
    const addrHtml = (ip, name, pub) => {
      const ipTxt = esc(ip||'-');
      const nameTxt = name&&name!==ip ? `<span class="mtr-addr-name">${esc(name)}</span>` : '';
      const pubTxt = pub&&pub!==ip ? `<span class="mtr-addr-pub" title="公网出口">公网 ${esc(pub)}</span>` : '';
      return `<span class="mtr-addr"><b>${ipTxt}</b>${nameTxt}${pubTxt}</span>`;
    };
    // 展示顺序固定：先全部去程，再全部回程；同方向内保持上报时间顺序
    const dirOrder = r => r.direction==='forward' ? 0 : r.direction==='reverse' ? 1 : 2;
    const orderedResults = results.slice().sort((a,b)=>dirOrder(a)-dirOrder(b));
    const got = orderedResults.map(r=>{
      const label = r.direction==='reverse'?'回程':'去程';
      const okBadge = r.ok?'<span class="badge ok">成功</span>':'<span class="badge bad">失败</span>';
      return `<div class="mtr-result">
        <div class="mtr-result-head">
          <span class="badge ${r.direction==='reverse'?'warn':''}">${label}</span>
          <span class="mtr-route">${addrHtml(r.from,r.from_name,r.from_public)}<span class="mtr-arrow">→</span>${addrHtml(r.to,r.to_name,r.to_public)}</span>
          ${okBadge}
          <span class="muted" style="font-size:11px">${fmtTime(r.ts)}</span>
        </div>
        <pre class="mtr">${esc(r.raw||'（无数据）')}</pre>
      </div>`;
    }).join('');
    const status = done ? `<span class="badge ok">采集完成 ${results.length}/${expected}</span>`
      : timedOut ? `<span class="badge warn">采集超时，已收到 ${results.length}/${expected}（节点可能离线或采集中，请重试）</span>`
      : `<span class="badge warn">采集中 ${results.length}/${expected}…</span>`;
    $('mtrBody').innerHTML = note + `<p style="margin:4px 0 12px">${status}</p>` + (got||`<p class="muted">等待节点上报数据…</p>`);
    if(done||timedOut) return;
    MANUAL_MTR_POLL = setTimeout(poll, 2000);
  }
  await poll();
}

// 一键安装帮助（仅需 Agent 令牌，不含主控登录信息）
function shQ(s){ return "'" + String(s).replace(/'/g,"'\\''") + "'"; }
function instArg(){
  const n = ($('instName')?.value||'').trim();
  return n ? ` -- ${shQ(n)}` : '';
}
function instArgUpdate(){
  const a = instArg();
  document.querySelectorAll('.inst-arg').forEach(s=>{ s.textContent = a; });
}
function renderInstallHelp(sel){
  const base = location.origin;
  // 安装链接只带短期凭证；命令行里的令牌是密文，不再出现明文 token。
  const ticket = (G.settings && G.settings.install_ticket) || '';
  const shUrl = `${base}/install.sh?ticket=${ticket}`;
  const el = document.querySelector(sel); if(!el) return;
  el.innerHTML = `
    <div class="field" style="margin-bottom:14px"><label>节点名称（选填，留空则使用主机名；输入后命令自动更新）</label>
      <input id="instName" placeholder="如：上海节点-域名" oninput="instArgUpdate()" style="max-width:320px">
    </div>
    <div class="inst-grid" style="margin-bottom:6px">
      <div class="inst-box">
        <div class="field" style="margin-bottom:0"><div class="inst-box-h"><span class="inst-os">🐧</span><b>Linux / Alpine / VMware ESXi / OpenWrt</b><span class="inst-h-note">root 执行 · 自动识别系统与 CPU 架构</span></div>
          <div class="cmdrow"><span>curl -fsSL "${shUrl}" | sh -s<span class="inst-arg"></span></span>
          <button class="btn sm" onclick="copyText('curl -fsSL &quot;${shUrl}&quot; | sh -s'+instArg())">复制</button></div>
          <div class="cmdrow" style="margin-top:8px"><span>wget -qO- "${shUrl}" | sh -s<span class="inst-arg"></span></span>
          <button class="btn sm" onclick="copyText('wget -qO- &quot;${shUrl}&quot; | sh -s'+instArg())">复制（wget 版）</button></div>
          <div class="inst-notes">
            <div class="inst-note"><b class="inst-tag">通用</b><span>整行复制粘贴执行，不要手动改 <code>sh -s</code> 后面的部分；脚本自动装 mtr、下载 Agent 并注册开机自启（systemd / OpenRC / ESXi chkconfig / OpenWrt procd）</span></div>
            <div class="inst-note"><b class="inst-tag">Alpine</b><span>默认无 bash / curl，可直接用上面的 <code>wget -qO- ... | sh -s</code>；脚本会自动启用 community 仓库并执行 <code>apk update &amp;&amp; apk add mtr</code></span></div>
            <div class="inst-note"><b class="inst-tag">ESXi</b><span>需先开启 ESXi Shell / SSH；二进制装到 <code>/opt/x-watch</code>，温度通过 IPMI 传感器读取</span></div>
            <div class="inst-note"><b class="inst-tag">OpenWrt</b><span><code>opkg</code> 装 mtr，程序装到 <code>/usr/bin</code>、节点 ID 存 <code>/etc/x-watch</code>，由 procd 守护；日志 <code>logread | grep x-watch</code></span></div>
          </div>
        </div>
      </div>
      <div class="inst-box">
        <div class="field" style="margin-bottom:0"><div class="inst-box-h"><span class="inst-os">🪟</span><b>Windows 监控节点</b><span class="inst-h-note">管理员 PowerShell 执行</span></div>
          <div class="cmdrow"><span>(New-Object Net.WebClient).DownloadString('${base}/install.ps1?ticket=${ticket}') | iex</span>
          <button class="btn sm" onclick="copyText('(New-Object Net.WebClient).DownloadString(\\'${base}/install.ps1?ticket=${ticket}\\') | iex')">复制</button></div>
          <div class="inst-notes"><div class="inst-note"><b class="inst-tag">说明</b><span>客户端已集成 MTR，无需安装额外工具；自动注册计划任务开机自启</span></div></div>
        </div>
      </div>
    </div>
    <div class="inst-tip">💡 若提示 curl / wget 不存在，先装 <code>apt install -y curl</code>（Debian/Ubuntu）、<code>yum install -y curl</code>（CentOS）、<code>apk add curl</code>（Alpine）或 <code>opkg install curl</code>（OpenWrt，也可直接用上面的 wget 版命令）</div>
    <div class="inst-group">手动下载 Agent 二进制 <span class="help" onclick="helpPop(event,'install')">?</span></div>
    <div class="inst-links"><span class="inst-lk">服务器 / 桌面</span>
      <a href="${base}/api/v1/download/agent/linux/amd64?ticket=${ticket}">Linux amd64</a>
      <a href="${base}/api/v1/download/agent/linux/arm64?ticket=${ticket}">Linux arm64</a>
      <a href="${base}/api/v1/download/agent/esxi/amd64?ticket=${ticket}">ESXi amd64</a>
      <a href="${base}/api/v1/download/agent/windows/amd64?ticket=${ticket}">Windows amd64</a></div>
    <div class="inst-links"><span class="inst-lk">OpenWrt 路由器</span>
      <a href="${base}/api/v1/download/agent/openwrt/arm?ticket=${ticket}">arm（armv5/6/7）</a>
      <a href="${base}/api/v1/download/agent/openwrt/mipsle?ticket=${ticket}">mipsle（ramips/mt7621）</a>
      <a href="${base}/api/v1/download/agent/openwrt/mips?ticket=${ticket}">mips（ath79/ar71xx）</a>
      <a href="${base}/api/v1/download/agent/openwrt/amd64?ticket=${ticket}">amd64</a>
      <a href="${base}/api/v1/download/agent/openwrt/arm64?ticket=${ticket}">arm64</a></div>
    <div class="field" style="margin-top:16px;margin-bottom:0"><div class="inst-group">卸载 Agent（手动执行） <span class="help" onclick="helpPop(event,'uninstall')">?</span></div>
      <div class="cmdrow"><span>/usr/local/bin/x-watch-agent -uninstall</span>
        <button class="btn sm" onclick="copySibling(this)">复制（Linux root）</button></div>
      <div class="cmdrow" style="margin-top:8px"><span>/usr/bin/x-watch-agent -uninstall</span>
        <button class="btn sm" onclick="copySibling(this)">复制（OpenWrt root）</button></div>
      <div class="cmdrow" style="margin-top:8px"><span>/opt/x-watch/x-watch-agent -uninstall</span>
        <button class="btn sm" onclick="copySibling(this)">复制（ESXi root）</button></div>
      <div class="cmdrow" style="margin-top:8px"><span>C:\\x-watch\\x-watch-agent.exe -uninstall</span>
        <button class="btn sm" onclick="copySibling(this)">复制（Windows 管理员）</button></div>
      <div class="inst-tip" style="margin:10px 0 0">更省事：在「节点状态」点「卸载删除」，主控自动下发卸载指令，无需登录节点</div>
    </div>`;
  instArgUpdate();
}
// 卸载说明（本机程序）：原设置页卡片内容，现并入「节点状态 → ＋ 添加监控节点」弹窗，
// 与一键安装共用同一入口（不再单独提供「帮助说明」按钮），主控地址与接入令牌自动带入。
function renderUninstallHelp(sel){
  const base = location.origin;
  const tokenEnc = (G.settings && G.settings.token_enc) || '';
  const el = document.querySelector(sel); if(!el) return;
  el.innerHTML = `
    <div class="inst-lead">两个程序都自带「注册服务」与「卸载」能力，命令在目标机执行（需 root / 管理员）；主控地址与令牌已自动带入。</div>
    <div class="inst-grid">
      <div class="inst-box">
        <div class="field" style="margin-bottom:0"><div class="inst-box-h"><span class="inst-os">🐧</span><b>Linux · 注册为服务 / 卸载</b><span class="inst-h-note">root 执行</span></div>
          <div class="cmdrow"><span>/usr/local/bin/x-watch-agent -master ${base} -token ${tokenEnc} -install-service</span>
            <button class="btn sm" onclick="copySibling(this)">复制</button></div>
          <div class="cmdrow" style="margin-top:8px"><span>/usr/local/bin/x-watch-agent -uninstall</span>
            <button class="btn sm" onclick="copySibling(this)">复制</button></div>
          <div class="cmdrow" style="margin-top:8px"><span>/usr/local/bin/x-watch-master -uninstall -purge</span>
            <button class="btn sm" onclick="copySibling(this)">复制</button></div>
          <div class="inst-notes"><div class="inst-note"><b class="inst-tag">说明</b><span>依次：注册节点服务 / 卸载节点 / 卸载主控（加 -purge 才删数据）</span></div></div>
        </div>
      </div>
      <div class="inst-box">
        <div class="field" style="margin-bottom:0"><div class="inst-box-h"><span class="inst-os">🪟</span><b>Windows · 注册为服务 / 卸载</b><span class="inst-h-note">管理员执行</span></div>
          <div class="cmdrow"><span>C:\\x-watch\\x-watch-agent.exe -master ${base} -token ${tokenEnc} -install-service</span>
            <button class="btn sm" onclick="copySibling(this)">复制</button></div>
          <div class="cmdrow" style="margin-top:8px"><span>C:\\x-watch\\x-watch-agent.exe -uninstall</span>
            <button class="btn sm" onclick="copySibling(this)">复制</button></div>
          <div class="cmdrow" style="margin-top:8px"><span>C:\\x-watch-master\\x-watch-master.exe -uninstall -purge</span>
            <button class="btn sm" onclick="copySibling(this)">复制</button></div>
          <div class="inst-notes"><div class="inst-note"><b class="inst-tag">说明</b><span>Windows 用计划任务实现开机自启（XWatchAgent / XWatchMaster），卸载会删除任务与程序文件</span></div></div>
        </div>
      </div>
    </div>
    <div class="inst-tip" style="margin-top:10px">更省事：在「节点状态」点「卸载删除」，主控下发卸载指令，节点自动停服务并删除程序与数据；被卸载的节点不会自动上线，如需重新接入请先「清除卸载记录」</div>`;
}
// 节点列表 IPv4 / IPv6、公网出口 / IPv6 出口每一行后跟随的小复制图标：各复制本行地址。
// 用 data-ip 传值，避免把地址直接拼进 onclick 字符串导致引号转义问题。
function ipCopyBtn(ip, label){
  if(!ip) return '';
  const t = esc(ip);
  return `<button class="ip-copy" type="button" data-ip="${t}" onclick="copyIP(this)" title="复制${esc(label)}：${t}" aria-label="复制${esc(label)}"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="9" y="9" width="12" height="12" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg></button>`;
}
function copyIP(btn){
  const ip = (btn.dataset.ip||'').trim();
  if(!ip){ toast('该节点暂无可复制的 IP'); return; }
  copyText(ip);
}
function copySibling(btn){
  const row = btn.closest('.cmdrow');
  const span = row ? row.querySelector('span') : null;
  copyText(span ? span.textContent.trim() : '');
}
async function copyText(t){
  const div = document.createElement('div');
  div.innerHTML = t;
  t = div.textContent || t;
  // 安全上下文（HTTPS / localhost）优先用 Clipboard API
  if (navigator.clipboard && window.isSecureContext){
    try{ await navigator.clipboard.writeText(t); toast('已复制到剪贴板'); return; }catch(e){}
  }
  // 回退方案：HTTP 明文访问时 Clipboard API 不可用，用 execCommand 选中复制
  try{
    const ta = document.createElement('textarea');
    ta.value = t;
    ta.setAttribute('readonly','');
    ta.style.cssText = 'position:fixed;top:0;left:-9999px;opacity:0';
    document.body.appendChild(ta);
    ta.select();
    ta.setSelectionRange(0, ta.value.length);
    const ok = document.execCommand('copy');
    document.body.removeChild(ta);
    toast(ok ? '已复制到剪贴板' : '复制失败，请手动选择复制');
  }catch(e){
    toast('复制失败，请手动选择复制');
  }
}
function openNodeModal(){ renderInstallHelp('#nodeHelp'); renderUninstallHelp('#nodeUninstallHelp'); show('nodeMask'); }

// 一键百度拨测：打开「新建拨测任务」表单并预填配置（可选 IPv4 / IPv6 地址族），用户可再修改后自行保存
function quickBaidu(kind, fam){
  const ags = (G.overview&&G.overview.agents)||[];
  if(!ags.length){ toast('请先接入监控节点'); return; }
  const isDns = kind==='dns';
  openTaskModal(null, {
    name: (isDns ? 'DNS-百度' : 'HTTP-百度') + (fam==='ipv6' ? '-v6' : ''),
    type: isDns ? 'dns' : 'http',
    ip_version: fam==='ipv6' ? 'ipv6' : '',
    target: isDns ? 'www.baidu.com' : 'https://www.baidu.com',
    port: isDns ? 0 : 443,
    sources: ags.map(a=>a.id)
  });
}
// 快捷预设下拉菜单：点击切换显隐，点击空白处自动收起
function qkToggle(ev, id){
  ev.stopPropagation();
  const pop=document.getElementById(id), wrap=pop?pop.closest('.qk-wrap'):null;
  document.querySelectorAll('.qk-pop.show').forEach(p=>{
    p.classList.remove('show');
    const w=p.closest('.qk-wrap'); if(w) w.classList.remove('open');
  });
  if(pop){ pop.classList.toggle('show'); if(wrap) wrap.classList.toggle('open', pop.classList.contains('show')); }
}
document.addEventListener('click', ()=>{
  document.querySelectorAll('.qk-pop.show').forEach(p=>{
    p.classList.remove('show');
    const w=p.closest('.qk-wrap'); if(w) w.classList.remove('open');
  });
});

// 一键全网互拨：固定 ICMP Ping，地址族由 IP 版本选择（自动 / 仅 IPv4 / 仅 IPv6）
// 根据当前勾选实时计算有序两两互拨任务数 N*(N-1)；未选就是 0 个节点、0 个任务
function updateMeshPreview(){
  const box = $('mfSources'); if(!box) return;
  const checked = [...box.querySelectorAll('input:checked')].map(x=>x.value);
  const n = checked.length;                    // 未选=0
  const tasks = n>=2 ? n*(n-1) : 0;            // 有序两两：A→B 与 B→A 各一条；不足 2 个无法互拨
  const el = $('meshResult'); if(!el) return;
  if(n<2){
    el.textContent = `当前参与节点 ${n} 个${n?'（已选）':'（未选）'}；全网互拨至少需要 2 个参与节点，请勾选后再创建。`;
    return;
  }
  const isV6 = $('mfIPVersion') && $('mfIPVersion').value === 'ipv6';
  el.textContent = `当前参与节点 ${n} 个（已选），将自动创建 ${n} × ${n-1} = ${tasks} 个有序两两互拨任务（A→B 与 B→A 各一条），已有同名任务自动更新配置${isV6?'；IPv6 任务名带 v6 后缀，与 IPv4 分开':''}。Ping 任务节点故障时自动采集双向 MTR。`;
}
// 互拨弹窗：选「仅 IPv6」时参与节点只保留支持 IPv6 的，已勾选节点自动保留
function mfIPVersionChanged(){
  const v6=$('mfIPVersion').value==='ipv6';
  const checked=checkedValues('mfSources');
  const all=(G.overview&&G.overview.agents)||[];
  renderAgentChecks('mfSources',all,v6,a=>a.id,'updateMeshPreview()','暂无可用节点');
  restoreChecks('mfSources',checked);
  updateMeshPreview();
}
function openMeshModal(){
  const defIv = parseInt(G.settings&&G.settings.default_interval)||60;
  $('mfInterval').value = defIv;
  $('mfFail').value = parseInt(G.settings&&G.settings.default_fail)||3;
  $('mfOk').value = parseInt(G.settings&&G.settings.default_ok)||2;
  renderChannelChecks('mfChannels');
  mfIPVersionChanged();
  show('meshMask');
}
async function createMesh(){
  const sources = [...document.querySelectorAll('#mfSources input:checked')].map(x=>x.value);
  if(sources.length<2){ toast('全网互拨至少需要选择 2 个参与节点'); return; }
  try{
    const r = await api('/api/v1/mesh',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({
      type:'ping', ip_version:$('mfIPVersion').value,
      interval_sec:parseInt($('mfInterval').value)||60, fail_threshold:parseInt($('mfFail').value)||3,
      success_threshold:parseInt($('mfOk').value)||2, alert_channels:checkedValues('mfChannels'), sources})});
    toast(`全网互拨已设置：新建 ${r.created} 个任务，更新 ${r.updated} 个`);
    hide('meshMask'); loadTasks(); refresh();
  }catch(e){toast('失败：'+e.message)}
}

// 任务弹窗
let editingTask = null;
// 节点是否具备 IPv6：以本机 v6 / v6 出口为准；IPv6-only 节点可能把 v6 报在 ip 字段
function agentHasV6(a){
  return !!(a && (isIPv6Text(a.ip6)||isIPv6Text(a.public_ip6)||isIPv6Text(a.ip)));
}
// 统一的节点勾选渲染：IPv6 模式下也列出全部节点，不支持 v6 的置灰禁选并提示原因。
// valueFn 决定 value（节点 ID 或 node:<id>），onChange 为勾选变化回调。
function renderAgentChecks(containerId, agents, v6, valueFn, onChange, emptyText){
  const box=$(containerId); if(!box) return 0;
  let usable=0;
  box.innerHTML=agents.map(a=>{
    const ok=!v6||agentHasV6(a);
    if(ok) usable++;
    const why=ok?'':'不支持 IPv6：该节点未检测到 IPv6 地址';
    return `<label class="${ok?'':'ag-ch-disabled'}" data-group="${esc(a.group||'')}"${ok?'':` data-tip="${esc(why)}"`}><input type="checkbox" value="${valueFn(a)}" onchange="${onChange}"${ok?'':' disabled'}>${esc(a.name)}${a.online?'':' (离线)'}</label>`;
  }).join('')||`<span class="muted">${emptyText}</span>`;
  return usable;
}
// 节点勾选区按标签筛选：只切换显示/隐藏，不改动已勾选状态（隐藏的已选节点仍计入任务）。
function fillAgentGroupFilters(){
  const groups=[...new Set(((G.overview&&G.overview.agents)||[]).map(a=>(a.group||'').trim()).filter(Boolean))].sort(cmpName);
  ['tfSourcesFilter','tfTargetsFilter'].forEach(id=>{
    const sel=$(id); if(!sel) return;
    const cur=sel.value;
    sel.innerHTML='<option value="">全部标签</option>'+groups.map(g=>`<option value="${esc(g)}">${esc(g)}</option>`).join('');
    sel.value=groups.includes(cur)?cur:'';
  });
}
function filterTaskAgents(containerId, filterId){
  const box=$(containerId), sel=$(filterId); if(!box||!sel) return;
  const g=sel.value;
  box.querySelectorAll('label[data-group]').forEach(l=>{
    l.style.display=(!g||l.getAttribute('data-group')===g)?'':'none';
  });
}
// 标签输入候选：自定义紧凑下拉（替代原生 datalist，字号/行高完全可控）。
// 输入框仍可自由输入新标签名；下拉仅提供已有标签快捷选择。
let _tagSuggestions=[];
function buildTagSuggestions(){
  const set=new Set();
  (((G.overview&&G.overview.agents)||[]).concat(G.tasks||[],((G.overview&&G.overview.tasks)||[]))).forEach(x=>{if(x&&x.group) set.add(x.group);});
  _tagSuggestions=[...set].sort(cmpName);
  const el=$('tfGroupList'); if(el){ el.innerHTML=''; const inp=$('tfGroup'); if(inp&&inp.parentElement) inp.parentElement.style.position='relative'; }
}
function tgRender(){
  const el=$('tfGroupList'), inp=$('tfGroup'); if(!el||!inp) return;
  const q=(inp.value||'').trim().toLowerCase();
  const list=_tagSuggestions.filter(g=>!q||g.toLowerCase().includes(q));
  if(!list.length){ el.classList.remove('show'); el.innerHTML=''; return; }
  el.innerHTML=list.map((g,i)=>`<button type="button" data-i="${i}" onmousedown="event.preventDefault()" onclick="tgPick(this.dataset.i)">${esc(g)}</button>`).join('');
  el._list=list;
  // 紧贴输入框下方（label 高度 + 输入框高度）
  if(inp) el.style.top=(inp.offsetTop+inp.offsetHeight+3)+'px';
  el.classList.add('show');
}
function tgOpen(){ tgRender(); }
function tgFilter(){ tgRender(); }
function tgBlur(){ setTimeout(()=>{const el=$('tfGroupList'); if(el) el.classList.remove('show');},150); }
function tgPick(idx){
  const el=$('tfGroupList'); const g=el&&el._list?el._list[+idx]:null;
  if(g==null) return;
  const inp=$('tfGroup'); if(inp) inp.value=g;
  if(el) el.classList.remove('show');
  if(typeof updateTaskPreview==='function') updateTaskPreview();
}
function taskUseV6(){
  // 地址族完全由类型决定：(IPv6) 类型走 v6，其余类型自动（优先 IPv4）
  return ($('tfType')?.value||'').endsWith('6');
}
function checkedValues(cid){
  const box=$(cid);
  return box?[...box.querySelectorAll('input:checked:not(:disabled)')].map(x=>x.value):[];
}
function restoreChecks(cid, vals){
  const box=$(cid); if(!box) return;
  vals.forEach(v=>{const c=box.querySelector(`input[value="${v}"]`); if(c&&!c.disabled)c.checked=true;});
}
// 全部告警渠道定义。enabled=设置里是否启用，configured=是否填了地址/账号。
// 供任务级、互拨、节点离线、批量设置等渠道多选统一使用；顺序与服务端 common.AlertChannelIDs 一致。
const ALERT_CH_DEFS=[
  ['wecom','企业微信',s=>!!s.alert_wecom,s=>!!(s.webhook_url||'').trim()],
  ['dingtalk','钉钉',s=>!!s.alert_dingtalk,s=>!!(s.dingtalk_url||'').trim()],
  ['feishu','飞书',s=>!!s.alert_feishu,s=>!!(s.feishu_url||'').trim()],
  ['custom','自定义',s=>!!s.alert_custom,s=>!!(s.custom_url||'').trim()],
  ['email','邮件',s=>!!s.alert_email,s=>!!(s.smtp_host||'').trim()&&!!(s.email_to||'').trim()],
];
function alertChannelState(s,d){
  if(!d[2](s)) return {usable:false,reason:'未启用：请先在「监控设置」中启用该渠道'};
  if(!d[3](s)) return {usable:false,reason:'未配置：请先到「监控设置」中填写该渠道的地址 / 账号'};
  return {usable:true,reason:''};
}
function configuredAlertChannels(){
  const s=G.settings||{};
  return ALERT_CH_DEFS.filter(d=>alertChannelState(s,d).usable).map(d=>({id:d[0],name:d[1]}));
}
// 渲染全部渠道：未启用 / 未配置的置灰禁选，悬浮浮窗提示原因。
function renderChannelChecks(containerId, selected){
  const box=$(containerId); if(!box) return;
  const s=G.settings||{};
  const sel=new Set(selected||[]);
  box.innerHTML=ALERT_CH_DEFS.map(d=>{
    const st=alertChannelState(s,d);
    return `<label class="ch-opt${st.usable?'':' ch-disabled'}"${st.usable?'':` data-tip="${esc(st.reason)}"`}><input type="checkbox" value="${d[0]}"${sel.has(d[0])&&st.usable?' checked':''}${st.usable?'':' disabled'}>${esc(d[1])}</label>`;
  }).join('');
}
// 节点离线告警渠道：从节点状态页工具栏独立配置，不改动其它监控设置
function openOfflineCh(){
  const box=$('offChannels'); if(!box) return;
  renderChannelChecks('offChannels',(G.settings&&G.settings.offline_alert_channels)||[]);
  show('offlineChMask');
}
async function saveOfflineCh(){
  const chans=checkedValues('offChannels');
  try{
    await api('/api/v1/settings/offline-channels',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({channels:chans})});
    hide('offlineChMask');
    if(G.settings) G.settings.offline_alert_channels=chans;
    toast('节点离线告警渠道已保存');
  }catch(e){ toast('保存失败：'+e.message); }
}
// 执行节点 / 拨测目标列表：全部列出，IPv6 模式下不支持的节点置灰禁选（原因走悬浮 tips）
function renderTaskAgentChecks(clear){
  const srcChecked=clear?[]:checkedValues('tfSources');
  const tgtChecked=clear?[]:checkedValues('tfTargets');
  const all=(G.overview&&G.overview.agents)||[];
  const v6=taskUseV6();
  renderAgentChecks('tfSources',all,v6,a=>a.id,'updateTaskPreview()','暂无可用节点');
  renderAgentChecks('tfTargets',all,v6,a=>'node:'+a.id,'updateTaskPreview()','暂无可用节点');
  restoreChecks('tfSources',srcChecked);
  restoreChecks('tfTargets',tgtChecked);
  fillAgentGroupFilters();
  filterTaskAgents('tfSources','tfSourcesFilter');
  filterTaskAgents('tfTargets','tfTargetsFilter');
}
/* 自定义目标：仅一个「目标地址 + 别名」。别名默认与地址一致，除非用户手动改过；
   别名仅用于大屏飞线终点节点名称，留空时保存回退为地址。 */
function customTargetRowHtml(host,alias){
  const h=host||'';
  const a=(alias===undefined||alias===null||alias==='')?h:alias; // 默认别名同地址
  const custom=(a&&a!==h)?'1':'0'; // 用户是否已自定义别名
  return '<div class="tgt-row" style="display:flex;gap:6px;align-items:center">'
    +'<input class="tgt-host" placeholder="IP / 域名" value="'+esc(h)+'" style="flex:1;min-width:0" oninput="syncCustomAlias(this);updateTaskPreview()">'
    +'<input class="tgt-alias" placeholder="别名（默认同地址）" maxlength="32" value="'+esc(a)+'" data-custom="'+custom+'" style="width:150px" oninput="this.dataset.custom=this.value?\'1\':\'0\'">'
    +'</div>';
}
// 别名未被用户手动改过时，跟随地址自动变化；清空别名后恢复自动跟随。
function syncCustomAlias(input){
  const row=input.closest('.tgt-row'); if(!row) return;
  const alias=row.querySelector('.tgt-alias'); if(!alias) return;
  if(alias.dataset.custom==='1') return;
  alias.value=(input.value||'').trim();
}
function renderCustomTargets(rows){
  const box=$('tfCustomTargets'); if(!box) return;
  const r=(rows&&rows[0])||{host:'',alias:''};
  box.innerHTML=customTargetRowHtml(r.host,r.alias);
}
// 单目标模式：兼容旧页面调用，不再新增/删除目标行。
function addCustomTarget(){ const el=document.querySelector('#tfCustomTargets .tgt-host'); if(el) el.focus(); }
function delCustomTarget(btn){ /* 单目标模式：无删除操作 */ }
// 读取自定义目标；includeEmpty=true 时保留空行用于回显，否则只返回已填目标。
function collectCustomTargets(includeEmpty){
  const box=$('tfCustomTargets'); if(!box) return [];
  const row=box.querySelector('.tgt-row'); if(!row) return [];
  const host=(row.querySelector('.tgt-host')?.value||'').trim();
  let alias=(row.querySelector('.tgt-alias')?.value||'').trim();
  if(!alias) alias=host; // 默认别名和地址一致
  return (includeEmpty||host)?[{host,alias}]:[];
}
function openTaskModal(id, preset){
  editingTask = id||null;
  const ov = G.overview||{agents:[],tasks:[]};
  $('taskModalTitle').textContent = preset?'新建拨测任务':(id?'编辑拨测任务':'新建拨测任务');
  const t = preset || (id?(G.tasks.find(x=>x.id===id)||((G.overview&&G.overview.tasks)||[]).find(x=>x.id===id)):null);
  const rawType=t?.type||'ping';
  $('tfName').value=t?.name||'';
  $('tfGroup').value=t?.group||'';
  // 标签候选取自当前节点与任务已有的标签，输入新名称即可创建新标签
  buildTagSuggestions();
  // 已保存任务回显：ipv6 任务显示对应 (IPv6) 选项，其余显示 (IPv4) 选项
  $('tfType').value=(t?.ip_version==='ipv6')?(rawType+'6'):rawType;
  // 自定义目标列表回显：编辑单任务时把它的目标+别名作为一行；node:互拨目标不填入这里（由勾选区回显）。
  renderCustomTargets(t&&t.target&&!t.target.startsWith('node:')?[{host:t.target,alias:t.target_alias||''}]:[]);
  $('tfPort').value=t?.port||''; $('tfPath').value=t?.path||'';
  const D = G.defaults||{latency:3000,ssl:30,fail:3,ok:2,loss:100,interval:60};
  $('tfKeyword').value=t?.expect_keyword||''; $('tfDNS').value=t?.dns_server||'';
  $('tfSSL').value=t?(t.ssl_warn_days||D.ssl||''):(D.ssl||'');
  $('tfLatency').value=t?(t.latency_ms||D.latency||''):(D.latency||'');
  $('tfLoss').value=t?((t.loss_threshold===0?0:(t.loss_threshold||D.loss||''))):(D.loss||'');
  $('tfInterval').value=t?.interval_sec||D.interval||60;
  $('tfFail').value=t?.fail_threshold||D.fail||3;
  $('tfOk').value=t?.success_threshold||D.ok||2;
  tfTypeChanged(true); // 先按当前类型渲染 / 筛选节点，并清空上次弹窗的勾选
  if(t){
    (t.sources||[]).forEach(s=>{const c=document.querySelector(`#tfSources input[value="${s}"]`); if(c&&!c.disabled)c.checked=true;});
    // 编辑时：单个目标可能是节点互拨；多个目标已拆成多个任务，这里只回显当前任务的那一个
    if(t.target&&t.target.startsWith('node:')){
      const c=document.querySelector(`#tfTargets input[value="${t.target}"]`); if(c&&!c.disabled)c.checked=true;
    }
  }
  renderChannelChecks('tfChannels', t?.alert_channels||[]);
  updateTaskPreview();
  show('taskMask');
  setTimeout(()=>{ const el=$('tfName'); if(el){ el.focus(); if(id) el.select(); } },0);
}
function closeTaskModal(){hide('taskMask')}
function tfTypeChanged(clear){
  const t = $('tfType').value;
  // 地址族完全由类型决定：xxx6 固定走 AAAA / -6 / tcp6 / ip6 解析并联动筛选节点；
  // 其余类型自动解析（双栈优先 IPv4），不再有独立的 IP 版本选择
  const fam6=t.endsWith('6');
  const bt=fam6?t.slice(0,-1):t;
  const show = {
    tfPort:    ['tcp','http'],
    tfPath:    ['http'],
    tfKeyword: ['http'],
    tfDNS:     ['dns'],
    tfSSL:     ['http'],
    tfLoss:    ['ping']
  };
  for(const [id,types] of Object.entries(show)){
    const el=$(id); if(!el) continue;
    const box=el.closest('.field');
    const ok=types.includes(bt);
    if(box) box.style.display=ok?'':'none';
    el.disabled=!ok;
  }
  // DNS 示例地址跟随地址族：IPv6 任务提示 IPv6 DNS，避免照抄 IPv4 示例导致解析失败
  const dnsEl=$('tfDNS');
  if(dnsEl){
    dnsEl.placeholder = fam6?'如 2400:3200::1，留空用系统 DNS':'如 223.5.5.5，留空用系统 DNS';
    const hint=$('tfDNSHint');
    if(hint) hint.textContent = fam6?'仅域名目标生效；DNS 解析 (IPv6) 请填写 IPv6 DNS 服务器':'仅域名目标生效，可指定本地 / 公共 DNS';
  }
  renderTaskAgentChecks(!!clear);
}
// 复选框组全选 / 全不选（执行节点、拨测目标共用）
function toggleChecks(containerId, checked){
  const box=$(containerId); if(!box) return;
  // 仅作用于当前「可见」的勾选项：按标签筛选后，全选/全不选只影响筛选出的节点，隐藏节点保持原状。
  box.querySelectorAll('input[type=checkbox]:not(:disabled)').forEach(c=>{
    const lab=c.closest('label');
    if(lab && lab.style.display==='none') return;
    c.checked=checked;
  });
  if(containerId==='mfSources') updateMeshPreview(); // 互拨弹窗：同步刷新任务数预览
  if(containerId==='tfSources'||containerId==='tfTargets') updateTaskPreview(); // 任务弹窗：同步刷新提示
}
// 新建/编辑任务弹窗底部提示：按当前选择实时计算将生成的任务数
function updateTaskPreview(){
  const el=$('taskResult'); if(!el) return;
  const srcs=[...document.querySelectorAll('#tfSources input:checked')];
  const targets=[...document.querySelectorAll('#tfTargets input:checked')].map(x=>x.value);
  const custom=collectCustomTargets();
  const hosts=custom.map(r=>r.host);
  // 与 saveTask 一致：填了自定义目标就每个目标一条（忽略节点目标勾选）；否则每个节点目标一条互拨任务
  const allTargets=hosts.length ? hosts : [...new Set(targets)];
  const allAgents=(G.overview&&G.overview.agents)||[];
  const onlineN=allAgents.filter(a=>a.online).length;
  const srcIds=srcs.map(x=>x.value);
  // node:X 目标去掉自己作为执行节点；自定义地址目标保留全部执行节点
  let selfSkip=0, taskN=0;
  if(srcIds.length){
    for(const tg of allTargets){
      const eff = tg.startsWith('node:')
        ? srcIds.filter(s=>s!==tg.slice(5))
        : srcIds;
      if(eff.length) taskN++; else selfSkip++;
    }
  }else{
    taskN=allTargets.length; // 未选执行节点时如实显示目标数，尾部另提示请选执行节点
  }
  // 参与节点数按实际勾选的执行节点计算；未选时如实显示 0，不再把"全部节点总数"当作参与数
  const head=srcIds.length
    ? `当前参与节点 ${srcIds.length} 个（已选）`
    : `当前参与节点 0 个（未选；共 ${allAgents.length} 个节点，其中在线 ${onlineN} 个）`;
  let tail;
  if(!allTargets.length){
    tail='请勾选拨测目标或填写自定义目标地址。';
  }else if(!taskN){
    tail='所选目标均为自己测自己，已全部剔除；请改选其他目标或增加执行节点。';
  }else{
    tail = hosts.length
      ? `将创建 ${taskN} 条任务（自定义目标 ${hosts[0]}，别名 ${custom[0].alias===hosts[0]?'默认同地址':custom[0].alias} 仅大屏显示，在所有执行节点上运行）。`
      : `将自动创建 ${taskN} 条互拨任务（每个目标一条，目标节点自身不作为执行节点）。`;
    if(selfSkip) tail+=` 本次剔除 ${selfSkip} 个自测目标。`;
  }
  el.textContent=head+'，'+tail+(srcIds.length?'':' 请至少选择一个执行节点。');
}
// 任务的 UI 类型：基础类型 + 地址族后缀（xxx6 = 仅 IPv6），类型下拉、筛选器共用
function taskUIType(t){
  const base=(t&&t.type)||'';
  return (base&&t.ip_version==='ipv6')?base+'6':base;
}
// 任务类型展示：徽标统一带地址族后缀（自动模式优先 IPv4，归入 v4）
function taskTypeText(t){
  const up=((t&&t.type)||'').toUpperCase();
  if(!t||!t.type) return up;
  return up+(t.ip_version==='ipv6'?'-v6':'-v4');
}
function taskTypeTitle(t){
  if(!t||!t.type) return '';
  return t.ip_version==='ipv6'
    ? `${taskTypeText(t)} · 仅 IPv6`
    : `${taskTypeText(t)} · IPv4 / 自动（双栈优先 IPv4）`;
}
function taskTypeFull(t){
  const up=((t&&t.type)||'').toUpperCase();
  if(!t||!t.type) return up;
  return up+(t.ip_version==='ipv6'?' IPv6':' IPv4');
}
function targetLabel(v){
  if(typeof v!=='string') return v;
  if(v.startsWith('node:')){
    const a=(G.overview&&G.overview.agents||[]).find(x=>x.id===v.slice(5));
    return '节点互拨：'+(a?a.name:v.slice(5));
  }
  return v;
}

async function saveTask(){
  const sources = [...document.querySelectorAll('#tfSources input:checked')].map(x=>x.value);
  if(!sources.length) return toast('请至少选择一个执行节点');
  const nodeTargets = [...document.querySelectorAll('#tfTargets input:checked')].map(x=>x.value);
  const custom = collectCustomTargets(); // [{host,alias}]
  // 填了自定义目标时，每个目标一条任务（各带自己的别名），忽略节点目标勾选；
  // 只有未填自定义目标时，才按勾选的节点目标逐条生成互拨任务。
  // 这样快捷拨测预填 www.baidu.com 后，即使误勾了节点目标也不会凭空多出互拨任务。
  const targets = custom.length
    ? custom.map(r=>({ value:r.host, alias:r.alias }))
    : [...new Set(nodeTargets)].map(v=>({ value:v, alias:'' }));
  if(!targets.length) return toast('请至少选择一个拨测目标，或填写自定义目标地址');
  const uiType=$('tfType').value;
  const fam6=uiType.endsWith('6');
  const baseType=fam6?uiType.slice(0,-1):uiType;
  const base = {
    // 地址族由类型决定：落库为基础类型 + ip_version（ipv6 / 空=自动，自动模式双栈优先 IPv4）
    id: editingTask||'', name: $('tfName').value.trim(), type: baseType,
    group: ($('tfGroup')?.value||'').trim(),
    ip_version: fam6?'ipv6':'',
    sources,
    port: parseInt($('tfPort').value)||0, path: $('tfPath').value.trim(),
    expect_keyword: $('tfKeyword').value.trim(),
    dns_server: $('tfDNS').value.trim(),
    ssl_warn_days: parseInt($('tfSSL').value)||0,
    latency_ms: parseInt($('tfLatency').value)||0,
    loss_threshold: $('tfLoss').value===''?0:parseInt($('tfLoss').value)||0,
    interval_sec: parseInt($('tfInterval').value)||0,
    fail_threshold: parseInt($('tfFail').value)||3,
    success_threshold: parseInt($('tfOk').value)||2,
    alert_channels: checkedValues('tfChannels'),
  };
  // 每个目标一条任务：自定义目标各自带别名（仅大屏显示），互拨目标节点自身从执行节点里剔除。
  const bodies = [];
  const skippedSelf = [];
  for(const tg of targets){
    const value = tg.value;
    const effSources = value.startsWith('node:')
      ? sources.filter(s=>s!==value.slice(5))
      : sources;
    if(!effSources.length){ skippedSelf.push(targetLabel(value)); continue; }
    const i = bodies.length;
    bodies.push(Object.assign({}, base, {
      sources: effSources,
      id: (i===0?base.id:''),
      target: value,
      target_alias: tg.alias||'',
      name: (i===0?base.name:((base.name||'拨测')+' → '+targetLabel(value)))||('拨测 → '+targetLabel(value))
    }));
  }
  if(!bodies.length){
    return toast('剔除"自己测自己"后没有可保存的任务，请调整执行节点或目标');
  }
  try{
    for(const body of bodies){
      await api('/api/v1/tasks',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)});
    }
    let msg = bodies.length>1?`已保存 ${bodies.length} 个任务（每个目标一个）`:'任务已保存';
    if(skippedSelf.length) msg += `；已跳过 ${skippedSelf.length} 个自测任务（${skippedSelf.join('、')}）`;
    toast(msg);
    closeTaskModal(); loadTasks(); refresh();
  }catch(e){toast('保存失败：'+e.message)}
}
async function toggleTaskEnabled(id,enable){
  try{
    await api('/api/v1/tasks/batch',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({action:enable?'enable':'disable',ids:[id]})});
    toast(enable?'任务已启用':'任务已暂停'); loadTasks(); refresh();
  }catch(e){toast('失败：'+e.message)}
}
async function delTask(id){
  if(!confirm('确定删除该任务？')) return;
  await api('/api/v1/tasks?id='+id,{method:'DELETE'});
  toast('已删除'); loadTasks(); refresh();
}

async function applyDefaultsToTasks(){
  if(!confirm('将默认拨测间隔与延迟阈值应用到所有任务？任务的单独设置会被覆盖。')) return;
  try{
    const r = await api('/api/v1/tasks/apply-defaults',{method:'POST'});
    toast(`已应用到 ${r.count||0} 个任务`); refresh(); loadTasks();
  }catch(e){toast('操作失败：'+e.message)}
}
async function saveSettings(){
  let rd = parseInt($('setRetention').value,10);
  if(isNaN(rd)||rd<1||rd>180){ toast('保留时长须为 1-180 天'); return; }
  try{
    await api('/api/v1/settings',{method:'PUT',headers:{'Content-Type':'application/json'},
      body:JSON.stringify({token:$('setToken').value.trim(),webhook_url:$('setWebhook').value.trim(),system_name:$('setSystem').value.trim(),
        reverse_public:$('setRevPub').checked,retention_days:rd,
        loss_threshold:parseInt($('setLoss').value)||0,
        ping_count:parseInt($('setPingCount').value)||10,
        default_interval:parseInt($('setInterval').value)||300,
        default_latency:parseInt($('setLatency').value)||0,
        default_ssl_days:parseInt($('setSSL').value)||0,
        default_fail:parseInt($('setFail').value)||3,
        default_ok:parseInt($('setOk').value)||2,
        alert_wecom:$('setChWecom').checked,alert_dingtalk:$('setChDing').checked,alert_feishu:$('setChFeishu').checked,alert_email:$('setChEmail').checked,alert_custom:$('setChCustom').checked,
        wecom_secret:($('setWecomSecret')?$('setWecomSecret').value:''),
        dingtalk_url:$('setDingURL').value.trim(),dingtalk_secret:$('setDingSecret').value,feishu_url:$('setFeishuURL').value.trim(),feishu_secret:($('setFeishuSecret')?$('setFeishuSecret').value:''),custom_url:$('setCustomURL').value.trim(),
        smtp_host:$('setSMTPHost').value.trim(),smtp_port:parseInt($('setSMTPPort').value)||0,smtp_user:$('setSMTPUser').value.trim(),
        smtp_pass:$('setSMTPPass').value,email_from:$('setEmailFrom').value.trim(),email_to:$('setEmailTo').value.trim(),
        email_tls:($('setTLSImplicit').checked?'implicit':($('setTLSStarttls').checked?'starttls':'')),email_skip_verify:$('setSkipVerify').checked,
        alert_tpl_issue:$('setTplIssue').value.trim(),alert_tpl_recover:$('setTplRecover').value.trim(),alert_subject_tpl:$('setSubjectTpl').value.trim(),alert_recover_subject_tpl:($('setRecoverSubjectTpl')?$('setRecoverSubjectTpl').value.trim():''),agent_time_sync_enabled:$('tsAgentEnabled')?$('tsAgentEnabled').checked:false})});
    toast('设置已保存');
    remaskToken();
    refresh();
  }catch(e){toast('保存失败：'+e.message)}
}
async function testAlert(){
  try{
    const r = await api('/api/v1/settings/test',{method:'POST'});
    toast('测试结果：'+(r.results||[]).join(' '));
  }catch(e){toast('发送失败：'+e.message)}
}
/* ---------- 告警通知模板：预览 / 恢复默认 ---------- */
function tplRender(tpl, vars){
  tpl = (tpl||'').replace(/\r\n/g,'\n');
  for(const k in vars){ tpl = tpl.split('{'+k+'}').join(vars[k]==null?'':vars[k]); }
  while(tpl.indexOf('\n\n\n')>=0) tpl = tpl.replace(/\n\n\n/g,'\n\n'); // 折叠多余空行
  return tpl.replace(/[ \t]+$/gm,'').replace(/\s+$/,'');
}
/* 与主控发送前同一套规则：图形/装饰符号去掉、时间行挪到正文最后一行、{详情} 为空时不留空行 */
function tplTimeToEnd(tpl){
  const re=/^[ \t]*时间[ \t]*[：:][ \t]*\{时间\}[ \t]*$/m;
  if(!re.test(tpl)) return tpl;
  const rest=tpl.replace(/^[ \t]*时间[ \t]*[：:][ \t]*\{时间\}[ \t]*\r?\n?/gm,'').replace(/[ \t\r\n]+$/,'');
  return rest? rest+'\n时间：{时间}' : '时间：{时间}';
}
function tidyTplText(tpl){
  return String(tpl).replace(/\n[ \t]*\n+(?=[ \t]*时间[ \t]*[：:])/g,'\n');
}
function stripAlertSymbols(text){
  let out='', skip=false;
  for(const ch of String(text)){
    const cp=ch.codePointAt(0);
    if(cp>127 && (/[\uFE0E\uFE0F\u200D\u20E3]/.test(ch) || /\p{S}/u.test(ch))){ skip=true; continue; }
    if(skip && (ch===' '||ch==='\t'||ch==='\u3000')){ skip=false; continue; }
    skip=false; out+=ch;
  }
  return out;
}
function tplPreview(){
  const sys = ($('setSystem').value.trim())||'X-Watch';
  const d = new Date();
  const p = n=>String(n).padStart(2,'0');
  const stamp = d.getFullYear()+'-'+p(d.getMonth()+1)+'-'+p(d.getDate())+' '+p(d.getHours())+':'+p(d.getMinutes())+':'+p(d.getSeconds());
  const msg = '拨测异常：北京上海线路质量\n节点 node-bj-01 目标 example.com（http）连续 3 次失败\n丢包 100% / 时延 0ms / 连接超时';
  const detail = '正在采集双向 MTR 路径数据，采集完成后将补充推送。事件ID: inc1a2b3c';
  const issueVars = {系统名称:sys,时间:stamp,类型:'故障',任务:'北京→上海线路质量',节点:'node-bj-01',消息:msg,详情:detail};
  const recoverVars = {系统名称:sys,时间:stamp,类型:'恢复',任务:'北京上海线路质量',节点:'node-bj-01',消息:'拨测恢复：北京上海线路质量\n节点 node-bj-01 目标 example.com（http）已恢复正常\n时延 12ms',详情:''};
  const defIssue = '{系统名称} 告警\n时间：{时间}\n{消息}\n{详情}';
  const defRecover = '{系统名称} 恢复\n时间：{时间}\n{消息}\n{详情}';
  const defSubj = '{系统名称} 告警 [{时间}]';
  const defRecoverSubj = '{系统名称} 恢复 [{时间}]';
  $('tplPreviewText').textContent = tidyTplText(stripAlertSymbols(tplRender(tplTimeToEnd($('setTplIssue').value.trim()||defIssue), issueVars)));
  $('tplPreviewText2').textContent = tidyTplText(stripAlertSymbols(tplRender(tplTimeToEnd($('setTplRecover').value.trim()||defRecover), recoverVars)));
  $('tplPreviewSubj').textContent = tplRender($('setSubjectTpl').value.trim()||defSubj, issueVars).replace(/\n/g,' ').replace(/\r/g,' ');
  if($('tplPreviewRecoverSubj')) $('tplPreviewRecoverSubj').textContent = tplRender(($('setRecoverSubjectTpl')?$('setRecoverSubjectTpl').value.trim():'')||defRecoverSubj, recoverVars).replace(/\n/g,' ').replace(/\r/g,' ');
  show('tplPreviewMask');
}
function tplReset(){
  $('setTplIssue').value=''; $('setTplRecover').value=''; $('setSubjectTpl').value='';
  if($('setRecoverSubjectTpl')) $('setRecoverSubjectTpl').value='';
  toast('已清空为内置默认格式（保存后生效）');
}
/* 邮件 TLS 模式：隐式TLS 与 STARTTLS 互斥（单选语义），跳过证书校验独立 */
function setTLSMode(which){
  const im=$('setTLSImplicit'), st=$('setTLSStarttls');
  if(!im||!st) return;
  if(which==='implicit'){ im.checked=true; st.checked=false; }
  else { st.checked=true; im.checked=false; }
}

/* ---------- 版本更新检测 ---------- */
function updTimeText(d){
  if(!d) return '';
  const p=n=>String(n).padStart(2,'0');
  return d.getFullYear()+'-'+p(d.getMonth()+1)+'-'+p(d.getDate())+' '+p(d.getHours())+':'+p(d.getMinutes())+':'+p(d.getSeconds());
}
// 更新说明按行拆成条目；写成「1. xxx 2. xxx」这种单行形式也能拆成编号项
function updItems(notes){
  const raw=String(notes||'').replace(/\r/g,'').trim();
  if(!raw) return [];
  let parts=raw.split(/\n+/).map(s=>s.trim()).filter(Boolean);
  if(parts.length===1) parts=raw.split(/(?=\d+[.、]\s*)/);
  return parts.map(s=>s.replace(/^\d+[.、]\s*/,'').replace(/^[-*·]\s*/,'').trim()).filter(Boolean);
}
function renderUpdate(u){
  if(!u) return;
  const el=$('updInfo'), inl=$('updInline'); if(!el) return;
  const cur=String(u.current||window.XW_VERSION||'');
  if($('updCur')) $('updCur').textContent='当前版本 v'+cur;
  const d=u.checked_at?new Date(u.checked_at):null;
  if($('updTime')) $('updTime').textContent=d?('检查于 '+updTimeText(d)):'尚未检查';
  let h='', s='';
  if(!u.ok){
    // 检查失败（清单暂不可用 / 网络异常）不作为错误暴露：一律按「已是最新版本」友好提示，
    // 详细原因只留在主控日志里，避免把地址与 HTTP 状态码展示给用户。
    s='<span class="upd-state">✓ 当前已是最新版本，无需更新</span>';
  }else if(u.has_update){
    const items=updItems(u.notes);
    s='<span class="upd-state has">发现新版本 '+(u.latest?'v'+esc(u.latest):'')+'，建议尽快更新</span>';
    h='<div class="upd-welcome">欢迎使用全新版本。😊</div>'+
      '<ol class="upd-list">'+(items.length?items:['本次版本包含功能优化与问题修复。']).map(s=>'<li>'+esc(s)+'</li>').join('')+'</ol>'+
      '<div class="upd-note">全新版本重构发布，使用中如有 bug，请联系我们。'+(u.date?'（发布日期：'+esc(u.date)+'）':'')+'</div>'+
      (u.url?'<a class="btn primary sm upd-dl" href="'+esc(u.url)+'" target="_blank" rel="noopener">下载更新</a>'
        :'<button class="btn primary sm upd-dl disabled" disabled>下载更新</button>');
  }else{
    s='<span class="upd-state">✓ 当前已是最新版本，无需更新</span>';
  }
  if(inl) inl.innerHTML=s;
  el.innerHTML=h;
  el.style.display=h?'':'none';
}
async function loadUpdate(){
  try{ renderUpdate(await api('/api/v1/update')); }catch(e){ /* 静默 */ }
}
async function checkUpdate(){
  try{ renderUpdate(await api('/api/v1/update',{method:'POST',timeout:60000})); }
  catch(e){ toast('已是最新版本，无需更新'); }
}
async function changePassword(){
  const oldPw=$('pwOld').value, np=$('pwNew').value, np2=$('pwNew2').value;
  if(!oldPw){ toast('请输入原密码'); $('pwOld').focus(); return; }
  if(np.length<6){ toast('新密码至少 6 位'); $('pwNew').focus(); return; }
  if(np!==np2){ toast('两次输入的新密码不一致'); $('pwNew2').focus(); return; }
  if(np===oldPw){ toast('新密码不能与原密码相同'); return; }
  try{
    await api('/api/v1/admin/password',{method:'POST',headers:{'Content-Type':'application/json'},
      body:JSON.stringify({old:oldPw,new:np,confirm:np2})});
    toast('密码已修改，下次登录请使用新密码');
    $('pwOld').value=''; $('pwNew').value=''; $('pwNew2').value='';
  }catch(e){ toast('修改失败：'+e.message); }
}

/* 导航已拆成独立 HTML 页面：链接是普通 <a href>，由浏览器直接跳转。
   本页 JS 即使卡死，其它页面仍是独立文档，可通过地址栏 / 新标签页 / 收藏直接打开。 */

/* 心跳条悬停：在 tbody 上做事件委托，替代每格 3 个内联事件处理器 */
(function(){
  const tb=$('taskRows'); if(!tb) return;
  // 灰色格子（无数据）悬停：提示「节点无数据」并带上节点名，方便定位是哪个节点没数据。
  const agentLabel=id=>{
    for(const t of ((G.overview||{}).tasks||[])){
      const p=(t.probes||[]).find(x=>x.agent_id===id);
      if(p) return p.agent||id;
    }
    return id;
  };
  // 时间格的具体时间：格式 MM-DD HH:mm:ss
  const fmtCell=ts=>{const d=new Date(ts),p=n=>String(n).padStart(2,'0');
    return `${p(d.getMonth()+1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`};
  tb.addEventListener('mouseover',e=>{
    const c=e.target.closest&&e.target.closest('.hb i'); if(!c) return;
    const hb=c.closest('.hb'); if(!hb) return;
    const who=esc(agentLabel(hb.dataset.agent)||'');
    if(c.dataset.nodta){
      // 灰色格子：该时间格内节点没有上报采样数据，附上该格的具体时间段
      const t0=+c.dataset.ts||0, iv=+hb.dataset.iv||0;
      const rng=t0?`${fmtCell(t0)} ~ ${fmtCell(t0+iv)}`:'';
      const rows=[['sec',who]]; if(rng) rows.push(['时间',rng]);
      rows.push(['状态','该时间格内此节点没有上报采样数据']);
      showTip(e,'节点无数据',rows);
      return;
    }
    if(!c.dataset.ts) return;
    // 彩色格子：正常展示探测详情；找不到数据点时兜底提示（红=探测失败）
    if(!ptTip(e,hb.dataset.task,hb.dataset.agent,+c.dataset.ts)){
      showTip(e,'探测失败',[['sec',who],['时间',fmtCell(+c.dataset.ts)],['状态','该时间格内探测失败，详情数据已过期不可查']]);
    }
  });
  tb.addEventListener('mousemove',e=>{ if($('gtip').style.display==='block') moveTip(e); });
  tb.addEventListener('mouseout',e=>{
    const c=e.target.closest&&e.target.closest('.hb i'); if(c) hideTip();
  });
})();

/* ---------- ip2region 本地归属地库（设置页 · IPv4 / IPv6 双库） ---------- */
function resetGeoFrontCache(){
  try{ G.geo={}; localStorage.removeItem('geo3'); }catch(_){ }
}
function geoLibPath(family){ const e=$('geoLibPath'+family.toUpperCase()); return e?e.value.trim():''; }
function geoLibRemember(){
  try{ localStorage.setItem('xs_geo_paths',JSON.stringify({v4:uiPath(geoLibPath('v4')),v6:uiPath(geoLibPath('v6'))})); }catch(_){ }
}
function geoLibRestore(){
  try{
    const o=JSON.parse(localStorage.getItem('xs_geo_paths')||'{}');
    if(!geoLibPath('v4')&&o.v4) $('geoLibPathV4').value=uiPath(o.v4);
    if(!geoLibPath('v6')&&o.v6) $('geoLibPathV6').value=uiPath(o.v6);
  }catch(_){ }
}
function geoLibBadge(family,text,cls){
  const el=$('geoLibBadge'+family.toUpperCase()); if(!el) return;
  el.textContent=text||''; el.className='geo-badge '+(cls||'wait');
}
function geoSizeText(n){
  n=Number(n)||0;
  if(n>=1048576) return (n/1048576).toFixed(1)+' MB';
  if(n>=1024) return (n/1024).toFixed(1)+' KB';
  return n+' B';
}
// 路径标签后的状态徽章：文件已入内存→绿色「已加载 · X MB」；文件存在但未加载→「待启用 · X MB」；缺失→「缺失」
function geoLibState(family,exists,size,loaded){
  if(!exists){ geoLibBadge(family,'缺失','miss'); return; }
  geoLibBadge(family,(loaded?'已加载':'待启用')+' · '+geoSizeText(size), loaded?'ok':'wait');
}
function geoPathInfo(p){ return api('/api/v1/geo/ip2region/check?path='+encodeURIComponent(p)); }
async function geoLibCheck(family,loaded){
  const p=geoLibPath(family);
  if(!p){ geoLibBadge(family,'未配置'); return null; }
  try{
    const r=await geoPathInfo(p);
    geoLibState(family, !!r.exists, r.size, loaded);
    return r;
  }catch(e){ geoLibBadge(family,'缺失','miss'); return null; }
}
let geoCheckTimer={}, geoApplyTimer={};
function geoLibPathChanged(family){
  clearTimeout(geoCheckTimer[family]);
  geoCheckTimer[family]=setTimeout(()=>geoLibCheck(family),350);
  // 输入停顿后自动应用（无需「应用路径」按钮）：仅在文件确实存在时下发，避免误加载
  clearTimeout(geoApplyTimer[family]);
  geoApplyTimer[family]=setTimeout(async()=>{
    const p=geoLibPath(family); if(!p) return;
    const info=await geoPathInfo(p).catch(()=>null);
    if(info&&info.exists) geoLibApplyPaths(true);
  },1100);
}
function renderGeoDownloadHint(s){
  // 下载提示文字已移除（用户要求）：不再渲染任何下载说明，保留函数以兼容调用点。
  const el=$('geoDownloadHint'); if(el) el.textContent='';
}
async function loadGeoLib(){
  if(!$('geoLibBadgeV4')) return;
  try{
    const s=await api('/api/v1/geo/ip2region');
    if(s.v4&&s.v4.path&&!geoLibPath('v4')) $('geoLibPathV4').value=uiPath(s.v4.path);
    if(s.v6&&s.v6.path&&!geoLibPath('v6')) $('geoLibPathV6').value=uiPath(s.v6.path);
    // 未指定路径时自动填入主控数据目录下的默认库地址（相对程序目录）
    const dft=s.defaults||{};
    for(const fam of ['v4','v6']){
      const inp=$('geoLibPath'+fam.toUpperCase());
      if(inp&&!inp.value.trim()&&dft[fam]&&dft[fam].path) inp.value=uiPath(dft[fam].path);
    }
    // 底部就绪状态行
    const rdy=$('geoReady');
    if(rdy){
      const v4=((s.v4||{}).size)?('v4 '+geoSizeText(s.v4.size)+(s.v4.segs?(' / '+Number(s.v4.segs).toLocaleString()+' 段'):'')):null;
      const v6=((s.v6||{}).size)?('v6 '+geoSizeText(s.v6.size)+(s.v6.segs?(' / '+Number(s.v6.segs).toLocaleString()+' 段'):'')):null;
      if(v4||v6){
        const missing=[!v4?'v4':null,!v6?'v6':null].filter(Boolean);
        rdy.textContent='库已就绪: '+(v4||'v4 未加载')+' · '+(v6||'v6 未加载');
        if(missing.length) rdy.textContent+='；缺少 '+missing.join('/')+' 库';
      }else{
        rdy.textContent='库未启用：未加载任何本地库，IP 归属地不显示（全离线，不访问线上）';
      }
    }
    renderGeoDownloadHint(s);
    await Promise.all([geoLibCheck('v4',!!((s.v4||{}).size)),geoLibCheck('v6',!!((s.v6||{}).size))]);
    await geoLibAutoLoad(s);
  }catch(e){
    geoLibBadge('v4','读取失败','miss'); geoLibBadge('v6','读取失败','miss');
  }
}
// 「文件已就绪但服务端未加载」（主控运行中才放入 data 目录的库文件）：逐族静默加载，即放即用免重启。
// 同一路径只自动尝试一次，避免加载失败时反复重试。
const geoAutoTried={};
async function geoLibAutoLoad(s){
  for(const f of ['v4','v6']){
    if((s[f]||{}).size){ delete geoAutoTried[f]; continue; }
    const p=geoLibPath(f); if(!p) continue;
    if(geoAutoTried[f]===p) continue;
    geoAutoTried[f]=p;
    const info=await geoPathInfo(p).catch(()=>null);
    if(info&&info.exists){
      try{
        await api('/api/v1/geo/ip2region',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({family:f,path:p})});
        await loadGeoLib(); // 加载成功后整体刷新状态
        return;
      }catch(_){ }
    }
  }
}
// 应用成功后，用服务端返回的相对路径覆盖输入框（包括用户手动粘贴的绝对路径），
// 保证界面只显示相对路径；后端仍按实际生效的绝对路径工作。
async function syncGeoPathInputs(){
  try{
    const st=await api('/api/v1/geo/ip2region');
    for(const f of ['v4','v6']){
      const inp=$('geoLibPath'+f.toUpperCase());
      if(inp&&st[f]&&st[f].path) inp.value=uiPath(st[f].path);
    }
    geoLibRemember();
  }catch(_){ }
}
async function geoLibApplyPaths(silent){
  const paths={v4:geoLibPath('v4'),v6:geoLibPath('v6')};
  if(!paths.v4&&!paths.v6){ if(!silent) toast('请至少填写一个库文件路径'); return false; }
  // 先校验文件存在性：只下发真实存在的库，缺文件的一族直接给行内提示，不再让接口报错
  const info={};
  await Promise.all(['v4','v6'].map(async f=>{
    info[f]=paths[f]?await geoPathInfo(paths[f]).catch(()=>null):null;
  }));
  const usable=['v4','v6'].filter(f=>paths[f]&&info[f]&&info[f].exists);
  for(const f of ['v4','v6']){
    if(usable.indexOf(f)<0){
      if(paths[f]) geoLibState(f,false,0);
      else geoLibBadge(f,'留空则不使用该族本地库');
    }
  }
  if(!usable.length){ if(!silent) toast('文件不存在，加载失败，请上传库文件或修改路径'); return false; }
  try{
    for(const f of usable){
      await api('/api/v1/geo/ip2region',{method:'POST',headers:{'Content-Type':'application/json'},
        body:JSON.stringify({family:f,path:paths[f]})});
    }
    geoLibRemember(); resetGeoFrontCache();
    if(!silent) toast('库路径已应用，请刷新其它页面');
    await loadGeoLib(); await syncGeoPathInputs(); return true;
  }catch(e){ if(!silent) toast('应用失败：'+e.message); await loadGeoLib(); return false; }
}
function geoLibPick(family){ const f=$('geoLibFile'+family.toUpperCase()); if(f) f.click(); }
async function geoLibUpload(family){
  const f=$('geoLibFile'+family.toUpperCase());
  if(!f||!f.files||!f.files[0]) return;
  const fd=new FormData(); fd.append('file',f.files[0]); fd.append('family',family);
  geoLibBadge(family,'正在上传并校验…');
  try{
    const j=await api('/api/v1/geo/ip2region/upload',{method:'POST',body:fd,timeout:0});
    f.value=''; resetGeoFrontCache();
    if(j&&j[family]&&j[family].path){ $('geoLibPath'+family.toUpperCase()).value=uiPath(j[family].path); geoLibRemember(); }
    toast('本地 IP 库已启用，请刷新其它页面');
  }catch(e){ toast('启用失败：'+e.message); }
  await loadGeoLib();
}
async function geoLibFetch(family){
  if(!confirm('在线下载官方 ip2region '+family.toUpperCase()+' 库？将从官方数据源下载并替换当前库文件（需主控可访问外网）。')) return;
  geoLibBadge(family,'正在下载…');
  try{
    await api('/api/v1/geo/ip2region/fetch',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({family}),timeout:0});
    resetGeoFrontCache(); toast('已在线下载并加载 '+family.toUpperCase()+' 库，请刷新其它页面');
  }catch(e){ toast('下载失败：'+e.message); }
  await loadGeoLib();
}
async function geoLibTest(){
  const ip=$('geoLibTestIP').value.trim();
  if(!ip){ toast('请输入 IP 或域名'); return; }
  const out=$('geoLibTestOut'); out.textContent='查询中…';
  try{
    const r=await api('/api/v1/geo/ip2region/test',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({ip})});
    out.textContent=(r.text&&r.text!=='未知')?`${r.text}（来源：${r.source}）`:'未查到归属地';
  }catch(e){ out.textContent='查询失败：'+e.message; }
}
/* ===== 系统日志页：筛选 / 分页 / 导出 / 清空 ===== */
const LOG = {page:1,size:20,level:'all',module:'all',range:'all',q:'',total:0,pages:1,auto:true,loading:false};
function logParams(withPage){
  const q = new URLSearchParams();
  q.set('level',LOG.level); q.set('module',LOG.module); q.set('range',LOG.range);
  q.set('q',LOG.q); q.set('size',LOG.size);
  if(withPage) q.set('page',LOG.page);
  return q.toString();
}
async function loadLogs(){
  if(!$('logRows')||LOG.loading) return;
  LOG.loading = true;
  try{
    const d = await api('/api/v1/logs?'+logParams(true));
    LOG.total = d.total||0;
    LOG.pages = Math.max(1, Math.ceil(LOG.total/LOG.size));
    if(LOG.page>LOG.pages) LOG.page = LOG.pages;
    // 来源 IP 归属地：先批量查询本页 IP，再渲染（复用节点表的 geo 缓存与批量代理接口）
    const logIps = (d.items||[]).map(e=>e.ip).filter(Boolean);
    const geoChanged = await lookupGeo(logIps);
    renderLogs(d, geoChanged);
  }catch(e){
    $('logRows').innerHTML = `<tr><td colspan="5" class="muted" style="text-align:center;padding:18px">加载失败：${esc(e.message)}</td></tr>`;
  }finally{ LOG.loading = false; }
}
function renderLogs(d){
  const st = d.stats||{};
  const ic = (bg,svg)=>`<span class="ic" style="background:${bg}">${svg}</span>`;
  const SV = {
    all:'<svg viewBox="0 0 24 24" stroke="#3b6ef6"><path d="M5 3h9l5 5v13H5z"/><path d="M14 3v5h5"/><line x1="8" y1="12" x2="16" y2="12"/><line x1="8" y1="16" x2="16" y2="16"/></svg>',
    today:'<svg viewBox="0 0 24 24" stroke="#22d3ee"><circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/></svg>',
    warn:'<svg viewBox="0 0 24 24" stroke="#f59e0b"><path d="M12 3 2.5 20h19L12 3z"/><line x1="12" y1="10" x2="12" y2="14.5"/><line x1="12" y1="17" x2="12" y2="17.01"/></svg>',
    err:'<svg viewBox="0 0 24 24" stroke="#ef4444"><circle cx="12" cy="12" r="9"/><line x1="9" y1="9" x2="15" y2="15"/><line x1="15" y1="9" x2="9" y2="15"/></svg>'
  };
  const card=(num,label,bg,svg,color)=>`<div class="stat">${ic(bg,svg)}<div class="txt"><div class="num"${color?` style="color:${color}"`:''}>${num}</div><div class="label">${label}</div></div></div>`;
  if($('logStats')) $('logStats').innerHTML =
    card(st.total??0,'日志总数','rgba(59,110,246,.12)',SV.all)+
    card(st.today??0,'今日新增','rgba(34,211,238,.12)',SV.today)+
    card(st.warn??0,'警告 WARN','rgba(245,158,11,.12)',SV.warn,'var(--warn)')+
    card(st.error??0,'错误 ERROR','rgba(239,68,68,.10)',SV.err,'var(--bad)');

  const sel=$('logModule'), mods=d.modules||[], cur=LOG.module;
  if(sel){
    sel.innerHTML = '<option value="all">全部模块</option>'+mods.map(m=>`<option value="${esc(m)}">${esc(m)}</option>`).join('');
    sel.value = (cur==='all'||mods.includes(cur))?cur:'all';
    if(sel.value!==cur) LOG.module='all';
  }
  const LB={INFO:['info','INFO'],WARN:['warn','WARN'],ERROR:['bad','ERROR']};
  const rows=(d.items||[]).map(e=>{
    const b=LB[e.level]||['off',esc(e.level)];
    return `<tr><td class="muted mono">${fmtTime(e.time)}</td><td><span class="badge badge-level ${b[0]}">${b[1]}</span></td>`+
      `<td>${esc(e.module)}</td><td class="log-msg">${esc(e.message)}</td>`+
      `<td class="log-ip">${e.ip?ipGeoHtml(e.ip):'-'}</td></tr>`;
  }).join('');
  $('logRows').innerHTML = rows || '<tr><td colspan="5" class="muted" style="text-align:center;padding:18px">暂无符合条件的系统日志</td></tr>';
  $('logCount').textContent = `共 ${LOG.total} 条 · 第 ${LOG.page} / ${LOG.pages} 页`;
  $('logPager').textContent = `自动保留 ${d.keep_days||30} 天 / 最多 ${d.max||10000} 条 · 每 ${LOG.size} 条一页`;
  $('logPrev').disabled = LOG.page<=1;
  $('logNext').disabled = LOG.page>=LOG.pages;
}
function logsFilterChanged(){
  LOG.level = $('logLevel').value;
  LOG.module = $('logModule').value;
  LOG.range = $('logRange').value;
  LOG.q = $('logQuery').value.trim();
  LOG.size = parseInt($('logSize').value,10)||20;
  LOG.page = 1;
  loadLogs();
}
function logPage(n){
  const p = Math.max(1,Math.min(n,LOG.pages));
  if(p===LOG.page) return;
  LOG.page = p; loadLogs();
}
function logAutoChanged(){
  LOG.auto = $('logAuto').checked;
  if(!LOG.auto){ toast('已暂停自动刷新'); return; }
  // 实际轮询间隔由全局偏好决定（5/10/30 秒，0=手动），日志页不写死 10 秒
  if(AUTO_REFRESH_SEC<=0){ toast('已开启；当前为手动刷新模式，请在列表页设置自动刷新间隔'); return; }
  toast(`已开启自动刷新（每 ${AUTO_REFRESH_SEC} 秒）`);
}
function exportLogs(){
  location.href = '/api/v1/logs/export?'+logParams(false);
  toast('正在按当前筛选条件导出 CSV');
}
async function clearLogs(){
  if(!confirm('确定清空全部系统日志？此操作不可恢复。')) return;
  try{
    const r = await api('/api/v1/logs?all=1',{method:'DELETE'});
    toast(`已清空 ${r.deleted} 条，清理动作本身会保留为新日志`);
    LOG.page = 1; loadLogs();
  }catch(e){ toast('清空失败：'+e.message); }
}

if(PAGE==='settings'){ geoLibRestore(); loadGeoLib(); }
if(PAGE==='about') loadUpdate(); // 版本更新卡片在关于页顶部，进入时拉取一次即可

// 顶部时钟：完整年月日 + 时间（24 小时制），每秒刷新，首屏立即显示
function tickClock(){
  const el=$('clock'); if(!el) return;
  const d=new Date(), p=n=>String(n).padStart(2,'0');
  el.textContent=`${d.getFullYear()}-${p(d.getMonth()+1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}
tickClock();
setInterval(tickClock,1000);
setupAutoRefresh(); // 按用户选择的间隔轮询本页数据（5/10/30 秒，0=手动）
refresh();

