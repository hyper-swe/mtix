package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// provisionalKeepRule is the one sentence every import and relay clone doc
// states (MTIX-289.1.6): the keep-provisional rule, the uid-conflict refusal,
// and the recovery step. The wording is identical everywhere so it cannot
// drift between the help, the godoc, the skill, its mirrors and the manual.
const provisionalKeepRule = "A relay-attached store or a relay clone keeps provisional ids; " +
	"an incoming id that a different local task already holds is refused as a uid conflict with nothing imported, " +
	"so do not retry, keep the store and escalate, because the id is uid-tailed " +
	"and a holder usually means a corrupt or crafted file or an earlier import with --force-rename."

// funcGodoc returns the godoc block directly above the named top-level
// function in a Go source file, parsed with go/parser so a sentence that sits
// in any other comment of the file does not count.
func funcGodoc(t *testing.T, name string, parts ...string) string {
	t.Helper()
	path := filepath.Join(append([]string{"..", ".."}, parts...)...)
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ParseComments)
	require.NoError(t, err)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Recv == nil && fn.Name.Name == name {
			require.NotNil(t, fn.Doc, "%s has no godoc", name)
			return fn.Doc.Text()
		}
	}
	require.Failf(t, "function not found", "%s", name)
	return ""
}

// normalizeProse collapses runs of whitespace so a sentence wrapped across
// lines still matches.
func normalizeProse(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func readDocFile(t *testing.T, parts ...string) string {
	t.Helper()
	path := filepath.Join(append([]string{"..", ".."}, parts...)...)
	data, err := os.ReadFile(path) //nolint:gosec // G304: fixed repo-relative doc paths in a test
	require.NoError(t, err)
	return string(data)
}

// TestImportProvisionalKeepRule_StatedInEveryDoc pins the keep-provisional
// rule and its uid-conflict recovery step in every place an agent or operator
// reads about import and relay clone (MTIX-289.1.6, Commandment 15).
func TestImportProvisionalKeepRule_StatedInEveryDoc(t *testing.T) {
	tests := []struct {
		name string
		text func(t *testing.T) string
	}{
		{"confirm flag help", func(t *testing.T) string {
			flag := newImportCmd().Flags().Lookup("confirm")
			require.NotNil(t, flag)
			return flag.Usage
		}},
		{"newImportCmd godoc", func(t *testing.T) string {
			return funcGodoc(t, "newImportCmd", "cmd", "mtix", "admin.go")
		}},
		{"runImport godoc", func(t *testing.T) string {
			return funcGodoc(t, "runImport", "cmd", "mtix", "admin.go")
		}},
		{"sync skill template", func(t *testing.T) string {
			return readDocFile(t, "internal", "docs", "templates", "skills", "sync.md.tmpl")
		}},
		{"claude plugin mirror", func(t *testing.T) string {
			return readDocFile(t, ".claude-plugin", "skills", "mtix-sync.md")
		}},
		{"codex plugin mirror", func(t *testing.T) string {
			return readDocFile(t, ".codex-plugin", "skills", "sync", "SKILL.md")
		}},
		{"usermanual", func(t *testing.T) string { return readDocFile(t, "USERMANUAL.md") }},
		{"cli reference", func(t *testing.T) string { return readDocFile(t, "docs", "CLI_REFERENCE.md") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Contains(t, normalizeProse(tt.text(t)), provisionalKeepRule)
		})
	}
}

// TestImportProvisionalKeepRule_UsermanualStatesItInRelayAndImportSections
// requires the rule in both the relay chapter and the import chapter.
func TestImportProvisionalKeepRule_UsermanualStatesItInRelayAndImportSections(t *testing.T) {
	manual := normalizeProse(readDocFile(t, "USERMANUAL.md"))
	require.GreaterOrEqual(t, strings.Count(manual, provisionalKeepRule), 2,
		"the relay clone section and the import section each state the rule")
}

// TestImportCmd_ConfirmHelp_ReferenceMatchesCommandTree keeps the shipped
// CLI reference row for import in step with the command's own help.
func TestImportCmd_ConfirmHelp_ReferenceMatchesCommandTree(t *testing.T) {
	cmd := newImportCmd()
	actual := readDocFile(t, "docs", "CLI_REFERENCE.md")
	generated := generatedHelpReference(t)
	require.Equal(t, cliReferenceSection(t, generated, cmd.Name(), cmd.Use), cliReferenceSection(t, actual, cmd.Name(), cmd.Use))
}
