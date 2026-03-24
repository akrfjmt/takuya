package agent

import (
	"takuya/internal/command"
)

type DefaultFactory struct {
	runner command.Runner
	home   string
}

// NewDefaultFactory は利用可能な agent.Client を選択するための既定ファクトリを構築する。
func NewDefaultFactory(runner command.Runner, home string) *DefaultFactory {
	return &DefaultFactory{
		runner: runner,
		home:   home,
	}
}

// Client は provider 名に対応するクライアントを返し、未実装 provider では ErrUnsupportedProvider を返す。
func (f *DefaultFactory) Client(provider string) (Client, error) {
	switch provider {
	case "codex":
		return newCodexClient(), nil
	case "claude":
		return nil, ErrUnsupportedProvider
	case "gemini":
		return nil, ErrUnsupportedProvider
	case "copilot":
		return nil, ErrUnsupportedProvider
	default:
		return nil, ErrUnsupportedProvider
	}
}
