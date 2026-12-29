package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"gomonitor/internal/model"
)

type Store struct {
	mu   sync.RWMutex
	path string
	data model.State
}

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, err
	}
	s := &Store{path: path, data: model.NewState()}
	b, err := os.ReadFile(path)
	if err == nil {
		if decodeState(b, &s.data) == nil {
			s.normalize()
			return s, nil
		}
		// Recover a complete JSON object when only trailing bytes were damaged.
		s.data = model.NewState()
		if decodeLeadingJSON(b, &s.data) == nil {
			corrupt := path + ".corrupt." + time.Now().Format("20060102-150405")
			if renameErr := os.Rename(path, corrupt); renameErr != nil {
				return nil, fmt.Errorf("备份损坏状态文件失败：%w", renameErr)
			}
			s.normalize()
			if saveErr := s.saveLocked(); saveErr != nil {
				return nil, fmt.Errorf("恢复 JSON 主体后保存失败：%w", saveErr)
			}
			fmt.Printf("[store] 已从损坏文件中恢复完整 JSON 主体，原文件保留为 %s\n", corrupt)
			return s, nil
		}
		// A complete temp file may exist if power was lost just before rename.
		for _, candidate := range []string{path + ".tmp", path + ".bak"} {
			data, readErr := os.ReadFile(candidate)
			s.data = model.NewState()
			if readErr != nil || decodeState(data, &s.data) != nil {
				continue
			}
			corrupt := path + ".corrupt." + time.Now().Format("20060102-150405")
			if renameErr := os.Rename(path, corrupt); renameErr != nil {
				return nil, fmt.Errorf("备份损坏状态文件失败：%w", renameErr)
			}
			if replaceErr := atomicReplace(path, data, nil); replaceErr != nil {
				return nil, fmt.Errorf("恢复状态文件失败：%w", replaceErr)
			}
			s.normalize()
			if saveErr := s.saveLocked(); saveErr != nil {
				return nil, fmt.Errorf("保存恢复后的状态失败：%w", saveErr)
			}
			fmt.Printf("[store] state.json 已损坏，已从 %s 恢复；原文件保留为 %s\n", filepath.Base(candidate), corrupt)
			return s, nil
		}
		return nil, fmt.Errorf("状态文件损坏：%w；临时文件和备份均不可恢复，原文件已保留", json.Unmarshal(b, &s.data))
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	// If the main file is missing, prefer a fully-written temp file or backup
	// rather than silently creating an empty state and losing monitor data.
	for _, candidate := range []string{path + ".tmp", path + ".bak"} {
		data, readErr := os.ReadFile(candidate)
		s.data = model.NewState()
		if readErr != nil || decodeState(data, &s.data) != nil {
			continue
		}
		if replaceErr := atomicReplace(path, data, nil); replaceErr != nil {
			return nil, fmt.Errorf("恢复缺失状态文件失败：%w", replaceErr)
		}
		s.normalize()
		fmt.Printf("[store] state.json 不存在，已从 %s 恢复\n", filepath.Base(candidate))
		return s, nil
	}
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return s, nil
}

func decodeState(b []byte, dst *model.State) error {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("state JSON root must be an object")
	}
	*dst = model.NewState()
	return json.Unmarshal(b, dst)
}

// decodeLeadingJSON accepts a complete first JSON value and ignores only
// trailing bytes. It is intended for recovery from files damaged by an
// interrupted append/write; it never accepts a truncated JSON document.
func decodeLeadingJSON(b []byte, dst *model.State) error {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("state JSON root must be an object")
	}
	*dst = model.NewState()
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.InputOffset() == 0 {
		return errors.New("empty JSON document")
	}
	return nil
}

func (s *Store) normalize() {
	if s.data.Settings.SiteName == "" {
		s.data.Settings.SiteName = "服务监控"
	}
	if s.data.Settings.PublicSlug == "" {
		s.data.Settings.PublicSlug = "yyszone"
	}
	if s.data.Heartbeats == nil {
		s.data.Heartbeats = map[string][]model.Heartbeat{}
	}
	if s.data.Runtime == nil {
		s.data.Runtime = map[int]model.Runtime{}
	}
	if s.data.Monitors == nil {
		s.data.Monitors = []model.Monitor{}
	}
	if s.data.Notifications == nil {
		s.data.Notifications = []model.Notification{}
	}
	maxM, maxN := 0, 0
	for i := range s.data.Monitors {
		s.data.Monitors[i].Normalize()
		if s.data.Monitors[i].ID > maxM {
			maxM = s.data.Monitors[i].ID
		}
	}
	for _, n := range s.data.Notifications {
		if n.ID > maxN {
			maxN = n.ID
		}
	}
	if s.data.NextMonitorID <= maxM {
		s.data.NextMonitorID = maxM + 1
	}
	if s.data.NextNotifyID <= maxN {
		s.data.NextNotifyID = maxN + 1
	}
}

func (s *Store) saveLocked() error {
	// Compact JSON substantially reduces flash writes and serialization cost.
	b, err := json.Marshal(s.data)
	if err != nil {
		return err
	}
	return atomicReplace(s.path, b, func() error {
		// Keep the previous complete file as a hard-link backup. This is cheap
		// on the same filesystem and avoids copying a large state file each tick.
		bakTmp := s.path + ".bak.tmp"
		_ = os.Remove(bakTmp)
		if err := os.Link(s.path, bakTmp); err != nil {
			return nil // First save or filesystem without hard-link support.
		}
		if err := os.Rename(bakTmp, s.path+".bak"); err != nil {
			// Windows does not replace an existing destination on Rename.
			_ = os.Remove(s.path + ".bak")
			if retryErr := os.Rename(bakTmp, s.path+".bak"); retryErr != nil {
				_ = os.Remove(bakTmp)
				return retryErr
			}
		}
		return nil
	})
}

func atomicReplace(path string, data []byte, beforeRename func() error) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return closeErr
	}
	if beforeRename != nil {
		if err := beforeRename(); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, path); err != nil {
		// Windows cannot atomically replace an existing file. Preserve the
		// previous file and roll it back if promotion of the temp file fails.
		old := path + ".old"
		_ = os.Remove(old)
		if moveErr := os.Rename(path, old); moveErr != nil {
			_ = os.Remove(tmp)
			return err
		}
		if moveErr := os.Rename(tmp, path); moveErr != nil {
			_ = os.Rename(old, path)
			_ = os.Remove(tmp)
			return moveErr
		}
		_ = os.Remove(old)
	}
	// Persist the directory entry update on Linux/Armbian.
	if dir, err := os.Open(filepath.Dir(path)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

func (s *Store) Snapshot() model.State {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, _ := json.Marshal(s.data)
	var cp model.State
	_ = json.Unmarshal(b, &cp)
	return cp
}

func (s *Store) ReplaceBackup(version string, monitors []model.Monitor, notices []model.Notification) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if version != "" {
		s.data.BackupVersion = version
	}
	s.data.Monitors = monitors
	s.data.Notifications = notices
	s.data.Heartbeats = map[string][]model.Heartbeat{}
	s.data.Runtime = map[int]model.Runtime{}
	maxM, maxN := 0, 0
	for i := range s.data.Monitors {
		s.data.Monitors[i].Normalize()
		if s.data.Monitors[i].ID > maxM {
			maxM = s.data.Monitors[i].ID
		}
	}
	for _, n := range notices {
		if n.ID > maxN {
			maxN = n.ID
		}
	}
	s.data.NextMonitorID, s.data.NextNotifyID = maxM+1, maxN+1
	return s.saveLocked()
}

func (s *Store) SaveMonitor(m model.Monitor) (model.Monitor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m.Normalize()
	found := false
	for i := range s.data.Monitors {
		if s.data.Monitors[i].ID == m.ID {
			s.data.Monitors[i] = m
			found = true
			break
		}
	}
	if !found {
		if m.ID <= 0 {
			m.ID = s.data.NextMonitorID
			s.data.NextMonitorID++
		}
		s.data.Monitors = append(s.data.Monitors, m)
	}
	if err := s.saveLocked(); err != nil {
		return m, err
	}
	return m, nil
}

func (s *Store) DeleteMonitor(id int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.data.Monitors[:0]
	for _, m := range s.data.Monitors {
		if m.ID != id {
			out = append(out, m)
		}
	}
	s.data.Monitors = out
	delete(s.data.Heartbeats, itoa(id))
	delete(s.data.Runtime, id)
	return s.saveLocked()
}

func (s *Store) SaveNotification(n model.Notification) (model.Notification, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	found := false
	for i := range s.data.Notifications {
		if s.data.Notifications[i].ID == n.ID {
			s.data.Notifications[i] = n
			found = true
			break
		}
	}
	if !found {
		if n.ID <= 0 {
			n.ID = s.data.NextNotifyID
			s.data.NextNotifyID++
		}
		s.data.Notifications = append(s.data.Notifications, n)
	}
	if err := s.saveLocked(); err != nil {
		return n, err
	}
	return n, nil
}

func (s *Store) DeleteNotification(id int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.data.Notifications[:0]
	for _, n := range s.data.Notifications {
		if n.ID != id {
			out = append(out, n)
		}
	}
	s.data.Notifications = out
	for i := range s.data.Monitors {
		delete(s.data.Monitors[i].NotificationIDs, itoa(id))
	}
	return s.saveLocked()
}

// Runtime returns one monitor runtime without cloning the complete state.
func (s *Store) Runtime(id int) model.Runtime {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.Runtime[id]
}

// SaveCheckResult commits heartbeat, runtime and certificate metadata in one
// atomic disk write instead of serializing the entire state twice per check.
func (s *Store) SaveCheckResult(id int, hb model.Heartbeat, rt model.Runtime, certDays *int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := itoa(id)
	list := append(s.data.Heartbeats[key], hb)
	if len(list) > 1000 {
		list = append([]model.Heartbeat(nil), list[len(list)-1000:]...)
	}
	s.data.Heartbeats[key] = list
	s.data.Runtime[id] = rt
	for i := range s.data.Monitors {
		if s.data.Monitors[i].ID == id {
			s.data.Monitors[i].CertDaysRemaining = nil
			if certDays != nil {
				v := *certDays
				s.data.Monitors[i].CertDaysRemaining = &v
			}
			break
		}
	}
	return s.saveLocked()
}

func (s *Store) SaveHeartbeat(id int, hb model.Heartbeat, rt model.Runtime) error {
	return s.SaveCheckResult(id, hb, rt, nil)
}

func (s *Store) UpdateMonitorRuntime(id int, update func(*model.Monitor)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Monitors {
		if s.data.Monitors[i].ID == id {
			update(&s.data.Monitors[i])
			return s.saveLocked()
		}
	}
	return nil
}

func (s *Store) UpdateSettings(v model.Settings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v.SiteName == "" {
		v.SiteName = "服务监控"
	}
	if v.PublicSlug == "" {
		v.PublicSlug = "yyszone"
	}
	s.data.Settings = v
	return s.saveLocked()
}

func (s *Store) Monitors() []model.Monitor {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := append([]model.Monitor(nil), s.data.Monitors...)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func itoa(v int) string { return fmtInt(v) }
