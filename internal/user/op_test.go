package user_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestEveryStoreMethodTraced keeps new store methods from going untraced:
// each exported method of *store starts with
// ctx, end := s.op(ctx, "UserStore.<Method>") and defer func() { end(err) }().
// The flags keep the span names of the store they came from.
func TestEveryStoreMethodTraced(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	methods := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || !fn.Name.IsExported() {
				continue
			}
			star, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
			if !ok {
				continue
			}
			if recv, ok := star.X.(*ast.Ident); !ok || recv.Name != "store" {
				continue
			}
			methods++
			want := "UserStore." + fn.Name.Name
			if fn.Name.Name == "Flagged" || fn.Name.Name == "SetFlag" {
				want = "FlagStore." + fn.Name.Name
			}
			if !startsWithOp(fn, want) {
				t.Errorf("%s: %s must begin with ctx, end := s.op(ctx, %q) and defer func() { end(err) }()", fset.Position(fn.Pos()), want, want)
			}
		}
	}
	if methods < 45 {
		t.Errorf("found %d store methods; the check is not seeing the store", methods)
	}
}

func startsWithOp(fn *ast.FuncDecl, name string) bool {
	if fn.Body == nil || len(fn.Body.List) < 2 {
		return false
	}
	assign, ok := fn.Body.List[0].(*ast.AssignStmt)
	if !ok || len(assign.Rhs) != 1 {
		return false
	}
	call, ok := assign.Rhs[0].(*ast.CallExpr)
	if !ok || len(call.Args) != 2 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "op" {
		return false
	}
	lit, ok := call.Args[1].(*ast.BasicLit)
	if !ok {
		return false
	}
	got, err := strconv.Unquote(lit.Value)
	if err != nil || got != name {
		return false
	}
	def, ok := fn.Body.List[1].(*ast.DeferStmt)
	if !ok {
		return false
	}
	deferred, ok := def.Call.Fun.(*ast.FuncLit)
	if !ok || len(deferred.Body.List) != 1 {
		return false
	}
	stmt, ok := deferred.Body.List[0].(*ast.ExprStmt)
	if !ok {
		return false
	}
	endCall, ok := stmt.X.(*ast.CallExpr)
	if !ok {
		return false
	}
	ident, ok := endCall.Fun.(*ast.Ident)
	return ok && ident.Name == "end"
}
