package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"takuya/internal/agent"
	"takuya/internal/command"
	"takuya/internal/config"
	"takuya/internal/prompt"
	"takuya/internal/version"
	"takuya/internal/workspace"
)

type fakeFactory struct {
	client agent.Client
	err    error
}

// Client はテスト用に注入した fakeClient か事前設定エラーを返し、Factory インターフェースを満たす。
func (f fakeFactory) Client(provider string) (agent.Client, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.client, nil
}

type fakeClient struct {
	run func(ctx context.Context, req agent.Request) (agent.Result, error)
}

// Run はテストケースごとに差し替えた agent の振る舞いをそのまま実行する。
func (f fakeClient) Run(ctx context.Context, req agent.Request) (agent.Result, error) {
	return f.run(ctx, req)
}

type fakeRunner struct {
	run func(ctx context.Context, spec command.Spec) (command.Result, error)
}

// Run は未設定時に最小限の成功応答を返し、必要ならテスト固有のコマンド実装へ委譲する。
func (f fakeRunner) Run(ctx context.Context, spec command.Spec) (command.Result, error) {
	if f.run == nil {
		return command.Result{ExitCode: 0, Stdout: "true\n"}, nil
	}
	return f.run(ctx, spec)
}

// TestUseCreatesConfig は `takuya use` が `.takuya/state.json` に provider 設定を書き込むことを確認する。
func TestUseCreatesConfig(t *testing.T) {
	root := t.TempDir()
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	cli := New(&stdout, &stderr, root)
	if err := cli.Run(context.Background(), []string{"use", "gemini"}); err != nil {
		t.Fatalf("use failed: %v", err)
	}

	ws := workspace.New(root)
	cfg, err := ws.LoadOrDefaultConfig()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.LastProvider != "gemini" {
		t.Fatalf("unexpected provider: %s", cfg.LastProvider)
	}
	if _, err := os.Stat(filepath.Join(root, ".takuya", "state.json")); err != nil {
		t.Fatalf("state.json should exist: %v", err)
	}
}

// TestWorkspaceLoadsLegacyConfigPath は移行期間中に旧 config.json も読み込めることを確認する。
func TestWorkspaceLoadsLegacyConfigPath(t *testing.T) {
	root := t.TempDir()
	ws := workspace.New(root)
	if err := ws.EnsureDir(); err != nil {
		t.Fatalf("ensure dir: %v", err)
	}

	legacy := `{"last_provider":"gemini","last_setup_instruction":"old"}`
	if err := os.WriteFile(ws.LegacyConfigPath(), []byte(legacy), 0o644); err != nil {
		t.Fatalf("write legacy config: %v", err)
	}

	cfg, err := ws.LoadOrDefaultConfig()
	if err != nil {
		t.Fatalf("load legacy config: %v", err)
	}
	if cfg.LastProvider != "gemini" || cfg.LastSetupInstruction != "old" {
		t.Fatalf("unexpected migrated config: %#v", cfg)
	}
}

// TestUsageShowsCurrentVersionAndNoForceFlag は usage 文面に現行バージョンと現行オプションだけが載ることを確認する。
func TestUsageShowsCurrentVersionAndNoForceFlag(t *testing.T) {
	text := usageText()
	if !strings.Contains(text, "takuya v"+version.Current) {
		t.Fatalf("usage should include current version: %s", text)
	}
	if !strings.Contains(text, "--log-format=text|json") {
		t.Fatalf("usage should mention json log format: %s", text)
	}
	if strings.Contains(text, "[-f]") {
		t.Fatalf("usage should not include force flag: %s", text)
	}
}

// TestSetupCreatesCheckScriptViaAgent は setup が AI 生成物を check.sh として保存し、resume key も記録することを確認する。
func TestSetupCreatesCheckScriptViaAgent(t *testing.T) {
	root := t.TempDir()
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	cli := NewWithDependencies(
		&stdout,
		&stderr,
		root,
		fakeFactory{
			client: fakeClient{
				run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
					if err := os.WriteFile(filepath.Join(root, ".takuya", "check.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
						t.Fatalf("write check.sh: %v", err)
					}
					return agent.Result{
						Response:  "created",
						ResumeKey: "codex-session-1",
					}, nil
				},
			},
		},
		fakeRunner{},
		func() time.Time { return time.Unix(100, 0) },
	)

	if err := cli.Run(context.Background(), []string{"setup", "ビルドしてテストする"}); err != nil {
		t.Fatalf("setup failed: %v", err)
	}

	ws := workspace.New(root)
	data, err := os.ReadFile(ws.CheckPath())
	if err != nil {
		t.Fatalf("read check.sh: %v", err)
	}
	if string(data) != "#!/bin/sh\nexit 0\n" {
		t.Fatalf("unexpected check.sh: %s", string(data))
	}

	info, err := os.Stat(ws.CheckPath())
	if err != nil {
		t.Fatalf("stat check.sh: %v", err)
	}
	if info.Mode()&0o111 == 0 {
		t.Fatalf("check.sh must be executable")
	}

	cfg, err := ws.LoadOrDefaultConfig()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.ResumeKey("codex") != "codex-session-1" {
		t.Fatalf("resume key not saved: %#v", cfg)
	}
	if cfg.LastSetupInstruction != "ビルドしてテストする" {
		t.Fatalf("last setup instruction not saved: %#v", cfg)
	}
}

// TestSetupIgnoresSavedResumeKeyUnlessExplicitResumeIsProvided は setup が保存済み resume key を無視し、明示指定時だけ利用することを確認する。
func TestSetupIgnoresSavedResumeKeyUnlessExplicitResumeIsProvided(t *testing.T) {
	root := t.TempDir()
	ws := workspace.New(root)
	if err := ws.EnsureDir(); err != nil {
		t.Fatalf("ensure dir: %v", err)
	}

	cfg := configDefaultForTest(t, ws)
	if err := cfg.SetResumeKey("codex", "saved-session"); err != nil {
		t.Fatalf("set resume key: %v", err)
	}
	if err := ws.SaveConfig(cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	var resumeKeys []string
	cli := NewWithDependencies(
		ioDiscard{},
		ioDiscard{},
		root,
		fakeFactory{
			client: fakeClient{
				run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
					resumeKeys = append(resumeKeys, req.ResumeKey)
					if err := os.WriteFile(ws.CheckPath(), []byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
						t.Fatalf("write check.sh: %v", err)
					}
					return agent.Result{}, nil
				},
			},
		},
		fakeRunner{},
		func() time.Time { return time.Unix(120, 0) },
	)

	if err := cli.Run(context.Background(), []string{"setup", "ビルドしてテストする"}); err != nil {
		t.Fatalf("setup failed: %v", err)
	}
	if len(resumeKeys) != 1 || resumeKeys[0] != "" {
		t.Fatalf("setup should ignore saved resume key, got %#v", resumeKeys)
	}

	if err := cli.Run(context.Background(), []string{"setup", "--resume=explicit-session", "再実行する"}); err != nil {
		t.Fatalf("setup with explicit resume failed: %v", err)
	}
	if len(resumeKeys) != 2 || resumeKeys[1] != "explicit-session" {
		t.Fatalf("setup should use explicit resume key, got %#v", resumeKeys)
	}
}

// TestContinueRetriesUntilCheckPassesAndCommits は CI 失敗時に repair prompt で再実行し、成功後に commit へ進むことを確認する。
func TestContinueRetriesUntilCheckPassesAndCommits(t *testing.T) {
	root := t.TempDir()
	ws := workspace.New(root)
	if err := ws.EnsureDir(); err != nil {
		t.Fatalf("ensure dir: %v", err)
	}
	if err := ws.WriteCheckScript("#!/bin/sh\nexit 0\n"); err != nil {
		t.Fatalf("write check: %v", err)
	}

	cfg, err := ws.LoadOrDefaultConfig()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if err := ws.SaveConfig(cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	var prompts []string
	clientCalls := 0
	checkCalls := 0
	repoDirty := false

	cli := NewWithDependencies(
		ioDiscard{},
		ioDiscard{},
		root,
		fakeFactory{
			client: fakeClient{
				run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
					prompts = append(prompts, req.Prompt)
					clientCalls++
					switch clientCalls {
					case 1, 2:
						repoDirty = true
						return agent.Result{Response: "updated files", ResumeKey: "session-2"}, nil
					case 3:
						return agent.Result{Response: "refactor: improve ts portability", ResumeKey: "session-2"}, nil
					default:
						repoDirty = false
						return agent.Result{Response: "no more changes", ResumeKey: "session-2"}, nil
					}
				},
			},
		},
		fakeRunner{
			run: func(ctx context.Context, spec command.Spec) (command.Result, error) {
				switch {
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "rev-parse":
					return command.Result{ExitCode: 0, Stdout: "true\n"}, nil
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "status":
					if repoDirty {
						return command.Result{ExitCode: 0, Stdout: " M file.go\n"}, nil
					}
					return command.Result{ExitCode: 0, Stdout: ""}, nil
				case spec.Name == ws.CheckPath():
					checkCalls++
					if checkCalls == 1 {
						result := command.Result{ExitCode: 1, Stderr: "tests failed"}
						return result, &command.ExitError{Spec: spec, Result: result}
					}
					return command.Result{ExitCode: 0, Stdout: "ok"}, nil
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "add":
					return command.Result{ExitCode: 0}, nil
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "commit":
					repoDirty = false
					return command.Result{ExitCode: 0}, nil
				default:
					return command.Result{ExitCode: 0}, nil
				}
			},
		},
		func() time.Time { return time.Unix(200, 0) },
	)

	err = cli.Run(context.Background(), []string{"continue", "移植性を高める"})
	assertNoDiffExit(t, err)

	if len(prompts) != 4 {
		t.Fatalf("expected 4 agent calls, got %d", len(prompts))
	}
	if prompts[1] == prompts[0] {
		t.Fatalf("repair prompt should differ after CI failure")
	}

	cfg, err = ws.LoadOrDefaultConfig()
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	if cfg.ResumeKey("codex") != "session-2" {
		t.Fatalf("resume key not persisted: %#v", cfg)
	}
	if cfg.LastContinueInstruction != "移植性を高める" {
		t.Fatalf("last continue instruction not persisted: %#v", cfg)
	}
}

// TestContinueStopsAfterTenCIFailures は check 失敗が 10 回続いた時点で continue が停止することを確認する。
func TestContinueStopsAfterTenCIFailures(t *testing.T) {
	root := t.TempDir()
	ws := workspace.New(root)
	if err := ws.EnsureDir(); err != nil {
		t.Fatalf("ensure dir: %v", err)
	}
	if err := ws.WriteCheckScript("#!/bin/sh\nexit 1\n"); err != nil {
		t.Fatalf("write check: %v", err)
	}
	if err := ws.SaveConfig(configDefaultForTest(t, ws)); err != nil {
		t.Fatalf("save config: %v", err)
	}
	repoDirty := false

	cli := NewWithDependencies(
		ioDiscard{},
		ioDiscard{},
		root,
		fakeFactory{
			client: fakeClient{
				run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
					repoDirty = true
					return agent.Result{Response: "retry"}, nil
				},
			},
		},
		fakeRunner{
			run: func(ctx context.Context, spec command.Spec) (command.Result, error) {
				if spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "rev-parse" {
					return command.Result{ExitCode: 0, Stdout: "true\n"}, nil
				}
				if spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "status" {
					if repoDirty {
						return command.Result{ExitCode: 0, Stdout: " M file.go\n"}, nil
					}
					return command.Result{ExitCode: 0, Stdout: ""}, nil
				}
				result := command.Result{ExitCode: 1, Stderr: "still failing"}
				return result, &command.ExitError{Spec: spec, Result: result}
			},
		},
		func() time.Time { return time.Unix(300, 0) },
	)

	err := cli.Run(context.Background(), []string{"continue", "修正して"})
	if err == nil {
		t.Fatal("expected continue to fail")
	}

	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("expected ExitError, got %T", err)
	}
	if exitErr.Message != "最低限のCIが10回連続で失敗したため停止します。" {
		t.Fatalf("unexpected message: %s", exitErr.Message)
	}
}

// TestSetupShowsFriendlyMessageOutsideGitRepo は Git 管理外で setup を実行したときに案内付きで失敗することを確認する。
func TestSetupShowsFriendlyMessageOutsideGitRepo(t *testing.T) {
	root := t.TempDir()
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	cli := NewWithDependencies(
		&stdout,
		&stderr,
		root,
		fakeFactory{},
		fakeRunner{
			run: func(ctx context.Context, spec command.Spec) (command.Result, error) {
				result := command.Result{ExitCode: 128, Stderr: "fatal: not a git repository"}
				return result, &command.ExitError{Spec: spec, Result: result, Err: errors.New("exit")}
			},
		},
		func() time.Time { return time.Unix(400, 0) },
	)

	err := cli.Run(context.Background(), []string{"setup", "ビルドして、テストして"})
	if err == nil {
		t.Fatal("expected setup to fail")
	}

	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("expected ExitError, got %T", err)
	}
	if exitErr.Message != "gitリポジトリ内で実行してください。または、git initしてください。" {
		t.Fatalf("unexpected message: %s", exitErr.Message)
	}
}

// TestContinueRequiresCleanGitRepo は continue 開始時に既存差分があると要約付きで拒否されることを確認する。
func TestContinueRequiresCleanGitRepo(t *testing.T) {
	root := t.TempDir()
	ws := workspace.New(root)
	if err := ws.EnsureDir(); err != nil {
		t.Fatalf("ensure dir: %v", err)
	}
	if err := ws.WriteCheckScript("#!/bin/sh\nexit 0\n"); err != nil {
		t.Fatalf("write check.sh: %v", err)
	}

	cli := NewWithDependencies(
		ioDiscard{},
		ioDiscard{},
		root,
		fakeFactory{},
		fakeRunner{
			run: func(ctx context.Context, spec command.Spec) (command.Result, error) {
				switch {
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "rev-parse":
					return command.Result{ExitCode: 0, Stdout: "true\n"}, nil
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "status":
					return command.Result{ExitCode: 0, Stdout: " M file.go\n"}, nil
				default:
					return command.Result{ExitCode: 0}, nil
				}
			},
		},
		func() time.Time { return time.Unix(450, 0) },
	)

	err := cli.Run(context.Background(), []string{"continue", "修正して"})
	if err == nil {
		t.Fatal("expected continue to fail")
	}

	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("expected ExitError, got %T", err)
	}
	if !strings.Contains(exitErr.Message, "gitリポジトリがクリーンではありません。コミットまたは stash してから takuya continue を実行してください。") {
		t.Fatalf("unexpected message: %s", exitErr.Message)
	}
	if !strings.Contains(exitErr.Message, "現在の変更:") {
		t.Fatalf("missing status summary: %s", exitErr.Message)
	}
	if !strings.Contains(exitErr.Message, "M file.go") {
		t.Fatalf("unexpected message: %s", exitErr.Message)
	}
}

// TestSetupOverwritesExistingCheckScriptWithoutForceFlag は既存の check.sh があっても setup がそのまま上書きできることを確認する。
func TestSetupOverwritesExistingCheckScriptWithoutForceFlag(t *testing.T) {
	root := t.TempDir()
	ws := workspace.New(root)
	if err := ws.EnsureDir(); err != nil {
		t.Fatalf("ensure dir: %v", err)
	}
	if err := ws.WriteCheckScript("#!/bin/sh\nexit 1\n"); err != nil {
		t.Fatalf("write initial check: %v", err)
	}

	cli := NewWithDependencies(
		ioDiscard{},
		ioDiscard{},
		root,
		fakeFactory{
			client: fakeClient{
				run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
					if err := os.WriteFile(ws.CheckPath(), []byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
						t.Fatalf("overwrite check.sh: %v", err)
					}
					return agent.Result{}, nil
				},
			},
		},
		fakeRunner{},
		func() time.Time { return time.Unix(500, 0) },
	)

	if err := cli.Run(context.Background(), []string{"setup", "再生成して"}); err != nil {
		t.Fatalf("setup failed: %v", err)
	}

	data, err := os.ReadFile(ws.CheckPath())
	if err != nil {
		t.Fatalf("read check.sh: %v", err)
	}
	if string(data) != "#!/bin/sh\nexit 0\n" {
		t.Fatalf("check.sh was not overwritten: %s", string(data))
	}
}

// TestSetupUsesLastInstructionWhenArgumentOmitted は引数なし setup が前回保存した instruction を再利用することを確認する。
func TestSetupUsesLastInstructionWhenArgumentOmitted(t *testing.T) {
	root := t.TempDir()
	ws := workspace.New(root)
	if err := ws.EnsureDir(); err != nil {
		t.Fatalf("ensure dir: %v", err)
	}

	cfg := configDefaultForTest(t, ws)
	cfg.LastSetupInstruction = "前回の setup 指示"
	if err := ws.SaveConfig(cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	var prompts []string
	cli := NewWithDependencies(
		ioDiscard{},
		ioDiscard{},
		root,
		fakeFactory{
			client: fakeClient{
				run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
					prompts = append(prompts, req.Prompt)
					if err := os.WriteFile(ws.CheckPath(), []byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
						t.Fatalf("write check.sh: %v", err)
					}
					return agent.Result{}, nil
				},
			},
		},
		fakeRunner{},
		func() time.Time { return time.Unix(600, 0) },
	)

	if err := cli.Run(context.Background(), []string{"setup"}); err != nil {
		t.Fatalf("setup failed: %v", err)
	}
	if len(prompts) != 1 || !strings.Contains(prompts[0], "前回の setup 指示") {
		t.Fatalf("setup did not use last instruction: %#v", prompts)
	}
}

// TestSetupAllowsEmptyInstructionWhenNoLastInstructionExists は保存済み指示がなくても空 instruction で setup を実行できることを確認する。
func TestSetupAllowsEmptyInstructionWhenNoLastInstructionExists(t *testing.T) {
	root := t.TempDir()
	var prompts []string
	cli := NewWithDependencies(
		ioDiscard{},
		ioDiscard{},
		root,
		fakeFactory{
			client: fakeClient{
				run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
					prompts = append(prompts, req.Prompt)
					ws := workspace.New(root)
					if err := os.WriteFile(ws.CheckPath(), []byte("#!/bin/sh\nexit 1\n"), 0o644); err != nil {
						t.Fatalf("write check.sh: %v", err)
					}
					return agent.Result{}, nil
				},
			},
		},
		fakeRunner{},
		func() time.Time { return time.Unix(700, 0) },
	)

	if err := cli.Run(context.Background(), []string{"setup"}); err != nil {
		t.Fatalf("setup failed: %v", err)
	}
	if len(prompts) != 1 {
		t.Fatalf("expected one setup prompt, got %d", len(prompts))
	}
	if !strings.Contains(prompts[0], "ユーザーの指示:") {
		t.Fatalf("setup prompt should include user instruction section: %s", prompts[0])
	}

	ws := workspace.New(root)
	cfg, err := ws.LoadOrDefaultConfig()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.LastSetupInstruction != "" {
		t.Fatalf("last setup instruction should stay empty: %#v", cfg)
	}
}

// TestBuildSetupPromptIncludesExitOneFallback は setup prompt に最小の `exit 1` フォールバック指示が含まれることを確認する。
func TestBuildSetupPromptIncludesExitOneFallback(t *testing.T) {
	text := prompt.BuildSetupPrompt("/repo/.takuya/check.sh", "")
	if !strings.Contains(text, "ビルド方法やテスト方法の見当がつかない場合は、単に exit 1 する最小の shell script を作成してください") {
		t.Fatalf("setup prompt missing fallback guidance: %s", text)
	}
}

// TestBuildSetupPromptKeepsRepoScanNarrow は setup prompt に探索範囲を狭める指示が含まれることを確認する。
func TestBuildSetupPromptKeepsRepoScanNarrow(t *testing.T) {
	text := prompt.BuildSetupPrompt("/repo/.takuya/check.sh", "")
	if !strings.Contains(text, "まずはリポジトリ直下と主要な設定ファイルだけを確認してください") {
		t.Fatalf("setup prompt missing narrow scan guidance: %s", text)
	}
	if !strings.Contains(text, "node_modules、vendor、dist、build、coverage、.git") {
		t.Fatalf("setup prompt missing large directory avoidance guidance: %s", text)
	}
}

// TestSetupSupportsJSONLogFormat は `--log-format=json` 指定時にセクションとストリームが JSON Lines で記録されることを確認する。
func TestSetupSupportsJSONLogFormat(t *testing.T) {
	root := t.TempDir()
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	cli := NewWithDependencies(
		&stdout,
		&stderr,
		root,
		fakeFactory{
			client: fakeClient{
				run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
					if err := os.WriteFile(filepath.Join(root, ".takuya", "check.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
						t.Fatalf("write check.sh: %v", err)
					}
					_, _ = io.WriteString(req.Stdout, "agent stdout\n")
					_, _ = io.WriteString(req.Stderr, "agent stderr\n")
					return agent.Result{}, nil
				},
			},
		},
		fakeRunner{},
		func() time.Time { return time.Unix(650, 0) },
	)

	if err := cli.Run(context.Background(), []string{"setup", "--log-format=json", "ログ確認"}); err != nil {
		t.Fatalf("setup failed: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(root, ".takuya", "output.log"))
	if err != nil {
		t.Fatalf("read output.log: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) < 3 {
		t.Fatalf("expected multiple json log lines, got %d: %s", len(lines), string(data))
	}

	var sawSection bool
	var sawStdout bool
	var sawStderr bool
	for _, line := range lines {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("invalid json log line: %s", line)
		}
		switch entry["type"] {
		case "section":
			sawSection = true
		case "stream":
			if entry["stream"] == "stdout" {
				sawStdout = true
			}
			if entry["stream"] == "stderr" {
				sawStderr = true
			}
		}
	}
	if !sawSection || !sawStdout || !sawStderr {
		t.Fatalf("missing expected json log events: %s", string(data))
	}
}

// TestContinueUsesLastInstructionWhenArgumentOmitted は引数なし continue が前回保存した instruction を再利用することを確認する。
func TestContinueUsesLastInstructionWhenArgumentOmitted(t *testing.T) {
	root := t.TempDir()
	ws := workspace.New(root)
	if err := ws.EnsureDir(); err != nil {
		t.Fatalf("ensure dir: %v", err)
	}
	if err := ws.WriteCheckScript("#!/bin/sh\nexit 0\n"); err != nil {
		t.Fatalf("write check.sh: %v", err)
	}

	cfg := configDefaultForTest(t, ws)
	cfg.LastContinueInstruction = "前回の continue 指示"
	if err := ws.SaveConfig(cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	var prompts []string
	callCount := 0
	repoDirty := false
	cli := NewWithDependencies(
		ioDiscard{},
		ioDiscard{},
		root,
		fakeFactory{
			client: fakeClient{
				run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
					prompts = append(prompts, req.Prompt)
					callCount++
					switch callCount {
					case 1:
						repoDirty = true
						return agent.Result{Response: "updated files"}, nil
					case 2:
						return agent.Result{Response: "saved commit message"}, nil
					default:
						repoDirty = false
						return agent.Result{Response: "no more changes"}, nil
					}
				},
			},
		},
		fakeRunner{
			run: func(ctx context.Context, spec command.Spec) (command.Result, error) {
				switch {
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "rev-parse":
					return command.Result{ExitCode: 0, Stdout: "true\n"}, nil
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "status":
					if repoDirty {
						return command.Result{ExitCode: 0, Stdout: " M file.go\n"}, nil
					}
					return command.Result{ExitCode: 0, Stdout: ""}, nil
				case spec.Name == ws.CheckPath():
					return command.Result{ExitCode: 0, Stdout: "ok"}, nil
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "add":
					return command.Result{ExitCode: 0}, nil
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "commit":
					repoDirty = false
					return command.Result{ExitCode: 0}, nil
				default:
					return command.Result{ExitCode: 0}, nil
				}
			},
		},
		func() time.Time { return time.Unix(800, 0) },
	)

	err := cli.Run(context.Background(), []string{"continue"})
	assertNoDiffExit(t, err)
	if len(prompts) == 0 || !strings.Contains(prompts[0], "前回の continue 指示") {
		t.Fatalf("continue did not use last instruction: %#v", prompts)
	}
}

// TestContinueStartsFreshWhenInstructionChanges は instruction が変わった continue が保存済み resume key を捨てて fresh start することを確認する。
func TestContinueStartsFreshWhenInstructionChanges(t *testing.T) {
	root := t.TempDir()
	ws := workspace.New(root)
	if err := ws.EnsureDir(); err != nil {
		t.Fatalf("ensure dir: %v", err)
	}
	if err := ws.WriteCheckScript("#!/bin/sh\nexit 0\n"); err != nil {
		t.Fatalf("write check.sh: %v", err)
	}

	cfg := configDefaultForTest(t, ws)
	cfg.LastContinueInstruction = "前回の continue 指示"
	if err := cfg.SetResumeKey("codex", "saved-session"); err != nil {
		t.Fatalf("set resume key: %v", err)
	}
	if err := ws.SaveConfig(cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	var resumeKeys []string
	var stdout bytes.Buffer
	callCount := 0
	repoDirty := false
	cli := NewWithDependencies(
		&stdout,
		ioDiscard{},
		root,
		fakeFactory{
			client: fakeClient{
				run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
					resumeKeys = append(resumeKeys, req.ResumeKey)
					callCount++
					switch callCount {
					case 1:
						repoDirty = true
						return agent.Result{Response: "updated files", ResumeKey: "new-session"}, nil
					case 2:
						return agent.Result{Response: "saved commit message", ResumeKey: "new-session"}, nil
					default:
						repoDirty = false
						return agent.Result{Response: "no more changes", ResumeKey: "new-session"}, nil
					}
				},
			},
		},
		fakeRunner{
			run: func(ctx context.Context, spec command.Spec) (command.Result, error) {
				switch {
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "rev-parse":
					return command.Result{ExitCode: 0, Stdout: "true\n"}, nil
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "status":
					if repoDirty {
						return command.Result{ExitCode: 0, Stdout: " M file.go\n"}, nil
					}
					return command.Result{ExitCode: 0, Stdout: ""}, nil
				case spec.Name == ws.CheckPath():
					return command.Result{ExitCode: 0, Stdout: "ok"}, nil
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "add":
					return command.Result{ExitCode: 0}, nil
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "commit":
					repoDirty = false
					return command.Result{ExitCode: 0}, nil
				default:
					return command.Result{ExitCode: 0}, nil
				}
			},
		},
		func() time.Time { return time.Unix(850, 0) },
	)

	err := cli.Run(context.Background(), []string{"continue", "新しい指示"})
	assertNoDiffExit(t, err)
	if len(resumeKeys) < 3 {
		t.Fatalf("expected at least three agent calls, got %d", len(resumeKeys))
	}
	if resumeKeys[0] != "" {
		t.Fatalf("first continue call should fresh start, got resume key %q", resumeKeys[0])
	}
	if resumeKeys[1] != "new-session" {
		t.Fatalf("commit message should reuse new resume key, got %q", resumeKeys[1])
	}
	if !strings.Contains(stdout.String(), "fresh start") {
		t.Fatalf("expected fresh start notice, got %q", stdout.String())
	}
}

// TestContinueReusesResumeKeyWhenInstructionMatches は instruction が同じ continue が保存済み resume key をそのまま使うことを確認する。
func TestContinueReusesResumeKeyWhenInstructionMatches(t *testing.T) {
	root := t.TempDir()
	ws := workspace.New(root)
	if err := ws.EnsureDir(); err != nil {
		t.Fatalf("ensure dir: %v", err)
	}
	if err := ws.WriteCheckScript("#!/bin/sh\nexit 0\n"); err != nil {
		t.Fatalf("write check.sh: %v", err)
	}

	cfg := configDefaultForTest(t, ws)
	cfg.LastContinueInstruction = "同じ指示"
	if err := cfg.SetResumeKey("codex", "saved-session"); err != nil {
		t.Fatalf("set resume key: %v", err)
	}
	if err := ws.SaveConfig(cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	var resumeKeys []string
	callCount := 0
	repoDirty := false
	cli := NewWithDependencies(
		ioDiscard{},
		ioDiscard{},
		root,
		fakeFactory{
			client: fakeClient{
				run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
					resumeKeys = append(resumeKeys, req.ResumeKey)
					callCount++
					switch callCount {
					case 1:
						repoDirty = true
						return agent.Result{Response: "updated files", ResumeKey: "saved-session"}, nil
					case 2:
						return agent.Result{Response: "saved commit message", ResumeKey: "saved-session"}, nil
					default:
						repoDirty = false
						return agent.Result{Response: "no more changes", ResumeKey: "saved-session"}, nil
					}
				},
			},
		},
		fakeRunner{
			run: func(ctx context.Context, spec command.Spec) (command.Result, error) {
				switch {
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "rev-parse":
					return command.Result{ExitCode: 0, Stdout: "true\n"}, nil
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "status":
					if repoDirty {
						return command.Result{ExitCode: 0, Stdout: " M file.go\n"}, nil
					}
					return command.Result{ExitCode: 0, Stdout: ""}, nil
				case spec.Name == ws.CheckPath():
					return command.Result{ExitCode: 0, Stdout: "ok"}, nil
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "add":
					return command.Result{ExitCode: 0}, nil
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "commit":
					repoDirty = false
					return command.Result{ExitCode: 0}, nil
				default:
					return command.Result{ExitCode: 0}, nil
				}
			},
		},
		func() time.Time { return time.Unix(860, 0) },
	)

	err := cli.Run(context.Background(), []string{"continue", "同じ指示"})
	assertNoDiffExit(t, err)
	if len(resumeKeys) == 0 {
		t.Fatal("expected continue to call agent")
	}
	if resumeKeys[0] != "saved-session" {
		t.Fatalf("continue should reuse saved resume key, got %q", resumeKeys[0])
	}
}

// TestContinueAllowsEmptyInstructionWhenNoLastInstructionExists は保存済み指示がなくても continue prompt を組み立てて実行できることを確認する。
func TestContinueAllowsEmptyInstructionWhenNoLastInstructionExists(t *testing.T) {
	root := t.TempDir()
	ws := workspace.New(root)
	if err := ws.EnsureDir(); err != nil {
		t.Fatalf("ensure dir: %v", err)
	}
	if err := ws.WriteCheckScript("#!/bin/sh\nexit 0\n"); err != nil {
		t.Fatalf("write check.sh: %v", err)
	}
	if err := ws.SaveConfig(configDefaultForTest(t, ws)); err != nil {
		t.Fatalf("save config: %v", err)
	}

	var prompts []string
	callCount := 0
	repoDirty := false
	cli := NewWithDependencies(
		ioDiscard{},
		ioDiscard{},
		root,
		fakeFactory{
			client: fakeClient{
				run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
					prompts = append(prompts, req.Prompt)
					callCount++
					switch callCount {
					case 1:
						repoDirty = true
						return agent.Result{Response: "updated files"}, nil
					case 2:
						return agent.Result{Response: "saved commit message"}, nil
					default:
						repoDirty = false
						return agent.Result{Response: "no more changes"}, nil
					}
				},
			},
		},
		fakeRunner{
			run: func(ctx context.Context, spec command.Spec) (command.Result, error) {
				switch {
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "rev-parse":
					return command.Result{ExitCode: 0, Stdout: "true\n"}, nil
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "status":
					if repoDirty {
						return command.Result{ExitCode: 0, Stdout: " M file.go\n"}, nil
					}
					return command.Result{ExitCode: 0, Stdout: ""}, nil
				case spec.Name == ws.CheckPath():
					return command.Result{ExitCode: 0, Stdout: "ok"}, nil
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "add":
					return command.Result{ExitCode: 0}, nil
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "commit":
					repoDirty = false
					return command.Result{ExitCode: 0}, nil
				default:
					return command.Result{ExitCode: 0}, nil
				}
			},
		},
		func() time.Time { return time.Unix(900, 0) },
	)

	err := cli.Run(context.Background(), []string{"continue"})
	assertNoDiffExit(t, err)
	if len(prompts) == 0 {
		t.Fatal("expected continue prompt to be sent")
	}
	if !strings.Contains(prompts[0], "タスク:") {
		t.Fatalf("continue prompt should include task section: %#v", prompts)
	}

	cfg, err := ws.LoadOrDefaultConfig()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.LastContinueInstruction != "" {
		t.Fatalf("last continue instruction should stay empty: %#v", cfg)
	}
}

// TestContinueFailsWhenAIMakesNoDiff は AI 実行後に差分がなければ continue が停止することを確認する。
func TestContinueFailsWhenAIMakesNoDiff(t *testing.T) {
	root := t.TempDir()
	ws := workspace.New(root)
	if err := ws.EnsureDir(); err != nil {
		t.Fatalf("ensure dir: %v", err)
	}
	if err := ws.WriteCheckScript("#!/bin/sh\nexit 0\n"); err != nil {
		t.Fatalf("write check.sh: %v", err)
	}
	if err := ws.SaveConfig(configDefaultForTest(t, ws)); err != nil {
		t.Fatalf("save config: %v", err)
	}

	cli := NewWithDependencies(
		ioDiscard{},
		ioDiscard{},
		root,
		fakeFactory{
			client: fakeClient{
				run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
					return agent.Result{Response: "no changes"}, nil
				},
			},
		},
		fakeRunner{
			run: func(ctx context.Context, spec command.Spec) (command.Result, error) {
				switch {
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "rev-parse":
					return command.Result{ExitCode: 0, Stdout: "true\n"}, nil
				case spec.Name == "git" && len(spec.Args) >= 2 && spec.Args[0] == "status":
					return command.Result{ExitCode: 0, Stdout: ""}, nil
				default:
					return command.Result{ExitCode: 0}, nil
				}
			},
		},
		func() time.Time { return time.Unix(950, 0) },
	)

	err := cli.Run(context.Background(), []string{"continue", "修正して"})
	if err == nil {
		t.Fatal("expected continue to fail")
	}

	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("expected ExitError, got %T", err)
	}
	if exitErr.Message != "AI がコード差分を作成しなかったため停止します。" {
		t.Fatalf("unexpected message: %s", exitErr.Message)
	}
}

type ioDiscard struct{}

// Write は与えられたバイト数だけを消費したことにして捨て、出力先不要のテストを簡潔にする。
func (ioDiscard) Write(p []byte) (int, error) {
	return len(p), nil
}

// configDefaultForTest はテスト失敗時に即座に止めながら、ワークスペース既定設定を読み出す。
func configDefaultForTest(t *testing.T, ws workspace.Workspace) config.Config {
	t.Helper()

	cfg, err := ws.LoadOrDefaultConfig()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	return cfg
}

// assertNoDiffExit は continue が「差分なし」で停止したことを共通の期待値として検証する。
func assertNoDiffExit(t *testing.T, err error) {
	t.Helper()

	if err == nil {
		t.Fatal("expected continue to stop on no diff")
	}

	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("expected ExitError, got %T", err)
	}
	if exitErr.Message != "AI がコード差分を作成しなかったため停止します。" {
		t.Fatalf("unexpected message: %s", exitErr.Message)
	}
}
