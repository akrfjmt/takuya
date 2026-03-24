package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"takuya/internal/version"
)

const (
	defaultCodexProgressInterval  = 20 * time.Second
	defaultCodexInactivityTimeout = 5 * time.Minute
	defaultCodexShutdownTimeout   = 2 * time.Second
)

type codexAppServerClient struct {
	progressInterval  time.Duration
	inactivityTimeout time.Duration
	shutdownTimeout   time.Duration
}

type rpcFrame struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type codexInitializeParams struct {
	ClientInfo   codexClientInfo   `json:"clientInfo"`
	Capabilities codexCapabilities `json:"capabilities"`
}

type codexClientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type codexCapabilities struct {
	ExperimentalAPI bool `json:"experimentalApi"`
}

type codexThreadStartParams struct {
	CWD                    string `json:"cwd"`
	ApprovalPolicy         string `json:"approvalPolicy"`
	Sandbox                string `json:"sandbox"`
	PersistExtendedHistory bool   `json:"persistExtendedHistory"`
}

type codexThreadResumeParams struct {
	ThreadID               string `json:"threadId"`
	CWD                    string `json:"cwd"`
	ApprovalPolicy         string `json:"approvalPolicy"`
	PersistExtendedHistory bool   `json:"persistExtendedHistory"`
}

type codexTurnStartParams struct {
	ThreadID       string           `json:"threadId"`
	CWD            string           `json:"cwd"`
	ApprovalPolicy string           `json:"approvalPolicy"`
	Input          []codexTurnInput `json:"input"`
}

type codexTurnInput struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type codexThreadResponse struct {
	Thread struct {
		ID string `json:"id"`
	} `json:"thread"`
}

type codexAgentDelta struct {
	ItemID string `json:"itemId"`
	Delta  string `json:"delta"`
}

type codexItemCompleted struct {
	Item struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Text string `json:"text"`
	} `json:"item"`
}

type codexTurnCompleted struct {
	Turn codexTurn `json:"turn"`
}

type codexTurn struct {
	ID     string          `json:"id"`
	Status string          `json:"status"`
	Error  *codexTurnError `json:"error"`
}

type codexTurnError struct {
	Message           string  `json:"message"`
	AdditionalDetails *string `json:"additionalDetails"`
}

type codexErrorNotification struct {
	Error     codexTurnError `json:"error"`
	WillRetry bool           `json:"willRetry"`
}

type codexRealtimeErrorNotification struct {
	Message string `json:"message"`
}

type codexSessionState struct {
	stdout         io.Writer
	stderr         io.Writer
	stderrBuffer   bytes.Buffer
	stderrMu       sync.Mutex
	response       strings.Builder
	threadID       string
	turnStatus     string
	turnError      string
	turnCompleted  bool
	streamedItemID map[string]struct{}
}

type rpcWaitOptions struct {
	label             string
	progressWriter    io.Writer
	progressInterval  time.Duration
	inactivityTimeout time.Duration
}

// newCodexClient は Codex app-server と JSON-RPC で会話するクライアントを既定タイムアウト付きで返す。
func newCodexClient() Client {
	return &codexAppServerClient{
		progressInterval:  defaultCodexProgressInterval,
		inactivityTimeout: defaultCodexInactivityTimeout,
	}
}

// Run は codex app-server を起動し、thread の開始または再開、turn 実行、ストリーム出力の収集までを管理する。
func (c *codexAppServerClient) Run(ctx context.Context, req Request) (Result, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	cmd := exec.CommandContext(ctx, "codex", "app-server", "--listen", "stdio://")
	cmd.Dir = req.CWD
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return Result{}, fmt.Errorf("codex app-server の標準入力を準備できません: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Result{}, fmt.Errorf("codex app-server の標準出力を準備できません: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return Result{}, fmt.Errorf("codex app-server の標準エラー出力を準備できません: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return Result{}, fmt.Errorf("codex app-server を起動できません: %w", err)
	}

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	state := codexSessionState{
		stdout:         req.Stdout,
		stderr:         req.Stderr,
		streamedItemID: map[string]struct{}{},
	}

	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		_, _ = io.Copy(optionalMultiWriter(req.Stderr, bufferWriter{state: &state}), stderr)
	}()
	defer func() {
		_ = stdin.Close()
		cancel()
		shutdownTimeout := c.waitShutdownTimeout()
		if !waitForProcessExit(waitCh, shutdownTimeout) {
			writeCleanupNotice(req.Stderr, "codex app-server の終了待ちが長引いているため、強制終了します。")
			killProcessGroup(cmd)
			_ = waitForProcessExit(waitCh, shutdownTimeout)
		}
		_ = stdout.Close()
		_ = stderr.Close()
		if !waitForChannelClose(stderrDone, shutdownTimeout) {
			writeCleanupNotice(req.Stderr, "codex app-server の後処理が長引いているため、ログ読み取り待ちを打ち切ります。")
		}
	}()

	frames := make(chan rpcFrame, 32)
	frameErrCh := make(chan error, 1)
	go decodeRPCFrames(stdout, frames, frameErrCh)

	encoder := json.NewEncoder(stdin)
	requestID := 0
	waitOptions := rpcWaitOptions{
		progressWriter:    req.Stderr,
		progressInterval:  c.waitProgressInterval(),
		inactivityTimeout: c.waitInactivityTimeout(),
	}

	nextID := func() int {
		requestID++
		return requestID
	}

	initializeID := nextID()
	if err := sendRPCFrame(encoder, rpcFrame{
		ID:     mustMarshalJSON(initializeID),
		Method: "initialize",
		Params: mustMarshalJSON(codexInitializeParams{
			ClientInfo: codexClientInfo{
				Name:    "takuya",
				Version: version.Current,
			},
			Capabilities: codexCapabilities{
				ExperimentalAPI: true,
			},
		}),
	}); err != nil {
		return Result{}, fmt.Errorf("codex app-server に initialize を送信できません: %w", err)
	}
	if _, err := waitForResponse(ctx, frames, frameErrCh, &state, initializeID, withWaitLabel(waitOptions, "initialize 応答")); err != nil {
		return Result{}, classifyCodexError(err, &state)
	}

	if err := sendRPCFrame(encoder, rpcFrame{
		Method: "initialized",
	}); err != nil {
		return Result{}, fmt.Errorf("codex app-server に initialized を送信できません: %w", err)
	}

	threadID := req.ResumeKey
	threadRequestID := nextID()
	if threadID != "" {
		if err := sendRPCFrame(encoder, rpcFrame{
			ID:     mustMarshalJSON(threadRequestID),
			Method: "thread/resume",
			Params: mustMarshalJSON(codexThreadResumeParams{
				ThreadID:               threadID,
				CWD:                    req.CWD,
				ApprovalPolicy:         "never",
				PersistExtendedHistory: true,
			}),
		}); err != nil {
			return Result{}, fmt.Errorf("codex app-server に thread/resume を送信できません: %w", err)
		}
	} else {
		if err := sendRPCFrame(encoder, rpcFrame{
			ID:     mustMarshalJSON(threadRequestID),
			Method: "thread/start",
			Params: mustMarshalJSON(codexThreadStartParams{
				CWD:                    req.CWD,
				ApprovalPolicy:         "never",
				Sandbox:                "workspace-write",
				PersistExtendedHistory: true,
			}),
		}); err != nil {
			return Result{}, fmt.Errorf("codex app-server に thread/start を送信できません: %w", err)
		}
	}

	threadResult, err := waitForResponse(ctx, frames, frameErrCh, &state, threadRequestID, withWaitLabel(waitOptions, "thread 応答"))
	if err != nil {
		return Result{}, classifyCodexError(err, &state)
	}
	threadID, err = parseThreadID(threadResult)
	if err != nil {
		return Result{}, err
	}
	state.threadID = threadID

	turnStartID := nextID()
	if err := sendRPCFrame(encoder, rpcFrame{
		ID:     mustMarshalJSON(turnStartID),
		Method: "turn/start",
		Params: mustMarshalJSON(codexTurnStartParams{
			ThreadID:       threadID,
			CWD:            req.CWD,
			ApprovalPolicy: "never",
			Input: []codexTurnInput{
				{
					Type: "text",
					Text: req.Prompt,
				},
			},
		}),
	}); err != nil {
		return Result{}, fmt.Errorf("codex app-server に turn/start を送信できません: %w", err)
	}

	if _, err := waitForResponse(ctx, frames, frameErrCh, &state, turnStartID, withWaitLabel(waitOptions, "turn/start 応答")); err != nil {
		return Result{}, classifyCodexError(err, &state)
	}

	if !state.turnCompleted {
		if err := waitForTurnCompletion(ctx, frames, frameErrCh, &state, withWaitLabel(waitOptions, "turn 完了通知")); err != nil {
			return Result{}, classifyCodexError(err, &state)
		}
	}

	if state.turnStatus == "failed" {
		if looksRateLimited(state.turnError + "\n" + state.stderrText()) {
			return Result{}, &RateLimitError{Provider: "codex"}
		}
		message := strings.TrimSpace(state.turnError)
		if message == "" {
			message = "codex app-server の turn が失敗しました。"
		}
		return Result{}, fmt.Errorf("codex app-server の turn が失敗しました: %s", message)
	}
	if state.turnStatus == "interrupted" {
		message := strings.TrimSpace(state.turnError)
		if message == "" {
			message = "codex app-server の turn が中断されました。"
		}
		return Result{}, fmt.Errorf("codex app-server の turn が中断されました: %s", message)
	}

	return Result{
		Response:  strings.TrimSpace(state.response.String()),
		ResumeKey: threadID,
	}, nil
}

// waitProgressInterval は進捗メッセージの出力間隔を返し、未設定時は既定値へフォールバックする。
func (c *codexAppServerClient) waitProgressInterval() time.Duration {
	if c.progressInterval > 0 {
		return c.progressInterval
	}
	return defaultCodexProgressInterval
}

// waitInactivityTimeout はフレーム未着タイムアウトを返し、未設定時は既定値へフォールバックする。
func (c *codexAppServerClient) waitInactivityTimeout() time.Duration {
	if c.inactivityTimeout > 0 {
		return c.inactivityTimeout
	}
	return defaultCodexInactivityTimeout
}

// waitShutdownTimeout は app-server 終了待ちの上限時間を返し、未設定時は既定値へフォールバックする。
func (c *codexAppServerClient) waitShutdownTimeout() time.Duration {
	if c.shutdownTimeout > 0 {
		return c.shutdownTimeout
	}
	return defaultCodexShutdownTimeout
}

// decodeRPCFrames は標準出力から JSON-RPC フレームを連続で読み取り、EOF またはエラーを errCh に通知する。
func decodeRPCFrames(r io.Reader, frames chan<- rpcFrame, errCh chan<- error) {
	defer close(frames)

	decoder := json.NewDecoder(r)
	for {
		var frame rpcFrame
		if err := decoder.Decode(&frame); err != nil {
			if errors.Is(err, io.EOF) {
				errCh <- nil
				return
			}
			errCh <- err
			return
		}
		frames <- frame
	}
}

// sendRPCFrame は 1 件の JSON-RPC フレームをエンコードして app-server に送信する。
func sendRPCFrame(encoder *json.Encoder, frame rpcFrame) error {
	return encoder.Encode(frame)
}

// waitForResponse は指定 request ID の応答を待ちながら通知フレームを処理し、対応する result を返す。
func waitForResponse(
	ctx context.Context,
	frames <-chan rpcFrame,
	frameErrCh <-chan error,
	state *codexSessionState,
	expectedID int,
	options rpcWaitOptions,
) (json.RawMessage, error) {
	for {
		frame, err := nextRPCFrame(ctx, frames, frameErrCh, options)
		if err != nil {
			return nil, fmt.Errorf("codex app-server から %s を受け取れませんでした: %w", options.label, err)
		}

		if len(frame.ID) > 0 && frame.Method != "" {
			return nil, fmt.Errorf("codex app-server が未対応のクライアント応答を要求しました: %s", frame.Method)
		}
		if len(frame.ID) > 0 {
			if !rpcIDMatches(frame.ID, expectedID) {
				return nil, fmt.Errorf("codex app-server から想定外の応答を受け取りました: id=%s", string(frame.ID))
			}
			if frame.Error != nil {
				return nil, fmt.Errorf("%s: %s", options.label, formatRPCError(frame.Error))
			}
			return frame.Result, nil
		}
		if err := handleNotification(state, frame); err != nil {
			return nil, err
		}
	}
}

// waitForTurnCompletion は turn/completed 通知が届くまで通知フレームを処理し続ける。
func waitForTurnCompletion(
	ctx context.Context,
	frames <-chan rpcFrame,
	frameErrCh <-chan error,
	state *codexSessionState,
	options rpcWaitOptions,
) error {
	for !state.turnCompleted {
		frame, err := nextRPCFrame(ctx, frames, frameErrCh, options)
		if err != nil {
			return fmt.Errorf("codex app-server から %s を受け取れませんでした: %w", options.label, err)
		}
		if len(frame.ID) > 0 && frame.Method != "" {
			return fmt.Errorf("codex app-server が未対応のクライアント応答を要求しました: %s", frame.Method)
		}
		if len(frame.ID) > 0 {
			continue
		}
		if err := handleNotification(state, frame); err != nil {
			return err
		}
	}
	return nil
}

// nextRPCFrame は次の JSON-RPC フレームを待ち受け、進捗表示と無通信タイムアウトも同時に扱う。
func nextRPCFrame(ctx context.Context, frames <-chan rpcFrame, frameErrCh <-chan error, options rpcWaitOptions) (rpcFrame, error) {
	started := time.Now()

	var progressTicker *time.Ticker
	var progressCh <-chan time.Time
	if options.progressWriter != nil && options.progressInterval > 0 {
		progressTicker = time.NewTicker(options.progressInterval)
		progressCh = progressTicker.C
		defer progressTicker.Stop()
	}

	var timeoutTimer *time.Timer
	var timeoutCh <-chan time.Time
	if options.inactivityTimeout > 0 {
		timeoutTimer = time.NewTimer(options.inactivityTimeout)
		timeoutCh = timeoutTimer.C
		defer timeoutTimer.Stop()
	}

	for {
		select {
		case <-ctx.Done():
			return rpcFrame{}, ctx.Err()
		case err := <-frameErrCh:
			if err != nil {
				return rpcFrame{}, err
			}
			select {
			case frame, ok := <-frames:
				if ok {
					return frame, nil
				}
				return rpcFrame{}, io.EOF
			default:
				return rpcFrame{}, io.EOF
			}
		case frame, ok := <-frames:
			if !ok {
				select {
				case err := <-frameErrCh:
					if err != nil {
						return rpcFrame{}, err
					}
				default:
				}
				return rpcFrame{}, io.EOF
			}
			return frame, nil
		case <-progressCh:
			_, _ = fmt.Fprintf(
				options.progressWriter,
				"codex app-server の %s を待っています... %s経過\n",
				options.label,
				roundElapsed(time.Since(started)),
			)
		case <-timeoutCh:
			return rpcFrame{}, fmt.Errorf(
				"codex app-server の %s を %s 待っても応答がないため停止しました",
				options.label,
				options.inactivityTimeout,
			)
		}
	}
}

// withWaitLabel は待機中メッセージに使うラベルだけを差し替えた rpcWaitOptions を返す。
func withWaitLabel(options rpcWaitOptions, label string) rpcWaitOptions {
	options.label = label
	return options
}

// waitForProcessExit は app-server の終了を timeout 付きで待ち、待ち切れたかどうかを返す。
func waitForProcessExit(waitCh <-chan error, timeout time.Duration) bool {
	if timeout <= 0 {
		<-waitCh
		return true
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-waitCh:
		return true
	case <-timer.C:
		return false
	}
}

// waitForChannelClose は補助 goroutine の終了通知を timeout 付きで待ち、待ち切れたかどうかを返す。
func waitForChannelClose(done <-chan struct{}, timeout time.Duration) bool {
	if timeout <= 0 {
		<-done
		return true
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// killProcessGroup は app-server のプロセスグループ全体を強制終了し、子プロセスの取り残しを防ぐ。
func killProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Process.Kill()
}

// writeCleanupNotice は終了処理が長引いたときだけ、利用者向けの注意書きを改行付きで出力する。
func writeCleanupNotice(w io.Writer, message string) {
	if w == nil || strings.TrimSpace(message) == "" {
		return
	}
	_, _ = io.WriteString(w, message)
	if !strings.HasSuffix(message, "\n") {
		_, _ = io.WriteString(w, "\n")
	}
}

// roundElapsed は短時間は 100 ミリ秒単位、長時間は 1 秒単位で丸めて進捗表示を読みやすくする。
func roundElapsed(d time.Duration) time.Duration {
	if d < time.Second {
		return d.Truncate(100 * time.Millisecond)
	}
	return d.Round(time.Second)
}

// handleNotification は Codex からの通知フレームを解釈し、応答本文や stderr、turn 状態を更新する。
func handleNotification(state *codexSessionState, frame rpcFrame) error {
	switch frame.Method {
	case "", "thread/started", "thread/status/changed", "turn/started", "item/started":
		return nil
	case "item/agentMessage/delta":
		var delta codexAgentDelta
		if err := json.Unmarshal(frame.Params, &delta); err != nil {
			return fmt.Errorf("codex app-server の agentMessage delta を解釈できません: %w", err)
		}
		state.streamedItemID[delta.ItemID] = struct{}{}
		writeAgentText(state, delta.Delta)
		return nil
	case "item/completed":
		var item codexItemCompleted
		if err := json.Unmarshal(frame.Params, &item); err != nil {
			return fmt.Errorf("codex app-server の item/completed を解釈できません: %w", err)
		}
		if item.Item.Type != "agentMessage" {
			return nil
		}
		if _, seen := state.streamedItemID[item.Item.ID]; seen {
			return nil
		}
		writeAgentText(state, item.Item.Text)
		return nil
	case "turn/completed":
		var completed codexTurnCompleted
		if err := json.Unmarshal(frame.Params, &completed); err != nil {
			return fmt.Errorf("codex app-server の turn/completed を解釈できません: %w", err)
		}
		state.turnCompleted = true
		state.turnStatus = completed.Turn.Status
		state.turnError = formatTurnError(completed.Turn.Error)
		return nil
	case "error":
		var notification codexErrorNotification
		if err := json.Unmarshal(frame.Params, &notification); err != nil {
			return fmt.Errorf("codex app-server の error 通知を解釈できません: %w", err)
		}
		message := formatTurnError(&notification.Error)
		writeStderr(state, message)
		if !notification.WillRetry && state.turnError == "" {
			state.turnError = message
		}
		return nil
	case "thread/realtimeError":
		var notification codexRealtimeErrorNotification
		if err := json.Unmarshal(frame.Params, &notification); err != nil {
			return fmt.Errorf("codex app-server の realtime error 通知を解釈できません: %w", err)
		}
		writeStderr(state, strings.TrimSpace(notification.Message))
		return nil
	default:
		return nil
	}
}

// parseThreadID は thread/start または thread/resume の応答から thread ID を取り出して検証する。
func parseThreadID(data json.RawMessage) (string, error) {
	var response codexThreadResponse
	if err := json.Unmarshal(data, &response); err != nil {
		return "", fmt.Errorf("codex app-server の thread 応答を解釈できません: %w", err)
	}
	if strings.TrimSpace(response.Thread.ID) == "" {
		return "", fmt.Errorf("codex app-server の thread 応答に thread id がありません")
	}
	return response.Thread.ID, nil
}

// rpcIDMatches は JSON の生値で届く ID を文字列比較し、期待した request ID と一致するかを判定する。
func rpcIDMatches(raw json.RawMessage, expected int) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed == strconv.Itoa(expected)
}

// formatRPCError は RPC エラーを空文字や nil に強い短い説明文へ正規化する。
func formatRPCError(err *rpcError) string {
	if err == nil {
		return ""
	}
	if strings.TrimSpace(err.Message) == "" {
		return "unknown rpc error"
	}
	return strings.TrimSpace(err.Message)
}

// formatTurnError は turn エラー本体と追加詳細を 1 つの表示用メッセージへ整形する。
func formatTurnError(err *codexTurnError) string {
	if err == nil {
		return ""
	}
	message := strings.TrimSpace(err.Message)
	details := ""
	if err.AdditionalDetails != nil {
		details = strings.TrimSpace(*err.AdditionalDetails)
	}
	switch {
	case message != "" && details != "":
		return message + "\n" + details
	case message != "":
		return message
	default:
		return details
	}
}

// classifyCodexError は stderr の追補も含めてエラーを再判定し、レート制限なら RateLimitError に変換する。
func classifyCodexError(err error, state *codexSessionState) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	if state != nil {
		if extra := strings.TrimSpace(state.stderrText()); extra != "" {
			text = text + "\n" + extra
		}
	}
	if looksRateLimited(text) {
		return &RateLimitError{Provider: "codex"}
	}
	return err
}

// writeAgentText は agent から届いた本文を利用者向け出力と最終レスポンスの両方へ追記する。
func writeAgentText(state *codexSessionState, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	if state.stdout != nil {
		_, _ = io.WriteString(state.stdout, text)
	}
	state.response.WriteString(text)
}

// writeStderr は stderr 表示と内部バッファ更新を同時に行い、改行不足も補う。
func writeStderr(state *codexSessionState, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	if state.stderr != nil {
		_, _ = io.WriteString(state.stderr, text)
		if !strings.HasSuffix(text, "\n") {
			_, _ = io.WriteString(state.stderr, "\n")
		}
	}
	state.appendStderr(text)
	if !strings.HasSuffix(text, "\n") {
		state.appendStderr("\n")
	}
}

// appendStderr は排他制御付きで stderr バッファへ文字列を追記する。
func (s *codexSessionState) appendStderr(text string) {
	if text == "" {
		return
	}
	s.stderrMu.Lock()
	defer s.stderrMu.Unlock()
	s.stderrBuffer.WriteString(text)
}

// stderrText はこれまでに蓄積した stderr 全文を排他制御付きで返す。
func (s *codexSessionState) stderrText() string {
	s.stderrMu.Lock()
	defer s.stderrMu.Unlock()
	return s.stderrBuffer.String()
}

type bufferWriter struct {
	state *codexSessionState
}

// Write は stderr を複製せずに内部バッファへだけ蓄積するための io.Writer 実装を提供する。
func (w bufferWriter) Write(p []byte) (int, error) {
	w.state.appendStderr(string(p))
	return len(p), nil
}

// optionalMultiWriter は出力先が nil のときに余計な MultiWriter を作らず、そのまま secondary を返す。
func optionalMultiWriter(primary io.Writer, secondary io.Writer) io.Writer {
	if primary == nil {
		return secondary
	}
	return io.MultiWriter(primary, secondary)
}

// mustMarshalJSON は固定形の RPC パラメータを JSON 化し、失敗した場合は panic で実装不整合を表面化させる。
func mustMarshalJSON(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}
