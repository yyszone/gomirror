package httpapi

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadOrCreateAuthResetToken(t *testing.T) {
	dir := t.TempDir()
	_, _, first, err := loadOrCreateAuth(dir, "initial-token", false)
	if err != nil || first != "initial-token" {
		t.Fatalf("create initial token: got=%q err=%v", first, err)
	}

	_, _, reset, err := loadOrCreateAuth(dir, "recovered-token", true)
	if err != nil || reset != "recovered-token" {
		t.Fatalf("reset token: got=%q err=%v", reset, err)
	}

	salt, hash, displayed, err := loadOrCreateAuth(dir, "ignored-config-token", false)
	if err != nil {
		t.Fatal(err)
	}
	if displayed != "" {
		t.Fatalf("existing auth must not redisplay a token, got %q", displayed)
	}
	if !verifyAuthToken("recovered-token", salt, hash) {
		t.Fatal("reset token was not persisted")
	}
	if verifyAuthToken("initial-token", salt, hash) {
		t.Fatal("old token remained valid after reset")
	}

	info, err := os.Stat(filepath.Join(dir, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("auth file permissions are too open: %o", info.Mode().Perm())
	}
}
