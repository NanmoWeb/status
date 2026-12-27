// Command nanmo-status 是 nymf.top 的服务状态页：
// 定时探测配置中的各服务，记录 90 天逐日可用率与状态事件，
// 在 status.nymf.top 上展示状态页，并提供 /api/status 数据接口。
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

const maxEvents = 60

// Config 来自 config.json；未填的项在 normalize 中补默认值。
type Config struct {
	Listen          string   `json:"listen"`
	DataDir         string   `json:"data_dir"`
	WebDir          string   `json:"web_dir"`
	Title           string   `json:"title"`
	IntervalSeconds int      `json:"interval_seconds"`
	TimeoutSeconds  int      `json:"timeout_seconds"`
	RetentionDays   int      `json:"retention_days"`
	SlowMs          int      `json:"slow_ms"`
	Targets         []Target `json:"targets"`
}

// Target 是一个被探测的服务。Expect 为期望的 HTTP 状态码，0 表示 200。
type Target struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Desc   string `json:"desc"`
	URL    string `json:"url"`
	Expect int    `json:"expect"`
}

func loadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg := &Config{}
	if err := json.Unmarshal(b, cfg); err != nil {
		return nil, fmt.Errorf("解析 %s 失败: %w", path, err)
	}
	if cfg.Listen == "" {
		cfg.Listen = "127.0.0.1:8092"
	}
	if cfg.Title == "" {
		cfg.Title = "南苑银杏 服务状态"
	}
	if cfg.IntervalSeconds <= 0 {
		cfg.IntervalSeconds = 60
	}
	if cfg.TimeoutSeconds <= 0 {
		cfg.TimeoutSeconds = 8
	}
	if cfg.RetentionDays <= 0 {
		cfg.RetentionDays = 90
	}
	if cfg.SlowMs <= 0 {
		cfg.SlowMs = 1500
	}
	// 相对路径按配置文件所在目录解析，避免 systemd 工作目录不同导致读不到 web/ 与 data/
	base := filepath.Dir(path)
	if cfg.DataDir == "" {
		cfg.DataDir = "data"
	}
	if cfg.WebDir == "" {
		cfg.WebDir = "web"
	}
	if !filepath.IsAbs(cfg.DataDir) {
		cfg.DataDir = filepath.Join(base, cfg.DataDir)
	}
	if !filepath.IsAbs(cfg.WebDir) {
		cfg.WebDir = filepath.Join(base, cfg.WebDir)
	}
	seen := map[string]bool{}
	for i, t := range cfg.Targets {
		if t.ID == "" || t.URL == "" || t.Name == "" {
			return nil, fmt.Errorf("targets[%d] 缺少 id/name/url", i)
		}
		if seen[t.ID] {
			return nil, fmt.Errorf("target id 重复: %s", t.ID)
		}
		seen[t.ID] = true
		if !strings.HasPrefix(t.URL, "http://") && !strings.HasPrefix(t.URL, "https://") {
			return nil, fmt.Errorf("target %s 的 url 须以 http:// 或 https:// 开头", t.ID)
		}
	}
	if len(cfg.Targets) == 0 {
		return nil, errors.New("targets 不能为空")
	}
	return cfg, nil
}

/* ---------- 版本指纹（与 Ginkgo 的台账式页脚一致） ---------- */

type version struct {
	Frontend     string
	Backend      string
	FrontendFull string
	BackendFull  string
	FrontendTime string
	BackendTime  string
}

const buildTimeLayout = "2006-01-02 15:04:05"

func computeVersion(webDir string) version {
	short := func(sum [32]byte) string { return hex.EncodeToString(sum[:])[:8] }
	full := func(sum [32]byte) string { return hex.EncodeToString(sum[:]) }
	v := version{Frontend: "unknown", Backend: "unknown", FrontendFull: "unknown", BackendFull: "unknown"}
	if exe, err := os.Executable(); err == nil {
		if b, err := os.ReadFile(exe); err == nil {
			sum := sha256.Sum256(b)
			v.Backend, v.BackendFull = short(sum), full(sum)
		}
		if info, err := os.Stat(exe); err == nil {
			v.BackendTime = info.ModTime().Format(buildTimeLayout)
		}
	}
	h := sha256.New()
	var files []string
	var newest time.Time
	_ = filepath.WalkDir(webDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if rel, err := filepath.Rel(webDir, path); err == nil {
			files = append(files, rel)
		}
		if info, err := d.Info(); err == nil && info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		return nil
	})
	sort.Strings(files)
	for _, rel := range files {
		b, err := os.ReadFile(filepath.Join(webDir, rel))
		if err != nil {
			continue
		}
		h.Write([]byte(rel))
		h.Write([]byte{0})
		h.Write(b)
		h.Write([]byte{0})
	}
	sum := h.Sum(nil)
	v.Frontend, v.FrontendFull = hex.EncodeToString(sum)[:8], hex.EncodeToString(sum)
	if !newest.IsZero() {
		v.FrontendTime = newest.Format(buildTimeLayout)
	}
	return v
}

/* ---------- 接口视图 ---------- */

type statusResponse struct {
	Title     string         `json:"title"`
	Interval  int            `json:"interval_seconds"`
	Retention int            `json:"retention_days"`
	SlowMs    int            `json:"slow_ms"`
	Today     string         `json:"today"`
	UpdatedAt time.Time      `json:"updated_at"`
	Now       time.Time      `json:"now"`
	Overall   string         `json:"overall"`
	Counts    map[string]int `json:"counts"`
	Targets   []targetView   `json:"targets"`
	Events    []Event        `json:"events"`
}

type targetView struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Desc       string    `json:"desc"`
	URL        string    `json:"url"`
	Status     string    `json:"status"`
	Since      time.Time `json:"since"`
	CheckedAt  time.Time `json:"checked_at"`
	HTTPStatus int       `json:"http_status"`
	LatencyMs  int       `json:"latency_ms"`
	Error      string    `json:"error,omitempty"`
	Uptime30d  *float64  `json:"uptime_30d"`
	AvgMs30d   *int      `json:"avg_ms_30d"`
	Days       []DayStat `json:"days"`
}

func (s *Store) snapshot(loc *time.Location) statusResponse {
	s.mu.RLock()
	defer s.mu.RUnlock()

	now := time.Now()
	local := now.In(loc)
	today := local.Format("2006-01-02")
	cutoff30 := local.AddDate(0, 0, -29).Format("2006-01-02")

	resp := statusResponse{
		Title:     s.cfg.Title,
		Interval:  s.cfg.IntervalSeconds,
		Retention: s.cfg.RetentionDays,
		SlowMs:    s.cfg.SlowMs,
		Today:     today,
		UpdatedAt: s.state.UpdatedAt,
		Now:       now,
		Counts:    map[string]int{},
		Targets:   make([]targetView, 0, len(s.cfg.Targets)),
		Events:    append([]Event{}, s.state.Events...),
	}

	for _, t := range s.cfg.Targets {
		ts := s.state.Targets[t.ID]
		if ts == nil {
			ts = &TargetState{ID: t.ID, Status: statusUnknown}
		}
		view := targetView{
			ID:         t.ID,
			Name:       t.Name,
			Desc:       t.Desc,
			URL:        t.URL,
			Status:     ts.Status,
			Since:      ts.Since,
			CheckedAt:  ts.CheckedAt,
			HTTPStatus: ts.HTTPStatus,
			LatencyMs:  ts.LatencyMs,
			Error:      ts.Error,
		}
		if view.Status == "" {
			view.Status = statusUnknown
		}

		var up30, total30 int
		var msSum30 int64
		days := make([]DayStat, 0, len(ts.Days))
		for _, d := range ts.Days {
			days = append(days, d)
			if d.Date >= cutoff30 {
				up30 += d.Up
				total30 += d.Total
				msSum30 += d.MsSum
			}
		}
		sort.Slice(days, func(i, j int) bool { return days[i].Date < days[j].Date })
		view.Days = days
		if total30 > 0 {
			p := math.Round(float64(up30)/float64(total30)*10000) / 100
			view.Uptime30d = &p
			avg := int(msSum30 / int64(total30))
			view.AvgMs30d = &avg
		}
		resp.Targets = append(resp.Targets, view)
		resp.Counts[view.Status]++
	}

	switch {
	case resp.Counts[statusDown] > 0:
		resp.Overall = statusDown
	case resp.Counts[statusDegraded] > 0:
		resp.Overall = statusDegraded
	case resp.Counts[statusUp] > 0:
		resp.Overall = statusUp
	default:
		resp.Overall = statusUnknown
	}
	return resp
}

/* ---------- HTTP ---------- */

const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; " +
	"img-src 'self' data:; font-src 'self'; connect-src 'self'; object-src 'none'; " +
	"base-uri 'self'; form-action 'self'; frame-ancestors 'self'"

// securityHeaders 补齐安全响应头。基础头（HSTS / XCTO / XFO / Referrer / Permissions）
// 生产由 Nginx 统一发送，这里只在本地直连时补齐，避免重复；CSP 由本服务自己声明。
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", contentSecurityPolicy)
		if r.Header.Get("X-Forwarded-Proto") == "" && r.TLS == nil {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("X-Frame-Options", "SAMEORIGIN")
			w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		}
		if r.TLS != nil {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func newMux(cfg *Config, store *Store, loc *time.Location, v version) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "方法不允许", http.StatusMethodNotAllowed)
			return
		}
		writeJSON(w, store.snapshot(loc))
	})

	mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{
			"frontend":            v.Frontend,
			"backend":             v.Backend,
			"frontend_commit":     v.FrontendFull,
			"backend_commit":      v.BackendFull,
			"frontend_build_time": v.FrontendTime,
			"backend_build_time":  v.BackendTime,
		})
	})

	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true, "time": time.Now().Format(time.RFC3339)})
	})

	assets := http.StripPrefix("/assets/", http.FileServer(http.Dir(filepath.Join(cfg.WebDir, "assets"))))
	mux.Handle("/assets/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=300")
		assets.ServeHTTP(w, r)
	}))

	indexPath := filepath.Join(cfg.WebDir, "index.html")
	foot := `<footer class="version-foot"><span class="foot-seal">南苑银杏</span>` +
		`<span class="foot-stamp" title="页面资源完整指纹 ` + v.FrontendFull + " · 构建于 " + v.FrontendTime +
		`">页面 ` + v.Frontend + `</span>` +
		`<span class="foot-stamp" title="服务端完整指纹 ` + v.BackendFull + " · 构建于 " + v.BackendTime +
		`">服务 ` + v.Backend + `</span>` +
		`<span class="foot-time" title="服务端构建于 ` + v.BackendTime + `">` + v.BackendTime + `</span></footer>`

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			b, err := os.ReadFile(indexPath)
			if err != nil {
				http.Error(w, "页面文件缺失", http.StatusInternalServerError)
				return
			}
			html := string(b)
			if i := strings.LastIndex(html, "</body>"); i >= 0 {
				html = html[:i] + foot + html[i:]
			} else {
				html += foot
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = io.WriteString(w, html)
		case "/favicon.ico":
			http.Redirect(w, r, "/assets/leaf.svg", http.StatusFound)
		default:
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, "页面不存在\n")
		}
	})

	return securityHeaders(mux)
}

func main() {
	configPath := flag.String("config", "config.json", "配置文件路径")
	flag.Parse()

	cfg, err := loadConfig(*configPath)
	if err != nil {
		log.Fatalf("[status] 读取配置失败: %v", err)
	}
	// 中国不使用夏令时，固定 UTC+8，避免容器缺 tzdata 时 LoadLocation 失败
	loc := time.FixedZone("CST", 8*3600)

	store, err := newStore(cfg, filepath.Join(cfg.DataDir, "state.json"))
	if err != nil {
		log.Fatalf("[status] 初始化状态失败: %v", err)
	}
	prober := newProber(cfg, store, loc)
	v := computeVersion(cfg.WebDir)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go prober.Run(ctx)

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           newMux(cfg, store, loc, v),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       20 * time.Second,
		WriteTimeout:      20 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		log.Printf("[status] 监听 %s，探测 %d 个目标，间隔 %d 秒，保留 %d 天",
			cfg.Listen, len(cfg.Targets), cfg.IntervalSeconds, cfg.RetentionDays)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("[status] HTTP 服务异常退出: %v", err)
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("[status] 关闭 HTTP 服务超时: %v", err)
	}
	log.Println("[status] 已停止")
}
