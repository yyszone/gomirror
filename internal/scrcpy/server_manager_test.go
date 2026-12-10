package scrcpy

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestCustomServerInstallRollbackAndReset(t *testing.T) {
	if Version == "" {
		t.Fatal("embedded server version is empty")
	}
	data, err := embeddedFS.ReadFile(filepath.ToSlash(filepath.Join(assetDir, serverPrefix+Version)))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	name := serverPrefix + Version
	if err := InstallCustomServer(dir, name, data); err != nil {
		t.Fatal(err)
	}
	info, err := GetServerInfo(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Source != "custom" || info.Version != "v"+Version || info.SHA256 == "" {
		t.Fatalf("unexpected custom info: %#v", info)
	}
	selected, err := EnsureServer(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if selected != info.Path {
		t.Fatalf("EnsureServer selected %s, want custom %s", selected, info.Path)
	}
	// A second install stores the previous active binary for rollback.
	changed := append([]byte(nil), data...)
	if err := InstallCustomServer(dir, name, changed); err != nil {
		t.Fatal(err)
	}
	if err := RollbackCustomServer(dir); err != nil {
		t.Fatal(err)
	}
	if err := ResetCustomServer(dir); err != nil {
		t.Fatal(err)
	}
	info, err = GetServerInfo(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Source != "embedded" {
		t.Fatalf("expected embedded after reset, got %#v", info)
	}
}

func TestCustomServerRejectsWrongVersionAndInvalidJar(t *testing.T) {
	dir := t.TempDir()
	if err := InstallCustomServer(dir, serverPrefix+"99.0", []byte("not-a-jar")); err == nil {
		t.Fatal("expected version rejection")
	}
	if err := InstallCustomServer(dir, serverPrefix+Version, []byte("not-a-jar")); err == nil {
		t.Fatal("expected invalid JAR rejection")
	}
	if _, err := os.Stat(filepath.Join(dir, "scrcpy", "custom")); !os.IsNotExist(err) {
		t.Fatalf("unexpected custom directory after rejected upload: %v", err)
	}
}
