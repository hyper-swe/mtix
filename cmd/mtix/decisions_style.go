// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"runtime"
	"strconv"
	"strings"
	"unicode"
)

// Text layout of the human decision card (MTIX-219.38): color only on a
// terminal that allows it, and text wrapped to the terminal width. Stored
// text is made safe by the caller (format.SafeLine / SafeBlock) before it
// reaches this code, so the only escape codes in the output are the ones
// written here.

const (
	defaultTextWidth = 80  // output that is not a terminal, or an unknown size
	maxTextWidth     = 120 // a wider terminal still gets lines a person can follow
	minTextWidth     = 40

	ansiReset  = "\x1b[0m"
	ansiBold   = "\x1b[1m"
	ansiDim    = "\x1b[2m"
	ansiGreen  = "\x1b[1;32m"
	ansiYellow = "\x1b[1;33m"
	ansiRed    = "\x1b[1;31m"
	ansiHeader = "\x1b[1;36m"
)

// textStyle is how one rendering looks: whether to color and how wide to wrap.
type textStyle struct {
	color bool
	width int
}

// plainStyle is the rendering for output that is not a terminal.
var plainStyle = textStyle{width: defaultTextWidth}

// style derives the rendering from the process view: plain at 80 columns
// without a terminal; on a terminal its width, within 40 to 120 columns, and
// color where colorAllowed says so.
func (e decisionEnv) style() textStyle {
	if !e.isTTY() {
		return plainStyle
	}
	st := textStyle{color: colorAllowed(runtime.GOOS, e.environ()), width: defaultTextWidth}
	if n := e.columns(); n > 0 {
		st.width = min(max(n, minTextWidth), maxTextWidth)
	}
	return st
}

// colorAllowed reports whether a terminal on the operating system goos gets
// color. Not when NO_COLOR is set (any value, per no-color.org) or TERM is
// dumb. Never on Windows: a console there shows escape codes as text unless
// the program turns their processing on, which mtix does not do.
func colorAllowed(goos string, environ []string) bool {
	if goos == "windows" {
		return false
	}
	for _, kv := range environ {
		name, val, _ := strings.Cut(kv, "=")
		if name == "NO_COLOR" || (name == "TERM" && val == "dumb") {
			return false
		}
	}
	return true
}

// columns reads the terminal width: the injected reading, else the terminal
// itself, else the COLUMNS variable. 0 means unknown.
func (e decisionEnv) columns() int {
	if e.width != nil {
		return e.width()
	}
	if n := terminalColumns(); n > 0 {
		return n
	}
	for _, kv := range e.environ() {
		if v, ok := strings.CutPrefix(kv, "COLUMNS="); ok {
			if n, err := strconv.Atoi(v); err == nil {
				return n
			}
		}
	}
	return 0
}

func (s textStyle) paint(code, text string) string {
	if !s.color || text == "" {
		return text
	}
	return code + text + ansiReset
}

func (s textStyle) header(text string) string { return s.paint(ansiHeader, text) }
func (s textStyle) bold(text string) string   { return s.paint(ansiBold, text) }
func (s textStyle) dim(text string) string    { return s.paint(ansiDim, text) }
func (s textStyle) good(text string) string   { return s.paint(ansiGreen, text) }
func (s textStyle) warn(text string) string   { return s.paint(ansiYellow, text) }
func (s textStyle) bad(text string) string    { return s.paint(ansiRed, text) }

// wrap breaks text into lines that fit the style width. The first line starts
// with first, every other line with rest; first may carry color codes but must
// show as wide as rest. The line breaks of text and the leading spaces of each
// of its lines are kept.
func (s textStyle) wrap(first, rest, text string) []string {
	var out []string
	prefix := first
	for _, line := range strings.Split(text, "\n") {
		for _, part := range wrapLine(line, s.width-textColumns(rest)) {
			out = append(out, strings.TrimRight(prefix+part, " "))
			prefix = rest
		}
	}
	return out
}

// wrapLine returns line as it is when it fits room columns. Otherwise it fills
// lines with words, limiting indentation to leave ten columns. Links, narrow
// words and nonbreaking groups stay whole; wide scripts can break at wide
// characters. SafeBlock trims blank lines at the edges before wrapping;
// an internal whitespace-only line still contributes one line.
func wrapLine(line string, room int) []string {
	room = max(room, 10)
	if textColumns(line) <= room {
		return []string{line}
	}
	body := strings.TrimLeftFunc(line, unicode.IsSpace)
	if body == "" {
		return []string{""}
	}
	lead := line[:len(line)-len(body)]
	for i, r := range lead {
		width := runeColumns(r)
		if room-width < 10 {
			lead = lead[:i]
			break
		}
		room -= width
	}
	var out []string
	cur := ""
	for word := range strings.FieldsFuncSeq(body, breakSpace) {
		// Keep the exact separator unless this is the wrap point.
		start := strings.Index(body, word)
		span := body[:start+len(word)]
		body = body[len(span):]
		if cur != "" && textColumns(cur)+textColumns(span) <= room {
			cur += span
			continue
		}
		if cur != "" {
			out = append(out, lead+cur)
		}
		for n := wideBreak(word, room); n > 0; n = wideBreak(word, room) {
			out, word = append(out, lead+word[:n]), word[n:]
		}
		cur = word
	}
	if cur != "" {
		out = append(out, lead+cur)
	}
	return out
}

func breakSpace(r rune) bool {
	return r != '\u00a0' && r != '\u202f' && unicode.IsSpace(r)
}

// wideBreak returns the last byte index within room columns at which word may
// be broken: before or after a two-column character, and never in a link. It
// returns 0 when word fits or must stay whole.
func wideBreak(word string, room int) int {
	if textColumns(word) <= room || strings.Contains(word, "://") || strings.ContainsAny(word, "\u00a0\u202f") {
		return 0
	}
	at, used, afterWide := 0, 0, false
	for i, r := range word {
		n := runeColumns(r)
		if n > 0 && (afterWide || n == 2) {
			at = i
		}
		if used += n; used > room {
			break
		}
		if n > 0 {
			afterWide = n == 2
		}
	}
	return at
}

func textColumns(s string) int {
	n := 0
	for _, r := range s {
		n += runeColumns(r)
	}
	return n
}

// runeColumns is the number of terminal columns r takes: 2 for East Asian wide
// characters and emoji, 0 for combining marks, else 1. It is an estimate that
// keeps wrapped lines inside the width, not a full Unicode width table.
func runeColumns(r rune) int {
	switch {
	case unicode.In(r, unicode.Mn, unicode.Me):
		return 0
	case r >= 0xff61 && r <= 0xffdc: // halfwidth forms
		return 1
	case r >= 0x3000 && r <= 0x303e, r >= 0xff01 && r <= 0xff60, r >= 0xffe0 && r <= 0xffe6, r >= 0x1f300 && r <= 0x1faff,
		unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul):
		return 2
	}
	return 1
}
