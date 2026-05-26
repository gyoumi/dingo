package lsp

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/MadAppGang/dingo/pkg/lint"
	"github.com/MadAppGang/dingo/pkg/lint/analyzer"
	"github.com/MadAppGang/dingo/pkg/lint/refactor"
	"go.lsp.dev/jsonrpc2"
	"go.lsp.dev/protocol"
)

// handleCodeAction processes textDocument/codeAction requests.
// This handler provides refactoring suggestions as Code Actions for .dingo files.
//
// It runs the refactoring analyzer on the file and converts matching diagnostics
// to LSP CodeAction responses with WorkspaceEdit for IDE quick fixes.
func (s *Server) handleCodeAction(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.CodeActionParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, err)
	}

	s.config.Logger.Debugf("[CodeAction] Request for URI=%s, Range=L%d:C%d-L%d:C%d",
		params.TextDocument.URI.Filename(),
		params.Range.Start.Line, params.Range.Start.Character,
		params.Range.End.Line, params.Range.End.Character)

	// Only process .dingo files
	if !isDingoFile(params.TextDocument.URI) {
		s.config.Logger.Debugf("[CodeAction] Skipping non-dingo file: %s", params.TextDocument.URI)
		return reply(ctx, nil, nil)
	}

	// Read file contents
	dingoPath := params.TextDocument.URI.Filename()
	src, err := s.getDocumentSource(string(params.TextDocument.URI))
	if err != nil {
		// File might not exist yet or be inaccessible - return empty actions
		s.config.Logger.Debugf("[CodeAction] File not readable, returning empty actions: %v", err)
		return reply(ctx, []protocol.CodeAction{}, nil)
	}

	// Create lint runner with refactoring analyzer
	runner := createRefactoringRunner()

	// Run refactoring analyzer
	diagnostics, err := runner.Run(dingoPath, src)
	if err != nil {
		// Parse errors are expected when user is actively editing with syntax errors.
		// Still allow diagnostic-driven quick fixes such as auto-imports.
		s.config.Logger.Debugf("[CodeAction] Refactoring analysis skipped (parse error): %v", err)
		return reply(ctx, autoImportActions(params, src), nil)
	}

	s.config.Logger.Debugf("[CodeAction] Found %d diagnostics from refactoring analyzer", len(diagnostics))

	// Filter diagnostics to those overlapping the requested range
	relevantDiags := filterDiagnosticsInRange(diagnostics, params.Range)
	s.config.Logger.Debugf("[CodeAction] Filtered to %d diagnostics in requested range", len(relevantDiags))

	// Convert diagnostics with fixes to CodeActions
	var actions []protocol.CodeAction
	actions = append(actions, autoImportActions(params, src)...)
	for _, diag := range relevantDiags {
		if len(diag.Fixes) == 0 {
			continue
		}

		s.config.Logger.Debugf("[CodeAction] Diagnostic [%s] has %d fix(es): %s",
			diag.Code, len(diag.Fixes), diag.Message)

		for _, fix := range diag.Fixes {
			action := convertFixToCodeAction(fix, diag, params.TextDocument.URI)
			actions = append(actions, action)

			s.config.Logger.Debugf("[CodeAction]   - Fix: %s (preferred=%v, edits=%d)",
				fix.Title, fix.IsPreferred, len(fix.Edits))
		}
	}

	s.config.Logger.Infof("[CodeAction] Returning %d code action(s)", len(actions))
	return reply(ctx, actions, nil)
}

func autoImportActions(params protocol.CodeActionParams, src []byte) []protocol.CodeAction {
	var actions []protocol.CodeAction
	imports := scanImports(src)
	for _, diag := range params.Context.Diagnostics {
		name, ok := undefinedIdentifierFromDiagnostic(diag.Message)
		if !ok {
			continue
		}
		qualifier := name
		if dot := strings.Index(name, "."); dot > 0 {
			qualifier = name[:dot]
		}
		if _, exists := imports[qualifier]; exists {
			continue
		}
		importPath, ok := autoImportCandidate(qualifier)
		if !ok {
			continue
		}
		edit, ok := importTextEdit(src, importPath)
		if !ok {
			continue
		}
		actions = append(actions, protocol.CodeAction{
			Title:       "Import " + importPath,
			Kind:        protocol.QuickFix,
			Diagnostics: []protocol.Diagnostic{diag},
			IsPreferred: true,
			Edit: &protocol.WorkspaceEdit{
				Changes: map[protocol.DocumentURI][]protocol.TextEdit{
					params.TextDocument.URI: {edit},
				},
			},
		})
	}
	return actions
}

func undefinedIdentifierFromDiagnostic(message string) (string, bool) {
	const prefix = "undefined: "
	idx := strings.Index(message, prefix)
	if idx < 0 {
		return "", false
	}
	rest := strings.TrimSpace(message[idx+len(prefix):])
	if rest == "" {
		return "", false
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return "", false
	}
	name := strings.Trim(fields[0], "`'\".,;:()[]{}")
	return name, name != ""
}

func autoImportCandidate(qualifier string) (string, bool) {
	candidates := map[string]string{
		"bytes":    "bytes",
		"context":  "context",
		"encoding": "encoding",
		"errors":   "errors",
		"fmt":      "fmt",
		"http":     "net/http",
		"io":       "io",
		"json":     "encoding/json",
		"log":      "log",
		"math":     "math",
		"os":       "os",
		"path":     "path",
		"filepath": "path/filepath",
		"regexp":   "regexp",
		"sort":     "sort",
		"strconv":  "strconv",
		"strings":  "strings",
		"sync":     "sync",
		"time":     "time",
	}
	path, ok := candidates[qualifier]
	return path, ok
}

func importTextEdit(src []byte, importPath string) (protocol.TextEdit, bool) {
	lines := strings.Split(string(src), "\n")
	if len(lines) == 0 {
		return protocol.TextEdit{}, false
	}
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "import (") {
			return protocol.TextEdit{
				Range: protocol.Range{
					Start: protocol.Position{Line: uint32(i + 1), Character: 0},
					End:   protocol.Position{Line: uint32(i + 1), Character: 0},
				},
				NewText: "\t" + strconvQuote(importPath) + "\n",
			}, true
		}
		if strings.HasPrefix(trimmed, "import ") {
			indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
			existing := strings.TrimSpace(strings.TrimPrefix(trimmed, "import "))
			newText := indent + "import (\n" +
				indent + "\t" + existing + "\n" +
				indent + "\t" + strconvQuote(importPath) + "\n" +
				indent + ")"
			return protocol.TextEdit{
				Range: protocol.Range{
					Start: protocol.Position{Line: uint32(i), Character: 0},
					End:   protocol.Position{Line: uint32(i), Character: uint32(len(line))},
				},
				NewText: newText,
			}, true
		}
		if strings.HasPrefix(trimmed, "package ") {
			return protocol.TextEdit{
				Range: protocol.Range{
					Start: protocol.Position{Line: uint32(i + 1), Character: 0},
					End:   protocol.Position{Line: uint32(i + 1), Character: 0},
				},
				NewText: "\nimport " + strconvQuote(importPath) + "\n",
			}, true
		}
	}
	return protocol.TextEdit{}, false
}

func strconvQuote(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `\"`) + `"`
}

// createRefactoringRunner creates a lint runner configured for refactoring analysis only
func createRefactoringRunner() *lint.Runner {
	cfg := lint.DefaultConfig()
	runner := lint.NewRunner(cfg)

	// Register refactoring analyzer
	runner.RegisterAnalyzer(refactor.NewRefactoringAnalyzer())

	return runner
}

// filterDiagnosticsInRange filters diagnostics to those overlapping the requested range
func filterDiagnosticsInRange(diagnostics []analyzer.Diagnostic, requestedRange protocol.Range) []analyzer.Diagnostic {
	var filtered []analyzer.Diagnostic

	for _, diag := range diagnostics {
		// Convert token.Position to protocol.Position (0-based)
		diagRange := protocol.Range{
			Start: protocol.Position{
				Line:      uint32(diag.Pos.Line - 1),
				Character: uint32(diag.Pos.Column - 1),
			},
			End: protocol.Position{
				Line:      uint32(diag.End.Line - 1),
				Character: uint32(diag.End.Column - 1),
			},
		}

		// Check if ranges overlap
		if rangesOverlap(diagRange, requestedRange) {
			filtered = append(filtered, diag)
		}
	}

	return filtered
}

// rangesOverlap checks if two LSP ranges overlap
func rangesOverlap(a, b protocol.Range) bool {
	// No overlap if one range ends before the other starts
	if comparePositions(a.End, b.Start) < 0 {
		return false
	}
	if comparePositions(b.End, a.Start) < 0 {
		return false
	}
	return true
}

// comparePositions compares two LSP positions
// Returns: -1 if a < b, 0 if a == b, 1 if a > b
func comparePositions(a, b protocol.Position) int {
	if a.Line < b.Line {
		return -1
	}
	if a.Line > b.Line {
		return 1
	}
	if a.Character < b.Character {
		return -1
	}
	if a.Character > b.Character {
		return 1
	}
	return 0
}

// convertFixToCodeAction converts an analyzer.Fix to an LSP CodeAction
func convertFixToCodeAction(fix analyzer.Fix, diag analyzer.Diagnostic, uri protocol.DocumentURI) protocol.CodeAction {
	// Convert analyzer.TextEdit to protocol.TextEdit
	var textEdits []protocol.TextEdit
	for _, edit := range fix.Edits {
		textEdits = append(textEdits, protocol.TextEdit{
			Range: protocol.Range{
				Start: protocol.Position{
					Line:      uint32(edit.Pos.Line - 1),
					Character: uint32(edit.Pos.Column - 1),
				},
				End: protocol.Position{
					Line:      uint32(edit.End.Line - 1),
					Character: uint32(edit.End.Column - 1),
				},
			},
			NewText: edit.NewText,
		})
	}

	// Determine code action kind based on category
	kind := protocol.QuickFix
	if diag.Category == "refactor" {
		kind = protocol.RefactorRewrite
	}

	// Convert diagnostic to LSP format
	lspDiag := protocol.Diagnostic{
		Range: protocol.Range{
			Start: protocol.Position{
				Line:      uint32(diag.Pos.Line - 1),
				Character: uint32(diag.Pos.Column - 1),
			},
			End: protocol.Position{
				Line:      uint32(diag.End.Line - 1),
				Character: uint32(diag.End.Column - 1),
			},
		},
		Severity: convertSeverityToLSP(diag.Severity),
		Code:     diag.Code,
		Source:   "dingo",
		Message:  diag.Message,
	}

	return protocol.CodeAction{
		Title:       fix.Title,
		Kind:        kind,
		Diagnostics: []protocol.Diagnostic{lspDiag},
		IsPreferred: fix.IsPreferred,
		Edit: &protocol.WorkspaceEdit{
			Changes: map[protocol.DocumentURI][]protocol.TextEdit{
				uri: textEdits,
			},
		},
	}
}

// convertSeverityToLSP converts analyzer.Severity to protocol.DiagnosticSeverity
func convertSeverityToLSP(sev analyzer.Severity) protocol.DiagnosticSeverity {
	switch sev {
	case analyzer.SeverityHint:
		return protocol.DiagnosticSeverityHint
	case analyzer.SeverityInfo:
		return protocol.DiagnosticSeverityInformation
	case analyzer.SeverityWarning:
		return protocol.DiagnosticSeverityWarning
	default:
		return protocol.DiagnosticSeverityHint
	}
}
