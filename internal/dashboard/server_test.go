package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/boystyle2010/ts-guardian/internal/supervisor"
)

type mockProvider struct {
	wokeID      string
	sleptID     string
	restartedID string
}

func (m *mockProvider) NodeID() string          { return "node-1" }
func (m *mockProvider) Instance() string        { return "core" }
func (m *mockProvider) Role() string            { return "active" }
func (m *mockProvider) CloudflareEnabled() bool { return true }
func (m *mockProvider) ListWorkers() []supervisor.WorkerStatus {
	return []supervisor.WorkerStatus{
		{ContainerID: "c1", Name: "vaultwarden", Port: "80", Protocol: "http", CFEnable: true, CFHostname: "vw.example.com"},
	}
}
func (m *mockProvider) WakeContainer(_ context.Context, id string) (string, error) {
	m.wokeID = id
	return "172.18.0.10", nil
}
func (m *mockProvider) SleepContainer(_ context.Context, id string) error {
	m.sleptID = id
	return nil
}
func (m *mockProvider) RestartWorker(id string) bool {
	m.restartedID = id
	return true
}

func TestDashboardEndpoints(t *testing.T) {
	mock := &mockProvider{}
	h := NewHandler(mock)

	// 1. Kiểm tra trang HTML nhúng sẵn
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "TS-Guardian Dashboard") {
		t.Fatalf("trang chủ HTML lỗi: code=%d", rec.Code)
	}

	// 2. Kiểm tra API trạng thái
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/status lỗi: code=%d", rec.Code)
	}
	var status StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("giải mã JSON /api/status thất bại: %v", err)
	}
	if status.Role != "active" || len(status.Workers) != 1 || status.Workers[0].Name != "vaultwarden" {
		t.Fatalf("dữ liệu status không khớp: %+v", status)
	}

	// 3. Kiểm tra các lệnh điều khiển Wake / Sleep / Restart
	for _, tc := range []struct {
		action string
		check  func() string
	}{
		{"wake", func() string { return mock.wokeID }},
		{"sleep", func() string { return mock.sleptID }},
		{"restart", func() string { return mock.restartedID }},
	} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/action?action="+tc.action+"&id=c1", nil))
		if rec.Code != http.StatusOK || tc.check() != "c1" {
			t.Fatalf("action %s thất bại: code=%d", tc.action, rec.Code)
		}
	}
}
