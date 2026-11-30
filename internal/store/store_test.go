package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreEncryptionAndPersistenceAfterReboot(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TSG_MASTER_KEY_FILE", filepath.Join(dir, "no-secret"))
	t.Setenv("TSG_MASTER_KEY", "my-super-secret-master-passphrase")

	st, err := New(dir, Settings{TSAuthKey: "env-key"})
	if err != nil {
		t.Fatalf("khởi tạo store thất bại: %v", err)
	}

	if err := st.UpdateSettings(Settings{
		TSAuthKey:   "dummy-ts-key-auth-ui-123",
		CFEnabled:   true,
		CFAPIToken:  "cf-secret-token-xyz",
		CFAccountID: "acc-1",
	}); err != nil {
		t.Fatalf("lưu settings thất bại: %v", err)
	}

	if err := st.UpsertContainer(ManagedContainer{
		ContainerName: "my-nginx",
		Name:          "nginx",
		Port:          "80",
		CFEnable:      true,
		CFHostname:    "web.example.com",
	}); err != nil {
		t.Fatalf("lưu container thất bại: %v", err)
	}

	// 1. Xác minh file config.json trên đĩa KHÔNG chứa token dạng plaintext
	rawBytes, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("không đọc được config.json: %v", err)
	}
	raw := string(rawBytes)
	if strings.Contains(raw, "dummy-ts-key-auth-ui-123") || strings.Contains(raw, "cf-secret-token-xyz") {
		t.Fatalf("LỖI BẢO MẬT: phát hiện token plaintext trong config.json!")
	}
	if !strings.Contains(raw, encPrefix) {
		t.Fatalf("config.json không chứa tiền tố mã hóa %s", encPrefix)
	}

	// 2. Giả lập khởi động lại với đúng TSG_MASTER_KEY -> giải mã thành công
	reloaded, err := New(dir, Settings{TSAuthKey: "env-key"})
	if err != nil {
		t.Fatalf("reload store thất bại: %v", err)
	}
	gotSet := reloaded.GetSettings()
	if gotSet.TSAuthKey != "dummy-ts-key-auth-ui-123" || !gotSet.CFEnabled || gotSet.CFAPIToken != "cf-secret-token-xyz" {
		t.Fatalf("settings sau reboot không khớp: %+v", gotSet)
	}
	cfg, ok := reloaded.LookupProxyConfig("my-nginx")
	if !ok || cfg.Name != "nginx" || cfg.Port != "80" || cfg.CFHostname != "web.example.com" {
		t.Fatalf("container sau reboot không khớp: ok=%v cfg=%+v", ok, cfg)
	}

	// 3. Thử mở lại với sai TSG_MASTER_KEY -> phải báo lỗi
	t.Setenv("TSG_MASTER_KEY", "wrong-master-key")
	if _, err := New(dir, Settings{}); err == nil {
		t.Fatalf("kỳ vọng lỗi giải mã khi sai TSG_MASTER_KEY nhưng lại thành công")
	}
}

func TestDockerSecretPriorityOverEnv(t *testing.T) {
	dir := t.TempDir()
	secretPath := filepath.Join(dir, "tsg_master_key")
	if err := os.WriteFile(secretPath, []byte("docker-secret-key-999\n"), 0600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TSG_MASTER_KEY_FILE", secretPath)
	t.Setenv("TSG_MASTER_KEY", "env-key-should-be-ignored")

	key, err := loadMasterKey(dir)
	if err != nil {
		t.Fatalf("loadMasterKey thất bại: %v", err)
	}
	if key != "docker-secret-key-999" {
		t.Fatalf("không ưu tiên Docker Secret: got %q", key)
	}
}
