// Package scrcpy manages embedded Android-side scrcpy server binaries.
//
// Servers are embedded at build time from assets/scrcpy-server-v*.
// The highest available version is selected automatically.
// No network access or external download is required.
package scrcpy

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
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

// ServerInfo describes the currently selected scrcpy-server resource.
type ServerInfo struct {
	Version string `json:"version"`
	Path    string `json:"path"`
	Source  string `json:"source"`
	SHA256  string `json:"sha256"`
}

type OfficialUpdateInfo struct {
	CurrentVersion string `json:"currentVersion"`
	LatestVersion  string `json:"latestVersion"`
	Compatible     bool   `json:"compatible"`
	AssetURL       string `json:"assetUrl"`
	SHA256         string `json:"sha256"`
	Size           int64  `json:"size"`
}

// EnsureServer returns the selected scrcpy-server file. A compatible custom
// server takes precedence; otherwise the highest embedded version is extracted.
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

	customPath := filepath.Join(cacheDir, "custom", server.name)
	if ok, err := verifyJARFile(customPath); err != nil {
		return "", fmt.Errorf("检查自定义 scrcpy-server 失败：%w", err)
	} else if ok {
		return customPath, nil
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
func GetServerInfo(dataDir string) (*ServerInfo, error) {
	server, err := loadLatestEmbeddedServer()
	if err != nil {
		return nil, err
	}
	customPath := filepath.Join(dataDir, "scrcpy", "custom", server.name)
	if ok, _ := verifyJARFile(customPath); ok {
		hash, _ := fileSHA256(customPath)
		return &ServerInfo{Version: "v" + versionString(server.version), Path: customPath, Source: "custom", SHA256: hash}, nil
	}
	return &ServerInfo{Version: "v" + versionString(server.version), Path: filepath.ToSlash(filepath.Join(assetDir, server.name)), Source: "embedded", SHA256: server.hash}, nil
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

type githubRelease struct {
	TagName string `json:"tag_name"`
	Assets  []struct {
		Name   string `json:"name"`
		Size   int64  `json:"size"`
		Digest string `json:"digest"`
		URL    string `json:"browser_download_url"`
	} `json:"assets"`
}

// CheckOfficialUpdate reads GitHub's release metadata. The server binary is
// considered compatible only when the official release tag matches this
// Go client's protocol version; scrcpy's wire protocol is not version-stable.
func CheckOfficialUpdate(ctx context.Context) (*OfficialUpdateInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/Genymobile/scrcpy/releases/latest", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "GoMirror")
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("查询官方 scrcpy 发布信息失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub API 返回 HTTP %d", resp.StatusCode)
	}
	var release githubRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&release); err != nil {
		return nil, err
	}
	info := &OfficialUpdateInfo{CurrentVersion: "v" + Version, LatestVersion: release.TagName, Compatible: strings.TrimPrefix(release.TagName, "v") == Version}
	for _, asset := range release.Assets {
		if asset.Name == serverPrefix+strings.TrimPrefix(release.TagName, "v") {
			info.AssetURL, info.Size = asset.URL, asset.Size
			if strings.HasPrefix(asset.Digest, "sha256:") {
				info.SHA256 = strings.TrimPrefix(asset.Digest, "sha256:")
			}
			break
		}
	}
	return info, nil
}

// DownloadOfficialServer downloads only the exact server version supported by
// this Go client and verifies the SHA-256 digest published by GitHub Releases.
func DownloadOfficialServer(ctx context.Context, dataDir string) (*ServerInfo, error) {
	info, err := CheckOfficialUpdate(ctx)
	if err != nil {
		return nil, err
	}
	if !info.Compatible {
		return nil, fmt.Errorf("官方最新版本 %s 与当前 Go 客户端协议版本 %s 不一致；请先升级 GoMirror 客户端，不能单独替换 scrcpy-server", info.LatestVersion, info.CurrentVersion)
	}
	if info.AssetURL == "" || len(info.SHA256) != 64 {
		return nil, errors.New("GitHub 没有提供当前版本的 scrcpy-server 文件或 SHA-256 摘要")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, info.AssetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "GoMirror")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("下载官方 scrcpy-server 失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载官方 scrcpy-server 返回 HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxServerSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data) > maxServerSize {
		return nil, fmt.Errorf("官方 scrcpy-server 文件大小异常：%d", len(data))
	}
	sum := sha256.Sum256(data)
	actual := hex.EncodeToString(sum[:])
	if !strings.EqualFold(actual, info.SHA256) {
		return nil, fmt.Errorf("官方 scrcpy-server SHA-256 校验失败：期望 %s，实际 %s", info.SHA256, actual)
	}
	if err := InstallCustomServer(dataDir, serverPrefix+Version, data); err != nil {
		return nil, err
	}
	return GetServerInfo(dataDir)
}

// InstallCustomServer accepts only a valid JAR matching the protocol version
// compiled into this client. The previous custom binary is retained for rollback.
func InstallCustomServer(dataDir, filename string, data []byte) error {
	filename = filepath.Base(strings.TrimSpace(filename))
	filename = strings.TrimSuffix(filename, ".jar")
	if filename != serverPrefix+Version {
		return fmt.Errorf("自定义 scrcpy-server 版本必须为 %s（当前 Go 客户端协议版本）", serverPrefix+Version)
	}
	if len(data) == 0 || len(data) > maxServerSize {
		return fmt.Errorf("scrcpy-server 大小必须在 1 byte 到 %d bytes 之间", maxServerSize)
	}
	if !validJAR(data) {
		return errors.New("上传文件不是有效的 JAR/ZIP 文件")
	}
	customDir := filepath.Join(dataDir, "scrcpy", "custom")
	if err := os.MkdirAll(customDir, 0755); err != nil {
		return err
	}
	active := filepath.Join(customDir, filename)
	previous := active + ".previous"
	if ok, _ := verifyJARFile(active); ok {
		old, err := os.ReadFile(active)
		if err != nil {
			return err
		}
		if err := installEmbeddedServer(old, previous); err != nil {
			return fmt.Errorf("备份旧 scrcpy-server 失败：%w", err)
		}
	}
	if err := installEmbeddedServer(data, active); err != nil {
		return fmt.Errorf("安装自定义 scrcpy-server 失败：%w", err)
	}
	return nil
}

func RollbackCustomServer(dataDir string) error {
	server, err := loadLatestEmbeddedServer()
	if err != nil {
		return err
	}
	active := filepath.Join(dataDir, "scrcpy", "custom", server.name)
	previous := active + ".previous"
	ok, err := verifyJARFile(previous)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("没有可回滚的上一版自定义 scrcpy-server")
	}
	current, readErr := os.ReadFile(active)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return readErr
	}
	if readErr == nil {
		if err := installEmbeddedServer(current, previous+".swap"); err != nil {
			return err
		}
	}
	if err := os.Remove(active); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(previous, active); err != nil {
		if current != nil {
			_ = os.Rename(previous+".swap", active)
		}
		return err
	}
	if current != nil {
		if err := os.Rename(previous+".swap", previous); err != nil {
			return err
		}
	}
	return nil
}

func ResetCustomServer(dataDir string) error {
	server, err := loadLatestEmbeddedServer()
	if err != nil {
		return err
	}
	active := filepath.Join(dataDir, "scrcpy", "custom", server.name)
	for _, path := range []string{active, active + ".previous", active + ".previous.swap"} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func verifyJARFile(path string) (bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return validJAR(data), nil
}

func validJAR(data []byte) bool {
	if len(data) < 4 || len(data) > maxServerSize || !bytes.Equal(data[:4], []byte{'P', 'K', 3, 4}) {
		return false
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(zr.File) == 0 {
		return false
	}
	hasDex, hasManifest := false, false
	for _, file := range zr.File {
		switch file.Name {
		case "classes.dex":
			hasDex = true
		case "AndroidManifest.xml":
			hasManifest = true
		}
	}
	return hasDex && hasManifest
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, maxServerSize+1)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
