package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestReadClaudeSessionID は対象プロジェクトかつ最新時刻の session ID が選ばれることを確認する。
func TestReadClaudeSessionID(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "history.jsonl")
	content := `{"project":"/repo","sessionId":"old","timestamp":1000}
{"project":"/other","sessionId":"skip","timestamp":3000}
{"project":"/repo","sessionId":"new","timestamp":4000}
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write history: %v", err)
	}

	got, err := readClaudeSessionID(path, "/repo", time.UnixMilli(1500))
	if err != nil {
		t.Fatalf("readClaudeSessionID: %v", err)
	}
	if got != "new" {
		t.Fatalf("unexpected session id: %s", got)
	}
}

// TestReadGeminiSessionID は project_root が一致する Gemini チャットから session ID を取得できることを確認する。
func TestReadGeminiSessionID(t *testing.T) {
	root := t.TempDir()
	projectDir := filepath.Join(root, "repo")
	chatsDir := filepath.Join(projectDir, "chats")

	if err := os.MkdirAll(chatsDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, ".project_root"), []byte("/repo\n"), 0o644); err != nil {
		t.Fatalf("write project root: %v", err)
	}
	sessionPath := filepath.Join(chatsDir, "session-1.json")
	if err := os.WriteFile(sessionPath, []byte(`{"sessionId":"gem-session-1"}`), 0o644); err != nil {
		t.Fatalf("write session: %v", err)
	}
	now := time.Now()
	if err := os.Chtimes(sessionPath, now, now); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	got, err := readGeminiSessionID(root, "/repo", now.Add(-1*time.Second))
	if err != nil {
		t.Fatalf("readGeminiSessionID: %v", err)
	}
	if got != "gem-session-1" {
		t.Fatalf("unexpected session id: %s", got)
	}
}
