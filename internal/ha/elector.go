package ha

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// Lease lưu thông tin node đang giữ quyền Active trên thư mục state chung
type Lease struct {
	NodeID    string    `json:"node_id"`
	Instance  string    `json:"instance"`
	UpdatedAt time.Time `json:"updated_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type Elector struct {
	stateDir      string
	instance      string
	nodeID        string
	leasePath     string
	mutexPath     string
	ttl           time.Duration
	renewInterval time.Duration
	isLeader      atomic.Bool
}

func NewElector(stateDir, instance, nodeID string, ttl, renewInterval time.Duration) *Elector {
	if instance == "" {
		instance = "default"
	}
	if nodeID == "" {
		host, _ := os.Hostname()
		nodeID = fmt.Sprintf("%s-%d", host, os.Getpid())
	}
	if ttl <= 0 {
		ttl = 6 * time.Second
	}
	if renewInterval <= 0 || renewInterval >= ttl {
		renewInterval = ttl / 3
	}

	return &Elector{
		stateDir:      stateDir,
		instance:      instance,
		nodeID:        nodeID,
		leasePath:     filepath.Join(stateDir, fmt.Sprintf(".ha-lease-%s.json", instance)),
		mutexPath:     filepath.Join(stateDir, fmt.Sprintf(".ha-mutex-%s.lock", instance)),
		ttl:           ttl,
		renewInterval: renewInterval,
	}
}

func (e *Elector) NodeID() string {
	return e.nodeID
}

func (e *Elector) IsLeader() bool {
	return e.isLeader.Load()
}

func (e *Elector) Role() string {
	if e.isLeader.Load() {
		return "active"
	}
	return "passive"
}

// Run vòng lặp quản lý vòng đời Active - Passive cho đến khi ctx bị hủy
func (e *Elector) Run(ctx context.Context, onActive func(activeCtx context.Context)) {
	for {
		if ctx.Err() != nil {
			return
		}

		acquired, err := e.tryAcquire()
		if err != nil {
			log.Printf("[HA:%s] Lỗi kiểm tra khóa: %v", e.nodeID, err)
		}

		if !acquired {
			select {
			case <-ctx.Done():
				return
			case <-time.After(e.renewInterval):
				continue
			}
		}

		e.isLeader.Store(true)
		log.Printf("[HA:%s] Đã chiếm quyền ACTIVE (instance=%s)", e.nodeID, e.instance)

		activeCtx, activeCancel := context.WithCancel(ctx)
		doneCh := make(chan struct{})
		go func() {
			defer close(doneCh)
			onActive(activeCtx)
		}()

		e.heartbeatLoop(activeCtx, activeCancel, doneCh)

		// Bắt buộc chờ toàn bộ Worker dừng hẳn trước khi nhả khóa state chung
		activeCancel()
		<-doneCh
		e.isLeader.Store(false)
		e.Release()
		log.Printf("[HA:%s] Đã nhả quyền ACTIVE an toàn", e.nodeID)

		if ctx.Err() != nil {
			return
		}
	}
}

func (e *Elector) heartbeatLoop(ctx context.Context, cancel context.CancelFunc, doneCh <-chan struct{}) {
	ticker := time.NewTicker(e.renewInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-doneCh:
			return
		case <-ticker.C:
			ok, err := e.renew()
			if err != nil || !ok {
				log.Printf("[HA:%s] Mất quyền ACTIVE (err=%v). Chuyển về PASSIVE...", e.nodeID, err)
				cancel()
				return
			}
		}
	}
}

func (e *Elector) tryAcquire() (bool, error) {
	if err := os.MkdirAll(e.stateDir, 0700); err != nil {
		return false, err
	}
	return e.withFileLock(func() (bool, error) {
		lease, err := e.readLease()
		if err == nil && lease.NodeID != e.nodeID && time.Now().Before(lease.ExpiresAt) {
			return false, nil
		}
		if err := e.writeLeaseAtomic(); err != nil {
			return false, err
		}
		return true, nil
	})
}

func (e *Elector) renew() (bool, error) {
	return e.withFileLock(func() (bool, error) {
		lease, err := e.readLease()
		if err != nil || lease.NodeID != e.nodeID {
			return false, nil
		}
		if err := e.writeLeaseAtomic(); err != nil {
			return false, err
		}
		return true, nil
	})
}

// Release xóa file khóa ngay lập tức khi Graceful Shutdown để Passive lên thay luôn
func (e *Elector) Release() {
	_, _ = e.withFileLock(func() (bool, error) {
		lease, err := e.readLease()
		if err == nil && lease.NodeID == e.nodeID {
			_ = os.Remove(e.leasePath)
		}
		return true, nil
	})
}

func (e *Elector) withFileLock(fn func() (bool, error)) (bool, error) {
	f, err := os.OpenFile(e.mutexPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		if os.IsExist(err) {
			// Dọn lock rác nếu tiến trình giữ mutex bị kill đột ngột
			if info, statErr := os.Stat(e.mutexPath); statErr == nil && time.Since(info.ModTime()) > 5*time.Second {
				_ = os.Remove(e.mutexPath)
			}
			return false, nil
		}
		return false, err
	}
	_ = f.Close()
	defer os.Remove(e.mutexPath)

	return fn()
}

func (e *Elector) readLease() (Lease, error) {
	data, err := os.ReadFile(e.leasePath)
	if err != nil {
		return Lease{}, err
	}
	var lease Lease
	if err := json.Unmarshal(data, &lease); err != nil {
		return Lease{}, err
	}
	return lease, nil
}

func (e *Elector) writeLeaseAtomic() error {
	now := time.Now().UTC()
	lease := Lease{
		NodeID:    e.nodeID,
		Instance:  e.instance,
		UpdatedAt: now,
		ExpiresAt: now.Add(e.ttl),
	}
	data, err := json.Marshal(lease)
	if err != nil {
		return err
	}

	tmp, err := os.CreateTemp(e.stateDir, ".ha-lease-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, e.leasePath)
}
