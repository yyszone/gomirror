(() => {
  'use strict';
  const $ = (s, root=document) => root.querySelector(s);
  const $$ = (s, root=document) => [...root.querySelectorAll(s)];
  const esc = v => String(v ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  let state = {monitors:[], notifications:[], settings:{}, stats:{}, build:{}};
  let selectedMonitor = null, selectedNotification = null, filter = 'all', search = '';
  let toastTimer;
  const baseDocumentTitle = document.title.replace(/^\(\d+\)\s*/, '');

  async function api(path, options={}) {
    const r = await fetch(path, {credentials:'same-origin', ...options, headers:{...(options.body && !(options.body instanceof FormData) ? {'Content-Type':'application/json'} : {}), ...(options.headers||{})}});
    if (r.status === 401) { location.href='/login'; throw new Error('登录已过期'); }
    const ct = r.headers.get('content-type') || '';
    const d = ct.includes('application/json') ? await r.json() : await r.text();
    if (!r.ok) throw new Error((d && d.error) || `请求失败（${r.status}）`);
    return d;
  }
  function toast(message, error=false) {
    const el=$('#toast'); if(!el)return; el.textContent=message; el.className='toast show'+(error?' error':''); clearTimeout(toastTimer); toastTimer=setTimeout(()=>el.className='toast',3200);
  }
  function statusLabel(s) { return ({up:'正常',down:'连接失败',paused:'已暂停',unknown:'等待检测'})[s] || '未知'; }
  function statusClass(s) { return ['up','down','paused'].includes(s)?s:'unknown'; }
  function updateBrowserFailureBadge(failed) {
    const count = Math.max(0, Number(failed) || 0);
    document.title = count > 0 ? `(${count}) ${baseDocumentTitle}` : baseDocumentTitle;

    let icon = document.querySelector('link[rel~="icon"]');
    if (!icon) {
      icon = document.createElement('link');
      icon.rel = 'icon';
      document.head.appendChild(icon);
    }
    const key = String(count);
    if (icon.dataset.failureCount === key) return;
    icon.dataset.failureCount = key;
    if (count === 0) {
      icon.href = '/favicon.svg';
      return;
    }

    // 用 SVG data URI 绘制浏览器标签角标，不需要额外图片请求。
    const label = count > 99 ? '99+' : String(count);
    const fontSize = label.length > 2 ? 15 : label.length > 1 ? 18 : 21;
    const svg = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1"><stop stop-color="#33e6d0"/><stop offset="1" stop-color="#5b8dff"/></linearGradient></defs><rect width="64" height="64" rx="18" fill="#0c1726"/><path d="M8 34h11l7-15 11 29 8-18 5 8h6" fill="none" stroke="url(#g)" stroke-width="5" stroke-linecap="round" stroke-linejoin="round"/><circle cx="49" cy="16" r="15" fill="#ff4058" stroke="#0c1726" stroke-width="3"/><text x="49" y="${label.length > 2 ? 21 : 22}" text-anchor="middle" font-family="Arial,sans-serif" font-size="${fontSize}" font-weight="700" fill="#fff">${label}</text></svg>`;
    icon.href = `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`;
  }
  function getMonitor(id) { return state.monitors.find(m=>Number(m.id)===Number(id)); }
  function cleanMonitor(m) { const x={...m}; ['currentStatus','runtime','latestHeartbeat','heartbeatCount','heartbeats','uptimePercent'].forEach(k=>delete x[k]); return x; }
  function notifyConfig(n) { try{return JSON.parse(n.config||'{}')}catch{return {}} }
  function notifyType(n) { return String(notifyConfig(n).type || 'unknown'); }
  function setView(name) {
    $$('.view').forEach(v=>v.classList.toggle('active',v.id===`view-${name}`));
    $$('.nav').forEach(v=>v.classList.toggle('active',v.dataset.tab===name));
    const titles={overview:'运行总览',monitors:'监控项目',notifications:'通知渠道',settings:'系统设置'}; $('#pageTitle').textContent=titles[name]||'GoMonitor';
  }
  async function load() {
    try {
      const d=await api('/api/admin/state'); state={...d,monitors:d.monitors||[],notifications:d.notifications||[]};
      render(); $('#updatedAt').textContent='数据同步于 '+new Date().toLocaleTimeString('zh-CN');
    } catch(e) { toast(e.message,true); }
  }
  function render() {
    const st=state.stats||{};
    $('#statTotal').textContent=st.total??state.monitors.length; $('#statUp').textContent=st.up??0; $('#statDown').textContent=st.down??0; $('#statPaused').textContent=st.paused??0;
    const failed=Number(st.connectionFailed??st.down??0); $('#connectionFailedCount').textContent=failed; updateBrowserFailureBadge(failed);
    const navBadge=$('#navMonitorCount'); navBadge.className='nav-status '+(failed>0?'failed':'healthy'); navBadge.innerHTML=failed>0?String(failed):'<i></i>'; navBadge.setAttribute('aria-label',failed>0?`${failed} 个监控连接失败`:'全部监控正常');
    $('#filterAll').textContent=st.total??state.monitors.length; $('#filterUp').textContent=st.up??0; $('#filterDown').textContent=st.down??0; $('#filterPaused').textContent=st.paused??0;
    renderOverview(); renderMonitors(); renderNotifications(); renderSettings();
  }
  function renderOverview() {
    const rows=state.monitors.slice(0,8);
    $('#overviewMonitors').innerHTML=rows.length?rows.map(m=>`<div class="overview-item"><div class="overview-name"><span class="state-dot ${statusClass(m.currentStatus)}"></span><div><b>${esc(m.name)}</b><small>${esc(m.url||m.hostname||m.type)}</small></div></div><span class="status-pill ${statusClass(m.currentStatus)}">${statusLabel(m.currentStatus)}</span></div>`).join(''):'<div class="empty">还没有监控项目，点击“添加监控”开始。</div>';
    const slug=state.settings.publicSlug||'yyszone'; $('#publicPageLink').href='/status/'+encodeURIComponent(slug); $('#publicPageLink').textContent='/status/'+slug+' ↗';
  }
  function heartbeatBars(beats) {
    const list=Array.isArray(beats)?beats.slice(-36):[];
    if(!list.length)return '<span class="admin-heartbeats-empty">暂无心跳</span>';
    return `<div class="admin-heartbeats" aria-label="最近 ${list.length} 次心跳">${list.map((b,i)=>{
      const good=Number(b.status)===1; const ping=b.ping==null?'无响应':`${b.ping} ms`;
      const time=String(b.time||''); const height=b.ping==null?9:Math.max(8,Math.min(23,8+Math.log(Number(b.ping)+1)*3));
      return `<span class="hb ${good?'':'bad'}" style="height:${height}px" title="${esc(time)} · ${good?'正常':'连接失败'} · ${esc(ping)} · ${esc(b.msg||'')}"></span>`;
    }).join('')}</div>`;
  }
  function renderMonitors() {
    const rows=state.monitors.filter(m=>filter==='all'||(filter==='up'&&m.currentStatus==='up')||(filter==='down'&&m.currentStatus==='down')||(filter==='paused'&&m.currentStatus==='paused')).filter(m=>!search||`${m.name} ${m.url} ${m.type}`.toLowerCase().includes(search));
    $('#monitorRows').innerHTML=rows.length?rows.map(m=>{
      const hb=m.latestHeartbeat||{}; const ping=hb.ping==null?'—':`${hb.ping} ms`;
      const extra=m.currentStatus==='down'&&m.runtime?.message?`<small class="red-text">${esc(m.runtime.message)}</small>`:'';
      const privateTag=m.private?'<span class="privacy-tag">🔒 私密</span>':'<span class="public-tag">公开</span>';
      return `<tr class="monitor-row"><td data-label="监控项目"><div class="monitor-main"><span class="state-dot ${statusClass(m.currentStatus)}"></span><div><b>${esc(m.name)}</b><small>ID ${m.id}${m.group?` · ${esc(m.group)}`:''} · ${privateTag}</small>${extra}</div></div></td><td data-label="类型 / 地址"><span class="type-label">${esc(String(m.type||'http').toUpperCase())}</span><div class="url-cell" title="${esc(m.url)}">${esc(m.url||'—')}</div></td><td data-label="当前状态"><span class="status-pill ${statusClass(m.currentStatus)}">${statusLabel(m.currentStatus)}</span></td><td data-label="可用率"><b class="${(m.uptimePercent??0)>=99?'green-text':(m.uptimePercent??0)>=90?'amber-text':'red-text'}">${m.uptimePercent==null?'—':Number(m.uptimePercent).toFixed(2)+'%'}</b><small class="micro-cell">${m.heartbeatCount||0} 次记录</small></td><td data-label="检测间隔">${Number(m.interval||60)} 秒</td><td data-label="最近响应">${ping}</td><td data-label="近期心跳" class="heartbeat-cell">${heartbeatBars(m.heartbeats)}</td><td data-label="操作"><div class="table-actions"><button class="action-btn privacy-btn ${m.private?'private':''}" data-action="privacy" data-id="${m.id}" title="点击切换公开/私密">${m.private?'设为公开':'设为私密'}</button><button class="action-btn" data-action="check" data-id="${m.id}" title="立即检测">↻</button><button class="action-btn" data-action="toggle" data-id="${m.id}" title="启用/暂停">${m.active?'Ⅱ':'▶'}</button><button class="action-btn" data-action="edit" data-id="${m.id}" title="编辑">编辑</button><button class="action-btn danger" data-action="delete" data-id="${m.id}" title="删除">×</button></div></td></tr>`;
    }).join(''):'<tr><td colspan="8" class="empty">没有匹配的监控项目</td></tr>';
  }
  function renderNotifications() {
    $('#notificationGrid').innerHTML=state.notifications.length?state.notifications.map(n=>{
      const c=notifyConfig(n),t=String(c.type||'custom'); const icon=t==='smtp'?'✉':t.toLowerCase().includes('ding')?'钉':t.toLowerCase().includes('server')?'⚡':'⌁';
      return `<article class="notification-card"><div class="notify-top"><div class="notify-name"><span class="notify-icon">${icon}</span><div><b>${esc(n.name)}</b><small>ID ${n.id} · ${esc(t)}</small></div></div><span class="notify-state">${n.active?'● 已启用':'○ 已停用'}</span></div><div class="notify-meta"><span>${n.isDefault?'默认渠道':'自定义渠道'}</span><div class="notify-actions"><button class="action-btn" data-n-action="test" data-id="${n.id}">测试</button><button class="action-btn" data-n-action="edit" data-id="${n.id}">编辑</button><button class="action-btn danger" data-n-action="delete" data-id="${n.id}">删除</button></div></div></article>`;
    }).join(''):'<div class="empty">暂无通知渠道。添加 SMTP 邮件或 API Webhook 后，可在监控项目中关联。</div>';
  }
  function renderSettings() {
    const s=state.settings||{}; $('#siteName').value=s.siteName||''; $('#publicSlug').value=s.publicSlug||'yyszone'; $('#publicNote').value=s.publicNote||'';
    const slug=s.publicSlug||'yyszone'; $('#blogApiUrl').textContent=location.origin+'/api/status-page/'+slug; $('#blogHeartbeatUrl').textContent=location.origin+'/api/status-page/heartbeat/'+slug;
    const b=state.build||{}; $('#buildVer').textContent='v'+(b.version||'0.4.1'); $('#buildVersion').textContent='v'+(b.version||'0.4.1'); $('#footerVersion').textContent='v'+(b.version||'0.4.1'); $('#buildDate').textContent=b.buildDate||'dev'; $('#buildCount').textContent=b.commitCount||'0'; $('#buildHash').textContent=b.gitHash||'-'; $('#footerCommit').textContent='commit '+(b.commitCount||'0');
  }
  function openModal(id) { $('#'+id).classList.add('open'); }
  function closeModal(id) { $('#'+id).classList.remove('open'); }
  function fillForm(form,obj) { Object.entries(obj).forEach(([k,v])=>{const el=form.elements[k];if(!el)return;if(el.type==='checkbox')el.checked=!!v;else el.value=v??'';}); }
  function rawText(v) { if(v==null)return ''; if(typeof v==='string')return v; return JSON.stringify(v,null,2); }
  function openMonitor(m=null) {
    selectedMonitor=m?cleanMonitor(m):null; const f=$('#monitorForm'); f.reset();
    $('#monitorModalTitle').textContent=m?'编辑监控':'添加监控';
    const kw=m?.keyword; const body=m?.body; let bodyText=''; try{bodyText=body==null?'':(typeof body==='string'?body:JSON.stringify(body));}catch{}
    fillForm(f,{name:m?.name||'',type:m?.type||'http',url:m?.url||'',method:m?.method||'GET',group:m?.group||'',interval:m?.interval??60,timeout:m?.timeout??10,maxretries:m?.maxretries??0,retryInterval:m?.retryInterval??30,accepted:(m?.accepted_statuscodes||['200-299']).join(', '),keyword:kw||'',basicUser:m?.basic_auth_user||'',basicPass:m?.basic_auth_pass||'',headers:rawText(m?.headers),body:bodyText,active:m?m.active!==false:true,invertKeyword:!!m?.invertKeyword,ignoreTls:!!m?.ignoreTls,expiryNotification:m?.expiryNotification!==false});
    $('#monitorNoticeChecks').innerHTML=state.notifications.length?state.notifications.map(n=>`<label><input type="checkbox" value="${n.id}" ${m?.notificationIDList?.[String(n.id)]?'checked':''}> ${esc(n.name)}</label>`).join(''):'<small>还没有通知渠道，先到“通知渠道”添加。</small>';
    openModal('monitorModal');
  }
  function openNotification(n=null) {
    selectedNotification=n; const f=$('#notificationForm'); f.reset(); $('#notificationModalTitle').textContent=n?'编辑通知渠道':'添加通知渠道';
    const c=n?notifyConfig(n):{type:'smtp'}; fillForm(f,{name:n?.name||'',type:c.type||'smtp',active:n?n.active!==false:true}); renderNotificationFields(c); openModal('notificationModal');
  }
  function renderNotificationFields(c={}) {
    const t=$('#notificationType').value;
    let h='';
    if(t==='smtp') h=`<div class="form-grid"><label>SMTP 服务器<input id="smtpHost" value="${esc(c.smtpHost||'smtp.qq.com')}" placeholder="smtp.qq.com"></label><label>端口<input id="smtpPort" type="number" value="${esc(c.smtpPort??465)}"></label><label>用户名<input id="smtpUsername" value="${esc(c.smtpUsername||'')}"></label><label>密码 / 授权码<input id="smtpPassword" type="password" value="${esc(c.smtpPassword||'')}"></label><label>发件人<input id="smtpFrom" value="${esc(c.smtpFrom||'')}"></label><label>收件人<input id="smtpTo" value="${esc(c.smtpTo||'')}"></label><label class="check-label"><input id="smtpSecure" type="checkbox" ${c.smtpSecure!==false?'checked':''}> SSL/TLS（常见端口 465）</label></div>`;
    else if(t==='webhook') h=`<div class="form-grid"><label class="span-2">API URL<input id="webhookURL" value="${esc(c.webhookURL||'')}" placeholder="https://example.com/api/notify"></label><label>请求方法<select id="webhookMethod"><option ${!c.webhookMethod||c.webhookMethod==='POST'?'selected':''}>POST</option><option ${c.webhookMethod==='PUT'?'selected':''}>PUT</option><option ${c.webhookMethod==='GET'?'selected':''}>GET</option></select></label><label class="span-2">附加请求头 JSON<textarea id="webhookAdditionalHeaders" rows="2">${esc(c.webhookAdditionalHeaders||'{\n  "Content-Type": "application/json"\n}')}</textarea></label><label class="span-2">自定义请求体 JSON（留空则发送标准 JSON）<textarea id="webhookCustomBody" rows="5" placeholder='{"title":"{{title}}","message":"{{message}}"}'>${esc(c.webhookCustomBody||'')}</textarea><small>支持 {{title}}、{{message}}、{{monitor.name}}、{{monitor.url}}、{{heartbeatJSON.status}}、{{msg}} 占位符。</small></label></div>`;
    else if(t==='DingDing') h=`<div class="form-grid"><label class="span-2">钉钉机器人 Webhook URL<input id="webHookUrl" value="${esc(c.webHookUrl||'')}"></label><label class="span-2">加签密钥（可选）<input id="secretKey" type="password" value="${esc(c.secretKey||'')}"></label></div>`;
    else if(t==='ServerChan') h=`<div class="form-grid"><label class="span-2">SendKey<input id="serverChanSendKey" type="password" value="${esc(c.serverChanSendKey||'')}"></label></div>`;
    else h=`<label>原始配置 JSON<textarea id="rawConfig" rows="9">${esc(JSON.stringify(c,null,2))}</textarea></label>`;
    $('#notificationFields').innerHTML=h;
  }
  function notificationPayload() {
    const t=$('#notificationType').value;
    if(t==='smtp')return {type:'smtp',name:$('#notificationForm').elements.name.value,smtpHost:$('#smtpHost').value.trim(),smtpPort:Number($('#smtpPort').value||465),smtpUsername:$('#smtpUsername').value.trim(),smtpPassword:$('#smtpPassword').value,smtpFrom:$('#smtpFrom').value.trim(),smtpTo:$('#smtpTo').value.trim(),smtpSecure:$('#smtpSecure').checked};
    if(t==='webhook'){let headers=$('#webhookAdditionalHeaders').value.trim();return {type:'webhook',name:$('#notificationForm').elements.name.value,webhookURL:$('#webhookURL').value.trim(),webhookMethod:$('#webhookMethod').value,webhookAdditionalHeaders:headers,webhookCustomBody:$('#webhookCustomBody').value};}
    if(t==='DingDing')return {type:'DingDing',name:$('#notificationForm').elements.name.value,webHookUrl:$('#webHookUrl').value.trim(),secretKey:$('#secretKey').value};
    if(t==='ServerChan')return {type:'ServerChan',name:$('#notificationForm').elements.name.value,serverChanSendKey:$('#serverChanSendKey').value};
    try{return JSON.parse($('#rawConfig').value)}catch{throw new Error('原始配置不是有效 JSON')}
  }

  document.addEventListener('click',async e=>{
    const nav=e.target.closest('[data-tab]'); if(nav){setView(nav.dataset.tab);return;}
    const go=e.target.closest('[data-go]'); if(go){setView(go.dataset.go);return;}
    const close=e.target.closest('[data-close]');if(close){closeModal(close.dataset.close);return;}
    const f=e.target.closest('[data-filter]');if(f){filter=f.dataset.filter;$$('[data-filter]').forEach(x=>x.classList.toggle('active',x===f));renderMonitors();return;}
    const action=e.target.closest('[data-action]');if(action){const m=getMonitor(action.dataset.id);if(!m)return;try{
      if(action.dataset.action==='edit')openMonitor(m);
      if(action.dataset.action==='privacy'){const x=cleanMonitor(m);x.private=!m.private;await api(`/api/admin/monitors/${m.id}`,{method:'PUT',body:JSON.stringify(x)});toast(x.private?'已设为私密：不会出现在公开状态页和 API':'已设为公开：会出现在公开状态页和 API');await load();}
      if(action.dataset.action==='check'){await api(`/api/admin/check/${m.id}`,{method:'POST'});toast('已加入立即检测队列');}
      if(action.dataset.action==='toggle'){const x=cleanMonitor(m);x.active=!m.active;await api(`/api/admin/monitors/${m.id}`,{method:'PUT',body:JSON.stringify(x)});toast(x.active?'监控已启用':'监控已暂停');await load();}
      if(action.dataset.action==='delete'&&confirm(`确定删除监控“${m.name}”吗？历史心跳也会一并删除。`)){await api(`/api/admin/monitors/${m.id}`,{method:'DELETE'});toast('监控已删除');await load();}
    }catch(err){toast(err.message,true);}return;}
    const na=e.target.closest('[data-n-action]');if(na){const n=state.notifications.find(x=>Number(x.id)===Number(na.dataset.id));if(!n)return;try{
      if(na.dataset.nAction==='edit')openNotification(n);
      if(na.dataset.nAction==='test'){await api(`/api/admin/notifications/test/${n.id}`,{method:'POST'});toast('测试通知发送成功');}
      if(na.dataset.nAction==='delete'&&confirm(`确定删除通知渠道“${n.name}”吗？`)){await api(`/api/admin/notifications/${n.id}`,{method:'DELETE'});toast('通知渠道已删除');await load();}
    }catch(err){toast(err.message,true);}return;}
    if(e.target.closest('#addMonitor')){openMonitor();return;}
    if(e.target.closest('#addNotification')){openNotification();return;}
    if(e.target.closest('#refreshBtn')){await load();toast('数据已刷新');return;}
    if(e.target.closest('#logoutBtn')){await api('/api/logout',{method:'POST'});location.href='/login';}
  });
  $('#monitorSearch').addEventListener('input',e=>{search=e.target.value.toLowerCase();renderMonitors();});
  $('#monitorForm').addEventListener('submit',async e=>{e.preventDefault();const f=e.target,fd=new FormData(f);let headers=null;const h=String(fd.get('headers')||'').trim();if(h){try{headers=JSON.parse(h);if(typeof headers!=='object'||Array.isArray(headers))throw 0;}catch{toast('请求头必须是 JSON 对象',true);return;}}
    const rawBody=String(fd.get('body')||'');const existing=selectedMonitor||{};
    const ids={};$$('#monitorNoticeChecks input:checked').forEach(x=>ids[x.value]=true);
    const p={...existing,name:String(fd.get('name')).trim(),url:String(fd.get('url')).trim(),type:fd.get('type'),method:fd.get('method'),group:String(fd.get('group')||'').trim(),interval:Number(fd.get('interval')||60),timeout:Number(fd.get('timeout')||10),maxretries:Number(fd.get('maxretries')||0),retryInterval:Number(fd.get('retryInterval')||30),maxredirects:existing.maxredirects??10,accepted_statuscodes:String(fd.get('accepted')||'200-299').split(',').map(x=>x.trim()).filter(Boolean),keyword:String(fd.get('keyword')||'').trim()||null,invertKeyword:fd.get('invertKeyword')==='on',basic_auth_user:String(fd.get('basicUser')||'').trim()||null,basic_auth_pass:String(fd.get('basicPass')||'')||null,headers:headers,body:rawBody?rawBody:null,active:fd.get('active')==='on',forceInactive:false,ignoreTls:fd.get('ignoreTls')==='on',expiryNotification:fd.get('expiryNotification')==='on',private:!!existing.private,notificationIDList:ids};
    const id=selectedMonitor?.id;try{await api(id?`/api/admin/monitors/${id}`:'/api/admin/monitors',{method:id?'PUT':'POST',body:JSON.stringify(p)});closeModal('monitorModal');toast(id?'监控已更新':'监控已创建');await load();}catch(err){toast(err.message,true);}
  });
  $('#notificationType').addEventListener('change',()=>renderNotificationFields(selectedNotification?notifyConfig(selectedNotification):{}));
  $('#notificationForm').addEventListener('submit',async e=>{e.preventDefault();const f=e.target;try{const config=notificationPayload();const payload={name:f.elements.name.value.trim(),active:f.elements.active.checked,config,isDefault:selectedNotification?.isDefault||false};const id=selectedNotification?.id;await api(id?`/api/admin/notifications/${id}`:'/api/admin/notifications',{method:id?'PUT':'POST',body:JSON.stringify(payload)});closeModal('notificationModal');toast('通知渠道已保存');await load();}catch(err){toast(err.message,true);}});
  $('#settingsForm').addEventListener('submit',async e=>{e.preventDefault();const f=new FormData(e.target);try{await api('/api/admin/settings',{method:'POST',body:JSON.stringify({siteName:f.get('siteName'),publicSlug:f.get('publicSlug'),publicNote:f.get('publicNote')})});toast('设置已保存');await load();}catch(err){toast(err.message,true);}});
  $('#importFile').addEventListener('change',async e=>{const file=e.target.files?.[0];if(!file)return;if(!confirm('导入会替换当前全部监控与通知配置，是否继续？')){e.target.value='';return;}try{const text=await file.text();const res=await api('/api/admin/import',{method:'POST',body:text,headers:{'Content-Type':'application/json'}});toast(`导入完成：${res.monitors} 个监控、${res.notifications} 个通知渠道`);await load();}catch(err){toast(err.message,true);}finally{e.target.value='';}});
  document.addEventListener('keydown',e=>{if(e.key==='Escape')$$('.modal-backdrop.open').forEach(x=>x.classList.remove('open'));});
  load(); setInterval(load,15000);
})();
