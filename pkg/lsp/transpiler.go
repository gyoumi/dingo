package lsp

import (
	"context"
	"errors"
	"fmt"
	"go/scanner"
	"go/token"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/MadAppGang/dingo/pkg/config"
	dingoerrors "github.com/MadAppGang/dingo/pkg/errors"
	"github.com/MadAppGang/dingo/pkg/sourcemap/dmap"
	"github.com/MadAppGang/dingo/pkg/transpiler"
	"github.com/MadAppGang/dingo/pkg/typeloader"
	"go.lsp.dev/protocol"
	lspuri "go.lsp.dev/uri"
)

// AutoTranspiler handles automatic transpilation of .dingo files
type AutoTranspiler struct {
	logger     Logger
	mapCache   *SourceMapCache
	gopls      *GoplsClient
	transpiler *transpiler.Transpiler
	server     *Server // For publishing Dingo-specific diagnostics

	// File-level locking to prevent concurrent transpilations of the same file
	// This prevents race conditions when both didSave and file watcher trigger transpilation
	fileLocksMu sync.Mutex
	fileLocks   map[string]*sync.Mutex
}

// NewAutoTranspiler creates an auto-transpiler instance
func NewAutoTranspiler(logger Logger, mapCache *SourceMapCache, gopls *GoplsClient, server *Server) *AutoTranspiler {
	// Create integrated transpiler
	t, err := transpiler.New()
	if err != nil {
		// Fall back to nil transpiler - will fail at transpile time
		logger.Warnf("Failed to create transpiler: %v", err)
	}

	return &AutoTranspiler{
		logger:     logger,
		mapCache:   mapCache,
		gopls:      gopls,
		transpiler: t,
		server:     server,
		fileLocks:  make(map[string]*sync.Mutex),
	}
}

// ReinitializeWithConfig creates a new transpiler with the given config.
// This is called after the workspace is known to ensure output paths are correct.
func (at *AutoTranspiler) ReinitializeWithConfig(cfg *config.Config) {
	at.transpiler = transpiler.NewWithConfig(cfg)
	at.logger.Infof("Transpiler reinitialized with workspace config (outdir=%q, shadow=%v)",
		cfg.Build.OutDir, cfg.Build.Shadow)
}

// TranspileFile transpiles a single .dingo file
func (at *AutoTranspiler) TranspileFile(ctx context.Context, dingoPath string) error {
	at.logger.Infof("Auto-rebuild: %s", dingoPath)

	if at.transpiler == nil {
		return fmt.Errorf("transpiler not initialized")
	}

	// Use integrated transpiler library (no shell out!)
	err := at.transpiler.TranspileFile(dingoPath)
	if err != nil {
		return fmt.Errorf("transpilation failed: %w", err)
	}

	at.logger.Infof("Auto-rebuild complete: %s", dingoPath)
	return nil
}

// getFileLock returns the mutex for a specific file, creating one if needed
func (at *AutoTranspiler) getFileLock(path string) *sync.Mutex {
	at.fileLocksMu.Lock()
	defer at.fileLocksMu.Unlock()

	if lock, ok := at.fileLocks[path]; ok {
		return lock
	}

	lock := &sync.Mutex{}
	at.fileLocks[path] = lock
	return lock
}

// OnBatchFileChange handles multiple .dingo file changes efficiently.
// Pre-loads all imports into a shared type cache before transpiling.
// This is MUCH faster than OnFileChange for multiple files (~3s for 42 files vs ~1-2s per file).
func (at *AutoTranspiler) OnBatchFileChange(ctx context.Context, dingoPaths []string) {
	if len(dingoPaths) == 0 {
		return
	}

	// Single file: use regular method
	if len(dingoPaths) == 1 {
		at.OnFileChange(ctx, dingoPaths[0])
		return
	}

	at.logger.Infof("Batch auto-rebuild: %d files", len(dingoPaths))
	startTime := time.Now()

	// Step 1: Pre-load all imports into a shared type cache
	// This is fast (~150ms) and enables fast type lookup during transpilation
	typeCache := at.preloadTypesForFiles(dingoPaths)

	// Step 2: Transpile all files in parallel with shared type cache
	var wg sync.WaitGroup
	semaphore := make(chan struct{}, 4) // Limit parallelism to 4

	for _, dingoPath := range dingoPaths {
		wg.Add(1)
		go func(path string) {
			defer wg.Done()
			semaphore <- struct{}{}        // Acquire
			defer func() { <-semaphore }() // Release

			at.transpileWithCache(ctx, path, typeCache)
		}(dingoPath)
	}

	wg.Wait()
	at.logger.Infof("Batch auto-rebuild complete: %d files in %v", len(dingoPaths), time.Since(startTime))
}

// preloadTypesForFiles collects imports from all files and loads them into a type cache.
func (at *AutoTranspiler) preloadTypesForFiles(dingoPaths []string) *typeloader.BuildCache {
	collector := transpiler.ImportCollector{}
	importSet := make(map[string]bool)

	for _, path := range dingoPaths {
		src, err := os.ReadFile(path)
		if err != nil {
			at.logger.Warnf("Failed to read %s for import collection: %v", path, err)
			continue
		}

		imports, err := collector.CollectImports(src)
		if err != nil {
			at.logger.Warnf("Failed to collect imports from %s: %v", path, err)
			continue
		}

		for _, imp := range imports {
			importSet[imp] = true
		}
	}

	if len(importSet) == 0 {
		return nil
	}

	// Convert to slice
	allImports := make([]string, 0, len(importSet))
	for imp := range importSet {
		allImports = append(allImports, imp)
	}

	// Load all imports into cache
	cache := typeloader.NewBuildCache(typeloader.LoaderConfig{
		WorkingDir: at.server.workspacePath,
		FailFast:   false,
	})

	startTime := time.Now()
	_, err := cache.LoadImports(allImports)
	if err != nil {
		at.logger.Warnf("Failed to pre-load types: %v", err)
		return nil
	}
	at.logger.Debugf("Pre-loaded %d packages in %v", len(allImports), time.Since(startTime))

	return cache
}

// transpileWithCache transpiles a single file using a pre-loaded type cache.
func (at *AutoTranspiler) transpileWithCache(ctx context.Context, dingoPath string, typeCache *typeloader.BuildCache) {
	// Acquire file-specific lock
	fileLock := at.getFileLock(dingoPath)
	fileLock.Lock()
	defer fileLock.Unlock()

	uri := protocol.DocumentURI(lspuri.File(dingoPath))

	// Read source
	src, err := os.ReadFile(dingoPath)
	if err != nil {
		at.logger.Errorf("Failed to read %s: %v", dingoPath, err)
		return
	}

	// Transpile with type cache
	opts := transpiler.TranspileOptions{
		InferTypes: true,
		TypeCache:  typeCache,
	}

	result, err := transpiler.PureASTTranspileWithMappingsOpts(src, dingoPath, opts)
	if err != nil {
		at.logger.Errorf("Auto-transpile failed for %s: %v", dingoPath, err)
		// Publish diagnostic
		var formatter ErrorFormatter = &SimpleFormatter{}
		if at.server != nil {
			formatter = GetFormatterForEditor(at.server.editorType)
		}
		diagnostics := ParseTranspileDiagnostics(dingoPath, src, err, formatter)
		if len(diagnostics) > 0 && at.server != nil {
			at.server.updateAndPublishDiagnostics(uri, "gopls", []protocol.Diagnostic{})
			at.server.storeErrorHovers(string(uri), diagnostics, err)
			at.server.updateAndPublishDiagnostics(uri, "transpile", diagnostics)
		}
		return
	}

	if at.server == nil {
		at.logger.Errorf("Auto-transpiler has no server for output path calculation")
		return
	}

	paths, err := transpiler.CalculateOutputPaths(dingoPath, at.server.dingoConfig)
	if err != nil {
		at.logger.Errorf("Failed to calculate output paths for %s: %v", dingoPath, err)
		return
	}
	if err := os.WriteFile(paths.GoPath, result.GoCode, 0644); err != nil {
		at.logger.Errorf("Failed to write %s: %v", paths.GoPath, err)
		return
	}
	writer := dmap.NewWriter(result.DingoSource, result.GoCode)
	if err := writer.WriteFile(paths.DmapPath, result.LineMappings, result.ColumnMappings); err != nil {
		at.logger.Errorf("Failed to write %s: %v", paths.DmapPath, err)
		return
	}
	at.logger.Debugf("Transpiled: %s", dingoPath)

	// Clear transpile diagnostics
	if at.server != nil {
		at.server.updateAndPublishDiagnostics(uri, "transpile", []protocol.Diagnostic{})
		at.server.clearErrorHovers(string(uri))
	}

	// Invalidate cache and sync gopls
	at.mapCache.Invalidate(paths.GoPath)
	if at.gopls != nil {
		if err := at.SyncGoplsWithGoFile(ctx, paths.GoPath); err != nil {
			at.logger.Warnf("Failed to sync gopls with .go file: %v", err)
		}
	}
}

// OnFileChange handles a .dingo file change (called by watcher and didSave)
// Uses per-file locking to prevent concurrent transpilations of the same file,
// which can cause race conditions with gopls version tracking.
func (at *AutoTranspiler) OnFileChange(ctx context.Context, dingoPath string) {
	// Acquire file-specific lock to prevent concurrent transpilations
	fileLock := at.getFileLock(dingoPath)
	fileLock.Lock()
	defer fileLock.Unlock()

	uri := protocol.DocumentURI(lspuri.File(dingoPath))

	// Transpile the file
	if err := at.TranspileFile(ctx, dingoPath); err != nil {
		at.logger.Errorf("Auto-transpile failed for %s: %v", dingoPath, err)

		// Publish Dingo-specific diagnostic for transpilation error
		// Use editor-appropriate formatter for error messages
		var formatter ErrorFormatter = &SimpleFormatter{}
		if at.server != nil {
			formatter = GetFormatterForEditor(at.server.editorType)
		}
		src, _ := os.ReadFile(dingoPath)
		diagnostics := ParseTranspileDiagnostics(dingoPath, src, err, formatter)
		if len(diagnostics) > 0 && at.server != nil {
			// Clear gopls diagnostics when transpilation fails - the .go file is stale
			// and gopls errors would point to wrong lines
			at.server.updateAndPublishDiagnostics(uri, "gopls", []protocol.Diagnostic{})
			at.server.storeErrorHovers(string(uri), diagnostics, err)
			at.server.updateAndPublishDiagnostics(uri, "transpile", diagnostics)
		}
		return // Don't proceed to gopls sync
	}

	// Clear transpile diagnostics on successful transpilation
	if at.server != nil {
		at.server.updateAndPublishDiagnostics(uri, "transpile", []protocol.Diagnostic{})
		at.server.clearErrorHovers(string(uri))
	}

	// Invalidate source map cache using config-aware path calculation
	goPath := at.server.dingoToGoPath(dingoPath)
	at.mapCache.Invalidate(goPath)
	at.logger.Debugf("Source map cache invalidated: %s", goPath)

	// CRITICAL FIX: Synchronize gopls with new .go file content
	// This ensures gopls has the latest transpiled content in memory
	if err := at.SyncGoplsWithGoFile(ctx, goPath); err != nil {
		at.logger.Warnf("Failed to sync gopls with .go file: %v", err)
	}
}

// SyncGoplsWithGoFile sends the new .go file content to gopls via didChange
// This ensures gopls has the latest transpiled content in memory
func (at *AutoTranspiler) SyncGoplsWithGoFile(ctx context.Context, goPath string) error {
	at.logger.Debugf("Synchronizing gopls with updated .go file: %s", goPath)
	return at.gopls.SyncFileContent(ctx, goPath)
}

// ParseTranspileError converts a transpiler error into the first LSP diagnostic.
// Prefer ParseTranspileDiagnostics in code paths that can publish multiple errors.
func ParseTranspileError(dingoPath string, err error, formatter ErrorFormatter) *protocol.Diagnostic {
	diagnostics := ParseTranspileDiagnostics(dingoPath, nil, err, formatter)
	if len(diagnostics) == 0 {
		return nil
	}
	return &diagnostics[0]
}

// ParseTranspileDiagnostics converts a transpiler error into one or more LSP
// diagnostics whose ranges are valid for the Dingo source file.
func ParseTranspileDiagnostics(dingoPath string, source []byte, err error, formatter ErrorFormatter) []protocol.Diagnostic {
	if err == nil {
		return nil
	}
	if source == nil {
		source, _ = os.ReadFile(dingoPath)
	}

	var transpileErr *transpiler.TranspileError
	if errors.As(err, &transpileErr) {
		message := transpileErr.Message
		if formatter != nil {
			message = formatter.Format(transpileErr)
		}
		return []protocol.Diagnostic{
			makeTranspileDiagnostic(dingoPath, source, transpileErr.Line, transpileErr.Col, message),
		}
	}

	var enhancedErr *dingoerrors.EnhancedError
	if errors.As(err, &enhancedErr) {
		return []protocol.Diagnostic{
			makeTranspileDiagnostic(dingoPath, source, enhancedErr.Line, enhancedErr.Column, enhancedErr.Message),
		}
	}

	var scannerErrors scanner.ErrorList
	if errors.As(err, &scannerErrors) && len(scannerErrors) > 0 {
		diagnostics := make([]protocol.Diagnostic, 0, len(scannerErrors))
		for _, scannerErr := range scannerErrors {
			line := translateScannerErrorLine(dingoPath, source, scannerErr.Pos.Line, scannerErr.Msg)
			diagnostics = append(diagnostics, makeTranspileDiagnostic(
				dingoPath,
				source,
				line,
				scannerErr.Pos.Column,
				scannerErr.Msg,
			))
		}
		return diagnostics
	}

	return []protocol.Diagnostic{
		makeTranspileDiagnostic(dingoPath, source, 1, 1, err.Error()),
	}
}

func translateScannerErrorLine(dingoPath string, source []byte, reportedLine int, message string) int {
	if reportedLine <= sourceLineCount(source) {
		return reportedLine
	}

	if line, ok := likelyDelimiterErrorLine(source, message); ok {
		return line
	}

	paths, err := transpiler.CalculateOutputPaths(dingoPath, nil)
	if err != nil {
		return reportedLine
	}
	goLine, ok := physicalGoLineForDirectiveLine(paths.GoPath, reportedLine)
	if !ok {
		return reportedLine
	}
	reader, err := dmap.Open(paths.DmapPath)
	if err != nil {
		return reportedLine
	}
	defer reader.Close()

	dingoLine, _ := reader.GoLineToDingoLine(goLine)
	if dingoLine < 1 {
		return reportedLine
	}
	if dingoLine >= sourceLineCount(source)-1 {
		if line, ok := likelyDelimiterErrorLine(source, message); ok {
			return line
		}
	}
	return dingoLine
}

func likelyDelimiterErrorLine(source []byte, message string) (int, bool) {
	line, _, ok := likelyDelimiterErrorPosition(source, message)
	return line, ok
}

func likelyDelimiterErrorPosition(source []byte, message string) (int, int, bool) {
	lines := strings.Split(string(source), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := stripStringLiterals(lines[i])
		if strings.Count(line, "(") > strings.Count(line, ")") {
			return i + 1, strings.LastIndex(line, "(") + 1, true
		}
	}
	if !strings.Contains(message, "before newline") && !strings.Contains(message, "expected ')'") {
		return 0, 0, false
	}
	return 0, 0, false
}

func stripStringLiterals(line string) string {
	var b strings.Builder
	inString := false
	escaped := false
	for _, r := range line {
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if r == '\\' {
				escaped = true
				continue
			}
			if r == '"' {
				inString = false
			}
			continue
		}
		if r == '"' {
			inString = true
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func physicalGoLineForDirectiveLine(goPath string, reportedLine int) (int, bool) {
	entries, err := parseLineDirectives(goPath)
	if err != nil || len(entries) == 0 {
		return 0, false
	}
	for i := range entries {
		entry := entries[i]
		if reportedLine < entry.dingoLine {
			continue
		}
		nextGoLine := int(^uint(0) >> 1)
		if i+1 < len(entries) {
			nextGoLine = entries[i+1].goLine
		}
		goLine := entry.goLine + 1 + (reportedLine - entry.dingoLine)
		if goLine < nextGoLine {
			return goLine, true
		}
	}
	return 0, false
}

func makeTranspileDiagnostic(dingoPath string, source []byte, line, col int, message string) protocol.Diagnostic {
	line = clampSourceLine(source, line)
	startChar, endChar := diagnosticRangeForSourcePosition(dingoPath, source, line, col)

	return protocol.Diagnostic{
		Range: protocol.Range{
			Start: protocol.Position{
				Line:      uint32(max(0, line-1)),
				Character: uint32(startChar),
			},
			End: protocol.Position{
				Line:      uint32(max(0, line-1)),
				Character: uint32(endChar),
			},
		},
		Severity: protocol.DiagnosticSeverityError,
		Source:   "dingo",
		Message:  message,
	}
}

func diagnosticRangeForSourcePosition(dingoPath string, source []byte, line, col int) (int, int) {
	startChar, endChar := getLineRangeFromSource(dingoPath, source, line)
	if col > 0 {
		if len(source) == 0 {
			startChar = col - 1
			endChar = col
		} else {
			lineLen := getLineLengthFromSource(dingoPath, source, line)
			startChar = clampInt(col-1, 0, lineLen)
			endChar = clampInt(startChar+1, startChar+1, lineLen)
		}
	}
	if endChar <= startChar {
		endChar = startChar + 1
	}
	return startChar, endChar
}

// getLineRange returns the start and end character positions for a line.
// Uses token.FileSet for line extraction per CLAUDE.md guidelines.
// Returns (startChar, endChar) where startChar is the first non-whitespace character
// and endChar is the end of the line (for highlighting the meaningful content).
func getLineRange(filePath string, lineNum int) (int, int) {
	src, err := os.ReadFile(filePath)
	if err != nil {
		return 0, 1 // Fallback to first character
	}
	return getLineRangeFromSource(filePath, src, lineNum)
}

func getLineRangeFromSource(filePath string, src []byte, lineNum int) (int, int) {
	// Use token.FileSet to get line boundaries
	fset := token.NewFileSet()
	file := fset.AddFile(filePath, fset.Base(), len(src))
	file.SetLinesForContent(src)

	if lineNum < 1 || lineNum > file.LineCount() {
		return 0, 1
	}

	// Get line content using FileSet
	lineStart := file.Offset(file.LineStart(lineNum))
	lineEnd := len(src)
	if lineNum < file.LineCount() {
		lineEnd = file.Offset(file.LineStart(lineNum + 1))
	}

	lineContent := src[lineStart:lineEnd]

	// Remove trailing newline from length
	lineLen := len(lineContent)
	if lineLen > 0 && lineContent[lineLen-1] == '\n' {
		lineLen--
	}

	// Find first non-whitespace character
	startChar := 0
	for i := 0; i < lineLen; i++ {
		if lineContent[i] != ' ' && lineContent[i] != '\t' {
			startChar = i
			break
		}
	}

	return startChar, lineLen
}

func getLineLengthFromSource(filePath string, src []byte, lineNum int) int {
	_, end := getLineRangeFromSource(filePath, src, lineNum)
	return end
}

func clampSourceLine(src []byte, line int) int {
	if len(src) == 0 {
		return max(1, line)
	}
	lineCount := sourceLineCount(src)
	return clampInt(line, 1, lineCount)
}

func sourceLineCount(src []byte) int {
	if len(src) == 0 {
		return 1
	}
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	file.SetLinesForContent(src)
	lineCount := file.LineCount()
	if lineCount == 0 {
		lineCount = 1
	}
	return lineCount
}

func clampInt(value, minValue, maxValue int) int {
	if value < minValue {
		return minValue
	}
	if value > maxValue {
		return maxValue
	}
	return value
}
