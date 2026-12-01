package httpapi

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const tokenIterations = 200_000

type authFile struct {
	Version    int    `json:"version"`
	Algorithm  string `json:"algorithm"`
	Iterations int    `json:"iterations"`
	Salt       string `json:"salt"`
	Hash       string `json:"hash"`
}

func loadOrCreateAuth(dataDir, configuredToken string, reset bool) (salt, hash []byte, initialToken string, err error) {
	path := filepath.Join(dataDir, "auth.json")
	if raw, readErr := os.ReadFile(path); readErr == nil && !reset {
		var state authFile
		if json.Unmarshal(raw, &state) != nil || state.Version != 1 || state.Algorithm != "pbkdf2-sha256" || state.Iterations != tokenIterations {
			return nil, nil, "", errors.New("data/auth.json 格式无效；请修复该文件或删除后重新初始化登录令牌")
		}
		salt, err = hex.DecodeString(state.Salt)
		if err != nil || len(salt) < 16 || len(salt) > 64 {
			return nil, nil, "", errors.New("data/auth.json 中的 salt 无效")
		}
		hash, err = hex.DecodeString(state.Hash)
		if err != nil || len(hash) != sha256.Size {
			return nil, nil, "", errors.New("data/auth.json 中的 hash 无效")
		}
		return salt, hash, "", nil
	} else if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return nil, nil, "", fmt.Errorf("读取登录配置失败：%w", readErr)
	}

	initialToken = configuredToken
	if initialToken == "" {
		b := make([]byte, 24)
		if _, err = rand.Read(b); err != nil {
			return nil, nil, "", err
		}
		initialToken = hex.EncodeToString(b)
	}
	salt = make([]byte, 16)
	if _, err = rand.Read(salt); err != nil {
		return nil, nil, "", err
	}
	hash = pbkdf2SHA256([]byte(initialToken), salt, tokenIterations, sha256.Size)
	state := authFile{Version: 1, Algorithm: "pbkdf2-sha256", Iterations: tokenIterations, Salt: hex.EncodeToString(salt), Hash: hex.EncodeToString(hash)}
	if err = writeAuthFile(path, state); err != nil {
		return nil, nil, "", err
	}
	return salt, hash, initialToken, nil
}

func writeAuthFile(path string, state authFile) error {
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".auth-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	// Windows does not replace an existing destination with os.Rename.
	// The temporary file is complete and flushed before removing the old one.
	if runtimeIsWindows() {
		_ = os.Remove(path)
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	_ = os.Chmod(path, 0o600)
	return nil
}

func runtimeIsWindows() bool {
	return os.PathSeparator == '\\'
}

func makeAuthState(token string) (authFile, []byte, []byte, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return authFile{}, nil, nil, err
	}
	hash := pbkdf2SHA256([]byte(token), salt, tokenIterations, sha256.Size)
	state := authFile{Version: 1, Algorithm: "pbkdf2-sha256", Iterations: tokenIterations, Salt: hex.EncodeToString(salt), Hash: hex.EncodeToString(hash)}
	return state, salt, hash, nil
}

func verifyAuthToken(token string, salt, expected []byte) bool {
	if token == "" || len(expected) != sha256.Size || len(salt) < 16 {
		return false
	}
	actual := pbkdf2SHA256([]byte(token), salt, tokenIterations, sha256.Size)
	return subtle.ConstantTimeCompare(actual, expected) == 1
}

func pbkdf2SHA256(password, salt []byte, iterations, keyLen int) []byte {
	hLen := sha256.Size
	blocks := (keyLen + hLen - 1) / hLen
	out := make([]byte, 0, blocks*hLen)
	for block := 1; block <= blocks; block++ {
		mac := hmac.New(sha256.New, password)
		_, _ = mac.Write(salt)
		var counter [4]byte
		binary.BigEndian.PutUint32(counter[:], uint32(block))
		_, _ = mac.Write(counter[:])
		u := mac.Sum(nil)
		t := append([]byte(nil), u...)
		for i := 1; i < iterations; i++ {
			mac = hmac.New(sha256.New, password)
			_, _ = mac.Write(u)
			u = mac.Sum(nil)
			for j := range t {
				t[j] ^= u[j]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}
