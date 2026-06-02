local M = {}

M.defaults = {
  lsp = {
    enabled = true,
    cmd = { "dingo-lsp" },           -- Standalone binary (not dingo lsp)
    filetypes = { "dingo" },
    root_patterns = { "go.mod", ".git" },
    settings = {},
    log_level = "info",              -- DINGO_LSP_LOG env var
  }
}

M.options = vim.deepcopy(M.defaults)

function M.setup(opts)
  M.options = vim.tbl_deep_extend("force", M.defaults, opts or {})
end

return M
