---
name: external-model-selection
description: Choose external claudish models and consultation strategies for Dingo bug investigations, architecture decisions, and code review. Use only when external model consultation is explicitly useful or requested.
disable-model-invocation: true
---

# External Model Selection

Use this skill only for external consultation through `claudish`. Do not pass these model IDs to Cursor's `Subagent` `model` field.

## Default Strategies

### Fast Bug Diagnosis

Use for most Dingo bugs:

- `minimax/minimax-m2`: fast root-cause analysis and simple fixes.
- `x-ai/grok-code-fast-1`: debugging traces and validation strategy.

Expected time: about 4 minutes when run in parallel.

### Architecture Or Critical Bugs

Use when the decision has long-term impact:

- `minimax/minimax-m2`
- `openai/gpt-5.1-codex`
- `x-ai/grok-code-fast-1`

Expected time: about 5 minutes when run in parallel.

### Ambiguous Problems

Use when the root cause is unclear:

- `minimax/minimax-m2`
- `google/gemini-2.5-flash`
- `x-ai/grok-code-fast-1`

Expected time: about 6 minutes when run in parallel.

## Rules

- Write a self-contained prompt to `ai-docs/sessions/<timestamp>/input/investigation-prompt.md`.
- Run external consultations in parallel when more than one model is used.
- Use a 10-minute timeout for `claudish`; shorter defaults can fail.
- Write full model outputs to files under `ai-docs/sessions/<timestamp>/output/`.
- Return only short summaries in chat.
- Avoid `qwen/qwen3-coder-30b-a3b-instruct` for time-sensitive work due to previous timeouts.

## Prompt Contents

Include:

- the question or bug
- exact reproduction steps
- expected vs actual behavior
- relevant files and test commands
- constraints such as Go version, LSP protocol behavior, and source-map invariants
- requested output: root cause, fix, tests, and risks

## References

- [Strategies](STRATEGIES.md)
- [Benchmarks](BENCHMARKS.md)
