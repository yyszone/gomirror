package notify

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gomonitor/internal/model"
	"gomonitor/internal/store"
)

type Dispatcher struct{ Store *store.Store }

func (d *Dispatcher) Notify(m model.Monitor, hb model.Heartbeat, down bool) {
	st := d.Store.Snapshot()
	for _, n := range st.Notifications {
		if !n.Active || !m.NotificationIDs[strconv.Itoa(n.ID)] {
			continue
		}
		if err := d.send(n, m, hb, down); err != nil {
			fmt.Printf("[notify] %s failed: %v\n", n.Name, err)
		}
	}
}

func (d *Dispatcher) Test(n model.Notification) error {
	m := model.Monitor{ID: 0, Name: "GoMonitor 通知测试", URL: "http://localhost", NotificationIDs: map[string]bool{}}
	hb := model.Heartbeat{Time: time.Now().Format("2006-01-02 15:04:05"), Status: 1, Msg: "这是一条 GoMonitor 服务监控测试通知。"}
	return d.send(n, m, hb, false)
}

func (d *Dispatcher) send(n model.Notification, m model.Monitor, hb model.Heartbeat, down bool) error {
	cfg := map[string]any{}
	if err := json.Unmarshal([]byte(n.Config), &cfg); err != nil {
		return fmt.Errorf("通知配置 JSON 无效：%w", err)
	}
	typ := strings.ToLower(str(fmtVal(cfg, "type")))
	title := "✅ 服务恢复：" + m.Name
	level := "info"
	if down {
		title = "🚨 服务故障：" + m.Name
		level = "critical"
	}
	message := fmt.Sprintf("%s\n状态：%s\n目标：%s\n时间：%s\n详情：%s", title, map[bool]string{true: "故障", false: "正常"}[down], m.URL, hb.Time, hb.Msg)
	switch typ {
	case "smtp", "email":
		return sendSMTP(cfg, title, message)
	case "dingding", "dingtalk":
		return sendDingTalk(cfg, title, message, down)
	case "serverchan":
		return sendServerChan(cfg, title, message)
	case "webhook", "api", "custom":
		return sendWebhook(cfg, m, hb, down, title, message, level)
	default:
		return fmt.Errorf("暂不支持通知类型：%s", typ)
	}
}

func sendSMTP(c map[string]any, subject, body string) error {
	host := str(c["smtpHost"])
	user := str(c["smtpUsername"])
	pass := str(c["smtpPassword"])
	port := intVal(c["smtpPort"])
	if port == 0 {
		port = 587
	}
	from := str(c["smtpFrom"])
	if from == "" {
		from = user
	}
	toRaw := str(c["smtpTo"])
	if toRaw == "" {
		return fmt.Errorf("SMTP 收件人为空")
	}
	var recipients []string
	for _, v := range strings.FieldsFunc(toRaw, func(r rune) bool { return r == ',' || r == ';' || r == ' ' }) {
		if strings.TrimSpace(v) != "" {
			recipients = append(recipients, strings.TrimSpace(v))
		}
	}
	if host == "" || from == "" || len(recipients) == 0 {
		return fmt.Errorf("SMTP 主机、发件人或收件人未配置")
	}
	encodedSubject := mime.QEncoding.Encode("UTF-8", subject)
	msg := []byte("From: " + from + "\r\nTo: " + strings.Join(recipients, ",") + "\r\nSubject: " + encodedSubject + "\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n" + body)
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	var client *smtp.Client
	if port == 465 || boolVal(c["smtpSecure"]) {
		tlsConfig := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, InsecureSkipVerify: boolVal(c["smtpIgnoreTLSError"])}
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", addr, tlsConfig)
		if err != nil {
			return err
		}
		client, err = smtp.NewClient(conn, host)
		if err != nil {
			_ = conn.Close()
			return err
		}
	} else {
		conn, err := net.DialTimeout("tcp", addr, 10*time.Second)
		if err != nil {
			return err
		}
		client, err = smtp.NewClient(conn, host)
		if err != nil {
			_ = conn.Close()
			return err
		}
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, InsecureSkipVerify: boolVal(c["smtpIgnoreTLSError"])}); err != nil {
				_ = client.Close()
				return err
			}
		}
	}
	defer client.Quit()
	if user != "" {
		auth := smtp.PlainAuth("", user, pass, host)
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("SMTP 认证失败：%w", err)
		}
	}
	if err := client.Mail(from); err != nil {
		return err
	}
	for _, to := range recipients {
		if err := client.Rcpt(to); err != nil {
			return err
		}
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	if _, err = w.Write(msg); err != nil {
		_ = w.Close()
		return err
	}
	return w.Close()
}

func sendDingTalk(c map[string]any, title, message string, down bool) error {
	raw := str(c["webHookUrl"])
	if raw == "" {
		return fmt.Errorf("钉钉 Webhook URL 为空")
	}
	if secret := str(c["secretKey"]); secret != "" {
		ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write([]byte(ts + "\n" + secret))
		sign := url.QueryEscape(base64.StdEncoding.EncodeToString(mac.Sum(nil)))
		sep := "?"
		if strings.Contains(raw, "?") {
			sep = "&"
		}
		raw += sep + "timestamp=" + ts + "&sign=" + sign
	}
	payload := map[string]any{"msgtype": "markdown", "markdown": map[string]string{"title": title, "text": "### " + title + "\n\n" + strings.ReplaceAll(message, "\n", "  \n")}}
	return postJSON(raw, payload, nil)
}

func sendServerChan(c map[string]any, title, message string) error {
	key := str(c["serverChanSendKey"])
	if key == "" {
		return fmt.Errorf("ServerChan SendKey 为空")
	}
	form := url.Values{"title": {title}, "desp": {message}}
	client := &http.Client{Timeout: 12 * time.Second}
	req, err := http.NewRequest(http.MethodPost, "https://sctapi.ftqq.com/"+url.PathEscape(key)+".send", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r, err := client.Do(req)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode < 200 || r.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 1024))
		return fmt.Errorf("ServerChan HTTP %d: %s", r.StatusCode, string(b))
	}
	return nil
}

func sendWebhook(c map[string]any, m model.Monitor, hb model.Heartbeat, down bool, title, message, level string) error {
	raw := str(c["webhookURL"])
	if raw == "" {
		raw = str(c["url"])
	}
	if raw == "" {
		return fmt.Errorf("Webhook URL 为空")
	}
	method := strings.ToUpper(str(c["webhookMethod"]))
	if method == "" {
		method = "POST"
	}
	headers := map[string]string{"Content-Type": "application/json"}
	headerRaw := str(c["webhookAdditionalHeaders"])
	if headerRaw != "" {
		var x map[string]string
		if json.Unmarshal([]byte(headerRaw), &x) == nil {
			for k, v := range x {
				headers[k] = v
			}
		}
	}

	// 1. 预计算 ttl 和 actions
	ttl := 3600
	var actions []map[string]any
	if down {
		ttl = 36000
		actions = []map[string]any{
			{
				"action": "down",
				"title":  "点击查看",
				"url":    fmt.Sprintf("http://192.168.31.22:3001/dashboard/%d", m.ID),
				"method": "get",
			},
		}
	}

	// 2. 定义兜底 payload，把 ttl 和 actions 也加进去
	payload := map[string]any{
		"title":     title,
		"message":   message,
		"level":     level,
		"project":   "GoMonitor",
		"ttl":       ttl,
		"actions":   actions,
		"monitor":   map[string]any{"id": m.ID, "name": m.Name, "url": m.URL},
		"heartbeat": map[string]any{"status": hb.Status, "ping": hb.Ping, "time": hb.Time, "msg": hb.Msg},
	}

	bodyText := str(c["webhookCustomBody"])
	var body []byte

	if bodyText != "" {
		// 3. 关键修复：使用 JSON 转义，防止换行符导致格式崩溃
		jsonEscape := func(v string) string {
			b, _ := json.Marshal(v)
			if len(b) >= 2 {
				return string(b[1 : len(b)-1])
			}
			return ""
		}

		var actionsBytes []byte
		actionsBytes, _ = json.Marshal(actions)

		replacer := strings.NewReplacer(
			"{{msg}}", jsonEscape(hb.Msg),
			"{{monitorJSON['name']}}", jsonEscape(m.Name),
			"{{monitorJSON['id']}}", strconv.Itoa(m.ID),
			"{{heartbeatJSON.status}}", strconv.Itoa(hb.Status),
			"{{monitor.name}}", jsonEscape(m.Name),
			"{{monitor.url}}", jsonEscape(m.URL),
			"{{title}}", jsonEscape(title),
			"{{message}}", jsonEscape(message),
			"{{level}}", jsonEscape(level),
			"{{ttl}}", strconv.Itoa(ttl),
			"{{actionsJSON}}", string(actionsBytes),
		)
		bodyText = replacer.Replace(bodyText)
	}

	// 4. 校验，合法就用自定义的，不合法自动走上面写好的完美兜底 payload
	if bodyText != "" && json.Valid([]byte(bodyText)) {
		body = []byte(bodyText)
	} else {
		var err error
		body, err = json.Marshal(payload)
		if err != nil {
			return err
		}
	}

	req, err := http.NewRequest(method, raw, bytes.NewReader(body))
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Timeout: 12 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("Webhook HTTP %d: %s", resp.StatusCode, string(b))
	}
	return nil
}

func postJSON(raw string, payload any, headers map[string]string) error {
	b, _ := json.Marshal(payload)
	req, err := http.NewRequest(http.MethodPost, raw, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	c := http.Client{Timeout: 12 * time.Second}
	r, err := c.Do(req)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode < 200 || r.StatusCode >= 300 {
		bb, _ := io.ReadAll(io.LimitReader(r.Body, 1024))
		return fmt.Errorf("HTTP %d: %s", r.StatusCode, string(bb))
	}
	return nil
}

func str(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
func fmtVal(m map[string]any, k string) any { return m[k] }
func intVal(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case string:
		n, _ := strconv.Atoi(x)
		return n
	}
	return 0
}
func boolVal(v any) bool { b, _ := v.(bool); return b }
