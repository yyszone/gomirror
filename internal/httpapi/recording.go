
package httpapi

import (
	"context"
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
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const maxRecordingBytes int64 = 4 << 30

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

type deviceScreenRecording struct {
	ID        string
	Serial    string
	Remote    string
	PID       int
	StartedAt time.Time
	Duration  int
	Stopping  bool
	Stop      chan struct{}
	Done      chan struct{}
	Err       error

	audioFile     *os.File
	audioWriter   *oggOpusWriter
	audioPath     string
	audioFirstPTS int64
	audioHasPTS   bool
	audioPackets  int64
	audioError    string
	audioClosed   bool
}

type recordingStartRequest struct {
	Serial         string `json:"serial"`
	DurationSeconds int   `json:"durationSeconds"`
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (s *Server) recordingAudioPacket(serial, codec string, config, payload []byte, pts int64) {
	if !strings.EqualFold(codec, "opus") || len(payload) == 0 {
		return
	}
	s.recordingMu.Lock()
	defer s.recordingMu.Unlock()

	var rec *deviceScreenRecording
	for _, v := range s.recordingSessions {
		if v.Serial == serial {
			rec = v
			break
		}
	}
	if rec == nil || rec.Stopping || rec.audioClosed || rec.audioError != "" {
		return
	}
	if rec.audioWriter == nil {
		if len(config) < 19 || string(config[:8]) != "OpusHead" {
			rec.audioError = "手机 Opus 音频配置无效"
			return
		}
		dir := filepath.Join(s.cfg.DataDir, "recordings")
		if err := os.MkdirAll(dir, 0755); err != nil {
			rec.audioError = err.Error()
			return
		}
		rec.audioPath = filepath.Join(dir, "."+rec.ID+".tmp.ogg")
		f, err := os.OpenFile(rec.audioPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		if err != nil {
			rec.audioError = err.Error()
			return
		}
		rec.audioFile = f
		rec.audioWriter = newOggOpusWriter(f, config)
	}
	if !rec.audioHasPTS {
		rec.audioFirstPTS, rec.audioHasPTS = pts, true
	}
	relative := pts - rec.audioFirstPTS
	if relative < 0 {
		relative = 0
	}
	if err := rec.audioWriter.WritePacket(payload, relative); err != nil {
		rec.audioError = err.Error()
		return
	}
	rec.audioPackets++
}

func (s *Server) closeRecordingAudio(rec *deviceScreenRecording) (string, int64, string) {
	s.recordingMu.Lock()
	defer s.recordingMu.Unlock()

	if rec.audioClosed {
		return rec.audioPath, rec.audioPackets, rec.audioError
	}
	rec.audioClosed = true
	if rec.audioWriter != nil {
		if err := rec.audioWriter.Close(); err != nil && rec.audioError == "" {
			rec.audioError = err.Error()
		}
	}
	if rec.audioFile != nil {
		_ = rec.audioFile.Sync()
		if err := rec.audioFile.Close(); err != nil && rec.audioError == "" {
			rec.audioError = err.Error()
		}
		rec.audioFile = nil
	}
	warning := rec.audioError
	if warning == "" && rec.audioPackets == 0 {
		warning = "录制期间没有收到手机 Opus 音频"
	}
	return rec.audioPath, rec.audioPackets, warning
}

func (s *Server) handleRecordingStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req recordingStartRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"error": "请求参数无效"})
		return
	}
	serial := strings.TrimSpace(req.Serial)
	if serial == "" {
		writeJSON(w, 400, map[string]any{"error": "设备序列号不能为空"})
		return
	}
	if req.DurationSeconds < 0 || req.DurationSeconds > 180 {
		writeJSON(w, 400, map[string]any{"error": "录制时长必须为 0～180 秒"})
		return
	}
	if _, err := s.adb.RunTimeout(serial, 10*time.Second, "shell", "test", "-x", "/system/bin/screenrecord"); err != nil {
		writeJSON(w, 409, map[string]any{"error": "手机无法执行 screenrecord：" + err.Error()})
		return
	}

	s.recordingMu.Lock()
	if s.recordingSessions == nil {
		s.recordingSessions = make(map[string]*deviceScreenRecording)
	}
	for _, v := range s.recordingSessions {
		if v.Serial == serial {
			s.recordingMu.Unlock()
			writeJSON(w, 409, map[string]any{"error": "这台手机已经在录屏"})
			return
		}
	}
	id, err := randomHex(12)
	if err != nil {
		s.recordingMu.Unlock()
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}

	remote := "/sdcard/Download/GoMirror-" + id + ".mp4"
	command := "mkdir -p /sdcard/Download; "
	command += "/system/bin/screenrecord "
	if req.DurationSeconds > 0 {
		command += fmt.Sprintf("--time-limit %d ", req.DurationSeconds)
	}
	command += fmt.Sprintf("%q >/dev/null 2>&1 </dev/null & echo $!", remote)

	out, err := s.adb.Shell(serial, command, 15*time.Second)
	if err != nil {
		s.recordingMu.Unlock()
		writeJSON(w, 500, map[string]any{"error": "启动 screenrecord 失败：" + err.Error()})
		return
	}
	fields := strings.Fields(strings.TrimSpace(string(out)))
	if len(fields) == 0 {
		s.recordingMu.Unlock()
		writeJSON(w, 500, map[string]any{"error": "手机没有返回录屏 PID"})
		return
	}
	pid, err := strconv.Atoi(fields[len(fields)-1])
	if err != nil || pid <= 0 {
		s.recordingMu.Unlock()
		writeJSON(w, 500, map[string]any{"error": "录屏 PID 无效"})
		return
	}

	rec := &deviceScreenRecording{
		ID: id, Serial: serial, Remote: remote, PID: pid,
		StartedAt: time.Now(), Duration: req.DurationSeconds,
		Stop: make(chan struct{}), Done: make(chan struct{}),
	}
	s.recordingSessions[id] = rec
	s.recordingMu.Unlock()

	go s.recordingWorker(rec)
	message := "正在录制，点击停止按钮结束"
	if req.DurationSeconds > 0 {
		message = fmt.Sprintf("正在录制，将在 %d 秒后自动保存", req.DurationSeconds)
	}
	writeJSON(w, 200, map[string]any{"ok": true, "id": id, "message": message})
}

func (s *Server) recordingWorker(rec *deviceScreenRecording) {
	defer close(rec.Done)

	if rec.Duration > 0 {
		timer := time.NewTimer(time.Duration(rec.Duration) * time.Second)
		select {
		case <-rec.Stop:
			if !timer.Stop() {
				<-timer.C
			}
		case <-timer.C:
		}
	} else {
		<-rec.Stop
	}

	s.recordingMu.Lock()
	rec.Stopping = true
	s.recordingMu.Unlock()

	err := s.finishRecording(rec)
	s.recordingMu.Lock()
	rec.Err = err
	if err == nil {
		delete(s.recordingSessions, rec.ID)
	}
	s.recordingMu.Unlock()

	if err != nil {
		s.markRecordingFailed(rec.ID, rec.Serial, err)
	}
}

func (s *Server) finishRecording(rec *deviceScreenRecording) error {
	serial := rec.Serial
	remote := rec.Remote

	// 1. 停止手机端 screenrecord
	stopCommand := fmt.Sprintf(
		"kill -INT %d 2>/dev/null || true; "+
			"i=0; while [ $i -lt 30 ] && kill -0 %d 2>/dev/null; do "+
			"sleep 1; i=$((i+1)); done; "+
			"test -s %q",
		rec.PID, rec.PID, remote,
	)
	if _, err := s.adb.Shell(serial, stopCommand, 40*time.Second); err != nil {
		return fmt.Errorf("停止手机录屏失败：%w", err)
	}

	// 2. 创建电脑端录屏目录
	dir := filepath.Join(s.cfg.DataDir, "recordings")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}

	temp := filepath.Join(dir, "."+rec.ID+".tmp.mp4")
	defer os.Remove(temp)

	// 3. 直接从手机拉取 MP4，不再查询手机端文件大小
	if _, err := s.adb.RunTimeout(
		serial,
		5*time.Minute,
		"pull",
		remote,
		temp,
	); err != nil {
		return fmt.Errorf("拉取手机录屏失败：%w", err)
	}

	// 4. 检查电脑端文件大小
	st, err := os.Stat(temp)
	if err != nil {
		return fmt.Errorf("录屏文件拉取后不存在：%w", err)
	}
	if st.Size() < 32 || st.Size() > maxRecordingBytes {
		return fmt.Errorf("本地录屏文件大小异常：%d 字节", st.Size())
	}

	// 5. 验证 MP4 文件结构
	if err := validateMP4(temp); err != nil {
		return fmt.Errorf("MP4 校验失败：%w", err)
	}

	// 6. 关闭手机音频录制
	audioPath, packets, warning := s.closeRecordingAudio(rec)
	savePath := temp
	merged := filepath.Join(dir, "."+rec.ID+".audio.mp4")
	audioMerged := false

	// 7. 合并视频和音频
	if warning == "" && packets > 0 && audioPath != "" {
		ffmpeg, err := exec.LookPath("ffmpeg")
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			cmd := exec.CommandContext(ctx, ffmpeg,
				"-hide_banner", "-loglevel", "error", "-y",
				"-i", temp,
				"-i", audioPath,
				"-map", "0:v:0",
				"-map", "1:a:0",
				"-c:v", "copy",
				"-c:a", "aac",
				"-b:a", "128k",
				"-movflags", "+faststart",
				merged,
			)
			output, mergeErr := cmd.CombinedOutput()
			cancel()

			if mergeErr == nil && validateMP4(merged) == nil {
				if info, statErr := os.Stat(merged); statErr == nil &&
					info.Size() <= maxRecordingBytes {
					savePath = merged
					audioMerged = true
				}
			} else if mergeErr != nil {
				warning = "音视频合并失败：" + strings.TrimSpace(string(output))
			}
		} else {
			warning = "服务器未安装 FFmpeg"
		}

		if !audioMerged && warning == "" {
			warning = "音视频合并结果校验失败"
		}
	}

	if warning == "" && !audioMerged {
		warning = "没有可用的手机音频数据"
	}

	if !audioMerged {
		_ = os.Remove(merged)
	}

	// 8. 生成最终文件名
	name := fmt.Sprintf(
		"gomirror-%s-%s-%s.mp4",
		time.Now().Format("20060102-150405"),
		serialSafe(serial),
		rec.ID[:6],
	)
	final := filepath.Join(dir, name)

	// 9. 计算文件大小和 SHA256
	info, err := os.Stat(savePath)
	if err != nil {
		return err
	}

	hash, err := fileSHA256(savePath)
	if err != nil {
		return err
	}

	// 10. 保存最终文件
	if err := os.Rename(savePath, final); err != nil {
		return err
	}

	result := recordingFile{
		ID:        rec.ID,
		Serial:    serial,
		Name:      name,
		Path:      final,
		Size:      info.Size(),
		SHA256:    hash,
		CreatedAt: time.Now(),
		Warning:   warning,
	}

	// 11. 持久化录屏元数据
	if err := s.persistRecordingMetadata(result); err != nil {
		_ = os.Remove(final)
		return err
	}

	s.recordingMu.Lock()
	s.recordingFiles[rec.ID] = result
	s.recordingMu.Unlock()

	// 12. 清理音频临时文件
	if audioPath != "" {
		_ = os.Remove(audioPath)
	}


	
	// 13. 清理手机端临时视频
	//
	// 先直接通过 ADB 执行 rm，避免额外拼接 shell 命令。
	// 删除失败时再使用 Shell 方式重试。
	_, cleanupErr := s.adb.RunTimeout(
			serial,
			10*time.Second,
			"shell", "rm", "-f", remote,
		)

		if cleanupErr != nil {
			s.logs.Log(
				"warn",
				"recording",
				"首次删除手机录屏失败，准备重试：设备=%s，路径=%s，错误=%v",
				serial,
				remote,
				cleanupErr,
			)

			_, cleanupErr = s.adb.Shell(
				serial,
				"rm -f "+fmt.Sprintf("%q", remote),
				15*time.Second,
			)
		}

		// 验证文件是否仍然存在。
		if cleanupErr == nil {
			_, verifyErr := s.adb.RunTimeout(
				serial,
				10*time.Second,
				"shell", "test", "-e", remote,
			)

			if verifyErr == nil {
				// 文件仍然存在，再尝试一次删除。
				_, _ = s.adb.RunTimeout(
					serial,
					10*time.Second,
					"shell", "rm", "-f", remote,
				)

				_, verifyErr = s.adb.RunTimeout(
					serial,
					10*time.Second,
					"shell", "test", "-e", remote,
				)
			}

			if verifyErr == nil {
				s.logs.Log(
					"warn",
					"recording",
					"手机录屏文件删除后仍然存在：设备=%s，路径=%s",
					serial,
					remote,
				)
			} else {
				s.logs.Log(
					"info",
					"recording",
					"手机临时录屏已清理：设备=%s，路径=%s",
					serial,
					remote,
				)
			}
		} else {
			s.logs.Log(
				"warn",
				"recording",
				"手机临时录屏清理失败，保留手机原文件：设备=%s，路径=%s，错误=%v",
				serial,
				remote,
				cleanupErr,
			)
		}

	return nil
}

func (s *Server) handleRecordingStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req recordingStartRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"error": "请求参数无效"})
		return
	}
	serial := strings.TrimSpace(req.Serial)
	s.recordingMu.Lock()
	var rec *deviceScreenRecording
	for _, v := range s.recordingSessions {
		if v.Serial == serial {
			rec = v
			break
		}
	}
	if rec == nil {
		s.recordingMu.Unlock()
		writeJSON(w, 409, map[string]any{"error": "当前没有正在录制的手机"})
		return
	}
	if !rec.Stopping {
		rec.Stopping = true
		close(rec.Stop)
	}
	s.recordingMu.Unlock()

	<-rec.Done
	s.recordingMu.Lock()
	err := rec.Err
	result, ok := s.recordingFiles[rec.ID]
	s.recordingMu.Unlock()
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, 500, map[string]any{"error": "录屏保存结果不存在"})
		return
	}
	message := "录屏已保存，包含手机声音"
	if result.Warning != "" {
		message = "录屏已保存：" + result.Warning
	}
	writeJSON(w, 200, map[string]any{"ok": true, "id": result.ID, "file": result, "message": message})
}

func (s *Server) markRecordingFailed(id, serial string, err error) {
	s.recordingMu.Lock()
	entry := s.recordingTokens[id]
	if entry == nil {
		entry = &recordingUploadToken{ID: id, Serial: serial, ExpiresAt: time.Now().Add(24 * time.Hour)}
	}
	entry.Failed, entry.Failure, entry.Uploading = true, err.Error(), false
	s.recordingTokens[id] = entry
	s.recordingMu.Unlock()
	s.logs.Log("error", "recording", "录屏失败 ID=%s：%v", id, err)
}

func serialSafe(v string) string {
	v = strings.ReplaceAll(v, ":", "-")
	v = strings.ReplaceAll(v, "/", "-")
	return strings.ReplaceAll(v, "\\", "-")
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), err
}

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
		return errors.New("MP4 文件过小")
	}
	var offset int64
	var ftyp, moov, mdat bool
	for offset < st.Size() {
		remaining := st.Size() - offset
		if remaining < 8 {
			return errors.New("MP4 Box 头部不完整")
		}
		var h [16]byte
		if _, err := f.ReadAt(h[:8], offset); err != nil {
			return err
		}
		size := uint64(binary.BigEndian.Uint32(h[:4]))
		kind := string(h[4:8])
		head := uint64(8)
		if size == 1 {
			if remaining < 16 {
				return errors.New("MP4 扩展头不完整")
			}
			if _, err := f.ReadAt(h[8:], offset+8); err != nil {
				return err
			}
			size, head = binary.BigEndian.Uint64(h[8:]), 16
		} else if size == 0 {
			size = uint64(remaining)
		}
		if size < head || size > uint64(remaining) {
			return fmt.Errorf("MP4 Box 长度异常：%s", kind)
		}
		switch kind {
		case "ftyp":
			ftyp = true
		case "moov":
			moov = true
		case "mdat":
			mdat = true
		}
		offset += int64(size)
	}
	if !ftyp || !moov || !mdat {
		return errors.New("MP4 缺少 ftyp、moov 或 mdat")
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
		writeJSON(w, 401, map[string]any{"error": "缺少上传令牌"})
		return
	}
	s.recordingMu.Lock()
	entry := s.recordingTokens[token]
	if entry == nil || time.Now().After(entry.ExpiresAt) {
		delete(s.recordingTokens, token)
		s.recordingMu.Unlock()
		writeJSON(w, 401, map[string]any{"error": "上传令牌无效或过期"})
		return
	}
	if entry.Failed {
		s.recordingMu.Unlock()
		writeJSON(w, 409, map[string]any{"error": entry.Failure})
		return
	}
	if entry.Completed {
		item, ok := s.recordingFiles[entry.ID]
		s.recordingMu.Unlock()
		if !ok {
			writeJSON(w, 409, map[string]any{"error": "上传索引不存在"})
			return
		}
		h := sha256.New()
		n, err := io.Copy(h, io.LimitReader(r.Body, maxRecordingBytes+1))
		if err != nil || n != item.Size || hex.EncodeToString(h.Sum(nil)) != item.SHA256 {
			writeJSON(w, 409, map[string]any{"error": "重复上传文件不一致"})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "id": item.ID, "size": item.Size, "sha256": item.SHA256, "deleteLocal": true, "duplicate": true})
		return
	}
	if entry.Uploading {
		s.recordingMu.Unlock()
		writeJSON(w, 409, map[string]any{"error": "文件正在上传"})
		return
	}
	entry.Uploading, entry.UploadedBytes, entry.TotalBytes = true, 0, r.ContentLength
	s.recordingMu.Unlock()

	finished := false
	defer func() {
		if !finished {
			s.recordingMu.Lock()
			if v := s.recordingTokens[token]; v != nil {
				v.Uploading = false
			}
			s.recordingMu.Unlock()
		}
	}()
	if r.ContentLength > maxRecordingBytes {
		writeJSON(w, 413, map[string]any{"error": "文件超过 4 GiB"})
		return
	}
	dir := filepath.Join(s.cfg.DataDir, "recordings")
	if err := os.MkdirAll(dir, 0755); err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	tmp, err := os.CreateTemp(dir, "."+entry.ID+"-*.upload")
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	h := sha256.New()
	n, err := io.Copy(&recordingProgressWriter{server: s, token: token, dst: io.MultiWriter(tmp, h)}, io.LimitReader(r.Body, maxRecordingBytes+1))
	if err == nil && n > maxRecordingBytes {
		err = errors.New("文件超过 4 GiB")
	}
	if err == nil && r.ContentLength >= 0 && n != r.ContentLength {
		err = errors.New("上传长度不完整")
	}
	if err == nil && n == 0 {
		err = errors.New("上传文件为空")
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	f, err := os.Open(tmpPath)
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	var header [12]byte
	_, err = io.ReadFull(f, header[:])
	_ = f.Close()
	if err != nil || string(header[4:8]) != "ftyp" {
		writeJSON(w, 400, map[string]any{"error": "上传文件不是有效 MP4"})
		return
	}
	name := time.Now().Format("20060102-150405.000000000") + "-" + entry.ID + ".mp4"
	final := filepath.Join(dir, name)
	if err := os.Rename(tmpPath, final); err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	_ = os.Chmod(final, 0644)
	result := recordingFile{ID: entry.ID, Serial: entry.Serial, Name: name, Path: final, Size: n, SHA256: hex.EncodeToString(h.Sum(nil)), CreatedAt: time.Now()}
	meta := filepath.Join(dir, entry.ID+".json")
	s.recordingMu.Lock()
	current := s.recordingTokens[token]
	if current == nil || current.ID != entry.ID || time.Now().After(current.ExpiresAt) {
		s.recordingMu.Unlock()
		_ = os.Remove(final)
		writeJSON(w, 409, map[string]any{"error": "上传令牌已失效"})
		return
	}
	data, err := json.MarshalIndent(result, "", "  ")
	if err == nil {
		err = os.WriteFile(meta+".tmp", data, 0600)
	}
	if err == nil {
		err = replaceRecordingFile(meta+".tmp", meta)
	}
	if err != nil {
		s.recordingMu.Unlock()
		_ = os.Remove(final)
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	current.Completed, current.Uploading = true, false
	current.UploadedBytes, current.TotalBytes = n, n
	s.recordingFiles[entry.ID] = result
	_ = s.persistRecordingToken(token, current)
	s.recordingMu.Unlock()
	finished = true
	writeJSON(w, 200, map[string]any{"ok": true, "id": result.ID, "size": n, "sha256": result.SHA256, "deleteLocal": true})
}

func (s *Server) handleRecordingFail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	token := strings.TrimSpace(r.Header.Get("X-GoMirror-Upload-Token"))
	var body struct {
		Error string `json:"error"`
	}
	if token == "" {
		writeJSON(w, 401, map[string]any{"error": "缺少令牌"})
		return
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
		writeJSON(w, 400, map[string]any{"error": "失败信息无效"})
		return
	}
	s.recordingMu.Lock()
	entry := s.recordingTokens[token]
	if entry == nil || time.Now().After(entry.ExpiresAt) || entry.Completed {
		s.recordingMu.Unlock()
		writeJSON(w, 401, map[string]any{"error": "令牌无效"})
		return
	}
	entry.Uploading, entry.Failed = false, true
	entry.Failure = strings.TrimSpace(body.Error)
	if entry.Failure == "" {
		entry.Failure = "手机端录屏失败"
	}
	if len(entry.Failure) > 500 {
		entry.Failure = entry.Failure[:500]
	}
	_ = s.persistRecordingToken(token, entry)
	s.recordingMu.Unlock()
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleRecordingStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	s.recordingMu.Lock()
	if rec := s.recordingSessions[id]; rec != nil {
		state := "recording"
		if rec.Stopping {
			state = "stopping"
		}
		if rec.Err != nil {
			state = "failed"
		}
		started, failure := rec.StartedAt, ""
		if rec.Err != nil {
			failure = rec.Err.Error()
		}
		s.recordingMu.Unlock()
		writeJSON(w, 200, map[string]any{"state": state, "startedAt": started, "error": failure})
		return
	}
	if item, ok := s.recordingFiles[id]; ok {
		s.recordingMu.Unlock()
		writeJSON(w, 200, map[string]any{"state": "completed", "file": item})
		return
	}
	for _, entry := range s.recordingTokens {
		if entry != nil && entry.ID == id && entry.Failed {
			s.recordingMu.Unlock()
			writeJSON(w, 200, map[string]any{"state": "failed", "error": entry.Failure, "serial": entry.Serial})
			return
		}
	}
	s.recordingMu.Unlock()
	writeJSON(w, 200, map[string]any{"state": "not_found"})
}

func (s *Server) handleRecordingList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	s.recordingMu.Lock()
	items := make([]recordingFile, 0, len(s.recordingFiles))
	for _, v := range s.recordingFiles {
		items = append(items, v)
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
		http.Error(w, "method not allowed", 405)
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	s.recordingMu.Lock()
	item, ok := s.recordingFiles[id]
	if !ok {
		s.recordingMu.Unlock()
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(item.Path)
	s.recordingMu.Unlock()
	if err != nil {
		http.Error(w, "录屏文件不存在", 404)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() != item.Size {
		http.Error(w, "录屏文件大小异常", 500)
		return
	}
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": item.Name}))
	http.ServeContent(w, r, item.Name, item.CreatedAt, f)
}

func (s *Server) handleRecordingDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"error": "请求参数无效"})
		return
	}
	id := strings.TrimSpace(req.ID)
	if len(id) != 24 {
		writeJSON(w, 400, map[string]any{"error": "录屏 ID 无效"})
		return
	}
	if _, err := hex.DecodeString(id); err != nil {
		writeJSON(w, 400, map[string]any{"error": "录屏 ID 无效"})
		return
	}
	s.recordingMu.Lock()
	defer s.recordingMu.Unlock()
	item, ok := s.recordingFiles[id]
	if !ok {
		writeJSON(w, 404, map[string]any{"error": "录屏不存在"})
		return
	}
	dir := filepath.Join(s.cfg.DataDir, "recordings")
	expected := filepath.Join(dir, filepath.Base(item.Name))
	if filepath.Clean(item.Path) != filepath.Clean(expected) {
		writeJSON(w, 403, map[string]any{"error": "文件路径异常"})
		return
	}
	if err := os.Remove(expected); err != nil && !errors.Is(err, os.ErrNotExist) {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	if err := os.Remove(filepath.Join(dir, id+".json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		delete(s.recordingFiles, id)
		writeJSON(w, 500, map[string]any{"error": "视频已删除，索引清理失败：" + err.Error()})
		return
	}
	delete(s.recordingFiles, id)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "录屏已删除"})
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
		if v := w.server.recordingTokens[w.token]; v != nil {
			v.UploadedBytes += int64(n)
		}
		w.server.recordingMu.Unlock()
	}
	return n, err
}

func (s *Server) recordingTokenPath(id string) string {
	return filepath.Join(s.cfg.DataDir, "recordings", "token-"+filepath.Base(id)+".json")
}

func (s *Server) persistRecordingToken(token string, entry *recordingUploadToken) error {
	dir := filepath.Join(s.cfg.DataDir, "recordings")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	data, err := json.Marshal(struct {
		Token string `json:"token"`
		ID string `json:"id"`
		Serial string `json:"serial"`
		ExpiresAt time.Time `json:"expiresAt"`
		Completed bool `json:"completed,omitempty"`
		Failed bool `json:"failed,omitempty"`
		Failure string `json:"failure,omitempty"`
	}{token, entry.ID, entry.Serial, entry.ExpiresAt, entry.Completed, entry.Failed, entry.Failure})
	if err != nil {
		return err
	}
	path := s.recordingTokenPath(entry.ID)
	if err := os.WriteFile(path+".tmp", data, 0600); err != nil {
		return err
	}
	return replaceRecordingFile(path+".tmp", path)
}

func (s *Server) loadRecordingTokens() error {
	dir := filepath.Join(s.cfg.DataDir, "recordings")
	items, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.IsDir() || !strings.HasPrefix(item.Name(), "token-") || !strings.HasSuffix(item.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, item.Name()))
		if err != nil {
			continue
		}
		var v struct {
			Token string `json:"token"`
			ID string `json:"id"`
			Serial string `json:"serial"`
			ExpiresAt time.Time `json:"expiresAt"`
			Completed bool `json:"completed"`
			Failed bool `json:"failed"`
			Failure string `json:"failure"`
		}
		if json.Unmarshal(data, &v) != nil || v.Token == "" || v.ID == "" {
			continue
		}
		if time.Now().After(v.ExpiresAt) {
			_ = os.Remove(filepath.Join(dir, item.Name()))
			continue
		}
		s.recordingTokens[v.Token] = &recordingUploadToken{
			ID: v.ID, Serial: v.Serial, ExpiresAt: v.ExpiresAt,
			Completed: v.Completed, Failed: v.Failed, Failure: v.Failure,
		}
	}
	return nil
}

func replaceRecordingFile(temp, target string) error {
	backup := target + ".bak"
	_ = os.Remove(backup)
	if _, err := os.Stat(target); err == nil {
		if err := os.Rename(target, backup); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(temp, target); err != nil {
		if _, e := os.Stat(backup); e == nil {
			_ = os.Rename(backup, target)
		}
		return err
	}
	_ = os.Remove(backup)
	return nil
}

func recoverRecordingFiles(dir string) error {
	items, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, item := range items {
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
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return replaceRecordingFile(tmp, target)
}

func (s *Server) loadRecordingIndex() error {
	dir := filepath.Join(s.cfg.DataDir, "recordings")
	if err := recoverRecordingFiles(dir); err != nil {
		return err
	}
	items, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range items {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") || strings.HasPrefix(entry.Name(), "token-") {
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
