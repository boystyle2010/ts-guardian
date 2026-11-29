package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/boystyle2010/ts-guardian/internal/docker"
)

// ContainerController cho phép Supervisor bật/tắt container đích
type ContainerController interface {
	StartContainer(ctx context.Context, id string) (string, error)
	StopContainer(ctx context.Context, id string) error
}

type workerEntry struct {
	cfg    docker.ProxyConfig
	cancel context.CancelFunc
}

type Manager struct {
	mu         sync.Mutex
	workers    map[string]*workerEntry
	parentCtx  context.Context
	ctrl       ContainerController
	stateDir   string
	authKey    string
	controlURL string
}

func NewManager(parentCtx context.Context, ctrl ContainerController, stateDir, authKey, controlURL string) *Manager {
	return &Manager{
		workers:    make(map[string]*workerEntry),
		parentCtx:  parentCtx,
		ctrl:       ctrl,
		stateDir:   stateDir,
		authKey:    authKey,
		controlURL: controlURL,
	}
}

// StartWorker khởi chạy 1 tiến trình con độc lập cho 1 container
func (m *Manager) StartWorker(cfg docker.ProxyConfig) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, exists := m.workers[cfg.ContainerID]; exists {
		return
	}

	wCtx, cancel := context.WithCancel(m.parentCtx)
	m.workers[cfg.ContainerID] = &workerEntry{
		cfg:    cfg,
		cancel: cancel,
	}

	go m.superviseLoop(wCtx, cfg)
}

// HandleStop xử lý khi container dừng hoặc bị xóa
func (m *Manager) HandleStop(containerID string, isDestroy bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	entry, exists := m.workers[containerID]
	if !exists {
		return
	}

	// Nếu container bật Auto-sleep và chỉ bị stop (không bị xóa), giữ Worker sống để đón request đánh thức
	if !isDestroy && entry.cfg.SleepTimeout > 0 {
		log.Printf("[Supervisor] Container %s đã dừng (chế độ ngủ đông). Giữ Worker trực tuyến.", entry.cfg.Name)
		return
	}

	entry.cancel()
	delete(m.workers, containerID)
	log.Printf("[Supervisor] Đã dừng Worker của %s", entry.cfg.Name)
}

// StopAll dừng toàn bộ Worker khi Supervisor tắt
func (m *Manager) StopAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, entry := range m.workers {
		entry.cancel()
		delete(m.workers, id)
	}
}

func (m *Manager) superviseLoop(ctx context.Context, cfg docker.ProxyConfig) {
	exePath, err := os.Executable()
	if err != nil {
		log.Printf("[Supervisor:%s] Không tìm thấy đường dẫn binary: %v", cfg.Name, err)
		return
	}

	cfgBytes, err := json.Marshal(cfg)
	if err != nil {
		log.Printf("[Supervisor:%s] Lỗi mã hóa cấu hình: %v", cfg.Name, err)
		return
	}

	attempt := 0
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		startTime := time.Now()
		cmd := exec.CommandContext(ctx, exePath, "--mode=worker")
		cmd.Env = append(os.Environ(),
			"TSG_WORKER_CONFIG="+string(cfgBytes),
			"STATE_DIR="+m.stateDir,
			"TS_AUTHKEY="+m.authKey,
			"CONTROL_URL="+m.controlURL,
		)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr

		log.Printf("[Supervisor] Khởi chạy Worker cô lập cho %s", cfg.Name)
		err := cmd.Run()

		if ctx.Err() != nil {
			return
		}

		// Nếu Worker chạy ổn định trên 1 phút rồi mới lỗi, reset bộ đếm backoff
		if time.Since(startTime) > time.Minute {
			attempt = 0
		}
		wait := backoffDuration(attempt)
		attempt++

		log.Printf("[Supervisor:%s] Worker thoát bất ngờ (%v). Tự khởi động lại sau %v...", cfg.Name, err, wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// backoffDuration tính thời gian chờ tăng dần: 1s, 2s, 4s, 8s, 16s, tối đa 30s
func backoffDuration(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	if attempt > 5 {
		attempt = 5
	}
	d := time.Second << attempt
	if d > 30*time.Second {
		return 30 * time.Second
	}
	return d
}

// WakeHandler xử lý yêu cầu đánh thức container từ Worker
func (m *Manager) WakeHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "missing id", http.StatusBadRequest)
		return
	}

	ip, err := m.ctrl.StartContainer(r.Context(), id)
	if err != nil {
		log.Printf("[Supervisor] Lỗi đánh thức container %s: %v", id, err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"ip": ip})
}

// SleepHandler xử lý yêu cầu cho container ngủ đông từ Worker
func (m *Manager) SleepHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "missing id", http.StatusBadRequest)
		return
	}

	if err := m.ctrl.StopContainer(r.Context(), id); err != nil {
		log.Printf("[Supervisor] Lỗi đưa container %s vào ngủ đông: %v", id, err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, "sleeping")
}
