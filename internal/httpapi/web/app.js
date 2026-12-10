(() => {
  'use strict';
  const $ = (s, root = document) => root.querySelector(s);
  const $$ = (s, root = document) => [...root.querySelectorAll(s)];
  const CLIENT_BUILD_VERSION = '__GOMIRROR_VERSION__';
  function deviceIPFromPath(pathname = location.pathname) {
    const raw = String(pathname || '').replace(/^\/+|\/+$/g, '');
    if (!raw || raw.includes('/')) return '';
    let value = raw;
    try { value = decodeURIComponent(raw); } catch { return ''; }
    value = value.replace(/^\[|\]$/g, '').trim();
    return /^[0-9a-fA-F:.%]+$/.test(value) ? value : '';
  }
  function serialHost(serial) {
    const value = String(serial || '').trim();
    if (value.startsWith('[')) {
      const end = value.indexOf(']');
      return end > 0 ? value.slice(1, end) : value;
    }
    const first = value.indexOf(':'), last = value.lastIndexOf(':');
    return first >= 0 && first === last ? value.slice(0, last) : value;
  }
  const initialDeviceIP = deviceIPFromPath();
  const savedProfile = (() => { try { const v = localStorage.getItem('gomirror_stream_profile'); return ['auto','low','smooth','balanced','quality'].includes(v) ? v : 'auto'; } catch { return 'auto'; } })();
  const state = { routeIP: initialDeviceIP, routeAutoOpenPending: !!initialDeviceIP, streamProfile: savedProfile, lastRateBytes: 0, devices: [], serial: '', info: null, ws: null, decoder: null, decoderCodec: '', msePlayer: null, decodeMode: 'auto', fpsFrames: 0, receivedFrames: 0, receivedBytes: 0, receivedKeys: 0, fpsAt: 0, fpsTimer: 0, videoFrameCallback: 0, lastClientDiag: 0, controlSeq: 0, lastControlAck: 0, serverVersion: '', lastWaitingDiag: 0, lastPlayingDiag: 0, filePath: '/sdcard', rotation: 0, waitingKey: false, pointer: null, screenWidth: 0, screenHeight: 0, streamStarted: false, streamError: '', heartbeat: 0, adbAvailable: false, adbStatusAt: 0, adbStatus: null, pendingFrame: null, renderScheduled: false, pendingTouchMove: null, touchMoveRAF: 0, droppedTouchMoves: 0, lastMoveDropDiag: 0, reconnectTimer: 0, reconnectAttempts: 0, manualStop: true, clipboardAuto: (()=>{try{return localStorage.getItem('gomirror_clipboard_auto')==='1';}catch{return false;}})(), clipboardPollTimer: 0, clipboardLastPhone: '', clipboardLastComputer: '', clipboardWriteAt: 0, clipboardErrorShown: false, clipboardPolling: false, pressedKeys: new Set(), audioDecoder: null, audioConfig: null, audioContext: null, audioNextTime: 0, audioEnabled: false, audioMode: 'webcodecs', audioSources: new Set(), recordingId: '', recordingSerial: '', recordingPollTimer: 0 };
  state.audioStats = {
    packets: 0,
    bytes: 0,
    audioGain: null,
  };
  const canvas = $('#screen-canvas');
  const video = $('#screen-video');
  const inputLayer = $('#screen-input-layer');
  const screenWrap = $('#screen-wrap');
  function updateScreenAspect(width, height) {
    const w = Number(width), h = Number(height);
    if (w > 0 && h > 0) screenWrap.style.setProperty('--screen-ratio', String(w / h));
  }
  video.controls = false;
  video.addEventListener('click', () => { if (state.msePlayer && video.paused) video.play().catch(() => {}); });
  const ctx = canvas.getContext('2d', { alpha: false, desynchronized: true });
  const secureOverlay = $('#secure-screen-overlay');
  const secureProbeCanvas = typeof OffscreenCanvas === 'function' ? new OffscreenCanvas(20, 32) : Object.assign(document.createElement('canvas'), {width:20, height:32});
  const secureProbeCtx = secureProbeCanvas.getContext('2d', {willReadFrequently:true});
  Object.assign(state, {secureProbeTimer:0, secureProbeSource:null, secureDarkSamples:0, secureClearSamples:0, secureOverlayDismissed:false, secureOverlayActive:false, secureLastDiag:0});
  $('#secure-screen-dismiss')?.addEventListener('click', () => {
    state.secureOverlayDismissed = true;
    secureOverlay?.classList.add('hidden');
  });
  function resetSecureScreenMonitor() {
    clearInterval(state.secureProbeTimer); state.secureProbeTimer = 0;
    state.secureProbeSource = null; state.secureDarkSamples = 0; state.secureClearSamples = 0;
    state.secureOverlayDismissed = false; state.secureOverlayActive = false;
    secureOverlay?.classList.add('hidden');
  }
  function startSecureScreenMonitor(source) {
    if (state.secureProbeTimer && state.secureProbeSource === source) return;
    clearInterval(state.secureProbeTimer);
    state.secureProbeSource = source;
    state.secureDarkSamples = 0; state.secureClearSamples = 0;
    state.secureProbeTimer = setInterval(() => {
      const target = state.secureProbeSource === 'video' ? video : canvas;
      if (!secureProbeCtx || !target) return;
      if (state.secureProbeSource === 'video' && (video.readyState < 2 || video.videoWidth < 2)) return;
      if (state.secureProbeSource === 'canvas' && (!canvas.width || !canvas.height)) return;
      try {
        secureProbeCtx.drawImage(target, 0, 0, 20, 32);
        const pixels = secureProbeCtx.getImageData(0, 0, 20, 32).data;
        const analysis = window.GomirrorPrivacyScreen?.analyzeRGBA(pixels);
        if (!analysis) throw new Error('安全画面检测模块未加载');
        const {meanLuma:mean,darkRatio,maxChannel} = analysis;
        // Only classify a nearly uniform, persistently black decoded image.
        // This is a heuristic, not proof of FLAG_SECURE (the device may be asleep or an app may display black).
        const looksProtected = analysis.isBlack;
        if (looksProtected) {
          state.secureDarkSamples++;
          state.secureClearSamples=0;
          if (state.secureDarkSamples >= 3 && !state.secureOverlayDismissed && !state.secureOverlayActive) {
            state.secureOverlayActive=true;
            secureOverlay?.classList.remove('hidden');
            if (performance.now()-state.secureLastDiag>10000) {
              state.secureLastDiag=performance.now();
              sendClientDiag('warn', `连续检测到近乎纯黑的视频画面（3 次采样，meanLuma=${mean.toFixed(1)} darkRatio=${darkRatio.toFixed(3)} maxChannel=${maxChannel}）。这可能是 Android 安全显示保护，也可能是息屏/应用黑屏；未读取控件树或受保护文字。`);
            }
          }
        } else {
          state.secureDarkSamples=0;
          state.secureClearSamples++;
          if (state.secureClearSamples>=2 && state.secureOverlayActive) {
            state.secureOverlayActive=false;
            secureOverlay?.classList.add('hidden');
          }
        }
      } catch (error) {
        clearInterval(state.secureProbeTimer); state.secureProbeTimer=0;
        sendClientDiag('warn', `安全黑帧探测不可用，已关闭轻量采样：${error.message}`);
      }
    }, 1000);
  }

  function esc(v) { return String(v ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c])); }
  function toast(message, type = '') { const el = document.createElement('div'); el.className = `toast ${type}`; el.textContent = message; $('#toast-root').append(el); setTimeout(() => el.remove(), 3600); }
  function sendClientDiag(level, message) {
    const ws = state.ws;
    if (!ws || ws.readyState !== WebSocket.OPEN) return false;
    try { ws.send(JSON.stringify({type:'diag', level, text:String(message).slice(0,500)})); return true; } catch { return false; }
  }
  async function api(path, options = {}) {
    const res = await fetch(path, { credentials: 'same-origin', ...options, headers: { ...(options.body instanceof FormData ? {} : {'Content-Type':'application/json'}), ...(options.headers || {}) } });
    const ct = res.headers.get('content-type') || '';
    if (res.status === 401 && path !== '/api/login') { showLogin('登录会话无效或已过期，请重新登录。'); }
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
  $('#login-form').addEventListener('submit', async e => { e.preventDefault(); const btn = $('button', e.currentTarget); const token = $('#token').value; btn.disabled = true; $('#login-error').textContent = '正在验证令牌…'; try { await api('/api/login', { method:'POST', body:JSON.stringify({token}) }); const check = await fetch('/api/auth', {credentials:'same-origin', cache:'no-store'}); const auth = await check.json().catch(() => ({})); if (!check.ok || !auth.authenticated) throw new Error('令牌验证成功，但浏览器没有保存登录 Cookie。请确认访问地址与反向代理域名一致，并检查浏览器 Cookie 设置。'); $('#token').value=''; showApp(); } catch(err) { $('#login-error').textContent = err.message || '登录失败，请检查服务端日志。'; } finally { btn.disabled=false; } });
  $('#logout').addEventListener('click', async () => { try { await api('/api/logout',{method:'POST'}); } catch {} showLogin('已退出登录。'); });
  $('#logout-mobile')?.addEventListener('click', async () => { try { await api('/api/logout',{method:'POST'}); } catch {} showLogin('已退出登录。'); });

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
    $$('[data-copy]').forEach(b => b.addEventListener('click', async () => {try{const api=navigator.clipboard;if(!window.isSecureContext||!api||typeof api.writeText!=='function')throw new Error('Clipboard API 不可用');await api.writeText(b.dataset.copy);toast('设备标识已复制','success');}catch{toast(`设备标识：${b.dataset.copy}`);}}));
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
  function deviceForRouteIP(ip) {
    const wanted = String(ip || '').replace(/^\[|\]$/g, '').toLowerCase();
    return state.devices.find(d => {
      if (d.state !== 'device') return false;
      const candidates = [d.ip, serialHost(d.serial)].filter(Boolean);
      return candidates.some(value => String(value).replace(/^\[|\]$/g, '').toLowerCase() === wanted);
    });
  }
  function applyDeviceRoute() {
    if (!state.routeAutoOpenPending || !state.routeIP) return;
    const device = deviceForRouteIP(state.routeIP);
    state.routeAutoOpenPending = false;
    if (!device) {
      setPage('devices');
      toast(`地址 ${state.routeIP} 当前没有在线且已授权的设备，请检查 ADB 或重新扫描。`, 'error');
      return;
    }
    openDevice(device.serial, {syncRoute:false});
  }
  function syncDeviceURL(serial) {
    const device = state.devices.find(d => d.serial === serial);
    const ip = device?.ip || serialHost(serial);
    const target = ip && deviceIPFromPath(`/${encodeURIComponent(ip)}`) ? `/${encodeURIComponent(ip)}` : '/';
    if (location.pathname !== target) history.pushState({gomirrorDevice:ip || ''}, '', target);
    state.routeIP = ip || '';
  }

  async function loadDevices() {
    const adbStatus = await refreshADBStatus();
    try {
      const r = await api('/api/devices'); state.devices = r.devices || []; renderDevices();
      if (state.routeAutoOpenPending) applyDeviceRoute();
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
  const profileSelect = $('#stream-profile');
  if (profileSelect) {
    profileSelect.value = state.streamProfile;
    profileSelect.addEventListener('change', () => {
      const next = ['auto','low','smooth','balanced','quality'].includes(profileSelect.value) ? profileSelect.value : 'auto';
      if (next === state.streamProfile) return;
      state.streamProfile = next;
      try { localStorage.setItem('gomirror_stream_profile', next); } catch {}
      const labels = {auto:'自动（网络自适应）',low:'极限省流',smooth:'流畅优先',balanced:'均衡',quality:'画质优先'};
      if (state.serial && state.ws && state.ws.readyState === WebSocket.OPEN) {
        toast(`正在为所有浏览器切换${labels[next]}`);
        $('#screen-placeholder').classList.remove('hidden');
        $('#screen-placeholder b').textContent = `正在切换${labels[next]}`;
        $('#screen-placeholder small').textContent = '这是设备级共享画质设置，切换会同步影响所有正在观看此手机的浏览器。';
        sendControl({type:'profile', profile:next});
      } else {
        toast(`已保存${labels[next]}，下次连接时生效`,'success');
      }
    });
  }

  async function openDevice(serial, options = {}) {
    resetSecureScreenMonitor();
    stopClipboardPolling();
    releaseRemoteKeys();
    if (state.ws) stopStream(false);
    clearTimeout(state.reconnectTimer); state.reconnectTimer=0; state.reconnectAttempts=0; state.manualStop=false;
    state.serial = serial; state.streamStarted=false; state.info=null; state.filePath='/sdcard'; state.rotation=0; state.screenWidth=0; state.screenHeight=0;
    const dev = state.devices.find(d => d.serial === serial);
    $('#device-title').textContent = dev?.model || serial;
    $('#device-meta').textContent = [dev?.ip || serial, dev?.android ? `Android ${dev.android}` : '', dev?.resolution || ''].filter(Boolean).join(' · ');
    $('#screen-placeholder').classList.remove('hidden'); $('#screen-placeholder b').textContent='正在启动 scrcpy 视频服务'; $('#screen-placeholder small').textContent='正在准备内置/自定义 scrcpy-server v5.0.1';
    canvas.style.display='none'; video.style.display='none'; inputLayer.style.display='none'; $('#stream-state').innerHTML='<i class="status-dot amber"></i>正在连接';
    setPage('control');
    if (options.syncRoute !== false) syncDeviceURL(serial);
    connectStream(serial);
    loadFiles();
    loadRecordings();
    $('#recording-list')?.addEventListener('click', async e => {
      const button = e.target.closest('[data-recording-id]');
      if (!button) return;

      const id = button.dataset.recordingId;

      if (!confirm('确定删除这段录屏吗？删除后无法恢复。')) {
        return;
      }

      button.disabled = true;

      try {
        await api('/api/recording/delete', {
          method: 'POST',
          body: JSON.stringify({ id })
        });

        toast('录屏已删除', 'success');
        await loadRecordings();

      } catch (err) {
        button.disabled = false;
        toast(`删除失败：${err.message}`, 'error');
      }
    });

  }
  function closeDevice(options = {}) {
    stopClipboardPolling();
    releaseRemoteKeys();
    stopStream(true);
    state.serial='';
    if (options.syncRoute !== false && location.pathname !== '/') history.pushState({}, '', '/');
    state.routeIP=''; state.routeAutoOpenPending=false;
    setPage('devices'); loadDevices();
  }
  window.addEventListener('popstate', () => {
    const ip = deviceIPFromPath();
    if (ip) {
      state.routeIP = ip;
      state.routeAutoOpenPending = true;
      if (state.devices.length) applyDeviceRoute(); else loadDevices();
      return;
    }
    if (state.serial || $('#control-page').classList.contains('active-page')) closeDevice({syncRoute:false});
  });

  function scheduleStreamReconnect(serial, closeEvent) {
    if (state.manualStop || state.serial !== serial || !$('#control-page').classList.contains('active-page')) return;
    const retryable = closeEvent && [1001, 1006, 1011].includes(closeEvent.code);
    if (!retryable || state.streamError) return;
    // Keep retrying indefinitely. Exponential backoff is capped at 30s and
    // jitter prevents many tabs from reconnecting in lockstep after an outage.
    const baseDelay = Math.min(30000, 1000 * (2 ** Math.min(state.reconnectAttempts, 5)));
    const delay = Math.round(baseDelay * (0.8 + Math.random() * 0.4));
    state.reconnectAttempts++;
    $('#stream-state').innerHTML=`<i class="status-dot amber"></i>${Math.ceil(delay/1000)} 秒后自动重连`;
    $('#screen-placeholder').classList.remove('hidden');
    $('#screen-placeholder b').textContent='网络连接中断，正在恢复投屏';
    $('#screen-placeholder small').textContent=`第 ${state.reconnectAttempts} 次重连；间隔会逐步增加，旧画面已清除，避免误以为仍在实时更新。`;
    state.reconnectTimer=setTimeout(()=>{
      state.reconnectTimer=0;
      if (!state.manualStop && state.serial===serial) connectStream(serial);
    },delay);
  }

  function connectStream(serial) {
    if (state.manualStop || state.serial !== serial) return;
    state.streamError='';
    if (!state.serverVersion || state.serverVersion !== CLIENT_BUILD_VERSION) {
      const found=state.serverVersion || '未知';
      const message=`前端与服务端版本不一致（前端 ${CLIENT_BUILD_VERSION} / 服务端 ${found}）。请停止旧 gomirror 进程，替换并启动新版可执行文件；不要只覆盖网页资源。为避免旧协议造成静态画面或触控失效，已阻止启动投屏。`;
      state.streamError=message;
      $('#screen-placeholder').classList.remove('hidden');
      $('#screen-placeholder b').textContent='程序版本不一致，已阻止投屏';
      $('#screen-placeholder small').textContent=message;
      $('#stream-state').innerHTML='<i class="status-dot red"></i>版本不一致';
      toast(message,'error');
      sendClientDiag('error',message);
      return;
    }
    // 投屏期间手机扬声器始终静音，Chrome 音频独立控制。
    mutePhoneMedia(serial).catch(err => {
      sendClientDiag('warn', `手机媒体静音失败：${err.message}`);
    });

    const audioButton=$('#audio-toggle');if(audioButton){audioButton.disabled=true;audioButton.title='正在等待手机系统音频通道';}
    const hasWebCodecs = !!(window.isSecureContext && 'VideoDecoder' in window && 'EncodedVideoChunk' in window);
    const MediaSourceAPI = window.ManagedMediaSource || window.MediaSource || window.WebKitMediaSource;
    const hasMSE = !!(MediaSourceAPI && typeof MediaSourceAPI.isTypeSupported === 'function');
    state.decodeMode = hasWebCodecs ? 'webcodecs' : 'mse';
    if (!hasWebCodecs && (!hasMSE || !window.GomirrorMSEPlayer)) {
      $('#screen-placeholder b').textContent='当前浏览器没有可用的视频解码能力';
      $('#screen-placeholder small').textContent=`此浏览器既没有安全上下文 WebCodecs，也没有 MSE 原生 H.264 播放能力。请使用新版 Chrome、Edge、Firefox 或 Safari；公网访问优先配置 HTTPS。当前地址：${location.protocol}//${location.host}`;
      return;
    }
    $('#screen-placeholder').classList.remove('hidden');
    $('#screen-placeholder b').textContent = hasWebCodecs ? '正在启动低延迟解码' : '正在启动兼容播放模式';
    $('#screen-placeholder small').textContent = hasWebCodecs ? 'WebCodecs 硬件/软件解码' : '浏览器原生 H.264 解码（兼容 HTTP / IPv6 访问）';
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    const ws = new WebSocket(`${proto}//${location.host}/ws/stream?serial=${encodeURIComponent(serial)}&mode=${encodeURIComponent(state.decodeMode)}&profile=${encodeURIComponent(state.streamProfile)}`);
    ws.binaryType='arraybuffer'; state.ws=ws;
    let stableTimer=0;
    ws.onopen=()=>{
      if(state.ws!==ws)return;
      $('#stream-state').innerHTML='<i class="status-dot amber"></i>已连接，等待视频';
      sendClientDiag('info', `前端资源版本=${CLIENT_BUILD_VERSION}；浏览器 WebSocket 已连接；协议=${location.protocol}；解码模式=${state.decodeMode}；远程画质策略=${state.streamProfile}；安全上下文=${window.isSecureContext}; UA=${navigator.userAgent.slice(0,180)}`);
      clearInterval(state.heartbeat);
      clearTimeout(stableTimer);
      stableTimer=setTimeout(()=>{if(state.ws===ws)state.reconnectAttempts=0;},30000);
      // Application heartbeat is retained as a fallback. The server also
      // sends protocol-level Ping frames, which are handled below the page JS.
      state.heartbeat=setInterval(()=>{if(ws.readyState===WebSocket.OPEN)ws.send(JSON.stringify({type:'ping'}));},15000);
      if(state.clipboardAuto&&!startClipboardPolling()){state.clipboardAuto=false;if(clipboardAutoToggle)clipboardAutoToggle.checked=false;try{localStorage.setItem('gomirror_clipboard_auto','0');}catch{}}
    };
    ws.onmessage=e=>{
      if(state.ws!==ws)return;
      if(e.data instanceof ArrayBuffer){const packet=new Uint8Array(e.data);if(packet[0]===0x81)processAudioPCM(packet);else if(packet[0]===0x80)processAudioPacket(packet);else processVideoPacket(packet);}
      else if(typeof e.data==='string'){
        try{
          const m=JSON.parse(e.data);
          if(m.type==='audio-config'){
            const audioButton=$('#audio-toggle');if(audioButton)audioButton.disabled=false;
            state.audioMode=m.playback==='pcm'?'pcm':'webcodecs';
            if(state.audioMode==='pcm'){
              state.audioConfig={codec:'opus',sampleRate:48000,numberOfChannels:2};
              sendClientDiag('info','系统音频使用服务端 FFmpeg 解码为 PCM，兼容 HTTP Chrome，无需 WebCodecs');
              if(audioButton)audioButton.title='开启/关闭手机系统声音（服务端 PCM 解码）';
            }else{
              configureAudioDecoder(m).catch(err=>{const audioButton=$('#audio-toggle');if(audioButton){audioButton.disabled=true;audioButton.title=`手机音频解码失败：${err.message}`;}sendClientDiag('warn',`手机音频解码初始化失败：${err.message}`);toast(`手机音频不可用：${err.message}`,'error');});
            }
          } else if(m.type==='audio-error'){ const audioButton=$('#audio-toggle');if(audioButton){audioButton.disabled=true;audioButton.title=`手机音频通道异常：${m.error||'未知错误'}`;}sendClientDiag('error',`手机音频通道异常：${m.error||'未知错误'}`);toast(`手机音频通道异常：${m.error||'未知错误'}；视频投屏不受影响`,'info');
          } else if(m.type==='audio-disabled'){ const audioButton=$('#audio-toggle');if(audioButton){audioButton.disabled=true;audioButton.title=m.message||'手机没有提供系统音频流';}sendClientDiag('warn',m.message||'手机没有提供系统音频流；当前仅视频投屏');toast(m.message||'手机没有提供系统音频流；视频投屏不受影响','info');
          } else if(m.type==='stream-gap'){
            state.waitingKey=true;
            if(state.msePlayer && typeof state.msePlayer.resync==='function')state.msePlayer.resync();
            sendClientDiag('warn','外网链路短时拥塞：已丢弃过期视频帧，等待 H.264 关键帧恢复');
          } else if(m.type==='session-info'){
            const labels={low:'极限省流',smooth:'流畅优先',balanced:'均衡',quality:'画质优先'};
            if(m.shared && state.streamProfile!=='auto' && state.streamProfile!==m.profile){
              state.streamProfile=m.profile; profileSelect.value=m.profile;
              try{localStorage.setItem('gomirror_stream_profile',m.profile);}catch{}
            }
            if(m.shared)toast(`已加入共享投屏：${m.viewers} 个浏览器窗口，共用${labels[m.profile]||m.profile}画质和手机控制`,'success');
            sendClientDiag('info',`共享投屏状态：shared=${!!m.shared} viewers=${m.viewers} profile=${m.profile} requested=${m.requestedProfile}`);
          } else if(m.type==='profile-active'){
            if(state.streamProfile!=='auto'){
              state.streamProfile=m.profile; profileSelect.value=m.profile;
              try{localStorage.setItem('gomirror_stream_profile',m.profile);}catch{}
            }
            toast(m.message||`当前设备共享画质：${m.profile}`,'info');
          } else if(m.type==='stream-restarting'){
            closeDecoder(); state.streamStarted=false; state.waitingKey=true;
            canvas.style.display='none'; video.style.display='none'; inputLayer.style.display='none';
            $('#screen-placeholder').classList.remove('hidden');
            $('#screen-placeholder b').textContent='正在同步切换共享画质';
            $('#screen-placeholder small').textContent=m.message||'其他浏览器更改了设备画质，视频流正在重启';
          } else if(m.type==='profile-changed'){
            const labels={low:'极限省流',smooth:'流畅优先',balanced:'均衡',quality:'画质优先'};
            if(state.streamProfile!=='auto'){
              state.streamProfile=m.profile; profileSelect.value=m.profile;
              try{localStorage.setItem('gomirror_stream_profile',m.profile);}catch{}
            }
            toast(`所有窗口已切换为${labels[m.profile]||m.profile}`,'success');
          } else if(m.type==='control-ack'){
            state.lastControlAck=Date.now();
            if(m.commandType==='touch' && (m.action==='down'||m.action==='up')) sendClientDiag('info', `触控确认已从服务端返回：${m.action} seq=${m.seq}`);
          } else if(m.type==='error' && m.commandType){
            toast(`控制指令失败：${m.error}`,'error');
            sendClientDiag('error', `服务端拒绝控制命令 ${m.commandType}/${m.action} seq=${m.seq}：${m.error}`);
          } else if(m.error){
            state.streamError=m.error;$('#screen-placeholder').classList.remove('hidden');$('#screen-placeholder b').textContent='投屏连接失败';$('#screen-placeholder small').textContent=m.error;toast(m.error,'error');if(!$('#logs-modal').classList.contains('hidden'))loadLogs();
          }
          if(m.type==='clipboard'){ handlePhoneClipboard(String(m.text||'')); }
          if(m.type==='clipboard-ack'){ if(!state.clipboardAuto)toast('剪贴板已同步到手机','success'); }
        }catch{}
      }
    };
    ws.onerror=()=>{
      if(state.ws!==ws)return;
      $('#screen-placeholder').classList.remove('hidden');
      $('#screen-placeholder b').textContent='视频连接异常';
      $('#screen-placeholder small').textContent='WebSocket 网络连接异常，正在等待关闭事件并尝试恢复。';
    };
    ws.onclose=e=>{
      clearInterval(state.heartbeat);clearTimeout(stableTimer);stopClipboardPolling();
      if(state.ws!==ws)return;
      sendClientDiag('warn', `浏览器 WebSocket 关闭：code=${e.code} reason=${e.reason||'(空)'} clean=${e.wasClean}`);
      
      state.ws = null;
      state.streamStarted = false;
      state.audioEnabled = false;

      // 网络断开也保持手机静音。
      mutePhoneMedia(serial).catch(err => {
        sendClientDiag('warn', `断开时手机静音失败：${err.message}`);
      });
      const audioButton=$('#audio-toggle');if(audioButton){audioButton.textContent='♫';audioButton.setAttribute('aria-pressed','false');}
      closeDecoder();
      canvas.style.display='none';video.style.display='none';inputLayer.style.display='none';
      $('#screen-fps').textContent='0 FPS';
      if(state.serial){
        $('#screen-placeholder').classList.remove('hidden');
        $('#stream-state').innerHTML='<i class="status-dot red"></i>投屏连接已断开';
        if(state.streamError){
          $('#screen-placeholder b').textContent='投屏连接失败';
          $('#screen-placeholder small').textContent=state.streamError;
        } else {
          $('#screen-placeholder b').textContent='视频连接已断开';
          $('#screen-placeholder small').textContent=`WebSocket 状态码 ${e.code||'未知'}。正在判断是否可以自动恢复。`;
        }
        if(!$('#logs-modal').classList.contains('hidden'))loadLogs();
        scheduleStreamReconnect(serial,e);
      }
    };
    state.fpsFrames=0; state.receivedFrames=0; state.receivedBytes=0; state.receivedKeys=0; state.lastRateBytes=0; state.fpsAt=performance.now(); clearInterval(state.fpsTimer);
    state.fpsTimer=setInterval(()=>{const now=performance.now();const secs=(now-state.fpsAt)/1000;const rendered=secs>0?Math.round(state.fpsFrames/secs):0;const received=secs>0?Math.round(state.receivedFrames/secs):0;const rate=secs>0?Math.max(0,state.receivedBytes-state.lastRateBytes)/secs/1024:0;const rateText=rate>=1024?`${(rate/1024).toFixed(2)} MB/s`:`${Math.round(rate)} KB/s`;$('#screen-fps').textContent=state.decodeMode==='mse'?`${rendered} 显示 / ${received} 收到 FPS · ${rateText}`:`${rendered} FPS · ${rateText}`;state.fpsFrames=0;state.receivedFrames=0;state.lastRateBytes=state.receivedBytes;state.fpsAt=now;},1000);
  }
  function closeAudioDecoder(clearConfig=true) {
    try { state.audioDecoder?.close(); } catch {}
    state.audioDecoder=null; if(clearConfig)state.audioConfig=null; state.audioNextTime=0;
    for(const source of state.audioSources){try{source.stop();}catch{}}
    state.audioSources.clear();
  }
  async function configureAudioDecoder(message) {
    if(!window.isSecureContext) throw new Error(`当前地址 ${location.protocol}//${location.host} 不是安全上下文；WebCodecs 需要 HTTPS。服务端 FFmpeg PCM 模式未启用`);
    if(!('AudioDecoder' in window) || !('EncodedAudioChunk' in window)) throw new Error('Chrome 未暴露 WebCodecs AudioDecoder');
    const raw=Uint8Array.from(atob(String(message.data||'')),c=>c.charCodeAt(0));
    if(raw.length<19 || String.fromCharCode(...raw.subarray(0,8))!=='OpusHead') throw new Error('Opus 音频配置头无效');
    const channels=Math.max(1,Math.min(2,raw[9]||2));
    state.audioConfig={codec:'opus',sampleRate:48000,numberOfChannels:channels,description:raw};
    if(!state.audioEnabled)return;
    try{state.audioDecoder?.close();}catch{}
    const cfg={codec:'opus',sampleRate:48000,numberOfChannels:channels};
    const support=await AudioDecoder.isConfigSupported(cfg);
    if(!support.supported)throw new Error('浏览器不支持当前 Opus 音频配置');
    state.audioDecoder=new AudioDecoder({
      output:audio=>{
        try{
          if(!state.audioEnabled||!state.audioContext||state.audioContext.state!=='running'){audio.close();return;}
          const frames=audio.numberOfFrames, channels=audio.numberOfChannels;
          const buffer=state.audioContext.createBuffer(channels,frames,audio.sampleRate);
          for(let ch=0;ch<channels;ch++){const plane=new Float32Array(frames);audio.copyTo(plane,{planeIndex:ch,format:'f32-planar'});buffer.copyToChannel(plane,ch);}
          const source=state.audioContext.createBufferSource();source.buffer=buffer;source.connect(state.audioGain || state.audioContext.destination);
          const now=state.audioContext.currentTime;
          if(state.audioNextTime<now+0.025)state.audioNextTime=now+0.04;
          source.start(state.audioNextTime);state.audioNextTime+=buffer.duration;
          state.audioSources.add(source);source.onended=()=>{state.audioSources.delete(source);try{source.disconnect();}catch{}};
        }catch(err){sendClientDiag('warn',`播放手机音频帧失败：${err.message}`);}finally{audio.close();}
      },
      error:err=>sendClientDiag('warn',`手机音频解码错误：${err.message}`)
    });
    state.audioDecoder.configure(support.config);
    sendClientDiag('info',`手机 Opus 音频解码已配置，声道=${channels}，采样率=48000Hz`);
  }
  function processAudioPacket(packet){
    if(!state.audioEnabled||!state.audioDecoder||state.audioDecoder.state!=='configured')return;
    const dv=new DataView(packet.buffer,packet.byteOffset,packet.byteLength);
    const pts=dv.getUint32(1,false)*4294967296+dv.getUint32(5,false);
    const size=dv.getUint32(9,false);if(!size||size>packet.length-13)return;
    if(state.audioDecoder.decodeQueueSize>24)return;
    try{state.audioDecoder.decode(new EncodedAudioChunk({type:'key',timestamp:Number.isFinite(pts)?pts:0,data:packet.subarray(13,13+size)}));}
    catch(err){sendClientDiag('warn',`提交 Opus 音频包失败：${err.message}`);}
  }
  function processAudioPCM(packet) {
    if (!state.audioEnabled || !state.audioContext ||
        state.audioContext.state !== 'running') return;

    if (packet.length < 13) return;

    const dv = new DataView(packet.buffer, packet.byteOffset, packet.byteLength);
    const size = dv.getUint32(9, false);

    if (!size || size > packet.length - 13 || size < 4) return;

    const bytes = packet.subarray(13, 13 + size);
    state.audioStats.packets++;
    state.audioStats.bytes += size;

    if (state.audioStats.packets === 1) {
      sendClientDiag('info', `首次收到 PCM 音频数据：${size} bytes`);
    }
    const frames = Math.floor(bytes.byteLength / 4);
    if (!frames) return;

    try {
      // 不能用 Int16Array(bytes.buffer, bytes.byteOffset, ...)
      // PCM 负载从整个 WebSocket 包的偏移 13 开始，偏移不满足 2 字节对齐。
      // DataView 可以安全读取任意字节偏移的数据。
      const pcm = new DataView(
        bytes.buffer,
        bytes.byteOffset,
        bytes.byteLength
      );

      const buffer = state.audioContext.createBuffer(2, frames, 48000);
      const left = buffer.getChannelData(0);
      const right = buffer.getChannelData(1);

      for (let i = 0; i < frames; i++) {
        const offset = i * 4;
        left[i] = pcm.getInt16(offset, true) / 32768;
        right[i] = pcm.getInt16(offset + 2, true) / 32768;
      }

      const source = state.audioContext.createBufferSource();
      source.buffer = buffer;
      source.connect(state.audioGain || state.audioContext.destination);

      const now = state.audioContext.currentTime;
      if (state.audioNextTime < now + 0.025) {
        state.audioNextTime = now + 0.04;
      }

      source.start(state.audioNextTime);
      state.audioNextTime += buffer.duration;

      state.audioSources.add(source);
      source.onended = () => {
        state.audioSources.delete(source);
        try {
          source.disconnect();
        } catch {}
      };
    } catch (err) {
      sendClientDiag('error', `PCM 音频播放失败：${err.message}`);
    }
  }
  const audioToggle = $('#audio-toggle');

  if (audioToggle) {
    audioToggle.addEventListener('click', async () => {
      try {
        if (!state.audioContext) {
          const Ctx = window.AudioContext || window.webkitAudioContext;
          if (!Ctx) throw new Error('浏览器不支持 Web Audio');
          state.audioContext = new Ctx({ latencyHint: 'interactive' });
          // 创建统一音量输出节点，PCM 和 WebCodecs 共用。
          state.audioGain = state.audioContext.createGain();
          state.audioGain.gain.value = 1.5;
          state.audioGain.connect(state.audioContext.destination);

        }

        if (!state.audioEnabled) {
          // 必须先在用户点击手势中解锁浏览器音频输出。
          await state.audioContext.resume();
          // 确保手机扬声器静音，但不影响 scrcpy 音频采集。
          // 手机扬声器静音失败不应该阻止电脑播放声音。
            try {
              await setPhoneMediaVolume();
            } catch (err) {
              sendClientDiag('warn', `自动设置手机媒体音量失败：${err.message}`);
            }

          if (state.audioContext.state !== 'running') {
            throw new Error('浏览器音频上下文没有进入 running 状态');
          }

          state.audioNextTime = 0;
          state.audioEnabled = true;

          if (state.ws && state.ws.readyState === WebSocket.OPEN) {
            state.ws.send(JSON.stringify({
              type: 'audio-playback',
              enabled: true
            }));
          }

          if (
            state.audioConfig &&
            state.audioMode === 'webcodecs' &&
            state.audioConfig.description
          ) {
            await configureAudioDecoder({
              data: btoa(String.fromCharCode(...state.audioConfig.description))
            });
          }

          audioToggle.textContent = '♫✓';
          audioToggle.title = '关闭手机声音';
          audioToggle.setAttribute('aria-pressed', 'true');

          toast('浏览器音频已解锁，正在等待手机音频数据', 'info');

          // 3 秒后检查是否真的收到音频，而不是仅检查按钮状态。
          setTimeout(() => {
            if (!state.audioEnabled) return;

            if (!state.audioStats || state.audioStats.packets === 0) {
              sendClientDiag(
                'warn',
                '声音已开启但 3 秒内没有收到音频数据。请检查手机音频通道、服务端 FFmpeg 解码日志和 WebSocket 音频队列。'
              );
            } else {
              sendClientDiag(
                'info',
                `已收到手机音频：${state.audioStats.packets} 包，${(state.audioStats.bytes / 1024).toFixed(1)} KiB`
              );
            }
          }, 3000);

        } else {
          state.audioEnabled = false;

          if (state.ws && state.ws.readyState === WebSocket.OPEN) {
            state.ws.send(JSON.stringify({
              type: 'audio-playback',
              enabled: false
            }));
          }

          await state.audioContext.suspend();
          closeAudioDecoder(false);

          audioToggle.textContent = '♫';
          audioToggle.title = '开启手机声音';
          audioToggle.setAttribute('aria-pressed', 'false');
        }
      } catch (err) {
        state.audioEnabled = false;

        if (state.ws && state.ws.readyState === WebSocket.OPEN) {
          state.ws.send(JSON.stringify({
            type: 'audio-playback',
            enabled: false
          }));
        }

        audioToggle.textContent = '♫';
        audioToggle.setAttribute('aria-pressed', 'false');

        sendClientDiag('error', `开启手机声音失败：${err.message}`);
        toast(`开启手机声音失败：${err.message}`, 'error');
      }
    });
  }
  function closeDecoder() {
    resetSecureScreenMonitor();
    closeAudioDecoder();
    try { state.decoder?.close(); } catch {}
    state.decoder=null; state.decoderCodec=''; state.waitingKey=false; state.pointer=null; inputLayer.style.display='none'; canvas.style.display='none';
    if(state.videoFrameCallback && video.cancelVideoFrameCallback){try{video.cancelVideoFrameCallback(state.videoFrameCallback);}catch{}}
    state.videoFrameCallback=0;
    if(state.msePlayer){try{state.msePlayer.destroy();}catch{}state.msePlayer=null;}
    if(state.pendingFrame){state.pendingFrame.close();state.pendingFrame=null;}
    video.style.display='none';
  }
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
  // Convert Annex-B NAL units to AVCC in two linear passes without building
  // per-NAL arrays/objects. This keeps garbage collection pressure low at 60 FPS.
  function toAVCC(data) {
    const findStart=(from)=>{
      for(let i=from;i+3<data.length;i++){
        if(data[i]===0&&data[i+1]===0&&data[i+2]===1)return [i,3];
        if(i+4<=data.length&&data[i]===0&&data[i+1]===0&&data[i+2]===0&&data[i+3]===1)return [i,4];
      }
      return null;
    };
    let current=findStart(0);if(!current)return data;
    let total=0;
    while(current){
      const begin=current[0]+current[1],next=findStart(begin);
      let end=next?next[0]:data.length;
      while(end>begin&&data[end-1]===0)end--;
      if(end>begin)total+=4+end-begin;
      current=next;
    }
    const out=new Uint8Array(total);let p=0;current=findStart(0);
    while(current){
      const begin=current[0]+current[1],next=findStart(begin);
      let end=next?next[0]:data.length;
      while(end>begin&&data[end-1]===0)end--;
      const length=end-begin;
      if(length>0){
        out[p++]=(length>>>24)&255;out[p++]=(length>>>16)&255;out[p++]=(length>>>8)&255;out[p++]=length&255;
        out.set(data.subarray(begin,end),p);p+=length;
      }
      current=next;
    }
    return out;
  }
  function scheduleFrame(frame) {
    if(state.pendingFrame)state.pendingFrame.close();
    state.pendingFrame=frame;
    if(state.renderScheduled)return;
    state.renderScheduled=true;
    requestAnimationFrame(()=>{
      state.renderScheduled=false;
      const latest=state.pendingFrame;state.pendingFrame=null;
      if(!latest)return;
      try {
        if(canvas.width!==latest.displayWidth||canvas.height!==latest.displayHeight){canvas.width=latest.displayWidth;canvas.height=latest.displayHeight;$('#screen-resolution').textContent=`${latest.displayWidth} × ${latest.displayHeight}`;updateScreenAspect(latest.displayWidth,latest.displayHeight);}
        ctx.drawImage(latest,0,0,canvas.width,canvas.height);state.fpsFrames++;
        $('#screen-placeholder').classList.add('hidden');canvas.style.display='block';inputLayer.style.display='block';$('#stream-state').innerHTML='<i class="status-dot green"></i>实时投屏中';
        if (!state.secureProbeTimer) startSecureScreenMonitor('canvas');
      } finally { latest.close(); }
    });
  }
  function startMSEFrameMetrics(player) {
    if (!('requestVideoFrameCallback' in HTMLVideoElement.prototype)) return false;
    const onFrame = now => {
      if (state.msePlayer !== player) return;
      state.fpsFrames++;
      if (now - state.lastClientDiag > 5000) {
        state.lastClientDiag = now;
        sendClientDiag('info', `MSE 播放诊断：${JSON.stringify(player.stats())}; 已解码显示帧在最近统计周期持续回调`);
      }
      state.videoFrameCallback = video.requestVideoFrameCallback(onFrame);
    };
    state.videoFrameCallback = video.requestVideoFrameCallback(onFrame);
    return true;
  }
  async function configureDecoder(cfg) {
    closeDecoder();
    if(state.decodeMode==='webcodecs' && window.isSecureContext && 'VideoDecoder' in window && 'EncodedVideoChunk' in window){
      try {
        const support=await VideoDecoder.isConfigSupported({codec:cfg.codec,description:cfg.description, optimizeForLatency:true, hardwareAcceleration:'prefer-hardware'});
        if(!support.supported)throw new Error(`WebCodecs 不支持 ${cfg.codec}`);
        const decoder=new VideoDecoder({
          output(frame){ scheduleFrame(frame); },
          error(err){sendClientDiag('error',`WebCodecs 解码器错误：${err.message}`);toast(`WebCodecs 解码错误：${err.message}`,'error');}
        });
        decoder.configure(support.config);state.decoder=decoder;state.decoderCodec=cfg.codec;state.waitingKey=true;
        $('#screen-placeholder small').textContent='WebCodecs 低延迟解码';
        return;
      } catch(error) {
        state.decodeMode='mse';
        toast(`WebCodecs 不可用，自动切换兼容模式：${error.message}`);
      }
    }
    if(!window.GomirrorMSEPlayer || !window.GomirrorMSEPlayer.H264MSEPlayer.isSupported(cfg.codec)){
      throw new Error(`当前浏览器不支持 ${cfg.codec} 的 MSE 原生解码。请升级浏览器，或改用 Chrome / Edge / Firefox / Safari。`);
    }
    const mseTuning = state.streamProfile === 'smooth'
      ? {fps:30,maxQueue:4,batchSize:2,batchDelayMs:30}
      : state.streamProfile === 'quality'
        ? {fps:45,maxQueue:10,batchSize:4,batchDelayMs:70}
        : {fps:30,maxQueue:6,batchSize:3,batchDelayMs:45};
    const player=new window.GomirrorMSEPlayer.H264MSEPlayer(video,{
      ...mseTuning,
      onFrame(){state.receivedFrames++;},
      onStatus(message){$('#screen-placeholder small').textContent=message;sendClientDiag('warn', `MSE 状态：${message}`);},
      onStats(stats){
        if(performance.now()-state.lastClientDiag>5000){state.lastClientDiag=performance.now();sendClientDiag('info', `MSE SourceBuffer 统计：${JSON.stringify({...stats,receivedFrames:state.receivedFrames,receivedBytes:state.receivedBytes,receivedKeys:state.receivedKeys})}`);}
      },
      onError(error){
        state.streamError=error.message;
        $('#screen-placeholder').classList.remove('hidden');
        $('#screen-placeholder b').textContent='原生 H.264 播放失败';
        $('#screen-placeholder small').textContent=error.message;
        toast(error.message,'error');
      }
    });
    player.configure(cfg,state.screenWidth,state.screenHeight);
    state.msePlayer=player;state.decoderCodec=cfg.codec;state.waitingKey=true;
    canvas.style.display='none';video.style.display='block';inputLayer.style.display='block';
    $('#screen-placeholder small').textContent='MSE 原生 H.264 解码（适合 HTTP / IPv6 访问）';
    const hasFrameCallback=startMSEFrameMetrics(player);
    sendClientDiag('info', `MSE 播放器已创建：codec=${cfg.codec} size=${state.screenWidth}x${state.screenHeight} requestVideoFrameCallback=${hasFrameCallback}`);
    if(!hasFrameCallback) sendClientDiag('warn', '此浏览器不支持 requestVideoFrameCallback；FPS 统计将退化为收到帧数，需结合视频元素 readyState 判断实际播放。');
    video.onplaying=()=>{
      state.streamStarted=true;
      $('#screen-placeholder').classList.add('hidden');
      $('#stream-state').innerHTML='<i class="status-dot green"></i>实时投屏中 · 兼容模式';
      if (!state.secureProbeTimer) startSecureScreenMonitor('video');
      const now=performance.now();
      if(now-state.lastPlayingDiag>5000){state.lastPlayingDiag=now;sendClientDiag('info', `HTMLVideoElement 恢复播放：readyState=${video.readyState} currentTime=${video.currentTime.toFixed(3)} paused=${video.paused}`);}
    };
    video.onwaiting=()=>{
      if(state.msePlayer)state.msePlayer.waitingForData=true;
      const now=performance.now();
      if(now-state.lastWaitingDiag>2000){state.lastWaitingDiag=now;sendClientDiag('warn', `HTMLVideoElement 等待新媒体数据：readyState=${video.readyState} currentTime=${video.currentTime.toFixed(3)} stats=${state.msePlayer?JSON.stringify(state.msePlayer.stats()):'no-player'}`);}
    };
    video.onstalled=()=>{const now=performance.now();if(now-state.lastWaitingDiag>2000){state.lastWaitingDiag=now;sendClientDiag('warn', `HTMLVideoElement stalled：readyState=${video.readyState} networkState=${video.networkState} currentTime=${video.currentTime.toFixed(3)}`);}};
    video.play().catch(()=>{ $('#screen-placeholder small').textContent='兼容播放器已就绪，点按屏幕即可开始播放；触控由独立控制层接收'; });
  }
  async function processVideoPacket(packet) {
    if(packet.length<13)return;
    if(packet[0]&0x80){processAudioPacket(packet);return;}
    const flags=packet[0], config=(flags&1)!==0, key=(flags&2)!==0, session=(flags&4)!==0;
    const dv=new DataView(packet.buffer,packet.byteOffset,packet.byteLength);
    const timestamp=dv.getUint32(1,false)*4294967296+dv.getUint32(5,false);const size=dv.getUint32(9,false);
    if(size===0||size>packet.length-13)return;
    const payload=packet.subarray(13,13+size);
    if(session){const sd=new DataView(payload.buffer,payload.byteOffset,payload.byteLength);state.screenWidth=sd.getUint32(0,false);state.screenHeight=sd.getUint32(4,false);updateScreenAspect(state.screenWidth,state.screenHeight);$('#screen-resolution').textContent=`${state.screenWidth} × ${state.screenHeight}`;if(state.msePlayer||state.decoder)inputLayer.style.display='block';return;}
    if(config){
      try { const cfg=buildAvcC(payload);if(!cfg){sendClientDiag('error',`收到 H.264 配置包但解析 SPS/PPS 失败：${payload.byteLength} bytes`);toast('无法解析 H.264 SPS/PPS 配置包','error');return;}sendClientDiag('info',`收到 H.264 配置：codec=${cfg.codec} configBytes=${payload.byteLength}`);await configureDecoder(cfg); }
      catch(e){state.streamError=e.message;$('#screen-placeholder').classList.remove('hidden');$('#screen-placeholder b').textContent='浏览器无法播放此视频';$('#screen-placeholder small').textContent=e.message;toast(e.message,'error');}
      return;
    }
    state.receivedBytes += payload.byteLength;
    if(key)state.receivedKeys++;
    if(state.msePlayer){state.msePlayer.feed(payload,timestamp,key);return;}
    if(!state.decoder||state.decoder.state!=='configured')return;
    if(state.waitingKey&&!key)return;
    if(key)state.waitingKey=false;
    // Keep the decoder queue short. H.264 delta frames depend on earlier
    // reference frames, so when overloaded we resume at the next keyframe
    // rather than feeding the decoder a broken reference chain.
    if(state.decoder.decodeQueueSize>8){state.waitingKey=true;return;}
    try { state.decoder.decode(new EncodedVideoChunk({type:key?'key':'delta',timestamp:Number.isFinite(timestamp)?timestamp:0,data:toAVCC(payload)})); }
    catch(e){ state.waitingKey=true; sendClientDiag('error',`WebCodecs 收到视频帧解码失败：key=${key} bytes=${payload.byteLength} pts=${timestamp}；${e.message}`); }
  }

  document.addEventListener('visibilitychange',()=>{
    if(document.visibilityState==='visible' && state.msePlayer){
      const player=state.msePlayer;
      const stats=player.stats();
      if(video.paused || stats.bufferAhead>0.10){
        video.play().then(()=>sendClientDiag('info',`页面恢复前台，MSE 播放已恢复：${JSON.stringify(player.stats())}`)).catch(err=>sendClientDiag('warn',`页面恢复前台但自动播放失败：${err.message}`));
      }
    }
  });
  window.addEventListener('pageshow',()=>{if(state.msePlayer && video.paused)video.play().catch(()=>{});});

  function stopStream(clearSerial = true) {
    state.manualStop = true;
    clearTimeout(state.reconnectTimer);
    state.reconnectTimer = 0;

    // 必须在清空 serial 之前执行。
    mutePhoneMedia(state.serial).catch(() => {});

    inputLayer.style.display = 'none';
    state.streamStarted = false;
    state.pointer = null;
    state.pendingTouchMove = null;

    if (state.touchMoveRAF) {
      cancelAnimationFrame(state.touchMoveRAF);
      state.touchMoveRAF = 0;
    }

    clearInterval(state.heartbeat);

    if (state.ws) {
      const w = state.ws;
      state.ws = null;
      try {
        w.close(1000, 'user closed');
      } catch {}
    }

    state.audioEnabled = false;

    const audioButton = $('#audio-toggle');
    if (audioButton) {
      audioButton.textContent = '♫';
      audioButton.title = '开启手机声音';
      audioButton.setAttribute('aria-pressed', 'false');
    }

    closeDecoder();
    clearInterval(state.fpsTimer);

    $('#screen-placeholder').classList.remove('hidden');
    canvas.style.display = 'none';
    video.style.display = 'none';
    video.onplaying = null;

    if (clearSerial) state.serial = '';
  }
  function sendControl(command) {
    if(!state.ws || state.ws.readyState!==WebSocket.OPEN){toast('控制通道尚未连接','error');sendClientDiag('error','尝试发送控制命令时 WebSocket 未连接');return false;}
    // Do not let a burst of high-frequency pointermove JSON messages build up
    // behind a slow mobile/WAN uplink. Down/up/key commands are never dropped.
    if(command.type==='touch' && command.action==='move' && state.ws.bufferedAmount>64*1024){
      state.droppedTouchMoves++;
      const now=performance.now();
      if(now-state.lastMoveDropDiag>5000){state.lastMoveDropDiag=now;sendClientDiag('warn',`触控移动消息因 WebSocket 待发送队列过长而合并/跳过：累计 ${state.droppedTouchMoves} 条，bufferedAmount=${state.ws.bufferedAmount}`);}
      return false;
    }
    const seq=++state.controlSeq;
    const packet={...command,seq};
    try{state.ws.send(JSON.stringify(packet));return true;}
    catch(error){sendClientDiag('error',`浏览器发送控制消息失败 seq=${seq}：${error.message}`);toast(`发送控制消息失败：${error.message}`,'error');return false;}
  }
  async function control(action, extra={}) {
    if(!state.serial)return;
    const quick=['home','back','recent','power','volume_up','volume_down','wake','sleep'];
    if(quick.includes(action)){sendControl({type:'button',action});return;}
    if(action==='rotate'){state.rotation=(state.rotation+1)%4;sendControl({type:'panel',action:'rotate'});return;}
    if(action==='text'){sendControl({type:'text',text:extra.text||''});return;}
    if(action==='key'){sendControl({type:'key',action:'down',key:extra.key});sendControl({type:'key',action:'up',key:extra.key});return;}
    try { await api('/api/control',{method:'POST',body:JSON.stringify({serial:state.serial,action,...extra})}); } catch(e){toast(e.message,'error');}
  }
    // 只静音手机扬声器，不关闭 scrcpy 音频采集。
  async function mutePhoneMedia(serial = state.serial) {
    if (!serial) return;

    await api('/api/control', {
      method: 'POST',
      body: JSON.stringify({
        serial,
        action: 'media_mute'
      })
    });
  }
  // 自动设置手机媒体音量，默认 10 格。
  async function setPhoneMediaVolume(serial = state.serial) {
    if (!serial) return;

    await api('/api/control', {
      method: 'POST',
      body: JSON.stringify({
        serial,
        action: 'media_volume'
      })
    });
  }

  $$('[data-action]').forEach(b=>b.addEventListener('click',()=>control(b.dataset.action)));
  $$('[data-panel]').forEach(b=>b.addEventListener('click',()=>sendControl({type:'panel',action:b.dataset.panel})));
  $('#screen-wrap').addEventListener('dblclick',()=>$('#screen-fullscreen').click());
  $('#screen-rotate').addEventListener('click',()=>control('rotate'));
  $('#screen-fullscreen').addEventListener('click',()=>{const el=$('#screen-wrap');if(!document.fullscreenElement)el.requestFullscreen?.();else document.exitFullscreen?.();});
  $('#screen-shot').addEventListener('click',async()=>{try{const res=await fetch(`/api/screenshot?serial=${encodeURIComponent(state.serial)}`,{credentials:'same-origin'});if(!res.ok)throw new Error(await res.text());const blob=await res.blob();downloadBlob(blob,`screenshot-${Date.now()}.png`);toast('截图已保存','success');}catch(e){toast(e.message,'error');}});
  $('#send-text').addEventListener('click',async()=>{const input=$('#device-text');if(!input.value)return;await control('text',{text:input.value});input.value='';});
  $('#device-text').addEventListener('keydown',e=>{if(e.key==='Enter'){e.preventDefault();$('#send-text').click();}});
  $('#record-start').addEventListener('click', async () => {
      if (!state.serial) {
          toast('请先连接手机', 'error');
          return;
      }

      const value = prompt(
          '请输入录屏时长（秒）：\n\n0 = 持续录制，手动停止\n600 = 录制 10 分钟\n3600 = 录制 1 小时\n最大 86400 秒',
          '0'
      );

      if (value === null) return;

      const durationSeconds = Number(value);

      if (
          !Number.isInteger(durationSeconds) ||
          durationSeconds < 0 ||
          durationSeconds > 86400
      ) {
          toast('录屏时长必须是 0 到 86400 之间的整数', 'error');
          return;
      }

      const start = $('#record-start');
      const stop = $('#record-stop');
      const status = $('#record-state');
      const download = $('#record-download');

      start.disabled = true;
      download.classList.add('hidden');

      status.textContent = '正在启动手机端录屏…';

      try {
          const result = await api('/api/recording/start', {
              method: 'POST',
              body: JSON.stringify({
                  serial: state.serial,
                  durationSeconds
              })
          });

          state.recordingId = result.id;
          state.recordingSerial = state.serial;

          stop.disabled = false;
          status.textContent = result.message || '正在录制';

          clearInterval(state.recordingPollTimer);

          state.recordingPollTimer = setInterval(
              pollRecordingStatus,
              2000
          );

          pollRecordingStatus();
      } catch (err) {
          start.disabled = false;
          status.textContent = err.message;

          sendClientDiag(
              'error',
              `启动录屏失败：${err.message}`
          );

          toast(err.message, 'error');
      }
  });
  $('#record-stop').addEventListener('click',async()=>{
    if(!state.recordingSerial)return;
    const stop=$('#record-stop'),status=$('#record-state');stop.disabled=true;status.textContent='正在停止手机录屏并拉取 MP4…';
    try{const result=await api('/api/recording/stop',{method:'POST',body:JSON.stringify({serial:state.recordingSerial})});status.textContent=result.message||'电脑端正在合成 MP4';}
    catch(err){stop.disabled=false;status.textContent=err.message;sendClientDiag('error',`停止/合成录屏失败：${err.message}`);toast(err.message,'error');}
  });
  async function loadRecordings() {
  const box = $('#recording-list');
  if (!box) return;

  try {
    const result = await api('/api/recording/list');
    const items = result.items || [];

    box.innerHTML = items.slice(0, 8).map(item => `
      <div class="file-row">
        <div class="file-icon">▶</div>

        <div class="file-name">
          <b>${esc(item.name)}</b>
          <small>
            ${esc(item.serial)}
            · ${(item.size / 1024 / 1024).toFixed(1)} MiB
            · ${new Date(item.createdAt).toLocaleString()}
          </small>
        </div>

        <a class="file-action"
           href="/api/recording/download?id=${encodeURIComponent(item.id)}">
          下载
        </a>

        <button
          type="button"
          class="file-action recording-delete"
          data-recording-id="${esc(item.id)}">
          删除
        </button>
      </div>
    `).join('') || '<div class="panel-empty">暂无已保存录屏</div>';

  } catch (err) {
    box.innerHTML = `<div class="panel-empty">录屏列表读取失败：${esc(err.message)}</div>`;
  }
}
  async function pollRecordingStatus(){
    if(!state.recordingId)return;
    try{
        const result=await api(`/api/recording/status?id=${encodeURIComponent(state.recordingId)}`);
        if(result.state==='failed'){clearInterval(state.recordingPollTimer);state.recordingPollTimer=0;$('#record-start').disabled=false;$('#record-stop').disabled=true;$('#record-state').textContent=`录屏失败：${result.error||'未知错误'}`;toast('录屏失败，详细信息已写入服务端日志','error');return;}
        if (result.state === 'recording') {
              $('#record-state').textContent =
                '手机正在录屏（Android screenrecord，最长 180 秒）';
              return;
            }

            if (result.state === 'stopping') {
              $('#record-state').textContent =
                '手机正在结束录屏，电脑正在通过 ADB 拉取 MP4…';
              return;
          }
      if(result.state==='not_found'){clearInterval(state.recordingPollTimer);state.recordingPollTimer=0;$('#record-start').disabled=false;$('#record-stop').disabled=true;$('#record-state').textContent='录屏任务不存在或已结束，可以重新开始';return;}
      if(result.state==='completed'&&result.file){
        clearInterval(state.recordingPollTimer);state.recordingPollTimer=0;
        $('#record-start').disabled=false;$('#record-stop').disabled=true;
        $('#record-state').textContent =
          `手机录屏完成：${(result.file.size / 1024 / 1024).toFixed(1)} MiB · 已通过 ADB 拉取到电脑`;
        const link=$('#record-download');link.href=`/api/recording/download?id=${encodeURIComponent(state.recordingId)}`;link.classList.remove('hidden');
        toast('手机录屏完成，MP4 已保存到电脑', 'success');
        loadRecordings();
      }
    }catch(err){
      $('#record-state').textContent=`录屏状态查询失败：${err.message}`;sendClientDiag('error',`录屏状态查询失败：${err.message}`);
    }
  }
  $('#clipboard-get').addEventListener('click',()=>sendControl({type:'clipboard-get'}));

  // Ctrl+V uses the browser's native paste event. Unlike navigator.clipboard,
  // a user-initiated paste event can expose clipboardData on ordinary HTTP LAN
  // pages and does not require Clipboard API read permission.
  const pasteCapture=document.createElement('textarea');
  pasteCapture.setAttribute('aria-hidden','true');pasteCapture.setAttribute('tabindex','-1');
  pasteCapture.autocomplete='off';pasteCapture.spellcheck=false;
  pasteCapture.style.cssText='position:fixed;left:-10000px;top:0;width:1px;height:1px;opacity:0;pointer-events:none;';
  document.body.appendChild(pasteCapture);
  let pendingNativePaste=false,pasteReturnFocus=null;
  function beginNativePaste(){pendingNativePaste=true;pasteReturnFocus=document.activeElement;pasteCapture.value='';pasteCapture.focus({preventScroll:true});}
  document.addEventListener('paste',e=>{
    if(!pendingNativePaste)return;
    const text=e.clipboardData?.getData('text/plain')||pasteCapture.value||'';
    e.preventDefault();pendingNativePaste=false;
    if(text)sendComputerClipboard(text,true,true,true);else toast('剪贴板没有可粘贴的文本','info');
    const target=pasteReturnFocus;pasteReturnFocus=null;
    if(target&&target!==document.body&&typeof target.focus==='function')target.focus({preventScroll:true});
  },true);
  function clipboardAPI(){try{return typeof navigator!=='undefined'?navigator.clipboard:undefined;}catch{return undefined;}}
  async function readComputerClipboardText(manualFallback=false){
    const api=clipboardAPI();
    if(window.isSecureContext&&api&&typeof api.readText==='function')return await api.readText();
    if(!manualFallback)throw new Error(!window.isSecureContext?'当前页面不是 HTTPS/localhost 安全上下文':'浏览器未开放 Clipboard API');
    beginNativePaste();toast('请现在按 Ctrl+V，将电脑剪贴板内容粘贴到手机','info');return '';
  }
  $('#clipboard-set').addEventListener('click',async()=>{
    try{const api=clipboardAPI();if(window.isSecureContext&&api&&typeof api.readText==='function'){const text=await api.readText();if(!text){toast('电脑剪贴板为空','info');return;}sendComputerClipboard(text,true,true,true);}
    else{beginNativePaste();toast('请现在按 Ctrl+V，将电脑剪贴板内容粘贴到手机','info');}}
    catch(e){beginNativePaste();toast('浏览器拒绝读取剪贴板，请再按一次 Ctrl+V','info');sendClientDiag('warn',`Clipboard API 读取失败，已切换原生 paste 事件：${e.message}`);}
  });

  async function writeComputerClipboardText(text){const api=clipboardAPI();if(!window.isSecureContext||!api||typeof api.writeText!=='function')throw new Error('当前页面不是安全上下文，或浏览器未开放 Clipboard API');return api.writeText(text);}
  function clipboardUnavailableReason(){const api=clipboardAPI();if(!window.isSecureContext)return `当前地址 ${location.protocol}//${location.host} 是 HTTP 非安全上下文；自动同步需要 HTTPS 或 localhost`;if(!api)return 'Chrome 未开放 navigator.clipboard，请检查站点权限';if(typeof api.readText!=='function'||typeof api.writeText!=='function')return 'Chrome Clipboard API 缺少 readText/writeText 方法';return ''; }
  function clipboardAvailable(){return !clipboardUnavailableReason();}
  function sendComputerClipboard(text, showMessage=false, force=false, paste=false){
    text=String(text||'');
    if(!text)return false;
    if(!force&&(text===state.clipboardLastPhone || text===state.clipboardLastComputer))return false;
    const ok=sendControl({type:'clipboard-set',text,paste});
    if(ok){state.clipboardLastComputer=text;if(showMessage&&!state.clipboardAuto)toast('已将电脑剪贴板粘贴到手机','success');}
    return ok;
  }
  async function handlePhoneClipboard(text){
    $('#device-text').value=text;
    if(text===state.clipboardLastPhone)return;
    state.clipboardLastPhone=text;
    state.clipboardLastComputer=text;
    if(!state.clipboardAuto)return;
    if(!clipboardAvailable()){if(!state.clipboardErrorShown){state.clipboardErrorShown=true;toast(`无法自动写入电脑剪贴板：${clipboardUnavailableReason()}。手机剪贴板内容仍显示在输入框，可手动复制。`,'info');}return;}
    try{await writeComputerClipboardText(text);state.clipboardWriteAt=Date.now();}
    catch(e){sendClientDiag('warn',`浏览器写入电脑剪贴板失败：${e.message}`);if(!state.clipboardErrorShown){state.clipboardErrorShown=true;toast('浏览器拒绝写入电脑剪贴板；请检查站点剪贴板权限','error');}}
  }
  async function pollComputerClipboard(){
    if(!state.clipboardAuto||state.clipboardPolling||document.hidden||!state.serial||!state.ws||state.ws.readyState!==WebSocket.OPEN||!clipboardAvailable())return;
    state.clipboardPolling=true;
    try{const text=await readComputerClipboardText(false);if(text!==state.clipboardLastComputer&&text!==state.clipboardLastPhone){sendComputerClipboard(text);}}
    catch(e){if(!state.clipboardErrorShown){state.clipboardErrorShown=true;toast('自动读取电脑剪贴板被浏览器阻止，请允许剪贴板读取权限或使用 Ctrl+V','error');}}
    finally{state.clipboardPolling=false;}
  }
  function stopClipboardPolling(){clearInterval(state.clipboardPollTimer);state.clipboardPollTimer=0;}
  function startClipboardPolling(){
    stopClipboardPolling();
    if(!state.clipboardAuto)return;
    if(!clipboardAvailable()){toast(`自动剪贴板同步不可用：${clipboardUnavailableReason()}。但 Ctrl+V 手动粘贴到手机仍可使用。`,'info');return false;}
    // The checkbox click grants a user activation. Prefer the latest phone
    // clipboard already received; otherwise seed the phone from the PC once.
    if(state.ws&&state.ws.readyState===WebSocket.OPEN){
      if(state.clipboardLastPhone){writeComputerClipboardText(state.clipboardLastPhone).catch(err=>sendClientDiag('warn',`自动写入电脑剪贴板失败：${err.message}`));state.clipboardLastComputer=state.clipboardLastPhone;}
      else readComputerClipboardText(false).then(text=>{if(text){state.clipboardLastComputer='';sendComputerClipboard(text);}}).catch(err=>{sendClientDiag('warn',`自动读取电脑剪贴板失败：${err.message}`);});
    }
    state.clipboardPollTimer=setInterval(pollComputerClipboard,2000);
    return true;
  }
  const clipboardAutoToggle=$('#clipboard-auto');
  if(clipboardAutoToggle){clipboardAutoToggle.checked=state.clipboardAuto;clipboardAutoToggle.addEventListener('change',()=>{
    state.clipboardAuto=clipboardAutoToggle.checked;
    try{localStorage.setItem('gomirror_clipboard_auto',state.clipboardAuto?'1':'0');}catch{}
    state.clipboardErrorShown=false;
    if(state.clipboardAuto){
      if(startClipboardPolling())toast('已开启双向自动剪贴板同步','success');
      else{state.clipboardAuto=false;clipboardAutoToggle.checked=false;try{localStorage.setItem('gomirror_clipboard_auto','0');}catch{}}
    }else{stopClipboardPolling();toast('已关闭自动剪贴板同步','info');}
  });}
  document.addEventListener('visibilitychange',()=>{if(document.hidden)stopClipboardPolling();else if(state.clipboardAuto&&!startClipboardPolling()){state.clipboardAuto=false;if(clipboardAutoToggle)clipboardAutoToggle.checked=false;try{localStorage.setItem('gomirror_clipboard_auto','0');}catch{}}});
  $('#show-touches').addEventListener('click',e=>{const enabled=e.currentTarget.dataset.enabled!=='1';e.currentTarget.dataset.enabled=enabled?'1':'0';e.currentTarget.textContent=enabled?'隐藏触点':'显示触点';control('show_touches',{enabled});});
  $('#stay-awake').addEventListener('click',e=>{const enabled=e.currentTarget.dataset.enabled!=='1';e.currentTarget.dataset.enabled=enabled?'1':'0';e.currentTarget.textContent=enabled?'取消保持亮屏':'保持亮屏';control('stay_awake',{enabled});});

  // The MSE path displays a native <video>. On some mobile browsers the
  // video compositor consumes touch gestures before page listeners see them.
  // Keep a transparent layer above both renderers and map against the actual
  // visible video/canvas rectangle, not the whole black letterboxed container.
  function activeSurface(){return state.decodeMode==='mse'?video:canvas;}
  function canvasPoint(e, allowOutside=false){
    const surface=activeSurface();
    const r=surface.getBoundingClientRect();
    const w=state.screenWidth||(state.decodeMode==='mse'?video.videoWidth:canvas.width)||1;
    const h=state.screenHeight||(state.decodeMode==='mse'?video.videoHeight:canvas.height)||1;
    if(!r.width||!r.height)return null;
    const inside=e.clientX>=r.left&&e.clientX<=r.right&&e.clientY>=r.top&&e.clientY<=r.bottom;
    if(!inside&&!allowOutside)return null;
    const px=Math.max(0,Math.min(1,(e.clientX-r.left)/r.width));
    const py=Math.max(0,Math.min(1,(e.clientY-r.top)/r.height));
    return {x:Math.max(0,Math.min(w-1,Math.round(px*w))),y:Math.max(0,Math.min(h-1,Math.round(py*h))),width:w,height:h};
  }
  function startRemoteTouch(e){
    if(!state.ws||state.ws.readyState!==WebSocket.OPEN||state.pointer)return;
    const p=canvasPoint(e);
    if(!p)return; // Ignore the black letterbox outside the phone image.
    if(state.msePlayer&&video.paused)video.play().catch(()=>{});
    try{inputLayer.setPointerCapture(e.pointerId);}catch{}
    if(e.button===2){sendControl({type:'button',action:'back'});e.preventDefault();return;}
    if(e.button===1){sendControl({type:'button',action:'home'});e.preventDefault();return;}
    sendClientDiag('info',`触控层收到 pointerdown：pointerType=${e.pointerType} id=${e.pointerId} point=${p.x},${p.y} size=${p.width}x${p.height} rect=${Math.round(inputLayer.getBoundingClientRect().width)}x${Math.round(inputLayer.getBoundingClientRect().height)} videoRect=${JSON.stringify((()=>{const r=activeSurface().getBoundingClientRect();return {left:Math.round(r.left),top:Math.round(r.top),width:Math.round(r.width),height:Math.round(r.height)}})())}`);
    if(sendControl({type:'touch',action:'down',...p}))state.pointer={...p,id:e.pointerId};
    e.preventDefault();
  }
  function flushRemoteTouchMove(){
    state.touchMoveRAF=0;
    const pending=state.pendingTouchMove;state.pendingTouchMove=null;
    if(!pending||!state.pointer||state.pointer.id!==pending.id)return;
    const p=pending.point;
    if(Math.abs(p.x-state.pointer.x)+Math.abs(p.y-state.pointer.y)<1)return;
    if(sendControl({type:'touch',action:'move',...p}))state.pointer={...p,id:pending.id};
  }
  function queueRemoteTouchMove(id,point){
    state.pendingTouchMove={id,point};
    if(!state.touchMoveRAF)state.touchMoveRAF=requestAnimationFrame(flushRemoteTouchMove);
  }
  function moveRemoteTouch(e){
    if(!state.pointer||state.pointer.id!==e.pointerId)return;
    const samples=e.getCoalescedEvents?e.getCoalescedEvents():[e];
    const sample=samples[samples.length-1]||e;
    const p=canvasPoint(sample,true);
    if(!p)return;
    queueRemoteTouchMove(e.pointerId,p);
    e.preventDefault();
  }
  function finishRemoteTouch(e,action='up'){
    if(!state.pointer||state.pointer.id!==e.pointerId)return;
    if(state.touchMoveRAF){cancelAnimationFrame(state.touchMoveRAF);state.touchMoveRAF=0;}
    flushRemoteTouchMove();
    const p=canvasPoint(e,true)||state.pointer;
    sendControl({type:'touch',action,...p});
    sendClientDiag('info',`触控层发送 pointer${action}：id=${e.pointerId} point=${p.x},${p.y} size=${p.width}x${p.height}`);
    state.pointer=null;state.pendingTouchMove=null;
    try{if(inputLayer.hasPointerCapture(e.pointerId))inputLayer.releasePointerCapture(e.pointerId);}catch{}
    e.preventDefault();
  }
  inputLayer.addEventListener('pointerdown',startRemoteTouch);
  inputLayer.addEventListener('pointermove',moveRemoteTouch);
  inputLayer.addEventListener('pointerup',e=>finishRemoteTouch(e,'up'));
  inputLayer.addEventListener('pointercancel',e=>finishRemoteTouch(e,'cancel'));
  inputLayer.addEventListener('lostpointercapture',e=>{
    if(state.pointer&&state.pointer.id===e.pointerId){if(state.touchMoveRAF){cancelAnimationFrame(state.touchMoveRAF);state.touchMoveRAF=0;}state.pendingTouchMove=null;sendControl({type:'touch',action:'cancel',...state.pointer});state.pointer=null;}
  });
  inputLayer.addEventListener('contextmenu',e=>e.preventDefault());
  inputLayer.addEventListener('wheel',e=>{
    e.preventDefault();
    const p=canvasPoint(e);
    if(p)sendControl({type:'scroll',...p,hScroll:e.deltaX/120,vScroll:e.deltaY/120});
  },{passive:false});
  // Keep a touch-event fallback for legacy browsers without Pointer Events.
  if(!('PointerEvent' in window)){
    let touchId=null;
    inputLayer.addEventListener('touchstart',e=>{
      if(touchId!==null||!state.ws||state.ws.readyState!==WebSocket.OPEN)return;
      const t=e.changedTouches[0];if(!t)return;
      const p=canvasPoint({clientX:t.clientX,clientY:t.clientY});if(!p)return;
      touchId=t.identifier;
      if(state.msePlayer&&video.paused)video.play().catch(()=>{});
      if(sendControl({type:'touch',action:'down',...p}))state.pointer={...p,id:touchId};
      e.preventDefault();
    },{passive:false});
    inputLayer.addEventListener('touchmove',e=>{
      if(touchId===null||!state.pointer)return;
      const t=[...e.changedTouches].find(x=>x.identifier===touchId);if(!t)return;
      const p=canvasPoint({clientX:t.clientX,clientY:t.clientY},true);if(!p)return;
      if(Math.abs(p.x-state.pointer.x)+Math.abs(p.y-state.pointer.y)>0)queueRemoteTouchMove(touchId,p);
      e.preventDefault();
    },{passive:false});
    const endTouch=e=>{
      if(touchId===null||!state.pointer)return;
      const t=[...e.changedTouches].find(x=>x.identifier===touchId);if(!t)return;
      const p=canvasPoint({clientX:t.clientX,clientY:t.clientY},true)||state.pointer;
      sendControl({type:'touch',action:e.type==='touchcancel'?'cancel':'up',...p});
      state.pointer=null;touchId=null;e.preventDefault();
    };
    inputLayer.addEventListener('touchend',endTouch,{passive:false});
    inputLayer.addEventListener('touchcancel',endTouch,{passive:false});
  }
  function remoteKeyTarget(){
    if(!state.serial||!$('#control-page').classList.contains('active-page'))return false;
    const active=document.activeElement;
    return !(active&&(['INPUT','TEXTAREA','SELECT'].includes(active.tagName)||active.isContentEditable)&&active!==canvas);
  }
  function remoteMetaState(e){return (e.shiftKey?1:0)|(e.altKey?2:0)|(e.ctrlKey?4096:0)|(e.metaKey?65536:0);}
  document.addEventListener('keydown',async e=>{
    if(!remoteKeyTarget())return;
    const keyLower=String(e.key||'').toLowerCase();
    if((e.ctrlKey||e.metaKey)&&keyLower==='v'){
      beginNativePaste();
      // Do not preventDefault: let Chrome dispatch its native paste event.
      return;
    }
    if(e.metaKey&&!['meta','c','x','a','z'].includes(keyLower))return;
    if(e.altKey&&!e.ctrlKey&&!['Alt','AltGraph'].includes(e.key))return;
    if(['F5','F12'].includes(e.key))return;
    if(isRemoteKey(e.key)){
      e.preventDefault();
      if(state.pressedKeys.has(e.key)){
        if(e.repeat)sendControl({type:'key',action:'down',key:e.key,repeat:1,metaState:remoteMetaState(e)});
        return;
      }
      state.pressedKeys.add(e.key);
      sendControl({type:'key',action:'down',key:e.key,repeat:0,metaState:remoteMetaState(e)});
    }
  },true);
  document.addEventListener('keyup',e=>{
    if(!state.serial||!$('#control-page').classList.contains('active-page'))return;
    if(!state.pressedKeys.has(e.key))return;
    state.pressedKeys.delete(e.key);
    sendControl({type:'key',action:'up',key:e.key,metaState:remoteMetaState(e)});
    if(isRemoteKey(e.key))e.preventDefault();
  },true);
  function releaseRemoteKeys(){for(const key of state.pressedKeys){sendControl({type:'key',action:'up',key,metaState:0});}state.pressedKeys.clear();}
  window.addEventListener('blur',releaseRemoteKeys);
  document.addEventListener('visibilitychange',()=>{if(document.hidden)releaseRemoteKeys();});
  document.addEventListener('compositionend',e=>{if(remoteKeyTarget()&&e.data){sendControl({type:'text',text:e.data});}});
  function isRemoteKey(k){return ['Enter','Backspace','Escape','Tab',' ','ArrowUp','ArrowDown','ArrowLeft','ArrowRight','Home','End','PageUp','PageDown','Delete','Insert','Shift','Control','Alt','Meta','CapsLock','ContextMenu','PrintScreen','Pause',...Array.from({length:12},(_,i)=>`F${i+1}`)].includes(k)||k.length===1;}

  $$('.tool-tab').forEach(b=>b.addEventListener('click',()=>{ $$('.tool-tab').forEach(x=>x.classList.toggle('active',x===b)); $$('.tool-panel').forEach(x=>x.classList.toggle('active',x.id===`panel-${b.dataset.tab}`)); if(b.dataset.tab==='apps')loadApps(); if(b.dataset.tab==='files')loadFiles(); if(b.dataset.tab==='server')loadScrcpyServerInfo(); }));
  async function loadFiles(path=state.filePath){state.filePath=path;$('#file-path').textContent=path;$('#file-list').innerHTML='<div class="panel-empty">正在读取…</div>';try{const r=await api(`/api/files?serial=${encodeURIComponent(state.serial)}&path=${encodeURIComponent(path)}`);$('#file-list').innerHTML=(r.entries||[]).map(f=>`<div class="file-row"><div class="file-icon">${f.type==='dir'?'▰':'▤'}</div><div class="file-name" title="${esc(f.path)}">${esc(f.name)}</div>${f.type==='dir'?`<button class="file-action" data-enter="${esc(f.path)}">打开</button>`:`<button class="file-action" data-download="${esc(f.path)}">下载</button>`}</div>`).join('')||'<div class="panel-empty">此目录为空</div>';$$('[data-enter]').forEach(b=>b.onclick=()=>loadFiles(b.dataset.enter));$$('[data-download]').forEach(b=>b.onclick=()=>downloadRemote(b.dataset.download));}catch(e){$('#file-list').innerHTML=`<div class="panel-empty">${esc(e.message)}</div>`;}}
  $('#file-refresh').addEventListener('click',()=>loadFiles());
  $('#file-up').addEventListener('click',()=>{const up=state.filePath.replace(/\/$/,'').split('/').slice(0,-1).join('/')||'/';loadFiles(up);});
  $('#file-upload').addEventListener('change',async e=>{const file=e.target.files[0];if(!file)return;const fd=new FormData();fd.append('serial',state.serial);fd.append('path',state.filePath);fd.append('file',file);try{await api('/api/file/upload',{method:'POST',body:fd});toast('文件已上传','success');loadFiles();}catch(err){toast(err.message,'error');}e.target.value='';});
  async function downloadRemote(path){try{const res=await fetch(`/api/file/download?serial=${encodeURIComponent(state.serial)}&path=${encodeURIComponent(path)}`,{credentials:'same-origin'});if(!res.ok)throw new Error(await res.text());const blob=await res.blob();downloadBlob(blob,path.split('/').pop()||'download.bin');}catch(e){toast(e.message,'error');}}
  function downloadBlob(blob,name){const a=document.createElement('a');const url=URL.createObjectURL(blob);a.href=url;a.download=name;document.body.append(a);a.click();a.remove();setTimeout(()=>URL.revokeObjectURL(url),1000);}
  async function loadApps(){ $('#app-list').innerHTML='<div class="panel-empty">正在读取应用列表…</div>';try{const r=await api(`/api/apps?serial=${encodeURIComponent(state.serial)}`);$('#app-list').innerHTML=(r.apps||[]).map(p=>`<div class="app-row"><div class="app-package" title="${esc(p)}">${esc(p)}</div><button class="file-action" data-launch="${esc(p)}">启动</button></div>`).join('')||'<div class="panel-empty">没有发现第三方应用</div>';$$('[data-launch]').forEach(b=>b.onclick=async()=>{try{await api('/api/app/launch',{method:'POST',body:JSON.stringify({serial:state.serial,package:b.dataset.launch})});toast('启动命令已发送','success');}catch(e){toast(e.message,'error');}});}catch(e){$('#app-list').innerHTML=`<div class="panel-empty">${esc(e.message)}</div>`;}}
  $('#apps-refresh').addEventListener('click',loadApps);
  $('#apk-install').addEventListener('change',async e=>{const file=e.target.files[0];if(!file)return;const fd=new FormData();fd.append('serial',state.serial);fd.append('file',file);toast(`正在安装 ${file.name}…`);try{const r=await api('/api/apk/install',{method:'POST',body:fd});toast(r.message||'APK 安装完成','success');loadApps();}catch(err){toast(err.message,'error');}e.target.value='';});
  async function loadScrcpyServerInfo(){
    const box=$('#scrcpy-server-info');box.textContent='正在读取…';
    try{const info=await api('/api/scrcpy-server/info');box.innerHTML=`<div class="file-row"><div class="file-name"><b>${esc(info.version)}</b><small>来源：${esc(info.source)} · SHA256：${esc(info.sha256||'未知')}</small></div></div>`;}
    catch(err){box.textContent=err.message;}
  }
  $('#scrcpy-server-refresh').addEventListener('click',loadScrcpyServerInfo);
  $('#scrcpy-server-check').addEventListener('click',async()=>{
    const status=$('#scrcpy-server-status'),update=$('#scrcpy-server-update');status.textContent='正在查询官方 GitHub Release…';update.disabled=true;
    try{const info=await api('/api/scrcpy-server/check');status.textContent=`官方最新：${info.latestVersion}；当前客户端：${info.currentVersion}。`+(info.compatible?'版本兼容，可以在线下载并校验。':'版本不兼容，必须先升级 GoMirror 客户端，不能单独替换 Server。');update.disabled=!info.compatible||!info.assetUrl||!info.sha256;}
    catch(err){status.textContent=err.message;toast(err.message,'error');}
  });
  $('#scrcpy-server-update').addEventListener('click',async()=>{
    const btn=$('#scrcpy-server-update'),status=$('#scrcpy-server-status');btn.disabled=true;status.textContent='正在下载官方 Server 并校验 SHA-256…';
    try{const result=await api('/api/scrcpy-server/update',{method:'POST',body:JSON.stringify({})});status.textContent=`在线更新完成：${result.server.version}，SHA-256=${result.server.sha256}。新会话将使用该版本。`;await loadScrcpyServerInfo();toast('scrcpy-server 更新成功','success');}
    catch(err){status.textContent=err.message;toast(err.message,'error');}
    finally{btn.disabled=false;}
  });
  $('#scrcpy-server-upload').addEventListener('change',async e=>{
    const file=e.target.files[0];if(!file)return;const fd=new FormData();fd.append('file',file);const status=$('#scrcpy-server-status');status.textContent=`正在上传并校验 ${file.name}…`;
    try{const result=await api('/api/scrcpy-server/upload',{method:'POST',body:fd});status.textContent=`自定义 Server 已启用：${result.server.version}，SHA-256=${result.server.sha256}`;await loadScrcpyServerInfo();toast('自定义 Server 已启用','success');}
    catch(err){status.textContent=err.message;toast(err.message,'error');}
    e.target.value='';
  });
  $('#scrcpy-server-rollback').addEventListener('click',async()=>{if(!confirm('确定回滚到上一版自定义 scrcpy-server？'))return;try{const r=await api('/api/scrcpy-server/rollback',{method:'POST',body:JSON.stringify({})});$('#scrcpy-server-status').textContent=`已回滚：${r.server.version}`;await loadScrcpyServerInfo();toast('Server 回滚成功','success');}catch(err){$('#scrcpy-server-status').textContent=err.message;toast(err.message,'error');}});
  $('#scrcpy-server-reset').addEventListener('click',async()=>{if(!confirm('确定删除自定义版本并恢复内置 scrcpy-server？'))return;try{const r=await api('/api/scrcpy-server/reset',{method:'POST',body:JSON.stringify({})});$('#scrcpy-server-status').textContent=`已恢复内置版本：${r.server.version}`;await loadScrcpyServerInfo();toast('已恢复内置 Server','success');}catch(err){$('#scrcpy-server-status').textContent=err.message;toast(err.message,'error');}});
  $('#shell-form').addEventListener('submit',async e=>{e.preventDefault();const input=$('#shell-command');const command=input.value.trim();if(!command)return;const out=$('#shell-output');out.textContent+=`\n\n$ ${command}\n执行中…`;out.scrollTop=out.scrollHeight;input.value='';try{const r=await api('/api/shell',{method:'POST',body:JSON.stringify({serial:state.serial,command})});out.textContent=out.textContent.replace('执行中…',r.output||'(命令执行完成，无输出)');}catch(err){out.textContent=out.textContent.replace('执行中…',`错误：${err.message}`);}out.scrollTop=out.scrollHeight;});

(async () => {
  try {
    const response = await fetch(`/api/version?ts=${Date.now()}`, {
      cache: 'no-store'
    });

    if (!response.ok) {
      throw new Error(`HTTP ${response.status}`);
    }

    const v = await response.json();

    state.serverVersion = String(v.version || '');

    const commitTitle =
      `Git commit ${v.gitHash || ''} · ${v.commitCount || '0'}\n` +
      `${v.gitMessage || '无提交说明'}`;

    const scrcpyVersion = v.scrcpyVersion || '';
    const scrcpyPath = v.scrcpyPath || '';

    // 页面版本
    $('#version').textContent = `v${v.version}`;

    // 页脚版本信息
    $('#footer-version').textContent =
      `v${v.version} · ${v.gitHash || 'unknown'} · ` +
      (scrcpyVersion ? `scrcpy ${scrcpyVersion}` : 'scrcpy-server 未找到');

    // 鼠标悬停显示完整构建信息
    $('#footer-version').title =
      `${commitTitle}\n` +
      `scrcpy-server: ${scrcpyVersion || '未找到'}\n` +
      `Resource: ${scrcpyPath || '未找到'}`;

    $('#version').title = commitTitle;

    $('#build-date').textContent = v.buildDate || 'Go backend';
    $('#server-address').textContent = location.host;

    document.documentElement.dataset.gomirrorVersion = v.version;
    document.documentElement.dataset.gomirrorClientVersion = CLIENT_BUILD_VERSION;

    // 前后端版本不一致提示
    if (String(v.version) !== CLIENT_BUILD_VERSION) {
      $('#footer-version').textContent =
        `前端 ${CLIENT_BUILD_VERSION} / 服务端 ${v.version}（版本不一致）`;

      $('#footer-version').style.color = '#fb7185';
    }
  } catch (e) {
    console.error('[GoMirror] 版本信息读取失败:', e);
    $('#footer-version').textContent = '版本信息读取失败';
    $('#footer-version').title = String(e);
  }

  checkAuth();
})();
})();
