package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/boystyle2010/ts-guardian/internal/cloudflare"
	"github.com/boystyle2010/ts-guardian/internal/dashboard"
	"github.com/boystyle2010/ts-guardian/internal/docker"
	"github.com/boystyle2010/ts-guardian/internal/ha"
	"github.com/boystyle2010/ts-guardian/internal/proxy"
	"github.com/boystyle2010/ts-guardian/internal/store"
	"github.com/boystyle2010/ts-guardian/internal/supervisor"
)

type dashboardAdapter struct {
	instance string
	elector  *ha.Elector
	cfSyncer *cloudflare.Syncer
	mgr      *supervisor.Manager
	watcher  *docker.Watcher
	st       *store.Store
}

func (a *dashboardAdapter) NodeID() string          { return a.elector.NodeID() }
func (a *dashboardAdapter) Instance() string        { return a.instance }
func (a *dashboardAdapter) Role() string            { return a.elector.Role() }
func (a *dashboardAdapter) CloudflareEnabled() bool { return a.cfSyncer.Enabled() }
func (a *dashboardAdapter) ListWorkers() []supervisor.WorkerStatus {
	return a.mgr.ListWorkers()
}
func (a *dashboardAdapter) WakeContainer(ctx context.Context, id string) (string, error) {
	return a.mgr.WakeContainer(ctx, id)
}
func (a *dashboardAdapter) SleepContainer(ctx context.Context, id string) error {
	return a.mgr.SleepContainer(ctx, id)
}
func (a *dashboardAdapter) RestartWorker(id string) bool {
	return a.mgr.RestartWorker(id)
}
func (a *dashboardAdapter) DiscoverContainers(ctx context.Context) ([]docker.DiscoveredContainer, error) {
	return a.watcher.ListAllContainers(ctx)
}
func (a *dashboardAdapter) SaveContainer(ctx context.Context, mc store.ManagedContainer) error {
	if err := a.st.UpsertContainer(mc); err != nil {
		return err
	}
	if !a.elector.IsLeader() {
		return nil
	}
	cfg, ok, err := a.watcher.InspectByNameOrID(ctx, mc.ContainerName)
	if err != nil {
		return err
	}
	if ok {
		a.mgr.UpsertWorker(cfg)
		if a.cfSyncer.Enabled() && cfg.CFEnable {
			go func(c docker.ProxyConfig) {
				if err := a.cfSyncer.SyncUp(context.Background(), c); err != nil {
					log.Printf("[Cloudflare:%s] Lỗi đồng bộ lên: %v", c.Name, err)
				}
			}(cfg)
		}
	}
	return nil
}
func (a *dashboardAdapter) DeleteContainer(ctx context.Context, containerName, containerID string) error {
	if err := a.st.DeleteContainer(containerName); err != nil {
		return err
	}
	if containerID != "" {
		a.mgr.RemoveWorker(containerID)
		if a.cfSyncer.Enabled() {
			go func() {
				_ = a.cfSyncer.SyncDown(context.Background(), containerID, true)
			}()
		}
	}
	return nil
}
func (a *dashboardAdapter) GetSettingsView() dashboard.SettingsView {
	s := a.st.GetSettings()
	return dashboard.SettingsView{
		HasTSAuthKey:      s.TSAuthKey != "",
		CFEnabled:         s.CFEnabled,
		HasCFAPIToken:     s.CFAPIToken != "",
		CFAccountID:       s.CFAccountID,
		CFTunnelID:        s.CFTunnelID,
		CFZoneID:          s.CFZoneID,
		CFDefaultPolicyID: s.CFDefaultPolicyID,
	}
}
func (a *dashboardAdapter) SaveSettings(s store.Settings) error {
	if err := a.st.UpdateSettings(s); err != nil {
		return err
	}
	latest := a.st.GetSettings()
	a.mgr.SetAuthKey(latest.TSAuthKey)
	a.cfSyncer.UpdateConfig(cloudflare.Config{
		Enabled:         latest.CFEnabled,
		APIToken:        latest.CFAPIToken,
		AccountID:       latest.CFAccountID,
		TunnelID:        latest.CFTunnelID,
		ZoneID:          latest.CFZoneID,
		DefaultPolicyID: latest.CFDefaultPolicyID,
	})
	return nil
}

func main() {
	mode := flag.String("mode", "supervisor", "Chế độ chạy: supervisor hoặc worker")
	healthPort := flag.String("health-port", "8080", "Cổng nội bộ cho healthcheck và điều khiển worker")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if *mode == "worker" {
		runWorker(ctx)
		return
	}

	runSupervisor(ctx, *healthPort)
}

func runWorker(ctx context.Context) {
	rawCfg := os.Getenv("TSG_WORKER_CONFIG")
	if rawCfg == "" {
		log.Fatal("[Worker] Thiếu biến môi trường TSG_WORKER_CONFIG")
	}
	var cfg docker.ProxyConfig
	if err := json.Unmarshal([]byte(rawCfg), &cfg); err != nil {
		log.Fatalf("[Worker] Lỗi giải mã cấu hình: %v", err)
	}

	stateDir := os.Getenv("STATE_DIR")
	if stateDir == "" {
		stateDir = "/data/state"
	}
	authKey := os.Getenv("TS_AUTHKEY")
	controlURL := os.Getenv("CONTROL_URL")

	node, err := proxy.StartNode(ctx, cfg, stateDir, authKey, controlURL)
	if err != nil {
		log.Fatalf("[Worker:%s] Khởi chạy thất bại: %v", cfg.Name, err)
	}
	<-ctx.Done()
	node.Stop()
}

func runSupervisor(ctx context.Context, healthPort string) {
	instance := os.Getenv("INSTANCE_ID")
	if instance == "" {
		instance = "default"
	}
	stateDir := os.Getenv("STATE_DIR")
	if stateDir == "" {
		stateDir = "/data/state"
	}
	nodeID := os.Getenv("NODE_ID")
	controlURL := fmt.Sprintf("http://127.0.0.1:%s", healthPort)

	ttl := parseEnvDuration("HA_TTL", 6*time.Second)
	renew := parseEnvDuration("HA_RENEW_INTERVAL", 2*time.Second)

	// Khởi tạo Store bền vững trên Shared Volume (lấy .env làm giá trị mặc định ban đầu)
	envCFToken := strings.TrimSpace(os.Getenv("CF_API_TOKEN"))
	envCFAcc := strings.TrimSpace(os.Getenv("CF_ACCOUNT_ID"))
	envCFTun := strings.TrimSpace(os.Getenv("CF_TUNNEL_ID"))
	envCFZone := strings.TrimSpace(os.Getenv("CF_ZONE_ID"))
	st, err := store.New(stateDir, store.Settings{
		TSAuthKey:         strings.TrimSpace(os.Getenv("TS_AUTHKEY")),
		CFEnabled:         envCFToken != "" && envCFAcc != "" && envCFTun != "" && envCFZone != "",
		CFAPIToken:        envCFToken,
		CFAccountID:       envCFAcc,
		CFTunnelID:        envCFTun,
		CFZoneID:          envCFZone,
		CFDefaultPolicyID: strings.TrimSpace(os.Getenv("CF_DEFAULT_POLICY_ID")),
	})
	if err != nil {
		log.Fatalf("Không thể khởi tạo kho cấu hình %s: %v", stateDir, err)
	}

	watcher, err := docker.NewWatcher(instance)
	if err != nil {
		log.Fatalf("Không thể kết nối Docker Socket: %v", err)
	}
	defer watcher.Close()
	watcher.SetLookup(st.LookupProxyConfig)

	curSet := st.GetSettings()
	mgr := supervisor.NewManager(ctx, watcher, stateDir, curSet.TSAuthKey, controlURL)
	elector := ha.NewElector(stateDir, instance, nodeID, ttl, renew)
	cfSyncer := cloudflare.NewSyncer(cloudflare.Config{
		Enabled:         curSet.CFEnabled,
		APIToken:        curSet.CFAPIToken,
		AccountID:       curSet.CFAccountID,
		TunnelID:        curSet.CFTunnelID,
		ZoneID:          curSet.CFZoneID,
		DefaultPolicyID: curSet.CFDefaultPolicyID,
	})

	// 1. Máy chủ nội bộ (chỉ lắng nghe localhost)
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", healthHandler)
	mux.HandleFunc("/ha/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"node_id":    elector.NodeID(),
			"instance":   instance,
			"role":       elector.Role(),
			"cloudflare": cfSyncer.Enabled(),
		})
	})
	mux.HandleFunc("/internal/wake", mgr.WakeHandler)
	mux.HandleFunc("/internal/sleep", mgr.SleepHandler)

	srv := &http.Server{Addr: "127.0.0.1:" + healthPort, Handler: mux}
	go func() {
		log.Printf("Supervisor nội bộ lắng nghe tại http://127.0.0.1:%s", healthPort)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Lỗi internal server: %v", err)
		}
	}()

	// 2. Máy chủ Web Dashboard
	dashAddr := strings.TrimSpace(os.Getenv("DASHBOARD_ADDR"))
	if dashAddr == "" {
		dashAddr = ":8081"
	}
	var dashSrv *http.Server
	if !strings.EqualFold(dashAddr, "off") {
		adapter := &dashboardAdapter{
			instance: instance,
			elector:  elector,
			cfSyncer: cfSyncer,
			mgr:      mgr,
			watcher:  watcher,
			st:       st,
		}
		dashSrv = &http.Server{Addr: dashAddr, Handler: dashboard.NewHandler(adapter)}
		go func() {
			log.Printf("Web Dashboard lắng nghe tại http://%s", dashAddr)
			if err := dashSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Printf("[Dashboard] Lỗi server: %v", err)
			}
		}()
	}

	log.Printf("ts-guardian khởi động (node=%s, instance=%s). Đang tham gia bầu chọn HA...", elector.NodeID(), instance)

	elector.Run(ctx, func(activeCtx context.Context) {
		// Đọc lại config.json mới nhất từ shared volume khi vừa chiếm quyền ACTIVE (sau failover/reboot)
		if err := st.Reload(); err != nil {
			log.Printf("[Store] Lỗi đọc lại config.json: %v", err)
		} else {
			latest := st.GetSettings()
			mgr.SetAuthKey(latest.TSAuthKey)
			cfSyncer.UpdateConfig(cloudflare.Config{
				Enabled:         latest.CFEnabled,
				APIToken:        latest.CFAPIToken,
				AccountID:       latest.CFAccountID,
				TunnelID:        latest.CFTunnelID,
				ZoneID:          latest.CFZoneID,
				DefaultPolicyID: latest.CFDefaultPolicyID,
			})
		}

		onStart := func(cfg docker.ProxyConfig) {
			mgr.StartWorker(cfg)
			if cfSyncer.Enabled() && cfg.CFEnable {
				go func(c docker.ProxyConfig) {
					if err := cfSyncer.SyncUp(activeCtx, c); err != nil {
						log.Printf("[Cloudflare:%s] Lỗi đồng bộ lên: %v", c.Name, err)
					}
				}(cfg)
			}
		}

		onStop := func(containerID string, isDestroy bool) {
			mgr.HandleStop(containerID, isDestroy)
			if cfSyncer.Enabled() {
				go func(id string, destroy bool) {
					if err := cfSyncer.SyncDown(activeCtx, id, destroy); err != nil {
						log.Printf("[Cloudflare] Lỗi dọn dẹp %s: %v", id, err)
					}
				}(containerID, isDestroy)
			}
		}

		active, err := watcher.ListActive(activeCtx)
		if err != nil {
			log.Printf("[Docker] Lỗi quét container ban đầu: %v", err)
		}
		for _, cfg := range active {
			onStart(cfg)
		}

		log.Printf("[HA:%s] Đang lắng nghe Docker events ở chế độ ACTIVE...", elector.NodeID())
		watcher.WatchEvents(activeCtx, onStart, onStop)

		mgr.StopAll()
	})

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	if dashSrv != nil {
		_ = dashSrv.Shutdown(shutdownCtx)
	}
	log.Println("Đã dừng ts-guardian Supervisor an toàn.")
}

func parseEnvDuration(key string, fallback time.Duration) time.Duration {
	if raw := os.Getenv(key); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
	}
	return fallback
}

func healthHandler(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}
