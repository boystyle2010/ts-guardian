package supervisor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type mockController struct {
	startedID string
	stoppedID string
}

func (m *mockController) StartContainer(_ context.Context, id string) (string, error) {
	m.startedID = id
	return "172.18.0.99", nil
}

func (m *mockController) StopContainer(_ context.Context, id string) error {
	m.stoppedID = id
	return nil
}

func TestBackoffDuration(t *testing.T) {
	cases := []struct {
		attempt int
		want    time.Duration
	}{
		{0, 1 * time.Second},
		{1, 2 * time.Second},
		{2, 4 * time.Second},
		{4, 16 * time.Second},
		{5, 30 * time.Second},
		{10, 30 * time.Second},
	}
	for _, tc := range cases {
		if got := backoffDuration(tc.attempt); got != tc.want {
			t.Fatalf("attempt=%d: kỳ vọng %v, nhận %v", tc.attempt, tc.want, got)
		}
	}
}

func TestWakeAndSleepHandlers(t *testing.T) {
	mock := &mockController{}
	mgr := NewManager(context.Background(), mock, "/tmp", "", "http://127.0.0.1:8080")

	// Test Wake
	reqWake := httptest.NewRequest(http.MethodPost, "/internal/wake?id=abc123", nil)
	recWake := httptest.NewRecorder()
	mgr.WakeHandler(recWake, reqWake)
	if recWake.Code != http.StatusOK || !strings.Contains(recWake.Body.String(), "172.18.0.99") {
		t.Fatalf("WakeHandler thất bại: code=%d body=%s", recWake.Code, recWake.Body.String())
	}
	if mock.startedID != "abc123" {
		t.Fatalf("kỳ vọng startedID=abc123, nhận %s", mock.startedID)
	}

	// Test Sleep
	reqSleep := httptest.NewRequest(http.MethodPost, "/internal/sleep?id=abc123", nil)
	recSleep := httptest.NewRecorder()
	mgr.SleepHandler(recSleep, reqSleep)
	if recSleep.Code != http.StatusOK || mock.stoppedID != "abc123" {
		t.Fatalf("SleepHandler thất bại: code=%d stoppedID=%s", recSleep.Code, mock.stoppedID)
	}
}
