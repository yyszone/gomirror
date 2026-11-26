package opslog

import (
	"path/filepath"
	"testing"
)

func TestLoggerPersistsAndLoads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "gomirror.log")
	l, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	l.Log("info", "test", "hello %s", "world")
	if got := l.Entries(0, 10); len(got) != 1 || got[0].Message != "hello world" {
		t.Fatalf("unexpected entries: %#v", got)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l2, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()
	if got := l2.Entries(0, 10); len(got) != 1 || got[0].Message != "hello world" {
		t.Fatalf("log did not persist: %#v", got)
	}
	if err := l2.Clear(); err != nil {
		t.Fatal(err)
	}
	if got := l2.Entries(0, 10); len(got) != 0 {
		t.Fatalf("clear failed: %#v", got)
	}
}
