# Cursor Guidance Export

This directory exports the reusable `.claude` guidance into Cursor-readable project files.

## Rules

- `rules/dingo-core.mdc`: always-applied Dingo architecture and token-position rules.
- `rules/dingo-lsp.mdc`: LSP/source-map guidance scoped to LSP, source-map, transpiler, and codegen files.
- `rules/dingo-workflow.mdc`: project workflow guidance for investigations, implementation, testing, and review.

## Skills

- `skills/lsp-debug/`: workflow for diagnosing Dingo LSP failures.
- `skills/lsp-hover-testing/`: headless hover regression workflow using `lsp-hovercheck`.
- `skills/external-model-selection/`: external `claudish` consultation strategy and model notes.

## Hooks

- `hooks/check-forbidden-patterns.sh`: manual Cursor-side export of the Claude forbidden-pattern hook.

## Source Mapping

The export intentionally keeps `.claude/` unchanged. The Cursor files are condensed and adapted rather than verbatim copies so they fit Cursor project rules and skill conventions.
