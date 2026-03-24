package config

import "fmt"

const DefaultProvider = "codex"

var SupportedProviders = []string{
	"codex",
	"claude",
	"gemini",
	"copilot",
}

type ProviderState struct {
	ResumeKey string `json:"resume_key"`
}

type Config struct {
	LastProvider            string        `json:"last_provider"`
	LastSetupInstruction    string        `json:"last_setup_instruction"`
	LastContinueInstruction string        `json:"last_continue_instruction"`
	Codex                   ProviderState `json:"codex"`
	Claude                  ProviderState `json:"claude"`
	Gemini                  ProviderState `json:"gemini"`
	Copilot                 ProviderState `json:"copilot"`
}

// Default は既定 provider だけを初期化した最小構成の Config を返す。
func Default() Config {
	return Config{
		LastProvider: DefaultProvider,
	}
}

// IsSupportedProvider は CLI から指定できる provider 名かどうかを判定する。
func IsSupportedProvider(name string) bool {
	for _, provider := range SupportedProviders {
		if provider == name {
			return true
		}
	}
	return false
}

// SelectedProvider は保存済み provider が妥当ならそれを返し、壊れていれば既定 provider に戻す。
func (c Config) SelectedProvider() string {
	if IsSupportedProvider(c.LastProvider) {
		return c.LastProvider
	}
	return DefaultProvider
}

// SetLastProvider は provider 名を検証したうえで LastProvider を更新する。
func (c *Config) SetLastProvider(name string) error {
	if !IsSupportedProvider(name) {
		return fmt.Errorf("未対応の provider です: %s", name)
	}
	c.LastProvider = name
	return nil
}

// SetResumeKey は provider ごとの保存領域を引き当て、resume key を更新する。
func (c *Config) SetResumeKey(provider string, resumeKey string) error {
	state, err := c.Provider(provider)
	if err != nil {
		return err
	}
	state.ResumeKey = resumeKey
	return nil
}

// ResumeKey は provider ごとに保存されている resume key を取り出し、未対応 provider では空文字を返す。
func (c *Config) ResumeKey(provider string) string {
	state, err := c.Provider(provider)
	if err != nil {
		return ""
	}
	return state.ResumeKey
}

// Provider は provider 名に対応する ProviderState を返し、未知の名前はエラーにする。
func (c *Config) Provider(name string) (*ProviderState, error) {
	switch name {
	case "codex":
		return &c.Codex, nil
	case "claude":
		return &c.Claude, nil
	case "gemini":
		return &c.Gemini, nil
	case "copilot":
		return &c.Copilot, nil
	default:
		return nil, fmt.Errorf("未対応の provider です: %s", name)
	}
}
