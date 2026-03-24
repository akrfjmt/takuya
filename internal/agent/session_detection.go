package agent

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type fileEntry struct {
	path    string
	modTime time.Time
}

type codexSessionMetaLine struct {
	Type    string `json:"type"`
	Payload struct {
		ID  string `json:"id"`
		CWD string `json:"cwd"`
	} `json:"payload"`
}

type codexSessionMeta struct {
	ID  string
	CWD string
}

type claudeHistoryLine struct {
	Project   string `json:"project"`
	SessionID string `json:"sessionId"`
	Timestamp int64  `json:"timestamp"`
}

type geminiSessionFile struct {
	SessionID string `json:"sessionId"`
}

// recentFiles は指定ディレクトリ以下から suffix に一致し、startedAt 付近に更新されたファイルを新しい順で返す。
func recentFiles(root string, suffix string, startedAt time.Time) ([]fileEntry, error) {
	var files []fileEntry
	cutoff := startedAt.Add(-1 * time.Minute)

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(path, suffix) {
			return nil
		}

		info, statErr := d.Info()
		if statErr != nil {
			return nil
		}
		if info.ModTime().Before(cutoff) {
			return nil
		}

		files = append(files, fileEntry{
			path:    path,
			modTime: info.ModTime(),
		})
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	sort.Slice(files, func(i int, j int) bool {
		return files[i].modTime.After(files[j].modTime)
	})
	return files, nil
}

// readCodexSessionMeta は Codex の session_meta 行だけを読み取り、thread 再開に必要な ID と CWD を取り出す。
func readCodexSessionMeta(path string) (codexSessionMeta, error) {
	file, err := os.Open(path)
	if err != nil {
		return codexSessionMeta{}, err
	}
	defer file.Close()

	reader := bufio.NewReader(file)
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return codexSessionMeta{}, err
	}

	var payload codexSessionMetaLine
	if err := json.Unmarshal([]byte(line), &payload); err != nil {
		return codexSessionMeta{}, err
	}
	if payload.Type != "session_meta" {
		return codexSessionMeta{}, fmt.Errorf("unexpected session meta line")
	}

	return codexSessionMeta{
		ID:  payload.Payload.ID,
		CWD: payload.Payload.CWD,
	}, nil
}

// readClaudeSessionID は history.jsonl から対象ワークスペースの最新 session ID を見つけて返す。
func readClaudeSessionID(path string, cwd string, startedAt time.Time) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	defer file.Close()

	var latest claudeHistoryLine
	cutoff := startedAt.Add(-1 * time.Minute).UnixMilli()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Bytes()
		var entry claudeHistoryLine
		if err := json.Unmarshal(line, &entry); err != nil {
			continue
		}
		if entry.Project != cwd || entry.SessionID == "" || entry.Timestamp < cutoff {
			continue
		}
		if entry.Timestamp >= latest.Timestamp {
			latest = entry
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}

	return latest.SessionID, nil
}

// readGeminiSessionID は Gemini の一時保存ディレクトリをたどり、対象プロジェクトに結び付いた最新 session ID を返す。
func readGeminiSessionID(root string, cwd string, startedAt time.Time) (string, error) {
	projectDirs, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}

	for _, dir := range projectDirs {
		if !dir.IsDir() {
			continue
		}

		projectRootFile := filepath.Join(root, dir.Name(), ".project_root")
		data, err := os.ReadFile(projectRootFile)
		if err != nil {
			continue
		}
		if strings.TrimSpace(string(data)) != cwd {
			continue
		}

		files, err := recentFiles(filepath.Join(root, dir.Name(), "chats"), ".json", startedAt)
		if err != nil {
			return "", err
		}
		for _, file := range files {
			data, err := os.ReadFile(file.path)
			if err != nil {
				continue
			}

			var session geminiSessionFile
			if err := json.Unmarshal(data, &session); err != nil {
				continue
			}
			if session.SessionID != "" {
				return session.SessionID, nil
			}
		}
	}

	return "", nil
}
