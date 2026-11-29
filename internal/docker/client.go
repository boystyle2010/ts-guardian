package docker

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/events"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/client"
)

type Watcher struct {
	cli      *client.Client
	instance string
}

func NewWatcher(instance string) (*Watcher, error) {
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, err
	}
	if instance == "" {
		instance = "default"
	}
	return &Watcher{cli: cli, instance: instance}, nil
}

func (w *Watcher) Close() error {
	return w.cli.Close()
}

// ListActive quét container đang chạy và cả container đang ngủ đông (có sleep.timeout)
func (w *Watcher) ListActive(ctx context.Context) ([]ProxyConfig, error) {
	f := filters.NewArgs(filters.Arg("label", "tsguardian.enable=true"))
	containers, err := w.cli.ContainerList(ctx, container.ListOptions{All: true, Filters: f})
	if err != nil {
		return nil, err
	}

	var result []ProxyConfig
	for _, c := range containers {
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

// WatchEvents lắng nghe bật, tắt và xóa container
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

// StartContainer đánh thức container đang ngủ và chờ lấy IP mới
func (w *Watcher) StartContainer(ctx context.Context, id string) (string, error) {
	if err := w.cli.ContainerStart(ctx, id, container.StartOptions{}); err != nil {
		return "", fmt.Errorf("khởi động container thất bại: %w", err)
	}

	// Chờ tối đa 10 giây để Docker cấp IP nội bộ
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

// StopContainer đưa container vào trạng thái ngủ đông
func (w *Watcher) StopContainer(ctx context.Context, id string) error {
	return w.cli.ContainerStop(ctx, id, container.StopOptions{})
}

func (w *Watcher) inspectContainer(ctx context.Context, id string) (ProxyConfig, bool, error) {
	info, err := w.cli.ContainerInspect(ctx, id)
	if err != nil {
		return ProxyConfig{}, false, err
	}

	var targetIP string
	if info.NetworkSettings != nil {
		for _, net := range info.NetworkSettings.Networks {
			if net.IPAddress != "" {
				targetIP = net.IPAddress
				break
			}
		}
	}

	cfg, err := ParseLabels(info.ID, info.Name, targetIP, info.Config.Labels)
	if err != nil || !cfg.Enable {
		return ProxyConfig{}, false, err
	}
	if cfg.Instance != w.instance {
		return ProxyConfig{}, false, nil
	}

	isRunning := info.State != nil && info.State.Running
	if !isRunning {
		// Chỉ giữ node cho container đã tắt nếu nó bật chế độ Auto-sleep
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
