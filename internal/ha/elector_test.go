package ha

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestElectorActivePassiveFailover(t *testing.T) {
	dir := t.TempDir()

	ctxA, cancelA := context.WithCancel(context.Background())
	nodeA := NewElector(dir, "core", "node-A", 400*time.Millisecond, 80*time.Millisecond)
	doneA := make(chan struct{})
	go func() {
		defer close(doneA)
		nodeA.Run(ctxA, func(activeCtx context.Context) {
			<-activeCtx.Done()
		})
	}()

	// Chờ node A lên Active
	waitUntil(t, 1*time.Second, nodeA.IsLeader, "node A phải lên Active")

	// Khởi động node B trên cùng thư mục state
	ctxB, cancelB := context.WithCancel(context.Background())
	defer cancelB()
	nodeB := NewElector(dir, "core", "node-B", 400*time.Millisecond, 80*time.Millisecond)
	doneB := make(chan struct{})
	go func() {
		defer close(doneB)
		nodeB.Run(ctxB, func(activeCtx context.Context) {
			<-activeCtx.Done()
		})
	}()

	time.Sleep(250 * time.Millisecond)
	if nodeB.IsLeader() {
		t.Fatal("node B không được phép lên Active khi node A vẫn đang chạy")
	}

	// Tắt mềm node A -> node B phải tự động tiếp quản ngay lập tức
	cancelA()
	<-doneA

	waitUntil(t, 1*time.Second, nodeB.IsLeader, "node B phải chiếm quyền Active sau khi node A tắt")

	cancelB()
	<-doneB
}

func TestElectorStaleLeaseTakeover(t *testing.T) {
	dir := t.TempDir()

	// Giả lập file khóa bị bỏ lại của một node đã chết (hết hạn từ 10 giây trước)
	stale := Lease{
		NodeID:    "dead-node",
		Instance:  "core",
		UpdatedAt: time.Now().UTC().Add(-20 * time.Second),
		ExpiresAt: time.Now().UTC().Add(-10 * time.Second),
	}
	data, _ := json.Marshal(stale)
	leasePath := filepath.Join(dir, ".ha-lease-core.json")
	if err := os.WriteFile(leasePath, data, 0600); err != nil {
		t.Fatalf("không thể ghi file khóa giả lập: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	node := NewElector(dir, "core", "node-new", 400*time.Millisecond, 80*time.Millisecond)
	done := make(chan struct{})
	go func() {
		defer close(done)
		node.Run(ctx, func(activeCtx context.Context) {
			<-activeCtx.Done()
		})
	}()

	waitUntil(t, 1*time.Second, node.IsLeader, "node mới phải tự chiếm quyền từ khóa đã hết hạn")
	cancel()
	<-done
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal(msg)
}
