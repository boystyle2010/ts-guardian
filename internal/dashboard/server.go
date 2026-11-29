package dashboard

import (
	"context"
	_ "embed"
	"encoding/json"
	"net/http"

	"github.com/boystyle2010/ts-guardian/internal/docker"
	"github.com/boystyle2010/ts-guardian/internal/store"
	"github.com/boystyle2010/ts-guardian/internal/supervisor"
)

//go:embed index.html
var indexHTML []byte

// SettingsView trả về cài đặt cho UI (ẩn giá trị token thật, chỉ báo đã cấu hình hay chưa)
type SettingsView struct {
	HasTSAuthKey      bool   `json:"has_ts_authkey"`
	CFEnabled         bool   `json:"cf_enabled"`
	HasCFAPIToken     bool   `json:"has_cf_api_token"`
	CFAccountID       string `json:"cf_account_id"`
	CFTunnelID        string `json:"cf_tunnel_id"`
	CFZoneID          string `json:"cf_zone_id"`
	CFDefaultPolicyID string `json:"cf_default_policy_id"`
}

// Provider cung cấp dữ liệu trạng thái, Auto-Discovery, Cài đặt và điều khiển cho Dashboard
type Provider interface {
	NodeID() string
	Instance() string
	Role() string
	CloudflareEnabled() bool
	ListWorkers() []supervisor.WorkerStatus
	WakeContainer(ctx context.Context, id string) (string, error)
	SleepContainer(ctx context.Context, id string) error
	RestartWorker(id string) bool

	DiscoverContainers(ctx context.Context) ([]docker.DiscoveredContainer, error)
	SaveContainer(ctx context.Context, mc store.ManagedContainer) error
	DeleteContainer(ctx context.Context, containerName, containerID string) error
	GetSettingsView() SettingsView
	SaveSettings(s store.Settings) error
}

type StatusResponse struct {
	NodeID     string                    `json:"node_id"`
	Instance   string                    `json:"instance"`
	Role       string                    `json:"role"`
	Cloudflare bool                      `json:"cloudflare"`
	Workers    []supervisor.WorkerStatus `json:"workers"`
}

func NewHandler(p Provider) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(indexHTML)
	})

	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		resp := StatusResponse{
			NodeID:     p.NodeID(),
			Instance:   p.Instance(),
			Role:       p.Role(),
			Cloudflare: p.CloudflareEnabled(),
			Workers:    p.ListWorkers(),
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})

	mux.HandleFunc("/api/action", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		action := r.URL.Query().Get("action")
		id := r.URL.Query().Get("id")
		if id == "" {
			http.Error(w, "missing id", http.StatusBadRequest)
			return
		}

		switch action {
		case "wake":
			ip, err := p.WakeContainer(r.Context(), id)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "awake", "ip": ip})

		case "sleep":
			if err := p.SleepContainer(r.Context(), id); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "sleeping"})

		case "restart":
			if !p.RestartWorker(id) {
				http.Error(w, "worker not found", http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "restarted"})

		default:
			http.Error(w, "invalid action", http.StatusBadRequest)
		}
	})

	// Tự động phát hiện toàn bộ container trên Docker Host
	mux.HandleFunc("/api/discover", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		list, err := p.DiscoverContainers(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(list)
	})

	// Thêm / sửa / gỡ container trực tiếp từ Dashboard
	mux.HandleFunc("/api/containers", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			var mc store.ManagedContainer
			if err := json.NewDecoder(r.Body).Decode(&mc); err != nil {
				http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
				return
			}
			if mc.ContainerName == "" || mc.Port == "" {
				http.Error(w, "thiếu container_name hoặc port", http.StatusBadRequest)
				return
			}
			if err := p.SaveContainer(r.Context(), mc); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "saved"})

		case http.MethodDelete:
			name := r.URL.Query().Get("name")
			id := r.URL.Query().Get("id")
			if name == "" {
				http.Error(w, "missing name", http.StatusBadRequest)
				return
			}
			if err := p.DeleteContainer(r.Context(), name, id); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "deleted"})

		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})

	// Xem và lưu Cài đặt (Token Tailscale, Cloudflare) không cần sửa .env
	mux.HandleFunc("/api/settings", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(p.GetSettingsView())

		case http.MethodPost:
			var s store.Settings
			if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
				http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
				return
			}
			if err := p.SaveSettings(s); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "saved"})

		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})

	return mux
}
