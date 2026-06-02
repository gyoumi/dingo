#!/usr/bin/env bash
set -euo pipefail

if ! command -v go >/dev/null 2>&1; then
  echo "missing go" >&2
  exit 1
fi

go_bin_dir="${GOBIN:-$(go env GOPATH)/bin}"
case ":$PATH:" in
  *":$go_bin_dir:"*) ;;
  *) export PATH="$go_bin_dir:$PATH" ;;
esac

install_gopls() {
  echo "install gopls"
  if ! go install golang.org/x/tools/gopls@latest; then
    echo "fallback gopls" >&2
    go install golang.org/x/tools/gopls@v0.21.0
  fi
}

if ! command -v gopls >/dev/null 2>&1; then
  install_gopls
fi

if ! command -v dingo >/dev/null 2>&1; then
  echo "install dingo"
  go install github.com/MadAppGang/dingo/cmd/dingo@latest
fi

for tool in go dingo gopls; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "missing $tool" >&2
    echo "go bin $go_bin_dir" >&2
    exit 1
  fi
done

export PATH
echo "deps ready"
echo "go bin $go_bin_dir"
