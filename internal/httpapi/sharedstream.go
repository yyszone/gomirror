package httpapi

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"time"

	"gomirror/internal/scrcpy"
	h264stream "gomirror/internal/stream"
)

// streamDimensions are shared by every browser viewing the same Android device.
type streamDimensions struct {
	mu     sync.RWMutex
	width  int
	height int
}

func (d *streamDimensions) Set(width, height int) {
	d.mu.Lock()
	d.width, d.height = width, height
	d.mu.Unlock()
}

func (d *streamDimensions) Get() (int, int) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.width, d.height
}

const streamViewerQueueSize = 12 // about 200-400ms at normal frame rates; keep the newest image responsive.

type streamPacket struct {
	opcode     byte
	flags      byte
	pts        uint64
	data       []byte
	enqueuedAt time.Time
}

type streamViewer struct {
	id            uint64
	conn          net.Conn
	out           *wsOutput
	queue         chan streamPacket
	ctx           context.Context
	cancel        context.CancelFunc
	once          sync.Once
	waitingKey    bool // after dropping queued H.264 deltas, wait for the next IDR
	droppedFrames uint64
}

func (v *streamViewer) close() {
	if v == nil {
		return
	}
	v.once.Do(func() {
		v.cancel()
		_ = v.conn.Close()
	})
}

// deviceStream owns one upstream scrcpy session and fans its H.264 packets out
// to independent browser WebSockets. A slow tab can only fill its own queue.
type deviceStream struct {
	server           *Server
	serial           string
	mode             string
	profile          string
	automaticProfile bool

	ctx       context.Context
	cancel    context.CancelFunc
	ready     chan struct{}
	readyOnce sync.Once
	startErr  error

	mu           sync.Mutex
	viewers      map[*streamViewer]struct{}
	nextViewerID uint64
	controller   *scrcpy.Controller
	dimensions   streamDimensions
	session      *scrcpy.Session
	runCancel    context.CancelFunc
	runDone      chan struct{}
	latestMeta   *streamPacket
	latestConfig *streamPacket
	latestKey    *streamPacket
	touchOwner   *streamViewer
	closed       bool
	restartMu    sync.Mutex
}

func (d *deviceStream) markReady(err error) {
	d.mu.Lock()
	d.startErr = err
	d.mu.Unlock()
	d.readyOnce.Do(func() { close(d.ready) })
}

func (d *deviceStream) startInitial(mode, profile string, automatic bool) error {
	d.restartMu.Lock()
	defer d.restartMu.Unlock()
	if err := d.startSessionLocked(mode, profile); err != nil {
		return err
	}
	d.mu.Lock()
	d.automaticProfile = automatic
	d.mu.Unlock()
	return nil
}

func (d *deviceStream) startSessionLocked(mode, profile string) error {
	if d.ctx.Err() != nil {
		return errors.New("设备共享投屏已取消")
	}
	cfg := scrcpy.Config{
		ADBPath: d.server.adb.Path,
		Serial:  d.serial,
		DataDir: d.server.cfg.DataDir,
		MaxSize: d.server.cfg.MaxSize,
		MaxFPS:  d.server.cfg.MaxFPS,
		BitRate: d.server.cfg.BitRate,
	}
	cfg = applyStreamProfile(cfg, mode, profile)
	d.server.logs.Log("info", "stream", "设备 %s：启动共享 scrcpy 上游；画质=%s 解码参考=%s maxSize=%d maxFPS=%d bitRate=%d iFrameInterval=%ds", d.serial, profile, mode, cfg.MaxSize, cfg.MaxFPS, cfg.BitRate, cfg.IFrameInterval)

	runCtx, runCancel := context.WithCancel(d.ctx)
	session, err := scrcpy.Start(runCtx, cfg)
	if err != nil {
		runCancel()
		return err
	}

	d.mu.Lock()
	d.mode = mode
	d.profile = profile
	d.session = session
	d.runCancel = runCancel
	d.runDone = make(chan struct{})
	if d.controller == nil {
		d.controller = &scrcpy.Controller{Conn: session.Control}
	} else {
		d.controller.ReplaceConn(session.Control)
	}
	d.dimensions.Set(0, 0)
	d.latestMeta, d.latestConfig, d.latestKey = nil, nil, nil
	done := d.runDone
	d.mu.Unlock()

	d.server.logs.Log("info", "stream", "设备 %s：共享 scrcpy 上游已建立，后续浏览器将复用此视频/控制通道", d.serial)
	go d.runSession(runCtx, runCancel, session, done)
	return nil
}

func (d *deviceStream) runSession(ctx context.Context, cancel context.CancelFunc, session *scrcpy.Session, done chan struct{}) {
	defer close(done)
	go func() {
		<-ctx.Done()
		session.Close()
	}()
	go func() {
		err := session.ReadDeviceMessages(ctx,
			func(value string) {
				p, _ := json.Marshal(map[string]string{"type": "clipboard", "text": value})
				d.broadcast(streamPacket{opcode: 1, data: p})
			},
			func(seq uint64) {
				p, _ := json.Marshal(map[string]any{"type": "clipboard-ack", "sequence": seq})
				d.broadcast(streamPacket{opcode: 1, data: p})
			},
		)
		if err != nil && ctx.Err() == nil {
			d.server.logs.Log("warn", "control", "设备 %s scrcpy 设备消息通道结束：%v", d.serial, err)
		}
	}()

	sink := &sharedH264Sink{device: d, started: time.Now(), report: time.Now()}
	err := h264stream.PumpScrcpy(ctx, session.Video, sink)
	cancel()
	session.Close()
	if err != nil && ctx.Err() == nil {
		d.server.logs.Log("error", "stream", "设备 %s 共享 scrcpy 视频上游中断：%v", d.serial, err)
		d.fail(err)
	}
}

func (d *deviceStream) addViewer(v *streamViewer) (int, string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.ctx.Err() != nil {
		return 0, "", errors.New("设备共享投屏已经关闭，请重新连接")
	}
	d.nextViewerID++
	v.id = d.nextViewerID
	d.viewers[v] = struct{}{}
	// A late-joining browser needs the stream size and codec config, followed by
	// the latest IDR frame. It can then decode immediately without restarting
	// the Android encoder or disturbing other viewers.
	v.waitingKey = d.latestKey == nil
	for _, packet := range []*streamPacket{d.latestMeta, d.latestConfig, d.latestKey} {
		if packet == nil {
			continue
		}
		queued := *packet
		queued.enqueuedAt = time.Now()
		select {
		case v.queue <- queued:
		default:
			delete(d.viewers, v)
			return 0, "", errors.New("初始化共享视频队列失败，请重新连接")
		}
	}
	return len(d.viewers), d.profile, nil
}

func (d *deviceStream) acquireTouch(v *streamViewer) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.ctx.Err() != nil {
		return errors.New("设备共享投屏已关闭")
	}
	if d.touchOwner != nil && d.touchOwner != v {
		return errors.New("另一浏览器正在进行触控操作，请等当前点击/滑动结束后再操作")
	}
	d.touchOwner = v
	return nil
}

func (d *deviceStream) ownsTouch(v *streamViewer) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.touchOwner == v
}

func (d *deviceStream) finishTouch(v *streamViewer) {
	d.mu.Lock()
	if d.touchOwner == v {
		d.touchOwner = nil
	}
	d.mu.Unlock()
}

func (d *deviceStream) releaseTouch(v *streamViewer) {
	d.mu.Lock()
	if d.touchOwner != v {
		d.mu.Unlock()
		return
	}
	d.touchOwner = nil
	controller := d.controller
	d.mu.Unlock()
	width, height := d.dimensions.Get()
	if controller != nil && width > 0 && height > 0 {
		if err := controller.Touch(3, 0, 0, width, height); err != nil {
			d.server.logs.Log("warn", "control", "设备 %s 浏览器离开时释放触控状态失败：%v", d.serial, err)
		} else {
			d.server.logs.Log("info", "control", "设备 %s：已释放离开浏览器遗留的按压状态", d.serial)
		}
	}
}

func (d *deviceStream) detachViewer(v *streamViewer) {
	d.releaseTouch(v)
	v.close()
	d.mu.Lock()
	delete(d.viewers, v)
	idle := len(d.viewers) == 0 && !d.closed
	if idle {
		d.closed = true
	}
	d.mu.Unlock()
	if idle {
		d.server.logs.Log("info", "stream", "设备 %s 最后一个浏览器已离开，正在释放共享 scrcpy 上游", d.serial)
		d.server.removeDeviceStream(d)
		d.cancel()
		d.mu.Lock()
		session := d.session
		d.mu.Unlock()
		if session != nil {
			session.Close()
		}
	}
}

func (d *deviceStream) shutdown(reason string) {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		d.cancel()
		return
	}
	d.closed = true
	viewers := make([]*streamViewer, 0, len(d.viewers))
	for v := range d.viewers {
		viewers = append(viewers, v)
	}
	d.viewers = make(map[*streamViewer]struct{})
	session := d.session
	d.mu.Unlock()
	if reason != "" {
		d.server.logs.Log("info", "stream", "设备 %s 共享投屏关闭：%s", d.serial, reason)
	}
	d.cancel()
	for _, v := range viewers {
		v.close()
	}
	if session != nil {
		session.Close()
	}
}

func (d *deviceStream) reconfigure(profile string, automatic bool) error {
	profile = normalizeStreamProfile(profile)
	if profile == "auto" {
		return errors.New("自动画质必须由发起切换的浏览器根据网络位置解析")
	}
	d.restartMu.Lock()
	defer d.restartMu.Unlock()

	d.mu.Lock()
	if d.closed || d.ctx.Err() != nil {
		d.mu.Unlock()
		return errors.New("设备共享投屏已关闭")
	}
	if d.profile == profile {
		d.automaticProfile = automatic
		d.mu.Unlock()
		return nil
	}
	oldCancel, oldSession, oldDone := d.runCancel, d.session, d.runDone
	mode := d.mode
	touchOwner := d.touchOwner
	d.touchOwner = nil
	controller := d.controller
	d.mu.Unlock()

	if touchOwner != nil && controller != nil {
		width, height := d.dimensions.Get()
		if width > 0 && height > 0 {
			if err := controller.Touch(3, 0, 0, width, height); err != nil {
				d.server.logs.Log("warn", "control", "设备 %s 切换画质前释放触控状态失败：%v", d.serial, err)
			} else {
				d.server.logs.Log("info", "control", "设备 %s：切换画质前已取消其他浏览器遗留的触控", d.serial)
			}
		}
	}
	d.server.logs.Log("info", "stream", "设备 %s：浏览器请求切换共享画质为 %s；将同步影响当前所有观看窗口", d.serial, profile)
	changing, _ := json.Marshal(map[string]any{"type": "stream-restarting", "profile": profile, "message": "正在为所有浏览器切换共享画质"})
	d.broadcastAndFlush(streamPacket{opcode: 1, data: changing})
	if oldCancel != nil {
		oldCancel()
	}
	if oldSession != nil {
		oldSession.Close()
	}
	if oldDone != nil {
		select {
		case <-oldDone:
		case <-time.After(5 * time.Second):
			d.server.logs.Log("warn", "stream", "设备 %s 旧画质会话未在 5 秒内完全退出，继续启动新会话", d.serial)
		}
	}
	if err := d.startSessionLocked(mode, profile); err != nil {
		failed, _ := json.Marshal(map[string]any{"type": "error", "error": "切换画质失败：" + err.Error()})
		d.broadcast(streamPacket{opcode: 1, data: failed})
		// The old upstream has already been closed. Do not leave a dead shared
		// entry that future tabs might mistakenly join as an active session.
		d.server.removeDeviceStream(d)
		d.shutdown("画质切换失败，已释放失效共享会话")
		return err
	}
	d.mu.Lock()
	d.automaticProfile = automatic
	d.mu.Unlock()
	changed, _ := json.Marshal(map[string]any{"type": "profile-changed", "profile": profile})
	d.broadcast(streamPacket{opcode: 1, data: changed})
	return nil
}

func (d *deviceStream) broadcastAndFlush(p streamPacket) {
	d.mu.Lock()
	for v := range d.viewers {
		v.waitingKey = true
		for {
			select {
			case <-v.queue:
			default:
				goto drained
			}
		}
	drained:
		queued := p
		queued.enqueuedAt = time.Now()
		select {
		case v.queue <- queued:
		default:
		}
	}
	d.mu.Unlock()
}

func (d *deviceStream) broadcast(p streamPacket) {
	d.mu.Lock()
	if p.opcode == 2 {
		switch p.flags {
		case 4:
			copy := p
			d.latestMeta = &copy
		case 1:
			copy := p
			d.latestConfig = &copy
		case 2:
			copy := p
			d.latestKey = &copy
		}
	}
	for v := range d.viewers {
		d.enqueueViewerLocked(v, p)
	}
	d.mu.Unlock()
}

// enqueueViewerLocked keeps each browser's queue bounded without disconnecting
// it just because a WAN link briefly slows down. Once queued H.264 reference
// frames are discarded, delta frames are skipped until the next IDR keyframe.
// The metadata and SPS/PPS config are replayed so the browser can recover.
func (d *deviceStream) enqueueViewerLocked(v *streamViewer, p streamPacket) {
	queued := p
	queued.enqueuedAt = time.Now()
	isVideo := p.opcode == 2
	isMeta := isVideo && p.flags&4 != 0
	isConfig := isVideo && p.flags&1 != 0
	isKey := isVideo && p.flags&2 != 0

	if isVideo && v.waitingKey && !isMeta && !isConfig && !isKey {
		v.droppedFrames++
		return
	}

	select {
	case v.queue <- queued:
		if isKey {
			v.waitingKey = false
		}
		return
	default:
	}

	// Queue is saturated: discard stale packets, replay stream metadata/config,
	// then wait for the next complete IDR instead of killing the WebSocket.
	for {
		select {
		case <-v.queue:
		default:
			goto drained
		}
	}

drained:
	v.waitingKey = true
	v.droppedFrames++
	gap := &streamPacket{opcode: 1, data: []byte(`{"type":"stream-gap"}`)}
	push := func(packet *streamPacket) {
		if packet == nil {
			return
		}
		copy := *packet
		copy.enqueuedAt = time.Now()
		select {
		case v.queue <- copy:
		default:
		}
	}
	push(gap)
	push(d.latestMeta)
	push(d.latestConfig)
	if isKey {
		push(&queued)
		v.waitingKey = false
	} else if !isVideo {
		push(&queued)
	} else if isMeta || isConfig {
		// The current metadata/config packet is already represented by the
		// latest cached pointer pushed above.
	}
}

func (d *deviceStream) writeViewer(v *streamViewer) error {
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	statsTicker := time.NewTicker(5 * time.Second)
	defer statsTicker.Stop()
	var frames, bytesSent, slowWrites uint64
	var writeTotal, writeMax, queueWaitTotal, queueWaitMax time.Duration
	for {
		select {
		case <-v.ctx.Done():
			return nil
		case <-d.ctx.Done():
			return nil
		case <-ticker.C:
			if err := v.out.send(9, []byte("gomirror-keepalive")); err != nil {
				return err
			}
		case <-statsTicker.C:
			d.mu.Lock()
			droppedFrames := v.droppedFrames
			v.droppedFrames = 0
			d.mu.Unlock()
			if frames > 0 || droppedFrames > 0 {
				avg := time.Duration(0)
				if frames > 0 {
					avg = writeTotal / time.Duration(frames)
				}
				queueAvg := time.Duration(0)
				if frames > 0 {
					queueAvg = queueWaitTotal / time.Duration(frames)
				}
				d.server.logs.Log("info", "stream", "设备 %s 浏览器 #%d 下行统计：FPS=%.1f 流量=%.2fMiB 写入均值=%s 峰值=%s 慢写入=%d 丢弃帧=%d 排队均值=%s 峰值=%s 队列=%d/%d", d.serial, v.id, float64(frames)/5, float64(bytesSent)/(1024*1024), avg, writeMax, slowWrites, droppedFrames, queueAvg, queueWaitMax, len(v.queue), cap(v.queue))
				frames, bytesSent, slowWrites, writeTotal, writeMax, queueWaitTotal, queueWaitMax = 0, 0, 0, 0, 0, 0, 0
			}
		case p := <-v.queue:
			started := time.Now()
			if !p.enqueuedAt.IsZero() {
				wait := started.Sub(p.enqueuedAt)
				queueWaitTotal += wait
				if wait > queueWaitMax {
					queueWaitMax = wait
				}
			}
			var err error
			if p.opcode == 2 {
				err = v.out.sendVideo(p.flags, p.pts, p.data)
				frames++
				bytesSent += uint64(len(p.data))
			} else {
				err = v.out.send(p.opcode, p.data)
			}
			elapsed := time.Since(started)
			if p.opcode == 2 {
				writeTotal += elapsed
				if elapsed > writeMax {
					writeMax = elapsed
				}
				if elapsed > 100*time.Millisecond {
					slowWrites++
				}
			}
			if err != nil {
				return err
			}
		}
	}
}

func (d *deviceStream) fail(err error) {
	p, _ := json.Marshal(map[string]any{"type": "error", "error": "设备视频上游中断：" + err.Error()})
	d.broadcast(streamPacket{opcode: 1, data: p})
	go func() {
		time.Sleep(350 * time.Millisecond)
		d.server.removeDeviceStream(d)
		d.shutdown("视频上游异常退出")
	}()
}

func (d *deviceStream) publishVideo(flags byte, pts uint64, payload []byte) {
	owned := append([]byte(nil), payload...)
	d.broadcast(streamPacket{opcode: 2, flags: flags, pts: pts, data: owned})
}

func (d *deviceStream) profileSnapshot() (string, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.profile, len(d.viewers)
}

type sharedH264Sink struct {
	device  *deviceStream
	frames  uint64
	keys    uint64
	bytes   uint64
	started time.Time
	report  time.Time
}

func (s *sharedH264Sink) Session(width, height int) error {
	s.device.dimensions.Set(width, height)
	var meta [8]byte
	binary.BigEndian.PutUint32(meta[:4], uint32(width))
	binary.BigEndian.PutUint32(meta[4:], uint32(height))
	s.device.broadcast(streamPacket{opcode: 2, flags: 4, data: append([]byte(nil), meta[:]...)})
	s.device.server.logs.Log("info", "stream", "设备 %s 共享视频画面尺寸：%dx%d", s.device.serial, width, height)
	return nil
}

func (s *sharedH264Sink) Config(payload []byte) error {
	s.device.server.logs.Log("info", "stream", "设备 %s 共享 H.264 配置：%d bytes", s.device.serial, len(payload))
	s.device.publishVideo(1, 0, payload)
	return nil
}

func (s *sharedH264Sink) Frame(payload []byte, key bool, pts int64) error {
	flags := byte(0)
	if key {
		flags = 2
		s.keys++
	}
	s.frames++
	s.bytes += uint64(len(payload))
	s.device.publishVideo(flags, uint64(pts), payload)
	now := time.Now()
	if s.started.IsZero() {
		s.started, s.report = now, now
	}
	if now.Sub(s.report) >= 5*time.Second {
		elapsed := now.Sub(s.report).Seconds()
		profile, viewers := s.device.profileSnapshot()
		s.device.server.logs.Log("info", "stream", "设备 %s 共享上游统计：画质=%s 窗口=%d 帧=%d 关键帧=%d 总量=%.2fMiB 区间FPS=%.1f 平均FPS=%.1f", s.device.serial, profile, viewers, s.frames, s.keys, float64(s.bytes)/(1024*1024), float64(s.frames)/max(0.001, elapsed), float64(s.frames)/max(0.001, now.Sub(s.started).Seconds()))
		s.report = now
	}
	return nil
}

var _ h264stream.Sink = (*sharedH264Sink)(nil)
