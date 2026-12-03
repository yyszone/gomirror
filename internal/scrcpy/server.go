
// Package scrcpy manages embedded Android-side scrcpy server binaries.
//
// Servers are embedded at build time from assets/scrcpy-server-v*.
// The highest available version is selected automatically.
// No network access or external download is required.
package scrcpy

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

const (
	serverPrefix  = "scrcpy-server-v"
	assetDir      = "assets"
	maxServerSize = 8 << 20
)

//go:embed assets/scrcpy-server-v*
var embeddedFS embed.FS

// Version is the highest embedded scrcpy-server version.
// It is detected automatically from the embedded filenames.
var Version = detectVersion()

var ensureServerMu sync.Mutex

type embeddedServer struct {
	name    string
	version []int
	data    []byte
	hash    string
}
// ServerInfo describes the selected embedded scrcpy-server resource.
type ServerInfo struct {
	Version string `json:"version"`
	Path    string `json:"path"`
}

// EnsureServer returns the selected embedded scrcpy-server file.
//
// The highest embedded version is selected automatically.
// A valid cached file is reused; otherwise it is extracted again.
func EnsureServer(ctx context.Context, dataDir string) (string, error) {
	if ctx == nil {
		return "", errors.New("scrcpy: context 不能为空")
	}

	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("scrcpy 初始化已取消：%w", err)
	}

	ensureServerMu.Lock()
	defer ensureServerMu.Unlock()

	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("scrcpy 初始化已取消：%w", err)
	}

	server, err := loadLatestEmbeddedServer()
	if err != nil {
		return "", err
	}

	cacheDir := filepath.Join(dataDir, "scrcpy")
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		return "", fmt.Errorf("创建 scrcpy 缓存目录失败：%w", err)
	}

	target := filepath.Join(cacheDir, server.name)

	// Reuse the cache only when its contents match the embedded binary.
	if ok, err := verifyFile(target, server.hash); err != nil {
		return "", fmt.Errorf("检查 scrcpy 缓存失败：%w", err)
	} else if ok {
		return target, nil
	}

	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("scrcpy 初始化已取消：%w", err)
	}

	if err := installEmbeddedServer(server.data, target); err != nil {
		return "", fmt.Errorf("释放内置 scrcpy-server v%s 失败：%w",
			versionString(server.version), err)
	}

	return target, nil
}

// detectVersion returns the highest embedded version.
// An empty string is returned if no valid versioned file exists.
func detectVersion() string {
	server, err := loadLatestEmbeddedServer()
	if err != nil {
		return ""
	}
	return versionString(server.version)
}

// GetServerInfo returns information about the highest embedded server.
func GetServerInfo() (*ServerInfo, error) {
	server, err := loadLatestEmbeddedServer()
	if err != nil {
		return nil, err
	}

	return &ServerInfo{
		Version: "v" + versionString(server.version),
		Path:    filepath.ToSlash(filepath.Join(assetDir, server.name)),
	}, nil
}

// loadLatestEmbeddedServer scans embedded assets and loads the highest version.
func loadLatestEmbeddedServer() (*embeddedServer, error) {
	entries, err := fs.ReadDir(embeddedFS, assetDir)
	if err != nil {
		return nil, fmt.Errorf("读取内置 scrcpy 资源目录失败：%w", err)
	}

	var selected *embeddedServer

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}

		name := entry.Name()
		if !strings.HasPrefix(name, serverPrefix) {
			continue
		}

		versionText := strings.TrimPrefix(name, serverPrefix)
		version, ok := parseVersion(versionText)
		if !ok {
			continue
		}

		info, err := entry.Info()
		if err != nil {
			continue
		}

		if info.Size() <= 0 || info.Size() > maxServerSize {
			continue
		}

		data, err := embeddedFS.ReadFile(filepath.ToSlash(filepath.Join(assetDir, name)))
		if err != nil {
			continue
		}

		if len(data) == 0 || len(data) > maxServerSize {
			continue
		}

		hash := sha256.Sum256(data)

		candidate := &embeddedServer{
			name:    name,
			version: version,
			data:    data,
			hash:    hex.EncodeToString(hash[:]),
		}

		if selected == nil || compareVersion(candidate.version, selected.version) > 0 {
			selected = candidate
		}
	}

	if selected == nil {
		return nil, fmt.Errorf(
			"没有找到有效的内置 scrcpy-server，请将文件放入 %s/，文件名格式为 %s版本号",
			assetDir,
			serverPrefix,
		)
	}

	return selected, nil
}

// parseVersion accepts numeric dotted versions such as 5.0.1 or 6.0.
func parseVersion(value string) ([]int, bool) {
	if value == "" {
		return nil, false
	}

	parts := strings.Split(value, ".")
	version := make([]int, 0, len(parts))

	for _, part := range parts {
		if part == "" {
			return nil, false
		}

		for _, char := range part {
			if char < '0' || char > '9' {
				return nil, false
			}
		}

		number, err := strconv.Atoi(part)
		if err != nil {
			return nil, false
		}

		version = append(version, number)
	}

	return version, true
}

// compareVersion compares two numeric dotted versions.
func compareVersion(a, b []int) int {
	length := len(a)
	if len(b) > length {
		length = len(b)
	}

	for i := 0; i < length; i++ {
		var av, bv int

		if i < len(a) {
			av = a[i]
		}
		if i < len(b) {
			bv = b[i]
		}

		if av > bv {
			return 1
		}
		if av < bv {
			return -1
		}
	}

	return 0
}

func versionString(version []int) string {
	parts := make([]string, len(version))
	for i, number := range version {
		parts[i] = strconv.Itoa(number)
	}
	return strings.Join(parts, ".")
}

// verifyFile checks whether a cached file matches the embedded binary.
func verifyFile(path, expectedHash string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer f.Close()

	hash := sha256.New()

	n, err := io.Copy(hash, io.LimitReader(f, maxServerSize+1))
	if err != nil {
		return false, err
	}

	if n <= 0 || n > maxServerSize {
		return false, nil
	}

	actualHash := hex.EncodeToString(hash.Sum(nil))
	return actualHash == expectedHash, nil
}

// installEmbeddedServer writes the embedded binary to a temporary file,
// then replaces the cache file.
func installEmbeddedServer(data []byte, target string) error {
	if len(data) == 0 || len(data) > maxServerSize {
		return fmt.Errorf("内置文件大小异常：%d bytes", len(data))
	}

	dir := filepath.Dir(target)

	tmp, err := os.CreateTemp(dir, ".scrcpy-server-*.tmp")
	if err != nil {
		return fmt.Errorf("创建临时文件失败：%w", err)
	}

	tmpPath := tmp.Name()
	installed := false

	defer func() {
		if !installed {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("写入内置文件失败：%w", err)
	}

	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("同步内置文件失败：%w", err)
	}

	if err := tmp.Close(); err != nil {
		return fmt.Errorf("关闭临时文件失败：%w", err)
	}

	// The old cache is invalid. Remove it before renaming because
	// os.Rename cannot reliably replace an existing file on Windows.
	if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("删除旧缓存失败：%w", err)
	}

	if err := os.Rename(tmpPath, target); err != nil {
		return fmt.Errorf("安装内置文件失败：%w", err)
	}

	installed = true
	return nil
}
