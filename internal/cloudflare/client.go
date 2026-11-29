package cloudflare

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/boystyle2010/ts-guardian/internal/docker"
)

const defaultBaseURL = "https://api.cloudflare.com/client/v4"

type Config struct {
	Enabled         bool
	APIToken        string
	AccountID       string
	TunnelID        string
	ZoneID          string
	DefaultPolicyID string
	BaseURL         string
}

type Syncer struct {
	mu         sync.Mutex
	cfgMu      sync.RWMutex
	cfg        Config
	httpClient *http.Client
	managed    map[string]docker.ProxyConfig
}

type cfResponse[T any] struct {
	Success bool `json:"success"`
	Errors  []struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
	Result T `json:"result"`
}

type ingressRule struct {
	Hostname string `json:"hostname,omitempty"`
	Service  string `json:"service"`
}

type tunnelConfigPayload struct {
	Config struct {
		Ingress []ingressRule `json:"ingress"`
	} `json:"config"`
}

type dnsRecord struct {
	ID      string `json:"id,omitempty"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	Proxied bool   `json:"proxied"`
	TTL     int    `json:"ttl"`
}

type accessApp struct {
	ID              string              `json:"id,omitempty"`
	Name            string              `json:"name"`
	Domain          string              `json:"domain"`
	Type            string              `json:"type"`
	SessionDuration string              `json:"session_duration,omitempty"`
	Policies        []map[string]string `json:"policies,omitempty"`
}

func NewSyncer(cfg Config) *Syncer {
	if cfg.BaseURL == "" {
		cfg.BaseURL = defaultBaseURL
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	// Tương thích ngược với unit test cũ nếu gọi NewSyncer mà có APIToken
	if !cfg.Enabled && cfg.APIToken != "" && cfg.AccountID != "" && cfg.TunnelID != "" && cfg.ZoneID != "" {
		cfg.Enabled = true
	}
	return &Syncer{
		cfg:        cfg,
		httpClient: &http.Client{Timeout: 15 * time.Second},
		managed:    make(map[string]docker.ProxyConfig),
	}
}

func NewSyncerFromEnv() *Syncer {
	token := strings.TrimSpace(os.Getenv("CF_API_TOKEN"))
	acc := strings.TrimSpace(os.Getenv("CF_ACCOUNT_ID"))
	tun := strings.TrimSpace(os.Getenv("CF_TUNNEL_ID"))
	zone := strings.TrimSpace(os.Getenv("CF_ZONE_ID"))
	cfg := Config{
		Enabled:         token != "" && acc != "" && tun != "" && zone != "",
		APIToken:        token,
		AccountID:       acc,
		TunnelID:        tun,
		ZoneID:          zone,
		DefaultPolicyID: strings.TrimSpace(os.Getenv("CF_DEFAULT_POLICY_ID")),
	}
	return NewSyncer(cfg)
}

// UpdateConfig cập nhật token và trạng thái bật/tắt Cloudflare trực tiếp từ Dashboard
func (s *Syncer) UpdateConfig(cfg Config) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	if cfg.BaseURL == "" {
		cfg.BaseURL = s.cfg.BaseURL
		if cfg.BaseURL == "" {
			cfg.BaseURL = defaultBaseURL
		}
	}
	s.cfg = cfg
}

func (s *Syncer) getConfig() Config {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.cfg
}

func (s *Syncer) Enabled() bool {
	if s == nil {
		return false
	}
	cfg := s.getConfig()
	return cfg.Enabled &&
		cfg.APIToken != "" &&
		cfg.AccountID != "" &&
		cfg.TunnelID != "" &&
		cfg.ZoneID != ""
}

// SyncUp tạo/cập nhật Tunnel Ingress, DNS CNAME và Access App cho container
func (s *Syncer) SyncUp(ctx context.Context, p docker.ProxyConfig) error {
	if !s.Enabled() || !p.CFEnable || p.CFHostname == "" || p.TargetIP == "" {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	serviceURL := fmt.Sprintf("%s://%s:%s", p.Scheme, p.TargetIP, p.Port)
	if err := s.upsertTunnelIngress(ctx, p.CFHostname, serviceURL); err != nil {
		return fmt.Errorf("cập nhật tunnel ingress thất bại: %w", err)
	}
	if err := s.upsertDNSRecord(ctx, p.CFHostname); err != nil {
		return fmt.Errorf("cập nhật DNS CNAME thất bại: %w", err)
	}
	if p.CFAccess {
		if err := s.ensureAccessApp(ctx, p); err != nil {
			return fmt.Errorf("cấu hình Cloudflare Access thất bại: %w", err)
		}
	}

	s.managed[p.ContainerID] = p
	log.Printf("[Cloudflare] Đã đồng bộ %s -> %s (access=%v)", p.CFHostname, serviceURL, p.CFAccess)
	return nil
}

// SyncDown gỡ bỏ tuyến đường, DNS và Access App khi container dừng/xóa
func (s *Syncer) SyncDown(ctx context.Context, containerID string, isDestroy bool) error {
	if !s.Enabled() {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	p, exists := s.managed[containerID]
	if !exists {
		return nil
	}
	if !isDestroy && p.SleepTimeout > 0 {
		log.Printf("[Cloudflare] Container %s đang ngủ đông, giữ nguyên tuyến %s", p.Name, p.CFHostname)
		return nil
	}

	delete(s.managed, containerID)

	var errs []string
	if err := s.removeTunnelIngress(ctx, p.CFHostname); err != nil {
		errs = append(errs, "tunnel: "+err.Error())
	}
	if err := s.deleteDNSRecord(ctx, p.CFHostname); err != nil {
		errs = append(errs, "dns: "+err.Error())
	}
	if p.CFAccess {
		if err := s.deleteAccessApp(ctx, p.CFHostname); err != nil {
			errs = append(errs, "access: "+err.Error())
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("dọn dẹp %s có lỗi: %s", p.CFHostname, strings.Join(errs, "; "))
	}
	log.Printf("[Cloudflare] Đã gỡ bỏ hoàn toàn tuyến %s", p.CFHostname)
	return nil
}

func (s *Syncer) upsertTunnelIngress(ctx context.Context, hostname, serviceURL string) error {
	path := fmt.Sprintf("/accounts/%s/cfd_tunnel/%s/configurations", s.cfg.AccountID, s.cfg.TunnelID)

	var current tunnelConfigPayload
	if err := s.doRequest(ctx, http.MethodGet, path, nil, &current); err != nil {
		return err
	}

	var updated []ingressRule
	var catchAll *ingressRule
	for _, r := range current.Config.Ingress {
		if r.Hostname == "" {
			ruleCopy := r
			catchAll = &ruleCopy
			continue
		}
		if strings.EqualFold(r.Hostname, hostname) {
			continue
		}
		updated = append(updated, r)
	}

	updated = append(updated, ingressRule{
		Hostname: hostname,
		Service:  serviceURL,
	})
	if catchAll != nil {
		updated = append(updated, *catchAll)
	} else {
		updated = append(updated, ingressRule{Service: "http_status:404"})
	}

	payload := tunnelConfigPayload{}
	payload.Config.Ingress = updated
	return s.doRequest(ctx, http.MethodPut, path, payload, nil)
}

func (s *Syncer) removeTunnelIngress(ctx context.Context, hostname string) error {
	path := fmt.Sprintf("/accounts/%s/cfd_tunnel/%s/configurations", s.cfg.AccountID, s.cfg.TunnelID)

	var current tunnelConfigPayload
	if err := s.doRequest(ctx, http.MethodGet, path, nil, &current); err != nil {
		return err
	}

	var updated []ingressRule
	found := false
	for _, r := range current.Config.Ingress {
		if strings.EqualFold(r.Hostname, hostname) {
			found = true
			continue
		}
		updated = append(updated, r)
	}
	if !found {
		return nil
	}
	if len(updated) == 0 {
		updated = append(updated, ingressRule{Service: "http_status:404"})
	}

	payload := tunnelConfigPayload{}
	payload.Config.Ingress = updated
	return s.doRequest(ctx, http.MethodPut, path, payload, nil)
}

func (s *Syncer) upsertDNSRecord(ctx context.Context, hostname string) error {
	target := fmt.Sprintf("%s.cfargotunnel.com", s.cfg.TunnelID)
	listPath := fmt.Sprintf("/zones/%s/dns_records?type=CNAME&name=%s", s.cfg.ZoneID, url.QueryEscape(hostname))

	var records []dnsRecord
	if err := s.doRequest(ctx, http.MethodGet, listPath, nil, &records); err != nil {
		return err
	}

	rec := dnsRecord{
		Type:    "CNAME",
		Name:    hostname,
		Content: target,
		Proxied: true,
		TTL:     1,
	}

	if len(records) > 0 {
		existing := records[0]
		if existing.Content == target && existing.Proxied {
			return nil
		}
		updatePath := fmt.Sprintf("/zones/%s/dns_records/%s", s.cfg.ZoneID, existing.ID)
		return s.doRequest(ctx, http.MethodPut, updatePath, rec, nil)
	}

	createPath := fmt.Sprintf("/zones/%s/dns_records", s.cfg.ZoneID)
	return s.doRequest(ctx, http.MethodPost, createPath, rec, nil)
}

func (s *Syncer) deleteDNSRecord(ctx context.Context, hostname string) error {
	listPath := fmt.Sprintf("/zones/%s/dns_records?type=CNAME&name=%s", s.cfg.ZoneID, url.QueryEscape(hostname))

	var records []dnsRecord
	if err := s.doRequest(ctx, http.MethodGet, listPath, nil, &records); err != nil {
		return err
	}
	for _, r := range records {
		delPath := fmt.Sprintf("/zones/%s/dns_records/%s", s.cfg.ZoneID, r.ID)
		if err := s.doRequest(ctx, http.MethodDelete, delPath, nil, nil); err != nil {
			return err
		}
	}
	return nil
}

func (s *Syncer) ensureAccessApp(ctx context.Context, p docker.ProxyConfig) error {
	path := fmt.Sprintf("/accounts/%s/access/apps", s.cfg.AccountID)

	var apps []accessApp
	if err := s.doRequest(ctx, http.MethodGet, path, nil, &apps); err != nil {
		return err
	}
	for _, app := range apps {
		if strings.EqualFold(app.Domain, p.CFHostname) {
			return nil
		}
	}

	policyID := p.CFPolicy
	if policyID == "" || strings.EqualFold(policyID, "default") {
		policyID = s.cfg.DefaultPolicyID
	}

	newApp := accessApp{
		Name:            "ts-guardian: " + p.Name,
		Domain:          p.CFHostname,
		Type:            "self_hosted",
		SessionDuration: "24h",
	}
	if policyID != "" {
		newApp.Policies = []map[string]string{{"id": policyID}}
	}

	return s.doRequest(ctx, http.MethodPost, path, newApp, nil)
}

func (s *Syncer) deleteAccessApp(ctx context.Context, hostname string) error {
	path := fmt.Sprintf("/accounts/%s/access/apps", s.cfg.AccountID)

	var apps []accessApp
	if err := s.doRequest(ctx, http.MethodGet, path, nil, &apps); err != nil {
		return err
	}
	for _, app := range apps {
		if strings.EqualFold(app.Domain, hostname) {
			delPath := fmt.Sprintf("/accounts/%s/access/apps/%s", s.cfg.AccountID, app.ID)
			if err := s.doRequest(ctx, http.MethodDelete, delPath, nil, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Syncer) doRequest(ctx context.Context, method, path string, body any, out any) error {
	var bodyReader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, s.cfg.BaseURL+path, bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.cfg.APIToken)
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}

	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(respBytes))
	}

	var envelope cfResponse[json.RawMessage]
	if err := json.Unmarshal(respBytes, &envelope); err != nil {
		return fmt.Errorf("phản hồi JSON không hợp lệ: %w", err)
	}
	if !envelope.Success {
		if len(envelope.Errors) > 0 {
			return fmt.Errorf("Cloudflare API lỗi %d: %s", envelope.Errors[0].Code, envelope.Errors[0].Message)
		}
		return fmt.Errorf("Cloudflare API trả về success=false")
	}

	if out != nil && len(envelope.Result) > 0 && string(envelope.Result) != "null" {
		if err := json.Unmarshal(envelope.Result, out); err != nil {
			return fmt.Errorf("giải mã result thất bại: %w", err)
		}
	}
	return nil
}
