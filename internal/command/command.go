package command

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

type Spec struct {
	Dir    string
	Name   string
	Args   []string
	Stdout io.Writer
	Stderr io.Writer
}

type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

type Runner interface {
	Run(ctx context.Context, spec Spec) (Result, error)
}

type ExecRunner struct{}

type ExitError struct {
	Spec   Spec
	Result Result
	Err    error
}

// Error は失敗したコマンド名と終了コードをまとめた短いエラーメッセージを返す。
func (e *ExitError) Error() string {
	return fmt.Sprintf("%s failed with exit code %d", e.Spec.Name, e.Result.ExitCode)
}

// NewExecRunner は os/exec を使ってコマンドを実行する既定の Runner を返す。
func NewExecRunner() ExecRunner {
	return ExecRunner{}
}

// Run はコマンドを実行し、標準出力と標準エラー出力を Result に蓄積して終了コード付きで返す。
func (ExecRunner) Run(ctx context.Context, spec Spec) (Result, error) {
	cmd := exec.CommandContext(ctx, spec.Name, spec.Args...)
	cmd.Dir = spec.Dir

	var stdoutBuf bytes.Buffer
	var stderrBuf bytes.Buffer

	cmd.Stdout = multiWriter(spec.Stdout, &stdoutBuf)
	cmd.Stderr = multiWriter(spec.Stderr, &stderrBuf)

	err := cmd.Run()
	result := Result{
		Stdout: stdoutBuf.String(),
		Stderr: stderrBuf.String(),
	}

	if err == nil {
		return result, nil
	}

	var exitErr *exec.ExitError
	if strings.TrimSpace(result.Stdout) == "" && strings.TrimSpace(result.Stderr) == "" {
		result.Stderr = err.Error()
	}

	if ok := asExitError(err, &exitErr); ok {
		result.ExitCode = exitErr.ExitCode()
		return result, &ExitError{Spec: spec, Result: result, Err: err}
	}

	result.ExitCode = 1
	return result, &ExitError{Spec: spec, Result: result, Err: err}
}

// CombinedOutput は標準出力と標準エラー出力を空行なしで連結し、障害表示用の文字列を作る。
func (r Result) CombinedOutput() string {
	if r.Stdout == "" {
		return r.Stderr
	}
	if r.Stderr == "" {
		return r.Stdout
	}
	return r.Stdout + "\n" + r.Stderr
}

// multiWriter は呼び出し元への転送先がある場合だけ io.MultiWriter を使い、常に capture へ内容を残す。
func multiWriter(primary io.Writer, capture io.Writer) io.Writer {
	if primary == nil {
		return capture
	}
	return io.MultiWriter(primary, capture)
}

// asExitError は exec.ExitError だけを抽出して target に格納し、終了コードを読める状態にする。
func asExitError(err error, target **exec.ExitError) bool {
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		return false
	}
	*target = exitErr
	return true
}
