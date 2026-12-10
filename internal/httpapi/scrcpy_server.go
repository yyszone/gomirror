package httpapi

import (
	"context"
	"io"
	"net/http"
	"time"

	"gomirror/internal/scrcpy"
)

func (s *Server) handleScrcpyServerInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	info, err := scrcpy.GetServerInfo(s.cfg.DataDir)
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, info)
}

func (s *Server) handleScrcpyServerCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	info, err := scrcpy.CheckOfficialUpdate(ctx)
	if err != nil {
		writeJSON(w, 502, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, info)
}

func (s *Server) handleScrcpyServerUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	info, err := scrcpy.DownloadOfficialServer(ctx, s.cfg.DataDir)
	if err != nil {
		writeJSON(w, 502, map[string]any{"error": err.Error()})
		return
	}
	s.logs.Log("info", "scrcpy-server", "已从官方 GitHub Release 下载并校验 scrcpy-server %s，SHA256=%s", info.Version, info.SHA256)
	writeJSON(w, 200, map[string]any{"ok": true, "server": info})
}

func (s *Server) handleScrcpyServerUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 9<<20)
	if err := r.ParseMultipartForm(9 << 20); err != nil {
		writeJSON(w, 400, map[string]any{"error": "上传表单无效：" + err.Error()})
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": "请选择 scrcpy-server 文件"})
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, (8<<20)+1))
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": "读取上传文件失败：" + err.Error()})
		return
	}
	if err := scrcpy.InstallCustomServer(s.cfg.DataDir, header.Filename, data); err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	info, err := scrcpy.GetServerInfo(s.cfg.DataDir)
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	s.logs.Log("info", "scrcpy-server", "用户上传并启用了自定义 scrcpy-server %s，SHA256=%s", info.Version, info.SHA256)
	writeJSON(w, 200, map[string]any{"ok": true, "server": info})
}

func (s *Server) handleScrcpyServerRollback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	if err := scrcpy.RollbackCustomServer(s.cfg.DataDir); err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	info, err := scrcpy.GetServerInfo(s.cfg.DataDir)
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	s.logs.Log("warn", "scrcpy-server", "已回滚 scrcpy-server，当前 SHA256=%s", info.SHA256)
	writeJSON(w, 200, map[string]any{"ok": true, "server": info})
}

func (s *Server) handleScrcpyServerReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	if err := scrcpy.ResetCustomServer(s.cfg.DataDir); err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	info, err := scrcpy.GetServerInfo(s.cfg.DataDir)
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	s.logs.Log("info", "scrcpy-server", "已恢复使用内置 scrcpy-server %s", info.Version)
	writeJSON(w, 200, map[string]any{"ok": true, "server": info})
}
