---
name: lsp-debug
description: Diagnose Dingo LSP issues using server logs, JSON-RPC flow, gopls proxy behavior, source maps, and generated Go. Use when hover, completion, diagnostics, definition, startup, or file watching misbehaves.
disable-model-invocation: true
---

# LSP Debug

Use this workflow when a user reports Dingo LSP behavior that is missing, stale, incorrect, slow, or editor-specific.

## Quick Start

Default SQLite log database: `/tmp/dingo-lsp.db`.

Start with recent errors:

```bash
sqlite3 /tmp/dingo-lsp.db "SELECT datetime(ts/1000, 'unixepoch', 'localtime') as time, comp, msg, err FROM logs WHERE lvl='E' ORDER BY ts DESC LIMIT 20"
```

Then inspect recent activity:

```bash
sqlite3 /tmp/dingo-lsp.db "SELECT datetime(ts/1000, 'unixepoch', 'localtime') as time, lvl, comp, msg FROM logs ORDER BY ts DESC LIMIT 30"
```

## Symptom Checklist

- Nothing works: verify `dingo-lsp` starts, `gopls` exists, and initialize completes.
- Hover/completion missing: trace `textDocument/hover` or completion through Dingo position -> Go position -> `gopls` response.
- Wrong symbol: inspect `.dmap` mapping and generated Go at the translated position.
- Diagnostics wrong: verify diagnostic URI/range translation and map freshness.
- Broken pipe: look for server panic or fatal startup failure.
- Slow behavior: group logs by method duration and check workspace transpilation/indexing work.

## Useful Queries

Search hover activity:

```bash
sqlite3 /tmp/dingo-lsp.db "SELECT datetime(ts/1000, 'unixepoch', 'localtime') as time, lvl, msg FROM logs WHERE msg LIKE '%hover%' ORDER BY ts DESC LIMIT 20"
```

Search gopls activity:

```bash
sqlite3 /tmp/dingo-lsp.db "SELECT datetime(ts/1000, 'unixepoch', 'localtime') as time, lvl, msg FROM logs WHERE msg LIKE '%gopls%' ORDER BY ts DESC LIMIT 20"
```

Search transpilation:

```bash
sqlite3 /tmp/dingo-lsp.db "SELECT datetime(ts/1000, 'unixepoch', 'localtime') as time, lvl, msg FROM logs WHERE msg LIKE '%transpil%' ORDER BY ts DESC LIMIT 20"
```

Search source-map or translation activity:

```bash
sqlite3 /tmp/dingo-lsp.db "SELECT datetime(ts/1000, 'unixepoch', 'localtime') as time, lvl, msg FROM logs WHERE msg LIKE '%position%' OR msg LIKE '%translat%' ORDER BY ts DESC LIMIT 30"
```

## Debug Order

1. Confirm the server is alive and responding.
2. Confirm `initialize` response is sent before non-required diagnostics or long workspace work.
3. Confirm `gopls` subprocess starts and receives file sync notifications.
4. Confirm the relevant `.dingo`, `.go`, and `.dmap` files are current.
5. Trace the request with exact line/character values.
6. Compare the translated Go position against generated Go.
7. Check whether the response was translated back to the expected Dingo URI/range.

## Report Format

When reporting findings, include:

- symptom and reproduction
- request or file involved
- relevant log entries or absence of logs
- root cause or most likely hypothesis
- next fix or test to add
