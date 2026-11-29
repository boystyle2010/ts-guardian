package docker

import (
	"testing"
	"time"
)

func TestParseLabels(t *testing.T) {
	labels := map[string]string{
		"tsguardian.enable":        "true",
		"tsguardian.name":          "vaultwarden",
		"tsguardian.port":          "80",
		"tsguardian.instance":      "core",
		"tsguardian.auth.whois":    "true",
		"tsguardian.sleep.timeout": "15m",
	}

	cfg, err := ParseLabels("abc123", "/vw", "172.18.0.5", labels)
	if err != nil {
		t.Fatalf("không kỳ vọng lỗi, nhận được: %v", err)
	}
	if !cfg.Enable || cfg.Name != "vaultwarden" || cfg.Port != "80" {
		t.Fatalf("parse sai thông tin cơ bản: %+v", cfg)
	}
	if cfg.Instance != "core" || !cfg.WhoIsAuth || cfg.SleepTimeout != 15*time.Minute {
		t.Fatalf("parse sai thông tin nâng cao: %+v", cfg)
	}
}
