package agent

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCodexAppServerClientStreamsResponseAndStoresThreadID は delta 配信された本文が結合され、thread ID が resume key として返ることを確認する。
func TestCodexAppServerClientStreamsResponseAndStoresThreadID(t *testing.T) {
	script := `#!/bin/sh
read -r line || exit 1
printf '%s\n' '{"id":1,"result":{"protocolVersion":2}}'
read -r line || exit 1
read -r line || exit 1
printf '%s\n' '{"method":"thread/started","params":{"thread":{"id":"thread-1"}}}'
printf '%s\n' '{"id":2,"result":{"thread":{"id":"thread-1"}}}'
read -r line || exit 1
printf '%s\n' '{"id":3,"result":{"turn":{"id":"turn-1","status":"inProgress","items":[],"error":null}}}'
printf '%s\n' '{"method":"item/agentMessage/delta","params":{"threadId":"thread-1","turnId":"turn-1","itemId":"item-1","delta":"hello "}}'
printf '%s\n' '{"method":"item/agentMessage/delta","params":{"threadId":"thread-1","turnId":"turn-1","itemId":"item-1","delta":"world"}}'
printf '%s\n' '{"method":"item/completed","params":{"threadId":"thread-1","turnId":"turn-1","item":{"type":"agentMessage","id":"item-1","text":"hello world"}}}'
printf '%s\n' '{"method":"turn/completed","params":{"threadId":"thread-1","turn":{"id":"turn-1","status":"completed","items":[],"error":null}}}'
`

	installFakeCodex(t, script)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	client := newCodexClient()

	result, err := client.Run(context.Background(), Request{
		CWD:    t.TempDir(),
		Prompt: "continue",
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}

	if result.ResumeKey != "thread-1" {
		t.Fatalf("unexpected resume key: %s", result.ResumeKey)
	}
	if result.Response != "hello world" {
		t.Fatalf("unexpected response: %q", result.Response)
	}
	if stdout.String() != "hello world" {
		t.Fatalf("unexpected streamed stdout: %q", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr: %q", stderr.String())
	}
}

// TestCodexAppServerClientFailsOnInteractiveRequest は未対応の対話要求を受けたときに即座にエラー化することを確認する。
func TestCodexAppServerClientFailsOnInteractiveRequest(t *testing.T) {
	script := `#!/bin/sh
read -r line || exit 1
printf '%s\n' '{"id":1,"result":{"protocolVersion":2}}'
read -r line || exit 1
read -r line || exit 1
printf '%s\n' '{"id":2,"result":{"thread":{"id":"thread-2"}}}'
read -r line || exit 1
printf '%s\n' '{"id":3,"result":{"turn":{"id":"turn-2","status":"inProgress","items":[],"error":null}}}'
printf '%s\n' '{"id":"req-1","method":"item/tool/requestUserInput","params":{"question":"need input"}}'
`

	installFakeCodex(t, script)

	client := newCodexClient()
	_, err := client.Run(context.Background(), Request{
		CWD:    t.TempDir(),
		Prompt: "continue",
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "未対応のクライアント応答を要求しました") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestCodexAppServerClientMapsRateLimitFailures は rate limit 由来の失敗が RateLimitError に変換されることを確認する。
func TestCodexAppServerClientMapsRateLimitFailures(t *testing.T) {
	script := `#!/bin/sh
read -r line || exit 1
printf '%s\n' '{"id":1,"result":{"protocolVersion":2}}'
read -r line || exit 1
read -r line || exit 1
printf '%s\n' '{"id":2,"result":{"thread":{"id":"thread-3"}}}'
read -r line || exit 1
printf '%s\n' '{"id":3,"result":{"turn":{"id":"turn-3","status":"inProgress","items":[],"error":null}}}'
printf '%s\n' '{"method":"error","params":{"error":{"message":"rate limit reached","additionalDetails":null},"willRetry":false,"threadId":"thread-3","turnId":"turn-3"}}'
printf '%s\n' '{"method":"turn/completed","params":{"threadId":"thread-3","turn":{"id":"turn-3","status":"failed","items":[],"error":{"message":"rate limit reached","additionalDetails":null}}}}'
`

	installFakeCodex(t, script)

	client := newCodexClient()
	_, err := client.Run(context.Background(), Request{
		CWD:    t.TempDir(),
		Prompt: "continue",
	})
	if err == nil {
		t.Fatal("expected error")
	}

	var rateLimitErr *RateLimitError
	if !errors.As(err, &rateLimitErr) {
		t.Fatalf("expected RateLimitError, got %T (%v)", err, err)
	}
	if rateLimitErr.Provider != "codex" {
		t.Fatalf("unexpected provider: %s", rateLimitErr.Provider)
	}
}

// TestCodexAppServerClientShowsProgressAndTimesOutWhenNoFramesArrive は応答停止時に進捗表示を出しつつタイムアウトすることを確認する。
func TestCodexAppServerClientShowsProgressAndTimesOutWhenNoFramesArrive(t *testing.T) {
	script := `#!/bin/sh
read -r line || exit 1
printf '%s\n' '{"id":1,"result":{"protocolVersion":2}}'
read -r line || exit 1
read -r line || exit 1
printf '%s\n' '{"id":2,"result":{"thread":{"id":"thread-timeout"}}}'
read -r line || exit 1
printf '%s\n' '{"id":3,"result":{"turn":{"id":"turn-timeout","status":"inProgress","items":[],"error":null}}}'
sleep 1
`

	installFakeCodex(t, script)

	var stderr bytes.Buffer
	client := &codexAppServerClient{
		progressInterval:  20 * time.Millisecond,
		inactivityTimeout: 600 * time.Millisecond,
	}

	_, err := client.Run(context.Background(), Request{
		CWD:    t.TempDir(),
		Prompt: "continue",
		Stderr: &stderr,
	})
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if !strings.Contains(err.Error(), "turn 完了通知") || !strings.Contains(err.Error(), "応答がないため停止しました") {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(stderr.String(), "codex app-server の turn 完了通知 を待っています") {
		t.Fatalf("expected progress output, got %q", stderr.String())
	}
}

// TestCodexAppServerClientDoesNotHangWhenDescendantKeepsStderrOpen は子プロセスが stderr を握ったままでも後処理で固まらないことを確認する。
func TestCodexAppServerClientDoesNotHangWhenDescendantKeepsStderrOpen(t *testing.T) {
	script := `#!/bin/sh
read -r line || exit 1
printf '%s\n' '{"id":1,"result":{"protocolVersion":2}}'
read -r line || exit 1
read -r line || exit 1
printf '%s\n' '{"id":2,"result":{"thread":{"id":"thread-cleanup"}}}'
read -r line || exit 1
printf '%s\n' '{"id":3,"result":{"turn":{"id":"turn-cleanup","status":"inProgress","items":[],"error":null}}}'
printf '%s\n' '{"method":"item/completed","params":{"threadId":"thread-cleanup","turnId":"turn-cleanup","item":{"type":"agentMessage","id":"item-cleanup","text":"done"}}}'
printf '%s\n' '{"method":"turn/completed","params":{"threadId":"thread-cleanup","turn":{"id":"turn-cleanup","status":"completed","items":[],"error":null}}}'
sleep 1 >/dev/null &
exit 0
`

	installFakeCodex(t, script)

	client := &codexAppServerClient{
		shutdownTimeout: 50 * time.Millisecond,
	}

	started := time.Now()
	result, err := client.Run(context.Background(), Request{
		CWD:    t.TempDir(),
		Prompt: "continue",
	})
	elapsed := time.Since(started)

	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if result.Response != "done" {
		t.Fatalf("unexpected response: %q", result.Response)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("cleanup took too long: %s", elapsed)
	}
}

// installFakeCodex はテスト用シェルスクリプトを `codex` 実行ファイルとして PATH の先頭へ差し込む。
func installFakeCodex(t *testing.T, script string) {
	t.Helper()

	dir := t.TempDir()
	path := filepath.Join(dir, "codex")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake codex: %v", err)
	}

	oldPath := os.Getenv("PATH")
	if oldPath == "" {
		t.Setenv("PATH", dir)
		return
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+oldPath)
}
