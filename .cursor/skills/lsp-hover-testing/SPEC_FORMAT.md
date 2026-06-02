# Hover Spec Format

Specs live in `ai-docs/hover-specs/` and target `.dingo` files from the workspace root.

```yaml
file: tests/lsp/hover-fixtures/01_error_propagation/http_handler.dingo

cases:
  - id: 1
    line: 55
    token: userID
    occurrence: 1
    description: "Human-readable description"
    expect:
      contains: "var userID string"
    correct:
      contains: "var userID string"
    vscode_showed: "optional observed VS Code behavior"
```

## Fields

- `file`: required path to the `.dingo` file.
- `cases`: required list of hover checks.
- `id`: unique case ID within the file.
- `line`: 1-based Dingo source line.
- `token`: exact token string to locate on the line.
- `occurrence`: 1-based occurrence of `token`; defaults to `1`.
- `description`: optional human note.
- `expect`: required assertion block.
- `correct`: optional documentation of desired behavior.
- `vscode_showed`: optional documentation of manual editor behavior.

## Expectations

- `contains`: hover text must include this substring.
- `containsAny`: hover text must include at least one listed substring.
- `notContains`: hover text must not include this substring.
- `allowAny`: accept any result, including empty.

## Token Finding Notes

- Token matching is case-sensitive.
- Use `occurrence` when the same token appears multiple times on a line.
- Tabs and byte/character behavior can matter; prefer explicit regression cases for tabs.
- `?` needs care because error propagation and safe navigation can appear near each other.
