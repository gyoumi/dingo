package lsp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// LSPTestClient provides a programmatic interface to test LSP servers
type LSPTestClient struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	stderr io.ReadCloser
	nextID int
	mu     sync.Mutex
	t      *testing.T

	stderrMu  sync.Mutex
	stderrBuf bytes.Buffer
}

// LSPRequest represents a JSON-RPC request
type LSPRequest struct {
	JSONRPC string      `json:"jsonrpc"`
	ID      int         `json:"id,omitempty"`
	Method  string      `json:"method"`
	Params  interface{} `json:"params"`
}

// LSPResponse represents a JSON-RPC response
type LSPResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *LSPError       `json:"error,omitempty"`
}

// LSPError represents an LSP error
type LSPError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// HoverResult represents hover response content
type HoverResult struct {
	Contents struct {
		Kind  string `json:"kind"`
		Value string `json:"value"`
	} `json:"contents"`
	Range *Range `json:"range,omitempty"`
}

// Range represents an LSP range
type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

// Position represents an LSP position (0-based)
type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

// CompletionList represents completion response
type CompletionList struct {
	IsIncomplete bool             `json:"isIncomplete"`
	Items        []CompletionItem `json:"items"`
}

// CompletionItem represents a single completion suggestion
type CompletionItem struct {
	Label         string      `json:"label"`
	Kind          int         `json:"kind"`
	Detail        string      `json:"detail,omitempty"`
	Documentation interface{} `json:"documentation,omitempty"`
	InsertText    string      `json:"insertText,omitempty"`
	TextEdit      interface{} `json:"textEdit,omitempty"`
}

type TextEdit struct {
	Range   Range  `json:"range"`
	NewText string `json:"newText"`
}

type CodeAction struct {
	Title       string `json:"title"`
	Kind        string `json:"kind,omitempty"`
	IsPreferred bool   `json:"isPreferred,omitempty"`
	Edit        *struct {
		Changes map[string][]TextEdit `json:"changes,omitempty"`
	} `json:"edit,omitempty"`
}

type DocumentSymbol struct {
	Name           string           `json:"name"`
	Kind           int              `json:"kind"`
	Range          Range            `json:"range"`
	SelectionRange Range            `json:"selectionRange"`
	Children       []DocumentSymbol `json:"children,omitempty"`
}

type SymbolInformation struct {
	Name     string   `json:"name"`
	Kind     int      `json:"kind"`
	Location Location `json:"location"`
}

type CallHierarchyItem struct {
	Name           string          `json:"name"`
	Kind           int             `json:"kind"`
	URI            string          `json:"uri"`
	Range          Range           `json:"range"`
	SelectionRange Range           `json:"selectionRange"`
	Data           json.RawMessage `json:"data,omitempty"`
}

type CallHierarchyOutgoingCall struct {
	To         CallHierarchyItem `json:"to"`
	FromRanges []Range           `json:"fromRanges"`
}

type CallHierarchyIncomingCall struct {
	From       CallHierarchyItem `json:"from"`
	FromRanges []Range           `json:"fromRanges"`
}

type SignatureHelp struct {
	Signatures      []SignatureInformation `json:"signatures"`
	ActiveParameter int                    `json:"activeParameter,omitempty"`
	ActiveSignature int                    `json:"activeSignature,omitempty"`
}

type SignatureInformation struct {
	Label      string                 `json:"label"`
	Parameters []ParameterInformation `json:"parameters,omitempty"`
}

type ParameterInformation struct {
	Label string `json:"label"`
}

type LSPDiagnostic struct {
	Range    Range       `json:"range"`
	Severity int         `json:"severity,omitempty"`
	Code     interface{} `json:"code,omitempty"`
	Message  string      `json:"message"`
	Source   string      `json:"source,omitempty"`
}

// NewLSPTestClient creates a new test client that starts the LSP server
func NewLSPTestClient(t *testing.T, serverPath string, args ...string) *LSPTestClient {
	t.Helper()

	cmd := exec.Command(serverPath, args...)
	cmd.Env = append(os.Environ(), "PATH="+testPathWithGoBin())
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("Failed to create stdin pipe: %v", err)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("Failed to create stdout pipe: %v", err)
	}

	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatalf("Failed to create stderr pipe: %v", err)
	}

	if err := cmd.Start(); err != nil {
		t.Fatalf("Failed to start LSP server: %v", err)
	}

	client := &LSPTestClient{
		cmd:    cmd,
		stdin:  stdin,
		stdout: bufio.NewReader(stdout),
		stderr: stderr,
		nextID: 1,
		t:      t,
	}
	go client.captureStderr()

	return client
}

// Initialize sends the initialize request to the server
func (c *LSPTestClient) Initialize(rootURI string) error {
	c.mu.Lock()
	id := c.nextID
	c.nextID++
	c.mu.Unlock()

	params := map[string]interface{}{
		"processId": os.Getpid(),
		"rootUri":   rootURI,
		"capabilities": map[string]interface{}{
			"textDocument": map[string]interface{}{
				"hover": map[string]interface{}{
					"contentFormat": []string{"markdown", "plaintext"},
				},
				"completion": map[string]interface{}{
					"completionItem": map[string]interface{}{
						"snippetSupport": true,
					},
				},
			},
		},
	}

	resp, err := c.sendRequest(id, "initialize", params)
	if err != nil {
		return fmt.Errorf("initialize request failed: %w", err)
	}

	if resp.Error != nil {
		return fmt.Errorf("initialize error: %s", resp.Error.Message)
	}

	// Send initialized notification
	c.sendNotification("initialized", map[string]interface{}{})
	time.Sleep(500 * time.Millisecond) // Wait for server to process

	return nil
}

// Hover sends a hover request and returns the result
func (c *LSPTestClient) Hover(uri string, line, character int) (*HoverResult, error) {
	c.mu.Lock()
	id := c.nextID
	c.nextID++
	c.mu.Unlock()

	params := map[string]interface{}{
		"textDocument": map[string]string{
			"uri": uri,
		},
		"position": map[string]int{
			"line":      line,
			"character": character,
		},
	}

	resp, err := c.sendRequest(id, "textDocument/hover", params)
	if err != nil {
		return nil, fmt.Errorf("hover request failed: %w", err)
	}

	if resp.Error != nil {
		return nil, fmt.Errorf("hover error: %s", resp.Error.Message)
	}

	if resp.Result == nil || string(resp.Result) == "null" {
		return nil, nil // No hover info available
	}

	var result HoverResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to parse hover result: %w", err)
	}

	return &result, nil
}

// Completion sends a completion request and returns the result
func (c *LSPTestClient) Completion(uri string, line, character int) (*CompletionList, error) {
	c.mu.Lock()
	id := c.nextID
	c.nextID++
	c.mu.Unlock()

	params := map[string]interface{}{
		"textDocument": map[string]string{
			"uri": uri,
		},
		"position": map[string]int{
			"line":      line,
			"character": character,
		},
	}

	resp, err := c.sendRequest(id, "textDocument/completion", params)
	if err != nil {
		return nil, fmt.Errorf("completion request failed: %w", err)
	}

	if resp.Error != nil {
		return nil, fmt.Errorf("completion error: %s", resp.Error.Message)
	}

	if resp.Result == nil || string(resp.Result) == "null" {
		return nil, nil
	}

	var result CompletionList
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		// Try parsing as array (some servers return array directly)
		var items []CompletionItem
		if err2 := json.Unmarshal(resp.Result, &items); err2 == nil {
			return &CompletionList{Items: items}, nil
		}
		return nil, fmt.Errorf("failed to parse completion result: %w", err)
	}

	return &result, nil
}

// Definition sends a go-to-definition request
func (c *LSPTestClient) Definition(uri string, line, character int) ([]Location, error) {
	c.mu.Lock()
	id := c.nextID
	c.nextID++
	c.mu.Unlock()

	params := map[string]interface{}{
		"textDocument": map[string]string{
			"uri": uri,
		},
		"position": map[string]int{
			"line":      line,
			"character": character,
		},
	}

	resp, err := c.sendRequest(id, "textDocument/definition", params)
	if err != nil {
		return nil, fmt.Errorf("definition request failed: %w", err)
	}

	if resp.Error != nil {
		return nil, fmt.Errorf("definition error: %s", resp.Error.Message)
	}

	if resp.Result == nil || string(resp.Result) == "null" {
		return nil, nil
	}

	// Can be single location or array
	var locations []Location
	if err := json.Unmarshal(resp.Result, &locations); err != nil {
		var single Location
		if err2 := json.Unmarshal(resp.Result, &single); err2 == nil {
			return []Location{single}, nil
		}
		return nil, fmt.Errorf("failed to parse definition result: %w", err)
	}

	return locations, nil
}

func (c *LSPTestClient) TypeDefinition(uri string, line, character int) ([]Location, error) {
	var locations []Location
	if err := c.positionRequest("textDocument/typeDefinition", uri, line, character, &locations); err != nil {
		return nil, err
	}
	return locations, nil
}

func (c *LSPTestClient) References(uri string, line, character int) ([]Location, error) {
	params := map[string]interface{}{
		"textDocument": map[string]string{"uri": uri},
		"position":     map[string]int{"line": line, "character": character},
		"context":      map[string]bool{"includeDeclaration": true},
	}
	var locations []Location
	if err := c.requestResult("textDocument/references", params, &locations); err != nil {
		return nil, err
	}
	return locations, nil
}

func (c *LSPTestClient) DocumentSymbol(uri string) ([]DocumentSymbol, error) {
	params := map[string]interface{}{
		"textDocument": map[string]string{"uri": uri},
	}
	var symbols []DocumentSymbol
	if err := c.requestResult("textDocument/documentSymbol", params, &symbols); err != nil {
		return nil, err
	}
	return symbols, nil
}

func (c *LSPTestClient) WorkspaceSymbol(query string) ([]SymbolInformation, error) {
	params := map[string]interface{}{"query": query}
	var symbols []SymbolInformation
	if err := c.requestResult("workspace/symbol", params, &symbols); err != nil {
		return nil, err
	}
	return symbols, nil
}

func (c *LSPTestClient) Formatting(uri string) ([]TextEdit, error) {
	params := map[string]interface{}{
		"textDocument": map[string]string{"uri": uri},
		"options":      map[string]interface{}{"tabSize": 4, "insertSpaces": true},
	}
	var edits []TextEdit
	if err := c.requestResult("textDocument/formatting", params, &edits); err != nil {
		return nil, err
	}
	return edits, nil
}

func (c *LSPTestClient) CodeAction(uri string, rng Range, diagnostics []LSPDiagnostic) ([]CodeAction, error) {
	params := map[string]interface{}{
		"textDocument": map[string]string{"uri": uri},
		"range":        rng,
		"context": map[string]interface{}{
			"diagnostics": diagnostics,
		},
	}
	var actions []CodeAction
	if err := c.requestResult("textDocument/codeAction", params, &actions); err != nil {
		return nil, err
	}
	return actions, nil
}

func (c *LSPTestClient) PrepareCallHierarchy(uri string, line, character int) ([]CallHierarchyItem, error) {
	var items []CallHierarchyItem
	if err := c.positionRequest("textDocument/prepareCallHierarchy", uri, line, character, &items); err != nil {
		return nil, err
	}
	return items, nil
}

func (c *LSPTestClient) OutgoingCalls(item CallHierarchyItem) ([]CallHierarchyOutgoingCall, error) {
	params := map[string]interface{}{"item": item}
	var calls []CallHierarchyOutgoingCall
	if err := c.requestResult("callHierarchy/outgoingCalls", params, &calls); err != nil {
		return nil, err
	}
	return calls, nil
}

func (c *LSPTestClient) IncomingCalls(item CallHierarchyItem) ([]CallHierarchyIncomingCall, error) {
	params := map[string]interface{}{"item": item}
	var calls []CallHierarchyIncomingCall
	if err := c.requestResult("callHierarchy/incomingCalls", params, &calls); err != nil {
		return nil, err
	}
	return calls, nil
}

func (c *LSPTestClient) PrepareRename(uri string, line, character int) (*Range, error) {
	var rng Range
	if err := c.positionRequest("textDocument/prepareRename", uri, line, character, &rng); err != nil {
		return nil, err
	}
	if rng.End.Line == 0 && rng.End.Character == 0 && rng.Start.Line == 0 && rng.Start.Character == 0 {
		return nil, nil
	}
	return &rng, nil
}

func (c *LSPTestClient) Rename(uri string, line, character int, newName string) (map[string][]TextEdit, error) {
	params := map[string]interface{}{
		"textDocument": map[string]string{"uri": uri},
		"position":     map[string]int{"line": line, "character": character},
		"newName":      newName,
	}
	var edit struct {
		Changes map[string][]TextEdit `json:"changes"`
	}
	if err := c.requestResult("textDocument/rename", params, &edit); err != nil {
		return nil, err
	}
	return edit.Changes, nil
}

func (c *LSPTestClient) SignatureHelp(uri string, line, character int) (*SignatureHelp, error) {
	var help SignatureHelp
	if err := c.positionRequest("textDocument/signatureHelp", uri, line, character, &help); err != nil {
		return nil, err
	}
	if len(help.Signatures) == 0 {
		return nil, nil
	}
	return &help, nil
}

func (c *LSPTestClient) positionRequest(method, uri string, line, character int, out interface{}) error {
	params := map[string]interface{}{
		"textDocument": map[string]string{"uri": uri},
		"position":     map[string]int{"line": line, "character": character},
	}
	return c.requestResult(method, params, out)
}

func (c *LSPTestClient) requestResult(method string, params interface{}, out interface{}) error {
	c.mu.Lock()
	id := c.nextID
	c.nextID++
	c.mu.Unlock()

	resp, err := c.sendRequest(id, method, params)
	if err != nil {
		return fmt.Errorf("%s request failed: %w", method, err)
	}
	if resp.Error != nil {
		return fmt.Errorf("%s error: %s", method, resp.Error.Message)
	}
	if resp.Result == nil || string(resp.Result) == "null" {
		return nil
	}
	if err := json.Unmarshal(resp.Result, out); err != nil {
		return fmt.Errorf("failed to parse %s result: %w", method, err)
	}
	return nil
}

// OpenDocument sends didOpen for a text document and lets the server sync the
// generated Go counterpart with gopls.
func (c *LSPTestClient) OpenDocument(uri, languageID, text string) error {
	params := map[string]interface{}{
		"textDocument": map[string]interface{}{
			"uri":        uri,
			"languageId": languageID,
			"version":    1,
			"text":       text,
		},
	}
	if err := c.sendNotification("textDocument/didOpen", params); err != nil {
		return err
	}
	time.Sleep(500 * time.Millisecond)
	return nil
}

func (c *LSPTestClient) ChangeDocument(uri, text string, version int) error {
	params := map[string]interface{}{
		"textDocument": map[string]interface{}{
			"uri":     uri,
			"version": version,
		},
		"contentChanges": []map[string]string{
			{"text": text},
		},
	}
	if err := c.sendNotification("textDocument/didChange", params); err != nil {
		return err
	}
	time.Sleep(500 * time.Millisecond)
	return nil
}

func (c *LSPTestClient) ChangeDocumentRange(uri string, rng Range, text string, version int) error {
	params := map[string]interface{}{
		"textDocument": map[string]interface{}{
			"uri":     uri,
			"version": version,
		},
		"contentChanges": []map[string]interface{}{
			{
				"range": rng,
				"text":  text,
			},
		},
	}
	if err := c.sendNotification("textDocument/didChange", params); err != nil {
		return err
	}
	time.Sleep(500 * time.Millisecond)
	return nil
}

func (c *LSPTestClient) CloseDocument(uri string) error {
	params := map[string]interface{}{
		"textDocument": map[string]string{
			"uri": uri,
		},
	}
	return c.sendNotification("textDocument/didClose", params)
}

func (c *LSPTestClient) WaitForDiagnostics(uri string, timeout time.Duration) ([]LSPDiagnostic, error) {
	return c.WaitForDiagnosticsMatching(uri, timeout, func(diagnostics []LSPDiagnostic) bool {
		return len(diagnostics) > 0
	})
}

func (c *LSPTestClient) WaitForDiagnosticsMatching(uri string, timeout time.Duration, accept func([]LSPDiagnostic) bool) ([]LSPDiagnostic, error) {
	type result struct {
		diagnostics []LSPDiagnostic
		err         error
	}
	done := make(chan result, 1)
	go func() {
		for {
			body, err := c.readMessageBody()
			if err != nil {
				done <- result{err: err}
				return
			}
			var envelope struct {
				Method string `json:"method,omitempty"`
				Params struct {
					URI         string          `json:"uri"`
					Diagnostics []LSPDiagnostic `json:"diagnostics"`
				} `json:"params,omitempty"`
			}
			if err := json.Unmarshal(body, &envelope); err != nil {
				done <- result{err: fmt.Errorf("failed to parse diagnostics notification: %w", err)}
				return
			}
			if envelope.Method != "textDocument/publishDiagnostics" || envelope.Params.URI != uri {
				continue
			}
			if !accept(envelope.Params.Diagnostics) {
				continue
			}
			done <- result{diagnostics: envelope.Params.Diagnostics}
			return
		}
	}()

	select {
	case res := <-done:
		return res.diagnostics, res.err
	case <-time.After(timeout):
		return nil, fmt.Errorf("timed out waiting for diagnostics for %s\nserver stderr:\n%s", uri, c.Stderr())
	}
}

// Location represents an LSP location
type Location struct {
	URI   string `json:"uri"`
	Range Range  `json:"range"`
}

// Shutdown gracefully shuts down the server
func (c *LSPTestClient) Shutdown() error {
	c.mu.Lock()
	id := c.nextID
	c.nextID++
	c.mu.Unlock()

	_, err := c.sendRequest(id, "shutdown", nil)
	if err != nil {
		// Try to kill anyway
		c.stdin.Close()
		if c.cmd.Process != nil {
			c.cmd.Process.Kill()
		}
		c.waitWithTimeout(5 * time.Second)
		return err
	}

	// Send exit notification
	c.sendNotification("exit", nil)

	c.stdin.Close()
	return c.waitWithTimeout(10 * time.Second)
}

func (c *LSPTestClient) sendRequest(id int, method string, params interface{}) (*LSPResponse, error) {
	req := LSPRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}

	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}

	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(body))
	if _, err := c.stdin.Write([]byte(header)); err != nil {
		return nil, err
	}
	if _, err := c.stdin.Write(body); err != nil {
		return nil, err
	}

	return c.readResponse(id)
}

func (c *LSPTestClient) sendNotification(method string, params interface{}) error {
	req := LSPRequest{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	}

	body, err := json.Marshal(req)
	if err != nil {
		return err
	}

	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(body))
	if _, err := c.stdin.Write([]byte(header)); err != nil {
		return err
	}
	_, err = c.stdin.Write(body)
	return err
}

func (c *LSPTestClient) readResponse(id int) (*LSPResponse, error) {
	type readResult struct {
		resp *LSPResponse
		err  error
	}
	done := make(chan readResult, 1)
	go func() {
		resp, err := c.readMatchingResponse(id)
		done <- readResult{resp: resp, err: err}
	}()

	select {
	case result := <-done:
		if result.err != nil {
			return nil, fmt.Errorf("%w\nserver stderr:\n%s", result.err, c.Stderr())
		}
		return result.resp, nil
	case <-time.After(30 * time.Second):
		if c.cmd.Process != nil {
			c.cmd.Process.Kill()
		}
		return nil, fmt.Errorf("timed out waiting for response id %d\nserver stderr:\n%s", id, c.Stderr())
	}
}

func (c *LSPTestClient) readMatchingResponse(id int) (*LSPResponse, error) {
	for {
		body, err := c.readMessageBody()
		if err != nil {
			return nil, err
		}

		var envelope struct {
			ID     *int   `json:"id,omitempty"`
			Method string `json:"method,omitempty"`
		}
		if err := json.Unmarshal(body, &envelope); err != nil {
			return nil, fmt.Errorf("failed to parse JSON-RPC envelope: %w (body: %s)", err, string(body))
		}
		if envelope.ID == nil {
			c.t.Logf("Ignoring notification while waiting for response id %d: %s", id, envelope.Method)
			continue
		}
		if *envelope.ID != id {
			c.t.Logf("Ignoring response/request id %d while waiting for id %d", *envelope.ID, id)
			continue
		}

		var resp LSPResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, fmt.Errorf("failed to parse response: %w (body: %s)", err, string(body))
		}

		return &resp, nil
	}
}

func (c *LSPTestClient) readMessageBody() ([]byte, error) {
	var contentLen int

	// Read headers
	for {
		line, err := c.stdout.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("failed to read header: %w", err)
		}
		line = strings.TrimSpace(line)
		if line == "" {
			break
		}
		if strings.HasPrefix(line, "Content-Length:") {
			lenStr := strings.TrimSpace(strings.TrimPrefix(line, "Content-Length:"))
			contentLen, _ = strconv.Atoi(lenStr)
		}
	}

	if contentLen == 0 {
		return nil, fmt.Errorf("no Content-Length header")
	}

	// Read body
	body := make([]byte, contentLen)
	if _, err := io.ReadFull(c.stdout, body); err != nil {
		return nil, fmt.Errorf("failed to read body: %w", err)
	}

	return body, nil
}

func (c *LSPTestClient) captureStderr() {
	if c.stderr == nil {
		return
	}
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, c.stderr)
	c.stderrMu.Lock()
	defer c.stderrMu.Unlock()
	c.stderrBuf.Write(buf.Bytes())
}

func (c *LSPTestClient) Stderr() string {
	c.stderrMu.Lock()
	defer c.stderrMu.Unlock()
	return c.stderrBuf.String()
}

func (c *LSPTestClient) waitWithTimeout(timeout time.Duration) error {
	done := make(chan error, 1)
	go func() {
		done <- c.cmd.Wait()
	}()

	select {
	case err := <-done:
		return err
	case <-time.After(timeout):
		if c.cmd.Process != nil {
			c.cmd.Process.Kill()
		}
		return <-done
	}
}

func testPathWithGoBin() string {
	pathValue := os.Getenv("PATH")
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return pathValue
	}
	return pathValue + string(os.PathListSeparator) + filepath.Join(home, "go", "bin")
}

// HoverTest defines a hover test case
type HoverTest struct {
	Name        string
	File        string // Relative to workspace root
	Line        int    // 0-based
	Character   int    // 0-based
	WantContain string // Expected substring in hover content
	WantEmpty   bool   // Expect no hover result
}

// RunHoverTests runs a batch of hover tests
func (c *LSPTestClient) RunHoverTests(t *testing.T, workspaceURI string, tests []HoverTest) {
	t.Helper()

	for _, tc := range tests {
		t.Run(tc.Name, func(t *testing.T) {
			uri := workspaceURI + "/" + tc.File

			result, err := c.Hover(uri, tc.Line, tc.Character)
			if err != nil {
				t.Fatalf("Hover failed: %v", err)
			}

			if tc.WantEmpty {
				if result != nil && result.Contents.Value != "" {
					t.Errorf("Expected empty hover, got: %q", result.Contents.Value)
				}
				return
			}

			if result == nil {
				t.Fatalf("Expected hover result, got nil")
			}

			if tc.WantContain != "" && !strings.Contains(result.Contents.Value, tc.WantContain) {
				t.Errorf("Hover content %q does not contain %q", result.Contents.Value, tc.WantContain)
			}
		})
	}
}
