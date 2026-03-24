package app

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

const (
	logFormatText = "text"
	logFormatJSON = "json"
)

type operationLog struct {
	file   *os.File
	format string
	now    func() time.Time
	mu     sync.Mutex
}

type operationLogEvent struct {
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
	Stream    string `json:"stream,omitempty"`
	Title     string `json:"title,omitempty"`
	Body      string `json:"body,omitempty"`
	Text      string `json:"text,omitempty"`
}

type operationLogStreamWriter struct {
	log    *operationLog
	stream string
}

// newOperationLog は text/json の両形式に対応した操作ログライタを作成する。
func newOperationLog(file *os.File, format string, now func() time.Time) (*operationLog, error) {
	if !isSupportedLogFormat(format) {
		return nil, fmt.Errorf("現在サポートしている --log-format は text または json のみです")
	}
	return &operationLog{
		file:   file,
		format: format,
		now:    now,
	}, nil
}

// isSupportedLogFormat は現在実装されているログ形式かどうかを判定する。
func isSupportedLogFormat(format string) bool {
	return format == logFormatText || format == logFormatJSON
}

// Close はログファイルが開かれている場合だけ安全に閉じる。
func (l *operationLog) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	return l.file.Close()
}

// StreamWriter は stdout / stderr をログへ複製するための io.Writer を返す。
func (l *operationLog) StreamWriter(stream string) io.Writer {
	return operationLogStreamWriter{log: l, stream: stream}
}

// WriteSection はプロンプトやコマンド境界を示すセクション見出しをログ形式に応じて書き込む。
func (l *operationLog) WriteSection(title string, body string) {
	if l == nil {
		return
	}

	if l.format == logFormatJSON {
		l.writeJSON(operationLogEvent{
			Timestamp: l.now().Format(time.RFC3339),
			Type:      "section",
			Title:     title,
			Body:      body,
		})
		return
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	_, _ = fmt.Fprintf(l.file, "\n[%s] %s\n", l.now().Format(time.RFC3339), title)
	if body != "" {
		_, _ = fmt.Fprintf(l.file, "%s\n", body)
	}
}

// Write はストリーム出力を現在のログ形式に合わせて追記する io.Writer 実装を提供する。
func (w operationLogStreamWriter) Write(p []byte) (int, error) {
	if w.log == nil || len(p) == 0 {
		return len(p), nil
	}

	text := string(p)
	if w.log.format == logFormatJSON {
		w.log.writeJSON(operationLogEvent{
			Timestamp: w.log.now().Format(time.RFC3339),
			Type:      "stream",
			Stream:    w.stream,
			Text:      text,
		})
		return len(p), nil
	}

	w.log.mu.Lock()
	defer w.log.mu.Unlock()
	_, _ = io.WriteString(w.log.file, text)
	return len(p), nil
}

// writeJSON は 1 イベントを 1 行 JSON として安全に追記する。
func (l *operationLog) writeJSON(event operationLogEvent) {
	l.mu.Lock()
	defer l.mu.Unlock()

	data, err := json.Marshal(event)
	if err != nil {
		return
	}
	_, _ = l.file.Write(data)
	_, _ = l.file.Write([]byte("\n"))
}
