package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// sqlArg is the position of the SQL text in the pgx and sqlc methods that take it: after the context, except
// pgx.Batch.Queue, which has no context.
var sqlArg = map[string]int{"Exec": 1, "Query": 1, "QueryRow": 1, "Prepare": 2, "Queue": 0, "ExecParams": 1}

// TestNfrSec_SQLIsParameterised (PRD 9 "参数化查询", architecture 11.1): in every non-test Go file under
// server/internal/ and server/cmd/, the code of the two shipped binaries (cmd/api and cmd/worker), the SQL text given
// to Exec, Query, QueryRow or Prepare is a constant: a string literal, a package-level constant, or a + of those.
// Values reach the database only as $n arguments, so no request data can become SQL. sqlc's generated code passes its
// named constants, so it passes too. A call whose SQL is built at run time (fmt.Sprintf, a variable, strings.Join, a
// concatenation with a variable) fails the test with its position. server/tools/ is not scanned: it holds development
// tools (make perf-queries runs a script's SQL, as psql does) that are never built into an image (CI-D-017 (7)).
func TestNfrSec_SQLIsParameterised(t *testing.T) {
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	var problems []string
	calls := 0
	for _, dir := range []string{"internal", "cmd"} {
		pkgs := map[string][]*ast.File{} // directory → files, to resolve package-level constants
		err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			src, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			f, err := parser.ParseFile(fset, p, src, 0)
			if err != nil {
				return err
			}
			pkgs[filepath.Dir(p)] = append(pkgs[filepath.Dir(p)], f)
			return nil
		})
		require.NoError(t, err)
		for _, files := range pkgs {
			consts := map[string]bool{}
			for _, f := range files {
				for _, decl := range f.Decls {
					if g, ok := decl.(*ast.GenDecl); ok && g.Tok == token.CONST {
						for _, s := range g.Specs {
							for _, n := range s.(*ast.ValueSpec).Names {
								consts[n.Name] = true
							}
						}
					}
				}
			}
			for _, f := range files {
				ast.Inspect(f, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					i, ok := sqlArg[sel.Sel.Name]
					if !ok || len(call.Args) <= i { // Redis pipeline Exec(ctx) and the like
						return true
					}
					calls++
					if !constSQL(call.Args[i], consts) {
						problems = append(problems, fset.Position(call.Pos()).String()+": "+sel.Sel.Name+" with SQL built at run time")
					}
					return true
				})
			}
		}
	}
	require.Empty(t, problems)
	require.Greater(t, calls, 50, "the scan found the database calls")
	t.Logf("%d database calls checked", calls)

	// control: the rule itself
	consts := map[string]bool{"getUser": true}
	for src, want := range map[string]bool{
		"`SELECT 1`":                        true,
		"getUser":                           true,
		"(getUser + ` LIMIT 1`)":            true,
		"fmt.Sprintf(`SELECT %s`, col)":     false,
		"`SELECT * FROM t WHERE a = '` + q": false,
		"query":                             false,
		"strings.Join(parts, ` AND `)":      false,
		"getUser + strconv.Itoa(limit)":     false,
	} {
		e, err := parser.ParseExpr(src)
		require.NoError(t, err)
		require.Equal(t, want, constSQL(e, consts), src)
	}

	// control: scopes. A local variable that shadows a package constant is not constant; a local constant is.
	f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x\n"+
		"func a() { query := fmt.Sprintf(`SELECT %s`, c); db.Query(ctx, query) }\n"+
		"func b() { const local = `SELECT 1`; db.Query(ctx, local) }\n", 0)
	require.NoError(t, err)
	got := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && call.Fun.(*ast.SelectorExpr).Sel.Name == "Query" {
			got[call.Args[1].(*ast.Ident).Name] = constSQL(call.Args[1], map[string]bool{"query": true})
		}
		return true
	})
	require.Equal(t, map[string]bool{"query": false, "local": true}, got)
}

// constSQL reports whether e is a compile-time string: a literal, a constant, or a + or parentheses of those. An
// identifier the parser resolved within its file is constant exactly when it was declared const (so a local variable
// that shadows a package constant is caught); an unresolved one is looked up in the package's constants.
func constSQL(e ast.Expr, consts map[string]bool) bool {
	switch v := e.(type) {
	case *ast.BasicLit:
		return v.Kind == token.STRING
	case *ast.Ident:
		if v.Obj != nil { //nolint:staticcheck // ast.Object is deprecated, but it is the parser's own scope resolution
			return v.Obj.Kind == ast.Con //nolint:staticcheck // see above
		}
		return consts[v.Name]
	case *ast.ParenExpr:
		return constSQL(v.X, consts)
	case *ast.BinaryExpr:
		return v.Op == token.ADD && constSQL(v.X, consts) && constSQL(v.Y, consts)
	}
	return false
}
