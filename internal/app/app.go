package app

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"takuya/internal/agent"
	"takuya/internal/command"
	"takuya/internal/config"
	"takuya/internal/prompt"
	"takuya/internal/version"
	"takuya/internal/workspace"
)

const maxCIFailures = 10

type App struct {
	stdout       io.Writer
	stderr       io.Writer
	cwd          string
	agentFactory agent.Factory
	runner       command.Runner
	now          func() time.Time
}

type ExitError struct {
	Code    int
	Message string
}

// Error は CLI 終了時に利用者へ表示するメッセージ本体を返す。
func (e *ExitError) Error() string {
	return e.Message
}

// New は実運用向けの依存関係を組み込んだ App を生成する。
func New(stdout io.Writer, stderr io.Writer, cwd string) *App {
	home, _ := os.UserHomeDir()
	runner := command.NewExecRunner()

	return &App{
		stdout:       stdout,
		stderr:       stderr,
		cwd:          cwd,
		agentFactory: agent.NewDefaultFactory(runner, home),
		runner:       runner,
		now:          time.Now,
	}
}

// NewWithDependencies はテストや差し替え用の依存関係を受け取り、App を構築する。
func NewWithDependencies(
	stdout io.Writer,
	stderr io.Writer,
	cwd string,
	agentFactory agent.Factory,
	runner command.Runner,
	now func() time.Time,
) *App {
	return &App{
		stdout:       stdout,
		stderr:       stderr,
		cwd:          cwd,
		agentFactory: agentFactory,
		runner:       runner,
		now:          now,
	}
}

// Run はサブコマンドを振り分け、利用方法エラーでは ExitError を返す CLI の入口である。
func (a *App) Run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &ExitError{Code: 2, Message: usageText()}
	}

	switch args[0] {
	case "setup":
		return a.runSetup(ctx, args[1:])
	case "continue":
		return a.runContinue(ctx, args[1:])
	case "use":
		return a.runUse(args[1:])
	case "help", "-h", "--help":
		fmt.Fprintln(a.stdout, usageText())
		return nil
	default:
		return &ExitError{
			Code:    2,
			Message: fmt.Sprintf("未知のコマンドです: %s\n\n%s", args[0], usageText()),
		}
	}
}

// runUse は利用する provider を設定ファイルへ保存し、以後の setup / continue の既定値を更新する。
func (a *App) runUse(args []string) error {
	fs := flag.NewFlagSet("use", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Message: fmt.Sprintf("use の引数を解釈できません: %v", err)}
	}

	if fs.NArg() != 1 {
		return &ExitError{Code: 2, Message: "使い方: takuya use <codex|claude|gemini|copilot>"}
	}

	provider := strings.TrimSpace(fs.Arg(0))
	if !config.IsSupportedProvider(provider) {
		return &ExitError{Code: 2, Message: fmt.Sprintf("未対応の provider です: %s", provider)}
	}

	ws := workspace.New(a.cwd)
	if err := ws.EnsureDir(); err != nil {
		return err
	}

	cfg, err := ws.LoadOrDefaultConfig()
	if err != nil {
		return err
	}

	if err := cfg.SetLastProvider(provider); err != nil {
		return err
	}

	if err := ws.SaveConfig(cfg); err != nil {
		return err
	}

	fmt.Fprintf(a.stdout, "現在の provider を %s に設定しました。\n", provider)
	return nil
}

// runSetup は check.sh 生成用のプロンプトを AI に送り、生成物と resume key をワークスペースへ保存する。
func (a *App) runSetup(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	var resume string
	var logFile string
	var logFormat string

	fs.StringVar(&resume, "resume", "", "resume key")
	fs.StringVar(&logFile, "log-file", "", "ai log file")
	fs.StringVar(&logFormat, "log-format", "text", "ai log format")

	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Message: fmt.Sprintf("setup の引数を解釈できません: %v", err)}
	}

	providedInstruction := strings.TrimSpace(strings.Join(fs.Args(), " "))
	instruction := providedInstruction

	if !isSupportedLogFormat(logFormat) {
		return &ExitError{Code: 2, Message: "現在サポートしている --log-format は text または json のみです"}
	}
	if err := a.ensureGitRepo(ctx); err != nil {
		return err
	}

	ws := workspace.New(a.cwd)
	cfg, providerName, logPath, opLog, err := a.prepareWorkspace(ws, resume, logFile, logFormat)
	if err != nil {
		return err
	}
	defer opLog.Close()

	if instruction == "" {
		instruction = strings.TrimSpace(cfg.LastSetupInstruction)
	}
	cfg.LastSetupInstruction = instruction
	if err := ws.SaveConfig(cfg); err != nil {
		return err
	}

	client, err := a.agentFactory.Client(providerName)
	if err != nil {
		return a.wrapAgentFactoryError(err, providerName)
	}

	fmt.Fprintf(a.stdout, "provider: %s\n", providerName)
	fmt.Fprintln(a.stdout, "AI が .takuya/check.sh を生成しています...")

	req := agent.Request{
		CWD:       a.cwd,
		Prompt:    prompt.BuildSetupPrompt(ws.CheckPath(), instruction),
		ResumeKey: strings.TrimSpace(resume),
		Stdout:    io.MultiWriter(a.stdout, opLog.StreamWriter("stdout")),
		Stderr:    io.MultiWriter(a.stderr, opLog.StreamWriter("stderr")),
	}

	a.writeLogSection(opLog, "setup prompt", req.Prompt)
	result, err := client.Run(ctx, req)
	if err != nil {
		return a.wrapAgentRunError(err)
	}
	if err := a.persistResumeKey(ws, &cfg, providerName, result.ResumeKey); err != nil {
		return err
	}

	if err := ws.EnsureCheckScriptExecutable(); err != nil {
		return err
	}

	ok, err := ws.HasCheckScript()
	if err != nil {
		return err
	}
	if !ok {
		return &ExitError{
			Code:    1,
			Message: ".takuya/check.sh が生成されませんでした。AI の出力ログを確認してください。",
		}
	}

	fmt.Fprintf(a.stdout, "check.sh を生成しました: %s\n", ws.CheckPath())
	fmt.Fprintf(a.stdout, "AI ログ出力先: %s\n", logPath)
	return nil
}

// runContinue は AI 修正と check.sh 実行を繰り返し、成功時はコミットして同じ instruction で次の周回へ進む。
func (a *App) runContinue(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("continue", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	var resume string
	var logFile string
	var logFormat string

	fs.StringVar(&resume, "resume", "", "resume key")
	fs.StringVar(&logFile, "log-file", "", "ai log file")
	fs.StringVar(&logFormat, "log-format", "text", "ai log format")

	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Message: fmt.Sprintf("continue の引数を解釈できません: %v", err)}
	}

	providedInstruction := strings.TrimSpace(strings.Join(fs.Args(), " "))
	instruction := providedInstruction
	if !isSupportedLogFormat(logFormat) {
		return &ExitError{Code: 2, Message: "現在サポートしている --log-format は text または json のみです"}
	}
	if err := a.ensureGitRepo(ctx); err != nil {
		return err
	}
	if err := a.ensureGitClean(ctx); err != nil {
		return err
	}

	ws := workspace.New(a.cwd)
	ready, err := ws.CheckScriptReady()
	if err != nil {
		return err
	}
	if !ready {
		return &ExitError{Code: 1, Message: "takuya setupを実行してください"}
	}

	cfg, providerName, logPath, opLog, err := a.prepareWorkspace(ws, resume, logFile, logFormat)
	if err != nil {
		return err
	}
	defer opLog.Close()

	previousInstruction := strings.TrimSpace(cfg.LastContinueInstruction)
	if instruction == "" {
		instruction = previousInstruction
	}
	cfg.LastContinueInstruction = instruction
	if err := ws.SaveConfig(cfg); err != nil {
		return err
	}

	client, err := a.agentFactory.Client(providerName)
	if err != nil {
		return a.wrapAgentFactoryError(err, providerName)
	}

	fmt.Fprintf(a.stdout, "provider: %s\n", providerName)
	fmt.Fprintln(a.stdout, "AI が作業を進めます。CI に失敗した場合は修正を継続します。")
	fmt.Fprintf(a.stdout, "AI ログ出力先: %s\n", logPath)

	resumeKey := selectedResumeKey(cfg, providerName, resume)
	if shouldContinueFreshStart(previousInstruction, providedInstruction) {
		resumeKey = ""
		fmt.Fprintln(a.stdout, "前回の continue instruction と異なるため、fresh start します。")
	}

	for {
		ciFailures := 0
		taskPrompt := prompt.BuildContinuePrompt(instruction, ws.CheckPath())

		for {
			a.writeLogSection(opLog, "continue prompt", taskPrompt)
			result, err := client.Run(ctx, agent.Request{
				CWD:       a.cwd,
				Prompt:    taskPrompt,
				ResumeKey: resumeKey,
				Stdout:    io.MultiWriter(a.stdout, opLog.StreamWriter("stdout")),
				Stderr:    io.MultiWriter(a.stderr, opLog.StreamWriter("stderr")),
			})
			if err != nil {
				return a.wrapAgentRunError(err)
			}

			resumeKey = mergedResumeKey(resumeKey, result.ResumeKey)
			if err := a.persistResumeKey(ws, &cfg, providerName, resumeKey); err != nil {
				return err
			}
			if err := a.ensureGitDiffExists(ctx); err != nil {
				return err
			}

			checkResult, err := a.runCheck(ctx, ws, opLog)
			if err == nil {
				break
			}

			var exitErr *command.ExitError
			if !errors.As(err, &exitErr) {
				return err
			}

			ciFailures++
			if ciFailures >= maxCIFailures {
				return &ExitError{
					Code:    1,
					Message: "最低限のCIが10回連続で失敗したため停止します。",
				}
			}

			fmt.Fprintf(a.stdout, "CI が失敗しました (%d/%d)。修正を継続します。\n", ciFailures, maxCIFailures)
			taskPrompt = prompt.BuildRepairPrompt(instruction, ws.CheckPath(), checkResult.CombinedOutput())
		}

		commitMessage, nextResumeKey, err := a.generateCommitMessage(ctx, client, opLog, instruction, resumeKey)
		if err != nil {
			return err
		}
		resumeKey = nextResumeKey
		if err := a.persistResumeKey(ws, &cfg, providerName, resumeKey); err != nil {
			return err
		}

		if err := a.gitAddAll(ctx, opLog); err != nil {
			return err
		}
		if err := a.gitCommit(ctx, commitMessage, opLog); err != nil {
			return err
		}

		fmt.Fprintf(a.stdout, "コミットしました: %s\n", commitMessage)
		fmt.Fprintln(a.stdout, "continue instruction に沿って作業を継続します。")
	}
}

// prepareWorkspace は `.takuya` 配下の設定とログファイルを準備し、今回使う provider と operationLog を返す。
func (a *App) prepareWorkspace(ws workspace.Workspace, resume string, logFile string, logFormat string) (config.Config, string, string, *operationLog, error) {
	if err := ws.EnsureDir(); err != nil {
		return config.Config{}, "", "", nil, err
	}

	cfg, err := ws.LoadOrDefaultConfig()
	if err != nil {
		return config.Config{}, "", "", nil, err
	}
	providerName := cfg.SelectedProvider()
	if err := cfg.SetLastProvider(providerName); err != nil {
		return config.Config{}, "", "", nil, err
	}
	if resume != "" {
		if err := cfg.SetResumeKey(providerName, resume); err != nil {
			return config.Config{}, "", "", nil, err
		}
	}
	if err := ws.SaveConfig(cfg); err != nil {
		return config.Config{}, "", "", nil, err
	}

	logPath := ws.ResolveLogPath(logFile)
	if err := ws.EnsureLogFile(logPath); err != nil {
		return config.Config{}, "", "", nil, err
	}
	logHandle, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return config.Config{}, "", "", nil, fmt.Errorf("ログファイルを開けません: %w", err)
	}

	opLog, err := newOperationLog(logHandle, logFormat, a.now)
	if err != nil {
		_ = logHandle.Close()
		return config.Config{}, "", "", nil, err
	}

	return cfg, providerName, logPath, opLog, nil
}

// ensureGitRepo は現在位置が Git ワークツリー内かを確認し、そうでなければ利用者向けの ExitError を返す。
func (a *App) ensureGitRepo(ctx context.Context) error {
	result, err := a.runner.Run(ctx, command.Spec{
		Dir:  a.cwd,
		Name: "git",
		Args: []string{"rev-parse", "--is-inside-work-tree"},
	})
	if err != nil || strings.TrimSpace(result.Stdout) != "true" {
		return &ExitError{
			Code:    1,
			Message: "gitリポジトリ内で実行してください。または、git initしてください。",
		}
	}
	return nil
}

// ensureGitClean は continue 開始前に作業ツリーが空であることを確認し、差分があれば要約付きで停止する。
func (a *App) ensureGitClean(ctx context.Context) error {
	status, err := a.gitStatusPorcelain(ctx)
	if err != nil {
		return err
	}
	if strings.TrimSpace(status) != "" {
		return &ExitError{
			Code: 1,
			Message: fmt.Sprintf(
				"gitリポジトリがクリーンではありません。コミットまたは stash してから takuya continue を実行してください。\n\n現在の変更:\n%s",
				formatGitStatusSummary(status),
			),
		}
	}
	return nil
}

// ensureGitDiffExists は AI 実行後に差分が生まれたかを確認し、無変更なら continue を打ち切る。
func (a *App) ensureGitDiffExists(ctx context.Context) error {
	status, err := a.gitStatusPorcelain(ctx)
	if err != nil {
		return err
	}
	if strings.TrimSpace(status) == "" {
		return &ExitError{
			Code:    1,
			Message: "AI がコード差分を作成しなかったため停止します。",
		}
	}
	return nil
}

// gitStatusPorcelain は機械処理しやすい porcelain 形式で現在の Git 状態を取得する。
func (a *App) gitStatusPorcelain(ctx context.Context) (string, error) {
	result, err := a.runner.Run(ctx, command.Spec{
		Dir:  a.cwd,
		Name: "git",
		Args: []string{"status", "--porcelain=v1", "--untracked-files=all"},
	})
	if err != nil {
		return "", &ExitError{
			Code:    1,
			Message: "git status の確認に失敗したため停止します。",
		}
	}
	return result.Stdout, nil
}

// formatGitStatusSummary は `git status --porcelain` の出力を最大 20 行の利用者向け要約へ整形する。
func formatGitStatusSummary(status string) string {
	lines := strings.Split(strings.TrimSpace(status), "\n")
	if len(lines) == 0 {
		return "  (なし)"
	}

	var buf bytes.Buffer
	const maxLines = 20

	written := 0
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		written++
		if written > maxLines {
			break
		}
		fmt.Fprintf(&buf, "  %s\n", line)
	}

	if written > maxLines {
		fmt.Fprintf(&buf, "  ... (%d件省略)\n", written-maxLines)
	}

	return strings.TrimRight(buf.String(), "\n")
}

// runCheck は check.sh を実行し、標準出力と標準エラー出力を利用者画面と操作ログの両方へ流す。
func (a *App) runCheck(ctx context.Context, ws workspace.Workspace, opLog *operationLog) (command.Result, error) {
	fmt.Fprintln(a.stdout, "最低限のCIを実行しています...")
	a.writeLogSection(opLog, "check command", ws.CheckPath())

	return a.runner.Run(ctx, command.Spec{
		Dir:    a.cwd,
		Name:   ws.CheckPath(),
		Stdout: io.MultiWriter(a.stdout, opLog.StreamWriter("stdout")),
		Stderr: io.MultiWriter(a.stderr, opLog.StreamWriter("stderr")),
	})
}

// generateCommitMessage は AI にコミット件名を生成させ、先頭の有効な 1 行へ正規化して返す。
func (a *App) generateCommitMessage(
	ctx context.Context,
	client agent.Client,
	opLog *operationLog,
	instruction string,
	resumeKey string,
) (string, string, error) {
	commitPrompt := prompt.BuildCommitMessagePrompt(instruction)
	a.writeLogSection(opLog, "commit message prompt", commitPrompt)

	result, err := client.Run(ctx, agent.Request{
		CWD:       a.cwd,
		Prompt:    commitPrompt,
		ResumeKey: resumeKey,
		Stdout:    io.MultiWriter(a.stdout, opLog.StreamWriter("stdout")),
		Stderr:    io.MultiWriter(a.stderr, opLog.StreamWriter("stderr")),
	})
	if err != nil {
		return "", resumeKey, a.wrapAgentRunError(err)
	}

	commitMessage := sanitizeCommitMessage(result.Response)
	if commitMessage == "" {
		return "", mergedResumeKey(resumeKey, result.ResumeKey), &ExitError{
			Code:    1,
			Message: "コミットメッセージを生成できませんでした。",
		}
	}

	return commitMessage, mergedResumeKey(resumeKey, result.ResumeKey), nil
}

// gitAddAll は現在の変更をすべてステージングし、失敗時は簡潔な ExitError に変換する。
func (a *App) gitAddAll(ctx context.Context, opLog *operationLog) error {
	fmt.Fprintln(a.stdout, "git add -A を実行しています...")
	a.writeLogSection(opLog, "git add", "git add -A")

	_, err := a.runner.Run(ctx, command.Spec{
		Dir:    a.cwd,
		Name:   "git",
		Args:   []string{"add", "-A"},
		Stdout: io.MultiWriter(a.stdout, opLog.StreamWriter("stdout")),
		Stderr: io.MultiWriter(a.stderr, opLog.StreamWriter("stderr")),
	})
	if err != nil {
		return &ExitError{Code: 1, Message: "git add に失敗したため停止します。"}
	}
	return nil
}

// gitCommit は指定メッセージでコミットを作成し、失敗時は利用者向けの ExitError に変換する。
func (a *App) gitCommit(ctx context.Context, message string, opLog *operationLog) error {
	fmt.Fprintln(a.stdout, "git commit を実行しています...")
	a.writeLogSection(opLog, "git commit", message)

	_, err := a.runner.Run(ctx, command.Spec{
		Dir:    a.cwd,
		Name:   "git",
		Args:   []string{"commit", "-m", message},
		Stdout: io.MultiWriter(a.stdout, opLog.StreamWriter("stdout")),
		Stderr: io.MultiWriter(a.stderr, opLog.StreamWriter("stderr")),
	})
	if err != nil {
		return &ExitError{Code: 1, Message: "git commit に失敗したため停止します。"}
	}
	return nil
}

// persistResumeKey は空文字でない resume key だけを設定へ反映し、次回実行に引き継ぐ。
func (a *App) persistResumeKey(ws workspace.Workspace, cfg *config.Config, providerName string, resumeKey string) error {
	if resumeKey == "" {
		return nil
	}
	if err := cfg.SetResumeKey(providerName, resumeKey); err != nil {
		return err
	}
	return ws.SaveConfig(*cfg)
}

// wrapAgentFactoryError は provider 選択時の内部エラーを CLI 向けメッセージへ変換する。
func (a *App) wrapAgentFactoryError(err error, providerName string) error {
	if errors.Is(err, agent.ErrUnsupportedProvider) {
		return &ExitError{
			Code:    1,
			Message: fmt.Sprintf("provider `%s` はまだ未実装です。現在は codex のみ実装しています。", providerName),
		}
	}
	return err
}

// wrapAgentRunError は agent 実行エラーを ExitError に包み、レート制限だけは専用文言に差し替える。
func (a *App) wrapAgentRunError(err error) error {
	var rateLimitErr *agent.RateLimitError
	if errors.As(err, &rateLimitErr) {
		return &ExitError{
			Code:    1,
			Message: fmt.Sprintf("%s のレートリミットに到達したため停止します。", rateLimitErr.Provider),
		}
	}

	return &ExitError{
		Code:    1,
		Message: err.Error(),
	}
}

// writeLogSection は operationLog が有効な場合だけ、セクションタイトルと本文を整形して追記する。
func (a *App) writeLogSection(log *operationLog, title string, body string) {
	if log == nil {
		return
	}
	log.WriteSection(title, strings.TrimSpace(body))
}

// usageText は現在のバージョン番号を含む CLI の使い方を返す。
func usageText() string {
	return strings.TrimSpace(fmt.Sprintf(`
takuya v%s

使い方:
  takuya setup [--resume=<session_key>] [--log-file=<path>] [--log-format=text|json] ["<instruction>"]
  takuya continue [--resume=<session_key>] [--log-file=<path>] [--log-format=text|json] ["<instruction>"]
  takuya use <codex|claude|gemini|copilot>
`, version.Current))
}

// resolveInstruction は明示入力を優先し、なければ保存済み instruction を使って最終的な指示文を決める。
func resolveInstruction(provided string, fallback string) (string, error) {
	if strings.TrimSpace(provided) != "" {
		return strings.TrimSpace(provided), nil
	}
	if strings.TrimSpace(fallback) != "" {
		return strings.TrimSpace(fallback), nil
	}
	return "", errors.New("instruction is required")
}

// selectedResumeKey は明示指定の resume key を優先し、なければ設定ファイルの値を返す。
func selectedResumeKey(cfg config.Config, providerName string, explicit string) string {
	if explicit != "" {
		return explicit
	}
	return cfg.ResumeKey(providerName)
}

// shouldContinueFreshStart は今回の instruction が前回と異なる場合に、新しい会話で始めるべきかを判定する。
func shouldContinueFreshStart(previousInstruction string, providedInstruction string) bool {
	provided := strings.TrimSpace(providedInstruction)
	if provided == "" {
		return false
	}
	return strings.TrimSpace(previousInstruction) != provided
}

// mergedResumeKey は新たに検出できた resume key があればそれを優先し、なければ既存値を維持する。
func mergedResumeKey(current string, detected string) string {
	if detected != "" {
		return detected
	}
	return current
}

// sanitizeCommitMessage は AI 出力から有効な 1 行目だけを取り出し、引用符や接頭辞を落として件名に整える。
func sanitizeCommitMessage(text string) string {
	lines := strings.Split(text, "\n")
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		trimmed = strings.TrimPrefix(trimmed, "COMMIT_MESSAGE:")
		trimmed = strings.TrimSpace(trimmed)
		trimmed = strings.Trim(trimmed, "`\"'")
		if trimmed != "" {
			return trimmed
		}
	}
	return ""
}
