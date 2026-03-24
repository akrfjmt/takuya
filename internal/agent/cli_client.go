package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"takuya/internal/command"
)

type cliClient struct {
	provider        string
	runner          command.Runner
	buildSpec       func(Request, string) command.Spec
	detectResume    func(cwd string, startedAt time.Time) (string, error)
	useResponseFile bool
}

// Run は CLI ベースの provider を起動し、応答本文の取得と resume key の検出までまとめて行う。
func (c *cliClient) Run(ctx context.Context, req Request) (Result, error) {
	startedAt := time.Now()
	responseFile := ""

	if c.useResponseFile {
		path, err := tempResponseFile(c.provider)
		if err != nil {
			return Result{}, err
		}
		defer os.Remove(path)
		responseFile = path
	}

	spec := c.buildSpec(req, responseFile)
	runResult, err := c.runner.Run(ctx, spec)

	response := strings.TrimSpace(runResult.Stdout)
	if responseFile != "" {
		data, readErr := os.ReadFile(responseFile)
		if readErr == nil {
			response = strings.TrimSpace(string(data))
		}
	}

	if looksRateLimited(runResult.CombinedOutput()) {
		return Result{}, &RateLimitError{Provider: c.provider}
	}
	if err != nil {
		message := strings.TrimSpace(runResult.CombinedOutput())
		if message == "" {
			message = err.Error()
		}
		return Result{}, fmt.Errorf("%s の実行に失敗しました\n%s", c.provider, message)
	}

	resumeKey := req.ResumeKey
	if resumeKey == "" && c.detectResume != nil {
		detected, detectErr := c.detectResume(req.CWD, startedAt)
		if detectErr == nil && detected != "" {
			resumeKey = detected
		}
	}

	return Result{
		Response:  response,
		ResumeKey: resumeKey,
	}, nil
}

// tempResponseFile は provider の最終応答を退避する一時ファイルを作成し、そのパスを返す。
func tempResponseFile(provider string) (string, error) {
	file, err := os.CreateTemp("", "takuya-"+provider+"-last-message-*.txt")
	if err != nil {
		return "", fmt.Errorf("一時ファイルを作成できません: %w", err)
	}
	path := file.Name()
	if err := file.Close(); err != nil {
		return "", fmt.Errorf("一時ファイルを閉じられません: %w", err)
	}
	return path, nil
}

// looksRateLimited はコマンド出力に典型的なレート制限メッセージが含まれるかを判定する。
func looksRateLimited(text string) bool {
	lower := strings.ToLower(text)
	patterns := []string{
		"rate limit",
		"rate-limit",
		"too many requests",
		"quota exceeded",
		"usage limit",
		"429",
	}

	for _, pattern := range patterns {
		if strings.Contains(lower, pattern) {
			return true
		}
	}
	return false
}

// newLegacyCodexCLIClient は旧来の `codex exec` フローを使う CLI クライアントを組み立てる。
func newLegacyCodexCLIClient(runner command.Runner, home string) Client {
	return &cliClient{
		provider:        "codex",
		runner:          runner,
		buildSpec:       buildCodexSpec,
		detectResume:    detectCodexResumeKey(home),
		useResponseFile: true,
	}
}

// newClaudeClient は Claude CLI 用のコマンド構築と resume key 検出を束ねたクライアントを返す。
func newClaudeClient(runner command.Runner, home string) Client {
	return &cliClient{
		provider:        "claude",
		runner:          runner,
		buildSpec:       buildClaudeSpec,
		detectResume:    detectClaudeResumeKey(home),
		useResponseFile: false,
	}
}

// newGeminiClient は Gemini CLI 用のコマンド構築と resume key 検出を束ねたクライアントを返す。
func newGeminiClient(runner command.Runner, home string) Client {
	return &cliClient{
		provider:        "gemini",
		runner:          runner,
		buildSpec:       buildGeminiSpec,
		detectResume:    detectGeminiResumeKey(home),
		useResponseFile: false,
	}
}

// buildCodexSpec は新規実行と resume 実行の違いを吸収して codex CLI の起動引数を組み立てる。
func buildCodexSpec(req Request, responseFile string) command.Spec {
	args := []string{"exec", "--full-auto", "-C", req.CWD}
	if responseFile != "" {
		args = append(args, "-o", responseFile)
	}

	if req.ResumeKey != "" {
		args = []string{"exec", "resume", "--full-auto"}
		if responseFile != "" {
			args = append(args, "-o", responseFile)
		}
		args = append(args, req.ResumeKey, req.Prompt)
	} else {
		args = append(args, req.Prompt)
	}

	return command.Spec{
		Dir:    req.CWD,
		Name:   "codex",
		Args:   args,
		Stdout: req.Stdout,
		Stderr: req.Stderr,
	}
}

// buildClaudeSpec は Claude CLI に text 出力と自動権限モードを指定した command.Spec を返す。
func buildClaudeSpec(req Request, _ string) command.Spec {
	args := []string{"--print", "--output-format", "text", "--permission-mode", "auto"}
	if req.ResumeKey != "" {
		args = append(args, "--resume", req.ResumeKey)
	}
	args = append(args, req.Prompt)

	return command.Spec{
		Dir:    req.CWD,
		Name:   "claude",
		Args:   args,
		Stdout: req.Stdout,
		Stderr: req.Stderr,
	}
}

// buildGeminiSpec は Gemini CLI に対して非対話モードで prompt を渡す command.Spec を返す。
func buildGeminiSpec(req Request, _ string) command.Spec {
	args := []string{"--output-format", "text", "--yolo", "-p", req.Prompt}
	if req.ResumeKey != "" {
		args = append([]string{"--resume", req.ResumeKey}, args...)
	}

	return command.Spec{
		Dir:    req.CWD,
		Name:   "gemini",
		Args:   args,
		Stdout: req.Stdout,
		Stderr: req.Stderr,
	}
}

// detectCodexResumeKey は Codex の session ログから、今回の実行で作られた thread ID を探す関数を返す。
func detectCodexResumeKey(home string) func(string, time.Time) (string, error) {
	return func(cwd string, startedAt time.Time) (string, error) {
		root := filepath.Join(home, ".codex", "sessions")
		files, err := recentFiles(root, ".jsonl", startedAt)
		if err != nil {
			return "", err
		}

		for _, file := range files {
			meta, err := readCodexSessionMeta(file.path)
			if err != nil {
				continue
			}
			if meta.CWD == cwd && meta.ID != "" {
				return meta.ID, nil
			}
		}

		return "", nil
	}
}

// detectClaudeResumeKey は Claude の history.jsonl から session ID を読み取る関数を返す。
func detectClaudeResumeKey(home string) func(string, time.Time) (string, error) {
	return func(cwd string, startedAt time.Time) (string, error) {
		return readClaudeSessionID(filepath.Join(home, ".claude", "history.jsonl"), cwd, startedAt)
	}
}

// detectGeminiResumeKey は Gemini の一時ディレクトリから session ID を探索する関数を返す。
func detectGeminiResumeKey(home string) func(string, time.Time) (string, error) {
	return func(cwd string, startedAt time.Time) (string, error) {
		root := filepath.Join(home, ".gemini", "tmp")
		return readGeminiSessionID(root, cwd, startedAt)
	}
}
