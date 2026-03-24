package workspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"takuya/internal/config"
)

type Workspace struct {
	root string
}

// New はリポジトリのルートパスを保持した Workspace を作成する。
func New(root string) Workspace {
	return Workspace{root: root}
}

// Root は Workspace が管理するリポジトリルートの絶対パスを返す。
func (w Workspace) Root() string {
	return w.root
}

// Dir は takuya の状態ファイルを置く `.takuya` ディレクトリのパスを返す。
func (w Workspace) Dir() string {
	return filepath.Join(w.root, ".takuya")
}

// StatePath は provider 選択や resume key などの実行状態を保存する `state.json` のパスを返す。
func (w Workspace) StatePath() string {
	return filepath.Join(w.Dir(), "state.json")
}

// LegacyConfigPath は旧来の `config.json` のパスを返す。移行期間の読み込み互換用に残す。
func (w Workspace) LegacyConfigPath() string {
	return filepath.Join(w.Dir(), "config.json")
}

// CheckPath は setup / continue が利用する `check.sh` のパスを返す。
func (w Workspace) CheckPath() string {
	return filepath.Join(w.Dir(), "check.sh")
}

// DefaultLogPath は AI 実行ログの既定出力先を返す。
func (w Workspace) DefaultLogPath() string {
	return filepath.Join(w.Dir(), "output.log")
}

// ResolveLogPath は空文字なら既定値、相対パスならワークスペース基準としてログ出力先を確定する。
func (w Workspace) ResolveLogPath(path string) string {
	if path == "" {
		return w.DefaultLogPath()
	}
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(w.root, path)
}

// EnsureDir は `.takuya` ディレクトリを必要なら作成し、以後の状態保存に備える。
func (w Workspace) EnsureDir() error {
	if err := os.MkdirAll(w.Dir(), 0o755); err != nil {
		return fmt.Errorf(".takuya ディレクトリを作成できません: %w", err)
	}
	return nil
}

// LoadOrDefaultConfig は保存済み state.json を読み込み、欠損時は旧 config.json も試す。
func (w Workspace) LoadOrDefaultConfig() (config.Config, error) {
	cfg, err := w.loadConfigFile(w.StatePath(), "state.json")
	if err == nil {
		return cfg, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return config.Config{}, err
	}

	cfg, legacyErr := w.loadConfigFile(w.LegacyConfigPath(), "config.json")
	if legacyErr == nil {
		return cfg, nil
	}
	if errors.Is(legacyErr, os.ErrNotExist) {
		return config.Default(), nil
	}
	return config.Config{}, legacyErr
}

// SaveConfig は state.json に整形済み JSON を保存し、末尾改行も付けて可読性を保つ。
func (w Workspace) SaveConfig(cfg config.Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("state.json を生成できません: %w", err)
	}
	data = append(data, '\n')

	if err := os.WriteFile(w.StatePath(), data, 0o644); err != nil {
		return fmt.Errorf("state.json を保存できません: %w", err)
	}
	return nil
}

func (w Workspace) loadConfigFile(path string, displayName string) (config.Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return config.Config{}, os.ErrNotExist
		}
		return config.Config{}, fmt.Errorf("%s を読めません: %w", displayName, err)
	}

	var cfg config.Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return config.Config{}, fmt.Errorf("%s を解釈できません: %w", displayName, err)
	}
	if cfg.LastProvider == "" {
		cfg.LastProvider = config.DefaultProvider
	}
	return cfg, nil
}

// HasCheckScript は check.sh が存在し、かつディレクトリではないことを確認する。
func (w Workspace) HasCheckScript() (bool, error) {
	info, err := os.Stat(w.CheckPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("check.sh を確認できません: %w", err)
	}
	return !info.IsDir(), nil
}

// CheckScriptReady は check.sh が存在して実行ビットを持つかを確認する。
func (w Workspace) CheckScriptReady() (bool, error) {
	info, err := os.Stat(w.CheckPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("check.sh を確認できません: %w", err)
	}
	if info.IsDir() {
		return false, nil
	}
	return info.Mode()&0o111 != 0, nil
}

// WriteCheckScript は check.sh の内容を書き込み、作成時点で実行可能な権限を付与する。
func (w Workspace) WriteCheckScript(content string) error {
	if err := os.WriteFile(w.CheckPath(), []byte(content), 0o755); err != nil {
		return fmt.Errorf("check.sh を保存できません: %w", err)
	}
	return nil
}

// EnsureCheckScriptExecutable は既存の check.sh に実行権限を付け、未作成なら何もしない。
func (w Workspace) EnsureCheckScriptExecutable() error {
	if err := os.Chmod(w.CheckPath(), 0o755); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("check.sh に実行権限を付与できません: %w", err)
	}
	return nil
}

// EnsureLogFile は親ディレクトリを含めてログファイルを準備し、後続の append 書き込みを成功させる。
func (w Workspace) EnsureLogFile(path string) error {
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("ログディレクトリを作成できません: %w", err)
	}

	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("ログファイルを準備できません: %w", err)
	}
	return file.Close()
}
