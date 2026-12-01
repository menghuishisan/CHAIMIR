// Checks the single periodic-task activation boundary without running the server.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const compositionRoot = "backend/cmd/server/main.go"
const backgroundPackage = "chaimir/internal/platform/background"

func main() {
	files := token.NewFileSet()
	starts := 0
	err := filepath.WalkDir("backend", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == "sqlcgen" {
			return filepath.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, imp := range file.Imports {
			importPath, _ := strconv.Unquote(imp.Path.Value)
			if importPath != backgroundPackage {
				continue
			}
			qualifier := "background"
			if imp.Name != nil {
				qualifier = imp.Name.Name
			}
			if qualifier == "." {
				return fmt.Errorf("%s: use a qualified background import", files.Position(imp.Pos()))
			}
			var allowed *ast.SelectorExpr
			if filepath.ToSlash(path) == compositionRoot {
				allowed = startAfterAssembly(file, qualifier)
			}
			for n := range ast.Preorder(file) {
				selector, ok := n.(*ast.SelectorExpr)
				if !ok || ident(selector.X) != qualifier || selector.Sel.Name != "Start" {
					continue
				}
				if selector != allowed {
					return fmt.Errorf("%s: background.Start belongs only in run after successful module assembly", files.Position(selector.Pos()))
				}
				starts++
			}
		}
		return nil
	})
	if err == nil && starts != 1 {
		err = fmt.Errorf("expected one background.Start call after module assembly; found %d", starts)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("Periodic tasks have one activation point after module assembly.")
}

// Require a direct handoff from successful assembly to activation; an
// intervening statement could replace or mutate the assembled task set.
func startAfterAssembly(file *ast.File, qualifier string) *ast.SelectorExpr {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != "run" || fn.Body == nil {
			continue
		}
		body := fn.Body.List
		for i, stmt := range body {
			if i+2 >= len(body) {
				break
			}
			assign, ok := stmt.(*ast.AssignStmt)
			if !ok || len(assign.Lhs) != 2 || len(assign.Rhs) != 1 {
				continue
			}
			assembly, ok := assign.Rhs[0].(*ast.CallExpr)
			if !ok || ident(assembly.Fun) != "assembleModules" || !returnsOnError(body[i+1], ident(assign.Lhs[1])) {
				continue
			}
			tasks := ident(assign.Lhs[0])
			start, ok := body[i+2].(*ast.AssignStmt)
			if tasks == "" || tasks == "_" || !ok || len(start.Rhs) != 1 {
				continue
			}
			call, ok := start.Rhs[0].(*ast.CallExpr)
			if !ok {
				continue
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if ok && ident(selector.X) == qualifier && selector.Sel.Name == "Start" && len(call.Args) == 2 && ident(call.Args[1]) == tasks && call.Ellipsis.IsValid() {
				return selector
			}
		}
	}
	return nil
}

func returnsOnError(stmt ast.Stmt, name string) bool {
	guard, ok := stmt.(*ast.IfStmt)
	if !ok || name == "" || name == "_" || guard.Init != nil || guard.Else != nil || len(guard.Body.List) != 1 {
		return false
	}
	cond, ok := guard.Cond.(*ast.BinaryExpr)
	if !ok || cond.Op != token.NEQ || ident(cond.X) != name || ident(cond.Y) != "nil" {
		return false
	}
	ret, ok := guard.Body.List[0].(*ast.ReturnStmt)
	return ok && len(ret.Results) == 1 && ident(ret.Results[0]) == name
}

func ident(expr ast.Expr) string {
	if id, ok := ast.Unparen(expr).(*ast.Ident); ok {
		return id.Name
	}
	return ""
}
