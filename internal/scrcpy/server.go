// Package scrcpy manages the official Android-side scrcpy server binary.
// The binary is downloaded on first use, SHA-256 checked, cached locally and
// pushed to the selected Android device on demand.
package scrcpy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	Version       = "5.0.1"
	serverURL     = "https://github.com/Genymobile/scrcpy/releases/download/v5.0.1/scrcpy-server-v5.0.1"
	serverSHA256  = "764eb6f79811d5211fe9df341120882ba9994c7a61b897d7bf3fb662e53bc536"
	serverFile    = "scrcpy-server-v" + Version
	maxServerSize = 8 << 20
)

var ensureServerMu sync.Mutex

// EnsureServer returns a verified scrcpy-server file. It is cached beneath
// dataDir/scrcpy and downloaded atomically only when missing or invalid.
// A process-wide lock prevents simultaneous first-time device sessions from
// racing to download/replace the same cache file.
func EnsureServer(ctx context.Context, dataDir string) (string, error) {
	ensureServerMu.Lock()
	defer ensureServerMu.Unlock()
	cacheDir := filepath.Join(dataDir, "scrcpy")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return "", fmt.Errorf("创建 scrcpy 缓存目录失败：%w", err)
	}
	path := filepath.Join(cacheDir, serverFile)
	if ok, err := verifyFile(path); err == nil && ok {
		return path, nil
	}
	// Remove an invalid stale cache entry before rename; os.Rename cannot
	// replace an existing destination on Windows.
	_ = os.Remove(path)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, serverURL, nil)
	if err != nil {
		return "", err
	}
	client := &http.Client{Timeout: 2 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("下载 scrcpy-server v%s 失败：%w。请检查 NAS 网络或 GitHub 访问；也可以手动下载官方文件放入 %s", Version, err, cacheDir)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载 scrcpy-server 失败：GitHub 返回 HTTP %d", resp.StatusCode)
	}
	tmp, err := os.CreateTemp(cacheDir, ".scrcpy-server-*.tmp")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, maxServerSize+1))
	closeErr := tmp.Close()
	if copyErr != nil {
		return "", copyErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	if n <= 0 || n > maxServerSize {
		return "", fmt.Errorf("scrcpy-server 文件大小异常：%d bytes", n)
	}
	actual := hex.EncodeToString(h.Sum(nil))
	if actual != serverSHA256 {
		return "", fmt.Errorf("scrcpy-server SHA-256 校验失败：期望 %s，实际 %s", serverSHA256, actual)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return "", fmt.Errorf("缓存 scrcpy-server 失败：%w", err)
	}
	return path, nil
}

func verifyFile(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, maxServerSize+1))
	if err != nil {
		return false, err
	}
	if n <= 0 || n > maxServerSize {
		return false, errors.New("invalid cached server size")
	}
	return hex.EncodeToString(h.Sum(nil)) == serverSHA256, nil
}
