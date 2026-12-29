package adapters

// 账号级模型/识图模型设置：宿主可以对号池里的某个账号单独勾选可用模型与识图模型。
// 空列表 = 继承桥级/上游默认；非空 = 只允许列出的模型。存 <dataDir>/account-settings.json（0600）。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type AccountModelSettings struct {
	EnabledModelIDs []string `json:"enabledModelIds,omitempty"`
	ImageModelIDs   []string `json:"imageModelIds,omitempty"`
}

type accountSettingsDoc struct {
	Accounts map[string]AccountModelSettings `json:"accounts"`
}

type AccountSettingsStore struct {
	mu   sync.Mutex
	path string
	data map[string]AccountModelSettings
}

func NewAccountSettingsStore(dataDir string) *AccountSettingsStore {
	s := &AccountSettingsStore{data: map[string]AccountModelSettings{}}
	if strings.TrimSpace(dataDir) != "" {
		s.path = filepath.Join(dataDir, "account-settings.json")
		s.load()
	}
	return s
}

func accountSettingsKey(bridge, account string) string {
	return bridge + "\x00" + account
}

func (s *AccountSettingsStore) load() {
	if s.path == "" {
		return
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var doc accountSettingsDoc
	if json.Unmarshal(raw, &doc) == nil && doc.Accounts != nil {
		s.data = doc.Accounts
	}
}

func (s *AccountSettingsStore) save() error {
	if s.path == "" {
		return nil
	}
	b, err := json.MarshalIndent(accountSettingsDoc{Accounts: s.data}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return os.WriteFile(s.path, b, 0o600)
	}
	return nil
}

func (s *AccountSettingsStore) Get(bridge, account string) AccountModelSettings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data[accountSettingsKey(bridge, account)]
}

func (s *AccountSettingsStore) Set(bridge, account string, st AccountModelSettings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[accountSettingsKey(bridge, account)] = st
	return s.save()
}

func containsModelID(list []string, rawModel string) bool {
	if len(list) == 0 {
		return true // 空 = 继承/全部
	}
	for _, x := range list {
		x = strings.TrimSpace(x)
		if x == "" {
			continue
		}
		if idx := strings.IndexByte(x, '/'); idx >= 0 {
			x = x[idx+1:]
		}
		if strings.EqualFold(x, rawModel) {
			return true
		}
	}
	return false
}

// Allows 判断某账号是否允许该模型（以及带图请求是否被该账号的 imageModelIds 允许）。
func (s *AccountSettingsStore) Allows(bridge, account, rawModel string, requireImage bool) bool {
	st := s.Get(bridge, account)
	if !containsModelID(st.EnabledModelIDs, rawModel) {
		return false
	}
	if requireImage && len(st.ImageModelIDs) > 0 && !containsModelID(st.ImageModelIDs, rawModel) {
		return false
	}
	return true
}

// ActiveAccountSetter 与 AccountLister 组合使用，供路由在账号级模型设置下选出可用账号。
type AccountPinSetter interface {
	SetActiveAccount(accountID string) error
}
