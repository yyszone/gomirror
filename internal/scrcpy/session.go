package scrcpy

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const remoteServerPath = "/data/local/tmp/gomirror-scrcpy-server.jar"

// Config describes one low-latency Android streaming session.
type Config struct {
	ADBPath        string
	Serial         string
	DataDir        string
	MaxSize        int
	MaxFPS         int
	BitRate        int
	IFrameInterval int // seconds between IDR frames; lower values recover faster, higher values save bandwidth
}

// Session owns the Android scrcpy process, its two ADB forward sockets and
// the automatically allocated host port. Closing it releases every resource.
type Session struct {
	Video   net.Conn
	Audio   net.Conn
	Control net.Conn

	adbPath    string
	serial     string
	port       int
	socketName string
	cmd        *exec.Cmd
	cancel     context.CancelFunc
	wait       chan error
	serverLog  *limitedLogWriter
	once       sync.Once
}

func Start(parent context.Context, cfg Config) (*Session, error) {
	if cfg.ADBPath == "" || cfg.Serial == "" {
		return nil, errors.New("ADB 路径或设备序列号为空")
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Minute)
	defer cancel()

	serverPath, err := EnsureServer(ctx, cfg.DataDir)
	if err != nil {
		return nil, err
	}
	if out, err := runADB(ctx, cfg.ADBPath, cfg.Serial, "push", serverPath, remoteServerPath); err != nil {
		return nil, fmt.Errorf("推送 scrcpy-server 到手机失败：%s", adbOutputError(out, err))
	}

	scid, err := newSCID()
	if err != nil {
		return nil, err
	}
	socketName := "scrcpy_" + scid

	// Ask the ADB server to choose an unused TCP port (tcp:0). This removes
	// the old random-port race that produced "cannot bind listener".
	remoteSocket := "localabstract:" + socketName
	forwardOut, err := runADB(ctx, cfg.ADBPath, cfg.Serial, "forward", "--no-rebind", "tcp:0", remoteSocket)
	if err != nil {
		// Some ADB builds can report an error after partially creating a
		// mapping. Remove only the mapping for this unique scrcpy socket.
		removeForwardByRemote(cfg.ADBPath, cfg.Serial, remoteSocket)
		return nil, fmt.Errorf("创建 ADB 自动端口转发失败：%s。请更新 Android Platform Tools，并运行 adb forward --list 检查转发", adbOutputError(forwardOut, err))
	}
	port, err := parseAllocatedPort(string(forwardOut))
	if err != nil {
		removeForwardByRemote(cfg.ADBPath, cfg.Serial, remoteSocket)
		return nil, fmt.Errorf("ADB 已执行转发，但未返回有效端口（输出：%q）：%w。请升级 Android Platform Tools", strings.TrimSpace(string(forwardOut)), err)
	}

	sessionCtx, sessionCancel := context.WithCancel(parent)
	args := buildServerArgs(cfg, scid)
	cmd := exec.CommandContext(sessionCtx, cfg.ADBPath, args...)
	logOut := &limitedLogWriter{limit: 32 << 10}
	cmd.Stdout, cmd.Stderr = logOut, logOut
	s := &Session{adbPath: cfg.ADBPath, serial: cfg.Serial, port: port, socketName: socketName, cmd: cmd, cancel: sessionCancel, wait: make(chan error, 1), serverLog: logOut}
	if err := cmd.Start(); err != nil {
		sessionCancel()
		removeForward(cfg.ADBPath, cfg.Serial, port)
		return nil, fmt.Errorf("启动手机 scrcpy-server 失败：%w", err)
	}
	go func() {
		err := cmd.Wait()
		s.wait <- err
		close(s.wait)
	}()

	// tunnel_forward=true makes the Android server listen on its abstract
	// local socket; adb forward then connects host TCP clients to it. Without
	// this option the server tries to connect to a socket that nobody listens
	// on, exits immediately, and the browser sees EOF before the H.264 header.
	if err := waitForRemoteSocket(sessionCtx, cfg.ADBPath, cfg.Serial, socketName, s.wait); err != nil {
		detail := s.Diagnostics()
		s.Close()
		return nil, fmt.Errorf("等待 scrcpy Android socket 就绪失败：%w%s", err, detail)
	}

	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	video, err := dialForward(sessionCtx, address, s.wait)
	if err != nil {
		detail := s.Diagnostics()
		s.Close()
		return nil, fmt.Errorf("连接 ADB 视频通道失败：%w%s", err, detail)
	}
	s.Video = video
	// scrcpy opens its sockets in strict order: video, audio, then control.
	// Even when Android cannot capture audio (for example Android 10), the
	// audio socket reports a disabled-stream marker and video continues.
	audio, err := dialForward(sessionCtx, address, s.wait)
	if err != nil {
		detail := s.Diagnostics()
		s.Close()
		return nil, fmt.Errorf("连接 ADB 音频通道失败：%w%s", err, detail)
	}
	s.Audio = audio
	control, err := dialForward(sessionCtx, address, s.wait)
	if err != nil {
		detail := s.Diagnostics()
		s.Close()
		return nil, fmt.Errorf("连接 ADB 控制通道失败：%w%s", err, detail)
	}
	s.Control = control
	return s, nil
}

func buildServerArgs(cfg Config, scid string) []string {
	return []string{"-s", cfg.Serial, "shell", "CLASSPATH=" + remoteServerPath,
		"app_process", "/", "com.genymobile.scrcpy.Server", Version,
		"scid=" + scid, "log_level=debug", "video=true", "audio=true", "audio_source=output", "audio_codec=opus", "audio_bit_rate=64000", "control=true",
		"video_codec=h264", "video_bit_rate=" + strconv.Itoa(defaultInt(cfg.BitRate, 6_000_000)),
		// A short GOP makes MSE/browser decoder recovery practical. With the
		// default long keyframe interval, losing one reference frame could leave
		// a browser frozen for many seconds while it waits for the next IDR.
		"video_codec_options=i-frame-interval=" + strconv.Itoa(defaultInt(cfg.IFrameInterval, 1)),
		"max_size=" + strconv.Itoa(defaultInt(cfg.MaxSize, 1280)),
		"max_fps=" + strconv.Itoa(defaultInt(cfg.MaxFPS, 30)),
		"tunnel_forward=true", "send_device_meta=false", "send_frame_meta=true", "send_dummy_byte=false", "send_stream_meta=true",
	}
}

func waitForRemoteSocket(ctx context.Context, adbPath, serial, socketName string, processDone <-chan error) error {
	deadline := time.NewTimer(12 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(160 * time.Millisecond)
	defer ticker.Stop()
	var lastErr error
	for {
		checkCtx, cancel := context.WithTimeout(ctx, 1800*time.Millisecond)
		out, err := runADB(checkCtx, adbPath, serial, "shell", "cat", "/proc/net/unix")
		cancel()
		if err == nil && containsAbstractSocket(string(out), socketName) {
			return nil
		}
		if err != nil {
			lastErr = err
		}
		select {
		case processErr, ok := <-processDone:
			if !ok {
				return errors.New("scrcpy-server 进程已提前退出")
			}
			if processErr != nil {
				return fmt.Errorf("scrcpy-server 进程提前退出：%w", processErr)
			}
			return errors.New("scrcpy-server 进程提前正常结束，但未创建监听 socket")
		default:
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			if lastErr != nil {
				return fmt.Errorf("12 秒内未发现 @%s（最后一次检测错误：%v）", socketName, lastErr)
			}
			return fmt.Errorf("12 秒内未在 /proc/net/unix 发现 @%s", socketName)
		case <-ticker.C:
		}
	}
}

func containsAbstractSocket(procNetUnix, name string) bool {
	for _, line := range strings.Split(procNetUnix, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 7 && (fields[len(fields)-1] == "@"+name || fields[len(fields)-1] == name) {
			return true
		}
		if strings.Contains(line, "@"+name) {
			return true
		}
	}
	return false
}

func (s *Session) Diagnostics() string {
	if s == nil {
		return ""
	}
	var parts []string
	parts = append(parts, fmt.Sprintf("设备=%s，ADB 本地端口=tcp:%d，Android socket=@%s", s.serial, s.port, s.socketName))
	if s.serverLog != nil {
		if raw := s.serverLog.RawString(); raw != "" {
			parts = append(parts, "scrcpy-server 日志："+raw)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	cmd := exec.CommandContext(ctx, s.adbPath, "forward", "--list")
	out, err := cmd.CombinedOutput()
	cancel()
	if err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			f := strings.Fields(line)
			if len(f) == 3 && f[0] == s.serial && f[1] == "tcp:"+strconv.Itoa(s.port) {
				parts = append(parts, "ADB forward："+line)
			}
		}
	}
	return "；" + strings.Join(parts, "；")
}

func (s *Session) Close() {
	s.once.Do(func() {
		if s.Video != nil {
			_ = s.Video.Close()
		}
		if s.Audio != nil {
			_ = s.Audio.Close()
		}
		if s.Control != nil {
			_ = s.Control.Close()
		}
		if s.cancel != nil {
			s.cancel()
		}
		removeForward(s.adbPath, s.serial, s.port)
		if s.cmd != nil && s.cmd.Process != nil {
			select {
			case <-s.wait:
			case <-time.After(2 * time.Second):
				_ = s.cmd.Process.Kill()
				select {
				case <-s.wait:
				case <-time.After(time.Second):
				}
			}
		}
	})
}

func dialForward(ctx context.Context, address string, processDone <-chan error) (net.Conn, error) {
	deadline := time.NewTimer(18 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(120 * time.Millisecond)
	defer ticker.Stop()
	var last error
	for {
		conn, err := net.DialTimeout("tcp", address, 700*time.Millisecond)
		if err == nil {
			// Disable Nagle on both scrcpy channels. Control packets are tiny
			// and must not wait for a delayed-ACK cycle behind video traffic.
			if tcp, ok := conn.(*net.TCPConn); ok {
				_ = tcp.SetNoDelay(true)
				_ = tcp.SetKeepAlive(true)
				_ = tcp.SetKeepAlivePeriod(30 * time.Second)
				_ = tcp.SetReadBuffer(1 << 20)
				_ = tcp.SetWriteBuffer(256 << 10)
			}
			return conn, nil
		}
		last = err
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case err, ok := <-processDone:
			if !ok {
				return nil, errors.New("scrcpy-server 进程已退出")
			}
			if err != nil {
				return nil, fmt.Errorf("scrcpy-server 进程提前退出：%w", err)
			}
			return nil, errors.New("scrcpy-server 进程提前结束")
		case <-deadline.C:
			return nil, fmt.Errorf("等待手机通道超时：%w", last)
		case <-ticker.C:
		}
	}
}

func newSCID() (string, error) {
	var random [4]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	// scrcpy accepts a 31-bit non-negative SCID; the high bit is reserved.
	value := binary.BigEndian.Uint32(random[:]) & 0x7fffffff
	if value == 0 {
		value = 1
	}
	return fmt.Sprintf("%08x", value), nil
}

func parseAllocatedPort(out string) (int, error) {
	re := regexp.MustCompile(`(?:^|\D)(\d{2,5})(?:\D|$)`)
	matches := re.FindAllStringSubmatch(strings.TrimSpace(out), -1)
	if len(matches) == 0 {
		return 0, errors.New("无法解析 ADB 返回的动态端口")
	}
	for i := len(matches) - 1; i >= 0; i-- {
		p, _ := strconv.Atoi(matches[i][1])
		if p > 0 && p <= 65535 {
			return p, nil
		}
	}
	return 0, errors.New("ADB 返回端口超出范围")
}

func runADB(ctx context.Context, adbPath, serial string, args ...string) ([]byte, error) {
	argv := []string{"-s", serial}
	argv = append(argv, args...)
	cmd := exec.CommandContext(ctx, adbPath, argv...)
	var stderr limitedLogWriter
	stderr.limit = 16 << 10
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if stderr.String() != "" {
			return out, fmt.Errorf("%w: %s", err, stderr.String())
		}
		return out, err
	}
	return out, nil
}

func removeForward(adbPath, serial string, port int) {
	if port <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, adbPath, "-s", serial, "forward", "--remove", "tcp:"+strconv.Itoa(port))
	_ = cmd.Run()
}

// removeForwardByRemote handles the rare case where ADB created a forward
// before returning an unexpected/empty tcp:0 result. It never removes other
// devices' or applications' mappings.
func removeForwardByRemote(adbPath, serial, remote string) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, adbPath, "forward", "--list")
	out, err := cmd.Output()
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != serial || fields[2] != remote {
			continue
		}
		if strings.HasPrefix(fields[1], "tcp:") {
			removeForward(adbPath, serial, parsePort(fields[1]))
		}
	}
}

func parsePort(local string) int {
	if !strings.HasPrefix(local, "tcp:") {
		return 0
	}
	port, _ := strconv.Atoi(strings.TrimPrefix(local, "tcp:"))
	return port
}

func adbOutputError(out []byte, err error) string {
	msg := strings.TrimSpace(string(out))
	if msg == "" {
		msg = err.Error()
	}
	return msg
}

func defaultInt(v, d int) int {
	if v > 0 {
		return v
	}
	return d
}

type limitedLogWriter struct {
	mu    sync.Mutex
	b     []byte
	limit int
}

func (w *limitedLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.limit <= 0 {
		w.limit = 4096
	}
	if len(w.b) < w.limit {
		n := len(p)
		if n > w.limit-len(w.b) {
			n = w.limit - len(w.b)
		}
		w.b = append(w.b, p[:n]...)
	}
	return len(p), nil
}
func (w *limitedLogWriter) RawString() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.TrimSpace(string(w.b))
}

func (w *limitedLogWriter) String() string {
	if raw := w.RawString(); raw != "" {
		return "；手机端日志：" + raw
	}
	return ""
}

// ReadDeviceMessages forwards clipboard events/acks from scrcpy's control
// channel. It must run concurrently with Control writes.
func (s *Session) ReadDeviceMessages(ctx context.Context, onClipboard func(string), onAck func(uint64)) error {
	for {
		if err := s.Control.SetReadDeadline(time.Now().Add(60 * time.Second)); err != nil {
			return err
		}
		var kind [1]byte
		if _, err := io.ReadFull(s.Control, kind[:]); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return err
		}
		switch kind[0] {
		case 0: // clipboard
			var length [4]byte
			if _, err := io.ReadFull(s.Control, length[:]); err != nil {
				return err
			}
			n := int64(binaryBigEndianUint32(length[:]))
			if n < 0 || n > 256<<10 {
				return errors.New("scrcpy 剪贴板消息长度异常")
			}
			buf := make([]byte, int(n))
			if _, err := io.ReadFull(s.Control, buf); err != nil {
				return err
			}
			if onClipboard != nil {
				onClipboard(string(buf))
			}
		case 1: // clipboard ack
			var seq [8]byte
			if _, err := io.ReadFull(s.Control, seq[:]); err != nil {
				return err
			}
			if onAck != nil {
				onAck(binaryBigEndianUint64(seq[:]))
			}
		case 2: // UHID output
			var hdr [4]byte
			if _, err := io.ReadFull(s.Control, hdr[:]); err != nil {
				return err
			}
			n := int(binaryBigEndianUint16(hdr[2:]))
			if n > 1<<16 {
				return errors.New("scrcpy UHID 消息长度异常")
			}
			if _, err := io.CopyN(io.Discard, s.Control, int64(n)); err != nil {
				return err
			}
		default:
			return fmt.Errorf("未知 scrcpy 设备消息类型：%d", kind[0])
		}
	}
}

func binaryBigEndianUint32(p []byte) uint32 { return binary.BigEndian.Uint32(p) }
func binaryBigEndianUint64(p []byte) uint64 { return binary.BigEndian.Uint64(p) }
func binaryBigEndianUint16(p []byte) uint16 { return binary.BigEndian.Uint16(p) }
