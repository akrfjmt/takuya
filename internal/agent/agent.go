package agent

import (
	"context"
	"errors"
	"io"
)

var ErrUnsupportedProvider = errors.New("unsupported provider")

type Request struct {
	CWD       string
	Prompt    string
	ResumeKey string
	Stdout    io.Writer
	Stderr    io.Writer
}

type Result struct {
	Response  string
	ResumeKey string
}

type Client interface {
	Run(ctx context.Context, req Request) (Result, error)
}

type Factory interface {
	Client(provider string) (Client, error)
}

type RateLimitError struct {
	Provider string
}

// Error は provider 固有の詳細を隠しつつ、レート制限に達したことを呼び出し元へ伝える。
func (e *RateLimitError) Error() string {
	return "rate limit reached"
}
