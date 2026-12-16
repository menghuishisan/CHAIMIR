// Checks Go dependency direction and the single periodic-task activation point.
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

func checkLayer(file, dep string) error {
	const infra = "chaimir/internal/platform/"
	pkg := strings.HasPrefix(file, "backend/pkg/")
	contract := strings.HasPrefix(file, "backend/internal/contracts/")
	platform := strings.HasPrefix(file, "backend/internal/platform/")
	module := strings.HasPrefix(file, "backend/internal/modules/")
	location := strings.TrimPrefix(file, "backend/internal/platform/")
	name := strings.TrimSuffix(filepath.Base(file), ".go")
	kind, _, _ := strings.Cut(name, "_")
	repo := kind == "repo" || name == "row_convert"
	generated := strings.Contains(file, "/internal/sqlcgen/")
	if module && strings.HasPrefix(dep, "chaimir/internal/modules/") {
		owner, _, _ := strings.Cut(strings.TrimPrefix(file, "backend/internal/modules/"), "/")
		if dep != "chaimir/internal/modules/"+owner+"/internal/sqlcgen" {
			return fmt.Errorf("cross-module dependency %s must use contracts", dep)
		}
	}
	driver := dep == "database/sql" || strings.HasPrefix(dep, "database/sql/") || dep == "github.com/jackc/pgx" || strings.HasPrefix(dep, "github.com/jackc/pgx/")
	if driver || dep == infra+"db" || dep == infra+"pgtypex" || strings.Contains(dep, "/internal/sqlcgen") {
		switch {
		case module && (repo || generated):
		case platform && (strings.HasPrefix(location, "db/") || strings.HasPrefix(location, "pgtypex/")):
		case location == "transfer/store.go" || location == "transfer/row_convert.go" || strings.HasPrefix(location, "transfer/internal/sqlcgen/"):
		case location == "storeerr/errors.go" && dep == "database/sql":
		case platform || module:
			return fmt.Errorf("database dependency %s outside a storage boundary", dep)
		}
	}
	if strings.HasPrefix(location, "httpx/") && dep == infra+"redis" {
		return fmt.Errorf("HTTP middleware must receive the counter from the composition root")
	}
	if module || strings.HasPrefix(location, "transfer/") || strings.HasPrefix(location, "storage/") {
		httpLayer := dep == infra+"response" || dep == infra+"httpx" || dep == "github.com/gin-gonic/gin" || strings.HasPrefix(dep, "github.com/gin-gonic/gin/")
		if httpLayer && kind != "api" {
			return fmt.Errorf("HTTP adapter %s belongs in the API", dep)
		}
		if kind == "api" && (dep == infra+"eventbus" || dep == infra+"redis") {
			return fmt.Errorf("API cannot directly use %s", dep)
		}
		if repo || kind == "store" {
			switch dep {
			case infra + "eventbus", infra + "audit", infra + "storage", infra + "ws":
				return fmt.Errorf("repository cannot directly use %s", dep)
			}
		}
	}
	if !pkg && !contract && !platform {
		return nil
	}
	if !strings.HasPrefix(dep, "chaimir/") {
		if !platform {
			for _, driver := range []string{"database/sql", "net/http", "github.com/gin-gonic/gin", "github.com/jackc/pgx", "github.com/redis/go-redis", "github.com/minio/minio-go", "github.com/nats-io/nats.go", "k8s.io"} {
				if dep == driver || strings.HasPrefix(dep, driver+"/") {
					return fmt.Errorf("infrastructure dependency %s belongs in platform", dep)
				}
			}
		}
		return nil
	}
	if strings.HasPrefix(dep, "chaimir/pkg/") {
		return nil
	}
	if !pkg && (dep == "chaimir/internal/contracts" || strings.HasPrefix(dep, "chaimir/internal/contracts/")) {
		return nil
	}
	if platform && strings.HasPrefix(dep, "chaimir/internal/platform/") {
		return nil
	}
	return fmt.Errorf("shared layer cannot import %s", dep)
}

func main() {
	files := token.NewFileSet()
	starts := 0
	err := filepath.WalkDir("backend", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		source := filepath.ToSlash(path)
		kind, _, _ := strings.Cut(strings.TrimSuffix(entry.Name(), ".go"), "_")
		if kind == "api" && strings.HasPrefix(source, "backend/internal/") {
			for n := range ast.Preorder(file) {
				if field, ok := n.(*ast.SelectorExpr); ok {
					switch field.Sel.Name {
					case "redis", "repo", "store", "eventBus":
						return fmt.Errorf("%s: API cannot directly access %s", files.Position(field.Pos()), field.Sel.Name)
					}
				}
			}
		}
		for _, imp := range file.Imports {
			importPath, _ := strconv.Unquote(imp.Path.Value)
			if err := checkLayer(source, importPath); err != nil {
				return fmt.Errorf("%s: %w", files.Position(imp.Pos()), err)
			}
			if importPath == "chaimir/internal/platform/ws" && kind != "api" && strings.HasPrefix(source, "backend/internal/modules/") {
				alias := "ws"
				if imp.Name != nil {
					alias = imp.Name.Name
				}
				if alias == "." {
					return fmt.Errorf("%s: use a qualified ws import", files.Position(imp.Pos()))
				}
				for n := range ast.Preorder(file) {
					if sel, ok := n.(*ast.SelectorExpr); ok && ident(sel.X) == alias && (sel.Sel.Name == "Hub" || sel.Sel.Name == "NewHub" || sel.Sel.Name == "Conn") {
						return fmt.Errorf("%s: inject only the required WebSocket capability outside the API", files.Position(sel.Pos()))
					}
				}
			}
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
			if source == compositionRoot {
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
	fmt.Println("Shared layer imports and periodic task activation passed.")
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
