#!/bin/sh
# Builds plantflow for this machine (dist/host) or, with --all, for Linux, macOS and Windows
# on amd64 and arm64. Standard library only: no C compiler and no downloads are needed.
set -eu
cd "$(dirname "$0")/.."
command -v go >/dev/null 2>&1 || { echo "build.sh: go is required (see go.mod for the version)" >&2; exit 2; }
VERSION=$(cat VERSION)
build() { # goos goarch outdir
	ext=""
	[ "$1" = windows ] && ext=.exe
	mkdir -p "$3"
	CGO_ENABLED=0 GOOS=$1 GOARCH=$2 go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$3/plantflow$ext" ./cmd/plantflow
	echo "built $3/plantflow$ext"
}
if [ "${1:-}" = "--all" ]; then
	for t in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64; do
		build "${t%/*}" "${t#*/}" "dist/${t%/*}-${t#*/}"
	done
else
	build "$(go env GOOS)" "$(go env GOARCH)" dist/host
fi
