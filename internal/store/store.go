package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/boystyle2010/ts-guardian/internal/docker"
)

// Settings lưu cấu hình toàn cục chỉnh sửa trực tiếp từ Web Dashboard
type Settings struct {
	TSAuthKey         string `json:"ts_authkey"`
	CFEnabled         bool   `json:"cf_enabled"`
	CFAPIToken        string `json:"cf_api_token"`
	CFAccountID       string `json:"cf_account_id"`
	CFTunnelID        string `json:"cf_tunnel_id"`
	CFZoneID          string `json:"cf_zone_id"`
	CFDefaultPolicyID string `json:"cf_default_policy_id"`
}

// ManagedContainer lưu cấu hình container được thêm qua Dashboard (không cần gắn Docker label)
type ManagedContainer struct {
	ContainerName string `json:"container_name"`
	Name          string `json:"name"`
	Port          string `json:"port"`
	Scheme        string `json:"scheme"`
	Protocol      string `json:"protocol"`
	WhoIsAuth     bool   `json:"whois_auth"`
	SleepTimeout  string `json:"sleep_timeout"`
	CFEnable      bool   `json:"cf_enable"`
	CFHostname    string `json:"cf_hostname"`
	CFAccess      bool   `json:"cf_access"`
	CFPolicy      string `json:"cf_policy"`
}

type configFile struct {
	Settings   Settings                    `json:"settings"`
	Containers map[string]ManagedContainer `json:"containers"`
}

type Store struct {
	mu          sync.RWMutex
	path        string
	masterKey   string
	envDefaults Settings
	data        configFile
}

func New(stateDir string, envDefaults Settings) (*Store, error) {
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return nil, err
	}
	masterKey, err := loadMasterKey(stateDir)
	if err != nil {
		return nil, fmt.Errorf("không thể nạp khóa mã hóa: %w", err)
	}
	s := &Store{
		path:        filepath.Join(stateDir, "config.json"),
		masterKey:   masterKey,
		envDefaults: envDefaults,
		data: configFile{
			Settings:   envDefaults,
			Containers: make(map[string]ManagedContainer),
		},
	}
	if err := s.Reload(); err != nil {
		return nil, err
	}
	return s, nil
}

// Reload đọc lại và giải mã config.json từ đĩa (gọi khi khởi động hoặc khi node vừa lên ACTIVE)
func (s *Store) Reload() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	raw, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			s.data = configFile{
				Settings:   s.envDefaults,
				Containers: make(map[string]ManagedContainer),
			}
			return nil
		}
		return err
	}

	var parsed configFile
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return err
	}
	if parsed.Containers == nil {
		parsed.Containers = make(map[string]ManagedContainer)
	}

	// Giải mã các token nhạy cảm
	if parsed.Settings.TSAuthKey, err = decryptString(s.masterKey, parsed.Settings.TSAuthKey); err != nil {
		return fmt.Errorf("lỗi giải mã ts_authkey: %w", err)
	}
	if parsed.Settings.CFAPIToken, err = decryptString(s.masterKey, parsed.Settings.CFAPIToken); err != nil {
		return fmt.Errorf("lỗi giải mã cf_api_token: %w", err)
	}

	// Fallback sang biến môi trường nếu người dùng chưa ghi đè trong config.json
	if parsed.Settings.TSAuthKey == "" {
		parsed.Settings.TSAuthKey = s.envDefaults.TSAuthKey
	}
	if parsed.Settings.CFAPIToken == "" {
		parsed.Settings.CFAPIToken = s.envDefaults.CFAPIToken
	}
	if parsed.Settings.CFAccountID == "" {
		parsed.Settings.CFAccountID = s.envDefaults.CFAccountID
	}
	if parsed.Settings.CFTunnelID == "" {
		parsed.Settings.CFTunnelID = s.envDefaults.CFTunnelID
	}
	if parsed.Settings.CFZoneID == "" {
		parsed.Settings.CFZoneID = s.envDefaults.CFZoneID
	}
	if parsed.Settings.CFDefaultPolicyID == "" {
		parsed.Settings.CFDefaultPolicyID = s.envDefaults.CFDefaultPolicyID
	}
	s.data = parsed
	return nil
}

func (s *Store) GetSettings() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.Settings
}

func (s *Store) UpdateSettings(next Settings) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if strings.TrimSpace(next.TSAuthKey) == "" {
		next.TSAuthKey = s.data.Settings.TSAuthKey
	}
	if strings.TrimSpace(next.CFAPIToken) == "" {
		next.CFAPIToken = s.data.Settings.CFAPIToken
	}
	s.data.Settings = next
	return s.saveLocked()
}

func (s *Store) UpsertContainer(mc ManagedContainer) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	mc.ContainerName = strings.TrimPrefix(strings.TrimSpace(mc.ContainerName), "/")
	if mc.Name == "" {
		mc.Name = mc.ContainerName
	}
	if mc.Scheme == "" {
		mc.Scheme = "http"
	}
	if mc.Protocol == "" {
		mc.Protocol = "http"
	}
	s.data.Containers[mc.ContainerName] = mc
	return s.saveLocked()
}

func (s *Store) DeleteContainer(containerName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := strings.TrimPrefix(strings.TrimSpace(containerName), "/")
	delete(s.data.Containers, key)
	return s.saveLocked()
}

func (s *Store) ListContainers() []ManagedContainer {
	s.mu.RLock()
	defer s.mu.RUnlock()

	res := make([]ManagedContainer, 0, len(s.data.Containers))
	for _, c := range s.data.Containers {
		res = append(res, c)
	}
	sort.Slice(res, func(i, j int) bool {
		return res[i].ContainerName < res[j].ContainerName
	})
	return res
}

func (s *Store) LookupProxyConfig(containerName string) (docker.ProxyConfig, bool) {
	s.mu.RLock()
	mc, ok := s.data.Containers[strings.TrimPrefix(containerName, "/")]
	s.mu.RUnlock()
	if !ok {
		return docker.ProxyConfig{}, false
	}

	var sleepDur time.Duration
	if mc.SleepTimeout != "" {
		if d, err := time.ParseDuration(mc.SleepTimeout); err == nil {
			sleepDur = d
		}
	}

	return docker.ProxyConfig{
		ContainerName: mc.ContainerName,
		Enable:        true,
		Name:          mc.Name,
		Port:          mc.Port,
		Scheme:        mc.Scheme,
		Protocol:      mc.Protocol,
		WhoIsAuth:     mc.WhoIsAuth,
		SleepTimeout:  sleepDur,
		CFEnable:      mc.CFEnable,
		CFHostname:    mc.CFHostname,
		CFAccess:      mc.CFAccess,
		CFPolicy:      mc.CFPolicy,
	}, true
}

// saveLocked mã hóa token trên bản sao rồi ghi file nguyên tử (0600) để chống hỏng file khi mất điện
func (s *Store) saveLocked() error {
	diskData := configFile{
		Settings:   s.data.Settings,
		Containers: s.data.Containers,
	}

	var err error
	if diskData.Settings.TSAuthKey, err = encryptString(s.masterKey, diskData.Settings.TSAuthKey); err != nil {
		return fmt.Errorf("lỗi mã hóa ts_authkey: %w", err)
	}
	if diskData.Settings.CFAPIToken, err = encryptString(s.masterKey, diskData.Settings.CFAPIToken); err != nil {
		return fmt.Errorf("lỗi mã hóa cf_api_token: %w", err)
	}

	raw, err := json.MarshalIndent(diskData, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".config-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, s.path)
}
