package docker

import (
	"context"
	"fmt"
	"log"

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

// ListActive quét toàn bộ container đang chạy khớp với instance hiện tại
func (w *Watcher) ListActive(ctx context.Context) ([]ProxyConfig, error) {
	f := filters.NewArgs(filters.Arg("label", "tsguardian.enable=true"))
	containers, err := w.cli.ContainerList(ctx, container.ListOptions{Filters: f})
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

// WatchEvents lắng nghe container mới bật (onStart) hoặc tắt (onStop)
func (w *Watcher) WatchEvents(ctx context.Context, onStart func(ProxyConfig), onStop func(containerID string)) {
	f := filters.NewArgs(
		filters.Arg("type", "container"),
		filters.Arg("event", "start"),
		filters.Arg("event", "die"),
		filters.Arg("event", "stop"),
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
				onStop(msg.Actor.ID)
			}
		}
	}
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
	if targetIP == "" {
		return ProxyConfig{}, false, fmt.Errorf("không tìm thấy IP nội bộ")
	}

	cfg, err := ParseLabels(info.ID, info.Name, targetIP, info.Config.Labels)
	if err != nil || !cfg.Enable {
		return ProxyConfig{}, false, err
	}
	if cfg.Instance != w.instance {
		return ProxyConfig{}, false, nil
	}
	return cfg, true, nil
}
