# dingo-lsp

This repository provides a fixed Dingo language server implementation.
It focuses on the local Dingo language server dingo-lsp with source-map aware editor behavior diagnostics hover completion formatting and navigation.

Dingo is a Go-like meta-language that transpiles .dingo files to idiomatic Go. The normal Dingo compiler and CLI come from the upstream Dingo project. This checkout contains a local version of the Dingo LSP that you can build and point your editor at instead of using the default or upstream dingo-lsp binary.

## What This Repository Contains

- cmd/dingo-lsp: the local language server entry point.
- pkg/lsp: local LSP server code
- pkg/sourcemap: source-map code for generated Go to Dingo position mapping
- pkg/parser pkg/tokenizer pkg/ast pkg/codegen and pkg/transpiler: Dingo language pipeline code
- editors/vscode: VS Code and Cursor extension code
- editors/nvim: Neovim plugin

## Prerequisites

Install Go compatible with this repository go.mod. This checkout declares Go 1.25.4.

Install gopls:

```sh
go install golang.org/x/tools/gopls@latest
```

Install the normal Dingo CLI and compiler from the main Dingo repo:

```sh
git clone https://github.com/MadAppGang/dingo
cd dingo
go install ./cmd/dingo
```

You can also follow the upstream instructions from https://github.com/MadAppGang/dingo if they differ for your environment.

Make sure your Go binary directory is on PATH

```sh
export PATH="$HOME/go/bin:$PATH"
```

## Project Requirements

Dingo projects opened in an editor should have:

- go.mod at or above the workspace root
- dingo.toml for Dingo project settings
- source maps enabled
- format mode set to separate

## Build This LSP

From this repository root:

```sh
go build -o ./bin/dingo-lsp ./cmd/dingo-lsp
```

Use the absolute path to the resulting binary when configuring editors. This avoids accidentally launching another dingo-lsp from PATH.

```sh
realpath ./bin/dingo-lsp
```

## Quick Setup Scripts

Requires Go

Dependency helper ./scripts/setup-lsp-deps.sh

The editor scripts call the helper automatically

VS Code or Cursor ./scripts/setup-vscode-lsp.sh PATH_TO_YOUR_DINGO_PROJECT

This builds the local dingo-lsp binary and writes project-local editor settings

Neovim ./scripts/setup-neovim-lsp.sh

This builds the local dingo-lsp binary for Neovim

## VS Code and Cursor

Install or use the Dingo extension. Set the extension to use this locally built language server:

```json
{
  "dingo.lsp.path": "/path/to/dingo-lsp/bin/dingo-lsp",
  "dingo.lsp.logLevel": "info",
  "dingo.lsp.offerToolInstallation": false
}
```

Recommended setup flow:

1. Build this LSP with the command above
2. Open a Dingo project with go.mod and dingo.toml
3. Run the initial workspace transpile so generated Go and source maps exist
4. Reload the window
5. Check Output -> Dingo Language Server for startup logs and the binary path

## Neovim

With lazy.nvim:

```lua
{
  dir = "/path/to/dingo-lsp/editors/nvim",
  ft = "dingo",
  config = function()
    require("dingo").setup({
      lsp = {
        cmd = { "/path/to/dingo-lsp/bin/dingo-lsp" },
        log_level = "info",
      },
    })
  end,
}
```

Minimal built-in LSP setup:

```lua
vim.filetype.add({
  extension = { dingo = "dingo" },
})

vim.api.nvim_create_autocmd("FileType", {
  pattern = "dingo",
  callback = function(args)
    vim.lsp.start({ name = "dingo-lsp", cmd = { "/path/to/dingo-lsp/bin/dingo-lsp" }, root_dir = vim.fs.root(args.buf, { "go.mod", ".git" }), init_options = { log_level = "info" } })
  end,
})
```

## Other Editors

For generic LSP clients configure:

- Language ID: dingo
- File extension: .dingo
- Transport: stdio
- Command: /path/to/dingo-lsp/bin/dingo-lsp
- Root markers: go.mod and .git
- Environment: DINGO_LSP_LOG=info
- PATH tools: go gopls dingo

## Recommended First Test

After configuring an editor open a real .dingo file and check:

- Hover on a local symbol shows useful type information
- fmt. completion returns useful candidates
- Same-file go-to-definition jumps to the correct Dingo source location
- A syntax error reports a diagnostic at the correct Dingo line
- Formatting follows the separate-format project configuration

## Useful Development Commands

Build the local language server:

```sh
go build -o ./bin/dingo-lsp ./cmd/dingo-lsp
```

Run tests:

```sh
go test ./...
go test ./pkg/lsp
go test ./pkg/lsp -run TestName
```

Check tool resolution:

```sh
which go
which gopls
which dingo
which dingo-lsp
realpath ./bin/dingo-lsp
```

When debugging editor startup prefer absolute binary paths and DINGO_LSP_LOG=info until the expected server path appears in the editor log.

