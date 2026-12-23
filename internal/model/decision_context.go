// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package model

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// decisionShortTextChars is the longest first paragraph shown as a short text.
const decisionShortTextChars = 600

var (
	// decisionBlockStart matches a line that Markdown reads as something other
	// than prose: heading, quote, table, HTML, fence, list or link definition.
	decisionBlockStart = regexp.MustCompile("^ *(?:[#>|<]|```|~~~|[-+*] |[0-9]+[.)] |\\[[^\\]]+\\]:)")
	// decisionRuleLine matches a heading underline, a rule or a table separator.
	decisionRuleLine = regexp.MustCompile(`^[-=*_|: ]+$`)
	// decisionIndented matches an indented code line.
	decisionIndented = regexp.MustCompile(`^(?: {4}| *\t)`)
	decisionNewlines = strings.NewReplacer("\r\n", "\n", "\r", "\n")
)

// SplitDecisionContext splits the context of a request into the short text,
// which is always shown, and the full background (MTIX-219.71). The short text
// is the first paragraph if it is plain prose of at most 600 characters. If it
// is not, short is empty and full holds the whole context. The split only
// decides how a card is shown: it is never stored and the fold never reads it.
// The web page follows the same rule; context-split.json holds the cases.
func SplitDecisionContext(text string) (short, full string) {
	lines := dropBlankLines(strings.Split(decisionNewlines.Replace(text), "\n"))
	end := 0
	for end < len(lines) && !blankLine(lines[end]) {
		end++
	}
	short = strings.Trim(strings.Join(lines[:end], "\n"), " \t\n")
	if utf8.RuneCountInString(short) > decisionShortTextChars || !plainProse(lines[:end]) {
		short, end = "", 0
	}
	full = strings.TrimRight(strings.Join(dropBlankLines(lines[end:]), "\n"), " \t\n")
	return short, full
}

// blankLine: a no-break space is text, not blank.
func blankLine(line string) bool { return strings.Trim(line, " \t") == "" }

func dropBlankLines(lines []string) []string {
	for len(lines) > 0 && blankLine(lines[0]) {
		lines = lines[1:]
	}
	return lines
}

func plainProse(lines []string) bool {
	for _, l := range lines {
		if decisionBlockStart.MatchString(l) || decisionRuleLine.MatchString(l) || decisionIndented.MatchString(l) {
			return false
		}
	}
	return true
}
