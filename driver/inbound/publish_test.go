package inbound

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

func TestApplyPairedHasGodoc(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "publish.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		method, ok := decl.(*ast.FuncDecl)
		if !ok || method.Recv == nil || method.Name.Name != "ApplyPaired" {
			continue
		}
		if method.Doc.Text() == "" {
			t.Fatal("Publisher.ApplyPaired needs a declaration comment describing pairing admission")
		}
		return
	}
	t.Fatal("Publisher.ApplyPaired declaration is missing")
}
