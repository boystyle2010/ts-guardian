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
	"syscall"
	"time"

	"github.com/boystyle2010/ts-guardian/internal/docker"
	"github.com/boystyle2010/ts-guardian/internal/ha"
	"github.com/boystyle2010/ts-guardian/internal/proxy"
	"github.com/boystyle2010/ts-guardian/internal/supervisor"
)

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
	authKey := os.Getenv("TS_AUTHKEY")
	nodeID := os.Getenv("NODE_ID")
	controlURL := fmt.Sprintf("http://127.0.0.1:%s", healthPort)

	ttl := parseEnvDuration("HA_TTL", 6*time.Second)
	renew := parseEnvDuration("HA_RENEW_INTERVAL", 2*time.Second)

	watcher, err := docker.NewWatcher(instance)
	if err != nil {
		log.Fatalf("Không thể kết nối Docker Socket: %v", err)
	}
	defer watcher.Close()

	mgr := supervisor.NewManager(ctx, watcher, stateDir, authKey, controlURL)
	elector := ha.NewElector(stateDir, instance, nodeID, ttl, renew)

	// Máy chủ nội bộ (luôn chạy trên cả Active lẫn Passive để Docker HEALTHCHECK luôn xanh)
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", healthHandler)
	mux.HandleFunc("/ha/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"node_id":  elector.NodeID(),
			"instance": instance,
			"role":     elector.Role(),
		})
	})
	mux.HandleFunc("/internal/wake", mgr.WakeHandler)
	mux.HandleFunc("/internal/sleep", mgr.SleepHandler)

	srv := &http.Server{
		Addr:    "127.0.0.1:" + healthPort,
		Handler: mux,
	}
	go func() {
		log.Printf("Supervisor nội bộ lắng nghe tại http://127.0.0.1:%s", healthPort)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Lỗi internal server: %v", err)
		}
	}()

	log.Printf("ts-guardian khởi động (node=%s, instance=%s). Đang tham gia bầu chọn HA...", elector.NodeID(), instance)

	// Chạy vòng lặp bầu chọn Active - Passive
	elector.Run(ctx, func(activeCtx context.Context) {
		active, err := watcher.ListActive(activeCtx)
		if err != nil {
			log.Printf("[Docker] Lỗi quét container ban đầu: %v", err)
		}
		for _, cfg := range active {
			mgr.StartWorker(cfg)
		}

		log.Printf("[HA:%s] Đang lắng nghe Docker events ở chế độ ACTIVE...", elector.NodeID())
		watcher.WatchEvents(activeCtx, mgr.StartWorker, mgr.HandleStop)

		// Dừng toàn bộ Worker và đợi thoát hoàn toàn trước khi trả quyền về cho Elector nhả khóa
		mgr.StopAll()
	})

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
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
