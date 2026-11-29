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

	"github.com/boystyle2010/ts-guardian/internal/docker"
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
	stateDir := os.Getenv("STATE_DIR")
	if stateDir == "" {
		stateDir = "/data/state"
	}
	authKey := os.Getenv("TS_AUTHKEY")
	controlURL := fmt.Sprintf("http://127.0.0.1:%s", healthPort)

	watcher, err := docker.NewWatcher(instance)
	if err != nil {
		log.Fatalf("Không thể kết nối Docker Socket: %v", err)
	}
	defer watcher.Close()

	mgr := supervisor.NewManager(ctx, watcher, stateDir, authKey, controlURL)

	// Mở máy chủ nội bộ (Healthcheck + API Wake/Sleep cho Worker)
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", healthHandler)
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

	// Quét các container hiện có (bao gồm cả container đang ngủ đông)
	active, err := watcher.ListActive(ctx)
	if err != nil {
		log.Printf("[Docker] Lỗi quét container ban đầu: %v", err)
	}
	for _, cfg := range active {
		mgr.StartWorker(cfg)
	}

	log.Printf("ts-guardian Supervisor sẵn sàng (instance=%q). Đang lắng nghe Docker events...", instance)
	watcher.WatchEvents(ctx, mgr.StartWorker, mgr.HandleStop)

	mgr.StopAll()
	_ = srv.Close()
	log.Println("Đã dừng ts-guardian Supervisor an toàn.")
}

func healthHandler(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}
