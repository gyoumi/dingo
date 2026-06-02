# LSP Hover Debugging

## Empty Hover

Possible causes:

- LSP server or `gopls` is not ready.
- The `.dmap` file is missing, stale, or lacks the position.
- The translated Go position has no symbol.
- The test hit the wrong token occurrence.

Try:

```bash
./lsp-hovercheck --retries 20 --spec ai-docs/hover-specs/http_handler.yaml
./lsp-hovercheck --verbose --spec ai-docs/hover-specs/http_handler.yaml
```

## Wrong Hover Content

Check:

- requested Dingo line/character
- generated Go line/character
- `.dmap` entry selected by the translator
- generated Go content at that exact location
- whether `occurrence` points at the intended token

## VS Code Differs From Headless Test

Document the difference in the spec:

```yaml
expect:
  allowAny: true
correct:
  contains: "var userID string"
vscode_showed: "var tmp string"
```

Then determine whether the extension, timing, or server translation path is different.

## Build Problems

Build all required binaries:

```bash
go build -o editors/vscode/server/bin/dingo-lsp ./cmd/dingo-lsp
go build -o lsp-hovercheck ./cmd/lsp-hovercheck
```

## Regression Workflow

1. Run existing specs.
2. If behavior improved, replace `allowAny` with exact expectations.
3. If behavior regressed, keep the failing spec and fix the mapping.
4. Add cases for transformed syntax, tabs, repeated tokens, and multi-line expansions.
