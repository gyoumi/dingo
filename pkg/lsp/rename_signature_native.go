package lsp

import (
	"context"
	"encoding/json"
	"go/scanner"
	"go/token"
	"os/exec"
	"strings"

	"go.lsp.dev/jsonrpc2"
	"go.lsp.dev/protocol"
)

func (s *Server) handlePrepareRename(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.PrepareRenameParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, err)
	}
	if !isDingoFile(params.TextDocument.URI) {
		return reply(ctx, nil, nil)
	}
	source, err := s.getDocumentSource(string(params.TextDocument.URI))
	if err != nil {
		return reply(ctx, nil, nil)
	}
	_, rng, ok := identifierRangeAt(source, int(params.Position.Line), int(params.Position.Character))
	if !ok {
		return reply(ctx, nil, nil)
	}
	return reply(ctx, rng, nil)
}

func (s *Server) handleRename(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.RenameParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, err)
	}
	if !isDingoFile(params.TextDocument.URI) {
		return reply(ctx, protocol.WorkspaceEdit{}, nil)
	}
	source, err := s.getDocumentSource(string(params.TextDocument.URI))
	if err != nil {
		return reply(ctx, protocol.WorkspaceEdit{}, nil)
	}
	name, _, ok := identifierRangeAt(source, int(params.Position.Line), int(params.Position.Character))
	if !ok || !isValidIdentifier(params.NewName) {
		return reply(ctx, protocol.WorkspaceEdit{}, nil)
	}
	edits := make([]protocol.TextEdit, 0)
	for _, rng := range identifierRanges(source, name) {
		edits = append(edits, protocol.TextEdit{
			Range:   rng,
			NewText: params.NewName,
		})
	}
	return reply(ctx, protocol.WorkspaceEdit{
		Changes: map[protocol.DocumentURI][]protocol.TextEdit{
			params.TextDocument.URI: edits,
		},
	}, nil)
}

func (s *Server) handleSignatureHelp(ctx context.Context, reply jsonrpc2.Replier, req jsonrpc2.Request) error {
	var params protocol.SignatureHelpParams
	if err := json.Unmarshal(req.Params(), &params); err != nil {
		return reply(ctx, nil, err)
	}
	if !isDingoFile(params.TextDocument.URI) {
		return reply(ctx, nil, nil)
	}
	source, err := s.getDocumentSource(string(params.TextDocument.URI))
	if err != nil {
		return reply(ctx, nil, nil)
	}
	call, activeParam, ok := callExpressionBeforePosition(source, int(params.Position.Line), int(params.Position.Character))
	if !ok {
		return reply(ctx, nil, nil)
	}
	label, paramsList, ok := s.signatureForCall(ctx, source, call)
	if !ok {
		return reply(ctx, nil, nil)
	}
	signature := protocol.SignatureInformation{
		Label:      label,
		Parameters: signatureParameters(paramsList),
	}
	help := protocol.SignatureHelp{
		Signatures:      []protocol.SignatureInformation{signature},
		ActiveSignature: 0,
		ActiveParameter: uint32(activeParam),
	}
	return reply(ctx, help, nil)
}

func (s *Server) nativeIdentifierReferences(uri protocol.DocumentURI, pos protocol.Position) ([]protocol.Location, bool) {
	source, err := s.getDocumentSource(string(uri))
	if err != nil {
		return nil, false
	}
	name, _, ok := identifierRangeAt(source, int(pos.Line), int(pos.Character))
	if !ok {
		return nil, false
	}
	ranges := identifierRanges(source, name)
	if len(ranges) == 0 {
		return nil, false
	}
	locations := make([]protocol.Location, 0, len(ranges))
	for _, rng := range ranges {
		locations = append(locations, protocol.Location{URI: uri, Range: rng})
	}
	return locations, true
}

func (s *Server) nativeTypeDefinition(uri protocol.DocumentURI, pos protocol.Position) ([]protocol.Location, bool) {
	source, err := s.getDocumentSource(string(uri))
	if err != nil {
		return nil, false
	}
	name, _, ok := identifierRangeAt(source, int(pos.Line), int(pos.Character))
	if !ok {
		return nil, false
	}
	offset, ok := offsetForPosition(source, int(pos.Line), int(pos.Character))
	if !ok {
		return nil, false
	}
	typeName := name
	if inferred, ok := inferLocalVariableType(source, name, offset); ok {
		typeName = inferred
	}
	rng, ok := typeDeclarationRange(source, typeName)
	if !ok {
		return nil, false
	}
	return []protocol.Location{{URI: uri, Range: rng}}, true
}

func (s *Server) nativePrepareCallHierarchy(uri protocol.DocumentURI, pos protocol.Position) ([]protocol.CallHierarchyItem, bool) {
	locations, ok := s.nativeDingoFunctionDefinition(uri, pos)
	if !ok || len(locations) == 0 {
		return nil, false
	}
	source, err := s.getDocumentSource(string(uri))
	if err != nil {
		return nil, false
	}
	name, _, ok := identifierRangeAt(source, int(pos.Line), int(pos.Character))
	if !ok {
		return nil, false
	}
	loc := locations[0]
	return []protocol.CallHierarchyItem{{
		Name:           name,
		Kind:           protocol.SymbolKindFunction,
		URI:            uri,
		Range:          loc.Range,
		SelectionRange: loc.Range,
	}}, true
}

func identifierRangeAt(source []byte, zeroBasedLine, zeroBasedChar int) (string, protocol.Range, bool) {
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(source))
	file.SetLinesForContent(source)
	var scan scanner.Scanner
	scan.Init(file, source, nil, 0)

	for {
		pos, tok, lit := scan.Scan()
		if tok == token.EOF {
			break
		}
		if tok != token.IDENT {
			continue
		}
		position := fset.Position(pos)
		line := position.Line - 1
		start := position.Column - 1
		end := start + len(lit)
		if line == zeroBasedLine && zeroBasedChar >= start && zeroBasedChar <= end {
			return lit, protocol.Range{
				Start: protocol.Position{Line: uint32(line), Character: uint32(start)},
				End:   protocol.Position{Line: uint32(line), Character: uint32(end)},
			}, true
		}
	}
	return "", protocol.Range{}, false
}

func identifierRanges(source []byte, name string) []protocol.Range {
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(source))
	file.SetLinesForContent(source)
	var scan scanner.Scanner
	scan.Init(file, source, nil, 0)

	var ranges []protocol.Range
	for {
		pos, tok, lit := scan.Scan()
		if tok == token.EOF {
			break
		}
		if tok != token.IDENT || lit != name {
			continue
		}
		position := fset.Position(pos)
		start := position.Column - 1
		ranges = append(ranges, protocol.Range{
			Start: protocol.Position{Line: uint32(position.Line - 1), Character: uint32(start)},
			End:   protocol.Position{Line: uint32(position.Line - 1), Character: uint32(start + len(lit))},
		})
	}
	return ranges
}

func typeDeclarationRange(source []byte, typeName string) (protocol.Range, bool) {
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(source))
	file.SetLinesForContent(source)
	var scan scanner.Scanner
	scan.Init(file, source, nil, 0)

	for {
		_, tok, _ := scan.Scan()
		if tok == token.EOF {
			break
		}
		if tok != token.TYPE {
			continue
		}
		pos, tok, lit := scan.Scan()
		if tok != token.IDENT || lit != typeName {
			continue
		}
		position := fset.Position(pos)
		start := position.Column - 1
		return protocol.Range{
			Start: protocol.Position{Line: uint32(position.Line - 1), Character: uint32(start)},
			End:   protocol.Position{Line: uint32(position.Line - 1), Character: uint32(start + len(lit))},
		}, true
	}
	return protocol.Range{}, false
}

func isValidIdentifier(value string) bool {
	if value == "" {
		return false
	}
	for i, r := range value {
		if i == 0 && !isIdentifierStart(r) {
			return false
		}
		if i > 0 && !isIdentifierPart(r) {
			return false
		}
	}
	return true
}

func isIdentifierStart(r rune) bool {
	return r == '_' || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z')
}

func callExpressionBeforePosition(source []byte, zeroBasedLine, zeroBasedChar int) (string, int, bool) {
	lines := strings.Split(string(source), "\n")
	if zeroBasedLine < 0 || zeroBasedLine >= len(lines) || zeroBasedChar < 0 || zeroBasedChar > len(lines[zeroBasedLine]) {
		return "", 0, false
	}
	prefix := lines[zeroBasedLine][:zeroBasedChar]
	open := strings.LastIndex(prefix, "(")
	if open < 0 {
		return "", 0, false
	}
	nameEnd := open
	nameStart := nameEnd - 1
	for nameStart >= 0 {
		r := rune(prefix[nameStart])
		if !isIdentifierPart(r) && r != '.' {
			break
		}
		nameStart--
	}
	call := strings.Trim(prefix[nameStart+1:nameEnd], " \t")
	if call == "" {
		return "", 0, false
	}
	activeParam := strings.Count(prefix[open+1:], ",")
	return call, activeParam, true
}

func (s *Server) signatureForCall(ctx context.Context, source []byte, call string) (string, []string, bool) {
	if dot := strings.LastIndex(call, "."); dot > 0 {
		qualifier := call[:dot]
		name := call[dot+1:]
		importPath, ok := importPathForQualifier(source, qualifier)
		if !ok {
			return "", nil, false
		}
		return s.importedFunctionSignature(ctx, importPath, name)
	}
	return localFunctionSignature(source, call)
}

func localFunctionSignature(source []byte, name string) (string, []string, bool) {
	lines := strings.Split(string(source), "\n")
	prefix := "func " + name + "("
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, prefix) {
			continue
		}
		if idx := strings.Index(trimmed, "{"); idx >= 0 {
			trimmed = strings.TrimSpace(trimmed[:idx])
		}
		return trimmed, parametersFromSignature(trimmed), true
	}
	return "", nil, false
}

func (s *Server) importedFunctionSignature(ctx context.Context, importPath, name string) (string, []string, bool) {
	cmd := exec.CommandContext(ctx, "go", "doc", "-short", importPath+"."+name)
	if s.workspacePath != "" {
		cmd.Dir = s.workspacePath
	}
	output, err := cmd.Output()
	if err != nil {
		return "", nil, false
	}
	for _, line := range strings.Split(string(output), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "func "+name+"(") {
			return line, parametersFromSignature(line), true
		}
	}
	return "", nil, false
}

func parametersFromSignature(signature string) []string {
	open := strings.Index(signature, "(")
	close := strings.LastIndex(signature, ")")
	if open < 0 || close <= open {
		return nil
	}
	inside := strings.TrimSpace(signature[open+1 : close])
	if inside == "" {
		return nil
	}
	var params []string
	for _, param := range strings.Split(inside, ",") {
		param = strings.TrimSpace(param)
		if param != "" {
			params = append(params, param)
		}
	}
	return params
}

func signatureParameters(params []string) []protocol.ParameterInformation {
	result := make([]protocol.ParameterInformation, 0, len(params))
	for _, param := range params {
		result = append(result, protocol.ParameterInformation{Label: param})
	}
	return result
}
