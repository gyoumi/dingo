---
name: lsp-hover-testing
description: Automate Dingo LSP hover validation with YAML specs and the lsp-hovercheck tool. Use after source-map, position mapping, transpiler, codegen, or LSP changes, and when debugging hover drift or wrong-symbol hover results.
disable-model-invocation: true
---

# LSP Hover Testing

Use `lsp-hovercheck` to replace manual VS Code hover checks with reproducible tests.

## Quick Start

```bash
go build -o editors/vscode/server/bin/dingo-lsp ./cmd/dingo-lsp
go build -o lsp-hovercheck ./cmd/lsp-hovercheck

./lsp-hovercheck --spec "ai-docs/hover-specs/*.yaml"
./lsp-hovercheck --spec ai-docs/hover-specs/http_handler.yaml --verbose
```

## When To Use

- After changes to `.dmap` generation or lookup.
- After edits in `pkg/lsp/`, `pkg/sourcemap/`, `pkg/transpiler/`, or codegen position logic.
- When user reports hover showing the wrong symbol, wrong line, stale result, or no result.
- Before committing fixes for hover, diagnostics, definition, or completion mapping.

## Spec Basics

Create YAML specs in `ai-docs/hover-specs/`:

```yaml
file: tests/lsp/hover-fixtures/01_error_propagation/http_handler.dingo

cases:
  - id: 1
    line: 55
    token: userID
    occurrence: 1
    description: "LHS variable"
    expect:
      contains: "var userID string"
```

Expectation options:

- `contains`: hover must include the substring.
- `containsAny`: hover must include one listed substring.
- `notContains`: hover must not include the substring.
- `allowAny`: record behavior without enforcing content.

Use `allowAny` only while characterizing a known bug; tighten it when behavior is fixed.

## Failure Triage

- Empty result: check server readiness, retries, map existence, and generated Go freshness.
- Wrong symbol: check column mapping and token occurrence.
- VS Code differs from test: record both in the spec, then verify whether the extension adds behavior the headless path lacks.
- Flaky result: increase retries/timeouts only after checking startup and notification ordering.

## References

- [Spec format](SPEC_FORMAT.md)
- [Debugging guide](DEBUGGING.md)
