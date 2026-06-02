package transpiler

import (
	"errors"
	"strings"
	"testing"
)

func TestErrorPropInVoidFunction(t *testing.T) {
	tests := []struct {
		name           string
		source         string
		expectError    bool
		errorContains  []string
		outputContains []string
	}{
		{
			name: "? in main() produces error",
			source: `package main

import "strconv"

func main() {
	val := strconv.Atoi("42")?
	_ = val
}
`,
			expectError:   true,
			errorContains: []string{"cannot use ? operator", "main"},
		},
		{
			name: "? in init() produces error",
			source: `package main

func mayFail() error {
	return nil
}

func init() {
	mayFail()?
}
`,
			expectError:   true,
			errorContains: []string{"cannot use ? operator", "init"},
		},
		{
			name: "? in custom void function produces error",
			source: `package main

func mayFail() error {
	return nil
}

func processItems() {
	mayFail()?
}
`,
			expectError:   true,
			errorContains: []string{"cannot use ? operator", "processItems"},
		},
		{
			name: "? in function returning int (no error) produces error",
			source: `package main

import "strconv"

func getCount() int {
	n := strconv.Atoi("42")?
	return n
}
`,
			expectError:   true,
			errorContains: []string{"cannot use ? operator", "getCount"},
		},
		{
			name: "? in function returning error - succeeds",
			source: `package main

func mayFail() error {
	return nil
}

func wrapper() error {
	mayFail()?
	return nil
}
`,
			expectError:    false,
			outputContains: []string{"func wrapper() error"},
		},
		{
			name: "? in function returning (int, error) - succeeds",
			source: `package main

import "strconv"

func parseNumber() (int, error) {
	val := strconv.Atoi("42")?
	return val, nil
}
`,
			expectError:    false,
			outputContains: []string{"func parseNumber() (int, error)"},
		},
		{
			name: "? in error-returning closure inside main - succeeds",
			source: `package main

import "fmt"

func mayFail() error {
	return nil
}

func main() {
	f := func() error {
		mayFail()?
		return nil
	}
	if err := f(); err != nil {
		fmt.Println(err)
	}
}
`,
			expectError:    false,
			outputContains: []string{"func() error"},
		},
		{
			name: "error message suggests alternatives",
			source: `package main

func mayFail() error {
	return nil
}

func main() {
	mayFail()?
}
`,
			expectError:   true,
			errorContains: []string{"cannot use ? operator", "helper function that returns error", "handle the error explicitly"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := PureASTTranspile([]byte(tt.source), "test_void.dingo")

			if tt.expectError {
				if err == nil {
					t.Fatalf("expected transpilation error, got nil\nGenerated output:\n%s", string(result))
				}
				for _, substr := range tt.errorContains {
					if !strings.Contains(err.Error(), substr) {
						t.Errorf("error should contain %q, got: %s", substr, err.Error())
					}
				}
			} else {
				if err != nil {
					t.Fatalf("expected successful transpilation, got error: %v", err)
				}
				goCode := string(result)
				for _, substr := range tt.outputContains {
					if !strings.Contains(goCode, substr) {
						t.Errorf("output should contain %q, got:\n%s", substr, goCode)
					}
				}
			}
		})
	}
}

func TestErrorPropInVoidFunctionHasQuestionDiagnosticPosition(t *testing.T) {
	source := `package main

func describeUser() (string, error) {
	return "ada", nil
}

func main() {
	description := "ada"
	description?
}
`

	_, err := PureASTTranspile([]byte(source), "test_void.dingo")
	if err == nil {
		t.Fatal("expected transpilation error")
	}

	var transpileErr *TranspileError
	if !errors.As(err, &transpileErr) {
		t.Fatalf("expected structured TranspileError, got %T: %v", err, err)
	}
	if transpileErr.Line != 9 {
		t.Fatalf("expected diagnostic line 9, got %d (%v)", transpileErr.Line, err)
	}
	if transpileErr.Col != 13 {
		t.Fatalf("expected diagnostic column 13 for '?', got %d (%v)", transpileErr.Col, err)
	}
	if transpileErr.Kind != ErrorKindErrorPropagation {
		t.Fatalf("expected ErrorKindErrorPropagation, got %v", transpileErr.Kind)
	}
}
