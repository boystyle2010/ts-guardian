package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/your-username/ts-guardian/internal/docker"
	"github.com/your-username/ts-guardian/internal/proxy"
)

func main() {
	mode := flag.String("mode", "supervisor", "Chế độ chạy: supervisor hoặc worker")
	healthPort := flag.String("health-port", "8080", "Cổng kiểm tra sức khỏe nội bộ")
	flag.Parse()

	if *mode == "worker" {
		log.Println("Worker mode sẽ được kích hoạt ở Bước 3")
		os.Exit(0)
	}

	instance := os.Getenv("INSTANCE_ID")
	stateDir := os.Getenv("STATE_DIR")
	if stateDir == "" {
		stateDir = "/data/state"
	}
	authKey := os.Getenv("TS_AUTHKEY")

	// Khởi chạy Healthcheck
	go func() {
		http.HandleFunc("/healthz", healthHandler)
		addr := fmt.Sprintf(":%s", *healthPort)
		log.Printf("Healthcheck lắng nghe tại %s/healthz", addr)
		if err := http.ListenAndServe(addr, nil); err != nil {
			log.Fatalf("Lỗi healthcheck server: %v", err)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	watcher, err := docker.NewWatcher(instance)
	if err != nil {
		log.Fatalf("Không thể kết nối Docker Socket: %v", err)
	}
	defer watcher.Close()

	var mu sync.Mutex
	nodes := make(map[string]*proxy.Node)

	startContainer := func(cfg docker.ProxyConfig) {
		mu.Lock()
		defer mu.Unlock()
		if _, exists := nodes[cfg.ContainerID]; exists {
			return
		}
		node, err := proxy.StartNode(ctx, cfg, stateDir, authKey)
		if err != nil {
			log.Printf("[Lỗi] Không thể khởi chạy proxy cho %s: %v", cfg.Name, err)
			return
		}
		nodes[cfg.ContainerID] = node
	}

	stopContainer := func(id string) {
		mu.Lock()
		defer mu.Unlock()
		if node, exists := nodes[id]; exists {
			node.Stop()
			delete(nodes, id)
		}
	}

	// Quét các container đang chạy lúc khởi động
	active, err := watcher.ListActive(ctx)
	if err != nil {
		log.Printf("[Docker] Lỗi quét container ban đầu: %v", err)
	}
	for _, cfg := range active {
		startContainer(cfg)
	}

	log.Printf("ts-guardian đã sẵn sàng (instance=%q). Đang lắng nghe Docker events...", instance)
	watcher.WatchEvents(ctx, startContainer, stopContainer)

	// Dọn dẹp khi tắt container
	mu.Lock()
	for _, node := range nodes {
		node.Stop()
	}
	mu.Unlock()
	log.Println("Đã dừng ts-guardian an toàn.")
}

func healthHandler(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}
