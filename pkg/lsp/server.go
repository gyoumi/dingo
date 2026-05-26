package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/MadAppGang/dingo/pkg/config"
	"github.com/MadAppGang/dingo/pkg/lsp/semantic"
	"github.com/MadAppGang/dingo/pkg/sourcemap/dmap"
	"github.com/MadAppGang/dingo/pkg/transpiler"
	"go.lsp.dev/jsonrpc2"
	"go.lsp.dev/protocol"
	lspuri "go.lsp.dev/uri"
)

// ServerConfig holds configuration for the LSP server
type ServerConfig struct {
	Logger                    Logger
	GoplsPath                 string
	AutoTranspile             bool
	InitialWorkspaceTranspile bool
}

// EditorType represents the detected LSP client/editor
type EditorType int

const (
	EditorUnknown EditorType = iota
	EditorVSCode
	EditorNeovim
	EditorJetBrains // WebStorm, GoLand, IntelliJ, etc.
	EditorSublime
	EditorEmacs
)

// Server implements the LSP proxy server
type Server struct {
	config        ServerConfig
	dingoConfig   *config.Config // Dingo compiler config for output paths
	gopls         *GoplsClient
	mapCache      *SourceMapCache
	translator    *Translator
	transpiler    *AutoTranspiler
	watcher       *FileWatcher
	docManager    *IncrementalDocumentManager // Incremental parser manager
	workspacePath string                      // Original workspace path (for user-facing operations)
	shadowPath    string                      // Shadow build directory path (gopls workspace)
	initialized   bool
	editorType    EditorType // Detected editor for formatting

	// CRITICAL FIX (Qwen): Protect connection and context with mutex
	connMu  sync.RWMutex
	ideConn jsonrpc2.Conn   // Store IDE connection for diagnostics
	ctx     context.Context // Store server context

	// Diagnostic cache - stores diagnostics by source to allow merging
	diagMu         sync.RWMutex
	lintDiags      map[string][]protocol.Diagnostic // URI -> lint diagnostics
	goplsDiags     map[string][]protocol.Diagnostic // URI -> gopls diagnostics
	transpileDiags map[string][]protocol.Diagnostic // URI -> transpiler diagnostics
	parseDiags     map[string][]protocol.Diagnostic // URI -> incremental parser diagnostics

	// Structured error cache - stores transpile diagnostics for rich hover
	lastErrorMu sync.RWMutex
	lastErrors  map[string][]errorHoverEntry // URI -> structured errors/diagnostics

	// Semantic manager for native hover (Phase 1)
	semanticManager *semantic.Manager

	// Live document content independent of parser success. Diagnostics must use
	// the user's current buffer even when incremental parsing cannot update.
	documentMu      sync.RWMutex
	documentContent map[string]string

	// Debounced transpilation for responsive diagnostics
	transpileDebounce   map[string]*transpileDebounceState
	transpileDebounceMu sync.Mutex
	transpileDebounceMs int // Debounce delay in milliseconds (default: 300)

	// Call hierarchy context for stateful call hierarchy protocol
	callHierarchyCtx *CallHierarchyContext

	workspaceTranspileOnce sync.Once
}

type errorHoverEntry struct {
	Range        protocol.Range
	Message      string
	TranspileErr *transpiler.TranspileError
}

// transpileDebounceState tracks debounced transpilation for a single file
type transpileDebounceState struct {
	timer   *time.Timer
	content string // Latest buffer content
}

// NewServer creates a new LSP server instance
func NewServer(cfg ServerConfig) (*Server, error) {
	// Load dingo config for output paths
	dingoConfig, err := config.Load(nil)
	if err != nil {
		// Fall back to defaults on error
		dingoConfig = config.DefaultConfig()
	}

	// Initialize gopls client
	gopls, err := NewGoplsClient(cfg.GoplsPath, cfg.Logger)
	if err != nil {
		return nil, fmt.Errorf("failed to start gopls: %w", err)
	}

	// Initialize source map cache with config for shadow build support
	mapCache, err := NewSourceMapCacheWithConfig(cfg.Logger, dingoConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create source map cache: %w", err)
	}

	// Initialize translator with dingo config for path calculation
	translator := NewTranslatorWithConfig(mapCache, dingoConfig)

	// Initialize incremental document manager
	docManager := NewIncrementalDocumentManager(cfg.Logger)

	// Create server first (without transpiler)
	server := &Server{
		config:              cfg,
		dingoConfig:         dingoConfig,
		gopls:               gopls,
		mapCache:            mapCache,
		translator:          translator,
		docManager:          docManager,
		lintDiags:           make(map[string][]protocol.Diagnostic),
		goplsDiags:          make(map[string][]protocol.Diagnostic),
		transpileDiags:      make(map[string][]protocol.Diagnostic),
		parseDiags:          make(map[string][]protocol.Diagnostic),
		lastErrors:          make(map[string][]errorHoverEntry),
		documentContent:     make(map[string]string),
		transpileDebounce:   make(map[string]*transpileDebounceState),
		transpileDebounceMs: 300, // 300ms debounce for responsive typing
		callHierarchyCtx:    NewCallHierarchyContext(),
	}

	// Initialize auto-transpiler with server reference
	transpiler := NewAutoTranspiler(cfg.Logger, mapCache, gopls, server)
	server.transpiler = transpiler

	// Initialize semantic manager for native hover
	// Create transpile wrapper function
	transpileFunc := server.createTranspileFunc()
	semanticManager := semantic.NewManager(cfg.Logger, transpileFunc)
	server.semanticManager = semanticManager

	// Set diagnostics handler for gopls -> IDE diagnostics forwarding
	gopls.SetDiagnosticsHandler(server.handlePublishDiagnostics)

	return server, nil
}

// dingoToGoPath converts a Dingo path to its Go output path using server config.
func (s *Server) dingoToGoPath(dingoPath string) string {
	return dingoToGoPathWithConfig(dingoPath, s.dingoConfig)
}

func (s *Server) setDocumentContent(uri, content string) {
	s.documentMu.Lock()
	defer s.documentMu.Unlock()
	if s.documentContent == nil {
		s.documentContent = make(map[string]string)
	}
	s.documentContent[uri] = content
}

func (s *Server) getLiveDocumentContent(uri string) (string, bool) {
	s.documentMu.RLock()
	defer s.documentMu.RUnlock()
	content, ok := s.documentContent[uri]
	return content, ok
}

func (s *Server) deleteDocumentContent(uri string) {
	s.documentMu.Lock()
	defer s.documentMu.Unlock()
	delete(s.documentContent, uri)
}

func (s *Server) updateDocumentContent(uri string, changes []protocol.TextDocumentContentChangeEvent) string {
	content, _ := s.getLiveDocumentContent(uri)
	for _, change := range changes {
		if isFullDocumentChange(change) {
			content = change.Text
			continue
		}
		next, err := applyIncrementalTextChange(content, change)
		if err != nil {
			s.config.Logger.Warnf("[DocumentContent] Failed to apply incremental change, using change text as full content: %v", err)
			content = change.Text
			continue
		}
		content = next
	}
	s.setDocumentContent(uri, content)
	return content
}

func isFullDocumentChange(change protocol.TextDocumentContentChangeEvent) bool {
	return change.Range.Start.Line == 0 &&
		change.Range.Start.Character == 0 &&
		change.Range.End.Line == 0 &&
		change.Range.End.Character == 0 &&
		change.RangeLength == 0
}

func applyIncrementalTextChange(content string, change protocol.TextDocumentContentChangeEvent) (string, error) {
	start, ok := offsetForLSPPosition(content, change.Range.Start)
	if !ok {
		return "", fmt.Errorf("invalid start position")
	}
	end, ok := offsetForLSPPosition(content, change.Range.End)
	if !ok || end < start {
		return "", fmt.Errorf("invalid end position")
	}
	return content[:start] + change.Text + content[end:], nil
}

func offsetForLSPPosition(content string, pos protocol.Position) (int, bool) {
	line := uint32(0)
	lineStart := 0
	for i, r := range content {
		if line == pos.Line {
			end := i
			for end < len(content) && content[end] != '\n' {
				end++
			}
			charOffset := lineStart + int(pos.Character)
			if charOffset > end {
				return 0, false
			}
			return charOffset, true
		}
		if r == '\n' {
			line++
			lineStart = i + 1
		}
	}
	if line == pos.Line {
		charOffset := lineStart + int(pos.Character)
		if charOffset > len(content) {
			return 0, false
		}
		return charOffset, true
	}
	return 0, false
}

// createTranspileFunc creates a transpile function for the semantic manager
// This wraps the transpiler to match the semantic.TranspileFunc signature
func (s *Server) createTranspileFunc() semantic.TranspileFunc {
	return func(source []byte, filename string) (semantic.TranspileResult, error) {
		// Strip file:// URI prefix for //line directives in generated Go code.
		// Go's //line directive requires a filesystem path, not a URI.
		fsPath := filename
		if strings.HasPrefix(filename, "file://") {
			fsPath = strings.TrimPrefix(filename, "file://")
		}

		// Use pure pipeline directly - it handles source-based transpilation
		result, err := transpiler.PureASTTranspileWithMappings(source, fsPath, true)
		if err != nil {
			return semantic.TranspileResult{}, err
		}

		// Convert to semantic.TranspileResult format
		// Include GoFilePath for module-aware type checking
		goFilePath := s.dingoToGoPath(fsPath)
		return semantic.TranspileResult{
			GoCode:         result.GoCode,
			LineMappings:   result.LineMappings,
			ColumnMappings: result.ColumnMappings, // For accurate hover column translation
			DingoFset:      nil,                   // Not available from this pipeline
			DingoFile:      filename,
			GoFilePath:     goFilePath, // For type checker overlay
		}, nil
	}
}

// detectShadowBuild checks if a shadow build directory exists and is valid.
// Returns the shadow directory path if found, empty string otherwise.
// A valid shadow build has: shadow directory exists, contains go.mod, and shadow build is enabled in config.
func (s *Server) detectShadowBuild(workspacePath string) string {
	// Load config from workspace to check settings
	cfg, err := config.LoadFromDir(workspacePath)
	if err != nil {
		s.config.Logger.Warnf("Failed to load config from %s: %v", workspacePath, err)
		return ""
	}

	// Store the config for later use
	s.dingoConfig = cfg
	// Update cache config for shadow build path calculations
	s.mapCache.SetConfig(cfg)

	// Check if shadow build is enabled
	if !cfg.Build.Shadow {
		s.config.Logger.Debugf("Shadow build disabled in config")
		return ""
	}

	// Determine shadow directory name (default: "build")
	shadowDirName := cfg.Build.OutDir
	if shadowDirName == "" {
		shadowDirName = "build"
	}

	shadowPath := filepath.Join(workspacePath, shadowDirName)

	// Check if shadow directory exists
	info, err := os.Stat(shadowPath)
	if err != nil || !info.IsDir() {
		s.config.Logger.Debugf("Shadow directory not found: %s", shadowPath)
		return ""
	}

	// Check if go.mod exists in shadow directory
	goModPath := filepath.Join(shadowPath, "go.mod")
	if _, err := os.Stat(goModPath); err != nil {
		s.config.Logger.Debugf("No go.mod in shadow directory: %s", shadowPath)
		return ""
	}

	return shadowPath
}

// SetConn stores the connection and context in the server (thread-safe)
func (s *Server) SetConn(conn jsonrpc2.Conn, ctx context.Context) {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	s.ideConn = conn
	s.ctx = ctx
}

// GetConn returns the IDE connection (thread-safe)
func (s *Server) GetConn() (jsonrpc2.Conn, context.Context) {
	s.connMu.RLock()
	defer s.connMu.RUnlock()
	return s.ideConn, s.ctx
}

// Handler returns a jsonrpc2 handler for this server
func (s *Server) Handler() jsonrpc2.Handler {
	return jsonrpc2.ReplyHandler(s.handleRequest)
}

// handleRequest routes LSP requests to appropriate handlers
func (s *Server) handleRequest(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	s.config.Logger.Debugf("Received request: %s", req.Method())

	switch req.Method() {
	case "initialize":
		return s.handleInitialize(ctx, reply, req)
	case "initialized":
		return s.handleInitialized(ctx, reply, req)
	case "shutdown":
		return s.handleShutdown(ctx, reply, req)
	case "exit":
		return s.handleExit(ctx, reply, req)
	case "textDocument/didOpen":
		return s.handleDidOpen(ctx, reply, req)
	case "textDocument/didChange":
		return s.handleDidChange(ctx, reply, req)
	case "textDocument/didSave":
		return s.handleDidSave(ctx, reply, req)
	case "textDocument/didClose":
		return s.handleDidClose(ctx, reply, req)
	case "textDocument/completion":
		return s.handleCompletion(ctx, reply, req)
	case "textDocument/definition":
		return s.handleDefinition(ctx, reply, req)
	case "textDocument/typeDefinition":
		return s.handleTypeDefinition(ctx, reply, req)
	case "textDocument/hover":
		return s.handleHover(ctx, reply, req)
	case "textDocument/codeAction":
		return s.handleCodeAction(ctx, reply, req)
	case "textDocument/formatting":
		return s.handleFormatting(ctx, reply, req)
	case "textDocument/rename":
		return s.handleRename(ctx, reply, req)
	case "textDocument/prepareRename":
		return s.handlePrepareRename(ctx, reply, req)
	case "textDocument/signatureHelp":
		return s.handleSignatureHelp(ctx, reply, req)
	// Code navigation methods
	case "textDocument/references":
		return s.handleReferences(ctx, reply, req)
	case "textDocument/implementation":
		return s.handleImplementation(ctx, reply, req)
	case "textDocument/documentSymbol":
		return s.handleDocumentSymbol(ctx, reply, req)
	case "workspace/symbol":
		return s.handleWorkspaceSymbol(ctx, reply, req)
	case "textDocument/prepareCallHierarchy", "callHierarchy/prepare":
		return s.handlePrepareCallHierarchy(ctx, reply, req)
	case "callHierarchy/incomingCalls":
		return s.handleIncomingCalls(ctx, reply, req)
	case "callHierarchy/outgoingCalls":
		return s.handleOutgoingCalls(ctx, reply, req)
	// Standard LSP notifications that should be silently acknowledged
	case "$/cancelRequest", "$/setTrace", "$/logTrace", "workspace/didChangeWatchedFiles":
		// These are client-to-server notifications that we don't need to process
		// but shouldn't return an error for.
		// - $/cancelRequest: request cancellation
		// - $/setTrace, $/logTrace: trace configuration
		// - workspace/didChangeWatchedFiles: file change notifications (we use our own watcher)
		s.config.Logger.Debugf("Acknowledged notification: %s", req.Method())
		return reply(ctx, nil, nil)
	default:
		// Unknown method - try forwarding to gopls
		s.config.Logger.Debugf("Forwarding unknown method to gopls: %s", req.Method())
		return s.forwardToGopls(ctx, reply, req)
	}
}

// handleInitialize processes the initialize request
func (s *Server) handleInitialize(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	s.config.Logger.Debugf("handleInitialize: Starting")

	var params protocol.InitializeParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		s.config.Logger.Errorf("handleInitialize: Failed to unmarshal params: %v", err)
		return reply(ctx, nil, fmt.Errorf("invalid initialize params: %w", err))
	}
	s.config.Logger.Debugf("handleInitialize: Params unmarshaled")

	// Detect editor type from clientInfo for formatting decisions
	s.editorType = s.detectEditorType(params.ClientInfo)
	s.config.Logger.Infof("Detected editor: %s", s.editorTypeName())

	// Extract workspace path
	if params.RootURI != "" {
		s.workspacePath = params.RootURI.Filename()
		s.config.Logger.Infof("Workspace path: %s", s.workspacePath)

		// Detect shadow build directory and load workspace config
		// Check if build/ or configured shadow dir exists with go.mod
		shadowDir := s.detectShadowBuild(s.workspacePath)
		if shadowDir != "" {
			s.shadowPath = shadowDir
			s.config.Logger.Infof("Shadow build detected: %s (gopls will use this)", shadowDir)

			// Modify params for gopls to use shadow directory
			params.RootURI = lspuri.File(shadowDir)
			if len(params.WorkspaceFolders) > 0 {
				// Also update workspace folders if present
				params.WorkspaceFolders = []protocol.WorkspaceFolder{
					{
						URI:  string(lspuri.File(shadowDir)),
						Name: filepath.Base(shadowDir),
					},
				}
			}
		}

		// Set workspace directory on semantic manager for module-aware type checking
		// Use shadow build directory when available (it has go.mod with proper module path)
		if s.semanticManager != nil {
			semanticWorkspace := s.workspacePath
			if s.shadowPath != "" {
				semanticWorkspace = s.shadowPath
			}
			s.semanticManager.SetWorkspaceDir(semanticWorkspace)
		}

		// Reinitialize transpiler with workspace config for correct output paths
		// This ensures .go files go to build/ and .dmap files go to .dmap/
		if s.dingoConfig != nil && s.transpiler != nil {
			s.transpiler.ReinitializeWithConfig(s.dingoConfig)
		}

		// Start file watcher if auto-transpile enabled
		if s.config.AutoTranspile {
			watcher, err := NewFileWatcher(s.workspacePath, s.config.Logger, s.handleDingoFileChange)
			if err != nil {
				s.config.Logger.Warnf("Failed to start file watcher: %v (auto-transpile disabled)", err)
			} else {
				s.watcher = watcher
				// Set batch handler for efficient multi-file processing
				// This uses shared type cache and parallel transpilation
				watcher.SetBatchChangeHandler(s.handleDingoBatchChange)
			}
		}

	}

	// Forward initialize to gopls
	s.config.Logger.Debugf("handleInitialize: Forwarding to gopls (workspace: %s)", params.RootURI.Filename())
	goplsResult, err := s.gopls.Initialize(ctx, params)
	if err != nil {
		s.config.Logger.Errorf("handleInitialize: gopls failed: %v", err)
		return reply(ctx, nil, fmt.Errorf("gopls initialize failed: %w", err))
	}
	s.config.Logger.Debugf("handleInitialize: gopls responded")

	// Return modified capabilities (Dingo-specific)
	result := protocol.InitializeResult{
		Capabilities: protocol.ServerCapabilities{
			TextDocumentSync: protocol.TextDocumentSyncOptions{
				OpenClose: true,
				Change:    protocol.TextDocumentSyncKindFull,
				Save: &protocol.SaveOptions{
					IncludeText: false,
				},
			},
			CompletionProvider: &protocol.CompletionOptions{
				TriggerCharacters: []string{".", ":", " "},
			},
			SignatureHelpProvider: &protocol.SignatureHelpOptions{
				TriggerCharacters: []string{"(", ","},
			},
			HoverProvider:              goplsResult.Capabilities.HoverProvider,
			DefinitionProvider:         goplsResult.Capabilities.DefinitionProvider,
			TypeDefinitionProvider:     goplsResult.Capabilities.TypeDefinitionProvider,
			DocumentFormattingProvider: true,
			RenameProvider: &protocol.RenameOptions{
				PrepareProvider: true,
			},
			CodeActionProvider: &protocol.CodeActionOptions{
				CodeActionKinds: []protocol.CodeActionKind{
					protocol.QuickFix,
					protocol.Refactor,
					protocol.RefactorRewrite,
				},
			},
			// Code navigation capabilities (new)
			ReferencesProvider:      true,
			ImplementationProvider:  true,
			DocumentSymbolProvider:  true,
			WorkspaceSymbolProvider: &protocol.WorkspaceSymbolOptions{},
			CallHierarchyProvider:   &protocol.CallHierarchyOptions{},
		},
		ServerInfo: &protocol.ServerInfo{
			Name:    "dingo-lsp",
			Version: "0.1.0",
		},
	}

	s.initialized = true
	s.config.Logger.Debugf("Sending initialize response to client")
	s.config.Logger.Infof("Server initialized (auto-transpile: %v, initial-workspace-transpile: %v)",
		s.config.AutoTranspile, s.config.InitialWorkspaceTranspile)

	return reply(ctx, result, nil)
}

// handleInitialized processes the initialized notification
func (s *Server) handleInitialized(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.InitializedParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, fmt.Errorf("invalid initialized params: %w", err))
	}

	// Forward to gopls
	if err := s.gopls.Initialized(ctx, &params); err != nil {
		s.config.Logger.Warnf("gopls initialized notification failed: %v", err)
	}

	s.startInitialWorkspaceTranspile()

	return reply(ctx, nil, nil)
}

// handleShutdown processes the shutdown request
func (s *Server) handleShutdown(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	s.config.Logger.Infof("Shutdown requested")

	// Stop file watcher
	if s.watcher != nil {
		if err := s.watcher.Close(); err != nil {
			s.config.Logger.Warnf("File watcher close failed: %v", err)
		}
		s.watcher = nil
	}

	// Shutdown gopls
	shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.gopls.Shutdown(shutdownCtx); err != nil {
		s.config.Logger.Warnf("gopls shutdown failed: %v", err)
	}

	s.initialized = false
	return reply(ctx, nil, nil)
}

// handleExit processes the exit notification
func (s *Server) handleExit(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	s.config.Logger.Infof("Exit requested")
	conn, _ := s.GetConn()
	go func() {
		time.Sleep(10 * time.Millisecond)
		if conn != nil {
			if err := conn.Close(); err != nil {
				s.config.Logger.Debugf("IDE connection close after exit failed: %v", err)
			}
		}
	}()
	return reply(ctx, nil, nil)
}

// handleDidOpen processes didOpen notifications
func (s *Server) handleDidOpen(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.DidOpenTextDocumentParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, err)
	}

	// CRITICAL FIX D1: When .dingo file opens, ensure .go file exists and open with gopls
	// This is necessary for gopls to analyze the file and send diagnostics
	if isDingoFile(params.TextDocument.URI) {
		dingoPath := params.TextDocument.URI.Filename()
		s.config.Logger.Infof("[didOpen] Opened .dingo file: %s", dingoPath)
		s.setDocumentContent(string(params.TextDocument.URI), params.TextDocument.Text)

		// Run linter on open (provides immediate feedback)
		go s.runLintOnOpen(ctx, params.TextDocument.URI)

		// Initialize incremental parser for this document
		if err := s.docManager.OpenDocument(string(params.TextDocument.URI), params.TextDocument.Text); err != nil {
			s.config.Logger.Warnf("[didOpen] Failed to initialize incremental parser: %v", err)
		} else {
			s.config.Logger.Debugf("[didOpen] Incremental parser initialized")

			// NOTE: We intentionally do NOT publish parse diagnostics for .dingo files.
			// The incremental parser uses Go's parser which produces invalid errors
			// for Dingo syntax (e.g., "missing ',' in type argument list" for Result[T, E]).
			// Valid diagnostics come from:
			// - lint: from the Dingo linter (runLintOnOpen above)
			// - gopls: translated from gopls analyzing the transpiled .go file
			// - transpile: from the Dingo transpiler (scheduleTranspileFromBuffer below)
			s.config.Logger.Debugf("[didOpen] Skipping parse diagnostics (Go parser errors invalid for Dingo)")
		}

		// Check if .go file exists, if not auto-transpile
		goPath := s.dingoToGoPath(dingoPath)
		if _, err := os.Stat(goPath); os.IsNotExist(err) {
			s.config.Logger.Infof("[didOpen] .go file missing, auto-transpiling: %s", dingoPath)

			// Auto-transpile to generate .go file
			if s.transpiler != nil {
				s.transpiler.OnFileChange(ctx, dingoPath)
				s.config.Logger.Infof("[didOpen] Auto-transpile completed (check for errors above)")
			} else {
				s.config.Logger.Warnf("[didOpen] Transpiler not available!")
			}
		} else {
			s.config.Logger.Infof("[didOpen] .go file already exists: %s", goPath)
		}

		// Open corresponding .go file with gopls (if transpilation succeeded)
		if err := s.openGoFileWithGopls(ctx, dingoPath); err != nil {
			s.config.Logger.Warnf("[didOpen] Failed to open .go file with gopls: %v", err)
		} else {
			s.config.Logger.Infof("[didOpen] Successfully opened .go file with gopls")
		}

		// Schedule transpilation from buffer to get initial transpile diagnostics
		// This catches syntax errors that the parser might miss
		if s.config.AutoTranspile {
			s.scheduleTranspileFromBuffer(params.TextDocument.URI, params.TextDocument.Text)
		}

		return reply(ctx, nil, nil)
	}

	// Forward non-dingo files to gopls
	if err := s.gopls.DidOpen(ctx, params); err != nil {
		s.config.Logger.Warnf("gopls didOpen failed: %v", err)
	}

	return reply(ctx, nil, nil)
}

// handleDidChange processes didChange notifications
func (s *Server) handleDidChange(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.DidChangeTextDocumentParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, err)
	}

	// IMPORTANT: Don't forward .dingo file changes to gopls
	// gopls reads .go files from disk (updated by auto-transpiler on save)
	// We translate positions during queries instead
	if isDingoFile(params.TextDocument.URI) {
		s.config.Logger.Debugf("Changed .dingo file (not forwarding to gopls): %s", params.TextDocument.URI)
		content := s.updateDocumentContent(string(params.TextDocument.URI), params.ContentChanges)

		// Update incremental parser (used for completion context, not diagnostics)
		if err := s.docManager.UpdateDocument(string(params.TextDocument.URI), params.ContentChanges); err != nil {
			s.config.Logger.Warnf("[didChange] Incremental parse failed: %v", err)
		} else {
			s.config.Logger.Debugf("[didChange] Incremental parse succeeded")

			// NOTE: We intentionally do NOT publish parse diagnostics for .dingo files.
			// The incremental parser uses Go's parser which produces invalid errors
			// for Dingo syntax (e.g., "missing ',' in type argument list" for Result[T, E]).
			// Real errors come from the transpiler via scheduleTranspileFromBuffer below.
		}

		// Always schedule debounced transpilation for diagnostics.
		// This runs even if incremental parsing failed - the full transpiler
		// will catch errors and publish transpile diagnostics.
		if s.config.AutoTranspile {
			if content != "" {
				s.scheduleTranspileFromBuffer(params.TextDocument.URI, content)
			}
		}

		return reply(ctx, nil, nil)
	}

	// Forward non-dingo files to gopls
	if err := s.gopls.DidChange(ctx, params); err != nil {
		s.config.Logger.Warnf("gopls didChange failed: %v", err)
	}

	return reply(ctx, nil, nil)
}

// handleDidSave processes didSave notifications
func (s *Server) handleDidSave(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.DidSaveTextDocumentParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, err)
	}

	// Handle .dingo file save
	if isDingoFile(params.TextDocument.URI) {
		dingoPath := params.TextDocument.URI.Filename()

		// Run linter on save (always, regardless of auto-transpile setting)
		go s.runLintOnSave(ctx, params.TextDocument.URI)

		// Auto-transpile if enabled
		// Note: The file watcher also triggers transpilation with 500ms debounce.
		// We trigger here too for immediate feedback, but the transpiler has internal
		// locking to prevent concurrent transpilations of the same file.
		if s.config.AutoTranspile {
			s.config.Logger.Debugf("Auto-transpile on save: %s", dingoPath)
			go s.transpiler.OnFileChange(ctx, dingoPath)
		}

		// Don't forward to gopls - transpiler handles it after successful transpilation
		return reply(ctx, nil, nil)
	}

	// Forward non-dingo files to gopls
	if err := s.gopls.DidSave(ctx, params); err != nil {
		s.config.Logger.Warnf("gopls didSave failed: %v", err)
	}

	return reply(ctx, nil, nil)
}

// handleDidClose processes didClose notifications
func (s *Server) handleDidClose(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.DidCloseTextDocumentParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, err)
	}

	// CRITICAL FIX D1: When .dingo file closes, close corresponding .go file with gopls
	if isDingoFile(params.TextDocument.URI) {
		s.config.Logger.Debugf("Closed .dingo file: %s", params.TextDocument.URI)
		s.deleteDocumentContent(string(params.TextDocument.URI))

		// Close incremental parser for this document
		s.docManager.CloseDocument(string(params.TextDocument.URI))

		// Cancel any pending debounced transpilation for this document
		s.transpileDebounceMu.Lock()
		if state, exists := s.transpileDebounce[string(params.TextDocument.URI)]; exists {
			state.timer.Stop()
			delete(s.transpileDebounce, string(params.TextDocument.URI))
		}
		s.transpileDebounceMu.Unlock()

		// Close corresponding .go file with gopls
		if err := s.closeGoFileWithGopls(ctx, params.TextDocument.URI.Filename()); err != nil {
			s.config.Logger.Warnf("Failed to close .go file with gopls: %v", err)
		}

		return reply(ctx, nil, nil)
	}

	// Forward non-dingo files to gopls
	if err := s.gopls.DidClose(ctx, params); err != nil {
		s.config.Logger.Warnf("gopls didClose failed: %v", err)
	}

	return reply(ctx, nil, nil)
}

// handleCompletion processes completion requests with position translation
func (s *Server) handleCompletion(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	// Use enhanced handler with full response translation
	return s.handleCompletionWithTranslation(ctx, reply, req)
}

// handleDefinition processes definition requests with position translation
func (s *Server) handleDefinition(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	// Use enhanced handler with full response translation
	return s.handleDefinitionWithTranslation(ctx, reply, req)
}

// handleTypeDefinition processes type definition requests with position translation
func (s *Server) handleTypeDefinition(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	// Use enhanced handler with full response translation
	return s.handleTypeDefinitionWithTranslation(ctx, reply, req)
}

// handleHover processes hover requests with position translation
func (s *Server) handleHover(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	// Use enhanced handler with full response translation
	return s.handleHoverWithTranslation(ctx, reply, req)
}

func (s *Server) startInitialWorkspaceTranspile() {
	if !s.config.AutoTranspile || !s.config.InitialWorkspaceTranspile || s.transpiler == nil {
		return
	}

	s.workspaceTranspileOnce.Do(func() {
		transpileCtx := s.ctx
		if transpileCtx == nil {
			transpileCtx = context.Background()
		}
		go s.transpileWorkspace(transpileCtx)
	})
}

// transpileWorkspace transpiles all .dingo files in the workspace.
// This runs after LSP initialization so the initialize response is not blocked
// by workspace-wide transpilation or diagnostics.
func (s *Server) transpileWorkspace(ctx context.Context) {
	if s.workspacePath == "" {
		return
	}

	s.config.Logger.Infof("Transpiling workspace: %s", s.workspacePath)
	startTime := time.Now()

	var dingoFiles []string

	// Walk workspace to find all .dingo files
	err := filepath.Walk(s.workspacePath, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil // Skip errors, continue walking
		}

		// Skip common directories that shouldn't contain source files
		if info.IsDir() {
			base := filepath.Base(path)
			switch base {
			case "node_modules", "vendor", ".git", ".dingo_cache", "dist", "build", ".idea", ".vscode", "bin":
				return filepath.SkipDir
			}
			// Skip hidden directories
			if strings.HasPrefix(base, ".") && base != "." {
				return filepath.SkipDir
			}
		}

		// Collect .dingo files
		if !info.IsDir() && strings.HasSuffix(path, ".dingo") {
			dingoFiles = append(dingoFiles, path)
		}

		return nil
	})

	if err != nil {
		s.config.Logger.Warnf("Error walking workspace: %v", err)
	}

	if len(dingoFiles) == 0 {
		s.config.Logger.Debugf("No .dingo files found in workspace")
		return
	}

	s.config.Logger.Infof("Found %d .dingo files to transpile", len(dingoFiles))

	// Use batch processing for efficient workspace transpilation
	// This pre-loads types once and transpiles in parallel
	s.transpiler.OnBatchFileChange(ctx, dingoFiles)

	duration := time.Since(startTime)
	s.config.Logger.Infof("Workspace transpilation complete: %d files in %v", len(dingoFiles), duration)
}

// handleDingoFileChange handles file changes detected by the watcher
func (s *Server) handleDingoFileChange(dingoPath string) {
	// IMPORTANT FIX I3: Use server context instead of background
	s.transpiler.OnFileChange(s.ctx, dingoPath)
}

// handleDingoBatchChange handles multiple .dingo file changes efficiently.
// Uses shared type cache and parallel transpilation for much faster processing.
func (s *Server) handleDingoBatchChange(dingoPaths []string) {
	s.transpiler.OnBatchFileChange(s.ctx, dingoPaths)
}

// openGoFileWithGopls opens the corresponding .go file with gopls
// CRITICAL FIX D1: This enables gopls to analyze the file and send diagnostics
func (s *Server) openGoFileWithGopls(ctx context.Context, dingoPath string) error {
	// Convert .dingo path to .go path using config-aware calculation
	goPath := s.dingoToGoPath(dingoPath)

	s.config.Logger.Debugf("[Diagnostic Fix] Opening .go file with gopls: %s", goPath)

	// Read .go file contents
	contents, err := os.ReadFile(goPath)
	if err != nil {
		return fmt.Errorf("failed to read .go file: %w", err)
	}

	// Create didOpen params for gopls
	params := protocol.DidOpenTextDocumentParams{
		TextDocument: protocol.TextDocumentItem{
			URI:        protocol.DocumentURI(lspuri.File(goPath)),
			LanguageID: "go",
			Version:    1,
			Text:       string(contents),
		},
	}

	// Open with gopls
	if err := s.gopls.DidOpen(ctx, params); err != nil {
		return fmt.Errorf("gopls didOpen failed: %w", err)
	}

	// Initialize version counter for this file to 1 (matching didOpen version)
	// This ensures SyncFileContent uses version 2, 3, etc. (not version 1 which conflicts with didOpen)
	s.gopls.InitFileVersion(string(params.TextDocument.URI), 1)

	s.config.Logger.Debugf("[Diagnostic Fix] Successfully opened .go file with gopls: %s", goPath)
	return nil
}

// closeGoFileWithGopls closes the corresponding .go file with gopls
// CRITICAL FIX D1: Clean up when .dingo file is closed
func (s *Server) closeGoFileWithGopls(ctx context.Context, dingoPath string) error {
	// Convert .dingo path to .go path using config-aware calculation
	goPath := s.dingoToGoPath(dingoPath)

	s.config.Logger.Debugf("[Diagnostic Fix] Closing .go file with gopls: %s", goPath)

	// Create didClose params for gopls
	params := protocol.DidCloseTextDocumentParams{
		TextDocument: protocol.TextDocumentIdentifier{
			URI: protocol.DocumentURI(lspuri.File(goPath)),
		},
	}

	// Close with gopls
	if err := s.gopls.DidClose(ctx, params); err != nil {
		return fmt.Errorf("gopls didClose failed: %w", err)
	}

	s.config.Logger.Debugf("[Diagnostic Fix] Successfully closed .go file with gopls: %s", goPath)
	return nil
}

// publishDingoDiagnostics publishes Dingo-specific diagnostics (e.g., transpilation errors)
// This is separate from gopls diagnostics (which are translated and forwarded)
func (s *Server) publishDingoDiagnostics(uri protocol.DocumentURI, diagnostics []protocol.Diagnostic) {
	// Get IDE connection (thread-safe)
	ideConn, serverCtx := s.GetConn()
	if ideConn == nil {
		s.config.Logger.Warnf("[Dingo Diagnostics] No IDE connection available, cannot publish diagnostics")
		return
	}

	// Ensure diagnostics is never nil (JSON null vs empty array)
	// Neovim's LSP client crashes on null diagnostics
	if diagnostics == nil {
		diagnostics = []protocol.Diagnostic{}
	}

	// Prepare params
	params := protocol.PublishDiagnosticsParams{
		URI:         uri,
		Diagnostics: s.sanitizeDiagnostics(uri, diagnostics),
	}

	// Use server context if available, otherwise background
	publishCtx := serverCtx
	if publishCtx == nil {
		publishCtx = context.Background()
	}

	// Publish to IDE
	err := ideConn.Notify(publishCtx, "textDocument/publishDiagnostics", params)
	if err != nil {
		s.config.Logger.Errorf("[Dingo Diagnostics] Failed to publish diagnostics: %v", err)
		return
	}

	if len(diagnostics) > 0 {
		s.config.Logger.Debugf("[Dingo Diagnostics] Published %d Dingo-specific diagnostic(s) for %s", len(diagnostics), uri)
	} else {
		s.config.Logger.Debugf("[Dingo Diagnostics] Cleared diagnostics for %s", uri)
	}
}

// updateAndPublishDiagnostics updates cached diagnostics for a source and publishes merged result
// source can be "lint", "gopls", "transpile", or "parse"
func (s *Server) updateAndPublishDiagnostics(uri protocol.DocumentURI, source string, diagnostics []protocol.Diagnostic) {
	s.diagMu.Lock()
	uriStr := string(uri)

	// Update the appropriate cache
	switch source {
	case "lint":
		s.lintDiags[uriStr] = diagnostics
	case "gopls":
		s.goplsDiags[uriStr] = diagnostics
	case "transpile":
		s.transpileDiags[uriStr] = diagnostics
	case "parse":
		s.parseDiags[uriStr] = diagnostics
	}

	// Merge all diagnostics for this URI
	// Initialize as empty slice, not nil (Neovim crashes on JSON null)
	merged := []protocol.Diagnostic{}
	merged = append(merged, s.lintDiags[uriStr]...)
	merged = append(merged, s.goplsDiags[uriStr]...)
	merged = append(merged, s.transpileDiags[uriStr]...)
	merged = append(merged, s.parseDiags[uriStr]...)

	s.diagMu.Unlock()

	// Get IDE connection (thread-safe)
	ideConn, serverCtx := s.GetConn()
	if ideConn == nil {
		s.config.Logger.Warnf("[Diagnostics] No IDE connection, cannot publish")
		return
	}

	// Prepare params
	params := protocol.PublishDiagnosticsParams{
		URI:         uri,
		Diagnostics: s.sanitizeDiagnostics(uri, merged),
	}

	// Use server context if available
	publishCtx := serverCtx
	if publishCtx == nil {
		publishCtx = context.Background()
	}

	// Publish merged diagnostics to IDE
	err := ideConn.Notify(publishCtx, "textDocument/publishDiagnostics", params)
	if err != nil {
		s.config.Logger.Errorf("[Diagnostics] Failed to publish: %v", err)
		return
	}

	s.config.Logger.Infof("[Diagnostics] Published %d merged diagnostics for %s (lint=%d, gopls=%d, transpile=%d, parse=%d)",
		len(merged), uri,
		len(s.lintDiags[uriStr]), len(s.goplsDiags[uriStr]), len(s.transpileDiags[uriStr]), len(s.parseDiags[uriStr]))
}

func (s *Server) sanitizeDiagnostics(uri protocol.DocumentURI, diagnostics []protocol.Diagnostic) []protocol.Diagnostic {
	if len(diagnostics) == 0 {
		return diagnostics
	}
	source, err := s.getDocumentSource(string(uri))
	if err != nil || len(source) == 0 {
		for i := range diagnostics {
			if positionAfter(diagnostics[i].Range.Start, diagnostics[i].Range.End) ||
				diagnostics[i].Range.Start == diagnostics[i].Range.End {
				diagnostics[i].Range.End = diagnostics[i].Range.Start
				diagnostics[i].Range.End.Character++
			}
		}
		return diagnostics
	}

	result := make([]protocol.Diagnostic, len(diagnostics))
	copy(result, diagnostics)
	for i := range result {
		rng := result[i].Range
		startLine := clampSourceLine(source, int(rng.Start.Line)+1)
		endLine := clampSourceLine(source, int(rng.End.Line)+1)
		if endLine < startLine {
			endLine = startLine
		}

		startLen := getLineLengthFromSource(uri.Filename(), source, startLine)
		endLen := getLineLengthFromSource(uri.Filename(), source, endLine)
		startChar := clampInt(int(rng.Start.Character), 0, startLen)
		endChar := clampInt(int(rng.End.Character), 0, endLen)
		if startLine == endLine && endChar <= startChar {
			endChar = startChar + 1
		}

		result[i].Range = protocol.Range{
			Start: protocol.Position{Line: uint32(startLine - 1), Character: uint32(startChar)},
			End:   protocol.Position{Line: uint32(endLine - 1), Character: uint32(endChar)},
		}
	}
	return result
}

// forwardToGopls forwards unknown requests directly to gopls
func (s *Server) forwardToGopls(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	// This is a simplified forwarding - full implementation would use gopls connection directly
	s.config.Logger.Debugf("Method %s not implemented, returning error", req.Method())
	return reply(ctx, nil, fmt.Errorf("method not implemented: %s", req.Method()))
}

// scheduleTranspileFromBuffer schedules a debounced transpilation from in-memory buffer content.
// This provides responsive diagnostics while typing without overwhelming the system.
func (s *Server) scheduleTranspileFromBuffer(uri protocol.DocumentURI, content string) {
	uriStr := string(uri)

	s.transpileDebounceMu.Lock()
	defer s.transpileDebounceMu.Unlock()

	// Cancel existing timer if any
	if state, exists := s.transpileDebounce[uriStr]; exists {
		state.timer.Stop()
		state.content = content
	} else {
		s.transpileDebounce[uriStr] = &transpileDebounceState{content: content}
	}

	state := s.transpileDebounce[uriStr]

	// Start new timer
	state.timer = time.AfterFunc(time.Duration(s.transpileDebounceMs)*time.Millisecond, func() {
		s.executeTranspileFromBuffer(uri, state.content)
	})

	s.config.Logger.Debugf("[Debounce] Scheduled transpile for %s in %dms", uriStr, s.transpileDebounceMs)
}

// executeTranspileFromBuffer performs the actual transpilation from buffer content.
// Called after debounce timer fires.
func (s *Server) executeTranspileFromBuffer(uri protocol.DocumentURI, content string) {
	dingoPath := uri.Filename()

	s.config.Logger.Debugf("[Debounce] Executing transpile for %s", dingoPath)

	// Use PureASTTranspileWithMappings for in-memory transpilation
	// inferTypes=true enables lambda type inference and helpful error messages
	// for unresolved lambda types (e.g., "add explicit type annotation")
	result, err := transpiler.PureASTTranspileWithMappings([]byte(content), dingoPath, true)
	if err != nil {
		// Transpilation failed - publish error diagnostic
		s.config.Logger.Infof("[Debounce] Transpile FAILED for %s: %v", dingoPath, err)

		formatter := GetFormatterForEditor(s.editorType)
		diagnostics := ParseTranspileDiagnostics(dingoPath, []byte(content), err, formatter)
		if len(diagnostics) > 0 {
			s.storeErrorHovers(string(uri), diagnostics, err)
			s.config.Logger.Infof("[Debounce] Publishing transpile diagnostic: line=%d, msg=%s",
				diagnostics[0].Range.Start.Line, diagnostics[0].Message)
			// Clear gopls diagnostics when transpilation fails - the .go file is stale
			// and gopls errors would point to wrong lines
			s.updateAndPublishDiagnostics(uri, "gopls", []protocol.Diagnostic{})
			s.updateAndPublishDiagnostics(uri, "transpile", diagnostics)
		} else {
			s.config.Logger.Warnf("[Debounce] ParseTranspileError returned nil for: %v", err)
		}
		return
	}

	// Transpilation succeeded - clear transpile diagnostics and stored error
	s.updateAndPublishDiagnostics(uri, "transpile", []protocol.Diagnostic{})
	uriStr := string(uri)
	s.clearErrorHovers(uriStr)

	// Calculate output paths using unified path calculation
	paths, err := transpiler.CalculateOutputPaths(dingoPath, s.dingoConfig)
	if err != nil {
		s.config.Logger.Warnf("[Debounce] Failed to calculate output paths: %v", err)
		return
	}

	// Write transpiled Go code to disk for gopls
	if err := os.WriteFile(paths.GoPath, result.GoCode, 0644); err != nil {
		s.config.Logger.Warnf("[Debounce] Failed to write Go file: %v", err)
		return
	}

	// Write dmap file for position mapping (same directory as .go file)
	writer := dmap.NewWriter(result.DingoSource, result.GoCode)
	if err := writer.WriteFile(paths.DmapPath, result.LineMappings, result.ColumnMappings); err != nil {
		s.config.Logger.Warnf("[Debounce] Failed to write dmap: %v", err)
	}

	// Invalidate source map cache
	s.mapCache.Invalidate(paths.GoPath)

	// Sync gopls with new Go file content
	ctx := s.getServerContext()
	if ctx == nil {
		ctx = context.Background()
	}

	if err := s.transpiler.SyncGoplsWithGoFile(ctx, paths.GoPath); err != nil {
		s.config.Logger.Warnf("[Debounce] Failed to sync gopls: %v", err)
	}

	s.config.Logger.Debugf("[Debounce] Transpile complete for %s", dingoPath)
}

func (s *Server) ensureSourceMapForQuery(uri protocol.DocumentURI) {
	dingoPath := uri.Filename()
	paths, err := transpiler.CalculateOutputPaths(dingoPath, s.dingoConfig)
	if err != nil {
		s.config.Logger.Warnf("[Query] Failed to calculate output paths for %s: %v", dingoPath, err)
		return
	}

	if !sourceMapNeedsRefresh(dingoPath, paths.GoPath, paths.DmapPath, s.mapCache) {
		return
	}

	source, err := s.getDocumentSource(string(uri))
	if err != nil {
		s.config.Logger.Warnf("[Query] Failed to read Dingo source for refresh: %v", err)
		return
	}
	s.config.Logger.Infof("[Query] Refreshing generated Go and dmap before LSP query: %s", dingoPath)
	s.executeTranspileFromBuffer(uri, string(source))
}

func sourceMapNeedsRefresh(dingoPath, goPath, dmapPath string, cache *SourceMapCache) bool {
	if cache == nil {
		return true
	}
	reader, err := cache.Get(goPath)
	if err != nil || reader == nil {
		return true
	}

	dingoInfo, dingoErr := os.Stat(dingoPath)
	goInfo, goErr := os.Stat(goPath)
	dmapInfo, dmapErr := os.Stat(dmapPath)
	if dingoErr != nil || goErr != nil || dmapErr != nil {
		return true
	}
	return dmapInfo.ModTime().Before(dingoInfo.ModTime()) || goInfo.ModTime().Before(dingoInfo.ModTime())
}

// extractTranspileError unwraps errors to find a TranspileError if present
func extractTranspileError(err error) *transpiler.TranspileError {
	if err == nil {
		return nil
	}
	// Direct type assertion
	if te, ok := err.(*transpiler.TranspileError); ok {
		return te
	}
	// Unwrap wrapped errors
	if unwrapped := errors.Unwrap(err); unwrapped != nil {
		return extractTranspileError(unwrapped)
	}
	return nil
}

func (s *Server) storeErrorHovers(uri string, diagnostics []protocol.Diagnostic, err error) {
	te := extractTranspileError(err)
	entries := make([]errorHoverEntry, 0, len(diagnostics))
	for _, diag := range diagnostics {
		entries = append(entries, errorHoverEntry{
			Range:        diag.Range,
			Message:      diag.Message,
			TranspileErr: te,
		})
	}

	s.lastErrorMu.Lock()
	defer s.lastErrorMu.Unlock()
	if len(entries) == 0 {
		delete(s.lastErrors, uri)
		return
	}
	s.lastErrors[uri] = entries
}

func (s *Server) clearErrorHovers(uri string) {
	s.lastErrorMu.Lock()
	defer s.lastErrorMu.Unlock()
	delete(s.lastErrors, uri)
}

// getServerContext safely retrieves the server context
func (s *Server) getServerContext() context.Context {
	s.connMu.RLock()
	defer s.connMu.RUnlock()
	return s.ctx
}

// detectEditorType identifies the LSP client from clientInfo
// Used to format diagnostic messages appropriately for each editor
func (s *Server) detectEditorType(clientInfo *protocol.ClientInfo) EditorType {
	if clientInfo == nil {
		return EditorUnknown
	}

	name := strings.ToLower(clientInfo.Name)

	// VS Code variants
	if strings.Contains(name, "visual studio code") || strings.Contains(name, "vscode") {
		return EditorVSCode
	}

	// Neovim
	if strings.Contains(name, "neovim") || strings.Contains(name, "nvim") {
		return EditorNeovim
	}

	// JetBrains IDEs (WebStorm, GoLand, IntelliJ, PyCharm, etc.)
	jetbrainsIdes := []string{"webstorm", "goland", "intellij", "pycharm", "phpstorm",
		"rubymine", "clion", "rider", "datagrip", "dataspell", "rustrover"}
	for _, ide := range jetbrainsIdes {
		if strings.Contains(name, ide) {
			return EditorJetBrains
		}
	}

	// Sublime Text
	if strings.Contains(name, "sublime") {
		return EditorSublime
	}

	// Emacs
	if strings.Contains(name, "emacs") || strings.Contains(name, "eglot") {
		return EditorEmacs
	}

	return EditorUnknown
}

// editorTypeName returns a human-readable name for the editor type
func (s *Server) editorTypeName() string {
	switch s.editorType {
	case EditorVSCode:
		return "VS Code"
	case EditorNeovim:
		return "Neovim"
	case EditorJetBrains:
		return "JetBrains"
	case EditorSublime:
		return "Sublime Text"
	case EditorEmacs:
		return "Emacs"
	default:
		return "Unknown"
	}
}
