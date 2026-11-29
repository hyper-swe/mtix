// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package main

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// grantLike matches any line that grants or revokes, at any indentation and
// in any case, so a statement that does not parse as an expected
// mtix_writer grant cannot hide in a documented sql block.
var grantLike = regexp.MustCompile(`(?i)^\s*(grant|revoke)\b`)

// sqlBlocksOf returns the GRANT lines of every ```sql block of doc that
// grant to mtix_writer, in order, with the connect grant left out (the
// skill's role-creation block holds it; the security model holds none). The
// test fails on any other GRANT or REVOKE line in a block, except the
// skill's role-creation grants (schema CREATE and CONNECT).
func sqlBlocksOf(t *testing.T, doc string) []string {
	t.Helper()
	var out []string
	for _, block := range regexp.MustCompile("(?s)```sql\n(.*?)```").FindAllStringSubmatch(doc, -1) {
		for _, line := range strings.Split(block[1], "\n") {
			line = strings.TrimLeft(line, " ") // SQL fences can be nested under list items.
			if !grantLike.MatchString(line) {
				continue
			}
			switch {
			case strings.HasPrefix(line, "GRANT ") && strings.Contains(line, " TO mtix_writer;") &&
				!strings.HasPrefix(line, "GRANT CONNECT"):
				require.NotNilf(t, writerGrantStatement.FindStringSubmatch(line),
					"unrecognised grant to mtix_writer: %q", line)
				out = append(out, line)
			case strings.HasPrefix(line, "GRANT CONNECT ON DATABASE mtix_hub TO mtix_writer;"),
				strings.HasPrefix(line, "GRANT USAGE, CREATE ON SCHEMA public TO mtix_owner;"),
				strings.HasPrefix(line, "REVOKE CREATE ON SCHEMA public FROM PUBLIC;"):
				// the skill's role-creation statements
			default:
				require.Failf(t, "unexpected grant or revoke in a documented sql block", "%q", line)
			}
		}
	}
	return out
}

// TestLeastPrivilegeGrantDocs_SecurityModelMatchesSkillAndProvenSet: the
// least-privilege list and SQL of docs/SECURITY-MODEL.md name the grant set
// that expectedSyncGrants holds, the set TestLeastPrivilegeWriterRole_
// PushPullClone proves on a live hub, and carry the sync skill's GRANT
// statements verbatim, so the two documents cannot drift (MTIX-95.8.4).
// It needs no database.
func TestLeastPrivilegeGrantDocs_SecurityModelMatchesSkillAndProvenSet(t *testing.T) {
	security := readRepoFile(t, securityModelPath)
	skill := readRepoFile(t, syncSkillPath)

	require.ElementsMatch(t, expectedSyncGrants(), documentedGrantsIn(t, security),
		"the security model's list names exactly the proven set")
	require.ElementsMatch(t, expectedSyncGrants(), skillWriterGrants(t, security),
		"the security model's SQL grants exactly the proven set")
	require.Equal(t, sqlBlocksOf(t, skill), sqlBlocksOf(t, security),
		"the security model carries the skill's GRANT statements verbatim")
}

func TestSecurityModel_AdopterChecklistIsOneList(t *testing.T) {
	doc := strings.ReplaceAll(readRepoFile(t, securityModelPath), "\r\n", "\n")
	_, section, found := strings.Cut(doc, "\n## Security checklist for adopters\n")
	require.True(t, found, "adopter checklist heading is missing")
	section, _, found = strings.Cut(section, "\n## Reporting security issues\n")
	require.True(t, found, "heading after the adopter checklist is missing")

	const item = "\n- [ ] "
	first, last := strings.Index(section, item), strings.LastIndex(section, item)
	require.GreaterOrEqual(t, first, 0, "adopter checklist has no items")
	require.Greater(t, last, first, "adopter checklist has only one item")
	for _, line := range strings.Split(section[first+1:last], "\n") {
		// For a "- " list marker, two spaces keep a continuation block inside the item.
		require.Truef(t, strings.TrimSpace(line) == "" || strings.HasPrefix(line, "- [ ] ") || strings.HasPrefix(line, "  "),
			"adopter checklist is interrupted by an unindented line: %q", line)
	}
}

func TestLeastPrivilegeGrantDocs_SyncDesignT4(t *testing.T) {
	design := readRepoFile(t, "docs/SYNC-DESIGN.md")
	t4 := regexp.MustCompile(`(?m)^\| T4 \|.*$`).FindString(design)
	require.NotEmpty(t, t4, "SYNC-DESIGN.md must have a T4 threat-model row")
	require.Contains(t, t4, "SELECT and INSERT on `sync_events` and INSERT on `sync_conflicts`, with no UPDATE or DELETE on either table")
}
