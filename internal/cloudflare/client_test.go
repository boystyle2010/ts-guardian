package cloudflare

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/boystyle2010/ts-guardian/internal/docker"
)

func TestSyncUpAndSyncDown(t *testing.T) {
	ingress := []ingressRule{
		{Hostname: "existing.example.com", Service: "http://10.0.0.2:80"},
		{Service: "http_status:404"},
	}
	var dnsRecords []dnsRecord
	var accessApps []accessApp

	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")

		switch {
		case strings.HasSuffix(r.URL.Path, "/cfd_tunnel/tun-1/configurations") && r.Method == http.MethodGet:
			var payload tunnelConfigPayload
			payload.Config.Ingress = ingress
			_ = json.NewEncoder(w).Encode(cfResponse[tunnelConfigPayload]{Success: true, Result: payload})

		case strings.HasSuffix(r.URL.Path, "/cfd_tunnel/tun-1/configurations") && r.Method == http.MethodPut:
			var payload tunnelConfigPayload
			_ = json.NewDecoder(r.Body).Decode(&payload)
			ingress = payload.Config.Ingress
			_ = json.NewEncoder(w).Encode(cfResponse[tunnelConfigPayload]{Success: true, Result: payload})

		case strings.HasSuffix(r.URL.Path, "/dns_records") && r.Method == http.MethodGet:
			name := r.URL.Query().Get("name")
			var matched []dnsRecord
			for _, rec := range dnsRecords {
				if rec.Name == name {
					matched = append(matched, rec)
				}
			}
			_ = json.NewEncoder(w).Encode(cfResponse[[]dnsRecord]{Success: true, Result: matched})

		case strings.HasSuffix(r.URL.Path, "/dns_records") && r.Method == http.MethodPost:
			var rec dnsRecord
			_ = json.NewDecoder(r.Body).Decode(&rec)
			rec.ID = "dns-1"
			dnsRecords = append(dnsRecords, rec)
			_ = json.NewEncoder(w).Encode(cfResponse[dnsRecord]{Success: true, Result: rec})

		case strings.Contains(r.URL.Path, "/dns_records/") && r.Method == http.MethodDelete:
			dnsRecords = nil
			_ = json.NewEncoder(w).Encode(cfResponse[map[string]string]{Success: true})

		case strings.HasSuffix(r.URL.Path, "/access/apps") && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(cfResponse[[]accessApp]{Success: true, Result: accessApps})

		case strings.HasSuffix(r.URL.Path, "/access/apps") && r.Method == http.MethodPost:
			var app accessApp
			_ = json.NewDecoder(r.Body).Decode(&app)
			app.ID = "app-1"
			accessApps = append(accessApps, app)
			_ = json.NewEncoder(w).Encode(cfResponse[accessApp]{Success: true, Result: app})

		case strings.Contains(r.URL.Path, "/access/apps/") && r.Method == http.MethodDelete:
			accessApps = nil
			_ = json.NewEncoder(w).Encode(cfResponse[map[string]string]{Success: true})

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockServer.Close()

	syncer := NewSyncer(Config{
		APIToken:        "test-token",
		AccountID:       "acc-1",
		TunnelID:        "tun-1",
		ZoneID:          "zone-1",
		DefaultPolicyID: "pol-default",
		BaseURL:         mockServer.URL,
	})

	cfg := docker.ProxyConfig{
		ContainerID: "cid-1",
		Name:        "vaultwarden",
		TargetIP:    "172.18.0.5",
		Port:        "80",
		Scheme:      "http",
		CFEnable:    true,
		CFHostname:  "vw.example.com",
		CFAccess:    true,
		CFPolicy:    "default",
	}

	// 1. Kiểm tra đồng bộ lên (SyncUp)
	if err := syncer.SyncUp(context.Background(), cfg); err != nil {
		t.Fatalf("SyncUp thất bại: %v", err)
	}
	if len(ingress) != 3 || ingress[1].Hostname != "vw.example.com" || ingress[2].Service != "http_status:404" {
		t.Fatalf("Thứ tự Tunnel Ingress không đúng: %+v", ingress)
	}
	if len(dnsRecords) != 1 || dnsRecords[0].Content != "tun-1.cfargotunnel.com" || !dnsRecords[0].Proxied {
		t.Fatalf("DNS CNAME tạo sai: %+v", dnsRecords)
	}
	if len(accessApps) != 1 || accessApps[0].Domain != "vw.example.com" || len(accessApps[0].Policies) != 1 {
		t.Fatalf("Access App tạo sai: %+v", accessApps)
	}

	// 2. Kiểm tra gỡ bỏ (SyncDown)
	if err := syncer.SyncDown(context.Background(), "cid-1", true); err != nil {
		t.Fatalf("SyncDown thất bại: %v", err)
	}
	if len(ingress) != 2 || ingress[0].Hostname != "existing.example.com" {
		t.Fatalf("Tunnel Ingress sau khi gỡ không đúng: %+v", ingress)
	}
	if len(dnsRecords) != 0 || len(accessApps) != 0 {
		t.Fatalf("DNS hoặc Access App chưa được xóa: dns=%d, access=%d", len(dnsRecords), len(accessApps))
	}
}
