package lsp

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These tests require the dingo-lsp binary to be built.
// Run: go build -o bin/dingo-lsp ./cmd/dingo-lsp
// Then: go test ./pkg/lsp/... -run TestLSP -v

func getWorkspaceRoot(t *testing.T) string {
	t.Helper()

	// Find workspace root by looking for go.mod
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Failed to get working directory: %v", err)
	}

	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("Could not find workspace root (go.mod)")
		}
		dir = parent
	}
}

func getLSPBinary(t *testing.T, workspaceRoot string) string {
	t.Helper()

	binary := filepath.Join(workspaceRoot, "bin", "dingo-lsp")
	if _, err := os.Stat(binary); os.IsNotExist(err) {
		t.Skipf("dingo-lsp binary not found at %s. Run: go build -o bin/dingo-lsp ./cmd/dingo-lsp", binary)
	}
	return binary
}

func buildExamples(t *testing.T, workspaceRoot string) {
	t.Helper()

	// Build the examples to generate .go and .dmap files
	dingoBinary := filepath.Join(workspaceRoot, "bin", "dingo")
	if _, err := os.Stat(dingoBinary); os.IsNotExist(err) {
		t.Skipf("dingo binary not found at %s. Run: go build -o bin/dingo ./cmd/dingo", dingoBinary)
	}

	// Build example 101_combined (has 35 mapping entries for meaningful tests)
	exampleDir := filepath.Join(workspaceRoot, "examples", "101_combined")
	cmd := exec.Command(dingoBinary, "go", "--no-mascot", "showcase.dingo")
	cmd.Dir = exampleDir
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Logf("Build output: %s", string(output))
		// Don't fail - the .go files might already exist
	}
}

type lspFixture struct {
	repoRoot     string
	workspace    string
	workspaceURI string
	filePath     string
	fileURI      string
	source       string
	lspBinary    string
}

func setupLSPFixture(t *testing.T) lspFixture {
	t.Helper()

	repoRoot := getWorkspaceRoot(t)
	lspBinary := getLSPBinary(t, repoRoot)
	dingoBinary := filepath.Join(repoRoot, "bin", "dingo")
	if _, err := os.Stat(dingoBinary); os.IsNotExist(err) {
		t.Skipf("dingo binary not found at %s. Run: go build -o bin/dingo ./cmd/dingo", dingoBinary)
	}

	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "go.mod"), []byte("module example.com/lspfixture\n\ngo 1.23\n"), 0644); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "dingo.toml"), []byte(`[sourcemaps]
enabled = true
format = "separate"

[build]
shadow = true
outdir = "build"
`), 0644); err != nil {
		t.Fatalf("write dingo.toml: %v", err)
	}

	source := `package main

import "fmt"

type User struct {
	Name string
	Settings *Settings
}

type Settings struct {
	Language string
}

func makeUser() User {
	return User{Name: "Ada", Settings: &Settings{Language: "en"}}
}

func loadConfig() (string, error) {
	return "dark", nil
}

func describeUser(id int) (string, error) {
	theme := loadConfig()?
	user := makeUser()
	return fmt.Sprintf("%s:%s:%d", user.Name, theme, id), nil
}

func legacyDescribeUser(id int) (string, error) {
	theme, err := loadConfig()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s:%d", theme, id), nil
}

func main() {
	description, err := describeUser(42)
	if err != nil {
		panic(err)
	}
	user := makeUser()
	fmt.Println(description, user.Name)
}
`
	filePath := filepath.Join(workspace, "main.dingo")
	if err := os.WriteFile(filePath, []byte(source), 0644); err != nil {
		t.Fatalf("write fixture source: %v", err)
	}

	cmd := exec.Command(dingoBinary, "build", "--no-mascot", filePath)
	cmd.Dir = workspace
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fixture: %v\n%s", err, output)
	}

	dmapPath := filepath.Join(workspace, ".dmap", "main.dmap")
	if info, err := os.Stat(dmapPath); err != nil {
		t.Fatalf("expected fixture source map %s: %v", dmapPath, err)
	} else if info.Size() <= 36 {
		t.Fatalf("expected fixture .dmap entries, got header-only file")
	}

	return lspFixture{
		repoRoot:     repoRoot,
		workspace:    workspace,
		workspaceURI: "file://" + workspace,
		filePath:     filePath,
		fileURI:      "file://" + filePath,
		source:       source,
		lspBinary:    lspBinary,
	}
}

func newFixtureClient(t *testing.T, fixture lspFixture) *LSPTestClient {
	t.Helper()

	client := NewLSPTestClient(t, fixture.lspBinary,
		"--log-level", "error",
		"--initial-workspace-transpile=false",
	)
	if err := client.Initialize(fixture.workspaceURI); err != nil {
		_ = client.Shutdown()
		t.Fatalf("Failed to initialize LSP: %v", err)
	}
	if err := client.OpenDocument(fixture.fileURI, "dingo", fixture.source); err != nil {
		_ = client.Shutdown()
		t.Fatalf("Failed to open fixture document: %v", err)
	}
	return client
}

func positionOf(t *testing.T, source, needle string) (int, int) {
	t.Helper()

	offset := strings.Index(source, needle)
	if offset < 0 {
		t.Fatalf("fixture source does not contain %q", needle)
	}

	line := 0
	lineStart := 0
	for i, r := range source[:offset] {
		if r == '\n' {
			line++
			lineStart = i + 1
		}
	}
	return line, offset - lineStart
}

func TestLSPHover(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	fixture := setupLSPFixture(t)
	client := newFixtureClient(t, fixture)
	defer client.Shutdown()

	line, char := positionOf(t, fixture.source, "user := makeUser")
	result, err := client.Hover(fixture.fileURI, line, char)
	if err != nil {
		t.Fatalf("Hover request failed: %v", err)
	}
	if result == nil || result.Contents.Value == "" {
		t.Fatalf("Expected hover content for fixture variable, got nil/empty")
	}
	if !strings.Contains(result.Contents.Value, "user") {
		t.Fatalf("Hover content %q does not mention user", result.Contents.Value)
	}
}

func TestLSPCompletion(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	fixture := setupLSPFixture(t)
	client := newFixtureClient(t, fixture)
	defer client.Shutdown()

	line, char := positionOf(t, fixture.source, "user.Name")
	char += len("user.")
	result, err := client.Completion(fixture.fileURI, line, char)
	if err != nil {
		t.Fatalf("Completion request failed: %v", err)
	}
	if result == nil || len(result.Items) == 0 {
		t.Fatalf("Expected completion items for user., got nil/empty")
	}
	for _, item := range result.Items {
		if item.Label == "Name" {
			if item.Kind == 0 || item.Detail == "" {
				t.Fatalf("Expected completion metadata for Name, got %#v", item)
			}
			return
		}
	}
	t.Fatalf("Expected completion item Name, got %#v", result.Items)
}

func TestLSPPackageSelectorCompletion(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	fixture := setupLSPFixture(t)
	client := newFixtureClient(t, fixture)
	defer client.Shutdown()

	line, char := positionOf(t, fixture.source, "fmt.Println")
	char += len("fmt.")
	result, err := client.Completion(fixture.fileURI, line, char)
	if err != nil {
		t.Fatalf("Completion request failed: %v", err)
	}
	if result == nil || len(result.Items) == 0 {
		t.Fatalf("Expected completion items for fmt., got nil/empty")
	}
	for _, item := range result.Items {
		if item.Label == "Println" {
			if item.Kind == 0 || item.Detail != "fmt" {
				t.Fatalf("Expected fmt.Println completion metadata, got %#v", item)
			}
			return
		}
	}
	t.Fatalf("Expected completion item Println for fmt., got %#v", result.Items)
}

func TestLSPCompletionItemMetadataForLocalAndImportedSelectors(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	fixture := setupLSPFixture(t)
	client := newFixtureClient(t, fixture)
	defer client.Shutdown()

	line, char := positionOf(t, fixture.source, "user.Name")
	char += len("user.")
	result, err := client.Completion(fixture.fileURI, line, char)
	if err != nil {
		t.Fatalf("Completion request failed: %v", err)
	}
	name := completionItem(result, "Name")
	if name == nil {
		t.Fatalf("Expected Name completion item, got %#v", result)
	}
	if name.Kind == 0 || name.Detail != "User" {
		t.Fatalf("Expected Name field metadata to describe User, got %#v", name)
	}

	line, char = positionOf(t, fixture.source, "fmt.Sprintf")
	char += len("fmt.")
	result, err = client.Completion(fixture.fileURI, line, char)
	if err != nil {
		t.Fatalf("Completion request failed: %v", err)
	}
	sprintf := completionItem(result, "Sprintf")
	if sprintf == nil {
		t.Fatalf("Expected Sprintf completion item, got %#v", result)
	}
	if sprintf.Kind == 0 || sprintf.Detail != "fmt" {
		t.Fatalf("Expected Sprintf metadata to describe fmt package, got %#v", sprintf)
	}
}

func TestLSPDefinition(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	fixture := setupLSPFixture(t)
	client := newFixtureClient(t, fixture)
	defer client.Shutdown()

	line, char := positionOf(t, fixture.source, "makeUser()")
	locations, err := client.Definition(fixture.fileURI, line, char)
	if err != nil {
		t.Fatalf("Definition request failed: %v", err)
	}
	if len(locations) == 0 {
		t.Fatalf("Expected definition location for makeUser, got none")
	}
	if !strings.HasSuffix(locations[0].URI, "main.dingo") {
		t.Fatalf("Expected definition translated to main.dingo, got %s", locations[0].URI)
	}
}

func TestLSPDefinitionForTransformedCall(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	fixture := setupLSPFixture(t)
	client := newFixtureClient(t, fixture)
	defer client.Shutdown()

	line, char := positionOf(t, fixture.source, "describeUser(42)")
	locations, err := client.Definition(fixture.fileURI, line, char)
	if err != nil {
		t.Fatalf("Definition request failed: %v", err)
	}
	if len(locations) == 0 {
		t.Fatalf("Expected definition location for describeUser, got none")
	}
	if !strings.HasSuffix(locations[0].URI, "main.dingo") {
		t.Fatalf("Expected definition translated to main.dingo, got %s", locations[0].URI)
	}
	wantLine, _ := positionOf(t, fixture.source, "func describeUser")
	if locations[0].Range.Start.Line != wantLine {
		t.Fatalf("Expected describeUser definition on line %d, got line %d", wantLine, locations[0].Range.Start.Line)
	}
}

func TestLSPReferencesForDingoFunction(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	fixture := setupLSPFixture(t)
	client := newFixtureClient(t, fixture)
	defer client.Shutdown()

	line, char := positionOf(t, fixture.source, "describeUser(42)")
	locations, err := client.References(fixture.fileURI, line, char)
	if err != nil {
		t.Fatalf("References request failed: %v", err)
	}
	if len(locations) < 2 {
		t.Fatalf("Expected declaration and call references for describeUser, got %#v", locations)
	}
	for _, loc := range locations {
		if !strings.HasSuffix(loc.URI, "main.dingo") {
			t.Fatalf("Expected Dingo reference location, got %s", loc.URI)
		}
	}
}

func TestLSPTypeDefinitionForLocalVariable(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	fixture := setupLSPFixture(t)
	client := newFixtureClient(t, fixture)
	defer client.Shutdown()

	line, char := positionOf(t, fixture.source, "user.Name")
	locations, err := client.TypeDefinition(fixture.fileURI, line, char)
	if err != nil {
		t.Fatalf("TypeDefinition request failed: %v", err)
	}
	if len(locations) == 0 {
		t.Fatalf("Expected type definition for user, got none")
	}
	wantLine, _ := positionOf(t, fixture.source, "type User struct")
	if locations[0].Range.Start.Line != wantLine {
		t.Fatalf("Expected type definition on User line %d, got %+v", wantLine, locations[0])
	}
}

func TestLSPDocumentAndWorkspaceSymbols(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	fixture := setupLSPFixture(t)
	client := newFixtureClient(t, fixture)
	defer client.Shutdown()

	docSymbols, err := client.DocumentSymbol(fixture.fileURI)
	if err != nil {
		t.Fatalf("DocumentSymbol request failed: %v", err)
	}
	if !documentSymbolsContain(docSymbols, "describeUser") || !documentSymbolsContain(docSymbols, "User") {
		t.Fatalf("Expected describeUser and User document symbols, got %#v", docSymbols)
	}

	workspaceSymbols, err := client.WorkspaceSymbol("describeUser")
	if err != nil {
		t.Fatalf("WorkspaceSymbol request failed: %v", err)
	}
	if len(workspaceSymbols) == 0 {
		t.Fatalf("Expected workspace symbol for describeUser, got none")
	}
	for _, sym := range workspaceSymbols {
		if sym.Name == "describeUser" && strings.HasSuffix(sym.Location.URI, "main.dingo") {
			return
		}
	}
	t.Fatalf("Expected workspace symbol translated to main.dingo, got %#v", workspaceSymbols)
}

func TestLSPFormattingReturnsDocumentEdit(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	fixture := setupLSPFixture(t)
	messy := strings.Replace(fixture.source, "func main() {\n", "func main(){\n", 1)
	client := NewLSPTestClient(t, fixture.lspBinary,
		"--log-level", "error",
		"--initial-workspace-transpile=false",
	)
	defer client.Shutdown()
	if err := client.Initialize(fixture.workspaceURI); err != nil {
		t.Fatalf("Failed to initialize LSP: %v", err)
	}
	if err := client.OpenDocument(fixture.fileURI, "dingo", messy); err != nil {
		t.Fatalf("Failed to open fixture document: %v", err)
	}
	edits, err := client.Formatting(fixture.fileURI)
	if err != nil {
		t.Fatalf("Formatting request failed: %v", err)
	}
	if len(edits) == 0 {
		t.Fatalf("Expected formatting edit for messy source")
	}
	if !strings.Contains(edits[0].NewText, "func main() {") {
		t.Fatalf("Expected formatted source to restore main spacing, edit=%q", edits[0].NewText)
	}
}

func TestLSPCodeActionForRefactorAndAutoImport(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	fixture := setupLSPFixture(t)
	client := newFixtureClient(t, fixture)
	defer client.Shutdown()

	refactorSource := `package main

import "fmt"

func loadConfig() (string, error) {
	return "dark", nil
}

func main() (string, error) {
	theme, err := loadConfig()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s", theme), nil
}
`
	if err := client.ChangeDocument(fixture.fileURI, refactorSource, 2); err != nil {
		t.Fatalf("Failed to send refactor source: %v", err)
	}
	startLine, startChar := positionOf(t, refactorSource, "theme, err := loadConfig()")
	endLine, endChar := positionOf(t, refactorSource, "return fmt.Sprintf(\"%s\", theme), nil")
	actions, err := client.CodeAction(fixture.fileURI, Range{
		Start: Position{Line: startLine, Character: startChar},
		End:   Position{Line: endLine, Character: endChar},
	}, nil)
	if err != nil {
		t.Fatalf("CodeAction request failed: %v", err)
	}
	if !codeActionsContain(actions, "Use ? operator") {
		t.Fatalf("Expected ? operator refactor action, got %#v", actions)
	}

	diag := LSPDiagnostic{
		Range:   Range{Start: Position{Line: 0, Character: 0}, End: Position{Line: 0, Character: 7}},
		Message: "undefined: strings",
		Source:  "dingo",
	}
	actions, err = client.CodeAction(fixture.fileURI, diag.Range, []LSPDiagnostic{diag})
	if err != nil {
		t.Fatalf("CodeAction auto-import request failed: %v", err)
	}
	if !codeActionsContain(actions, "Import strings") {
		t.Fatalf("Expected strings auto-import action, got %#v", actions)
	}
}

func TestLSPCallHierarchyPrepare(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	fixture := setupLSPFixture(t)
	client := newFixtureClient(t, fixture)
	defer client.Shutdown()

	line, char := positionOf(t, fixture.source, "describeUser(42)")
	items, err := client.PrepareCallHierarchy(fixture.fileURI, line, char)
	if err != nil {
		t.Fatalf("PrepareCallHierarchy request failed: %v", err)
	}
	if len(items) == 0 {
		t.Fatalf("Expected call hierarchy item for describeUser")
	}
	for _, item := range items {
		if item.Name == "describeUser" && strings.HasSuffix(item.URI, "main.dingo") {
			return
		}
	}
	t.Fatalf("Expected Dingo call hierarchy item for describeUser, got %#v", items)
}

func TestLSPTranspileDiagnosticsStayWithinDocument(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	fixture := setupLSPFixture(t)
	client := NewLSPTestClient(t, fixture.lspBinary,
		"--log-level", "error",
		"--initial-workspace-transpile=false",
	)
	defer client.Shutdown()

	if err := client.Initialize(fixture.workspaceURI); err != nil {
		t.Fatalf("Failed to initialize LSP: %v", err)
	}

	invalidSource := strings.Replace(fixture.source, "describeUser(42)", "describeUser(42", 1)
	if err := client.OpenDocument(fixture.fileURI, "dingo", invalidSource); err != nil {
		t.Fatalf("Failed to open invalid document: %v", err)
	}
	diagnostics, err := client.WaitForDiagnostics(fixture.fileURI, 5*time.Second)
	if err != nil {
		t.Fatalf("Failed waiting for diagnostics: %v", err)
	}
	lineCount := strings.Count(invalidSource, "\n") + 1
	for _, diag := range diagnostics {
		if diag.Range.Start.Line >= lineCount {
			t.Fatalf("diagnostic line should be inside source document: line=%d lineCount=%d diag=%+v",
				diag.Range.Start.Line, lineCount, diag)
		}
		if diag.Range.End.Character <= diag.Range.Start.Character {
			t.Fatalf("diagnostic should have a non-empty range: %+v", diag)
		}
	}
}

func TestLSPDiagnosticsClearAfterFullAndIncrementalFixes(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	fixture := setupLSPFixture(t)
	client := NewLSPTestClient(t, fixture.lspBinary,
		"--log-level", "error",
		"--initial-workspace-transpile=false",
	)
	defer client.Shutdown()
	if err := client.Initialize(fixture.workspaceURI); err != nil {
		t.Fatalf("Failed to initialize LSP: %v", err)
	}

	invalidSource := strings.Replace(fixture.source, "describeUser(42)", "describeUser(42", 1)
	if err := client.OpenDocument(fixture.fileURI, "dingo", invalidSource); err != nil {
		t.Fatalf("Failed to open invalid document: %v", err)
	}
	diagnostics, err := client.WaitForDiagnostics(fixture.fileURI, 5*time.Second)
	if err != nil {
		t.Fatalf("Failed waiting for diagnostics: %v", err)
	}
	if diagnostics[0].Message == "" || diagnostics[0].Source == "" || diagnostics[0].Severity == 0 {
		t.Fatalf("Expected diagnostic metadata to be populated, got %+v", diagnostics[0])
	}

	if err := client.ChangeDocument(fixture.fileURI, fixture.source, 2); err != nil {
		t.Fatalf("Failed to send full-document fix: %v", err)
	}
	if _, err := client.WaitForDiagnosticsMatching(fixture.fileURI, 5*time.Second, func(diagnostics []LSPDiagnostic) bool {
		return len(diagnostics) == 0
	}); err != nil {
		t.Fatalf("Expected diagnostics to clear after full change: %v", err)
	}

	line, char := positionOf(t, fixture.source, "describeUser(42)")
	deleteParen := Range{
		Start: Position{Line: line, Character: char + len("describeUser(42")},
		End:   Position{Line: line, Character: char + len("describeUser(42)")},
	}
	if err := client.ChangeDocumentRange(fixture.fileURI, deleteParen, "", 3); err != nil {
		t.Fatalf("Failed to send incremental break: %v", err)
	}
	if _, err := client.WaitForDiagnostics(fixture.fileURI, 5*time.Second); err != nil {
		t.Fatalf("Expected diagnostics after incremental break: %v", err)
	}
	insertParen := Range{
		Start: Position{Line: line, Character: char + len("describeUser(42")},
		End:   Position{Line: line, Character: char + len("describeUser(42")},
	}
	if err := client.ChangeDocumentRange(fixture.fileURI, insertParen, ")", 4); err != nil {
		t.Fatalf("Failed to send incremental fix: %v", err)
	}
	if _, err := client.WaitForDiagnosticsMatching(fixture.fileURI, 5*time.Second, func(diagnostics []LSPDiagnostic) bool {
		return len(diagnostics) == 0
	}); err != nil {
		t.Fatalf("Expected diagnostics to clear after incremental fix: %v", err)
	}
}

func TestLSPSemanticDiagnosticsAndHoverMetadata(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	fixture := setupLSPFixture(t)
	client := NewLSPTestClient(t, fixture.lspBinary,
		"--log-level", "error",
		"--initial-workspace-transpile=false",
	)
	defer client.Shutdown()
	if err := client.Initialize(fixture.workspaceURI); err != nil {
		t.Fatalf("Failed to initialize LSP: %v", err)
	}

	semanticSource := strings.Replace(fixture.source, "describeUser(42)", "describeUser()", 1)
	semanticSource = strings.Replace(semanticSource, "user.Name)", "user.Missing)", 1)
	if err := client.OpenDocument(fixture.fileURI, "dingo", semanticSource); err != nil {
		t.Fatalf("Failed to open semantic-error document: %v", err)
	}
	diagnostics, err := client.WaitForDiagnostics(fixture.fileURI, 8*time.Second)
	if err != nil {
		t.Fatalf("Failed waiting for semantic diagnostics: %v", err)
	}
	messages := make([]string, 0, len(diagnostics))
	for _, diag := range diagnostics {
		messages = append(messages, diag.Message)
		if diag.Range.End.Character <= diag.Range.Start.Character && diag.Range.End.Line == diag.Range.Start.Line {
			t.Fatalf("Expected semantic diagnostic to have non-empty range: %+v", diag)
		}
		if diag.Source == "" {
			t.Fatalf("Expected semantic diagnostic source metadata: %+v", diag)
		}
	}
	joined := strings.Join(messages, "\n")
	if !strings.Contains(joined, "describeUser") && !strings.Contains(joined, "Missing") {
		t.Fatalf("Expected wrong-argument or invalid-field semantic diagnostic, got %q", joined)
	}

	for _, diag := range diagnostics {
		if !strings.Contains(diag.Message, "describeUser") && !strings.Contains(diag.Message, "Missing") {
			continue
		}
		hover, err := client.Hover(fixture.fileURI, diag.Range.Start.Line, diag.Range.Start.Character)
		if err != nil {
			t.Fatalf("Diagnostic hover failed: %v", err)
		}
		if hover == nil || hover.Contents.Value == "" {
			t.Fatalf("Expected hover content for semantic diagnostic %+v", diag)
		}
		return
	}
}

func TestLSPMultiFileDiagnostics(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	fixture := setupLSPFixture(t)
	secondSource := `package main

func helperMessage() string {
	return describeUser()
}
`
	secondPath := filepath.Join(fixture.workspace, "helper.dingo")
	if err := os.WriteFile(secondPath, []byte(secondSource), 0644); err != nil {
		t.Fatalf("write second fixture source: %v", err)
	}
	secondURI := "file://" + secondPath

	client := NewLSPTestClient(t, fixture.lspBinary,
		"--log-level", "error",
		"--initial-workspace-transpile=false",
	)
	defer client.Shutdown()
	if err := client.Initialize(fixture.workspaceURI); err != nil {
		t.Fatalf("Failed to initialize LSP: %v", err)
	}
	if err := client.OpenDocument(fixture.fileURI, "dingo", fixture.source); err != nil {
		t.Fatalf("Failed to open main fixture: %v", err)
	}
	if err := client.OpenDocument(secondURI, "dingo", secondSource); err != nil {
		t.Fatalf("Failed to open second fixture: %v", err)
	}
	diagnostics, err := client.WaitForDiagnostics(secondURI, 8*time.Second)
	if err != nil {
		t.Fatalf("Failed waiting for second-file diagnostics: %v", err)
	}
	for _, diag := range diagnostics {
		if strings.Contains(diag.Message, "describeUser") {
			return
		}
	}
	t.Fatalf("Expected multi-file wrong-argument diagnostic, got %+v", diagnostics)
}

func TestLSPCloseReopenAndRapidEditWorkflow(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	fixture := setupLSPFixture(t)
	client := newFixtureClient(t, fixture)
	defer client.Shutdown()

	if err := client.CloseDocument(fixture.fileURI); err != nil {
		t.Fatalf("Failed to close document: %v", err)
	}
	if err := client.OpenDocument(fixture.fileURI, "dingo", fixture.source); err != nil {
		t.Fatalf("Failed to reopen document: %v", err)
	}
	line, char := positionOf(t, fixture.source, "fmt.Println")
	char += len("fmt.")
	completion, err := client.Completion(fixture.fileURI, line, char)
	if err != nil {
		t.Fatalf("Completion after reopen failed: %v", err)
	}
	if completionItem(completion, "Println") == nil {
		t.Fatalf("Expected Println completion after reopen, got %#v", completion)
	}

	invalid := strings.Replace(fixture.source, "describeUser(42)", "describeUser(42", 1)
	for version := 2; version < 10; version += 2 {
		if err := client.ChangeDocument(fixture.fileURI, invalid, version); err != nil {
			t.Fatalf("Rapid invalid change failed: %v", err)
		}
		if err := client.ChangeDocument(fixture.fileURI, fixture.source, version+1); err != nil {
			t.Fatalf("Rapid valid change failed: %v", err)
		}
	}
	if _, err := client.WaitForDiagnosticsMatching(fixture.fileURI, 8*time.Second, func(diagnostics []LSPDiagnostic) bool {
		return len(diagnostics) == 0
	}); err != nil {
		t.Fatalf("Expected diagnostics to clear after rapid edits: %v", err)
	}
}

func TestLSPInitialWorkspaceTranspileWorkflow(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	fixture := setupLSPFixture(t)
	client := NewLSPTestClient(t, fixture.lspBinary,
		"--log-level", "error",
		"--initial-workspace-transpile=true",
	)
	defer client.Shutdown()
	if err := client.Initialize(fixture.workspaceURI); err != nil {
		t.Fatalf("Failed to initialize LSP with initial workspace transpile: %v", err)
	}
	if err := client.OpenDocument(fixture.fileURI, "dingo", fixture.source); err != nil {
		t.Fatalf("Failed to open fixture document: %v", err)
	}
	line, char := positionOf(t, fixture.source, "describeUser(42)")
	locations, err := client.Definition(fixture.fileURI, line, char)
	if err != nil {
		t.Fatalf("Definition after initial workspace transpile failed: %v", err)
	}
	if len(locations) == 0 {
		t.Fatalf("Expected definition after initial workspace transpile")
	}
}

func TestLSPRenameAndSignatureHelp(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	fixture := setupLSPFixture(t)
	client := newFixtureClient(t, fixture)
	defer client.Shutdown()

	line, char := positionOf(t, fixture.source, "theme := loadConfig()?")
	prepareRange, err := client.PrepareRename(fixture.fileURI, line, char)
	if err != nil {
		t.Fatalf("PrepareRename request failed: %v", err)
	}
	if prepareRange == nil || prepareRange.End.Character <= prepareRange.Start.Character {
		t.Fatalf("Expected non-empty prepareRename range, got %#v", prepareRange)
	}
	changes, err := client.Rename(fixture.fileURI, line, char, "themeName")
	if err != nil {
		t.Fatalf("Rename request failed: %v", err)
	}
	if len(changes[fixture.fileURI]) < 2 {
		t.Fatalf("Expected rename edits for declaration and uses, got %#v", changes)
	}

	sigLine, sigChar := positionOf(t, fixture.source, "describeUser(42)")
	sigChar += len("describeUser(")
	help, err := client.SignatureHelp(fixture.fileURI, sigLine, sigChar)
	if err != nil {
		t.Fatalf("SignatureHelp request failed: %v", err)
	}
	if help == nil || !strings.Contains(help.Signatures[0].Label, "describeUser(id int)") {
		t.Fatalf("Expected local function signature help, got %#v", help)
	}

	fmtLine, fmtChar := positionOf(t, fixture.source, "fmt.Sprintf(\"%s:%s:%d\"")
	fmtChar += len("fmt.Sprintf(")
	help, err = client.SignatureHelp(fixture.fileURI, fmtLine, fmtChar)
	if err != nil {
		t.Fatalf("SignatureHelp request for fmt.Sprintf failed: %v", err)
	}
	if help == nil || !strings.Contains(help.Signatures[0].Label, "func Sprintf") {
		t.Fatalf("Expected imported function signature help, got %#v", help)
	}
}

// TestLSPServerStartup verifies the LSP server starts and responds to initialize
func TestLSPServerStartup(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	fixture := setupLSPFixture(t)
	client := NewLSPTestClient(t, fixture.lspBinary, "--log-level", "error", "--initial-workspace-transpile=false")
	defer client.Shutdown()

	if err := client.Initialize(fixture.workspaceURI); err != nil {
		t.Fatalf("Failed to initialize LSP server: %v", err)
	}

	t.Log("LSP server started and initialized successfully")
}

// TestLSPSourceMapIntegration tests that source maps are being loaded
func TestLSPSourceMapIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	fixture := setupLSPFixture(t)

	dmapPath := filepath.Join(fixture.workspace, ".dmap", "main.dmap")
	if _, err := os.Stat(dmapPath); os.IsNotExist(err) {
		t.Fatalf(".dmap file not found at %s", dmapPath)
	}

	// Verify the .dmap has entries (check file size > header size of 36 bytes)
	info, err := os.Stat(dmapPath)
	if err != nil {
		t.Fatalf("Failed to stat .dmap file: %v", err)
	}
	if info.Size() <= 36 {
		t.Fatalf("Expected .dmap file with entries, got size %d bytes (header-only)", info.Size())
	}
	t.Logf(".dmap file size: %d bytes (has mapping entries)", info.Size())

	client := newFixtureClient(t, fixture)
	defer client.Shutdown()

	line, char := positionOf(t, fixture.source, "user := makeUser")
	result, err := client.Hover(fixture.fileURI, line, char)
	if err != nil {
		t.Fatalf("Hover returned error: %v", err)
	}

	if result != nil && result.Contents.Value != "" {
		t.Logf("Source map integration: Hover returned content: %q", result.Contents.Value)
	} else {
		t.Fatalf("Source map integration: Hover returned empty")
	}

	t.Log("Source map integration test completed")
}

func TestLSPTransformedSyntaxRegression(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping LSP integration test in short mode")
	}

	workspaceRoot := getWorkspaceRoot(t)
	lspBinary := getLSPBinary(t, workspaceRoot)
	buildExamples(t, workspaceRoot)

	exampleRel := filepath.Join("examples", "101_combined", "showcase.dingo")
	examplePath := filepath.Join(workspaceRoot, exampleRel)
	sourceBytes, err := os.ReadFile(examplePath)
	if err != nil {
		t.Fatalf("read transformed syntax fixture: %v", err)
	}
	source := string(sourceBytes)
	exampleURI := "file://" + examplePath

	client := NewLSPTestClient(t, lspBinary,
		"--log-level", "error",
		"--initial-workspace-transpile=false",
	)
	defer client.Shutdown()

	if err := client.Initialize("file://" + workspaceRoot); err != nil {
		t.Fatalf("Failed to initialize LSP: %v", err)
	}
	if err := client.OpenDocument(exampleURI, "dingo", source); err != nil {
		t.Fatalf("Failed to open transformed syntax fixture: %v", err)
	}

	t.Run("hover_error_propagation_operator", func(t *testing.T) {
		line, char := positionOf(t, source, "loadConfig()?")
		char += len("loadConfig()")
		assertHoverContains(t, client, exampleURI, line, char, "`?` error propagation")
	})

	t.Run("hover_safe_navigation_operator", func(t *testing.T) {
		line, char := positionOf(t, source, "Settings?.Language")
		char += len("Settings?")
		assertHoverContains(t, client, exampleURI, line, char, "`?.` safe navigation")
	})

	t.Run("hover_null_coalescing_operator", func(t *testing.T) {
		line, char := positionOf(t, source, "userLang ??")
		char += len("userLang ")
		assertHoverContains(t, client, exampleURI, line, char, "`??` null coalescing")
	})

}

func assertHoverContains(t *testing.T, client *LSPTestClient, uri string, line, char int, want string) {
	t.Helper()

	result, err := client.Hover(uri, line, char)
	if err != nil {
		t.Fatalf("Hover failed: %v", err)
	}
	if result == nil || result.Contents.Value == "" {
		t.Fatalf("Expected hover content containing %q, got nil/empty", want)
	}
	if !strings.Contains(result.Contents.Value, want) {
		t.Fatalf("Hover content %q does not contain %q", result.Contents.Value, want)
	}
}

func documentSymbolsContain(symbols []DocumentSymbol, name string) bool {
	for _, sym := range symbols {
		if sym.Name == name || documentSymbolsContain(sym.Children, name) {
			return true
		}
	}
	return false
}

func codeActionsContain(actions []CodeAction, title string) bool {
	for _, action := range actions {
		if strings.Contains(action.Title, title) {
			return true
		}
	}
	return false
}

func completionItem(list *CompletionList, label string) *CompletionItem {
	if list == nil {
		return nil
	}
	for i := range list.Items {
		if list.Items[i].Label == label {
			return &list.Items[i]
		}
	}
	return nil
}
