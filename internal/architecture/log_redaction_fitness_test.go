package architecture

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

var logMethods = map[string]bool{
	"Debug": true, "Info": true, "Warn": true, "Error": true, "Log": true, "LogAttrs": true,
	"DebugContext": true, "InfoContext": true, "WarnContext": true, "ErrorContext": true,
}

// TestLogsNeverRecordRawErrorText covers every log call, including process
// exit, stopped workers and telemetry flush in cmd/, which no unit test
// reaches: an error must go through errdesc (or a helper built on it), because
// its text can quote database values, payloads or query strings.
func TestLogsNeverRecordRawErrorText(t *testing.T) {
	for _, root := range []string{"../../cmd", "../../internal"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case d.IsDir() && (d.Name() == "testing" || d.Name() == "repocontract"):
				return filepath.SkipDir
			case d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go"):
				return nil
			}
			return checkLogCalls(t, path)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func checkLogCalls(t *testing.T, path string) error {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return err
	}
	ast.Inspect(file, func(n ast.Node) bool {
		for _, arg := range logArgs(n) {
			if rawErrorText(arg) {
				t.Errorf("%s: log call records raw error text; use errdesc", fset.Position(arg.Pos()))
			}
		}
		return true
	})
	return nil
}

// logArgs are the arguments of n that end up in a log record, if n is a log
// call. err.Error() has no arguments, so it is never mistaken for one.
func logArgs(n ast.Node) []ast.Expr {
	call, ok := n.(*ast.CallExpr)
	if !ok {
		return nil
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !logMethods[sel.Sel.Name] {
		return nil
	}
	if strings.HasSuffix(sel.Sel.Name, "Context") && len(call.Args) > 0 {
		return call.Args[1:] // the context only chooses the trace to join
	}
	return call.Args
}

// rawErrorText reports whether expr carries an error that no describer wraps.
func rawErrorText(expr ast.Expr) bool {
	raw := false
	ast.Inspect(expr, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.CallExpr:
			if describes(v) {
				return false
			}
			raw = raw || isErrorMethod(v)
		case *ast.SelectorExpr:
			return false // a field or constant, not an error value
		case *ast.Ident:
			raw = raw || v.Name == "err" || v.Name == "cause" || strings.HasSuffix(v.Name, "Err")
		}
		return !raw
	})
	return raw
}

// describes reports whether call returns a value-free text of its argument.
func describes(call *ast.CallExpr) bool {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		pkg, ok := fun.X.(*ast.Ident)
		return ok && (pkg.Name == "errdesc" || pkg.Name == "decodeerr" || pkg.Name == "errors")
	case *ast.Ident:
		return fun.Name == "sanitizeErr" || fun.Name == "panicText"
	}
	return false
}

func isErrorMethod(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Error" && len(call.Args) == 0
}
