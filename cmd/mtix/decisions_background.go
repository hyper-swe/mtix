// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/service"
)

const (
	// decisionContextBytes is the limit of a request's context (ADR-008
	// section 3.2).
	decisionContextBytes = 32768
	utf8BOM              = "\ufeff"
)

// background joins --context and --context-file: the text, a blank line, the
// file. Each alone is taken as it is. It is refused, never cut, when it is too
// large (MTIX-219.71).
func (o decisionRaiseOpts) background() (string, error) {
	text := o.contextText
	if o.contextFile != "" {
		file, err := readBackgroundFile(o.contextFile)
		if err != nil {
			return "", err
		}
		text = strings.TrimRight(text, " \t\r\n")
		if text != "" && file != "" {
			text += "\n\n"
		}
		text += file
	}
	if len(text) > decisionContextBytes {
		return "", invalidFlag("background is larger than %d bytes, the limit for --context and --context-file together. "+
			"Put the rest in a file others can open and add --link doc=<url>.", decisionContextBytes)
	}
	return text, nil
}

// readBackgroundFile reads at most one byte more than can be stored, which is
// enough to see that the file is too large.
func readBackgroundFile(path string) (string, error) {
	name := format.SafeLine(path)
	unreadable := func(err error) error { return invalidFlag("read --context-file: %s", format.SafeLine(err.Error())) }
	// Checked before the open: opening a pipe would wait for its writer.
	info, err := os.Stat(path)
	if err != nil {
		return "", unreadable(err)
	}
	if !info.Mode().IsRegular() {
		return "", invalidFlag("--context-file %s is not a regular file", name)
	}
	f, err := os.Open(path) //nolint:gosec // G304: the asker names their own file
	if err != nil {
		return "", unreadable(err)
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, int64(len(utf8BOM)+decisionContextBytes+1)))
	if err != nil {
		return "", unreadable(err)
	}
	text := strings.TrimPrefix(string(b), utf8BOM)
	// A file that is too large may be cut inside a character here; the size is
	// then the fault to report, and the caller does.
	if len(text) <= decisionContextBytes && !utf8.ValidString(text) {
		return "", invalidFlag("--context-file %s is not UTF-8 text", name)
	}
	return text, nil
}

// backgroundWarning adds the commands that replace the card. Raising comes
// first, so the person has a card also if the second raise is refused. as is the
// identity given with --as, if any: only the asker can replace or withdraw.
func backgroundWarning(g service.DecisionBackgroundGap, id, as string) string {
	again, asFlag := " To replace it: raise again with ", ""
	if as != "" {
		asFlag = " --as " + shellID(as)
		again += "--as " + shellID(as) + " and "
	}
	if g.Keyed {
		return g.Notice(id) + again + "the same --key, a new request key and --context-file <file>."
	}
	short := service.DecisionShortID(id)
	return g.Notice(id) + again + "--context-file <file>. When that has worked: mtix decisions withdraw " + short +
		" --reason-code replaced" + asFlag + " (first look with mtix decisions show " + short + " whether it was answered meanwhile)."
}
