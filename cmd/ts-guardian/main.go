package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
)

func main() {
	mode := flag.String("mode", "supervisor", "Chế độ chạy: supervisor hoặc worker")
	healthPort := flag.String("health-port", "8080", "Cổng kiểm tra sức khỏe nội bộ")
	flag.Parse()

	log.Printf("Khởi động ts-guardian ở chế độ: %s", *mode)

	if *mode == "worker" {
		log.Println("Worker mode sẵn sàng (sẽ triển khai ở Bước 3)")
		os.Exit(0)
	}

	http.HandleFunc("/healthz", healthHandler)
	addr := fmt.Sprintf(":%s", *healthPort)
	log.Printf("Healthcheck lắng nghe tại %s/healthz", addr)
	if err := http.ListenAndServe(addr, nil); err != nil {
		log.Fatalf("Lỗi server: %v", err)
	}
}

func healthHandler(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}
