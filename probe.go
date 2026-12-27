package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	statusUp       = "up"
	statusDegraded = "degraded"
	statusDown     = "down"
	statusUnknown  = "unknown"
)

// DayStat 是某个服务一天的探测汇总：可用率 = Up / Total，MsSum 用于算日均耗时。
type DayStat struct {
	Date  string `json:"date"`
	Up    int    `json:"up"`
	Total int    `json:"total"`
	MsSum int64  `json:"ms_sum"`
}

// Event 记录一次状态翻转（up / degraded / down 之间），供「近期状态变化」展示。
type Event struct {
	Time   time.Time `json:"time"`
	Target string    `json:"target"`
	Name   string    `json:"name"`
	From   string    `json:"from"`
	To     string    `json:"to"`
	Detail string    `json:"detail,omitempty"`
}

// TargetState 是单个服务的当前状态与历史逐日数据。
type TargetState struct {
	ID         string             `json:"id"`
	Status     string             `json:"status"`
	Since      time.Time          `json:"since"`
	CheckedAt  time.Time          `json:"checked_at"`
	HTTPStatus int                `json:"http_status"`
	LatencyMs  int                `json:"latency_ms"`
	Error      string             `json:"error,omitempty"`
	Days       map[string]DayStat `json:"days"`
}

type State struct {
	UpdatedAt time.Time               `json:"updated_at"`
	Targets   map[string]*TargetState `json:"targets"`
	Events    []Event                 `json:"events"`
}

// Store 持有内存状态并负责原子落盘（写临时文件后改名）。
type Store struct {
	mu    sync.RWMutex
	cfg   *Config
	path  string
	state *State
}

func newStore(cfg *Config, path string) (*Store, error) {
	s := &Store{
		cfg:   cfg,
		path:  path,
		state: &State{Targets: map[string]*TargetState{}},
	}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &s.state); err != nil {
			log.Printf("[status] 状态文件无法解析，已另存为 %s.broken 并重新开始: %v", path, err)
			_ = os.WriteFile(path+".broken", b, 0o600)
			s.state = &State{Targets: map[string]*TargetState{}}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if s.state.Targets == nil {
		s.state.Targets = map[string]*TargetState{}
	}
	for _, t := range cfg.Targets {
		ts := s.state.Targets[t.ID]
		if ts == nil {
			ts = &TargetState{ID: t.ID, Status: statusUnknown}
			s.state.Targets[t.ID] = ts
		}
		if ts.Days == nil {
			ts.Days = map[string]DayStat{}
		}
		if ts.Status == "" {
			ts.Status = statusUnknown
		}
	}
	return s, nil
}

// saveLocked 调用方必须持有写锁。
func (s *Store) saveLocked() {
	b, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		log.Printf("[status] 序列化状态失败: %v", err)
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		log.Printf("[status] 创建数据目录失败: %v", err)
		return
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		log.Printf("[status] 写入状态文件失败: %v", err)
		return
	}
	if err := os.Rename(tmp, s.path); err != nil {
		log.Printf("[status] 替换状态文件失败: %v", err)
	}
}

// Prober 定时并发探测所有目标，把结果并入 Store。
type Prober struct {
	cfg    *Config
	store  *Store
	loc    *time.Location
	client *http.Client
}

func newProber(cfg *Config, store *Store, loc *time.Location) *Prober {
	return &Prober{
		cfg:   cfg,
		store: store,
		loc:   loc,
		client: &http.Client{
			Timeout: time.Duration(cfg.TimeoutSeconds) * time.Second,
		},
	}
}

// Run 启动后立刻探测一轮，之后按 interval 周期执行，直到 ctx 取消。
func (p *Prober) Run(ctx context.Context) {
	p.runOnce()
	ticker := time.NewTicker(time.Duration(p.cfg.IntervalSeconds) * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.runOnce()
		}
	}
}

type checkResult struct {
	status string
	code   int
	ms     int
	err    string
}

func (p *Prober) runOnce() {
	results := make(map[string]checkResult, len(p.cfg.Targets))
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, target := range p.cfg.Targets {
		wg.Add(1)
		go func(t Target) {
			defer wg.Done()
			r := p.check(t)
			mu.Lock()
			results[t.ID] = r
			mu.Unlock()
		}(target)
	}
	wg.Wait()
	// 用探测完成的时刻落账，避免慢目标拖长「最近更新」的滞后
	p.apply(time.Now(), results)
}

func (p *Prober) check(t Target) checkResult {
	req, err := http.NewRequest(http.MethodGet, t.URL, nil)
	if err != nil {
		return checkResult{status: statusDown, err: "探测地址无效"}
	}
	req.Header.Set("User-Agent", "nanmo-status/1.0 (+https://status.nymf.top)")
	req.Header.Set("Cache-Control", "no-cache")

	start := time.Now()
	resp, err := p.client.Do(req)
	ms := int(time.Since(start).Milliseconds())
	if err != nil {
		return checkResult{status: statusDown, ms: ms, err: rootError(err)}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 256<<10))

	expect := t.Expect
	if expect == 0 {
		expect = http.StatusOK
	}
	if resp.StatusCode != expect {
		return checkResult{
			status: statusDown,
			code:   resp.StatusCode,
			ms:     ms,
			err:    fmt.Sprintf("返回 HTTP %d，预期 %d", resp.StatusCode, expect),
		}
	}
	if p.cfg.SlowMs > 0 && ms > p.cfg.SlowMs {
		return checkResult{status: statusDegraded, code: resp.StatusCode, ms: ms}
	}
	return checkResult{status: statusUp, code: resp.StatusCode, ms: ms}
}

// rootError 去掉 net/http 包在 url.Error 外层的包装，只留根因，便于页面显示。
func rootError(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	msg := err.Error()
	if len(msg) > 160 {
		msg = msg[:160] + "…"
	}
	return msg
}

func (p *Prober) apply(now time.Time, results map[string]checkResult) {
	day := now.In(p.loc).Format("2006-01-02")
	cutoff := now.In(p.loc).AddDate(0, 0, -p.cfg.RetentionDays).Format("2006-01-02")

	s := p.store
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.state

	for _, t := range p.cfg.Targets {
		ts := st.Targets[t.ID]
		if ts == nil {
			continue
		}
		r := results[t.ID]
		prev := ts.Status

		d := ts.Days[day]
		d.Date = day
		d.Total++
		if r.status != statusDown {
			d.Up++
		}
		if r.ms > 0 {
			d.MsSum += int64(r.ms)
		}
		ts.Days[day] = d

		if r.status != prev {
			ts.Since = now
			if prev != statusUnknown {
				ev := Event{
					Time:   now,
					Target: t.ID,
					Name:   t.Name,
					From:   prev,
					To:     r.status,
					Detail: eventDetail(prev, r, p.cfg.SlowMs),
				}
				st.Events = append([]Event{ev}, st.Events...)
				if len(st.Events) > maxEvents {
					st.Events = st.Events[:maxEvents]
				}
				log.Printf("[status] %s: %s -> %s %s", t.ID, prev, r.status, ev.Detail)
			}
		}
		ts.Status = r.status
		ts.CheckedAt = now
		ts.HTTPStatus = r.code
		ts.LatencyMs = r.ms
		ts.Error = r.err

		for d := range ts.Days {
			if d < cutoff {
				delete(ts.Days, d)
			}
		}
	}
	st.UpdatedAt = now
	s.saveLocked()
}

func eventDetail(prev string, r checkResult, slowMs int) string {
	switch r.status {
	case statusDown:
		return r.err
	case statusDegraded:
		return fmt.Sprintf("响应耗时 %d 毫秒，超过 %d 毫秒阈值", r.ms, slowMs)
	default:
		if prev == statusDown {
			return "重新通过探测"
		}
		if prev == statusDegraded {
			return "响应时间恢复正常"
		}
	}
	return ""
}
