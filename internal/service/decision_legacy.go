// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
)

// LegacyDecisionPrefix marks a legacy decision request: an addressed comment
// whose trimmed body starts with it, case-sensitive (ADR-008 section 10).
const LegacyDecisionPrefix = "DECISION NEEDED:"

// DefaultLegacyWindow is the shipped decisions.legacy_window: a legacy entry
// leaves the list this long after it was written.
const DefaultLegacyWindow = 14 * 24 * time.Hour

// maxLegacyWindow bounds decisions.legacy_window, so the scan that reads the
// window from the journal stays bounded.
const maxLegacyWindow = 365 * 24 * time.Hour

// LegacyComment is one addressed comment event, as the legacy scan reads it.
type LegacyComment struct {
	EventID, Ticket, Author, To, Body string
	At                                time.Time // the event's wall clock
	HasDecision                       bool      // the payload carries a decision object
}

// LegacyDecision is one open legacy entry: read-only, with a copyable reply.
type LegacyDecision struct {
	EventID, Ticket, Asker, To, Body string
	At                               time.Time
	Reply                            string // mtix comment <ticket> --to <asker> "…"
}

// IsLegacyDecision reports whether c is a legacy decision request: addressed,
// no decision object, trimmed body starting with LegacyDecisionPrefix.
// Detection is display-only; it never changes the comment.
func IsLegacyDecision(c LegacyComment) bool {
	return c.To != "" && !c.HasDecision && strings.HasPrefix(strings.TrimSpace(c.Body), LegacyDecisionPrefix)
}

// LegacyDecisions returns the open legacy entries in comments, oldest first.
// An entry leaves after a later addressed comment from its addressee to its
// asker on the same ticket, or once window has passed since it was written.
// Order is (At, EventID), the journal's comment order (ADR-006 section 4.4).
// A window of zero or less is DefaultLegacyWindow.
func LegacyDecisions(comments []LegacyComment, now time.Time, window time.Duration) []LegacyDecision {
	if window <= 0 {
		window = DefaultLegacyWindow
	}
	sorted := slices.Clone(comments)
	slices.SortStableFunc(sorted, compareLegacyComments)
	var out []LegacyDecision
	for i, c := range sorted {
		if !IsLegacyDecision(c) || !now.Before(c.At.Add(window)) || legacyAnswered(c, sorted[i+1:]) {
			continue
		}
		out = append(out, LegacyDecision{EventID: c.EventID, Ticket: c.Ticket, Asker: c.Author, To: c.To,
			Body: c.Body, At: c.At, Reply: LegacyReplyLine(c.Ticket, c.Author)})
	}
	return out
}

func compareLegacyComments(a, b LegacyComment) int {
	if c := a.At.Compare(b.At); c != 0 {
		return c
	}
	return compareStrings(a.EventID, b.EventID)
}

// legacyAnswered reports whether a later comment is the addressee's reply.
func legacyAnswered(c LegacyComment, later []LegacyComment) bool {
	return slices.ContainsFunc(later, func(r LegacyComment) bool {
		return r.Ticket == c.Ticket && r.Author == c.To && r.To == c.Author
	})
}

// LegacyReplyLine is the copyable reply for a legacy entry. Ticket and asker
// are quoted when they hold anything a shell would read specially.
func LegacyReplyLine(ticket, asker string) string {
	return fmt.Sprintf("mtix comment %s --to %s \"…\"", shellWord(ticket), shellWord(asker))
}

func shellWord(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("@._:+-/=,", r)
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// DecisionsLegacyWindow reports decisions.legacy_window. An unreadable value
// (a hand-edited config.yaml) is the default.
func (cs *ConfigService) DecisionsLegacyWindow() time.Duration {
	raw, _ := cs.Get("decisions.legacy_window")
	d, err := parseLegacyWindow(raw)
	if err != nil || d == 0 {
		return DefaultLegacyWindow
	}
	return d
}

// DecisionsLegacyWindowUnreadable reports a decisions.legacy_window value that
// cannot be read (a hand-edited config.yaml), which DecisionsLegacyWindow reads
// as the default. It returns the raw value and true in that case.
func (cs *ConfigService) DecisionsLegacyWindowUnreadable() (string, bool) {
	raw, _ := cs.Get("decisions.legacy_window")
	_, err := parseLegacyWindow(raw)
	return raw, err != nil
}

// DecisionsShowLegacy reports decisions.show_legacy (default true). An
// unreadable value is the default.
func (cs *ConfigService) DecisionsShowLegacy() bool {
	raw, _ := cs.Get("decisions.show_legacy")
	on, err := strconv.ParseBool(strings.TrimSpace(raw))
	return err != nil || on
}

// parseLegacyWindow reads a window: whole days (14d) or a Go duration (36h),
// more than zero and at most 365 days. Empty is zero, the default.
func parseLegacyWindow(v string) (time.Duration, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, nil
	}
	var d time.Duration
	var err error
	if days, ok := strings.CutSuffix(v, "d"); ok {
		var n int
		if n, err = strconv.Atoi(days); err == nil && n > 0 && n <= 365 {
			d = time.Duration(n) * 24 * time.Hour
		}
	} else {
		d, err = time.ParseDuration(v)
	}
	if err != nil || d <= 0 || d > maxLegacyWindow {
		return 0, fmt.Errorf("decisions.legacy_window must be a duration above zero and at most 365d, such as 14d or 36h, not %q: %w",
			v, model.ErrInvalidInput)
	}
	return d, nil
}

func validateLegacyWindow(v string) error {
	_, err := parseLegacyWindow(v)
	return err
}

func validateShowLegacy(v string) error {
	if _, err := strconv.ParseBool(strings.TrimSpace(v)); err != nil {
		return fmt.Errorf("decisions.show_legacy must be true or false, not %q: %w", v, model.ErrInvalidInput)
	}
	return nil
}
