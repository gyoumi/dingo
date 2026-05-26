package lsp

import (
	"context"
	"fmt"
	"go/scanner"
	"go/token"
	"os"
	"path/filepath"
	"testing"

	"github.com/MadAppGang/dingo/pkg/config"
	"github.com/MadAppGang/dingo/pkg/transpiler"
	"go.lsp.dev/protocol"
)

func TestParseTranspileError_NilError(t *testing.T) {
	diag := ParseTranspileError("test.dingo", nil, &SimpleFormatter{})
	if diag != nil {
		t.Errorf("expected nil diagnostic for nil error, got: %+v", diag)
	}
}

func TestParseTranspileError_TranspileError(t *testing.T) {
	err := &transpiler.TranspileError{
		File:    "test.dingo",
		Line:    5,
		Col:     10,
		Message: "unexpected token",
	}

	diag := ParseTranspileError("test.dingo", err, &SimpleFormatter{})
	if diag == nil {
		t.Fatal("expected diagnostic, got nil")
	}

	// Line should be 0-based (5-1 = 4)
	if diag.Range.Start.Line != 4 {
		t.Errorf("expected line 4 (0-based), got %d", diag.Range.Start.Line)
	}
	if diag.Severity != protocol.DiagnosticSeverityError {
		t.Errorf("expected Error severity, got %v", diag.Severity)
	}
	if diag.Source != "dingo" {
		t.Errorf("expected source 'dingo', got %q", diag.Source)
	}
	if diag.Message != "unexpected token" {
		t.Errorf("expected message 'unexpected token', got %q", diag.Message)
	}
}

func TestParseTranspileError_ScannerErrorList(t *testing.T) {
	// Simulate what pure_pipeline.go does with Go parser errors
	errList := scanner.ErrorList{
		&scanner.Error{
			Pos: token.Position{
				Filename: "test.dingo",
				Line:     2,
				Column:   11,
			},
			Msg: "expected ')', found '{'",
		},
	}
	wrappedErr := fmt.Errorf("parse error: %w", errList)

	diag := ParseTranspileError("test.dingo", wrappedErr, &SimpleFormatter{})
	if diag == nil {
		t.Fatal("expected diagnostic, got nil")
	}

	// Line should be 0-based (2-1 = 1)
	if diag.Range.Start.Line != 1 {
		t.Errorf("expected line 1 (0-based), got %d", diag.Range.Start.Line)
	}
	// Column should be 0-based (11-1 = 10)
	if diag.Range.Start.Character != 10 {
		t.Errorf("expected character 10 (0-based), got %d", diag.Range.Start.Character)
	}
	if diag.Severity != protocol.DiagnosticSeverityError {
		t.Errorf("expected Error severity, got %v", diag.Severity)
	}
	if diag.Source != "dingo" {
		t.Errorf("expected source 'dingo', got %q", diag.Source)
	}
	if diag.Message != "expected ')', found '{'" {
		t.Errorf("expected message \"expected ')', found '{'\", got %q", diag.Message)
	}
}

func TestParseTranspileDiagnostics_MultipleScannerErrorsClampToSource(t *testing.T) {
	source := []byte("package main\n\nfunc main() {\n\tfmt.Println(\"x\")\n}\n")
	errList := scanner.ErrorList{
		&scanner.Error{
			Pos: token.Position{Filename: "test.dingo", Line: 50, Column: 4},
			Msg: "expected operand",
		},
		&scanner.Error{
			Pos: token.Position{Filename: "test.dingo", Line: 51, Column: 7},
			Msg: "expected '}'",
		},
	}

	diagnostics := ParseTranspileDiagnostics("test.dingo", source, fmt.Errorf("parse error: %w", errList), &SimpleFormatter{})
	if len(diagnostics) != 2 {
		t.Fatalf("expected 2 diagnostics, got %d", len(diagnostics))
	}
	for _, diag := range diagnostics {
		if diag.Range.Start.Line >= 5 {
			t.Fatalf("diagnostic line should be clamped to source, got %d", diag.Range.Start.Line)
		}
		if diag.Range.End.Character <= diag.Range.Start.Character {
			t.Fatalf("diagnostic should have a non-empty range: %+v", diag.Range)
		}
	}
}

func TestLikelyDelimiterErrorPositionFindsMissingParen(t *testing.T) {
	source := []byte(`package main

func main() {
	description, err := describeUser(42
	if err != nil {
		panic(err)
	}
}
`)

	line, col, ok := likelyDelimiterErrorPosition(source, "expected operand, found 'if'")
	if !ok {
		t.Fatal("expected likely delimiter position")
	}
	if line != 4 {
		t.Fatalf("expected missing delimiter on line 4, got %d", line)
	}
	if col == 0 {
		t.Fatal("expected non-zero column for missing delimiter")
	}
}

func TestNormalizeDirectDingoDiagnosticsRelocatesUndefinedIdentifiers(t *testing.T) {
	source := `package main

func main() {
	description, err := describeUser(42)
	if err != nil {
		panic(err)
	}
	ilfajsdfjh
	hello()
	hhello()
	fmt.Println(description)
}
`
	uri := "file:///tmp/main.dingo"
	server := &Server{
		config:     ServerConfig{Logger: &testLogger{}},
		docManager: NewIncrementalDocumentManager(&testLogger{}),
	}
	if err := server.docManager.OpenDocument(uri, source); err != nil {
		t.Fatalf("open document: %v", err)
	}

	diagnostics := []protocol.Diagnostic{
		{
			Range:   protocol.Range{Start: protocol.Position{Line: 11, Character: 0}, End: protocol.Position{Line: 11, Character: 1}},
			Message: "undefined: ilfajsdfjh",
		},
		{
			Range:   protocol.Range{Start: protocol.Position{Line: 11, Character: 0}, End: protocol.Position{Line: 11, Character: 1}},
			Message: "undefined: hhello",
		},
	}

	normalized := server.normalizeDirectDingoDiagnostics(protocol.DocumentURI(uri), diagnostics)
	if normalized[0].Range.Start.Line != 7 {
		t.Fatalf("expected ilfajsdfjh diagnostic on line 7, got %+v", normalized[0].Range)
	}
	if got := normalized[0].Range.End.Character - normalized[0].Range.Start.Character; got != uint32(len("ilfajsdfjh")) {
		t.Fatalf("expected ilfajsdfjh diagnostic to cover full identifier, got width %d", got)
	}
	if normalized[1].Range.Start.Line != 9 {
		t.Fatalf("expected hhello diagnostic on line 9, got %+v", normalized[1].Range)
	}
	if got := normalized[1].Range.End.Character - normalized[1].Range.Start.Character; got != uint32(len("hhello")) {
		t.Fatalf("expected hhello diagnostic to cover full identifier, got width %d", got)
	}
}

func TestNormalizeDirectDingoDiagnosticsHandlesMixedFinalBraceErrors(t *testing.T) {
	source := `package main

func main() {
	description, err := describeUser(42
	if err != nil {
		panic(err)
	}
	unknownCall()
}
`
	uri := "file:///tmp/main.dingo"
	server := &Server{
		config:     ServerConfig{Logger: &testLogger{}},
		docManager: NewIncrementalDocumentManager(&testLogger{}),
	}
	if err := server.docManager.OpenDocument(uri, source); err != nil {
		t.Fatalf("open document: %v", err)
	}

	diagnostics := []protocol.Diagnostic{
		{
			Range:   protocol.Range{Start: protocol.Position{Line: 8, Character: 0}, End: protocol.Position{Line: 8, Character: 1}},
			Message: "missing ',' before newline in argument list",
		},
		{
			Range:   protocol.Range{Start: protocol.Position{Line: 8, Character: 0}, End: protocol.Position{Line: 8, Character: 1}},
			Message: "undefined: unknownCall",
		},
	}

	normalized := server.normalizeDirectDingoDiagnostics(protocol.DocumentURI(uri), diagnostics)
	if normalized[0].Range.Start.Line != 3 {
		t.Fatalf("expected delimiter diagnostic on line 3, got %+v", normalized[0].Range)
	}
	if normalized[1].Range.Start.Line != 7 {
		t.Fatalf("expected unknownCall diagnostic on line 7, got %+v", normalized[1].Range)
	}
	if got := normalized[1].Range.End.Character - normalized[1].Range.Start.Character; got != uint32(len("unknownCall")) {
		t.Fatalf("expected unknownCall diagnostic to cover full identifier, got width %d", got)
	}
}

func TestLiveDocumentContentSurvivesInvalidFullChanges(t *testing.T) {
	uri := "file:///tmp/main.dingo"
	server := &Server{
		config:          ServerConfig{Logger: &testLogger{}},
		documentContent: make(map[string]string),
		docManager:      NewIncrementalDocumentManager(&testLogger{}),
	}
	server.setDocumentContent(uri, "package main\nfunc main() {}\n")

	latest := "package main\nfunc main() {\n\tbroken(\n}\n"
	server.updateDocumentContent(uri, []protocol.TextDocumentContentChangeEvent{{Text: latest}})
	source, err := server.getDocumentSource(uri)
	if err != nil {
		t.Fatalf("get source: %v", err)
	}
	if string(source) != latest {
		t.Fatalf("expected latest invalid buffer, got %q", string(source))
	}
}

func TestParseTranspileError_GenericError(t *testing.T) {
	err := fmt.Errorf("some generic error")

	diag := ParseTranspileError("test.dingo", err, &SimpleFormatter{})
	if diag == nil {
		t.Fatal("expected diagnostic, got nil")
	}

	// Generic errors should be at line 0
	if diag.Range.Start.Line != 0 {
		t.Errorf("expected line 0 for generic error, got %d", diag.Range.Start.Line)
	}
	if diag.Message != "some generic error" {
		t.Errorf("expected message 'some generic error', got %q", diag.Message)
	}
}

func TestParseTranspileError_WrappedTranspileError(t *testing.T) {
	innerErr := &transpiler.TranspileError{
		File:    "test.dingo",
		Line:    10,
		Col:     5,
		Message: "cannot infer type",
	}
	wrappedErr := fmt.Errorf("AST transform error: %w", innerErr)

	diag := ParseTranspileError("test.dingo", wrappedErr, &SimpleFormatter{})
	if diag == nil {
		t.Fatal("expected diagnostic, got nil")
	}

	// Should unwrap to the TranspileError and use its position
	if diag.Range.Start.Line != 9 { // 0-based
		t.Errorf("expected line 9 (0-based), got %d", diag.Range.Start.Line)
	}
	if diag.Message != "cannot infer type" {
		t.Errorf("expected message 'cannot infer type', got %q", diag.Message)
	}
}

func TestAutoTranspilerBatchFileChangeConcurrent(t *testing.T) {
	tempDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tempDir, "go.mod"), []byte("module example.com/lspbatch\n\ngo 1.23\n"), 0644); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.Build.Shadow = false
	cfg.Build.OutDir = ""

	logger := &testLogger{}
	mapCache, err := NewSourceMapCacheWithConfig(logger, cfg)
	if err != nil {
		t.Fatalf("NewSourceMapCacheWithConfig: %v", err)
	}

	server := &Server{
		config:         ServerConfig{Logger: logger},
		dingoConfig:    cfg,
		mapCache:       mapCache,
		workspacePath:  tempDir,
		lintDiags:      make(map[string][]protocol.Diagnostic),
		goplsDiags:     make(map[string][]protocol.Diagnostic),
		transpileDiags: make(map[string][]protocol.Diagnostic),
		parseDiags:     make(map[string][]protocol.Diagnostic),
	}
	autoTranspiler := NewAutoTranspiler(logger, mapCache, nil, server)
	autoTranspiler.ReinitializeWithConfig(cfg)
	server.transpiler = autoTranspiler

	files := []string{
		filepath.Join(tempDir, "file_a.dingo"),
		filepath.Join(tempDir, "file_b.dingo"),
		filepath.Join(tempDir, "file_c.dingo"),
		filepath.Join(tempDir, "file_d.dingo"),
	}
	for i, file := range files {
		source := fmt.Sprintf(`package main

import "fmt"

func Value%d() string {
	return fmt.Sprintf("value-%d")
}
`, i, i)
		if err := os.WriteFile(file, []byte(source), 0644); err != nil {
			t.Fatalf("write %s: %v", file, err)
		}
	}

	autoTranspiler.OnBatchFileChange(context.Background(), files)

	for _, dingoFile := range files {
		goFile := filepath.Join(tempDir, filepath.Base(dingoFile[:len(dingoFile)-len(".dingo")]+".go"))
		if _, err := os.Stat(goFile); err != nil {
			t.Fatalf("expected generated Go file %s: %v", goFile, err)
		}
	}
}
