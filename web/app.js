'use strict';
const $ = s => document.querySelector(s);
const $$ = s => Array.from(document.querySelectorAll(s));
const esc = value => String(value??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const modal=$('#modal'), pane=$('#content'), promptBox=$('#prompt'), logBox=$('#conversation');
const mobile=()=>matchMedia('(max-width:940px)').matches;
const apiBase=new URL('./orbitops-api/',location.href);
const storageKey=name=>apiBase.pathname==='/orbitops-api/'?name:apiBase.pathname+name;
let session=sessionStorage.getItem(storageKey('orbitSession'))||'';
let state=null, busy=false, afterLogin=null, toastTimer, lastView=0;
let manualMode=false;
let threads=JSON.parse(sessionStorage.getItem(storageKey('orbitHistory'))||'[]');
let current=threads.find(t=>t.id===sessionStorage.getItem(storageKey('orbitCurrent')));
// Plain HTTP on a LAN may not expose crypto.randomUUID.
const uid=()=>Array.from(crypto.getRandomValues(new Uint8Array(16)),n=>n.toString(16).padStart(2,'0')).join('');
const showToast=msg=>{
 clearTimeout(toastTimer);
 $('#toast').hidden=false;
 $('#toast').textContent=msg;
 toastTimer=setTimeout(()=>$('#toast').hidden=true,3500);
};
function persist(){
 try{
  sessionStorage.setItem(storageKey('orbitCurrent'),current?.id||'');
  sessionStorage.setItem(storageKey('orbitHistory'),JSON.stringify(threads));
 }catch{
  sessionStorage.removeItem(storageKey('orbitHistory'));
  showToast('当前对话较长，刷新后将无法保留。');
 }
}
function clearSession(){
 session='';state=null;threads=[];current=null;manualMode=false;
 for(const key of ['orbitSession','orbitHistory','orbitCurrent'])sessionStorage.removeItem(storageKey(key));
 historyIndex=-1;promptBox.value='';resizePrompt();renderState();render();
}
function unexpectedResponse(label,status,what){
 let hint='请核对 Nginx 的 location 和 proxy_pass，确保页面和接口转发至同一个 OrbitOps 服务。';
 if([502,503,504].includes(status))hint='请检查 OrbitOps 服务是否运行，以及代理能否连接上游地址和端口。';
 if([401,403].includes(status))hint='请检查代理的认证、访问规则与错误页配置，保留上游的 JSON 响应。';
 return new Error(label+' 返回 '+what+'（HTTP '+status+'）。'+hint);
}
async function api(path,body={}){
 const url=new URL(path,apiBase);
 const label=({login:'登录',state:'主机信息',health:'连接检查'})[path]||'操作';
 const endpoint=label+'接口 '+url.pathname;
 const headers={'Content-Type':'application/json','Accept':'application/json'};
 if(session&&path!=='login'&&path!=='health')headers.Authorization='Bearer '+session;
 let resp;
 try{resp=await fetch(url,{method:'POST',headers,body:JSON.stringify(body),redirect:'manual',mode:'same-origin'})}
 catch{throw new Error('无法连接'+endpoint+'，请检查服务和反向代理。若已提交变更，请先核对实际状态。')}
 if(resp.type==='opaqueredirect'||(resp.status>=300&&resp.status<400)){
  throw new Error(endpoint+' 被重定向，请检查代理登录页、HTTPS 地址和路径末尾的斜杠。');
 }
 const raw=(await resp.text()).trim();
 if(raw.startsWith('<')||resp.headers.get('Content-Type')?.toLowerCase().includes('text/html')){
  throw unexpectedResponse(endpoint,resp.status,'HTML 网页');
 }
 let out;
 try{out=JSON.parse(raw)}catch{throw unexpectedResponse(endpoint,resp.status,raw?'无效的 JSON':'空内容')}
 if(!resp.ok&&typeof out?.error!=='string')throw unexpectedResponse(endpoint,resp.status,'未知错误格式');
 if(resp.status===403&&out.code==='origin_mismatch'){
  throw new Error(endpoint+' 拒绝了浏览器来源（HTTP 403）。请将 '+location.origin+' 加入服务的 ORBITOPS_PUBLIC_ORIGIN，多个入口用英文逗号分隔。也可追加启动参数 -public-origin '+location.origin+'。修改后请重载配置并重启服务。');
 }
 if(resp.status===401&&path!=='login'){clearSession();login()}
 if(!resp.ok)throw new Error(out.error);
 if((path==='login'&&!/^[a-f0-9]{64}$/.test(out?.session||''))||
    (path==='state'&&(!out?.host||!out.model))||
    (path==='health'&&(out?.service!=='OrbitOps'||out?.status!=='ok'))){
  throw unexpectedResponse(endpoint,resp.status,'非 OrbitOps 数据');
 }
 return out;
}
function openModal(title,symbol,html,wide=false){
 toggleSettings(false);hideSuggestions();
 lastView++;
 modal.classList.toggle('wide',wide);
 $('.modalTop h2').innerHTML=icon(symbol,21)+esc(title);
 pane.innerHTML=html;pane.scrollTop=0;
 if(!modal.open)modal.showModal();
 return lastView;
}
function closeModal(){cancelUploads();modal.close();pane.replaceChildren();afterLogin=null;lastView++;if(!mobile())promptBox.focus()}
function inlineMessage(node,text,ok=false){
 if(!node)return;
 node.hidden=false;node.textContent=text;node.className=ok?'success':'error';
}
function renderState(){
 $('#demo').hidden=!state?.demo;
 $('#hostname').textContent=state?state.host.user+'@'+state.host.name:'登录主机';
 $('.dot').hidden=!state;
 $('#logout').hidden=!state;
 $('#modelName').textContent=state?.model.enabled?state.model.model:'内置指令';
 $('#modelName').title=$('#modelName').textContent;
}
async function refresh(){
 state=await api('state');renderState();
}
function login(next){
 afterLogin=next;
 openModal('登录 OrbitOps','lock',`
  <form id="login">
   <div id="credential">
    <label>主机登录令牌<input type="password" id="token" required autocomplete="off" placeholder="输入 64 位登录令牌"></label>
    <div class="helpList"><p>在服务器上使用服务运行账户查看令牌。</p><code>/usr/local/bin/orbitops -show-token</code><p>若服务指定了其他数据目录，请加上相同的 -data 路径。模拟环境需加 -demo。登录会话有效期 12 小时。</p></div>
   </div>
   <p id="signedIn" hidden>登录已成功，正在读取服务器信息。</p>
   <div id="failure" role="status" hidden></div>
   <div class="actions"><button type="button" id="diagnose" class="btn">检查连接</button><button type="button" class="btn" id="back">取消</button><button class="primary btn">登录主机</button></div>
  </form>`);
 $('#back').onclick=closeModal;
 const form=$('#login'),input=$('#token'),btn=form.querySelector('.primary'),check=$('#diagnose'),status=$('#failure');
 function showStep(){
  $('#credential').hidden=!!session;input.disabled=!!session;
  $('#signedIn').hidden=!session;
  btn.textContent=session?'重试加载':'登录主机';
  if(session)input.value='';
 }
 showStep();
 if(!session)input.focus();
 check.onclick=async()=>{
  check.disabled=btn.disabled=true;
  try{
   await api('health');
   inlineMessage(status,'已连通 OrbitOps。接口路径为 '+apiBase.pathname+'，本次检查未发送令牌。',true);
  }catch(err){inlineMessage(status,err.message)}
  finally{check.disabled=btn.disabled=false}
 };
 form.onsubmit=async e=>{
  e.preventDefault();check.disabled=btn.disabled=true;status.hidden=true;
  try{
   if(!session){
    const result=await api('login',{token:input.value.trim()});
    if(!form.isConnected)return;
    session=result.session;sessionStorage.setItem(storageKey('orbitSession'),session);
    showStep();
   }
   await refresh();
   if(!form.isConnected)return;
   const nextAction=afterLogin;closeModal();render();nextAction?.();
  }catch(err){
   if(form.isConnected&&session)$('#signedIn').textContent='令牌已验证，主机信息加载失败。修复连接后可直接重试。';
   inlineMessage(status,err.message);
  }
  finally{check.disabled=btn.disabled=false}
 };
}
function authorized(fn){if(!state){login(fn);return}fn()}
function options(){
 const m=state.model;
 openModal('模型配置','settings',`
  <form id="config">
   <label class="check"><input id="enabled" type="checkbox" ${m.enabled?'checked':''}>使用内网大模型</label>
   <p class="muted">支持 OpenAI 兼容的 Chat Completions 接口。关闭时使用内置指令。请仅连接可信的模型服务。</p><br>
   <label>接口地址<input id="base" type="url" placeholder="http://127.0.0.1:11434/v1" value="${esc(m.base)}"></label>
   <label>模型名称<input id="name" placeholder="例如 qwen3:8b" value="${esc(m.model)}"></label>
   <label>API Key（可选）<input type="password" autocomplete="off" id="key" placeholder="${m.keepKey?'已保存，留空保持不变':'服务不需要密钥时留空'}"></label>
   ${m.keepKey?'<label class="check"><input type="checkbox" id="forget">清除已保存的密钥</label>':''}
   <label class="check"><input type="checkbox" id="analyze" ${m.analyze?'checked':''}>允许模型分析只读命令的输出</label>
   <p class="muted">启用模型会发送最近的对话文字和自定义任务说明。开启分析后还会发送查询结果，其中可能包含敏感日志。</p>
   <div hidden id="failure"></div>
   <div class="actions"><button type="button" id="probe" class="btn">测试连接</button><button class="btn primary" type="submit">保存配置</button></div>
  </form>`);
 const form=$('#config');
 if(!m.base)for(const id of ['#base','#name'])$(id).oninput=()=>{$('#enabled').checked=true};
 async function save(test){
  const key=$('#key').value.trim();
  const data={enabled:$('#enabled').checked,base:$('#base').value.trim(),model:$('#name').value.trim(),key,keepKey:m.keepKey&&!key&&!$('#forget')?.checked,analyze:$('#analyze').checked};
  const status=$('#failure'), buttons=Array.from(form.querySelectorAll('button'));
  buttons.forEach(b=>b.disabled=true);
  inlineMessage(status,test?'正在验证模型的指令解析能力…':'正在保存…',true);
  try{
   const next=await api('model/'+(test?'test':'save'),data);
   if(test){inlineMessage(status,'连接成功，模型已正确解析 Docker 查询。',true);return}
   state.model=next;renderState();
   if(form.isConnected)closeModal();
   showToast(next.enabled?'已启用内网模型':'已切换到内置指令');
  }catch(err){inlineMessage(status,err.message)}
  finally{buttons.forEach(b=>b.disabled=false)}
 }
 $('#probe').onclick=()=>save(true);
 form.onsubmit=e=>{e.preventDefault();save(false)};
}
function size(n){return (n/1073741824).toFixed(1)+' GiB'}
function usage(total,free){return !total?'暂无数据':size(total-free)+' / '+size(total)+' · '+Math.round((total-free)*100/total)+'%'}
async function overview(){
 const view=openModal('主机概览','monitor','正在获取主机信息…');
 try{
  await refresh();
  if(lastView!==view)return;
  const h=state.host;
  const rows=[
   ['主机名称',h.name],['操作系统',h.os],['执行用户',h.user],['处理器',h.arch+' · '+h.cores+' 核'],
   ['已运行',Math.floor(h.uptime/86400)+' 天 '+Math.floor(h.uptime%86400/3600)+' 小时 '+Math.floor(h.uptime%3600/60)+' 分钟'],
   ['负载 (1 / 5 / 15 分钟)',h.load],['内存占用',usage(h.memory,h.available)],['根分区占用',usage(h.disk,h.free)],['防火墙工具',h.firewall||'未检测到']
  ];
  pane.innerHTML=`<div class="bar"><span class="tag good">${state.demo?'模拟主机 · 数据仅供演示':'已连接服务器'}</span><button class="btn" id="refresh">${icon('refresh',15)}刷新</button></div>
   <div class="details">${rows.map(([a,b])=>'<div><span>'+a+'</span><b>'+esc(b)+'</b></div>').join('')}</div>
   <div class="actions"><button class="btn primary" id="inspect">系统体检</button></div>`;
  $('#refresh').onclick=overview;
  $('#inspect').onclick=()=>{closeModal();submit('检查系统负载、内存和磁盘使用情况')};
 }catch(err){if(lastView===view)pane.textContent=err.message}
}
async function audit(){
 const view=openModal('操作记录','history','正在读取记录…',true);
 try{
  const rows=await api('audit');
  if(lastView!==view)return;
  pane.innerHTML=`<div class="bar"><span class="muted">服务器最近 150 条事件，按时间倒序显示</span><button id="refresh" class="btn">${icon('refresh',15)}刷新</button></div>
   ${rows.map(row=>`<div class="auditRow">
    <span class="tag ${row.state==='成功'?'good':row.state==='失败'?'bad':row.state==='开始'?'blue':''}">${esc(row.state)}</span>
    <div>${esc(row.title)}<code>${esc(row.command)}</code></div><time>${new Date(row.time).toLocaleString('zh-CN')}</time></div>`).join('')||'<p class="muted"><br>暂时没有操作记录</p>'}`;
  $('#refresh').onclick=audit;
 }catch(err){if(lastView===view)pane.textContent=err.message}
}
function help(){
 const tasks=Object.entries(state?.tasks||{});
 openModal('使用帮助','help',`<div class="helpList">
  <h3>快捷操作</h3><p>输入 / 查看命令，使用 ↑ ↓ 选择，Tab 补全，Enter 执行，Esc 收起。输入框为空时，↑ ↓ 可以找回本次对话的输入。Ctrl + K 新建对话。右上角「设置」可查找最近对话和操作记录。</p>
  <h3>开始对话</h3><p>使用服务运行账户和对应数据目录执行 /usr/local/bin/orbitops -show-token 获取登录令牌。登录后可直接使用内置指令，也可以在「模型配置」里接入内网模型进行多轮对话。</p>
  <h3>服务管理</h3><p>在服务器终端通过 systemd 管理 OrbitOps。重启后请重新登录。</p><code>sudo systemctl status orbitops\nsudo systemctl start orbitops\nsudo systemctl stop orbitops\nsudo systemctl restart orbitops</code>
  <h3>上传文件</h3><p>点击回形针或把文件拖到输入框，也可以输入 /upload。选择文件，按需填写子目录，再点击「开始上传」。上传后可复制服务器上的完整路径。文件不会自动运行，也不会随对话发给模型。</p>
  <h3>常用指令</h3>
  <code>查看 Docker 运行状态\n查看容器 web 日志\n启动容器 worker\n查看 nginx 服务状态\n重启 nginx\n查看异常服务\n查看进程\n查看监听端口\n放行 8080/tcp 端口\n撤销放行 8080/tcp 端口</code>
  <h3>手动命令</h3><p>点击输入框下方的「命令」切换模式，再点一次返回对话。也可在对话中输入 /cmd df -h。每次从 / 开始，限时 30 秒，支持管道和多行脚本。普通命令直接运行，识别到删除、格式化等风险时需输入「确认执行」并点击按钮。风险检测可能漏判，请先核对命令。命令原文会被记录，请勿输入密钥。手动命令和输出不会发给模型。</p>
  <h3>对话与权限</h3><p>对话中的查询直接执行，变更需要在 3 分钟内点击确认，文字回复无法批准。命令使用 OrbitOps 进程的系统权限。对话中的端口操作只增删防火墙放行规则。</p>
  <h3>自定义任务</h3><p>管理员可在数据目录的 tasks.json 中登记额外命令，重启后生效。</p>
  ${tasks.map(([id,t])=>'<code>执行任务 '+esc(id)+' · '+esc(t)+'</code>').join('')}
  <h3>对话与记录</h3><p>最近对话仅保存在当前标签页。退出登录后清空。操作记录保存在主机的 audit.jsonl 中，包含命令和执行状态。</p>
 </div>`);
}
const settingsToggle=$('#settingsToggle'),settingsMenu=$('#settingsMenu');
const suggestions=$('#suggestions');
let selected=0,matches=[],historyIndex=-1;
function toggleSettings(open){
 settingsMenu.hidden=!open;
 settingsToggle.setAttribute('aria-expanded',String(open));
 if(open)hideSuggestions();
}
function openView(name){
 toggleSettings(false);
 if(name==='help'){help();return}
 authorized(({settings:options,host:overview,audit,upload:openUpload,history:recentThreads})[name]);
}

function recentThreads(){
 openModal('最近对话','history','<input type="search" id="filter" placeholder="按标题搜索" aria-label="搜索最近对话"><div id="recent"></div>');
 const filter=$('#filter'),recent=$('#recent');
 function draw(){
  const pattern=filter.value.trim().toLowerCase();
  const visible=threads.filter(t=>t.title.toLowerCase().includes(pattern));
  recent.innerHTML=visible.map(t=>`<div class="thread ${t===current?'active':''}">
   <button data-thread="${esc(t.id)}" title="${esc(t.title)}">${icon('chat',16)}<span>${esc(t.title)}</span></button>
   <button class="icon" title="删除对话" aria-label="删除对话" data-delete="${esc(t.id)}">${icon('trash',15)}</button>
  </div>`).join('')||'<p class="empty">'+(pattern?'没有匹配的对话':'暂无历史对话')+'</p>';
 }
 filter.oninput=draw;draw();
 if(!mobile())filter.focus();
 recent.onclick=e=>{
  const t=e.target.closest('button');if(!t||busy)return;
  const item=threads.find(i=>i.id===(t.dataset.thread||t.dataset.delete));
  if(!item)return;
  if(t.dataset.thread){closeModal();changeThread(item);return}
  openModal('删除对话','trash','<p>从当前标签页删除「'+esc(item.title)+'」？</p><div class="actions"><button class="btn" id="cancel">取消</button><button class="btn primary" id="delete">删除</button></div>');
  $('#cancel').onclick=recentThreads;
  $('#delete').onclick=()=>{
   threads=threads.filter(t=>t!==item);
   if(current===item)changeThread(null);else persist();
   recentThreads();
  };
 };
}

const commands=[
 ['docker','Docker 状态',()=>submit('查看 Docker 运行状态')],
 ['check','系统体检',()=>submit('帮我做一次系统体检，检查负载、内存和磁盘')],
 ['services','服务列表',()=>submit('查看系统服务列表')],
 ['ports','监听端口',()=>submit('查看正在监听的端口')],
 ['cmd','单次命令',()=>{
  promptBox.value='/cmd ';renderMode();promptBox.focus();
 }],
 ['new','新建对话',()=>changeThread(null)],
 ['history','最近对话',()=>openView('history')],
 ['upload','文件上传',()=>openView('upload')],
 ['host','主机概览',()=>openView('host')],
 ['audit','操作记录',()=>openView('audit')],
 ['model','模型配置',()=>openView('settings')],
 ['help','使用帮助',()=>help()]
];
function hideSuggestions(){
 suggestions.hidden=true;matches=[];selected=0;
 promptBox.removeAttribute('aria-activedescendant');
}
function highlight(i){
 selected=(i+matches.length)%matches.length;
 const options=Array.from(suggestions.children);
 options.forEach((el,n)=>el.setAttribute('aria-selected',String(n===selected)));
 promptBox.setAttribute('aria-activedescendant',options[selected].id);
 options[selected].scrollIntoView({block:'nearest'});
}
function suggest(){
 hideSuggestions();
 const raw=promptBox.value;
 if(manualMode||!/^\/[a-z]*$/i.test(raw))return;
 const prefix=raw.slice(1).toLowerCase();
 matches=commands.filter(([id])=>id.startsWith(prefix));
 if(!matches.length)return;
 suggestions.innerHTML=matches.map(([id,title],i)=>`<button role="option" id="opt-${id}" data-index="${i}" type="button" tabindex="-1"><code>/${id}</code><span>${title}</span>${icon('enter',15)}</button>`).join('');
 suggestions.hidden=false;suggestions.scrollTop=0;
 highlight(0);
}
function runShortcut(command){
 if(busy){showToast('正在执行，请稍候');return}
 hideSuggestions();historyIndex=-1;promptBox.value='';resizePrompt();renderMode();
 command[2]();
}
function setMode(manual){
 manualMode=manual;historyIndex=-1;hideSuggestions();renderMode();promptBox.focus();
}
function recall(direction){
 if(historyIndex===-1&&(promptBox.value||direction<0))return false;
 const lines=(current?.messages||[]).filter(a=>a.me&&(!manualMode||a.manual)).reverse();
 if(!lines.length)return false;
 historyIndex=Math.max(-1,Math.min(lines.length-1,historyIndex+direction));
 const item=lines[historyIndex];
 promptBox.value=item?(item.manual&&!manualMode?'/cmd ':'')+item.text:'';
 resizePrompt();renderMode();
 promptBox.setSelectionRange(promptBox.value.length,promptBox.value.length);
 return true;
}
function resultCard(r){
 return `<div class="result">
  <div class="resultHead"><button data-fold aria-expanded="true">${icon('down',15)}${esc(r.title)}</button>
   <small>${r.ms} ms</small><span class="tag ${r.ok?'good':'bad'}">${r.ok?'成功':'失败'}</span>
   <button class="icon" title="复制输出" aria-label="复制输出" data-copy>${icon('copy',16)}</button></div>
  <pre tabindex="0"><span>$ ${esc(r.command)}</span>\n${esc(r.output)}</pre></div>`;
}
function confirmCard(a){
 const expired=Date.parse(a.until)<=Date.now();
 const label=a.done||(expired?'已过期，请重新发送指令':'');
 const sensitive=a.plan.sensitive;
 const host=state?.host;
 const target=sensitive&&host?.user?host.user+'@'+host.name:host?.name;
 return `<div class="confirm${sensitive?' sensitive':''}"><h3>${icon('shield',17)}${esc(label||(sensitive?'敏感命令':'等待确认'))} · ${esc(target)}</h3>
 <ol>${a.plan.steps.map(c=>`<li>${esc(c.title)}<code>${esc(c.command)}</code></li>`).join('')}</ol>
 ${(a.plan.warnings||[]).map(t=>'<p>'+esc(t)+'</p>').join('')}
 ${sensitive&&!label?'<label>输入「确认执行」后再点击按钮<input data-phrase autocomplete="off" placeholder="确认执行"></label>':''}
 ${label?'':`<div class="actions"><span class="muted">有效至 ${new Date(a.until).toLocaleTimeString('zh-CN')}</span><button class="btn" data-reject="${a.id}">取消</button><button class="btn primary" data-approve="${a.id}" ${sensitive?'disabled':''}>确认执行</button></div>`}</div>`;
}
function renderMode(){
 const active=manualMode||/^\s*\/cmd(?:\s|$)/.test(promptBox.value);
 $('#commandMode').setAttribute('aria-pressed',String(manualMode));
 $('#chatMode').setAttribute('aria-pressed',String(!manualMode));
 $('#sigil').textContent=active?'$':'❯';
 $('#modelName').hidden=active;
 $('#workspace').classList.toggle('manual',active);
 $('#commandHint').hidden=!active;
 if(active){
  const who=state?.host.user?'以 '+state.host.user+' 身份执行':'直接执行';
  $('#commandHint').textContent=state?.demo?'模拟环境只记录命令，不会操作真实主机。':'普通命令'+who+'，原文会写入操作记录。请勿输入密码或密钥。';
 }
 promptBox.spellcheck=!active;
 promptBox.placeholder=manualMode?'输入 Linux 命令，例如 df -h':current?'继续输入，或按 / 查看快捷命令':'输入运维指令，或按 / 查看快捷命令';
}
function render(){
 const list=current?.messages||[];
 $('#workspace').classList.toggle('running',!!list.length);
 renderMode();
 logBox.hidden=!list.length;
 $('#send').disabled=busy;
 $('#send').innerHTML=busy?'<i class="spin"></i>':icon('enter',19);
 if(!state){logBox.innerHTML='';return}
 logBox.innerHTML=list.map(a=>a.me?`<div class="line me${a.manual?' shell':''}"><b aria-hidden="true">${a.manual?'$':'❯'}</b><span>${esc(a.text)}</span></div>`:`
  <div class="line response"><b aria-hidden="true">◆</b><div class="answer">
  ${a.error?'<div class="error">'+esc(a.text)+'</div>':'<p>'+esc(a.text)+'</p>'}
  ${a.plan?confirmCard(a):''}${(a.results||[]).map(resultCard).join('')}
  ${a.note?'<div class="analysis"><strong>模型解读</strong><p>'+esc(a.note)+'</p></div>':''}
  </div></div>`).join('')+(busy?'<div class="waiting"><i class="spin"></i>正在处理请求…</div>':'');
 const tail=logBox.lastElementChild;
 if(tail)logBox.scrollTop=Math.min(tail.offsetTop-20,logBox.scrollHeight);
}
function changeThread(t){
 if(busy){showToast('正在执行，请稍候');return}
 historyIndex=-1;hideSuggestions();current=t;manualMode=false;promptBox.value='';resizePrompt();persist();render();
 toggleSettings(false);promptBox.focus();
}
function sendPrompt(){
 const raw=promptBox.value;
 if(!manualMode){
  const exact=commands.find(([name])=>'/'+name===raw.trim().toLowerCase());
  const shortcut=matches[selected]||exact;
  if(shortcut){runShortcut(shortcut);return}
 }
 historyIndex=-1;hideSuggestions();
 const prefix=raw.match(/^\s*\/cmd(?:\s|$)/);
 if(prefix&&!raw.slice(prefix[0].length).trim()){showToast('请在 /cmd 后输入命令');return}
 submit(prefix?raw.slice(prefix[0].length):raw,manualMode||!!prefix);
}
async function submit(raw,manual=false){
 if(busy){showToast('正在执行，请稍候');return}
 const q=manual?raw:raw.trim();
 if(!q.trim()){promptBox.focus();return}
 if(!state){login(()=>submit(q,manual));return}
 if(!current){current={id:uid(),title:(manual?'$ ':'')+q.slice(0,70),messages:[]}}
 threads=[current,...threads.filter(t=>t!==current)].slice(0,25);
 const target=current;
 const history=target.messages.filter(a=>!a.manual).slice(-10).map(a=>({
  role:a.me?'user':'assistant',
  content:(a.text+' '+(a.done||'')+' '+(state.model.analyze&&a.modelBase===state.model.base?a.note||'':'')).trim().slice(0,800)
 }));
 target.messages.push({me:true,text:q,manual});
 historyIndex=-1;hideSuggestions();promptBox.value='';resizePrompt();busy=true;persist();render();
 const modelBase=state.model.base;
 try{
  const out=manual?await api('command',{command:q}):await api('chat',{message:q,history});
  target.messages.push({...out,manual,modelBase});
 }
 catch(err){target.messages.push({text:err.message,error:true,manual})}
 finally{busy=false;persist();render();if(!mobile()&&!modal.open)promptBox.focus()}
}
async function confirmPlan(id,approve,phrase){
 if(busy||!current)return;
 const target=current;
 const a=target.messages.find(item=>item.id===id);
 if(!a||a.done)return;
 if(a.plan.sensitive&&approve&&phrase!=='确认执行')return;
 busy=true;a.done=approve?'已提交确认':'正在取消';persist();render();
 try{
  const out=await api('confirm',{id,approve,phrase:approve?phrase:undefined});
  a.done=approve?'已确认':'已取消';
  target.messages.push({...out,manual:a.manual});
 }catch(err){
  a.done='请核对操作记录';
  target.messages.push({text:err.message,error:true,manual:a.manual});
 }finally{busy=false;persist();render()}
}
function resizePrompt(){
 promptBox.style.height='auto';
 promptBox.style.height=promptBox.scrollHeight+'px';
}
function bind(){
 bindUploadDrop();
 $$('[data-icon]').forEach(i=>i.innerHTML=icon(i.dataset.icon,i.dataset.size||17));
 $$('[data-slash]').forEach(b=>b.onclick=()=>commands.find(([id])=>id===b.dataset.slash)[2]());
 $$('[data-open]').forEach(b=>b.onclick=()=>openView(b.dataset.open));
 settingsToggle.onclick=()=>toggleSettings(settingsMenu.hidden);
 settingsToggle.onkeydown=e=>{
  if(e.key==='ArrowDown'){e.preventDefault();toggleSettings(true);$('#new').focus()}
 };
 settingsMenu.onkeydown=e=>{
  if(!['ArrowUp','ArrowDown'].includes(e.key))return;
  e.preventDefault();
  const items=$$('#settingsMenu button:not([hidden])');
  items[(items.indexOf(document.activeElement)+(e.key==='ArrowUp'?-1:1)+items.length)%items.length].focus();
 };
 document.addEventListener('pointerdown',e=>{
  if(!e.target.closest('.settings'))toggleSettings(false);
  if(!e.target.closest('#composer'))hideSuggestions();
 });
 document.addEventListener('focusin',e=>{
  if(!e.target.closest('.settings'))toggleSettings(false);
  if(!e.target.closest('#composer'))hideSuggestions();
 });
 $('#new').onclick=()=>changeThread(null);
 $('#logout').onclick=async()=>{
  if(busy){showToast('请等待当前操作结束');return}
  openModal('退出登录','logout','<p>退出后将清空本标签页的最近对话。主机上的操作记录会保留。</p><div class="actions"><button class="btn" id="stay">取消</button><button class="btn primary" id="leave">退出登录</button></div>');
  $('#stay').onclick=closeModal;
  $('#leave').onclick=async()=>{
   try{await api('logout')}catch{}
   clearSession();closeModal();
  };
 };
 suggestions.onmousedown=e=>e.preventDefault();
 suggestions.onclick=e=>{
  const choice=e.target.closest('[data-index]');
  if(choice&&matches.length)runShortcut(matches[+choice.dataset.index]);
 };
 logBox.oninput=e=>{
  if(e.target.matches('[data-phrase]'))e.target.closest('.confirm').querySelector('[data-approve]').disabled=e.target.value!=='确认执行';
 };
 logBox.onclick=async e=>{
  const t=e.target.closest('button');if(!t)return;
  const d=t.dataset;
  if(d.approve||d.reject)confirmPlan(d.approve||d.reject,!!d.approve,t.closest('.confirm').querySelector('[data-phrase]')?.value);
  if('fold' in d){
   const pre=t.closest('.result').querySelector('pre');
   pre.hidden=!pre.hidden;t.setAttribute('aria-expanded',String(!pre.hidden));
  }
  if('copy' in d)try{
   await navigator.clipboard.writeText(t.closest('.result').querySelector('pre').textContent);showToast('已复制命令和结果');
  }catch{
   const selection=window.getSelection();
   const range=document.createRange();
   range.selectNodeContents(t.closest('.result').querySelector('pre'));
   selection.removeAllRanges();selection.addRange(range);
   showToast('已选中输出，请手动复制');
  }
 };
 $('.close').onclick=closeModal;
 modal.oncancel=e=>{e.preventDefault();closeModal()};
 modal.onclick=e=>{if(e.target===modal&&!e.target.matches(':hover'))closeModal()};
 document.addEventListener('keydown',e=>{
  if(!modal.open&&(e.ctrlKey||e.metaKey)&&e.key.toLowerCase()==='k'){e.preventDefault();changeThread(null)}
  if(e.key==='Escape'&&!modal.open){
   if(!settingsMenu.hidden){toggleSettings(false);settingsToggle.focus()}
   hideSuggestions();
  }
 });
 $('#commandMode').onclick=()=>setMode(!manualMode);
 $('#chatMode').onclick=()=>setMode(false);
 $('#composer').onsubmit=e=>{e.preventDefault();sendPrompt()};
 promptBox.oninput=()=>{historyIndex=-1;resizePrompt();renderMode();suggest()};
 window.addEventListener('resize',resizePrompt);
 promptBox.onkeydown=e=>{
  if(e.isComposing||e.keyCode===229||e.shiftKey||e.altKey)return;
  const direction=e.key==='ArrowUp'?1:e.key==='ArrowDown'?-1:0;
  if(matches.length){
   if(direction){e.preventDefault();highlight(selected-direction);return}
   if(e.key==='Tab'){
    e.preventDefault();
    const id=matches[selected][0];
    promptBox.value='/'+id+(id==='cmd'?' ':'');
    hideSuggestions();resizePrompt();renderMode();return;
   }
  }else if(direction&&recall(direction)){e.preventDefault();return}
  if(e.key==='Enter'){e.preventDefault();sendPrompt()}
 };
}
async function start(){
 bind();
 if(session){
  try{await refresh()}catch(err){showToast(err.message)}
 }
 resizePrompt();render();
 if(!mobile()&&!modal.open)promptBox.focus();
}
start();
