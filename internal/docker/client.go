package docker

import (
	"context"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/events"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/client"
)

// DiscoveredContainer đại diện cho 1 container phát hiện được trên Docker Host
type DiscoveredContainer struct {
	ContainerID    string   `json:"container_id"`
	ContainerName  string   `json:"container_name"`
	Image          string   `json:"image"`
	State          string   `json:"state"`
	Running        bool     `json:"running"`
	TargetIP       string   `json:"target_ip"`
	DetectedPorts  []string `json:"detected_ports"`
	ManagedByLabel bool     `json:"managed_by_label"`
	ManagedByUI    bool     `json:"managed_by_ui"`
}

// ConfigLookup tra cứu cấu hình container đã được thêm qua Web Dashboard
type ConfigLookup func(containerName string) (ProxyConfig, bool)

type Watcher struct {
	cli      *client.Client
	instance string
	selfHost string

	lookupMu sync.RWMutex
	lookup   ConfigLookup
}

func NewWatcher(instance string) (*Watcher, error) {
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, err
	}
	if instance == "" {
		instance = "default"
	}
	selfHost, _ := os.Hostname()
	return &Watcher{
		cli:      cli,
		instance: instance,
		selfHost: selfHost,
	}, nil
}

func (w *Watcher) SetLookup(fn ConfigLookup) {
	w.lookupMu.Lock()
	w.lookup = fn
	w.lookupMu.Unlock()
}

func (w *Watcher) getLookup() ConfigLookup {
	w.lookupMu.RLock()
	defer w.lookupMu.RUnlock()
	return w.lookup
}

func (w *Watcher) Close() error {
	return w.cli.Close()
}

// ListActive quét toàn bộ container hợp lệ (cả gắn label lẫn thêm từ Dashboard)
func (w *Watcher) ListActive(ctx context.Context) ([]ProxyConfig, error) {
	containers, err := w.cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, err
	}

	var result []ProxyConfig
	for _, c := range containers {
		if w.isSelf(c.ID) {
			continue
		}
		cfg, ok, err := w.inspectContainer(ctx, c.ID)
		if err != nil {
			log.Printf("[Docker] Bỏ qua container %s: %v", c.ID[:12], err)
			continue
		}
		if ok {
			result = append(result, cfg)
		}
	}
	return result, nil
}

// ListAllContainers trả về danh sách toàn bộ container trên host cho mục Auto-Discovery
func (w *Watcher) ListAllContainers(ctx context.Context) ([]DiscoveredContainer, error) {
	containers, err := w.cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, err
	}

	lookup := w.getLookup()
	var list []DiscoveredContainer

	for _, c := range containers {
		if w.isSelf(c.ID) {
			continue
		}
		info, err := w.cli.ContainerInspect(ctx, c.ID)
		if err != nil {
			continue
		}

		cleanName := strings.TrimPrefix(info.Name, "/")
		var targetIP string
		if info.NetworkSettings != nil {
			for _, net := range info.NetworkSettings.Networks {
				if net.IPAddress != "" {
					targetIP = net.IPAddress
					break
				}
			}
		}

		// Tự động dò các cổng mà image/container đang mở
		portSet := make(map[string]struct{})
		if info.Config != nil {
			for p := range info.Config.ExposedPorts {
				portSet[p.Port()] = struct{}{}
			}
		}
		if info.NetworkSettings != nil {
			for p := range info.NetworkSettings.Ports {
				portSet[p.Port()] = struct{}{}
			}
		}
		ports := make([]string, 0, len(portSet))
		for p := range portSet {
			ports = append(ports, p)
		}
		sort.Strings(ports)

		byLabel := info.Config != nil && strings.EqualFold(info.Config.Labels["tsguardian.enable"], "true")
		byUI := false
		if lookup != nil {
			_, byUI = lookup(cleanName)
		}

		stateStr := "stopped"
		running := false
		if info.State != nil {
			stateStr = info.State.Status
			running = info.State.Running
		}

		imageName := c.Image
		if info.Config != nil && info.Config.Image != "" {
			imageName = info.Config.Image
		}

		list = append(list, DiscoveredContainer{
			ContainerID:    info.ID,
			ContainerName:  cleanName,
			Image:          imageName,
			State:          stateStr,
			Running:        running,
			TargetIP:       targetIP,
			DetectedPorts:  ports,
			ManagedByLabel: byLabel,
			ManagedByUI:    byUI,
		})
	}

	sort.Slice(list, func(i, j int) bool {
		return list[i].ContainerName < list[j].ContainerName
	})
	return list, nil
}

// InspectByNameOrID tìm và dựng ProxyConfig cho 1 container ngay khi người dùng bấm Thêm trên UI
func (w *Watcher) InspectByNameOrID(ctx context.Context, nameOrID string) (ProxyConfig, bool, error) {
	return w.inspectContainer(ctx, nameOrID)
}

func (w *Watcher) WatchEvents(ctx context.Context, onStart func(ProxyConfig), onStop func(containerID string, isDestroy bool)) {
	f := filters.NewArgs(
		filters.Arg("type", "container"),
		filters.Arg("event", "start"),
		filters.Arg("event", "die"),
		filters.Arg("event", "stop"),
		filters.Arg("event", "destroy"),
	)
	msgCh, errCh := w.cli.Events(ctx, events.ListOptions{Filters: f})

	for {
		select {
		case <-ctx.Done():
			return
		case err := <-errCh:
			if err != nil {
				log.Printf("[Docker] Lỗi luồng events: %v", err)
			}
			return
		case msg := <-msgCh:
			if w.isSelf(msg.Actor.ID) {
				continue
			}
			switch msg.Action {
			case "start":
				cfg, ok, err := w.inspectContainer(ctx, msg.Actor.ID)
				if err != nil {
					log.Printf("[Docker] Lỗi đọc container %s: %v", msg.Actor.ID[:12], err)
					continue
				}
				if ok {
					onStart(cfg)
				}
			case "die", "stop":
				onStop(msg.Actor.ID, false)
			case "destroy":
				onStop(msg.Actor.ID, true)
			}
		}
	}
}

func (w *Watcher) StartContainer(ctx context.Context, id string) (string, error) {
	if err := w.cli.ContainerStart(ctx, id, container.StartOptions{}); err != nil {
		return "", fmt.Errorf("khởi động container thất bại: %w", err)
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		info, err := w.cli.ContainerInspect(ctx, id)
		if err == nil && info.NetworkSettings != nil {
			for _, net := range info.NetworkSettings.Networks {
				if net.IPAddress != "" {
					return net.IPAddress, nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return "", fmt.Errorf("hết thời gian chờ IP nội bộ của container %s", id[:12])
}

func (w *Watcher) StopContainer(ctx context.Context, id string) error {
	return w.cli.ContainerStop(ctx, id, container.StopOptions{})
}

func (w *Watcher) isSelf(containerID string) bool {
	return w.selfHost != "" && strings.HasPrefix(containerID, w.selfHost)
}

func (w *Watcher) inspectContainer(ctx context.Context, idOrName string) (ProxyConfig, bool, error) {
	info, err := w.cli.ContainerInspect(ctx, idOrName)
	if err != nil {
		return ProxyConfig{}, false, err
	}

	cleanName := strings.TrimPrefix(info.Name, "/")
	var targetIP string
	if info.NetworkSettings != nil {
		for _, net := range info.NetworkSettings.Networks {
			if net.IPAddress != "" {
				targetIP = net.IPAddress
				break
			}
		}
	}

	// Ưu tiên 1: Container thêm/chỉnh sửa trực tiếp từ Web Dashboard
	var cfg ProxyConfig
	fromUI := false
	if lookup := w.getLookup(); lookup != nil {
		if saved, ok := lookup(cleanName); ok {
			cfg = saved
			cfg.ContainerID = info.ID
			cfg.ContainerName = cleanName
			cfg.TargetIP = targetIP
			cfg.Instance = w.instance
			fromUI = true
		}
	}

	// Ưu tiên 2: Container cấu hình bằng Docker Labels
	if !fromUI {
		var parseErr error
		cfg, parseErr = ParseLabels(info.ID, info.Name, targetIP, info.Config.Labels)
		if parseErr != nil || !cfg.Enable {
			return ProxyConfig{}, false, parseErr
		}
		if cfg.Instance != w.instance {
			return ProxyConfig{}, false, nil
		}
	}

	isRunning := info.State != nil && info.State.Running
	if !isRunning {
		if cfg.SleepTimeout <= 0 {
			return ProxyConfig{}, false, nil
		}
		cfg.TargetIP = ""
		return cfg, true, nil
	}

	if cfg.TargetIP == "" {
		return ProxyConfig{}, false, fmt.Errorf("không tìm thấy IP nội bộ")
	}
	return cfg, true, nil
}
