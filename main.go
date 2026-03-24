package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"takuya/internal/app"
)

// main は現在の作業ディレクトリを起点に App を初期化し、CLI の終了コードを反映してプロセスを終了する。
func main() {
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	cli := app.New(os.Stdout, os.Stderr, cwd)
	if err := cli.Run(context.Background(), os.Args[1:]); err != nil {
		var exitErr *app.ExitError
		if errors.As(err, &exitErr) {
			if exitErr.Message != "" {
				fmt.Fprintln(os.Stderr, exitErr.Message)
			}
			os.Exit(exitErr.Code)
		}

		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
