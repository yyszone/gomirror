(() => {
  'use strict';
  const $ = (s, root = document) => root.querySelector(s);
  const $$ = (s, root = document) => [...root.querySelectorAll(s)];
  const state = { devices: [], serial: '', info: null, ws: null, decoder: null, decoderCodec: '', fpsFrames: 0, fpsAt: 0, fpsTimer: 0, filePath: '/sdcard', rotation: 0, waitingKey: false, pointer: null, screenWidth: 0, screenHeight: 0, streamStarted: false, streamError: '', heartbeat: 0, adbAvailable: false, adbStatusAt: 0, adbStatus: null };
  const canvas = $('#screen-canvas');
  const ctx = canvas.getContext('2d', { alpha: false, desynchronized: true });

  function esc(v) { return String(v ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c])); }
  function toast(message, type = '') { const el = document.createElement('div'); el.className = `toast ${type}`; el.textContent = message; $('#toast-root').append(el); setTimeout(() => el.remove(), 3600); }
  async function api(path, options = {}) {
    const res = await fetch(path, { credentials: 'same-origin', ...options, headers: { ...(options.body instanceof FormData ? {} : {'Content-Type':'application/json'}), ...(options.headers || {}) } });
    const ct = res.headers.get('content-type') || '';
    if (res.status === 401) { showLogin('登录已过期，请重新输入访问令牌。'); throw new Error('未登录'); }
    if (!res.ok) {
      let msg = `请求失败 (${res.status})`;
      if (ct.includes('application/json')) { const j = await res.json().catch(() => ({})); msg = j.error || msg; }
      else { msg = await res.text().catch(() => msg) || msg; }
      throw new Error(msg);
    }
    if (ct.includes('application/json')) return res.json();
    return res;
  }
  function showLogin(message = '') { $('#app').classList.add('hidden'); $('#login').classList.remove('hidden'); $('#login-error').textContent = message; $('#token').focus(); }
  function showApp() { $('#login').classList.add('hidden'); $('#app').classList.remove('hidden'); loadDevices(); }
  async function checkAuth() { try { const r = await fetch('/api/auth', {credentials:'same-origin'}); const j = await r.json(); if (j.authenticated) showApp(); else showLogin(); } catch { showLogin('无法连接 gomirror 服务。'); } }
  $('#login-form').addEventListener('submit', async e => { e.preventDefault(); const btn = $('button', e.currentTarget); btn.disabled = true; try { await api('/api/login', { method:'POST', body:JSON.stringify({token:$('#token').value}) }); $('#token').value=''; showApp(); } catch(err) { $('#login-error').textContent = err.message; } finally { btn.disabled=false; } });
  $('#logout').addEventListener('click', async () => { try { await api('/api/logout',{method:'POST'}); } catch {} showLogin('已退出登录。'); });

  function showModal(id) { const el = document.getElementById(id); if (el) el.classList.remove('hidden'); }
  function hideModal(id) { const el = document.getElementById(id); if (el) el.classList.add('hidden'); }
  $$('[data-close-modal]').forEach(b => b.addEventListener('click', () => hideModal(b.dataset.closeModal)));
  $$('.modal').forEach(m => m.addEventListener('click', e => { if (e.target === m) m.classList.add('hidden'); }));

  let logsTimer = 0;
  async function loadLogs() {
    const list = $('#logs-list');
    if (!list) return;
    try {
      const r = await api('/api/logs?limit=500');
      const entries = r.entries || [];
      $('#logs-count').textContent = `${entries.length} 条记录`;
      list.innerHTML = entries.length ? entries.map(e => `<div class="log-row"><span class="log-time">${esc(new Date(e.time).toLocaleString())}</span><span class="log-level ${esc(e.level)}">${esc(e.level)}</span><span class="log-category">${esc(e.category)}</span><span class="log-message">${esc(e.message)}</span></div>`).join('') : '<div class="log-empty">暂无日志。连接设备或进行操作后，日志会显示在这里。</div>';
      list.scrollTop = list.scrollHeight;
    } catch (e) {
      list.innerHTML = `<div class="log-empty">读取日志失败：${esc(e.message)}</div>`;
    }
  }
  function startLogsAutoRefresh() {
    clearInterval(logsTimer);
    if ($('#logs-auto').checked) logsTimer = setInterval(() => { if (!$('#logs-modal').classList.contains('hidden')) loadLogs(); }, 2500);
  }
  $('#open-logs').addEventListener('click', () => { showModal('logs-modal'); loadLogs(); startLogsAutoRefresh(); });
  $('#logs-refresh').addEventListener('click', loadLogs);
  $('#logs-auto').addEventListener('change', startLogsAutoRefresh);
  $('#logs-clear').addEventListener('click', async () => {
    if (!confirm('确定清空 gomirror 运行日志吗？')) return;
    try { await api('/api/logs/clear', {method:'POST'}); await loadLogs(); toast('运行日志已清空','success'); }
    catch (e) { toast(`清空日志失败：${e.message}`,'error'); }
  });

  $('#open-security').addEventListener('click', () => { $('#token-change-error').textContent=''; $('#token-change-form').reset(); showModal('security-modal'); $('#current-token').focus(); });
  $('#token-change-form').addEventListener('submit', async e => {
    e.preventDefault();
    const currentToken = $('#current-token').value;
    const newToken = $('#new-token').value;
    const confirmToken = $('#confirm-token').value;
    const error = $('#token-change-error');
    const button = $('button[type="submit"]', e.currentTarget);
    error.textContent = '';
    if (newToken.length < 6) { error.textContent = '新令牌至少需要 6 个字符。'; return; }
    if (newToken !== confirmToken) { error.textContent = '两次输入的新令牌不一致。'; return; }
    button.disabled = true; button.textContent = '正在保存…';
    try {
      const r = await api('/api/auth/change-token', {method:'POST', body:JSON.stringify({currentToken,newToken})});
      hideModal('security-modal'); $('#token-change-form').reset(); toast(r.message || '登录令牌修改成功','success');
      if (!$('#logs-modal').classList.contains('hidden')) loadLogs();
    } catch (err) { error.textContent = err.message; toast(`修改登录令牌失败：${err.message}`,'error'); }
    finally { button.disabled = false; button.textContent = '保存新令牌'; }
  });

  function renderDevices() {
    const online = state.devices.filter(d => d.state === 'device').length;
    const wireless = state.devices.filter(d => d.state === 'device' && d.ip).length;
    $('#side-count').textContent = online;
    $('#online-label').textContent = `${online} 台在线`;
    $('#stat-total').textContent = state.devices.length;
    $('#stat-online').textContent = online;
    $('#stat-wireless').textContent = wireless;
    $('#adb-state').textContent = `${online} 台已授权`;
    $('#empty-state').classList.toggle('hidden', state.devices.length > 0);
    $('#device-grid').innerHTML = state.devices.map(d => {
      const good = d.state === 'device';
      const dot = good ? 'green' : d.state === 'unauthorized' ? 'amber' : 'red';
      const label = good ? '在线' : d.state === 'unauthorized' ? '待授权' : d.state;
      const title = d.model || d.device || d.serial;
      const address = d.ip ? `${d.ip} · 无线 ADB` : 'USB / 本地 ADB';
      const info1 = d.android ? `Android ${esc(d.android)}` : 'Android 信息待获取';
      const info2 = d.resolution ? esc(d.resolution) : '分辨率待获取';
      const battery = d.battery ? ` · ${esc(d.battery)}` : '';
      return `<article class="device-card"><div class="device-card-head"><div class="phone-glyph">▯</div><div class="device-title-wrap"><b title="${esc(title)}">${esc(title)}</b><small>${esc(address)}</small></div><div class="device-status"><i class="status-dot ${dot}"></i>${label}</div></div><div class="device-info"><div><small>系统版本</small><b>${info1}</b></div><div><small>屏幕分辨率</small><b>${info2}</b></div><div><small>设备地址</small><b>${esc(d.ip || d.serial)}</b></div><div><small>电量 / 标识</small><b>${battery || esc(d.transportId ? `transport ${d.transportId}` : d.product || 'ADB')}</b></div></div><div class="device-card-actions"><button class="primary" data-open="${esc(d.serial)}" ${good?'':'disabled'}>${good?'打开投屏控制':'等待设备授权'}</button><button class="mini-button" data-copy="${esc(d.serial)}" title="复制序列号">复制 ID</button></div></article>`;
    }).join('');
    $$('[data-open]').forEach(b => b.addEventListener('click', () => openDevice(b.dataset.open)));
    $$('[data-copy]').forEach(b => b.addEventListener('click', () => navigator.clipboard?.writeText(b.dataset.copy).then(()=>toast('设备标识已复制','success')).catch(()=>toast(b.dataset.copy))));
  }

  async function refreshADBStatus(force = false) {
    if (!force && state.adbStatus && Date.now() - state.adbStatusAt < 30000) return state.adbStatus;
    try {
      const r = await api('/api/adb/status');
      state.adbStatus = r; state.adbStatusAt = Date.now();
      state.adbAvailable = !!r.available;
      $('#adb-detail').textContent = r.available ? `${r.adb} 已就绪 · ${r.version || ''}` : `${r.error || 'ADB 不可用'} · ${r.hint || ''}`;
      $('#adb-state').textContent = r.available ? 'ADB 服务正常' : 'ADB 不可用';
      $('#adb-state').style.color = r.available ? '#34d399' : '#fb7185';
      return r;
    } catch (e) {
      state.adbAvailable = false; state.adbStatus = {available:false,error:e.message}; state.adbStatusAt = Date.now();
      $('#adb-detail').textContent = `无法检测 ADB：${e.message}`;
      $('#adb-state').textContent = 'ADB 检测失败';
      return {available:false,error:e.message};
    }
  }
  async function loadDevices() {
    const adbStatus = await refreshADBStatus();
    try {
      const r = await api('/api/devices'); state.devices = r.devices || []; renderDevices();
      if (!state.devices.length && adbStatus.available) $('#connect-message').textContent = 'ADB 已正常运行，但没有发现手机。请连接 USB 并确认调试授权，或填写无线调试地址。';
    } catch (e) {
      if (e.message !== '未登录') {
        $('#adb-state').textContent = '设备扫描失败';
        $('#connect-message').textContent = `扫描失败：${e.message}。先点击“启动 ADB 服务”，再重新扫描。`;
        $('#device-grid').innerHTML = '';
        $('#empty-state').classList.remove('hidden');
      }
    }
  }
  $('#refresh').addEventListener('click', loadDevices);
  $('#rescan').addEventListener('click', async () => { $('#rescan').textContent='扫描中…'; await loadDevices(); $('#rescan').textContent='⟳ 重新扫描'; });
  setInterval(() => { if (!$('#app').classList.contains('hidden') && $('#devices-page').classList.contains('active-page')) loadDevices(); }, 4000);

  $('#adb-refresh').addEventListener('click', async () => { await refreshADBStatus(true); await loadDevices(); });
  $('#adb-start').addEventListener('click', async () => {
    const b=$('#adb-start'); b.disabled=true; b.textContent='正在启动…';
    try { const r=await api('/api/adb/start',{method:'POST'}); $('#connect-message').textContent=r.message; toast(r.message,'success'); await loadDevices(); }
    catch(e) { $('#connect-message').textContent=`ADB 启动失败：${e.message}`; toast(e.message,'error'); }
    finally { b.disabled=false; b.textContent='启动 ADB 服务'; }
  });
  $('#pair-form').addEventListener('submit', async e => {
    e.preventDefault(); const address=$('#pair-address').value.trim(), code=$('#pair-code').value.trim();
    if(!address||!code){$('#connect-message').textContent='请输入无线调试页面显示的配对 IP:端口和配对码。';return;}
    const b=$('button[type="submit"]',e.currentTarget);b.disabled=true;b.textContent='配对中…';
    try { const r=await api('/api/pair',{method:'POST',body:JSON.stringify({address,code})}); $('#connect-message').textContent=r.message||r.output||'配对完成'; $('#pair-code').value=''; toast('无线调试配对成功','success'); await refreshADBStatus(); }
    catch(err){$('#connect-message').textContent=`配对失败：${err.message}`;toast(err.message,'error');}
    finally{b.disabled=false;b.textContent='配对';}
  });
  $('#connect-form').addEventListener('submit', async e => {
    e.preventDefault(); const address = $('#connect-address').value.trim(); if (!address) return;
    const msg = $('#connect-message'); msg.textContent = '正在执行 adb connect…';
    try { await api('/api/connect',{method:'POST',body:JSON.stringify({serial:address})}); msg.textContent='ADB 已执行连接，正在确认设备状态…'; await loadDevices(); $('#connect-address').value=''; const connected=state.devices.some(d=>d.serial===address&&d.state==='device'); if(connected){msg.textContent=`已连接手机：${address}`;toast('手机已连接','success');}else{msg.textContent=`连接命令已发送，但设备尚未出现在列表中。请确认 IP 和连接端口正确，手机与服务器网络互通，然后重新扫描。`;toast('尚未检测到手机，请检查无线调试连接端口','error');} }
    catch(err) { msg.textContent=`连接失败：${err.message}`; toast(err.message,'error'); }
  });

  function setPage(page) {
    $('#devices-page').classList.toggle('active-page', page === 'devices');
    $('#control-page').classList.toggle('active-page', page === 'control');
    $('#breadcrumb').textContent = page === 'devices' ? '设备总览' : '远程控制';
    $$('.nav-item').forEach(b => b.classList.toggle('active', b.dataset.page === page));
  }
  $('#back-devices').addEventListener('click', closeDevice);
  $('#stop-stream').addEventListener('click', closeDevice);

  async function openDevice(serial) {
    if (state.ws) stopStream(false);
    state.serial = serial; state.streamStarted=false; state.info=null; state.filePath='/sdcard'; state.rotation=0; state.screenWidth=0; state.screenHeight=0;
    const dev = state.devices.find(d => d.serial === serial);
    $('#device-title').textContent = dev?.model || serial;
    $('#device-meta').textContent = [dev?.ip || serial, dev?.android ? `Android ${dev.android}` : '', dev?.resolution || ''].filter(Boolean).join(' · ');
    $('#screen-placeholder').classList.remove('hidden'); $('#screen-placeholder b').textContent='正在启动 scrcpy 视频服务'; $('#screen-placeholder small').textContent='首次使用会自动下载并校验官方 scrcpy-server v5.0.1';
    canvas.style.display='none'; $('#stream-state').innerHTML='<i class="status-dot amber"></i>正在连接';
    setPage('control');
    connectStream(serial);
    loadFiles();
  }
  function closeDevice() { stopStream(true); state.serial=''; setPage('devices'); loadDevices(); }

  function connectStream(serial) {
    if (!('VideoDecoder' in window) || !('EncodedVideoChunk' in window)) {
      $('#screen-placeholder b').textContent='当前浏览器不支持 WebCodecs';
      $('#screen-placeholder small').textContent='请使用新版 Chrome / Edge，并通过 HTTPS 或 localhost 访问。';
      return;
    }
    if (!window.isSecureContext) {
      $('#screen-placeholder b').textContent='浏览器安全上下文不可用';
      $('#screen-placeholder small').textContent='WebCodecs 需要 HTTPS；通过 HTTPS 反向代理访问，或在本机使用 localhost。';
      return;
    }
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    const ws = new WebSocket(`${proto}//${location.host}/ws/stream?serial=${encodeURIComponent(serial)}`);
    ws.binaryType='arraybuffer'; state.ws=ws;
    ws.onopen=()=>{ $('#stream-state').innerHTML='<i class="status-dot amber"></i>已连接，等待视频'; clearInterval(state.heartbeat); state.heartbeat=setInterval(()=>{if(ws.readyState===WebSocket.OPEN)ws.send(JSON.stringify({type:'ping'}));},20000); };
    ws.onmessage=e=>{ if(e.data instanceof ArrayBuffer) processVideoPacket(new Uint8Array(e.data)); else if(typeof e.data==='string'){try{const m=JSON.parse(e.data);if(m.error){state.streamError=m.error;$('#screen-placeholder').classList.remove('hidden');$('#screen-placeholder b').textContent='投屏启动失败';$('#screen-placeholder small').textContent=m.error;toast(m.error,'error');if(!$('#logs-modal').classList.contains('hidden'))loadLogs();}if(m.type==='clipboard'){ $('#device-text').value=m.text||''; toast('已读取手机剪贴板','success'); }if(m.type==='clipboard-ack')toast('剪贴板已同步到手机','success');}catch{}} };
    ws.onerror=()=>{ $('#screen-placeholder').classList.remove('hidden'); $('#screen-placeholder b').textContent='视频连接异常'; $('#screen-placeholder small').textContent='WebSocket 连接中断。查看右上角“运行日志”获取 ADB 与 scrcpy-server 的完整错误。'; };
    ws.onclose=e=>{ clearInterval(state.heartbeat); if(state.ws===ws){ state.ws=null; closeDecoder(); if(state.serial){ $('#stream-state').innerHTML='<i class="status-dot red"></i>投屏已断开'; const detail=state.streamError||e.reason; if(detail) { $('#screen-placeholder').classList.remove('hidden'); $('#screen-placeholder b').textContent='投屏启动失败'; $('#screen-placeholder small').textContent=detail; if(!state.streamError)toast(detail,'error'); } if(!$('#logs-modal').classList.contains('hidden'))loadLogs(); }} };
    state.fpsFrames=0; state.fpsAt=performance.now(); clearInterval(state.fpsTimer); state.fpsTimer=setInterval(()=>{const now=performance.now();const secs=(now-state.fpsAt)/1000;const fps=secs>0?Math.round(state.fpsFrames/secs):0;$('#screen-fps').textContent=`${fps} FPS`;state.fpsFrames=0;state.fpsAt=now;},1000);
  }

  function closeDecoder() { try { state.decoder?.close(); } catch {} state.decoder=null; state.decoderCodec=''; state.waitingKey=false; }
  function parseNALUnits(data) {
    const starts=[];
    for(let i=0;i<data.length-3;) {
      if(data[i]===0&&data[i+1]===0&&data[i+2]===1){starts.push({i,n:3});i+=3;continue;}
      if(i<data.length-4&&data[i]===0&&data[i+1]===0&&data[i+2]===0&&data[i+3]===1){starts.push({i,n:4});i+=4;continue;}
      i++;
    }
    if(!starts.length) return data.length ? [data] : [];
    const out=[];
    for(let j=0;j<starts.length;j++){const begin=starts[j].i+starts[j].n;let end=j+1<starts.length?starts[j+1].i:data.length;while(end>begin&&data[end-1]===0)end--;if(end>begin)out.push(data.subarray(begin,end));}
    return out;
  }
  function buildAvcC(configPacket) {
    const nals=parseNALUnits(configPacket); const sps=nals.find(n=>(n[0]&31)===7); const pps=nals.find(n=>(n[0]&31)===8);
    if(!sps||!pps||sps.length<4)return null;
    const out=new Uint8Array(11+sps.length+pps.length);
    let p=0;out[p++]=1;out[p++]=sps[1];out[p++]=sps[2];out[p++]=sps[3];out[p++]=0xff;out[p++]=0xe1;
    out[p++]=(sps.length>>8)&255;out[p++]=sps.length&255;out.set(sps,p);p+=sps.length;
    out[p++]=1;out[p++]=(pps.length>>8)&255;out[p++]=pps.length&255;out.set(pps,p);
    const codec='avc1.'+[sps[1],sps[2],sps[3]].map(v=>v.toString(16).padStart(2,'0')).join('');
    return {description:out,codec};
  }
  function toAVCC(data) {
    const nals=parseNALUnits(data); if(!nals.length)return data;
    let total=0;for(const n of nals)total+=4+n.length;
    const out=new Uint8Array(total);let p=0;
    for(const n of nals){const l=n.length;out[p++]=(l>>>24)&255;out[p++]=(l>>>16)&255;out[p++]=(l>>>8)&255;out[p++]=l&255;out.set(n,p);p+=l.length;}
    return out;
  }
  async function configureDecoder(cfg) {
    closeDecoder();
    const support=await VideoDecoder.isConfigSupported({codec:cfg.codec,description:cfg.description, optimizeForLatency:true, hardwareAcceleration:'prefer-hardware'});
    if(!support.supported)throw new Error(`浏览器解码器不支持 ${cfg.codec}`);
    const decoder=new VideoDecoder({
      output(frame){
        try {
          if(canvas.width!==frame.displayWidth||canvas.height!==frame.displayHeight){canvas.width=frame.displayWidth;canvas.height=frame.displayHeight;$('#screen-resolution').textContent=`${frame.displayWidth} × ${frame.displayHeight}`;}
          ctx.drawImage(frame,0,0,canvas.width,canvas.height);state.fpsFrames++;
          $('#screen-placeholder').classList.add('hidden');canvas.style.display='block';$('#stream-state').innerHTML='<i class="status-dot green"></i>实时投屏中';
        } finally { frame.close(); }
      },
      error(err){toast(`视频解码错误：${err.message}`,'error');}
    });
    decoder.configure(support.config);state.decoder=decoder;state.decoderCodec=cfg.codec;state.waitingKey=true;
  }
  async function processVideoPacket(packet) {
    if(packet.length<13)return;
    const flags=packet[0], config=(flags&1)!==0, key=(flags&2)!==0, session=(flags&4)!==0;
    const dv=new DataView(packet.buffer,packet.byteOffset,packet.byteLength);
    const timestamp=Number(dv.getBigUint64(1,false));const size=dv.getUint32(9,false);
    if(size===0||size>packet.length-13)return;
    const payload=packet.subarray(13,13+size);
    if(session){const sd=new DataView(payload.buffer,payload.byteOffset,payload.byteLength);state.screenWidth=sd.getUint32(0,false);state.screenHeight=sd.getUint32(4,false);$('#screen-resolution').textContent=`${state.screenWidth} × ${state.screenHeight}`;return;}
    if(config){
      try { const cfg=buildAvcC(payload);if(!cfg){toast('无法解析 H.264 SPS/PPS 配置包','error');return;}await configureDecoder(cfg); }
      catch(e){toast(e.message,'error');}
      return;
    }
    if(!state.decoder||state.decoder.state!=='configured')return;
    if(state.waitingKey&&!key)return;
    if(key)state.waitingKey=false;
    // Keep the decoder queue short. H.264 delta frames depend on earlier
    // reference frames, so when overloaded we resume at the next keyframe
    // rather than feeding the decoder a broken reference chain.
    if(state.decoder.decodeQueueSize>6){state.waitingKey=true;return;}
    try { state.decoder.decode(new EncodedVideoChunk({type:key?'key':'delta',timestamp:Number.isFinite(timestamp)?timestamp:0,data:toAVCC(payload)})); }
    catch(e){ if(key)state.waitingKey=false; else state.waitingKey=true; }
  }
  function stopStream(clearSerial=true) { clearInterval(state.heartbeat); if(state.ws){const w=state.ws;state.ws=null;try{w.close(1000,'user closed');}catch{}}closeDecoder();clearInterval(state.fpsTimer);$('#screen-placeholder').classList.remove('hidden');canvas.style.display='none';if(clearSerial)state.serial=''; }

  function sendControl(command) { if(!state.ws || state.ws.readyState!==WebSocket.OPEN){toast('控制通道尚未连接','error');return false;} state.ws.send(JSON.stringify(command));return true; }
  async function control(action, extra={}) {
    if(!state.serial)return;
    const quick=['home','back','recent','power','volume_up','volume_down','wake','sleep'];
    if(quick.includes(action)){sendControl({type:'button',action});return;}
    if(action==='rotate'){state.rotation=(state.rotation+1)%4;sendControl({type:'panel',action:'rotate'});return;}
    if(action==='text'){sendControl({type:'text',text:extra.text||''});return;}
    if(action==='key'){sendControl({type:'key',action:'down',key:extra.key});sendControl({type:'key',action:'up',key:extra.key});return;}
    try { await api('/api/control',{method:'POST',body:JSON.stringify({serial:state.serial,action,...extra})}); } catch(e){toast(e.message,'error');}
  }
  $$('[data-action]').forEach(b=>b.addEventListener('click',()=>control(b.dataset.action)));
  $$('[data-panel]').forEach(b=>b.addEventListener('click',()=>sendControl({type:'panel',action:b.dataset.panel})));
  $('#screen-wrap').addEventListener('dblclick',()=>$('#screen-fullscreen').click());
  $('#screen-rotate').addEventListener('click',()=>control('rotate'));
  $('#screen-fullscreen').addEventListener('click',()=>{const el=$('#screen-wrap');if(!document.fullscreenElement)el.requestFullscreen?.();else document.exitFullscreen?.();});
  $('#screen-shot').addEventListener('click',async()=>{try{const res=await fetch(`/api/screenshot?serial=${encodeURIComponent(state.serial)}`,{credentials:'same-origin'});if(!res.ok)throw new Error(await res.text());const blob=await res.blob();downloadBlob(blob,`screenshot-${Date.now()}.png`);toast('截图已保存','success');}catch(e){toast(e.message,'error');}});
  $('#send-text').addEventListener('click',async()=>{const input=$('#device-text');if(!input.value)return;await control('text',{text:input.value});input.value='';});
  $('#device-text').addEventListener('keydown',e=>{if(e.key==='Enter'){e.preventDefault();$('#send-text').click();}});
  $('#clipboard-get').addEventListener('click',()=>sendControl({type:'clipboard-get'}));
  $('#clipboard-set').addEventListener('click',async()=>{try{const text=await navigator.clipboard.readText();sendControl({type:'clipboard-set',text});}catch(e){toast(`读取电脑剪贴板失败：${e.message||'请确认浏览器剪贴板权限'}`,'error');}});
  $('#show-touches').addEventListener('click',e=>{const enabled=e.currentTarget.dataset.enabled!=='1';e.currentTarget.dataset.enabled=enabled?'1':'0';e.currentTarget.textContent=enabled?'隐藏触点':'显示触点';control('show_touches',{enabled});});
  $('#stay-awake').addEventListener('click',e=>{const enabled=e.currentTarget.dataset.enabled!=='1';e.currentTarget.dataset.enabled=enabled?'1':'0';e.currentTarget.textContent=enabled?'取消保持亮屏':'保持亮屏';control('stay_awake',{enabled});});

  function canvasPoint(e){const r=canvas.getBoundingClientRect();const w=state.screenWidth||canvas.width;const h=state.screenHeight||canvas.height;return {x:Math.max(0,Math.min(w-1,Math.round((e.clientX-r.left)/r.width*w))),y:Math.max(0,Math.min(h-1,Math.round((e.clientY-r.top)/r.height*h))),width:w,height:h};}
  canvas.addEventListener('pointerdown',e=>{
    if(!canvas.width||!canvas.height||!state.ws||state.ws.readyState!==WebSocket.OPEN)return;
    canvas.focus();
    try{canvas.setPointerCapture(e.pointerId);}catch{}
    if(e.button===2){sendControl({type:'button',action:'back'});e.preventDefault();return;}
    if(e.button===1){sendControl({type:'button',action:'home'});e.preventDefault();return;}
    const p=canvasPoint(e);
    if(sendControl({type:'touch',action:'down',...p}))state.pointer={...p,id:e.pointerId};
    e.preventDefault();
  });
  canvas.addEventListener('pointermove',e=>{
    if(!state.pointer||state.pointer.id!==e.pointerId)return;
    // Browsers may coalesce high-rate pen/touch events. Forward the newest
    // sample so swipes remain smooth without flooding the WebSocket.
    const samples=e.getCoalescedEvents?e.getCoalescedEvents():[e];
    const sample=samples[samples.length-1]||e;
    const p=canvasPoint(sample);
    if(Math.abs(p.x-state.pointer.x)+Math.abs(p.y-state.pointer.y)<1)return;
    if(sendControl({type:'touch',action:'move',...p}))state.pointer={...p,id:e.pointerId};
    e.preventDefault();
  });
  function finishPointer(e,action='up'){
    if(!state.pointer||state.pointer.id!==e.pointerId)return;
    const p=canvasPoint(e);
    sendControl({type:'touch',action,...p});
    state.pointer=null;
    try{if(canvas.hasPointerCapture(e.pointerId))canvas.releasePointerCapture(e.pointerId);}catch{}
    e.preventDefault();
  }
  canvas.addEventListener('pointerup',e=>finishPointer(e,'up'));
  canvas.addEventListener('pointercancel',e=>finishPointer(e,'cancel'));
  canvas.addEventListener('lostpointercapture',e=>{if(state.pointer&&state.pointer.id===e.pointerId){sendControl({type:'touch',action:'cancel',...state.pointer});state.pointer=null;}});
  canvas.addEventListener('contextmenu',e=>e.preventDefault());
  canvas.addEventListener('wheel',e=>{e.preventDefault();const p=canvasPoint(e);sendControl({type:'scroll',...p,hScroll:e.deltaX/120,vScroll:e.deltaY/120});},{passive:false});
  document.addEventListener('keydown',e=>{if(!state.serial||!$('#control-page').classList.contains('active-page'))return;const active=document.activeElement;if(active&&['INPUT','TEXTAREA','BUTTON'].includes(active.tagName)&&active!==canvas)return;if(e.metaKey && !['c','v','x','a','z'].includes(e.key.toLowerCase()))return;if(e.altKey&&!e.ctrlKey)return;const ignore=['F5','F12'];if(ignore.includes(e.key))return;if(isRemoteKey(e.key)){e.preventDefault();sendControl({type:'key',action:'down',key:e.key,metaState:(e.shiftKey?1:0)|(e.altKey?2:0)|(e.ctrlKey?4096:0)|(e.metaKey?65536:0)});}});
  document.addEventListener('keyup',e=>{if(!state.serial||!$('#control-page').classList.contains('active-page'))return;const active=document.activeElement;if(active&&['INPUT','TEXTAREA','BUTTON'].includes(active.tagName)&&active!==canvas)return;if(e.metaKey && !['c','v','x','a','z'].includes(e.key.toLowerCase()))return;if(e.altKey&&!e.ctrlKey)return;if(isRemoteKey(e.key)){e.preventDefault();sendControl({type:'key',action:'up',key:e.key,metaState:(e.shiftKey?1:0)|(e.altKey?2:0)|(e.ctrlKey?4096:0)|(e.metaKey?65536:0)});}});
  function isRemoteKey(k){return ['Enter','Backspace','Escape','Tab',' ','ArrowUp','ArrowDown','ArrowLeft','ArrowRight','Home','End','PageUp','PageDown','Delete','Shift','Control','Alt'].includes(k)||k.length===1;}

  $$('.tool-tab').forEach(b=>b.addEventListener('click',()=>{ $$('.tool-tab').forEach(x=>x.classList.toggle('active',x===b)); $$('.tool-panel').forEach(x=>x.classList.toggle('active',x.id===`panel-${b.dataset.tab}`)); if(b.dataset.tab==='apps')loadApps(); if(b.dataset.tab==='files')loadFiles(); }));
  async function loadFiles(path=state.filePath){state.filePath=path;$('#file-path').textContent=path;$('#file-list').innerHTML='<div class="panel-empty">正在读取…</div>';try{const r=await api(`/api/files?serial=${encodeURIComponent(state.serial)}&path=${encodeURIComponent(path)}`);$('#file-list').innerHTML=(r.entries||[]).map(f=>`<div class="file-row"><div class="file-icon">${f.type==='dir'?'▰':'▤'}</div><div class="file-name" title="${esc(f.path)}">${esc(f.name)}</div>${f.type==='dir'?`<button class="file-action" data-enter="${esc(f.path)}">打开</button>`:`<button class="file-action" data-download="${esc(f.path)}">下载</button>`}</div>`).join('')||'<div class="panel-empty">此目录为空</div>';$$('[data-enter]').forEach(b=>b.onclick=()=>loadFiles(b.dataset.enter));$$('[data-download]').forEach(b=>b.onclick=()=>downloadRemote(b.dataset.download));}catch(e){$('#file-list').innerHTML=`<div class="panel-empty">${esc(e.message)}</div>`;}}
  $('#file-refresh').addEventListener('click',()=>loadFiles());
  $('#file-up').addEventListener('click',()=>{const up=state.filePath.replace(/\/$/,'').split('/').slice(0,-1).join('/')||'/';loadFiles(up);});
  $('#file-upload').addEventListener('change',async e=>{const file=e.target.files[0];if(!file)return;const fd=new FormData();fd.append('serial',state.serial);fd.append('path',state.filePath);fd.append('file',file);try{await api('/api/file/upload',{method:'POST',body:fd});toast('文件已上传','success');loadFiles();}catch(err){toast(err.message,'error');}e.target.value='';});
  async function downloadRemote(path){try{const res=await fetch(`/api/file/download?serial=${encodeURIComponent(state.serial)}&path=${encodeURIComponent(path)}`,{credentials:'same-origin'});if(!res.ok)throw new Error(await res.text());const blob=await res.blob();downloadBlob(blob,path.split('/').pop()||'download.bin');}catch(e){toast(e.message,'error');}}
  function downloadBlob(blob,name){const a=document.createElement('a');const url=URL.createObjectURL(blob);a.href=url;a.download=name;document.body.append(a);a.click();a.remove();setTimeout(()=>URL.revokeObjectURL(url),1000);}
  async function loadApps(){ $('#app-list').innerHTML='<div class="panel-empty">正在读取应用列表…</div>';try{const r=await api(`/api/apps?serial=${encodeURIComponent(state.serial)}`);$('#app-list').innerHTML=(r.apps||[]).map(p=>`<div class="app-row"><div class="app-package" title="${esc(p)}">${esc(p)}</div><button class="file-action" data-launch="${esc(p)}">启动</button></div>`).join('')||'<div class="panel-empty">没有发现第三方应用</div>';$$('[data-launch]').forEach(b=>b.onclick=async()=>{try{await api('/api/app/launch',{method:'POST',body:JSON.stringify({serial:state.serial,package:b.dataset.launch})});toast('启动命令已发送','success');}catch(e){toast(e.message,'error');}});}catch(e){$('#app-list').innerHTML=`<div class="panel-empty">${esc(e.message)}</div>`;}}
  $('#apps-refresh').addEventListener('click',loadApps);
  $('#apk-install').addEventListener('change',async e=>{const file=e.target.files[0];if(!file)return;const fd=new FormData();fd.append('serial',state.serial);fd.append('file',file);toast(`正在安装 ${file.name}…`);try{const r=await api('/api/apk/install',{method:'POST',body:fd});toast(r.message||'APK 安装完成','success');loadApps();}catch(err){toast(err.message,'error');}e.target.value='';});
  $('#shell-form').addEventListener('submit',async e=>{e.preventDefault();const input=$('#shell-command');const command=input.value.trim();if(!command)return;const out=$('#shell-output');out.textContent+=`\n\n$ ${command}\n执行中…`;out.scrollTop=out.scrollHeight;input.value='';try{const r=await api('/api/shell',{method:'POST',body:JSON.stringify({serial:state.serial,command})});out.textContent=out.textContent.replace('执行中…',r.output||'(命令执行完成，无输出)');}catch(err){out.textContent=out.textContent.replace('执行中…',`错误：${err.message}`);}out.scrollTop=out.scrollHeight;});

  (async()=>{try{const v=await fetch('/api/version').then(r=>r.json());$('#version').textContent=`v${v.version}`;$('#footer-version').textContent=`v${v.version} · ${v.gitHash}`;$('#build-date').textContent=v.buildDate||'Go backend';$('#server-address').textContent=location.host;}catch{}checkAuth();})();
})();
