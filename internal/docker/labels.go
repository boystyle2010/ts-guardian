package docker

import (
	"fmt"
	"strings"
	"time"
)

// ProxyConfig chứa toàn bộ cấu hình đọc từ Docker Labels của 1 container
type ProxyConfig struct {
	ContainerID   string
	ContainerName string
	TargetIP      string

	Enable       bool
	Name         string        // Tên miền .ts.net
	Port         string        // Cổng nội bộ của container
	Instance     string        // Cụm Sharding (mặc định "default")
	Scheme       string        // http hoặc https (nội bộ)
	Protocol     string        // http hoặc tcp
	WhoIsAuth    bool          // Bật SSO qua Tailscale WhoIs
	SleepTimeout time.Duration // Thời gian tự ngủ đông (Bước 3)

	// Cấu hình Cloudflare (Bước 5)
	CFEnable   bool
	CFHostname string
	CFAccess   bool
	CFPolicy   string
}

// ParseLabels chuyển đổi map labels của Docker thành ProxyConfig
func ParseLabels(containerID, containerName, targetIP string, labels map[string]string) (ProxyConfig, error) {
	cfg := ProxyConfig{
		ContainerID:   containerID,
		ContainerName: strings.TrimPrefix(containerName, "/"),
		TargetIP:      targetIP,
		Enable:        strings.EqualFold(labels["tsguardian.enable"], "true"),
		Name:          strings.TrimSpace(labels["tsguardian.name"]),
		Port:          strings.TrimSpace(labels["tsguardian.port"]),
		Instance:      strings.TrimSpace(labels["tsguardian.instance"]),
		Scheme:        strings.ToLower(strings.TrimSpace(labels["tsguardian.scheme"])),
		Protocol:      strings.ToLower(strings.TrimSpace(labels["tsguardian.protocol"])),
		WhoIsAuth:     strings.EqualFold(labels["tsguardian.auth.whois"], "true"),
		CFEnable:      strings.EqualFold(labels["tsguardian.cf.enable"], "true"),
		CFHostname:    strings.TrimSpace(labels["tsguardian.cf.hostname"]),
		CFAccess:      strings.EqualFold(labels["tsguardian.cf.access"], "true"),
		CFPolicy:      strings.TrimSpace(labels["tsguardian.cf.policy"]),
	}

	if !cfg.Enable {
		return cfg, nil
	}

	if cfg.Name == "" {
		cfg.Name = cfg.ContainerName
	}
	if cfg.Port == "" {
		return cfg, fmt.Errorf("container %s thiếu label tsguardian.port", cfg.ContainerName)
	}
	if cfg.Instance == "" {
		cfg.Instance = "default"
	}
	if cfg.Scheme == "" {
		cfg.Scheme = "http"
	}
	if cfg.Protocol == "" {
		cfg.Protocol = "http"
	}
	if rawTimeout := strings.TrimSpace(labels["tsguardian.sleep.timeout"]); rawTimeout != "" {
		d, err := time.ParseDuration(rawTimeout)
		if err != nil {
			return cfg, fmt.Errorf("tsguardian.sleep.timeout không hợp lệ (%s): %w", rawTimeout, err)
		}
		cfg.SleepTimeout = d
	}

	return cfg, nil
}
