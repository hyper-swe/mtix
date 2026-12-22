// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package oplocal

import "sort"

// HarnessMarkersUnset names every exactly-named harness marker that is absent
// (or empty) in env. A decision answer records it as declared evidence of the
// terminal environment (ADR-008 section 3.2, evidence.markers_unset). Wildcard
// patterns are not listed: an unset wildcard has no name to record. Names only,
// never values.
func HarnessMarkersUnset(env []string) []string {
	set := map[string]bool{}
	for _, name := range HarnessSessionMarkers(env) {
		set[name] = true
	}
	var unset []string
	for _, rule := range harnessMarkerPolicy {
		if rule.Pattern[len(rule.Pattern)-1] == '*' || set[rule.Pattern] {
			continue
		}
		unset = append(unset, rule.Pattern)
	}
	sort.Strings(unset)
	return unset
}
