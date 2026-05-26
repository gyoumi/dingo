package lsp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.lsp.dev/protocol"
)

func TestErrorHoverMatchesDiagnosticRange(t *testing.T) {
	uri := "file:///test.dingo"
	server := &Server{
		config: ServerConfig{Logger: &testLogger{}},
		lastErrors: map[string][]errorHoverEntry{
			uri: {
				{
					Range: protocol.Range{
						Start: protocol.Position{Line: 1, Character: 4},
						End:   protocol.Position{Line: 1, Character: 12},
					},
					Message: "first error",
				},
				{
					Range: protocol.Range{
						Start: protocol.Position{Line: 3, Character: 1},
						End:   protocol.Position{Line: 3, Character: 8},
					},
					Message: "second error",
				},
			},
		},
	}

	hover := server.getErrorHover(uri, 4, 4)
	if hover == nil {
		t.Fatal("expected hover for second diagnostic")
	}
	if !strings.Contains(hover.Contents.Value, "second error") {
		t.Fatalf("expected second diagnostic hover, got %q", hover.Contents.Value)
	}

	if hover := server.getErrorHover(uri, 10, 1); hover != nil {
		t.Fatalf("expected no hover outside diagnostic ranges, got %q", hover.Contents.Value)
	}
}

// TestNativeHover_BasicVariable tests hover on a simple variable
func TestNativeHover_BasicVariable(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}
	fixture := setupLSPFixture(t)
	client := newFixtureClient(t, fixture)
	defer client.Shutdown()

	line, char := positionOf(t, fixture.source, "theme := loadConfig()?")
	assertHoverContains(t, client, fixture.fileURI, line, char, "theme")
}

// TestNativeHover_ErrorPropagation tests hover on error propagation variable
func TestNativeHover_ErrorPropagation(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}
	fixture := setupLSPFixture(t)
	client := newFixtureClient(t, fixture)
	defer client.Shutdown()

	line, char := positionOf(t, fixture.source, "loadConfig()?")
	char += len("loadConfig()")
	assertHoverContains(t, client, fixture.fileURI, line, char, "`?` error propagation")
}

// TestNativeHover_Operator tests hover on Dingo operators
func TestNativeHover_Operator(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}
	workspaceRoot := getWorkspaceRoot(t)
	lspBinary := getLSPBinary(t, workspaceRoot)
	buildExamples(t, workspaceRoot)
	examplePath := filepath.Join(workspaceRoot, "examples", "101_combined", "showcase.dingo")
	sourceBytes, err := os.ReadFile(examplePath)
	if err != nil {
		t.Fatalf("read showcase fixture: %v", err)
	}
	source := string(sourceBytes)
	exampleURI := "file://" + examplePath

	client := NewLSPTestClient(t, lspBinary, "--log-level", "error", "--initial-workspace-transpile=false")
	defer client.Shutdown()
	if err := client.Initialize("file://" + workspaceRoot); err != nil {
		t.Fatalf("Failed to initialize LSP: %v", err)
	}
	if err := client.OpenDocument(exampleURI, "dingo", source); err != nil {
		t.Fatalf("Failed to open transformed syntax fixture: %v", err)
	}

	line, char := positionOf(t, source, "Settings?.Language")
	assertHoverContains(t, client, exampleURI, line, char+len("Settings?"), "`?.` safe navigation")
	line, char = positionOf(t, source, "userLang ??")
	assertHoverContains(t, client, exampleURI, line, char+len("userLang "), "`??` null coalescing")
}

// TestNativeHover_NoEntity tests hover on position with no entity
func TestNativeHover_NoEntity(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}
	fixture := setupLSPFixture(t)
	client := newFixtureClient(t, fixture)
	defer client.Shutdown()

	result, err := client.Hover(fixture.fileURI, 1, 0)
	if err != nil {
		t.Fatalf("Hover failed: %v", err)
	}
	if result != nil && result.Contents.Value != "" {
		t.Fatalf("Expected empty hover on blank line, got %q", result.Contents.Value)
	}
}

// TestNativeHover_BuildError tests graceful handling of build errors
func TestNativeHover_BuildError(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}
	fixture := setupLSPFixture(t)
	client := newFixtureClient(t, fixture)
	defer client.Shutdown()

	line, char := positionOf(t, fixture.source, "describeUser(42)")
	invalid := strings.Replace(fixture.source, "describeUser(42)", "describeUser(42", 1)
	if err := client.ChangeDocument(fixture.fileURI, invalid, 2); err != nil {
		t.Fatalf("Failed to send invalid change: %v", err)
	}
	if _, err := client.Hover(fixture.fileURI, line, char); err != nil {
		t.Fatalf("Hover should not error while document has build errors: %v", err)
	}
}

// Note: Full integration tests would require:
// 1. Setting up a test Server instance
// 2. Initializing semantic manager with test transpiler
// 3. Loading test .dingo files
// 4. Verifying hover responses
//
// For now, these are placeholders. The real tests will be done via:
// - lsp-hovercheck tool (end-to-end LSP testing)
// - pkg/lsp/semantic/*_test.go (unit tests for components)
