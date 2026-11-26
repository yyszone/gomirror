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
	ADBPath string
	Serial  string
	DataDir string
	MaxSize int
	MaxFPS  int
	BitRate int
}

// Session owns the Android scrcpy process, its two ADB forward sockets and
// the automatically allocated host port. Closing it releases every resource.
type Session struct {
	Video   net.Conn
	Control net.Conn

	adbPath string
	serial  string
	port    int
	cmd     *exec.Cmd
	cancel  context.CancelFunc
	wait    chan error
	once    sync.Once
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
	args := []string{"-s", cfg.Serial, "shell", "CLASSPATH=" + remoteServerPath,
		"app_process", "/", "com.genymobile.scrcpy.Server", Version,
		"scid=" + scid, "log_level=info", "video=true", "audio=false", "control=true",
		"video_codec=h264", "video_bit_rate=" + strconv.Itoa(defaultInt(cfg.BitRate, 4_000_000)),
		"max_size=" + strconv.Itoa(defaultInt(cfg.MaxSize, 1280)),
		"max_fps=" + strconv.Itoa(defaultInt(cfg.MaxFPS, 30)),
		"send_device_meta=false", "send_frame_meta=true", "send_dummy_byte=false", "send_stream_meta=true",
	}
	cmd := exec.CommandContext(sessionCtx, cfg.ADBPath, args...)
	logOut := &limitedLogWriter{limit: 12 << 10}
	cmd.Stdout, cmd.Stderr = logOut, logOut
	if err := cmd.Start(); err != nil {
		sessionCancel()
		removeForward(cfg.ADBPath, cfg.Serial, port)
		return nil, fmt.Errorf("启动手机 scrcpy-server 失败：%w", err)
	}

	s := &Session{adbPath: cfg.ADBPath, serial: cfg.Serial, port: port, cmd: cmd, cancel: sessionCancel, wait: make(chan error, 1)}
	go func() {
		err := cmd.Wait()
		s.wait <- err
		close(s.wait)
	}()

	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	video, err := dialForward(sessionCtx, address, s.wait)
	if err != nil {
		s.Close()
		return nil, fmt.Errorf("连接 ADB 视频通道失败：%w%s", err, logOut.String())
	}
	s.Video = video
	control, err := dialForward(sessionCtx, address, s.wait)
	if err != nil {
		s.Close()
		return nil, fmt.Errorf("连接 ADB 控制通道失败：%w%s", err, logOut.String())
	}
	s.Control = control
	return s, nil
}

func (s *Session) Close() {
	s.once.Do(func() {
		if s.Video != nil {
			_ = s.Video.Close()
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
func (w *limitedLogWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.b) == 0 {
		return ""
	}
	return "；手机端日志：" + strings.TrimSpace(string(w.b))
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
