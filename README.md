# takuya

`takuya` はAIによるソフトウェア開発を支援するツールです。
gitの管理下のディレクトリで、AIによる編集 →　ビルド&テスト　→　git commit のループを回します。

**ビルド**

```
go build ./...
```

**テスト**

```
go test ./...
```

**インストール**

```
go install .
```

takuyaの実行には [Codex CLI](https://developers.openai.com/codex/cli) が必要です。

## 概要

- takuya setup は AI にビルド&テストを実行するスクリプト `.takuya/check.sh` を作成させる
- takuya continue は AI の編集を待って `.takuya/check.sh` を実行し、成功時に `git add -A` と `git commit` を行い。これを繰り返す

## 対応予定プラットフォーム

- macOS
- Ubuntu

## 管理ディレクトリ

リポジトリ直下に `.takuya/` ディレクトリを作成します。

想定ファイル:

- `.takuya/check.sh`
- `.takuya/state.json`
- `.takuya/output.log`

## `.takuya/check.sh`

- `.takuya/check.sh` はビルドやテストを行うCI目的のスクリプト
- `#!/bin/sh` を先頭に持つ
- `sh .takuya/check.sh` で実行できる
- ビルドやテストを行う
- すべて成功したら終了コード `0`
- いずれかが失敗したら終了コード `1`
- `bash` 拡張を使用しない

## `.takuya/state.json`

例:

```json
{
  "last_provider": "codex",
  "last_setup_instruction": "",
  "last_continue_instruction": "",
  "codex": {
    "resume_key": ""
  },
  "claude": {
    "resume_key": ""
  },
  "gemini": {
    "resume_key": ""
  },
  "copilot": {
    "resume_key": ""
  }
}
```

## コマンド

### 共通仕様

- `--resume="<session_key>"` を指定した場合は、そのプロバイダ向けの session key として利用する。その値を `state.json` の `<provider>.resume_key` に保存する
- `--log-file` でログの出力先を変更できる
- `--log-format=text|json` でログの形式を変更できる
- AI　のレートリミットに達したら停止する

### `takuya setup "<instruction>"`

例:

```bash
takuya setup "プロジェクトをビルドして、テストを実行して"
```

仕様:

- AI が `instruction` に沿ってリポジトリを解析し、`.takuya/check.sh` を生成する
- `instruction` を省略した場合は `state.json` の `last_setup_instruction` を使う
- `instruction` を指定した場合は、その値を `state.json` の `last_setup_instruction` に保存する

### `takuya continue "<instruction>"`

例:

```bash
takuya continue "TypeScriptへの移植性を高めるためのリファクタリングを続けて"
```

仕様:

- 起動時に git リポジトリがクリーンであることを確認する
- クリーンでない場合は停止する
- 以下を繰り返す
  - AI が `instruction` に沿った作業を行う
  - `instruction` を省略した場合は `state.json` の `last_continue_instruction` を使う
  - `instruction` を指定した場合は、その値を `state.json` の `last_continue_instruction` に保存する
  - `--resume="<session_key>"` を省略した場合は `state.json` に保存された resume key を使う
  - `instruction` を明示指定し、それが前回の `last_continue_instruction` と異なる場合は、保存済み resume key を無視して fresh start する
  - 作業が一段落したらコードの差分を確認する
  - コードの差分がない場合は失敗して停止する
  - コードの差分がある場合は `.takuya/check.sh` を実行する
  - `.takuya/check.sh` が失敗した場合はログを AI に渡して修正を継続させる
  - `.takuya/check.sh` 実行の失敗が 10 回連続したら停止する
  - `.takuya/check.sh` が成功したら `git add -A` を実行する。未追跡ファイルもコミット対象に含める。
  - `git add` が失敗したら停止する
  - `git add` が成功したら `git commit` を実行する
  - コミットメッセージは AI の作業内容を要約して決定する
  - `git commit` が成功したら最初に戻る　

### `takuya use <provider>`

例:

```bash
takuya use codex
takuya use gemini
```

仕様:

- 現在使用するプロバイダを切り替える
- `last_provider` に保存する
- 省略時のデフォルトは `codex`

## ログ

- デフォルト出力先は `.takuya/output.log`
- 出力形式は `text` または `json`
- `json` は JSON Lines 形式で追記する

## 現在の実装状況

現在の provider 対応:

- `codex`: 実装済み
- `claude`: 未実装
- `gemini`: 未実装
- `copilot`: 未実装

今後の作業予定:

- `claude` / `gemini` / `copilot` provider の実装
