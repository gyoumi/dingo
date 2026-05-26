package lsp

import (
	"go/scanner"
	"go/token"
	"strings"
	"unicode"

	"go.lsp.dev/protocol"
)

func (s *Server) nativeDingoFunctionDefinition(
	uri protocol.DocumentURI,
	pos protocol.Position,
) ([]protocol.Location, bool) {
	source, err := s.getDocumentSource(string(uri))
	if err != nil {
		return nil, false
	}
	name, ok := identifierAt(source, int(pos.Line), int(pos.Character))
	if !ok {
		return nil, false
	}

	fset := token.NewFileSet()
	file := fset.AddFile(uri.Filename(), fset.Base(), len(source))
	var scan scanner.Scanner
	scan.Init(file, source, nil, scanner.ScanComments)

	for {
		_, tok, _ := scan.Scan()
		if tok == token.EOF {
			break
		}
		if tok != token.FUNC {
			continue
		}

		funcNamePos, funcName, ok := nextFunctionName(&scan)
		if !ok || funcName != name {
			continue
		}
		p := fset.Position(funcNamePos)
		start := protocol.Position{Line: uint32(p.Line - 1), Character: uint32(p.Column - 1)}
		end := protocol.Position{Line: start.Line, Character: start.Character + uint32(len(funcName))}
		return []protocol.Location{
			{
				URI: uri,
				Range: protocol.Range{
					Start: start,
					End:   end,
				},
			},
		}, true
	}
	return nil, false
}

func nextFunctionName(scan *scanner.Scanner) (token.Pos, string, bool) {
	pos, tok, lit := scan.Scan()
	if tok == token.IDENT {
		return pos, lit, true
	}
	if tok != token.LPAREN {
		return token.NoPos, "", false
	}

	depth := 1
	for depth > 0 {
		_, tok, _ = scan.Scan()
		if tok == token.EOF {
			return token.NoPos, "", false
		}
		switch tok {
		case token.LPAREN:
			depth++
		case token.RPAREN:
			depth--
		}
	}

	pos, tok, lit = scan.Scan()
	if tok != token.IDENT {
		return token.NoPos, "", false
	}
	return pos, lit, true
}

func identifierAt(source []byte, zeroBasedLine, zeroBasedChar int) (string, bool) {
	lines := strings.Split(string(source), "\n")
	if zeroBasedLine < 0 || zeroBasedLine >= len(lines) {
		return "", false
	}
	line := lines[zeroBasedLine]
	if zeroBasedChar < 0 || zeroBasedChar > len(line) {
		return "", false
	}

	start := zeroBasedChar
	if start == len(line) || !isIdentifierRune(rune(line[start])) {
		start--
	}
	for start >= 0 && isIdentifierRune(rune(line[start])) {
		start--
	}
	start++

	end := zeroBasedChar
	for end < len(line) && isIdentifierRune(rune(line[end])) {
		end++
	}
	if end <= start {
		return "", false
	}
	return line[start:end], true
}

func isIdentifierRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}
