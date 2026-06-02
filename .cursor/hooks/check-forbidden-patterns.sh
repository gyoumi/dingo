#!/usr/bin/env bash
# Verifies no forbidden byte manipulation patterns exist in transform/LSP code.
# Principle: position information flows through token.FileSet/token.Pos, not byte arithmetic.

set -euo pipefail

patterns=(
  'bytes\.Index'
  'bytes\.HasPrefix'
  'bytes\.Contains'
  'strings\.Index'
  'strings\.Contains.*src'
  'strings\.Split.*src'
  'regexp\.MustCompile'
  'regexp\.Match'
  'regexp\.Find'
  'for.*:=.*0.*<.*len.*src.*\+\+'
)

files=(
  pkg/transpiler/*.go
  pkg/codegen/*.go
  pkg/ast/*_codegen.go
  pkg/ast/stmt_finder.go
  pkg/lsp/translator.go
  pkg/lsp/handlers.go
  pkg/lsp/server.go
)

pattern=$(IFS='|'; echo "${patterns[*]}")
violations=""

for candidate in "${files[@]}"; do
  for file in $candidate; do
    if [[ ! -f "$file" || "$file" == *_test.go ]]; then
      continue
    fi

    matches=$(
      grep -n -E "$pattern" "$file" 2>/dev/null \
        | grep -v "// OK:" \
        | grep -v "^[0-9]*:[[:space:]]*//" \
        | grep -v "^[0-9]*:[[:space:]]*\\*" \
        || true
    )

    if [[ -n "$matches" ]]; then
      violations+=$'\n'"$file:"$'\n'"$matches"$'\n'
    fi
  done
done

if [[ -n "$violations" ]]; then
  echo "Forbidden byte manipulation patterns detected:"
  echo "$violations"
  echo "Use token.Pos, token.FileSet, go/scanner, or generation-time position tracking instead."
  exit 1
fi

echo "No forbidden byte manipulation patterns found."
