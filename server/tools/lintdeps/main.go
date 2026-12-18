// Command lintdeps enforces the module boundaries of AGENTS.md §3 (`make lint-deps`).
//
// For every Go file under internal/:
//   - internal/platform/... may not import any module (internal/<module>/...);
//   - internal/<m>/... may import internal/platform/..., its own module, and the ROOT package of another module
//     internal/<t> only to use names declared in internal/<t>/api.go (the exported interfaces);
//   - importing a sub-package of another module (internal/<t>/x) is never allowed.
//
// cmd/ may import anything (it wires modules together). Usage: go run ./tools/lintdeps [server-dir]
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

func main() {
	root := "."
	if len(os.Args) > 1 {
		root = os.Args[1]
	}
	problems, files, err := Check(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "lint-deps:", err)
		os.Exit(2)
	}
	for _, p := range problems {
		fmt.Println("lint-deps:", p)
	}
	if len(problems) > 0 {
		fmt.Printf("lint-deps: FAILED (%d problems in %d files)\n", len(problems), files)
		os.Exit(1)
	}
	fmt.Printf("lint-deps: OK (%d files)\n", files)
}

// Check returns one message per violation and the number of files checked.
func Check(root string) ([]string, int, error) {
	modPath, err := modulePath(filepath.Join(root, "go.mod"))
	if err != nil {
		return nil, 0, err
	}
	internal := modPath + "/internal/"
	apiNames := map[string]map[string]bool{} // module -> names declared in api.go (nil = no api.go)
	var problems []string
	files := 0
	fset := token.NewFileSet()

	err = filepath.WalkDir(filepath.Join(root, "internal"), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") {
			return err
		}
		rel, _ := filepath.Rel(filepath.Join(root, "internal"), p)
		src := strings.SplitN(filepath.ToSlash(rel), "/", 2)[0]
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		files++
		relFile := filepath.ToSlash(filepath.Join("internal", rel))
		for _, imp := range f.Imports {
			ip, _ := strconv.Unquote(imp.Path.Value)
			if !strings.HasPrefix(ip, internal) {
				continue
			}
			parts := strings.Split(strings.TrimPrefix(ip, internal), "/")
			dst := parts[0]
			switch {
			case dst == src || dst == "platform":
				continue
			case src == "platform":
				problems = append(problems, fmt.Sprintf("%s imports %s: internal/platform must not depend on a module", relFile, ip))
				continue
			case len(parts) > 1:
				problems = append(problems, fmt.Sprintf("%s imports %s: only the root package of module %q (its api.go) may be imported", relFile, ip, dst))
				continue
			}
			names, ok := apiNames[dst]
			if !ok {
				names, err = declaredNames(fset, filepath.Join(root, "internal", dst, "api.go"))
				if err != nil {
					return err
				}
				apiNames[dst] = names
			}
			if names == nil {
				problems = append(problems, fmt.Sprintf("%s imports %s: module %q has no api.go, nothing is exported to other modules", relFile, ip, dst))
				continue
			}
			local := path.Base(ip)
			if imp.Name != nil {
				local = imp.Name.Name
			}
			if local == "_" || local == "." {
				problems = append(problems, fmt.Sprintf("%s imports %s as %q: blank and dot imports of another module are not allowed", relFile, ip, local))
				continue
			}
			for _, used := range selectors(f, local) {
				if !names[used] {
					problems = append(problems, fmt.Sprintf("%s uses %s.%s: not declared in internal/%s/api.go", relFile, local, used, dst))
				}
			}
		}
		return nil
	})
	sort.Strings(problems)
	return problems, files, err
}

// declaredNames returns the top-level names declared in file, or nil when the file does not exist.
func declaredNames(fset *token.FileSet, file string) (map[string]bool, error) {
	if _, err := os.Stat(file); os.IsNotExist(err) {
		return nil, nil
	}
	f, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				names[d.Name.Name] = true
			}
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.TypeSpec:
					names[s.Name.Name] = true
				case *ast.ValueSpec:
					for _, n := range s.Names {
						names[n.Name] = true
					}
				}
			}
		}
	}
	return names, nil
}

// selectors returns every Sel in expressions `local.Sel` in f.
func selectors(f *ast.File, local string) []string {
	seen := map[string]bool{}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		if se, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := se.X.(*ast.Ident); ok && id.Name == local && !seen[se.Sel.Name] {
				seen[se.Sel.Name] = true
				out = append(out, se.Sel.Name)
			}
		}
		return true
	})
	return out
}

func modulePath(gomod string) (string, error) {
	b, err := os.ReadFile(gomod)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "module" {
			return f[1], nil
		}
	}
	return "", fmt.Errorf("%s: no module line", gomod)
}
