#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "${0%/*}/.." && pwd)"
. "$repo_root/scripts/setup-lsp-deps.sh"
target_dir="${1:-$(pwd)}"


if [ ! -d "$target_dir" ]; then
  echo "Target directory not found: $target_dir" >&2
  exit 1
fi

target_dir="$(cd "$target_dir" && pwd)"
lsp_bin="$repo_root/bin/dingo-lsp"

[ -d "$repo_root/bin" ] || mkdir "$repo_root/bin"
(cd "$repo_root" && go build -o "$lsp_bin" ./cmd/dingo-lsp)

[ -d "$target_dir/.vscode" ] || mkdir "$target_dir/.vscode"
settings="$target_dir/.vscode/settings.json"

if [ -f "$settings" ]; then
  backup="$settings.bak.$(date +%s)"
  cp "$settings" "$backup"
  echo "Backed up existing VS Code settings to: $backup"
fi

cat > "$settings" <<EOF
{
  "dingo.lsp.initialWorkspaceTranspile": true,
  "dingo.lsp.logLevel": "info",
  "dingo.lsp.offerToolInstallation": false,
  "dingo.lsp.path": "$lsp_bin",
  "files.associations": {
    "*.dingo": "dingo"
  }
}
EOF

if [ ! -f "$target_dir/go.mod" ]; then
  echo "Warning: no go.mod in $target_dir"
fi

if [ ! -f "$target_dir/dingo.toml" ]; then
  echo "Warning: no dingo.toml in $target_dir"
fi

echo "VS Code or Cursor settings updated: $settings"
echo "LSP binary: $lsp_bin"
