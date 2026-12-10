package httpapi

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	recorderPackage         = "com.gomirror.recorder"
	maxRecordingBytes int64 = 4 << 30
)

type recordingUploadToken struct {
	ID            string    `json:"id"`
	Serial        string    `json:"serial"`
	ExpiresAt     time.Time `json:"expiresAt"`
	Completed     bool      `json:"completed,omitempty"`
	Failed        bool      `json:"failed,omitempty"`
	Failure       string    `json:"failure,omitempty"`
	Uploading     bool      `json:"-"`
	UploadedBytes int64     `json:"-"`
	TotalBytes    int64     `json:"-"`
}

type recordingFile struct {
	ID        string    `json:"id"`
	Serial    string    `json:"serial"`
	Name      string    `json:"name"`
	Path      string    `json:"-"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256"`
	CreatedAt time.Time `json:"createdAt"`
	Warning   string    `json:"warning,omitempty"`
}

// deviceScreenRecording 表示正在手机上执行的 screenrecord 任务。
type deviceScreenRecording struct {
	ID        string
	Serial    string
	Remote    string
	PID       int
	StartedAt time.Time
	Stopping  bool
}
type recordingStartRequest struct {
	Serial string `json:"serial"`
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (s *Server) handleRecordingStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req recordingStartRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求参数无效：" + err.Error()})
		return
	}

	serial := strings.TrimSpace(req.Serial)
	if serial == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "设备序列号不能为空"})
		return
	}

	// 检查 ADB 连接。
	// 直接执行 adb shell test，避免嵌套 sh -c 的参数解析问题。
	if _, err := s.adb.RunTimeout(
		serial,
		10*time.Second,
		"shell",
		"test",
		"-x",
		"/system/bin/screenrecord",
	); err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "手机无法执行 /system/bin/screenrecord，请检查 ADB 连接、系统版本和文件权限：" + err.Error(),
		})
		return
	}

	s.recordingMu.Lock()

	if s.recordingSessions == nil {
		s.recordingSessions = make(map[string]*deviceScreenRecording)
	}

	for _, current := range s.recordingSessions {
		if current.Serial == serial {
			s.recordingMu.Unlock()
			writeJSON(w, http.StatusConflict, map[string]any{
				"error": "这台手机已经在录屏，请先停止当前录屏",
			})
			return
		}
	}

	id, err := randomHex(12)
	if err != nil {
		s.recordingMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	remote := "/sdcard/Movies/GoMirror-" + id + ".mp4"

	// 后台启动手机自己的 screenrecord。
	// stdout/stderr/stdin 全部重定向，避免 adb shell 因后台进程占用管道而一直不退出。
	command := fmt.Sprintf(
		"mkdir -p /sdcard/Movies; /system/bin/screenrecord --time-limit 180 %q >/dev/null 2>&1 </dev/null & echo $!",
		remote,
	)

	out, err := s.adb.Shell(serial, command, 15*time.Second)
	if err != nil {
		s.recordingMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "启动手机 screenrecord 失败：" + err.Error(),
		})
		return
	}

	fields := strings.Fields(strings.TrimSpace(string(out)))
	if len(fields) == 0 {
		s.recordingMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "手机没有返回 screenrecord 进程 PID",
		})
		return
	}

	pid, err := strconv.Atoi(fields[len(fields)-1])
	if err != nil || pid <= 0 {
		s.recordingMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "无法解析手机 screenrecord PID：" + strings.TrimSpace(string(out)),
		})
		return
	}

	session := &deviceScreenRecording{
		ID:        id,
		Serial:    serial,
		Remote:    remote,
		PID:       pid,
		StartedAt: time.Now(),
	}

	s.recordingSessions[id] = session
	s.recordingMu.Unlock()

	s.logs.Log(
		"info",
		"recording",
		"设备 %s 手机端 screenrecord 已启动：ID=%s PID=%d 文件=%s",
		serial,
		id,
		pid,
		remote,
	)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"id":      id,
		"message": "手机端 screenrecord 已启动，最长录制 180 秒",
	})
}

func (s *Server) handleRecordingStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req recordingStartRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求参数无效"})
		return
	}

	serial := strings.TrimSpace(req.Serial)
	if serial == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "设备序列号不能为空"})
		return
	}

	s.recordingMu.Lock()

	var rec *deviceScreenRecording
	for _, current := range s.recordingSessions {
		if current.Serial == serial {
			rec = current
			break
		}
	}

	if rec == nil {
		s.recordingMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{"error": "当前没有正在进行的手机录屏"})
		return
	}

	if rec.Stopping {
		s.recordingMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{"error": "当前录屏正在停止和拉取，请稍候"})
		return
	}

	rec.Stopping = true
	s.recordingMu.Unlock()

	// 让 Android screenrecord 收到 SIGINT，完成 MP4 文件尾部写入。
	// 不使用 killall/pkill，避免误杀手机上的其他录屏任务。
	// 发送 SIGINT，等待 screenrecord 真正退出。
	stopCommand := fmt.Sprintf(
		"kill -INT %d 2>/dev/null || true; "+
			"i=0; "+
			"while [ $i -lt 30 ] && kill -0 %d 2>/dev/null; do "+
			"sleep 1; i=$((i+1)); "+
			"done; "+
			"if kill -0 %d 2>/dev/null; then exit 124; fi; "+
			"test -s %q",
		rec.PID,
		rec.PID,
		rec.PID,
		rec.Remote,
	)

	if _, err := s.adb.Shell(serial, stopCommand, 40*time.Second); err != nil {
		s.recordingMu.Lock()
		rec.Stopping = false
		s.recordingMu.Unlock()

		s.logs.Log("error", "recording", "设备 %s 停止 screenrecord 失败：%v", serial, err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "手机录屏进程未正常退出，未拉取文件：" + err.Error(),
		})
		return
	}

	if _, err := s.adb.Shell(serial, stopCommand, 40*time.Second); err != nil {
		s.recordingMu.Lock()
		rec.Stopping = false
		s.recordingMu.Unlock()

		s.logs.Log("error", "recording", "设备 %s 停止 screenrecord 失败：%v", serial, err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "手机录屏停止失败或 MP4 尚未生成：" + err.Error(),
		})
		return
	}

	dir := filepath.Join(s.cfg.DataDir, "recordings")
	if err := os.MkdirAll(dir, 0755); err != nil {
		s.recordingMu.Lock()
		rec.Stopping = false
		s.recordingMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "创建电脑录屏目录失败：" + err.Error(),
		})
		return
	}

	name := fmt.Sprintf(
		"gomirror-%s-%s-%s.mp4",
		time.Now().Format("20060102-150405"),
		serialSafe(serial),
		rec.ID[:6],
	)

	finalPath := filepath.Join(dir, name)
	tempPath := filepath.Join(dir, "."+rec.ID+".tmp.mp4")
	// 先读取手机端文件大小，拉取后必须与电脑端一致。
	remoteSizeText, err := s.adb.Shell(
		serial,
		"wc -c < "+fmt.Sprintf("%q", rec.Remote),
		10*time.Second,
	)
	if err != nil {
		s.recordingMu.Lock()
		rec.Stopping = false
		s.recordingMu.Unlock()

		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "读取手机录屏文件大小失败：" + err.Error(),
		})
		return
	}

	remoteSizeTextStr := strings.TrimSpace(string(remoteSizeText))
	if err != nil {
		s.recordingMu.Lock()
		rec.Stopping = false
		s.recordingMu.Unlock()

		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "读取手机录屏文件大小失败：" + err.Error(),
		})
		return
	}

	remoteSize, err := strconv.ParseInt(remoteSizeTextStr, 10, 64)
	if err != nil || remoteSize < 32 || remoteSize > maxRecordingBytes {
		s.recordingMu.Lock()
		rec.Stopping = false
		s.recordingMu.Unlock()

		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "手机录屏文件大小异常：" + remoteSizeTextStr,
		})
		return
	}
	_ = os.Remove(tempPath)

	// 从手机拉取 MP4 到电脑。
	if _, err := s.adb.RunTimeout(serial, 5*time.Minute, "pull", rec.Remote, tempPath); err != nil {
		_ = os.Remove(tempPath)

		s.recordingMu.Lock()
		rec.Stopping = false
		s.recordingMu.Unlock()

		s.logs.Log("error", "recording", "设备 %s ADB pull 失败：%v", serial, err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "从手机拉取录屏文件失败：" + err.Error(),
		})
		return
	}

	st, err := os.Stat(tempPath)
	if err != nil || st.Size() < 12 || st.Size() > maxRecordingBytes {
		_ = os.Remove(tempPath)

		s.recordingMu.Lock()
		rec.Stopping = false
		s.recordingMu.Unlock()

		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "手机录屏文件大小异常或文件不完整",
		})
		return
	}
	if st.Size() != remoteSize {
		_ = os.Remove(tempPath)

		s.recordingMu.Lock()
		rec.Stopping = false
		s.recordingMu.Unlock()

		s.logs.Log(
			"error",
			"recording",
			"设备 %s 录屏拉取大小不一致：手机=%d bytes，电脑=%d bytes",
			serial,
			remoteSize,
			st.Size(),
		)

		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": fmt.Sprintf(
				"录屏拉取不完整：手机 %d bytes，电脑 %d bytes，手机原文件已保留",
				remoteSize, st.Size(),
			),
		})
		return
	}
	// 检查 MP4 ftyp 文件头。
	header := make([]byte, 12)
	file, err := os.Open(tempPath)
	if err != nil {
		_ = os.Remove(tempPath)

		s.recordingMu.Lock()
		rec.Stopping = false
		s.recordingMu.Unlock()

		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "无法读取录屏文件：" + err.Error(),
		})
		return
	}

	_, readErr := io.ReadFull(file, header)
	closeErr := file.Close()

	if readErr != nil || closeErr != nil || string(header[4:8]) != "ftyp" {
		_ = os.Remove(tempPath)

		s.recordingMu.Lock()
		rec.Stopping = false
		s.recordingMu.Unlock()

		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "录屏文件 MP4 文件头无效或读取失败",
		})
		return
	}

	// 检查 MP4 顶层结构，确保视频数据和索引都已写入。
	if err := validateMP4(tempPath); err != nil {
		_ = os.Remove(tempPath)

		s.recordingMu.Lock()
		rec.Stopping = false
		s.recordingMu.Unlock()

		s.logs.Log("error", "recording", "设备 %s MP4 完整性检查失败：%v", serial, err)

		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "MP4 文件不完整：" + err.Error() + "，手机原文件已保留",
		})
		return
	}
	if err != nil || string(header[4:8]) != "ftyp" {
		_ = os.Remove(tempPath)

		s.recordingMu.Lock()
		rec.Stopping = false
		s.recordingMu.Unlock()

		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "手机生成的文件不是有效 MP4，可能录屏未正常结束",
		})
		return
	}

	hash, err := fileSHA256(tempPath)
	if err != nil {
		_ = os.Remove(tempPath)
		s.recordingMu.Lock()
		rec.Stopping = false
		s.recordingMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	if err := os.Rename(tempPath, finalPath); err != nil {
		_ = os.Remove(tempPath)
		s.recordingMu.Lock()
		rec.Stopping = false
		s.recordingMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "保存电脑端录屏文件失败：" + err.Error(),
		})
		return
	}

	result := recordingFile{
		ID:        rec.ID,
		Serial:    serial,
		Name:      name,
		Path:      finalPath,
		Size:      st.Size(),
		SHA256:    hash,
		CreatedAt: time.Now(),
	}

	if err := s.persistRecordingMetadata(result); err != nil {
		_ = os.Remove(finalPath)

		s.recordingMu.Lock()
		rec.Stopping = false
		s.recordingMu.Unlock()

		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "保存录屏索引失败：" + err.Error(),
		})
		return
	}

	s.recordingMu.Lock()
	s.recordingFiles[result.ID] = result
	delete(s.recordingSessions, result.ID)
	s.recordingMu.Unlock()

	// 拉取成功后清理手机临时文件。
	// 只有电脑端 MP4、SHA256 和元数据全部保存成功后，才删除手机源文件。
	cleanupOutput, cleanupErr := s.adb.Shell(
		serial,
		"rm -f "+fmt.Sprintf("%q", rec.Remote)+" && test ! -e "+fmt.Sprintf("%q", rec.Remote),
		10*time.Second,
	)

	if cleanupErr != nil {
		s.logs.Log(
			"warn",
			"recording",
			"电脑端录屏已保存，但手机源文件删除失败：设备=%s 文件=%s 错误=%v 输出=%s",
			serial, rec.Remote, cleanupErr, strings.TrimSpace(string(cleanupOutput)),
		)
	} else {
		s.logs.Log("info", "recording", "手机端临时录屏文件已删除：设备=%s 文件=%s", serial, rec.Remote)
	}

	s.logs.Log(
		"info",
		"recording",
		"设备 %s 手机端录屏完成：%s，大小=%d bytes，SHA256=%s",
		serial,
		name,
		result.Size,
		hash,
	)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"id":      result.ID,
		"file":    result,
		"message": "手机录屏已停止，MP4 已通过 ADB 拉取到电脑",
	})
}

func (s *Server) markRecordingFailed(id, serial string, err error) {
	s.recordingMu.Lock()
	entry := s.recordingTokens[id]
	if entry == nil {
		entry = &recordingUploadToken{ID: id, Serial: serial, ExpiresAt: time.Now().Add(24 * time.Hour)}
	}
	entry.Failed = true
	entry.Failure = err.Error()
	entry.Uploading = false
	s.recordingTokens[id] = entry
	s.recordingMu.Unlock()
	s.logs.Log("error", "recording", "设备 %s 录屏失败 ID=%s：%v", serial, id, err)
}

func serialSafe(v string) string {
	v = strings.ReplaceAll(v, ":", "-")
	v = strings.ReplaceAll(v, "/", "-")
	v = strings.ReplaceAll(v, "\\", "-")
	return v
}
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// validateMP4 检查 MP4 顶层 Box 是否完整，必须包含 ftyp、moov 和 mdat。
func validateMP4(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() < 32 {
		return fmt.Errorf("MP4 文件过小：%d bytes", st.Size())
	}

	var (
		offset  int64
		hasFTYP bool
		hasMOOV bool
		hasMDAT bool
	)

	for offset < st.Size() {
		remaining := st.Size() - offset
		if remaining < 8 {
			return fmt.Errorf("MP4 Box 头部不完整，偏移=%d", offset)
		}

		var header [16]byte
		if _, err := f.ReadAt(header[:8], offset); err != nil {
			return fmt.Errorf("读取 MP4 Box 失败：%w", err)
		}

		boxSize := uint64(binary.BigEndian.Uint32(header[0:4]))
		boxType := string(header[4:8])
		headerSize := uint64(8)

		switch boxSize {
		case 0:
			// size=0 表示该 Box 延伸到文件末尾。
			boxSize = uint64(remaining)

		case 1:
			// 64 位扩展长度。
			if remaining < 16 {
				return fmt.Errorf("MP4 扩展 Box 头部不完整")
			}
			if _, err := f.ReadAt(header[8:16], offset+8); err != nil {
				return err
			}
			boxSize = binary.BigEndian.Uint64(header[8:16])
			headerSize = 16
		}

		if boxSize < headerSize || boxSize > uint64(remaining) {
			return fmt.Errorf(
				"MP4 Box 长度异常：type=%s size=%d remaining=%d",
				boxType, boxSize, remaining,
			)
		}

		switch boxType {
		case "ftyp":
			hasFTYP = true
		case "moov":
			hasMOOV = true
		case "mdat":
			hasMDAT = true
		}

		offset += int64(boxSize)
	}

	if offset != st.Size() {
		return fmt.Errorf("MP4 文件末尾不完整")
	}
	if !hasFTYP {
		return fmt.Errorf("MP4 缺少 ftyp")
	}
	if !hasMOOV {
		return fmt.Errorf("MP4 缺少 moov，可能没有正常结束录屏")
	}
	if !hasMDAT {
		return fmt.Errorf("MP4 缺少 mdat，没有有效视频数据")
	}

	return nil
}

func (s *Server) handleRecordingUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	token := strings.TrimSpace(r.Header.Get("X-GoMirror-Upload-Token"))
	if token == "" {
		writeJSON(w, 401, map[string]any{"error": "缺少一次性上传令牌"})
		return
	}
	s.recordingMu.Lock()
	entry := s.recordingTokens[token]
	if entry == nil || time.Now().After(entry.ExpiresAt) {
		delete(s.recordingTokens, token)
		s.recordingMu.Unlock()
		writeJSON(w, 401, map[string]any{"error": "上传令牌无效或已过期"})
		return
	}
	if entry.Failed {
		s.recordingMu.Unlock()
		writeJSON(w, 409, map[string]any{"error": entry.Failure})
		return
	}
	if entry.Completed {
		completed, ok := s.recordingFiles[entry.ID]
		s.recordingMu.Unlock()
		if !ok {
			writeJSON(w, 409, map[string]any{"error": "上传记录索引缺失，请联系管理员"})
			return
		}
		if r.ContentLength > maxRecordingBytes {
			writeJSON(w, 413, map[string]any{"error": "录屏文件超过 4 GiB 限制"})
			return
		}
		h := sha256.New()
		n, err := io.Copy(h, io.LimitReader(r.Body, maxRecordingBytes+1))
		if err != nil || n != completed.Size || hex.EncodeToString(h.Sum(nil)) != completed.SHA256 {
			writeJSON(w, 409, map[string]any{"error": "重复上传文件与服务端已保存文件不一致"})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "id": completed.ID, "size": completed.Size, "sha256": completed.SHA256, "deleteLocal": true, "duplicate": true})
		return
	}
	if entry.Uploading {
		s.recordingMu.Unlock()
		writeJSON(w, 409, map[string]any{"error": "该录屏正在上传，请勿重复提交"})
		return
	}
	entry.Uploading = true
	entry.UploadedBytes = 0
	entry.TotalBytes = r.ContentLength
	s.recordingMu.Unlock()
	uploadFinished := false
	defer func() {
		if !uploadFinished {
			s.recordingMu.Lock()
			if current := s.recordingTokens[token]; current != nil {
				current.Uploading = false
			}
			s.recordingMu.Unlock()
		}
	}()
	if r.ContentLength > maxRecordingBytes {
		writeJSON(w, 413, map[string]any{"error": "录屏文件超过 4 GiB 限制"})
		return
	}
	dir := filepath.Join(s.cfg.DataDir, "recordings")
	if err := os.MkdirAll(dir, 0755); err != nil {
		writeJSON(w, 500, map[string]any{"error": "创建录屏目录失败：" + err.Error()})
		return
	}
	tmp, err := os.CreateTemp(dir, "."+entry.ID+"-*.upload")
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": "创建上传临时文件失败：" + err.Error()})
		return
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	hash := sha256.New()
	n, copyErr := io.Copy(&recordingProgressWriter{server: s, token: token, dst: io.MultiWriter(tmp, hash)}, io.LimitReader(r.Body, maxRecordingBytes+1))
	if copyErr == nil && n > maxRecordingBytes {
		copyErr = errors.New("录屏文件超过 4 GiB 限制")
	}
	if copyErr == nil && r.ContentLength >= 0 && n != r.ContentLength {
		copyErr = fmt.Errorf("上传长度不完整：收到 %d bytes，期望 %d bytes", n, r.ContentLength)
	}
	if copyErr == nil && n == 0 {
		copyErr = errors.New("收到空录屏文件")
	}
	if copyErr == nil {
		copyErr = tmp.Sync()
	}
	closeErr := tmp.Close()
	if copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		writeJSON(w, 400, map[string]any{"error": "录屏上传不完整：" + copyErr.Error()})
		return
	}
	// Require an MP4 ftyp box before accepting the upload; a renamed arbitrary
	// file must not be reported as a completed screen recording.
	check, checkErr := os.Open(tmpPath)
	if checkErr != nil {
		writeJSON(w, 500, map[string]any{"error": "重新读取上传文件失败：" + checkErr.Error()})
		return
	}
	var mp4Header [12]byte
	_, checkErr = io.ReadFull(check, mp4Header[:])
	_ = check.Close()
	if checkErr != nil || string(mp4Header[4:8]) != "ftyp" {
		writeJSON(w, 400, map[string]any{"error": "上传文件不是有效 MP4（缺少 ftyp 文件头）"})
		return
	}
	finalName := time.Now().Format("20060102-150405.000000000") + "-" + entry.ID + ".mp4"
	finalPath := filepath.Join(dir, finalName)
	if err := os.Rename(tmpPath, finalPath); err != nil {
		writeJSON(w, 500, map[string]any{"error": "保存录屏失败：" + err.Error()})
		return
	}
	_ = os.Chmod(finalPath, 0644)
	result := recordingFile{ID: entry.ID, Serial: entry.Serial, Name: finalName, Path: finalPath, Size: n, SHA256: hex.EncodeToString(hash.Sum(nil)), CreatedAt: time.Now()}
	metaPath := filepath.Join(dir, entry.ID+".json")
	s.recordingMu.Lock()
	// Recheck and consume the one-time token while holding the lock. This also
	// prevents two concurrent retries from replacing each other's final file.
	current := s.recordingTokens[token]
	if current == nil || current.ID != entry.ID || time.Now().After(current.ExpiresAt) {
		s.recordingMu.Unlock()
		_ = os.Remove(finalPath)
		writeJSON(w, 409, map[string]any{"error": "上传令牌已被使用或过期"})
		return
	}
	metaData, metaErr := json.MarshalIndent(result, "", "  ")
	if metaErr == nil {
		metaErr = os.WriteFile(metaPath+".tmp", metaData, 0644)
	}
	if metaErr == nil {
		metaErr = replaceRecordingFile(metaPath+".tmp", metaPath)
	}
	if metaErr != nil {
		s.recordingMu.Unlock()
		_ = os.Remove(finalPath)
		writeJSON(w, 500, map[string]any{"error": "保存录屏索引失败：" + metaErr.Error()})
		return
	}
	current.Completed = true
	current.Uploading = false
	current.UploadedBytes = n
	current.TotalBytes = n
	s.recordingFiles[entry.ID] = result
	if tokenErr := s.persistRecordingToken(token, current); tokenErr != nil {
		s.logs.Log("warn", "recording", "录屏上传令牌完成状态持久化失败：%v", tokenErr)
	}
	s.recordingMu.Unlock()
	uploadFinished = true
	s.logs.Log("info", "recording", "设备 %s 手机录屏上传完成：%s，大小=%d，SHA256=%s", entry.Serial, finalName, n, result.SHA256)
	writeJSON(w, 200, map[string]any{"ok": true, "id": result.ID, "size": result.Size, "sha256": result.SHA256, "deleteLocal": true})
}

func (s *Server) handleRecordingFail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	token := strings.TrimSpace(r.Header.Get("X-GoMirror-Upload-Token"))
	if token == "" {
		writeJSON(w, 401, map[string]any{"error": "缺少录屏上传令牌"})
		return
	}
	var body struct {
		Error string `json:"error"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
		writeJSON(w, 400, map[string]any{"error": "失败信息格式无效"})
		return
	}
	s.recordingMu.Lock()
	entry := s.recordingTokens[token]
	if entry == nil || time.Now().After(entry.ExpiresAt) || entry.Completed {
		s.recordingMu.Unlock()
		writeJSON(w, 401, map[string]any{"error": "录屏令牌无效或已完成"})
		return
	}
	entry.Uploading = false
	entry.Failed = true
	entry.Failure = strings.TrimSpace(body.Error)
	if entry.Failure == "" {
		entry.Failure = "手机端录屏组件报告失败"
	}
	if len(entry.Failure) > 500 {
		entry.Failure = entry.Failure[:500]
	}
	_ = s.persistRecordingToken(token, entry)
	s.recordingMu.Unlock()
	s.logs.Log("warn", "recording", "设备 %s 手机端录屏失败：%s", entry.Serial, entry.Failure)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleRecordingStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	id := strings.TrimSpace(r.URL.Query().Get("id"))

	s.recordingMu.Lock()

	if rec := s.recordingSessions[id]; rec != nil {
		state := "recording"
		if rec.Stopping {
			state = "stopping"
		}
		startedAt := rec.StartedAt
		s.recordingMu.Unlock()

		writeJSON(w, http.StatusOK, map[string]any{
			"state":     state,
			"startedAt": startedAt,
		})
		return
	}

	if file, ok := s.recordingFiles[id]; ok {
		s.recordingMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"state": "completed",
			"file":  file,
		})
		return
	}

	// 查询上传令牌对应的失败状态
	for _, entry := range s.recordingTokens {
		if entry != nil && entry.ID == id && entry.Failed {
			failure := entry.Failure
			serial := entry.Serial
			s.recordingMu.Unlock()

			writeJSON(w, http.StatusOK, map[string]any{
				"state":  "failed",
				"error":  failure,
				"serial": serial,
			})
			return
		}
	}

	s.recordingMu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{"state": "not_found"})
}

func (s *Server) handleRecordingList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	s.recordingMu.Lock()
	items := make([]recordingFile, 0, len(s.recordingFiles))
	for _, item := range s.recordingFiles {
		items = append(items, item)
	}
	s.recordingMu.Unlock()
	sort.Slice(items, func(i, j int) bool { return items[i].CreatedAt.After(items[j].CreatedAt) })
	if len(items) > 50 {
		items = items[:50]
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

func (s *Server) handleRecordingDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	id := strings.TrimSpace(r.URL.Query().Get("id"))

	s.recordingMu.Lock()
	f, ok := s.recordingFiles[id]
	if !ok {
		s.recordingMu.Unlock()
		http.NotFound(w, r)
		return
	}

	file, err := os.Open(f.Path)
	s.recordingMu.Unlock()

	if err != nil {
		http.Error(w, "录屏文件不存在", http.StatusNotFound)
		return
	}
	defer file.Close()

	st, err := file.Stat()
	if err != nil || st.Size() != f.Size {
		http.Error(w, "录屏文件大小与索引不一致，文件可能已损坏", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Content-Disposition", mime.FormatMediaType(
		"attachment",
		map[string]string{"filename": f.Name},
	))

	http.ServeContent(w, r, f.Name, f.CreatedAt, file)
}
func (s *Server) handleRecordingDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		ID string `json:"id"`
	}

	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "请求参数无效：" + err.Error(),
		})
		return
	}

	id := strings.TrimSpace(req.ID)

	// 当前录屏 ID 是 12 字节随机数的 24 位十六进制字符串。
	if len(id) != 24 {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "录屏 ID 无效",
		})
		return
	}
	if _, err := hex.DecodeString(id); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "录屏 ID 无效",
		})
		return
	}

	s.recordingMu.Lock()
	defer s.recordingMu.Unlock()

	item, ok := s.recordingFiles[id]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error": "录屏不存在或已经删除",
		})
		return
	}

	dir := filepath.Join(s.cfg.DataDir, "recordings")
	expectedPath := filepath.Join(dir, filepath.Base(item.Name))

	// 不使用客户端传入的路径，只允许删除录屏目录中的文件。
	if filepath.Clean(item.Path) != filepath.Clean(expectedPath) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "录屏文件路径异常，拒绝删除",
		})
		return
	}

	// 先删除视频文件。
	if err := os.Remove(expectedPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "删除录屏文件失败：" + err.Error(),
		})
		return
	}

	// 再删除对应的元数据索引。
	metaPath := filepath.Join(dir, id+".json")
	if err := os.Remove(metaPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		// 视频已经删除，内存索引也必须同步删除，避免列表继续显示失效文件。
		delete(s.recordingFiles, id)
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "视频已删除，但元数据清理失败：" + err.Error(),
		})
		return
	}

	delete(s.recordingFiles, id)

	s.logs.Log("info", "recording", "电脑端录屏已删除：%s", item.Name)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "录屏已删除",
	})
}

type recordingProgressWriter struct {
	server *Server
	token  string
	dst    io.Writer
}

func (w *recordingProgressWriter) Write(p []byte) (int, error) {
	n, err := w.dst.Write(p)
	if n > 0 {
		w.server.recordingMu.Lock()
		if entry := w.server.recordingTokens[w.token]; entry != nil {
			entry.UploadedBytes += int64(n)
		}
		w.server.recordingMu.Unlock()
	}
	return n, err
}

func (s *Server) recordingTokenPath(id string) string {
	return filepath.Join(s.cfg.DataDir, "recordings", "token-"+filepath.Base(id)+".json")
}

func (s *Server) persistRecordingToken(token string, entry *recordingUploadToken) error {
	if err := os.MkdirAll(filepath.Join(s.cfg.DataDir, "recordings"), 0755); err != nil {
		return err
	}
	payload, err := json.Marshal(struct {
		Token     string    `json:"token"`
		ID        string    `json:"id"`
		Serial    string    `json:"serial"`
		ExpiresAt time.Time `json:"expiresAt"`
		Completed bool      `json:"completed,omitempty"`
		Failed    bool      `json:"failed,omitempty"`
		Failure   string    `json:"failure,omitempty"`
	}{Token: token, ID: entry.ID, Serial: entry.Serial, ExpiresAt: entry.ExpiresAt, Completed: entry.Completed, Failed: entry.Failed, Failure: entry.Failure})
	if err != nil {
		return err
	}
	path := s.recordingTokenPath(entry.ID)
	if err := os.WriteFile(path+".tmp", payload, 0600); err != nil {
		return err
	}
	return replaceRecordingFile(path+".tmp", path)
}

func (s *Server) loadRecordingTokens() error {
	dir := filepath.Join(s.cfg.DataDir, "recordings")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, item := range entries {
		if item.IsDir() || !strings.HasPrefix(item.Name(), "token-") || !strings.HasSuffix(item.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, item.Name()))
		if err != nil {
			continue
		}
		var stored struct {
			Token     string    `json:"token"`
			ID        string    `json:"id"`
			Serial    string    `json:"serial"`
			ExpiresAt time.Time `json:"expiresAt"`
			Completed bool      `json:"completed"`
			Failed    bool      `json:"failed"`
			Failure   string    `json:"failure"`
		}
		if json.Unmarshal(data, &stored) != nil || stored.Token == "" || stored.ID == "" {
			continue
		}
		if time.Now().After(stored.ExpiresAt) {
			_ = os.Remove(filepath.Join(dir, item.Name()))
			continue
		}
		s.recordingTokens[stored.Token] = &recordingUploadToken{ID: stored.ID, Serial: stored.Serial, ExpiresAt: stored.ExpiresAt, Completed: stored.Completed, Failed: stored.Failed, Failure: stored.Failure}
	}
	return nil
}

func replaceRecordingFile(tempPath, targetPath string) error {
	backup := targetPath + ".bak"
	_ = os.Remove(backup)
	if _, err := os.Stat(targetPath); err == nil {
		if err := os.Rename(targetPath, backup); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(tempPath, targetPath); err != nil {
		if _, statErr := os.Stat(backup); statErr == nil {
			_ = os.Rename(backup, targetPath)
		}
		return err
	}
	_ = os.Remove(backup)
	return nil
}

func recoverRecordingFiles(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, item := range entries {
		name := item.Name()
		if strings.HasSuffix(name, ".json.bak") {
			target := filepath.Join(dir, strings.TrimSuffix(name, ".bak"))
			backup := filepath.Join(dir, name)
			if _, err := os.Stat(target); errors.Is(err, os.ErrNotExist) {
				if err := os.Rename(backup, target); err != nil {
					return err
				}
			} else {
				_ = os.Remove(backup)
			}
		} else if strings.HasSuffix(name, ".json.tmp") {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
	return nil
}

func (s *Server) persistRecordingMetadata(item recordingFile) error {
	dir := filepath.Join(s.cfg.DataDir, "recordings")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(item, "", "  ")
	if err != nil {
		return err
	}
	target := filepath.Join(dir, filepath.Base(item.ID)+".json")
	tmp := target + ".tmp"
	if err = os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return replaceRecordingFile(tmp, target)
}

func (s *Server) loadRecordingIndex() error {
	dir := filepath.Join(s.cfg.DataDir, "recordings")
	if err := recoverRecordingFiles(dir); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		var item recordingFile
		if json.Unmarshal(data, &item) != nil || item.ID == "" || item.Name == "" {
			continue
		}
		item.Name = filepath.Base(item.Name)
		item.Path = filepath.Join(dir, item.Name)
		if st, err := os.Stat(item.Path); err != nil || st.IsDir() {
			continue
		}
		s.recordingFiles[item.ID] = item
	}
	return nil
}
