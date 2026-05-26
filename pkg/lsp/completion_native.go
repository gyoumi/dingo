package lsp

import (
	"context"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"go.lsp.dev/protocol"
)

func (s *Server) nativePackageSelectorCompletion(
	ctx context.Context,
	uri protocol.DocumentURI,
	pos protocol.Position,
) (*protocol.CompletionList, bool) {
	source, err := s.getDocumentSource(string(uri))
	if err != nil {
		return nil, false
	}
	qualifier, typed, ok := selectorPrefixAt(source, int(pos.Line), int(pos.Character))
	if !ok {
		return nil, false
	}

	importPath, ok := importPathForQualifier(source, qualifier)
	if !ok {
		return nil, false
	}

	items, err := s.packageExportCompletions(ctx, importPath, typed)
	if err != nil || len(items) == 0 {
		if err != nil {
			s.config.Logger.Debugf("[Completion] Native package selector completion failed for %s: %v", importPath, err)
		}
		return nil, false
	}
	return &protocol.CompletionList{Items: items}, true
}

func (s *Server) nativeLocalSelectorCompletion(
	uri protocol.DocumentURI,
	pos protocol.Position,
) (*protocol.CompletionList, bool) {
	source, err := s.getDocumentSource(string(uri))
	if err != nil {
		return nil, false
	}
	qualifier, typed, ok := selectorPrefixAt(source, int(pos.Line), int(pos.Character))
	if !ok {
		return nil, false
	}
	if _, ok := importPathForQualifier(source, qualifier); ok {
		return nil, false
	}
	offset, ok := offsetForPosition(source, int(pos.Line), int(pos.Character))
	if !ok {
		return nil, false
	}

	typeName, ok := inferLocalVariableType(source, qualifier, offset)
	if !ok {
		return nil, false
	}
	fields := structFieldsByType(source)[typeName]
	if len(fields) == 0 {
		return nil, false
	}

	items := make([]protocol.CompletionItem, 0, len(fields))
	for _, field := range fields {
		if !strings.HasPrefix(field, typed) {
			continue
		}
		items = append(items, protocol.CompletionItem{
			Label:  field,
			Kind:   protocol.CompletionItemKindField,
			Detail: typeName,
		})
	}
	if len(items) == 0 {
		return nil, false
	}
	return &protocol.CompletionList{Items: items}, true
}

func selectorPrefixAt(source []byte, zeroBasedLine, zeroBasedChar int) (qualifier, typed string, ok bool) {
	lines := strings.Split(string(source), "\n")
	if zeroBasedLine < 0 || zeroBasedLine >= len(lines) {
		return "", "", false
	}
	line := lines[zeroBasedLine]
	if zeroBasedChar < 0 || zeroBasedChar > len(line) {
		return "", "", false
	}
	prefix := line[:zeroBasedChar]
	dot := strings.LastIndex(prefix, ".")
	if dot <= 0 {
		return "", "", false
	}

	typed = prefix[dot+1:]
	if !isIdentifierFragment(typed) {
		return "", "", false
	}

	start := dot - 1
	for start >= 0 {
		r := rune(prefix[start])
		if !isIdentifierPart(r) {
			break
		}
		start--
	}
	qualifier = prefix[start+1 : dot]
	if qualifier == "" {
		return "", "", false
	}
	return qualifier, typed, true
}

func offsetForPosition(source []byte, zeroBasedLine, zeroBasedChar int) (int, bool) {
	lines := strings.Split(string(source), "\n")
	if zeroBasedLine < 0 || zeroBasedLine >= len(lines) {
		return 0, false
	}
	if zeroBasedChar < 0 || zeroBasedChar > len(lines[zeroBasedLine]) {
		return 0, false
	}
	offset := 0
	for i := 0; i < zeroBasedLine; i++ {
		offset += len(lines[i]) + 1
	}
	return offset + zeroBasedChar, true
}

func isIdentifierFragment(value string) bool {
	for _, r := range value {
		if !isIdentifierPart(r) {
			return false
		}
	}
	return true
}

func isIdentifierPart(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

func importPathForQualifier(source []byte, qualifier string) (string, bool) {
	imports := scanImports(source)
	path, ok := imports[qualifier]
	return path, ok
}

func scanImports(source []byte) map[string]string {
	imports := make(map[string]string)
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(source))
	var s scanner.Scanner
	s.Init(file, source, nil, scanner.ScanComments)

	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		if tok != token.IMPORT {
			continue
		}

		_, nextTok, nextLit := s.Scan()
		if nextTok == token.STRING {
			addImport(imports, "", nextLit)
			continue
		}
		if nextTok != token.LPAREN {
			continue
		}
		for {
			_, tok, lit = s.Scan()
			if tok == token.EOF || tok == token.RPAREN {
				break
			}
			if tok == token.STRING {
				addImport(imports, "", lit)
				continue
			}
			if tok != token.IDENT {
				continue
			}
			alias := lit
			_, tok, lit = s.Scan()
			if tok == token.STRING {
				addImport(imports, alias, lit)
			}
		}
	}
	return imports
}

func addImport(imports map[string]string, alias, literal string) {
	importPath, err := strconv.Unquote(literal)
	if err != nil || importPath == "" {
		return
	}
	name := alias
	if name == "" {
		name = filepath.Base(importPath)
	}
	if name == "." || name == "_" {
		return
	}
	imports[name] = importPath
}

func (s *Server) packageExportCompletions(ctx context.Context, importPath, typed string) ([]protocol.CompletionItem, error) {
	cmd := exec.CommandContext(ctx, "go", "list", "-f", "{{.Dir}}", importPath)
	if s.workspacePath != "" {
		cmd.Dir = s.workspacePath
	}
	output, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	dir := strings.TrimSpace(string(output))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]protocol.CompletionItem)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filepath.Join(dir, entry.Name()), nil, parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil && ast.IsExported(d.Name.Name) && strings.HasPrefix(d.Name.Name, typed) {
					seen[d.Name.Name] = protocol.CompletionItem{
						Label:  d.Name.Name,
						Kind:   protocol.CompletionItemKindFunction,
						Detail: importPath,
					}
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					for _, item := range completionItemsForSpec(importPath, typed, spec, d.Tok) {
						seen[item.Label] = item
					}
				}
			}
		}
	}

	labels := make([]string, 0, len(seen))
	for label := range seen {
		labels = append(labels, label)
	}
	sort.Strings(labels)
	items := make([]protocol.CompletionItem, 0, len(labels))
	for _, label := range labels {
		items = append(items, seen[label])
	}
	return items, nil
}

func completionItemsForSpec(importPath, typed string, spec ast.Spec, tok token.Token) []protocol.CompletionItem {
	var names []*ast.Ident
	switch s := spec.(type) {
	case *ast.TypeSpec:
		names = []*ast.Ident{s.Name}
	case *ast.ValueSpec:
		names = s.Names
	default:
		return nil
	}

	kind := protocol.CompletionItemKindVariable
	switch tok {
	case token.TYPE:
		kind = protocol.CompletionItemKindStruct
	case token.CONST:
		kind = protocol.CompletionItemKindConstant
	}

	items := make([]protocol.CompletionItem, 0, len(names))
	for _, name := range names {
		if name == nil || !ast.IsExported(name.Name) || !strings.HasPrefix(name.Name, typed) {
			continue
		}
		items = append(items, protocol.CompletionItem{
			Label:  name.Name,
			Kind:   kind,
			Detail: importPath,
		})
	}
	return items
}

func structFieldsByType(source []byte) map[string][]string {
	result := make(map[string][]string)
	lines := strings.Split(string(source), "\n")
	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(trimmed, "type ") || !strings.Contains(trimmed, " struct") || !strings.Contains(trimmed, "{") {
			continue
		}
		parts := strings.Fields(trimmed)
		if len(parts) < 3 {
			continue
		}
		typeName := parts[1]
		var fields []string
		for i++; i < len(lines); i++ {
			fieldLine := strings.TrimSpace(lines[i])
			if strings.HasPrefix(fieldLine, "}") {
				break
			}
			field := leadingIdentifier(fieldLine)
			if field != "" {
				fields = append(fields, field)
			}
		}
		result[typeName] = fields
	}
	return result
}

func inferLocalVariableType(source []byte, variable string, beforeOffset int) (string, bool) {
	prefix := string(source[:beforeOffset])
	lines := strings.Split(prefix, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, variable) {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(line, variable))
		switch {
		case strings.HasPrefix(rest, ":="):
			return inferAssignedType(source, strings.TrimSpace(strings.TrimPrefix(rest, ":=")))
		case strings.HasPrefix(rest, "var "):
			return leadingIdentifier(strings.TrimSpace(strings.TrimPrefix(rest, "var "))), true
		}
	}
	return "", false
}

func inferAssignedType(source []byte, expr string) (string, bool) {
	expr = strings.TrimSpace(strings.TrimPrefix(expr, "&"))
	name := leadingIdentifier(expr)
	if name == "" {
		return "", false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(expr, name))
	if strings.HasPrefix(rest, "{") {
		return name, true
	}
	if strings.HasPrefix(rest, "(") {
		return functionReturnType(source, name)
	}
	return "", false
}

func functionReturnType(source []byte, functionName string) (string, bool) {
	lines := strings.Split(string(source), "\n")
	prefix := "func " + functionName + "("
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		closeParen := strings.LastIndex(line, ")")
		openBrace := strings.LastIndex(line, "{")
		if closeParen == -1 || openBrace == -1 || closeParen >= openBrace {
			return "", false
		}
		returnType := strings.TrimSpace(line[closeParen+1 : openBrace])
		if strings.HasPrefix(returnType, "(") {
			return "", false
		}
		return leadingIdentifier(strings.TrimPrefix(returnType, "*")), true
	}
	return "", false
}

func leadingIdentifier(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	end := 0
	for end < len(value) && isIdentifierPart(rune(value[end])) {
		end++
	}
	return value[:end]
}
