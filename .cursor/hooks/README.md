# Cursor Hook Scripts

This folder contains Cursor-side exports of the Claude hook scripts.

## `check-forbidden-patterns.sh`

Runs a static check for byte/string source-position manipulation in transform, codegen, and LSP code.

Run manually:

```bash
.cursor/hooks/check-forbidden-patterns.sh
```

The script intentionally is not wired into `.cursor/hooks.json` yet. Enable it as an `afterFileEdit` or pre-commit-style command once the team decides whether violations should fail open, fail closed, or only add advisory context.
