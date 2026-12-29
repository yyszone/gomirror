package monitor

import (
	"context"
	"fmt"
	"log"
	"runtime/debug"
	"sync"
	"time"

	"gomonitor/internal/model"
	"gomonitor/internal/store"
)

type Sender interface {
	Notify(model.Monitor, model.Heartbeat, bool)
}

type Engine struct {
	store    *store.Store
	sender   Sender
	mu       sync.Mutex
	next     map[int]time.Time
	running  map[int]bool
	ctx      context.Context
	sem      chan struct{}
	stopping bool
	wg       sync.WaitGroup
}

func NewEngine(s *store.Store, sender Sender) *Engine {
	return &Engine{store: s, sender: sender, next: map[int]time.Time{}, running: map[int]bool{}, ctx: context.Background(), sem: make(chan struct{}, 16)}
}

func (e *Engine) Start(ctx context.Context) {
	e.mu.Lock()
	e.ctx = ctx
	e.mu.Unlock()
	e.schedule()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			e.mu.Lock()
			e.stopping = true
			e.mu.Unlock()
			e.wg.Wait()
			return
		case <-ticker.C:
			e.schedule()
		}
	}
}

func (e *Engine) schedule() {
	now := time.Now()
	for _, m := range e.store.Monitors() {
		if !m.Active || m.ForceInactive {
			continue
		}
		e.launch(m, now)
	}
}

// launch bounds active checks and prevents duplicate checks for the same ID.
func (e *Engine) launch(m model.Monitor, now time.Time) bool {
	select {
	case e.sem <- struct{}{}:
	default:
		return false
	}
	e.mu.Lock()
	if e.stopping || e.running[m.ID] || now.Before(e.next[m.ID]) {
		e.mu.Unlock()
		<-e.sem
		return false
	}
	e.running[m.ID] = true
	interval := m.Interval
	if interval < 5 {
		interval = 60
	}
	e.next[m.ID] = now.Add(time.Duration(interval) * time.Second)
	ctx := e.ctx
	e.wg.Add(1)
	e.mu.Unlock()
	go e.run(ctx, m)
	return true
}

func (e *Engine) run(ctx context.Context, m model.Monitor) {
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Printf("[monitor] panic isolated: monitor=%d name=%q panic=%v\n%s", m.ID, m.Name, recovered, debug.Stack())
		}
		e.mu.Lock()
		e.running[m.ID] = false
		e.mu.Unlock()
		<-e.sem
		e.wg.Done()
	}()
	res := Check(ctx, m)
	if ctx.Err() != nil {
		return // Do not record shutdown cancellation as a service outage.
	}
	old := e.store.Runtime(m.ID)
	failures := 0
	status := 1
	if res.Up {
		failures = 0
	} else {
		failures = old.Failures + 1
		status = old.Status
		if old.UpdatedAt.IsZero() {
			status = 0
		}
		if failures > m.MaxRetries {
			status = 0
		}
	}
	msg := res.Message
	confirmedDown := old.ConfirmedDown
	if !res.Up && failures > m.MaxRetries {
		confirmedDown = true
	} else if res.Up {
		confirmedDown = false
	}
	if !res.Up && failures <= m.MaxRetries {
		msg = fmt.Sprintf("重试中（%d/%d）：%s", failures, m.MaxRetries+1, msg)
	}
	now := time.Now()
	timeText := now.In(time.FixedZone("CST", 8*60*60)).Format("2006-01-02 15:04:05")
	hb := model.Heartbeat{Time: timeText, Ping: res.Ping, Status: status, Msg: msg}
	rt := model.Runtime{MonitorID: m.ID, Status: status, Message: msg, UpdatedAt: now, Failures: failures, ConfirmedDown: confirmedDown}
	if err := e.store.SaveCheckResult(m.ID, hb, rt, res.CertDays); err != nil {
		log.Printf("[monitor] 保存检测结果失败：monitor=%d name=%q err=%v", m.ID, m.Name, err)
		return
	}
	// Respect maxretries for notifications: DOWN is sent only once after the
	// threshold, and RECOVERY is sent only if a DOWN notification was confirmed.
	recovered := res.Up && old.ConfirmedDown
	newlyConfirmedDown := !res.Up && confirmedDown && !old.ConfirmedDown
	if e.sender != nil && (recovered || newlyConfirmedDown) {
		e.sender.Notify(m, hb, !res.Up)
	}
	// Retry at retryInterval while failures are below the configured threshold.
	if !res.Up && failures <= m.MaxRetries {
		retry := m.RetryInterval
		if retry < 5 {
			retry = 5
		}
		e.mu.Lock()
		e.next[m.ID] = time.Now().Add(time.Duration(retry) * time.Second)
		e.mu.Unlock()
	}
}

func (e *Engine) CheckNow(id int) error {
	var target *model.Monitor
	for _, m := range e.store.Monitors() {
		if m.ID == id {
			cp := m
			target = &cp
			break
		}
	}
	if target == nil {
		return fmt.Errorf("monitor %d not found", id)
	}
	e.mu.Lock()
	delete(e.next, id) // Manual checks bypass the normal interval.
	e.mu.Unlock()
	if !e.launch(*target, time.Now()) {
		e.mu.Lock()
		running := e.running[id]
		e.mu.Unlock()
		if running {
			return fmt.Errorf("该监控正在检测")
		}
		return fmt.Errorf("检测任务繁忙，请稍后重试")
	}
	return nil
}
