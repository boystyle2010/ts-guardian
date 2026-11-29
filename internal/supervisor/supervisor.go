package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"sync"
	"time"

	"github.com/boystyle2010/ts-guardian/internal/docker"
)

// ContainerController cho phép Supervisor bật/tắt container đích
type ContainerController interface {
	StartContainer(ctx context.Context, id string) (string, error)
	StopContainer(ctx context.Context, id string) error
}

// WorkerStatus lưu thông tin hiển thị lên Web Dashboard
type WorkerStatus struct {
	ContainerID   string    `json:"container_id"`
	ContainerName string    `json:"container_name"`
	Name          string    `json:"name"`
	TargetIP      string    `json:"target_ip"`
	Port          string    `json:"port"`
	Protocol      string    `json:"protocol"`
	WhoIsAuth     bool      `json:"whois_auth"`
	SleepTimeout  string    `json:"sleep_timeout"`
	CFEnable      bool      `json:"cf_enable"`
	CFHostname    string    `json:"cf_hostname"`
	CFAccess      bool      `json:"cf_access"`
	Sleeping      bool      `json:"sleeping"`
	Restarts      int       `json:"restarts"`
	StartedAt     time.Time `json:"started_at"`
}

type workerEntry struct {
	cfg       docker.ProxyConfig
	cancel    context.CancelFunc
	sleeping  bool
	restarts  int
	startedAt time.Time
}

type Manager struct {
	mu         sync.Mutex
	wg         sync.WaitGroup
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

	if existing, exists := m.workers[cfg.ContainerID]; exists {
		// Cập nhật lại trạng thái khi container đang ngủ vừa thức dậy
		existing.cfg = cfg
		existing.sleeping = cfg.TargetIP == ""
		return
	}

	wCtx, cancel := context.WithCancel(m.parentCtx)
	entry := &workerEntry{
		cfg:       cfg,
		cancel:    cancel,
		sleeping:  cfg.TargetIP == "",
		startedAt: time.Now().UTC(),
	}
	m.workers[cfg.ContainerID] = entry

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.superviseLoop(wCtx, entry, cfg)
	}()
}

// RestartWorker khởi động lại tiến trình Worker của 1 container từ Dashboard
func (m *Manager) RestartWorker(containerID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	old, exists := m.workers[containerID]
	if !exists {
		return false
	}

	old.cancel()
	cfg := old.cfg

	wCtx, cancel := context.WithCancel(m.parentCtx)
	entry := &workerEntry{
		cfg:       cfg,
		cancel:    cancel,
		sleeping:  old.sleeping,
		restarts:  old.restarts + 1,
		startedAt: time.Now().UTC(),
	}
	m.workers[containerID] = entry

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.superviseLoop(wCtx, entry, cfg)
	}()
	log.Printf("[Supervisor] Đã khởi động lại Worker của %s theo yêu cầu", cfg.Name)
	return true
}

// ListWorkers trả về danh sách trạng thái toàn bộ Worker đang được quản lý
func (m *Manager) ListWorkers() []WorkerStatus {
	m.mu.Lock()
	defer m.mu.Unlock()

	list := make([]WorkerStatus, 0, len(m.workers))
	for _, entry := range m.workers {
		sleepStr := ""
		if entry.cfg.SleepTimeout > 0 {
			sleepStr = entry.cfg.SleepTimeout.String()
		}
		list = append(list, WorkerStatus{
			ContainerID:   entry.cfg.ContainerID,
			ContainerName: entry.cfg.ContainerName,
			Name:          entry.cfg.Name,
			TargetIP:      entry.cfg.TargetIP,
			Port:          entry.cfg.Port,
			Protocol:      entry.cfg.Protocol,
			WhoIsAuth:     entry.cfg.WhoIsAuth,
			SleepTimeout:  sleepStr,
			CFEnable:      entry.cfg.CFEnable,
			CFHostname:    entry.cfg.CFHostname,
			CFAccess:      entry.cfg.CFAccess,
			Sleeping:      entry.sleeping,
			Restarts:      entry.restarts,
			StartedAt:     entry.startedAt,
		})
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].Name < list[j].Name
	})
	return list
}

// WakeContainer đánh thức container đích và cập nhật trạng thái
func (m *Manager) WakeContainer(ctx context.Context, id string) (string, error) {
	ip, err := m.ctrl.StartContainer(ctx, id)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	if entry, exists := m.workers[id]; exists {
		entry.cfg.TargetIP = ip
		entry.sleeping = false
	}
	m.mu.Unlock()
	return ip, nil
}

// SleepContainer đưa container đích vào trạng thái ngủ đông
func (m *Manager) SleepContainer(ctx context.Context, id string) error {
	if err := m.ctrl.StopContainer(ctx, id); err != nil {
		return err
	}
	m.mu.Lock()
	if entry, exists := m.workers[id]; exists {
		entry.sleeping = true
	}
	m.mu.Unlock()
	return nil
}

// HandleStop xử lý khi container dừng hoặc bị xóa
func (m *Manager) HandleStop(containerID string, isDestroy bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	entry, exists := m.workers[containerID]
	if !exists {
		return
	}

	if !isDestroy && entry.cfg.SleepTimeout > 0 {
		entry.sleeping = true
		log.Printf("[Supervisor] Container %s đã dừng (chế độ ngủ đông). Giữ Worker trực tuyến.", entry.cfg.Name)
		return
	}

	entry.cancel()
	delete(m.workers, containerID)
	log.Printf("[Supervisor] Đã dừng Worker của %s", entry.cfg.Name)
}

// StopAll dừng toàn bộ Worker và đợi tất cả tiến trình con thoát hẳn
func (m *Manager) StopAll() {
	m.mu.Lock()
	for id, entry := range m.workers {
		entry.cancel()
		delete(m.workers, id)
	}
	m.mu.Unlock()

	m.wg.Wait()
}

func (m *Manager) superviseLoop(ctx context.Context, entry *workerEntry, cfg docker.ProxyConfig) {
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
		m.mu.Lock()
		currentAuthKey := m.authKey
		m.mu.Unlock()
		cmd := exec.CommandContext(ctx, exePath, "--mode=worker")
		cmd.Env = append(os.Environ(),
			"TSG_WORKER_CONFIG="+string(cfgBytes),
			"STATE_DIR="+m.stateDir,
			"TS_AUTHKEY="+current.AuthKey,
			"CONTROL_URL="+m.controlURL,
		)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr

		log.Printf("[Supervisor] Khởi chạy Worker cô lập cho %s", cfg.Name)
		err := cmd.Run()

		if ctx.Err() != nil {
			return
		}

		if time.Since(startTime) > time.Minute {
			attempt = 0
		}
		wait := backoffDuration(attempt)
		attempt++

		m.mu.Lock()
		if current, ok := m.workers[cfg.ContainerID]; ok && current == entry {
			entry.restarts++
		}
		m.mu.Unlock()

		log.Printf("[Supervisor:%s] Worker thoát bất ngờ (%v). Tự khởi động lại sau %v...", cfg.Name, err, wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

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

	ip, err := m.WakeContainer(r.Context(), id)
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

	if err := m.SleepContainer(r.Context(), id); err != nil {
		log.Printf("[Supervisor] Lỗi đưa container %s vào ngủ đông: %v", id, err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, "sleeping")
}

// SetAuthKey cập nhật TS_AUTHKEY mới từ trang Cài đặt Dashboard
func (m *Manager) SetAuthKey(key string) {
	m.mu.Lock()
	m.authKey = key
	m.mu.Unlock()
}

// UpsertWorker khởi chạy mới hoặc khởi động lại Worker với cấu hình vừa sửa trên Dashboard
func (m *Manager) UpsertWorker(cfg docker.ProxyConfig) {
	m.mu.Lock()
	if old, exists := m.workers[cfg.ContainerID]; exists {
		old.cancel()
		delete(m.workers, cfg.ContainerID)
	}
	m.mu.Unlock()
	m.StartWorker(cfg)
}

// RemoveWorker dừng hẳn Worker khi người dùng gỡ container khỏi TS-Guardian trên Dashboard
func (m *Manager) RemoveWorker(containerID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if entry, exists := m.workers[containerID]; exists {
		entry.cancel()
		delete(m.workers, containerID)
		log.Printf("[Supervisor] Đã gỡ Worker của %s theo yêu cầu từ Dashboard", entry.cfg.Name)
	}
}
