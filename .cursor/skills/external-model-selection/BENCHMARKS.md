# External Model Benchmark Notes

Historical Dingo LSP source-mapping investigation results:

| Model | Observed Strength | Observed Risk |
| --- | --- | --- |
| `minimax/minimax-m2` | Fast, direct root-cause analysis; often finds the smallest fix. | May under-explain long-term architecture. |
| `x-ai/grok-code-fast-1` | Strong debugging traces and validation strategy. | Can propose slightly broader fixes than needed. |
| `openai/gpt-5.1-codex` | Good architecture and long-term refactoring planning. | May recommend larger redesigns when a small fix is enough. |
| `google/gemini-2.5-flash` | Broad hypothesis generation at lower cost. | Can over-investigate secondary causes. |
| `z-ai/glm-4.6` | Useful for debug infrastructure ideas. | Can overengineer. |
| `qwen/qwen3-coder-30b-a3b-instruct` | Not recommended from prior timeout behavior. | Reliability/timeouts. |

Use these notes as local project history, not a permanent ranking. Revalidate if model availability, cost, or behavior changes.
