# External Consultation Strategies

## Fast Parallel Diagnosis

Use for most bug investigations.

Models:

- `minimax/minimax-m2`
- `x-ai/grok-code-fast-1`

Why:

- MiniMax tends to find the simplest root cause quickly.
- Grok tends to provide useful traces and validation ideas.

Flow:

1. Create `ai-docs/sessions/<timestamp>/input/investigation-prompt.md`.
2. Launch both consultations in parallel.
3. Save outputs as `minimax-m2-analysis.md` and `grok-code-fast-1-analysis.md`.
4. Compare consensus before implementing.

## Comprehensive Analysis

Use for critical bugs and architecture decisions.

Models:

- `minimax/minimax-m2`
- `openai/gpt-5.1-codex`
- `x-ai/grok-code-fast-1`

Flow:

1. Use MiniMax for the immediate fix.
2. Use GPT Codex for long-term design risks.
3. Use Grok for test strategy and debugging validation.

## Deep Exploration

Use when initial evidence is inconclusive.

Models:

- `minimax/minimax-m2`
- `google/gemini-2.5-flash`
- `x-ai/grok-code-fast-1`

Flow:

1. Keep the prompt focused so exhaustive analysis does not drift.
2. Ask each model to name the smallest falsifiable root-cause hypothesis.
3. Prefer evidence-backed consensus over broad speculation.

## Execution Notes

- Use `claudish --model <model-id>` with a 10-minute timeout.
- Keep all full outputs in files.
- Ask for root cause, smallest fix, regression tests, and known risks.
- Treat external model advice as input, not authority; verify against code and tests.
