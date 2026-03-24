package prompt

import (
	"fmt"
	"strings"
)

// BuildSetupPrompt は setup 用の指示文を組み立て、check.sh の生成条件と探索範囲の制約を AI に渡す。
func BuildSetupPrompt(checkPath string, instruction string) string {
	return strings.TrimSpace(fmt.Sprintf(`
このリポジトリで、最低限のCIを実行するための shell script をできるだけ素早く作成してください。

要件:
- 作成先は %s
- ファイルは sh 互換にしてください
- 先頭は #!/bin/sh にしてください
- bash 専用構文は使わないでください
- 成功時は exit 0、失敗時は exit 1 にしてください
- 指示内容に沿って、ビルド・テスト・必要ならテストベッド起動確認を組み込んでください
- まずはリポジトリ直下と主要な設定ファイルだけを確認してください。必要がない限り広く探索しないでください
- まず確認する候補は README、Makefile、package.json、go.mod、Cargo.toml、pyproject.toml、Gemfile、CMakeLists.txt、*.xcodeproj などのトップレベルの build/test 手掛かりです
- node_modules、vendor、dist、build、coverage、.git などの生成物や巨大ディレクトリは、明確に必要な場合を除いて読まないでください
- ビルド方法とテスト方法に十分な見当がついたら、それ以上の探索をせず、すぐに %s を書いてください
- ビルド方法やテスト方法の見当がつかない場合は、単に exit 1 する最小の shell script を作成してください
- 既存ファイルがある場合は、この setup が上書きを許可している前提で更新して構いません
- 生成対象は主に %s です。不要な変更は避けてください
- 途中でユーザー入力を求めず、必要な判断は自分で行ってください

ユーザーの指示:
%s
`, checkPath, checkPath, checkPath, instruction))
}

// BuildContinuePrompt は continue 用の作業指示文を組み立て、検証方法と終了条件をまとめる。
func BuildContinuePrompt(instruction string, checkPath string) string {
	return strings.TrimSpace(fmt.Sprintf(`
このリポジトリで次の作業を進めてください。

タスク:
%s

制約:
- 必要なコード変更を行ってください
- ユーザー向けの説明より実作業を優先してください
- 作業後、takuya 側で %s を実行して検証します
- 今は自分で git commit しないでください
- 最後に、今回の変更内容を短く要約してください
- 途中でユーザー入力を待たず、必要な判断は自分で行ってください
`, instruction, checkPath))
}

// BuildRepairPrompt は直前の CI 失敗ログを添えた再修正用の指示文を組み立てる。
func BuildRepairPrompt(instruction string, checkPath string, checkOutput string) string {
	return strings.TrimSpace(fmt.Sprintf(`
先ほどの作業のあとに %s を実行したところ失敗しました。修正を続けてください。

元のタスク:
%s

CI の失敗ログ:
%s

必要な修正を行ったら終了してください。git commit はしないでください。途中でユーザー入力は求めないでください。
`, checkPath, instruction, checkOutput))
}

// BuildCommitMessagePrompt はこのセッションの変更を要約した 1 行のコミット件名を生成させる指示文を返す。
func BuildCommitMessagePrompt(instruction string) string {
	return strings.TrimSpace(fmt.Sprintf(`
このセッションで行った変更を要約して、git commit の件名を1行だけ出力してください。

条件:
- 1行のみ
- 72文字以内を目安
- 余計な説明や引用符は付けない
- 変更内容の要約だけを書く
- 途中でユーザー入力は求めない

元の指示:
%s
`, instruction))
}
