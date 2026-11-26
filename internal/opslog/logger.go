// Package opslog provides a small bounded in-memory and JSONL operation log.
package opslog

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	maxEntries  = 500
	maxFileSize = 5 << 20
)

type Entry struct {
	ID       uint64 `json:"id"`
	Time     string `json:"time"`
	Level    string `json:"level"`
	Category string `json:"category"`
	Message  string `json:"message"`
}

type Logger struct {
	mu      sync.Mutex
	path    string
	file    *os.File
	entries []Entry
	nextID  uint64
}

func New(path string) (*Logger, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	l := &Logger{path: path, nextID: 1}
	l.loadTail()
	if err := l.open(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *Logger) open() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	l.file = f
	return nil
}

func (l *Logger) loadTail() {
	f, err := os.Open(l.path)
	if err != nil {
		return
	}
	defer f.Close()
	var tail []Entry
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		var e Entry
		if json.Unmarshal(scanner.Bytes(), &e) == nil && e.Message != "" {
			tail = append(tail, e)
			if len(tail) > maxEntries {
				tail = tail[1:]
			}
			if e.ID >= l.nextID {
				l.nextID = e.ID + 1
			}
		}
	}
	l.entries = tail
}

func (l *Logger) Log(level, category, format string, args ...any) {
	if l == nil {
		return
	}
	message := strings.TrimSpace(fmt.Sprintf(format, args...))
	if message == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	e := Entry{ID: l.nextID, Time: time.Now().Format(time.RFC3339), Level: strings.ToLower(level), Category: category, Message: message}
	l.nextID++
	l.entries = append(l.entries, e)
	if len(l.entries) > maxEntries {
		l.entries = append([]Entry(nil), l.entries[len(l.entries)-maxEntries:]...)
	}
	if l.file == nil {
		return
	}
	if st, err := l.file.Stat(); err == nil && st.Size() > maxFileSize {
		_ = l.file.Close()
		_ = os.Remove(l.path + ".1")
		_ = os.Rename(l.path, l.path+".1")
		_ = l.open()
	}
	_ = json.NewEncoder(l.file).Encode(e)
}

func (l *Logger) Entries(after uint64, limit int) []Entry {
	if l == nil {
		return []Entry{}
	}
	if limit <= 0 || limit > maxEntries {
		limit = maxEntries
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Entry, 0, limit)
	for _, e := range l.entries {
		if e.ID > after {
			out = append(out, e)
		}
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

func (l *Logger) Clear() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = nil
	if l.file != nil {
		if err := l.file.Close(); err != nil {
			return err
		}
		l.file = nil
	}
	if err := os.WriteFile(l.path, nil, 0o600); err != nil {
		return err
	}
	return l.open()
}

func (l *Logger) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}
