package monitor

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"gomonitor/internal/model"
)

type Result struct {
	Up       bool
	Ping     *int64
	Message  string
	CertDays *int
}

func Check(ctx context.Context, m model.Monitor) Result {
	start := time.Now()
	timeout := time.Duration(m.Timeout) * time.Second
	if timeout < time.Second {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var up bool
	var msg string
	var cert *int
	switch strings.ToLower(m.Type) {
	case "http", "https", "keyword", "http-keyword":
		up, msg, cert = checkHTTP(ctx, m)
	case "tcp":
		up, msg = checkTCP(ctx, m)
	case "ping":
		up, msg = checkPing(ctx, m)
	case "dns":
		up, msg = checkDNS(ctx, m)
	case "redis":
		up, msg = checkRedis(ctx, m)
	case "mysql", "mariadb":
		up, msg = checkMySQL(ctx, m)
	default:
		up, msg = false, "暂不支持的监控类型："+m.Type
	}
	ms := time.Since(start).Milliseconds()
	if ms < 0 {
		ms = 0
	}
	return Result{Up: up, Ping: &ms, Message: msg, CertDays: cert}
}

var (
	httpTransportOnce     sync.Once
	httpTransportVerified *http.Transport
	httpTransportInsecure *http.Transport
)

func sharedHTTPTransport(ignoreTLS bool) *http.Transport {
	httpTransportOnce.Do(func() {
		newTransport := func(insecure bool) *http.Transport {
			return &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				DialContext:           (&net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
				ForceAttemptHTTP2:     true,
				MaxIdleConns:          128,
				MaxIdleConnsPerHost:   4,
				MaxConnsPerHost:       8,
				IdleConnTimeout:       90 * time.Second,
				TLSHandshakeTimeout:   6 * time.Second,
				ResponseHeaderTimeout: 10 * time.Second,
				ExpectContinueTimeout: time.Second,
				TLSClientConfig:       &tls.Config{InsecureSkipVerify: insecure, MinVersion: tls.VersionTLS12},
			}
		}
		httpTransportVerified = newTransport(false)
		httpTransportInsecure = newTransport(true)
	})
	if ignoreTLS {
		return httpTransportInsecure
	}
	return httpTransportVerified
}

func checkHTTP(ctx context.Context, m model.Monitor) (bool, string, *int) {
	if strings.TrimSpace(m.URL) == "" {
		return false, "URL 为空", nil
	}
	method := strings.ToUpper(strings.TrimSpace(m.Method))
	if method == "" {
		method = http.MethodGet
	}
	var body io.Reader
	if len(m.Body) > 0 && string(m.Body) != "null" {
		var bodyText string
		if err := json.Unmarshal(m.Body, &bodyText); err == nil {
			body = strings.NewReader(bodyText)
		} else {
			body = strings.NewReader(string(m.Body))
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, m.URL, body)
	if err != nil {
		return false, "请求创建失败：" + err.Error(), nil
	}
	if len(m.Headers) > 0 && string(m.Headers) != "null" {
		var headers map[string]string
		if err := json.Unmarshal(m.Headers, &headers); err != nil {
			// Uptime Kuma stores this property as a JSON-encoded string in backups.
			var encoded string
			if json.Unmarshal(m.Headers, &encoded) == nil {
				_ = json.Unmarshal([]byte(encoded), &headers)
			}
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "GoMonitor/0.4")
	}
	if m.BasicAuthUser != nil && *m.BasicAuthUser != "" {
		pass := ""
		if m.BasicAuthPass != nil {
			pass = *m.BasicAuthPass
		}
		req.SetBasicAuth(*m.BasicAuthUser, pass)
	}
	maxRedirect := m.MaxRedirects
	if maxRedirect < 0 {
		maxRedirect = 0
	}
	if maxRedirect > 20 {
		maxRedirect = 20
	}
	client := &http.Client{Transport: sharedHTTPTransport(m.IgnoreTLS), CheckRedirect: func(_ *http.Request, via []*http.Request) error {
		if len(via) > maxRedirect {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		return false, "连接失败：" + shortErr(err), nil
	}
	defer resp.Body.Close()
	certDays := (*int)(nil)
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		d := int(time.Until(resp.TLS.PeerCertificates[0].NotAfter).Hours() / 24)
		certDays = &d
	}
	if !accepted(resp.StatusCode, m.AcceptedStatus) {
		return false, fmt.Sprintf("HTTP 状态码异常：%d", resp.StatusCode), certDays
	}
	content, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	// Drain a small bounded tail so keep-alive connections can be reused
	// without allowing an untrusted endpoint to stream an unlimited body.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if m.Keyword != nil && strings.TrimSpace(*m.Keyword) != "" {
		found := strings.Contains(string(content), *m.Keyword)
		if m.InvertKeyword {
			if found {
				return false, "关键词反向校验失败：命中禁用内容", certDays
			}
		} else if !found {
			return false, "页面未包含预期关键词", certDays
		}
	}
	return true, fmt.Sprintf("HTTP %d", resp.StatusCode), certDays
}

func accepted(code int, rules []string) bool {
	if len(rules) == 0 {
		return code >= 200 && code < 300
	}
	for _, raw := range rules {
		r := strings.TrimSpace(raw)
		if r == "" {
			continue
		}
		if strings.Contains(r, "-") {
			p := strings.SplitN(r, "-", 2)
			lo, e1 := strconv.Atoi(p[0])
			hi, e2 := strconv.Atoi(p[1])
			if e1 == nil && e2 == nil && code >= lo && code <= hi {
				return true
			}
		} else if n, e := strconv.Atoi(r); e == nil && n == code {
			return true
		}
	}
	return false
}

func checkTCP(ctx context.Context, m model.Monitor) (bool, string) {
	target, err := targetOf(m)
	if err != nil {
		return false, err.Error()
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", target)
	if err != nil {
		return false, "TCP 连接失败：" + shortErr(err)
	}
	_ = conn.Close()
	return true, "TCP 端口可连接"
}

func checkRedis(ctx context.Context, m model.Monitor) (bool, string) {
	target, password, err := dbTarget(m, 6379)
	if err != nil {
		return false, err.Error()
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", target)
	if err != nil {
		return false, "Redis 连接失败：" + shortErr(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if password != "" {
		if _, err = io.WriteString(conn, "*2\r\n$4\r\nAUTH\r\n$"+strconv.Itoa(len(password))+"\r\n"+password+"\r\n"); err != nil {
			return false, "Redis AUTH 发送失败"
		}
		line, _ := bufio.NewReader(conn).ReadString('\n')
		if strings.HasPrefix(line, "-") {
			return false, "Redis AUTH 失败：" + strings.TrimSpace(line)
		}
	}
	if _, err = io.WriteString(conn, "*1\r\n$4\r\nPING\r\n"); err != nil {
		return false, "Redis PING 发送失败"
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return false, "Redis 无响应：" + shortErr(err)
	}
	if strings.HasPrefix(line, "+PONG") {
		return true, "Redis PONG"
	}
	return false, "Redis 响应异常：" + strings.TrimSpace(line)
}

func checkMySQL(ctx context.Context, m model.Monitor) (bool, string) {
	target, _, err := dbTarget(m, 3306)
	if err != nil {
		return false, err.Error()
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", target)
	if err != nil {
		return false, "MySQL 连接失败：" + shortErr(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 4)
	if _, err = io.ReadFull(conn, buf); err != nil {
		return false, "MySQL 握手失败：" + shortErr(err)
	}
	length := int(buf[0]) | int(buf[1])<<8 | int(buf[2])<<16
	if length < 1 || length > 1<<20 || buf[3] != 0 {
		return false, "MySQL 握手包格式异常"
	}
	packet := make([]byte, length)
	if _, err = io.ReadFull(conn, packet); err != nil {
		return false, "MySQL 握手数据不完整：" + shortErr(err)
	}
	if len(packet) > 0 && packet[0] == 0xff {
		return false, "MySQL 返回错误握手包"
	}
	return true, "MySQL 服务端握手正常"
}

func dbTarget(m model.Monitor, defaultPort int) (string, string, error) {
	raw := strings.TrimSpace(m.URL)
	if raw == "" {
		raw = "127.0.0.1"
	}
	password := ""
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err == nil && u.Host != "" {
			raw = u.Host
			if u.User != nil {
				password, _ = u.User.Password()
			}
		}
	}
	if m.Hostname != nil && *m.Hostname != "" {
		raw = *m.Hostname
	}
	if m.Port != nil && *m.Port > 0 {
		raw = net.JoinHostPort(strings.Trim(raw, "[]"), strconv.Itoa(*m.Port))
	} else if _, _, err := net.SplitHostPort(raw); err != nil {
		host := strings.Trim(raw, "/")
		if strings.Contains(host, ":") && !strings.Contains(host, "]:") {
			return "", "", fmt.Errorf("端口格式无效：%s", host)
		}
		raw = net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(defaultPort))
	}
	return raw, password, nil
}

func targetOf(m model.Monitor) (string, error) {
	target, _, err := dbTarget(m, 80)
	return target, err
}

func checkDNS(ctx context.Context, m model.Monitor) (bool, string) {
	host := strings.TrimSpace(m.URL)
	if u, err := url.Parse(host); err == nil && u.Hostname() != "" {
		host = u.Hostname()
	}
	host = strings.Trim(host, "/")
	if host == "" {
		return false, "DNS 主机名为空"
	}
	ips, err := net.DefaultResolver.LookupHost(ctx, host)
	if err != nil {
		return false, "DNS 解析失败：" + shortErr(err)
	}
	if len(ips) == 0 {
		return false, "DNS 未返回记录"
	}
	return true, fmt.Sprintf("DNS 解析成功（%d 条）", len(ips))
}

var pingTimeRE = regexp.MustCompile(`(?i)time[=<]?\s*([0-9.]+)\s*ms`)

func checkPing(ctx context.Context, m model.Monitor) (bool, string) {
	host := strings.TrimSpace(m.URL)
	if u, err := url.Parse(host); err == nil && u.Hostname() != "" {
		host = u.Hostname()
	}
	host = strings.Trim(host, "/")
	if host == "" {
		return false, "Ping 主机为空"
	}
	var args []string
	if isWindows() {
		args = []string{"-n", "1", "-w", "3000", host}
	} else {
		args = []string{"-c", "1", "-W", "3", host}
	}
	cmd := exec.CommandContext(ctx, "ping", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return false, "Ping 失败：" + shortErr(err) + " " + strings.TrimSpace(string(out))
	}
	return true, "Ping 响应正常"
}

func isWindows() bool { return runtime.GOOS == "windows" }
func shortErr(err error) string {
	if err == nil {
		return "未知错误"
	}
	s := strings.TrimSpace(err.Error())
	if len(s) > 180 {
		s = s[:180]
	}
	return s
}
