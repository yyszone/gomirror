
// Package scrcpy manages the official Android-side scrcpy server binary.
//
// Resolution order:
// 1. Verified local cache.
// 2. Download from official GitHub release.
// 3. Embedded official server as offline fallback.
//
// All files are SHA-256 verified before being used.
package scrcpy

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	Version      = "5.0.1"
	serverURL    = "https://github.com/Genymobile/scrcpy/releases/download/v5.0.1/scrcpy-server-v5.0.1"
	serverSHA256 = "764eb6f79811d5211fe9df341120882ba9994c7a61b897d7bf3fb662e53bc536"
	serverFile   = "scrcpy-server-v" + Version

	maxServerSize = 8 << 20
	downloadTries = 3
)

//go:embed assets/scrcpy-server-v5.0.1
var embeddedFS embed.FS

var ensureServerMu sync.Mutex

// EnsureServer returns a verified scrcpy-server file.
//
// Priority:
// 1. Local cache.
// 2. Official GitHub download.
// 3. Embedded offline fallback.
func EnsureServer(ctx context.Context, dataDir string) (string, error) {
	ensureServerMu.Lock()
	defer ensureServerMu.Unlock()

	cacheDir := filepath.Join(dataDir, "scrcpy")

	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		return "", fmt.Errorf("创建 scrcpy 缓存目录失败：%w", err)
	}

	target := filepath.Join(cacheDir, serverFile)

	// 1. Check local cache.
	if ok, err := verifyFile(target); err == nil && ok {
		return target, nil
	}

	// 2. Download from GitHub first.
	tmpPath, downloadErr := downloadServer(ctx, cacheDir)
	if downloadErr == nil {
		if err := installTempFile(tmpPath, target); err == nil {
			return target, nil
		} else {
			downloadErr = fmt.Errorf("安装下载文件失败：%w", err)
		}
	}

	// 3. GitHub failed. Use embedded server.
	embeddedPath, embeddedErr := extractEmbeddedServer(cacheDir)
	if embeddedErr == nil {
		if err := installTempFile(embeddedPath, target); err == nil {
			return target, nil
		} else {
			embeddedErr = fmt.Errorf("安装内置文件失败：%w", err)
		}
	}

	return "", fmt.Errorf(
		"scrcpy-server v%s 初始化失败\n在线下载失败：%v\n内置备用文件失败：%v",
		Version,
		downloadErr,
		embeddedErr,
	)
}

// newHTTPClient explicitly uses system proxy environment variables.
func newHTTPClient() *http.Client {
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          10,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}

	return &http.Client{
		Timeout:   2 * time.Minute,
		Transport: transport,
	}
}

// downloadServer downloads the official server with retries.
func downloadServer(ctx context.Context, cacheDir string) (string, error) {
	client := newHTTPClient()

	var lastErr error

	for attempt := 1; attempt <= downloadTries; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", fmt.Errorf("下载操作已取消：%w", err)
		}

		tmpPath, err := downloadOnce(ctx, client, cacheDir)
		if err == nil {
			return tmpPath, nil
		}

		lastErr = err

		if attempt == downloadTries {
			break
		}

		// Do not repeatedly retry permanent HTTP errors.
		var statusErr *httpStatusError
		if errors.As(err, &statusErr) &&
			statusErr.statusCode >= 400 &&
			statusErr.statusCode < 500 &&
			statusErr.statusCode != http.StatusTooManyRequests {
			break
		}

		delay := time.Duration(attempt) * time.Second

		select {
		case <-ctx.Done():
			return "", fmt.Errorf("下载操作已取消：%w", ctx.Err())
		case <-time.After(delay):
		}
	}

	return "", fmt.Errorf(
		"GitHub 下载重试 %d 次仍然失败：%w",
		downloadTries,
		lastErr,
	)
}

type httpStatusError struct {
	statusCode int
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("GitHub 返回 HTTP %d", e.statusCode)
}

// downloadOnce performs one download attempt.
func downloadOnce(
	ctx context.Context,
	client *http.Client,
	cacheDir string,
) (string, error) {
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		serverURL,
		nil,
	)
	if err != nil {
		return "", fmt.Errorf("创建下载请求失败：%w", err)
	}

	req.Header.Set("User-Agent", "gomirror/"+Version)

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("连接 GitHub 失败：%w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", &httpStatusError{
			statusCode: resp.StatusCode,
		}
	}

	tmp, err := os.CreateTemp(
		cacheDir,
		".scrcpy-server-*.tmp",
	)
	if err != nil {
		return "", fmt.Errorf("创建下载临时文件失败：%w", err)
	}

	tmpPath := tmp.Name()
	success := false

	defer func() {
		if !success {
			_ = os.Remove(tmpPath)
		}
	}()

	hash := sha256.New()

	n, copyErr := io.Copy(
		io.MultiWriter(tmp, hash),
		io.LimitReader(resp.Body, maxServerSize+1),
	)

	closeErr := tmp.Close()

	if copyErr != nil {
		return "", fmt.Errorf("写入下载文件失败：%w", copyErr)
	}

	if closeErr != nil {
		return "", fmt.Errorf("关闭下载文件失败：%w", closeErr)
	}

	if n <= 0 || n > maxServerSize {
		return "", fmt.Errorf("下载文件大小异常：%d bytes", n)
	}

	actual := hex.EncodeToString(hash.Sum(nil))

	if actual != serverSHA256 {
		return "", fmt.Errorf(
			"下载文件 SHA-256 校验失败：期望 %s，实际 %s",
			serverSHA256,
			actual,
		)
	}

	success = true
	return tmpPath, nil
}

// extractEmbeddedServer extracts the embedded official server
// into a temporary file and verifies it before installation.
func extractEmbeddedServer(cacheDir string) (string, error) {
	f, err := embeddedFS.Open("assets/" + serverFile)
	if err != nil {
		return "", fmt.Errorf("读取内置 scrcpy-server 失败：%w", err)
	}
	defer f.Close()

	tmp, err := os.CreateTemp(
		cacheDir,
		".scrcpy-server-embedded-*.tmp",
	)
	if err != nil {
		return "", fmt.Errorf("创建内置文件临时文件失败：%w", err)
	}

	tmpPath := tmp.Name()
	success := false

	defer func() {
		if !success {
			_ = os.Remove(tmpPath)
		}
	}()

	hash := sha256.New()

	n, copyErr := io.Copy(
		io.MultiWriter(tmp, hash),
		io.LimitReader(f, maxServerSize+1),
	)

	closeErr := tmp.Close()

	if copyErr != nil {
		return "", fmt.Errorf("提取内置文件失败：%w", copyErr)
	}

	if closeErr != nil {
		return "", fmt.Errorf("关闭内置文件失败：%w", closeErr)
	}

	if n <= 0 || n > maxServerSize {
		return "", fmt.Errorf("内置文件大小异常：%d bytes", n)
	}

	actual := hex.EncodeToString(hash.Sum(nil))

	if actual != serverSHA256 {
		return "", fmt.Errorf(
			"内置文件 SHA-256 校验失败：期望 %s，实际 %s",
			serverSHA256,
			actual,
		)
	}

	success = true
	return tmpPath, nil
}

// installTempFile replaces the cache file with a verified temporary file.
// The temporary file is in the same directory to avoid cross-volume rename.
func installTempFile(tmpPath, target string) error {
	// The target is either missing or already known to be invalid.
	// Windows does not reliably replace an existing destination with Rename.
	if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("删除旧缓存失败：%w", err)
	}

	if err := os.Rename(tmpPath, target); err != nil {
		return fmt.Errorf("替换缓存文件失败：%w", err)
	}

	return nil
}

// verifyFile checks file size and SHA-256.
func verifyFile(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer f.Close()

	hash := sha256.New()

	n, err := io.Copy(
		hash,
		io.LimitReader(f, maxServerSize+1),
	)
	if err != nil {
		return false, err
	}

	if n <= 0 || n > maxServerSize {
		return false, errors.New("invalid cached server size")
	}

	actual := hex.EncodeToString(hash.Sum(nil))

	return actual == serverSHA256, nil
}
