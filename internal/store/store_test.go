package store

import "testing"

func TestStorePersistenceAfterReboot(t *testing.T) {
	dir := t.TempDir()

	st, err := New(dir, Settings{TSAuthKey: "env-key"})
	if err != nil {
		t.Fatalf("khởi tạo store thất bại: %v", err)
	}

	if err := st.UpdateSettings(Settings{
		TSAuthKey:   "ui-key-123",
		CFEnabled:   true,
		CFAPIToken:  "cf-token",
		CFAccountID: "acc-1",
	}); err != nil {
		t.Fatalf("Lưu settings thất bại: %v", err)
	}

	if err := st.UpsertContainer(ManagedContainer{
		ContainerName: "my-nginx",
		Name:          "nginx",
		Port:          "80",
		CFEnable:      true,
		CFHostname:    "web.example.com",
	}); err != nil {
		t.Fatalf("Lưu container thất bại: %v", err)
	}

	// Giả lập khởi động lại: mở một instance Store mới từ cùng thư mục
	reloaded, err := New(dir, Settings{TSAuthKey: "env-key"})
	if err != nil {
		t.Fatalf("Reload store thất bại: %v", err)
	}

	gotSet := reloaded.GetSettings()
	if gotSet.TSAuthKey != "ui-key-123" || !gotSet.CFEnabled || gotSet.CFAPIToken != "cf-token" {
		t.Fatalf("Setting sau reboot không khớp: %+v", gotSet)
	}

	cfg, ok := reloaded.LookupProxyConfig("my-nginx")
	if !ok || cfg.Name != "nginx" || cfg.Port != "80" || cfg.CFHostname != "web.example.com" {
		t.Fatalf("Container sau reboot không khớp: ok=%v cfg=%+v", ok, cfg)
	}
}
