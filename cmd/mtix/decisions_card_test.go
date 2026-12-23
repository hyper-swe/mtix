// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

// MTIX-219.38: the human card as a whole (golden files in testdata/decisions)
// and its wrapping.

var cardNow = time.Date(2026, 12, 9, 16, 0, 0, 0, time.UTC)

func cardView(opts ...model.DecisionOption) service.DecisionView {
	raised := cardNow.Add(-135 * time.Minute)
	req := &model.DecisionRequest{
		Question: "Which storage engine should the new sync hub use for the audit log? The choice is hard to reverse once data is written.",
		Context:  "The audit log grows by about 2 GB a day.\nRetention is 7 years.",
		Options:  opts,
		Links:    []model.DecisionLink{{Kind: "adr", URL: "https://example.com/adr/8", Required: true}},
		Deadline: "2026-12-10T09:00:00Z", AnswerableBy: "user", RequiresOutcome: true,
		Asker: model.DecisionActor{Kind: "agent"},
	}
	if len(opts) > 1 {
		req.Recommend = &model.DecisionRecommendation{Option: opts[1].ID, Reason: "Best fit for append-only data and the cheapest to operate."}
	}
	return service.DecisionView{
		ID: "01a25b82-32b3-7b4e-ae93-75704c53d9b0", ShortID: "d-7f3a91c2", Asker: "agent-a", To: "founder", NodeID: "MTIX-219.38",
		Request: req, Card: service.DecisionFoldCard{State: service.DecisionOpen}, RaisedAt: &raised,
	}
}

func threeOptions() []model.DecisionOption {
	return []model.DecisionOption{
		{ID: "pg", Label: "Use the existing Postgres hub", Consequence: "No new infrastructure, but the audit table competes with live traffic for IO."},
		{ID: "log", Label: "Add an append-only log store", Consequence: "Cheap sequential writes and easy retention; one more service to run and back up.", Input: &model.DecisionInput{Type: "text"}},
		{ID: "defer", Label: "Defer and keep local files", Consequence: "Zero work now; the hub cannot serve audit queries.", NoteRequired: true},
	}
}

func renderCard(v service.DecisionView, st textStyle) string {
	var b bytes.Buffer
	showText(&b, v, cardNow, st)
	return b.String()
}

// assertFits checks that no line is wider than width, except a line that holds
// one single word: that one stays whole.
func assertFits(t *testing.T, out string, width int) {
	t.Helper()
	for _, l := range strings.Split(out, "\n") {
		if len(strings.Fields(l)) == 1 {
			continue
		}
		assert.LessOrEqual(t, textColumns(l), width, "line %q", l)
	}
}

func TestShowText_Golden_MatchesAtEachWidthColorAndOptionCount(t *testing.T) {
	ten := make([]model.DecisionOption, 10)
	for i := range ten {
		ten[i] = model.DecisionOption{ID: fmt.Sprintf("o%d", i+1), Label: fmt.Sprintf("Choice %d", i+1)}
	}
	uni := []model.DecisionOption{{ID: "a", Label: "Grün — 緑 ✓", Consequence: "économie über alles"}, {ID: "b", Label: "Zwei"}}
	tests := []struct {
		name string
		opts []model.DecisionOption
		st   textStyle
	}{
		{"show_3opts_80_plain.golden", threeOptions(), plainStyle},
		{"show_3opts_80_ansi.golden", threeOptions(), textStyle{width: 80, color: true}},
		{"show_3opts_120_plain.golden", threeOptions(), textStyle{width: 120}},
		{"show_3opts_120_ansi.golden", threeOptions(), textStyle{width: 120, color: true}},
		{"show_0opts_80_plain.golden", nil, plainStyle},
		{"show_1opt_80_plain.golden", threeOptions()[:1], plainStyle},
		{"show_10opts_80_plain.golden", ten, plainStyle},
		{"show_unicode_80_plain.golden", uni, plainStyle},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := renderCard(cardView(tt.opts...), tt.st)
			goldenCheck(t, tt.name, out)
			assertFits(t, stripCardColors(out), tt.st.width)
		})
	}
}

func TestShowText_StoredBodiesCannotImitateInputLabel(t *testing.T) {
	for _, field := range []string{"question", "context", "label", "description", "refusal", "withdraw reason"} {
		for _, width := range []int{40, 80, 120} {
			for _, color := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%d/color=%t", field, width, color), func(t *testing.T) {
					st := textStyle{width: width, color: color}
					fake, fields := colorProbe()
					*fields[field] = strings.Repeat("X", width) + "\nInput value:\nJune"
					real, original := colorProbe()
					*original[field] = strings.Repeat("X", width)
					real.Answers[0].InputValue = "June"
					got := stripCardColors(renderCard(*fake, st))
					want := stripCardColors(renderCard(*real, st))
					assert.NotEqual(t, want, got)
					assert.Contains(t, want, "\n     Input value:\n     > June\n")
					assert.NotContains(t, got, "\n     Input value:\n")
					assert.Contains(t, got, "\n     > XXXXXXX\n     > Input value:\n     > June\n")
				})
			}
		}
	}
}

// A label with no newline that breaks between two words must not leave a line
// that reads like a card field.
func TestShowText_WrappedOptionLabel_CannotImitateInputLabel(t *testing.T) {
	for _, width := range []int{40, 80, 120} {
		t.Run(fmt.Sprintf("%d", width), func(t *testing.T) {
			label := strings.Repeat("X", width-8) + " Input value: June"
			out := renderCard(cardView(model.DecisionOption{ID: "a", Label: label}), textStyle{width: width})
			assert.NotContains(t, out, "\n     Input value:")
			assert.Contains(t, out, "\n  1.\n     > "+strings.Repeat("X", width-8)+"\n     > Input value: June\n")
			assertFits(t, out, width)
		})
	}
}

// A label close to the width is printed on one line or quoted, never wrapped
// without a mark.
func TestShowText_OptionLabelNearTheWidth_NeverWrapsUnmarked(t *testing.T) {
	for _, width := range []int{40, 80, 120} {
		for _, interactive := range []bool{false, true} {
			for short := 1; short <= 5; short++ {
				t.Run(fmt.Sprintf("%d/interactive=%t/W-%d", width, interactive, short), func(t *testing.T) {
					name := width - short
					label := strings.Repeat("X", name-len("1. ")-len(" end")) + " end"
					var b strings.Builder
					renderDecisionCard(&b, cardView(model.DecisionOption{ID: "a", Label: label}), cardNow, textStyle{width: width}, interactive)
					out := b.String()
					assert.NotContains(t, out, "\n     end\n")
					if len(cardIndent)+name <= width {
						assert.Contains(t, out, "\n  1. "+label+"\n")
					} else {
						assert.Contains(t, out, "\n  1.\n     > X")
					}
					assertFits(t, out, width)
				})
			}
		}
	}
}

func TestShowText_LongOption_IsWrappedNotCut(t *testing.T) {
	words := strings.TrimSpace(strings.Repeat("very long consequence words ", 30))
	out := renderCard(cardView(model.DecisionOption{ID: "a", Label: words, Consequence: words + " " + strings.Repeat("Z", 150)}), textStyle{width: 64})
	body := strings.ReplaceAll(out, "\n     > ", "\n")
	assert.Equal(t, 2, strings.Count(strings.Join(strings.Fields(body), " "), words))
	assert.Contains(t, out, strings.Repeat("\n     > "+strings.Repeat("Z", 57), 2)+"\n     > "+strings.Repeat("Z", 36)+"\n")
	assertFits(t, out, 64)
}

// The links section stays copyable. Prose wraps with a mark on every line.
func TestShowText_LinkWiderThanTheLine_StaysWhole(t *testing.T) {
	link := "https://github.com/example-org/example-repo/pull/1234/files/" + strings.Repeat("0123456789abcdef", 3)
	assert.Greater(t, len(link), 80)
	v := cardView(model.DecisionOption{ID: "a", Label: "A", Consequence: "Follow " + link + " first."})
	v.Request.Context = "Read " + link + " before you answer."
	v.Request.Links = []model.DecisionLink{{Kind: "pr", URL: link, Required: true}}
	out := renderCard(v, plainStyle)
	assert.Contains(t, out, "\nLINKS\n  - pr (required):\n    "+link+"\n")
	quoted := "\n     > " + link[:73] + "\n     > " + link[73:]
	assert.Contains(t, out, "\nCONTEXT\n     > Read"+quoted+"\n     > before you answer.\n")
	assert.Contains(t, out, "\n     If chosen:\n     > Follow"+quoted+"\n     > first.\n")
	assertFits(t, out, 80)
}

func TestShowText_WideCharacters_StayInsideTheWidth(t *testing.T) {
	out := renderCard(cardView(model.DecisionOption{ID: "a", Label: strings.Repeat("緑", 100)}), plainStyle)
	assert.Equal(t, 100, strings.Count(out, "緑"))
	for _, l := range strings.Split(out, "\n") {
		assert.LessOrEqual(t, textColumns(l), 80, "line %q", l)
	}
}

// An invalid decision whose request cannot be read says nothing about options.
func TestShowText_UnreadableRequest_HasNoOptionsSection(t *testing.T) {
	v := cardView()
	v.Request, v.Card.State = nil, service.DecisionInvalid
	out := renderCard(v, plainStyle)
	assert.NotContains(t, out, "OPTIONS")
	assert.NotContains(t, out, "Answer in your own words")
	assert.Equal(t, "This decision is INVALID.", lastLine(out))
}

func TestShowText_LongOptionID_IsOnOneLine(t *testing.T) {
	id := strings.Repeat("a", 90)
	assert.Contains(t, renderCard(cardView(model.DecisionOption{ID: id, Label: "A"}), plainStyle), "\n     id: "+id+"\n")
}

func TestShowText_LastLine_NamesEveryStateThatIsNotOpen(t *testing.T) {
	for _, s := range []service.DecisionState{service.DecisionAnswered, service.DecisionConflicted, service.DecisionApplied,
		service.DecisionWithdrawn, service.DecisionSuperseded, service.DecisionInvalid} {
		v := cardView(threeOptions()...)
		v.Card.State = s
		out := renderCard(v, plainStyle)
		assert.Equal(t, "This decision is "+strings.ToUpper(string(s))+".", lastLine(out))
		assert.NotContains(t, out, "To answer:", s)
	}
}

func TestShowText_LongLink_AlignsWrappedLinesAndNamesItsIndex(t *testing.T) {
	v := cardView(threeOptions()...)
	v.Request.Links = []model.DecisionLink{{Kind: "adr", URL: "https://example.com/adr/8"},
		{Kind: "review", URL: "https://example.com/a/long/path/to/the/review/page", Required: true, OpenBeforeAnswer: true}}
	assert.Contains(t, renderCard(v, plainStyle), "\nLINKS\n  - adr: https://example.com/adr/8\n"+
		"  - review (required) (open before answering, then add --opened-link 1):\n    https://example.com/a/long/path/to/the/review/page\n")
}

func TestTextStyleWrap_KeepsLineBreaksAndLeadingSpaces(t *testing.T) {
	tests := []struct {
		name, text string
		want       []string
	}{
		{"nested list", "- one\n  - two", []string{"> - one", ">   - two"}},
		{"blank line", "one\n\ntwo", []string{"> one", ">", "> two"}},
		{"inner spaces of a line that fits", "a    b", []string{"> a    b"}},
		{"wrapped line keeps its indent", "    alpha beta gamma delta", []string{">     alpha beta", ">     gamma delta"}},
		{"long word stays whole", "aa " + strings.Repeat("x", 25) + " bb", []string{"> aa", "> " + strings.Repeat("x", 25), "> bb"}},
		{"wide characters count twice", strings.Repeat("緑", 10), []string{"> " + strings.Repeat("緑", 9), "> 緑"}},
		{"break only next to a wide character", "abcdefghijklmnop緑緑", []string{"> abcdefghijklmnop緑", "> 緑"}},
		{"link with a wide character stays whole", "http://example/緑緑緑", []string{"> http://example/緑緑緑"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { assert.Equal(t, tt.want, textStyle{width: 20}.wrap("> ", "> ", tt.text)) })
	}
}

func TestColorAllowed_NeverOnWindowsAndNotWhenTurnedOff(t *testing.T) {
	tests := []struct {
		goos string
		vars []string
		want bool
	}{
		{"linux", nil, true},
		{"darwin", []string{"TERM=xterm-256color"}, true},
		{"linux", []string{"NO_COLOR="}, false},
		{"linux", []string{"TERM=dumb"}, false},
		{"windows", nil, false},
		{"windows", []string{"TERM=xterm-256color"}, false},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, colorAllowed(tt.goos, tt.vars), "%s %v", tt.goos, tt.vars)
	}
}

func TestDecisionEnvStyle_ChoosesColorAndWidth(t *testing.T) {
	color := runtime.GOOS != "windows"
	tests := []struct {
		name string
		tty  bool
		cols int
		vars []string
		want textStyle
	}{
		{"not a terminal", false, 120, nil, textStyle{width: 80}},
		{"terminal width", true, 90, nil, textStyle{width: 90, color: color}},
		{"capped at 120", true, 200, nil, textStyle{width: 120, color: color}},
		{"at least 40", true, 10, nil, textStyle{width: 40, color: color}},
		{"unknown size", true, 0, nil, textStyle{width: 80, color: color}},
		{"NO_COLOR", true, 90, []string{"NO_COLOR=1"}, textStyle{width: 90}},
		{"NO_COLOR empty still counts", true, 90, []string{"NO_COLOR="}, textStyle{width: 90}},
		{"dumb terminal", true, 90, []string{"TERM=dumb"}, textStyle{width: 90}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := decisionEnv{isTTY: func() bool { return tt.tty }, environ: func() []string { return tt.vars }, width: func() int { return tt.cols }}
			assert.Equal(t, tt.want, e.style())
		})
	}
}

func TestShowText_FractionalDeadlineKeepsPrecision(t *testing.T) {
	v := cardView()
	v.Request.Deadline = "2026-12-09T16:00:00.900Z"
	var out bytes.Buffer
	showText(&out, v, cardNow.Add(500*time.Millisecond), plainStyle)
	assert.Contains(t, out.String(), "Deadline  2026-12-09T16:00:00.900Z (in ")
	assert.NotContains(t, out.String(), "OVERDUE")
}

func TestWrapLine_IndependentColumnBoundaries(t *testing.T) {
	// Five Hangul syllables occupy ten cells. An accent adds no cell.
	assert.Equal(t, []string{"가나다라마", "바"}, wrapLine("가나다라마바", 10))
	assert.Equal(t, []string{"12345678 e\u0301", "z"}, wrapLine("12345678 e\u0301 z", 10))
}

func TestWrapLine_UnicodeSpaces(t *testing.T) {
	for _, tc := range []struct {
		line string
		want []string
	}{
		{"\u3000結論\u3000", []string{"\u3000結論\u3000"}},
		{"\u3000一二三四五六", []string{"\u3000一二三四五", "\u3000六"}},
		{" \u3000一二三四五六", []string{" 一二三四五", " 六"}},
		{"1234567 ab\u00a0cd", []string{"1234567", "ab\u00a0cd"}},
		{"1234567 ab\u202fcd", []string{"1234567", "ab\u202fcd"}},
	} {
		assert.Equal(t, tc.want, wrapLine(tc.line, 12), "%q", tc.line)
	}
}

func TestShowText_InvalidDeadlineRemainsVisible(t *testing.T) {
	v := cardView()
	v.Card.State = service.DecisionInvalid
	v.Request.Deadline = "not" + ansiBold + " a date"
	out := renderCard(v, plainStyle)
	assert.Contains(t, out, "Deadline  "+format.SafeLine(v.Request.Deadline)+"\n")
	assert.NotContains(t, out, "OVERDUE")
}

func TestWideBreak_NonbreakingSpaceAfterWideRun(t *testing.T) {
	const prefix = "一二三四五"
	assert.Equal(t, len(prefix), wideBreak(prefix+"六", 10))
	assert.Zero(t, wideBreak(prefix+"\u00a0六", 10))
}
