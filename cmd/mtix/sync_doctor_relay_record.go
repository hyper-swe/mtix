// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hyper-swe/mtix/internal/relay/lifecycle"
	"github.com/hyper-swe/mtix/internal/relay/metadata"
)

// relayRecordRow is the doctor's "relay record" row name.
const relayRecordRow = "relay record"

// appendRelayRecordCheck adds the "relay record" row and returns the record the
// remaining relay rows run against: the medium's, or this peer's verified copy
// while the medium is refused. It returns nil when no row can run (FR-21 5.6,
// MTIX-291.1). Doctor never records anything.
func appendRelayRecordCheck(ctx context.Context, report DoctorReport, dir string) (DoctorReport, *metadata.Relay) {
	self, err := relayPeerID()
	if err != nil {
		return appendCheck(report, relayRecordRow, false, relayDoctorHint(err)), nil
	}
	res, err := resolveRelayRecord(dir, self)
	if err != nil {
		return appendDoctorCheck(report, refusedRecordRow(res, err)), nil
	}
	row := DoctorCheck{Name: relayRecordRow, Pass: true}
	switch {
	case res.Source == metadata.SourceVerifiedCopy:
		row = fallbackRecordRow(res)
	case res.Copy == nil:
		row = uncopiedRecordRow(ctx, res)
	default:
		row.Detail = relayRecordDetail(res.Relay) + "; verified copy current" + relayPinnedDetail(res.Copy)
		if res.Refresh || res.Rebind {
			row.Detail = relayRecordDetail(res.Relay) + "; the next mtix sync relay tick updates the verified copy" + relayPinnedDetail(res.Copy)
		}
	}
	return appendDoctorCheck(report, row), res.Relay
}

// relayPinnedDetail names what the stored copy pins: the relay id and each
// project's first-event anchor, never key material (MTIX-291.1 M1).
func relayPinnedDetail(doc *metadata.Relay) string {
	if doc == nil {
		return ""
	}
	anchors := make([]string, 0, len(doc.Projects))
	for _, p := range doc.Projects {
		hash := p.FirstEventHash
		if len(hash) > 12 {
			hash = hash[:12]
		}
		anchors = append(anchors, fmt.Sprintf("%s=%s", p.Prefix, hash))
	}
	return fmt.Sprintf(" (pinned relay_id %s; first-event anchor %s)", doc.RelayID, strings.Join(anchors, ", "))
}

// fallbackRecordRow is the FAIL row while the peer runs from its copy.
func fallbackRecordRow(res *metadata.Resolution) DoctorCheck {
	row := DoctorCheck{Name: relayRecordRow}
	fb := relayMetaFailureOf(res)
	epoch, _ := res.Relay.CurrentKeyEpoch()
	switch {
	case fb.Code == metadata.CodeKeyAbsent:
		row.Detail = fmt.Sprintf("RELAY_KEY_ABSENT: %s. This peer keeps publishing and ingesting from its verified copy (key epoch %d).",
			oneLine(fb.Reason), epoch)
		row.Fix = relayKeyAbsentFallbackFix
	case differingFields(res) != nil:
		row.Detail = fmt.Sprintf("%s: this peer's verified copy and the medium's relay.json (same relay_id) differ in %s.",
			fb.Code, strings.Join(differingFields(res), ", "))
		row.Fix = relayMetaWrongCopyRecovery
	case res.Medium != nil && !sameRelayID(res):
		row.Detail = fmt.Sprintf("%s: %s.", fb.Code, oneLine(fb.Reason))
		row.Fix = relayMetaReinitRecovery
	default:
		row.Detail = fmt.Sprintf("%s: relay.json on the medium is refused: %s. This peer keeps publishing and ingesting from its verified copy (.mtix/relay/relay.verified.json, key epoch %d; %d fallback passes since %s). "+
			"Attach of new peers, rotate-key, retire-peer and clone import stay refused.%s",
			fb.Code, oneLine(fb.Reason), epoch, fb.Passes, fb.FirstAt.Format("2006-01-02T15:04:05Z"), relayPinnedDetail(res.Copy))
		row.Fix = relayMetaFallbackRecovery
	}
	return row
}

func sameRelayID(res *metadata.Resolution) bool {
	return res.Medium != nil && res.Copy != nil && res.Medium.RelayID == res.Copy.RelayID
}

// differingFields names the creation or project fields that make a same-relay
// medium record differ from the copy, or nil when the difference is not that.
func differingFields(res *metadata.Resolution) []string {
	if !sameRelayID(res) || !errors.Is(res.MediumErr, metadata.ErrNotSuccessor) {
		return nil
	}
	var out []string
	m, c := res.Medium, res.Copy
	if m.CreatedAt != c.CreatedAt {
		out = append(out, "created_at")
	}
	if m.CreatedBy != c.CreatedBy {
		out = append(out, "created_by")
	}
	if m.Authenticated != c.Authenticated {
		out = append(out, "authenticated")
	}
	if fmt.Sprint(m.Projects) != fmt.Sprint(c.Projects) {
		out = append(out, "projects")
	}
	return out
}

// uncopiedRecordRow is the row for a healthy medium and no stored copy: PASS
// when the handshake would pass, WARN with the fix when it would not.
func uncopiedRecordRow(ctx context.Context, res *metadata.Resolution) DoctorCheck {
	row := DoctorCheck{Name: relayRecordRow, Pass: true}
	if errors.Is(res.CopyErr, metadata.ErrVerifiedUnusable) {
		row.Pass = false
		row.Detail = oneLine(res.CopyErr.Error())
		row.Fix = "fix: chmod 600 .mtix/relay/relay.verified.json .mtix/relay/relay.verified.bind.json; chmod 700 .mtix/relay; " +
			"or move both files aside (never delete them) and run mtix sync relay tick to record a fresh copy"
		return row
	}
	if err := wouldVerify(ctx, res.Relay); err != nil {
		row.Warn = true
		row.Detail = fmt.Sprintf("%s: no verified copy recorded: the handshake failed (%s). This peer runs as before this version: "+
			"if relay.json is later refused, relay data flow on this peer stops.", verifyCodeOf(err), oneLine(err.Error()))
		row.Fix = relayMetaVerifyFailedRecovery
		return row
	}
	row.Detail = relayRecordDetail(res.Relay) + "; no verified copy yet, the next mtix sync relay tick records it"
	return row
}

// verifyCodeOf names the RELAY_* code of a handshake failure.
func verifyCodeOf(err error) string {
	if code := relayCodeOf(err); code != "" {
		return code
	}
	return "RELAY_HISTORY_DIVERGED"
}

// wouldVerify runs the handshake a tick would run, in the mode the local
// clone-join facts select, without recording anything.
func wouldVerify(ctx context.Context, doc *metadata.Relay) error {
	mode := lifecycle.VerifyFull
	marker, stamped, err := relayCloneJoinedFacts(ctx)
	if err != nil {
		return err
	}
	if marker == doc.RelayID || (marker == "" && stamped) {
		mode = lifecycle.VerifyJoiner
	}
	local, err := relayCloneLocalProjects(ctx)
	if err != nil {
		return err
	}
	_, err = lifecycle.Verify(lifecycle.VerifyRequest{
		Doc: doc, KeysDir: relayKeysDir(), Local: local, Authenticated: relayRequireAuth(), Mode: mode,
	})
	return err
}

// refusedRecordRow is the row when the record cannot be used at all.
func refusedRecordRow(res *metadata.Resolution, err error) DoctorCheck {
	row := DoctorCheck{Name: relayRecordRow, Detail: oneLine(err.Error())}
	switch {
	case errors.Is(err, metadata.ErrBoundElsewhere):
		row.Fix = relayMetaMovedRecovery
	case res != nil && errors.Is(res.CopyErr, metadata.ErrVerifiedUnusable):
		row.Detail = oneLine(res.CopyErr.Error())
		row.Fix = "fix: chmod 600 .mtix/relay/relay.verified.json .mtix/relay/relay.verified.bind.json; chmod 700 .mtix/relay; " +
			"or move both files aside (never delete them), then restore relay.json: " + relayMetaFallbackRecovery
	case res != nil && res.Copy == nil && relayCodeOf(err) != "":
		row.Detail = fmt.Sprintf("%s: relay.json on the medium is refused: %s. This peer has no verified copy, so relay data flow on this peer stops until relay.json is repaired; its store keeps every event.",
			relayCodeOf(err), oneLine(err.Error()))
		row.Fix = relayMetaLegacyRecovery
	default:
		row.Detail = relayDoctorHint(err)
	}
	return row
}
