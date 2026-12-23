// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDecisionStates_ListsEveryConstant reads the DecisionState constants from
// the package source, so a new state cannot be left out of DecisionStates.
func TestDecisionStates_ListsEveryConstant(t *testing.T) {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	var declared []DecisionState
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		require.NoError(t, err)
		ast.Inspect(file, func(n ast.Node) bool {
			spec, ok := n.(*ast.ValueSpec)
			if !ok {
				return true
			}
			if typ, ok := spec.Type.(*ast.Ident); !ok || typ.Name != "DecisionState" {
				return true
			}
			for _, value := range spec.Values {
				lit, ok := value.(*ast.BasicLit)
				require.True(t, ok, "%s: a DecisionState that is not a plain string", name)
				state, err := strconv.Unquote(lit.Value)
				require.NoError(t, err)
				declared = append(declared, DecisionState(state))
			}
			return true
		})
	}
	require.Contains(t, declared, DecisionOpen, "the constants were found")
	assert.ElementsMatch(t, declared, DecisionStates())
}
