package dashboard

import (
	"context"
	_ "embed"
	"encoding/json"
	"net/http"

	"github.com/boystyle2010/ts-guardian/internal/supervisor"
)

//go:embed index.html
var indexHTML []byte

// Provider cung cấp dữ liệu trạng thái và hành động điều khiển cho Dashboard
type Provider interface {
	NodeID() string
	Instance() string
	Role() string
	CloudflareEnabled() bool
	ListWorkers() []supervisor.WorkerStatus
	WakeContainer(ctx context.Context, id string) (string, error)
	SleepContainer(ctx context.Context, id string) error
	RestartWorker(id string) bool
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

	return mux
}
