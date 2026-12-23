// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The decision fold reads no config, stamp, clock, ack or local node state
// (ADR-008 §3.4). The behavioural half is the replica convergence test; this
// source-level half rejects any import, clock/environment call or package-level
// variable read that could smuggle such state in.
var decisionFoldSources = []string{"decision_fold.go", "decision_answers.go", "decision_supersede.go", "decision_ticket_deleted.go"}

var decisionFoldAllowedImports = map[string]bool{
	"errors": true, "maps": true, "slices": true,
	"github.com/hyper-swe/mtix/internal/model": true,
}

func TestDecisionFoldSources_ReadNoAmbientState(t *testing.T) {
	fset := token.NewFileSet()
	pkgVars := packageLevelVars(t, fset)
	for _, name := range decisionFoldSources {
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		require.NoError(t, err, name)
		for _, imp := range file.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			require.Truef(t, decisionFoldAllowedImports[path], "%s imports %q outside the fold allow-list", name, path)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.SelectorExpr:
				if pkg, ok := x.X.(*ast.Ident); ok && (pkg.Name == "time" || pkg.Name == "os") {
					t.Errorf("%s: %s.%s is an ambient clock or environment read", name, pkg.Name, x.Sel.Name)
				}
			case *ast.Ident:
				if pkgVars[x.Name] {
					t.Errorf("%s: %s refers to a package-level variable", name, x.Name)
				}
			}
			return true
		})
	}
}

// packageLevelVars returns every top-level var name declared in non-test files
// of this package, so a fold file reading one is caught.
func packageLevelVars(t *testing.T, fset *token.FileSet) map[string]bool {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	vars := make(map[string]bool)
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		require.NoError(t, err, name)
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.VAR {
				continue
			}
			for _, spec := range gen.Specs {
				for _, id := range spec.(*ast.ValueSpec).Names {
					if id.Name != "_" {
						vars[id.Name] = true
					}
				}
			}
		}
	}
	return vars
}

// Resolve local calls (including method selectors and callbacks) without
// loading compiled dependencies. External selectors are checked at their
// import boundary; their declarations are intentionally not type checked.
func TestDecisionFold_TransitiveHelpers_RejectAmbientReads(t *testing.T) {
	fs := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	var syntax []*ast.File
	roots := map[*ast.FuncDecl]bool{}
	owner := map[*ast.FuncDecl]*ast.File{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		match, err := build.Default.MatchFile(".", path)
		require.NoError(t, err)
		if !match {
			continue
		}
		file, err := parser.ParseFile(fs, path, nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		syntax = append(syntax, file)
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok {
				owner[fn] = file
				if slices.Contains(decisionFoldSources, path) {
					roots[fn] = true
				}
			}
		}
	}
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}, Defs: map[*ast.Ident]types.Object{}}
	cfg := types.Config{Error: func(error) {}}
	pkg, _ := cfg.Check("service", fs, syntax, info)
	require.NotNil(t, pkg)
	decls := map[types.Object]*ast.FuncDecl{}
	for fn := range owner {
		if obj := info.Defs[fn.Name]; obj != nil {
			decls[obj] = fn
		}
	}
	walkFoldHelpers(t, fs, pkg, info, owner, decls, roots)
}

func walkFoldHelpers(t *testing.T, fs *token.FileSet, pkg *types.Package, info *types.Info, owner map[*ast.FuncDecl]*ast.File, decls map[types.Object]*ast.FuncDecl, roots map[*ast.FuncDecl]bool) {
	seen := map[*ast.FuncDecl]bool{}
	var walk func(*ast.FuncDecl)
	walk = func(fn *ast.FuncDecl) {
		if fn == nil || seen[fn] {
			return
		}
		seen[fn] = true
		imports := map[string]string{}
		for _, imp := range owner[fn].Imports {
			path := strings.Trim(imp.Path.Value, "\"")
			name := filepath.Base(path)
			if imp.Name != nil {
				name = imp.Name.Name
			}
			if name == "." {
				t.Errorf("dot import in %s", fn.Name.Name)
			}
			imports[name] = path
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.Ident:
				obj := info.Uses[x]
				if v, ok := obj.(*types.Var); ok && v.Parent() == pkg.Scope() {
					t.Errorf("%s reads %s", fs.Position(x.Pos()), v.Name())
				}
				walk(decls[obj])
			case *ast.SelectorExpr:
				if id, ok := x.X.(*ast.Ident); ok && imports[id.Name] != "" {
					checkFoldSelector(t, imports[id.Name], x.Sel.Name)
				}
			}
			return true
		})
	}
	for fn := range roots {
		walk(fn)
	}
	for _, name := range []string{"ValidateDecisionAnswer", "NormalizeDecisionText"} {
		require.True(t, seen[decls[pkg.Scope().Lookup(name)]], name)
	}
}

func checkFoldSelector(t *testing.T, path, name string) {
	switch path {
	case "github.com/hyper-swe/mtix/internal/model":
		if !slices.Contains([]string{"ValidateDecisionAnswer", "IsBackfillUID", "ErrInvalidInput", "ErrDecisionUnsupported", "DecisionPayload", "DecisionTicket", "DecodedDecision", "SyncEvent"}, name) {
			t.Errorf("unreviewed model selector %s", name)
		}
	case "maps", "slices", "errors", "strings", "golang.org/x/text/unicode/norm":
	case "fmt":
		require.Equal(t, "Errorf", name)
	default:
		t.Errorf("ambient selector %s.%s", path, name)
	}
}
