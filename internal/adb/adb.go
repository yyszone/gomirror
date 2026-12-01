package adb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

type Client struct{ Path string }

type Device struct {
	Serial      string `json:"serial"`
	State       string `json:"state"`
	Model       string `json:"model"`
	Product     string `json:"product"`
	Device      string `json:"device"`
	IP          string `json:"ip"`
	Android     string `json:"android"`
	SDK         string `json:"sdk"`
	Resolution  string `json:"resolution"`
	TransportID string `json:"transportId"`
	Battery     string `json:"battery"`
}

func FindADB(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if v := os.Getenv("ADB"); v != "" {
		return v
	}
	if p, err := exec.LookPath("adb"); err == nil {
		return p
	}
	exe, _ := os.Executable()
	base := filepath.Dir(exe)
	candidates := []string{filepath.Join(base, "platform-tools", "adb"), filepath.Join(base, "adb")}
	if runtime.GOOS == "windows" {
		candidates = []string{filepath.Join(base, "platform-tools", "adb.exe"), filepath.Join(base, "adb.exe")}
	}
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return "adb"
}

func (c Client) Command(ctx context.Context, serial string, args ...string) *exec.Cmd {
	argv := make([]string, 0, len(args)+2)
	if serial != "" {
		argv = append(argv, "-s", serial)
	}
	argv = append(argv, args...)
	return exec.CommandContext(ctx, c.Path, argv...)
}

func (c Client) Run(ctx context.Context, serial string, args ...string) ([]byte, error) {
	cmd := c.Command(ctx, serial, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return out, fmt.Errorf("adb %s: %s", strings.Join(args, " "), msg)
	}
	return out, nil
}

func (c Client) RunTimeout(serial string, timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return c.Run(ctx, serial, args...)
}

func (c Client) Devices(ctx context.Context) ([]Device, error) {
	out, err := c.Run(ctx, "", "devices", "-l")
	if err != nil {
		return nil, err
	}
	var devices []Device
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "List of devices") || strings.HasPrefix(line, "* daemon") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		d := Device{Serial: f[0], State: f[1]}
		for _, field := range f[2:] {
			kv := strings.SplitN(field, ":", 2)
			if len(kv) != 2 {
				continue
			}
			switch kv[0] {
			case "model":
				d.Model = strings.ReplaceAll(kv[1], "_", " ")
			case "product":
				d.Product = kv[1]
			case "device":
				d.Device = kv[1]
			case "transport_id":
				d.TransportID = kv[1]
			}
		}
		if host, _, splitErr := net.SplitHostPort(d.Serial); splitErr == nil {
			d.IP = strings.Trim(host, "[]")
		} else if strings.HasPrefix(d.Serial, "[") {
			if end := strings.IndexByte(d.Serial, ']'); end > 1 {
				d.IP = d.Serial[1:end]
			}
		}
		devices = append(devices, d)
	}
	return devices, nil
}

func (c Client) Enrich(d Device) Device {
	if d.State != "device" {
		return d
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	defer cancel()
	command := "getprop ro.build.version.release; echo __SDK__; getprop ro.build.version.sdk; echo __SIZE__; wm size; echo __BATTERY__; dumpsys battery"
	out, err := c.Run(ctx, d.Serial, "shell", command)
	if err != nil {
		return d
	}
	parts := strings.Split(string(out), "__SDK__")
	if len(parts) > 0 {
		d.Android = strings.TrimSpace(parts[0])
	}
	if len(parts) > 1 {
		sdkParts := strings.SplitN(parts[1], "__SIZE__", 2)
		d.SDK = strings.TrimSpace(sdkParts[0])
		if len(sdkParts) > 1 {
			sizeParts := strings.SplitN(sdkParts[1], "__BATTERY__", 2)
			re := regexp.MustCompile(`(?:Physical|Override) size:\s*(\d+x\d+)`)
			if m := re.FindStringSubmatch(sizeParts[0]); len(m) > 1 {
				d.Resolution = m[1]
			}
			if len(sizeParts) > 1 {
				reB := regexp.MustCompile(`level:\s*(\d+)`)
				if m := reB.FindStringSubmatch(sizeParts[1]); len(m) > 1 {
					d.Battery = m[1] + "%"
				}
			}
		}
	}
	return d
}

func (c Client) Pair(address, code string) ([]byte, error) {
	if strings.TrimSpace(address) == "" || strings.TrimSpace(code) == "" {
		return nil, errors.New("配对地址和配对码不能为空")
	}
	return c.RunTimeout("", 20*time.Second, "pair", address, code)
}

func (c Client) Connect(serial string) error {
	serial = strings.TrimSpace(serial)
	if serial == "" {
		return errors.New("设备地址不能为空")
	}
	out, err := c.RunTimeout("", 12*time.Second, "connect", serial)
	if err != nil {
		return err
	}
	msg := strings.TrimSpace(string(out))
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "failed to connect") || strings.Contains(lower, "cannot connect") || strings.Contains(lower, "unable to connect") || strings.Contains(lower, "connection refused") || strings.Contains(lower, "connection timed out") || strings.Contains(lower, "no route to host") {
		return fmt.Errorf("ADB 无法连接 %s：%s。请确认手机与服务器在同一网络，并使用无线调试页面显示的连接端口（不是配对端口）", serial, msg)
	}
	return nil
}

func (c Client) StartServer() error {
	_, err := c.RunTimeout("", 15*time.Second, "start-server")
	return err
}

func (c Client) Version() (string, error) {
	out, err := c.RunTimeout("", 5*time.Second, "version")
	return strings.TrimSpace(string(out)), err
}

func (c Client) Push(serial, local, remote string) error {
	_, err := c.RunTimeout(serial, 2*time.Minute, "push", local, remote)
	return err
}
func (c Client) Install(serial, local string) error {
	_, err := c.RunTimeout(serial, 3*time.Minute, "install", "-r", local)
	return err
}
func (c Client) Shell(serial string, command string, timeout time.Duration) ([]byte, error) {
	return c.RunTimeout(serial, timeout, "shell", "sh", "-c", command)
}
func (c Client) ExecOut(serial string, args ...string) ([]byte, error) {
	return c.RunTimeout(serial, 30*time.Second, append([]string{"exec-out"}, args...)...)
}
func CopyToTemp(r io.Reader, suffix string) (string, func(), error) {
	f, err := os.CreateTemp("", "gomirror-*"+suffix)
	if err != nil {
		return "", nil, err
	}
	_, err = io.Copy(f, r)
	cerr := f.Close()
	if err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", nil, err
	}
	return f.Name(), func() { os.Remove(f.Name()) }, nil
}
