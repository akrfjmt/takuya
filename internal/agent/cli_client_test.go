package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"takuya/internal/command"
)

type fakeRunner struct {
	run func(ctx context.Context, spec command.Spec) (command.Result, error)
}

// Run はテストごとに差し替えた関数をそのまま Runner インターフェース越しに呼び出す。
func (f fakeRunner) Run(ctx context.Context, spec command.Spec) (command.Result, error) {
	return f.run(ctx, spec)
}

// TestBuildCodexSpecWithoutResumeUsesCwdFlag は新規実行時に `-C` とレスポンス保存先が引数へ含まれることを確認する。
func TestBuildCodexSpecWithoutResumeUsesCwdFlag(t *testing.T) {
	spec := buildCodexSpec(Request{
		CWD:    "/repo",
		Prompt: "do work",
	}, "/tmp/last.txt")

	want := []string{"exec", "--full-auto", "-C", "/repo", "-o", "/tmp/last.txt", "do work"}
	if strings.Join(spec.Args, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("unexpected args: %#v", spec.Args)
	}
}

// TestBuildCodexSpecWithResumeOmitsCwdFlag は resume 実行時に `codex exec resume` 形式へ切り替わることを確認する。
func TestBuildCodexSpecWithResumeOmitsCwdFlag(t *testing.T) {
	spec := buildCodexSpec(Request{
		CWD:       "/repo",
		Prompt:    "continue work",
		ResumeKey: "session-123",
	}, "/tmp/last.txt")

	want := []string{"exec", "resume", "--full-auto", "-o", "/tmp/last.txt", "session-123", "continue work"}
	if strings.Join(spec.Args, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("unexpected args: %#v", spec.Args)
	}
}

// TestCLIClientIncludesCommandOutputOnFailure は CLI 失敗時に provider 名と元のコマンド出力がエラーへ残ることを確認する。
func TestCLIClientIncludesCommandOutputOnFailure(t *testing.T) {
	client := &cliClient{
		provider: "codex",
		runner: fakeRunner{
			run: func(ctx context.Context, spec command.Spec) (command.Result, error) {
				result := command.Result{
					ExitCode: 2,
					Stderr:   "unexpected argument '-C' found",
				}
				return result, &command.ExitError{Spec: spec, Result: result, Err: errors.New("exit")}
			},
		},
		buildSpec: func(req Request, responseFile string) command.Spec {
			return command.Spec{Name: "codex"}
		},
	}

	_, err := client.Run(context.Background(), Request{CWD: "/repo", Prompt: "continue"})
	if err == nil {
		t.Fatal("expected error")
	}

	got := err.Error()
	if !strings.Contains(got, "codex の実行に失敗しました") {
		t.Fatalf("missing provider context: %s", got)
	}
	if !strings.Contains(got, "unexpected argument '-C' found") {
		t.Fatalf("missing command output: %s", got)
	}
}
