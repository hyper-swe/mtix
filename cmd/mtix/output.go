// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/hyper-swe/mtix/internal/format"
)

// isTerminal returns true if the given file descriptor is a terminal.
// Uses os.File.Stat() mode to detect TTY without external dependencies per FR-6.2.
// Falls back to checking the TERM environment variable.
func isTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	stat, err := f.Stat()
	if err != nil {
		return false
	}
	// Character devices (like terminals) have the ModeCharDevice bit set.
	return stat.Mode()&os.ModeCharDevice != 0
}

// ANSI color codes for terminal output.
const (
	colorReset  = "\033[0m"
	colorGreen  = "\033[32m"
	colorYellow = "\033[33m"
	colorRed    = "\033[31m"
	colorCyan   = "\033[36m"
	colorGray   = "\033[90m"
)

// OutputWriter abstracts CLI output between JSON and human-readable formats per FR-6.2.
// Commands use this interface instead of fmt.Printf/json.Marshal directly.
type OutputWriter interface {
	// WriteJSON outputs a value as formatted JSON (for --json mode).
	WriteJSON(v any) error

	// WriteHuman outputs human-readable text (ignored in --json mode).
	WriteHuman(format string, args ...any)

	// WriteTable outputs tabular data with aligned columns.
	WriteTable(headers []string, rows [][]string)
}

// humanWriter outputs human-readable formatted text.
type humanWriter struct {
	w     io.Writer
	color bool // true if terminal supports color
}

// jsonWriter outputs machine-readable JSON.
type jsonWriter struct {
	w           io.Writer
	staleReason string
}

// NewOutputWriter creates the appropriate writer based on --json flag.
// Color output is enabled only when stdout is a TTY per FR-6.2.
func NewOutputWriter(jsonMode bool) OutputWriter {
	if jsonMode {
		return newJSONOutputWriter(os.Stdout)
	}
	return &humanWriter{
		w:     os.Stdout,
		color: isTerminal(os.Stdout),
	}
}

// newJSONOutputWriter retains the supplied stream and snapshots read freshness.
func newJSONOutputWriter(w io.Writer) *jsonWriter {
	reason := ""
	if app.outputScope == freshnessRead {
		reason = app.staleReason
	}
	return &jsonWriter{w: w, staleReason: reason}
}

// --- Human writer ---

func (h *humanWriter) WriteJSON(_ any) error {
	// In human mode, JSON output is suppressed — callers should use WriteHuman.
	return nil
}

func (h *humanWriter) WriteHuman(format string, args ...any) {
	fmt.Fprintf(h.w, format, args...)
}

func (h *humanWriter) WriteTable(headers []string, rows [][]string) {
	if len(rows) == 0 {
		return
	}

	widths := calcColumnWidths(headers, rows)
	h.writeTableRow(headers, widths)
	h.writeTableSeparator(widths)
	for _, row := range rows {
		h.writeTableRow(row, widths)
	}
}

// calcColumnWidths computes the maximum width for each column.
// Widths count runes, not terminal cells: wide CJK or emoji text and
// combining marks can still misalign a column. Title is the last column in
// every current table, so the effect is cosmetic; measure display width if a
// non-final column ever carries stored text (MTIX-187.7.4).
func calcColumnWidths(headers []string, rows [][]string) []int {
	widths := make([]int, len(headers))
	for i, hdr := range headers {
		widths[i] = utf8.RuneCountInString(hdr)
	}
	for _, row := range rows {
		for i, cell := range row {
			if n := utf8.RuneCountInString(cell); i < len(widths) && n > widths[i] {
				widths[i] = n
			}
		}
	}
	return widths
}

// writeTableRow prints a single row with proper column alignment.
func (h *humanWriter) writeTableRow(cells []string, widths []int) {
	for i, cell := range cells {
		if i >= len(widths) {
			break
		}
		if i > 0 {
			fmt.Fprint(h.w, "  ")
		}
		fmt.Fprintf(h.w, "%-*s", widths[i], cell)
	}
	fmt.Fprintln(h.w)
}

// writeTableSeparator prints the separator line under headers.
func (h *humanWriter) writeTableSeparator(widths []int) {
	for i, w := range widths {
		if i > 0 {
			fmt.Fprint(h.w, "  ")
		}
		fmt.Fprint(h.w, strings.Repeat("─", w))
	}
	fmt.Fprintln(h.w)
}

// --- JSON writer ---

func (j *jsonWriter) WriteJSON(v any) error {
	if j.staleReason != "" {
		value, err := staleJSONValue(v, j.staleReason)
		if err != nil {
			return err
		}
		v = value
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal JSON output: %w", err)
	}
	if _, err := fmt.Fprintln(j.w, string(data)); err != nil {
		return fmt.Errorf("write JSON output: %w", err)
	}
	return nil
}

func (j *jsonWriter) WriteHuman(_ string, _ ...any) {
	// In JSON mode, human-readable output is suppressed.
}

func (j *jsonWriter) WriteTable(_ []string, _ [][]string) {
	// In JSON mode, table output is suppressed — callers should use WriteJSON.
}

// StatusIcon returns a Unicode icon for a node status per FR-6.2.
func StatusIcon(status string) string {
	switch status {
	case "done":
		return "✓"
	case "in_progress":
		return "●"
	case "open":
		return "○"
	case "blocked":
		return "⛔"
	case "deferred":
		return "⏸"
	case "cancelled":
		return "✕"
	case "invalidated":
		return "⚠"
	default:
		return "?"
	}
}

// progressFloorEpsilon absorbs binary representation error in p*100, so an
// exact decimal such as 0.29 (28.999999999999996 as a float) still floors to 29.
const progressFloorEpsilon = 1e-9

// ProgressPercentValue floors a 0..1 progress to a whole percent in 0..100.
// Partial work never rounds up: 100 only when progress >= 1, otherwise the
// floor capped at 99, so 200/201 reads 99 and 2/3 reads 66 (MTIX-296, FR-5.7,
// MTIX-294). NaN, negative and zero read 0; a value above 1 reads 100.
func ProgressPercentValue(progress float64) int {
	if math.IsNaN(progress) || progress <= 0 {
		return 0
	}
	if progress >= 1 {
		return 100
	}
	pct := int(math.Floor(progress*100 + progressFloorEpsilon))
	if pct > 99 {
		return 99
	}
	return pct
}

// ProgressPercent renders a 0..1 progress as a whole percent label ("99%").
// It floors via ProgressPercentValue, the single CLI rounding rule, so a
// parent with open work never reads 100% (MTIX-296, MTIX-294, FR-5.7).
func ProgressPercent(progress float64) string {
	return strconv.Itoa(ProgressPercentValue(progress)) + "%"
}

// ProgressBar returns a Unicode progress bar string. The percent text comes
// from ProgressPercent, so it floors like every other CLI surface (MTIX-296).
func ProgressBar(progress float64, width int) string {
	// Clamp before the float-to-int conversion: NaN and +/-Inf convert to an
	// implementation-defined integer that could draw a wrong bar.
	if math.IsNaN(progress) || progress < 0 {
		progress = 0
	} else if progress > 1 {
		progress = 1
	}
	filled := int(progress * float64(width))
	if filled > width {
		filled = width
	}
	if filled < 0 {
		filled = 0
	}
	empty := width - filled

	bar := strings.Repeat("█", filled) + strings.Repeat("░", empty)
	return fmt.Sprintf("[%s] %s", bar, ProgressPercent(progress))
}

// StatusColor returns the ANSI color code for a status.
func StatusColor(status string) string {
	switch status {
	case "done":
		return colorGreen
	case "in_progress":
		return colorCyan
	case "open":
		return ""
	case "blocked":
		return colorRed
	case "deferred":
		return colorYellow
	case "cancelled", "invalidated":
		return colorGray
	default:
		return ""
	}
}

// colorize wraps text in ANSI color codes if color is enabled.
func colorize(text, color string, enabled bool) string {
	if !enabled || color == "" {
		return text
	}
	return color + text + colorReset
}

// Truncate shortens a string to maxLen runes, appending "..." if truncated.
// It counts and cuts on rune boundaries, so a multibyte title is never split
// into invalid UTF-8 (MTIX-187.7.4). A maxLen of 3 or less returns s as is.
func Truncate(s string, maxLen int) string {
	if maxLen <= 3 {
		return s
	}
	if utf8.RuneCountInString(s) <= maxLen {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxLen-3]) + "..."
}

// FormatNodeRow returns a formatted table row for a node. A provisional id
// (one still bearing a uid segment) is marked via format.AnnotateID so the
// reader sees its number is not yet settled and must not be externalized
// (ADR-003 §8).
func FormatNodeRow(id, status string, priority int, title string, progress float64, useColor bool) []string {
	icon := StatusIcon(status)
	statusStr := fmt.Sprintf("%s %s", icon, status)
	if useColor {
		clr := StatusColor(status)
		statusStr = colorize(statusStr, clr, true)
	}
	progressStr := ProgressPercent(progress)
	return []string{format.AnnotateID(id), statusStr, fmt.Sprintf("%d", priority), progressStr, Truncate(format.SafeLine(title), 50)}
}

// TreeLine renders a single line of an ASCII tree. A provisional id (one still
// bearing a uid segment) is marked via format.AnnotateID so the reader sees its
// number is not yet settled and must not be externalized (ADR-003 §8).
func TreeLine(id, status, title string, progress float64, prefix string, isLast bool, depth int, useColor bool) string {
	id = format.AnnotateID(id)
	title = format.SafeLine(title)
	icon := StatusIcon(status)
	statusStr := fmt.Sprintf("%s %s", icon, status)
	if useColor {
		clr := StatusColor(status)
		statusStr = colorize(statusStr, clr, true)
	}

	progressStr := ""
	if progress > 0 {
		progressStr = fmt.Sprintf(" %s", ProgressBar(progress, 8))
	}

	if depth == 0 {
		return fmt.Sprintf("%s [%s]%s %s", id, statusStr, progressStr, title)
	}

	connector := "├── "
	if isLast {
		connector = "└── "
	}
	return fmt.Sprintf("%s%s%s [%s]%s %s", prefix, connector, id, statusStr, progressStr, title)
}

// TreeChildPrefix returns the prefix for a child node in an ASCII tree.
func TreeChildPrefix(parentPrefix string, isLast bool, depth int) string {
	if depth == 0 {
		return ""
	}
	if isLast {
		return parentPrefix + "    "
	}
	return parentPrefix + "│   "
}

// displayNodeID renders a node id for human output: stored or typed id text
// goes through format.SafeLine so no control, escape, bidi, tag or zero-width
// character reaches the terminal, then a provisional id is marked via
// format.AnnotateID (ADR-003 §8). The stored id and --json are untouched
// (MTIX-100.13).
func displayNodeID(id string) string {
	return format.AnnotateID(format.SafeLine(id))
}
