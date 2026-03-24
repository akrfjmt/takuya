#!/bin/sh

script_dir=$(CDPATH= cd "$(dirname "$0")" && pwd) || exit 1
repo_root=$(CDPATH= cd "$script_dir/.." && pwd) || exit 1
go_cache_dir="$repo_root/.takuya/go-build-cache"
go_mod_cache_dir="$repo_root/.takuya/go-mod-cache"
go_tmp_dir="$repo_root/.takuya/go-tmp"

cd "$repo_root" || exit 1

if ! mkdir -p "$go_cache_dir" "$go_mod_cache_dir" "$go_tmp_dir"; then
	exit 1
fi

GOCACHE="$go_cache_dir"
GOMODCACHE="$go_mod_cache_dir"
GOTMPDIR="$go_tmp_dir"
TMPDIR="$go_tmp_dir"

export GOCACHE GOMODCACHE GOTMPDIR TMPDIR

if ! go build ./...; then
	exit 1
fi

if ! go test ./...; then
	exit 1
fi

exit 0
