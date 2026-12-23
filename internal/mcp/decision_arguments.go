// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"bytes"
	"encoding/json"
	"strings"
)

// Check members before conversion: encoding/json folds case, keeps the last
// duplicate and decodes a null array entry into the element's zero value.
// The typed decoder still checks scalar types and the service checks values.
var decisionMembers = map[string]struct{ required, optional string }{
	"options":   {"id label", "consequence input note_required"},
	"input":     {"type required", ""},
	"links":     {"kind url", "label required open_before_answer"},
	"recommend": {"option", "reason"},
	"receipt":   {"", "ledger run seq hash kind at"},
	"refusal":   {"text", "code"},
	"elsewhere": {"channel decider", "receipt"},
	"decider":   {"kind", "model"},
}

func validDecisionArguments(raw json.RawMessage) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return decisionValue(d, "", 0)
}

func decisionValue(d *json.Decoder, name string, depth int) bool {
	if depth > 8 {
		return false
	}
	token, err := d.Token()
	if err != nil || token == nil {
		return false
	}
	switch token {
	case json.Delim('{'):
		return decisionObjectMembers(d, name, depth)
	case json.Delim('['):
		for d.More() {
			if !decisionValue(d, name, depth+1) {
				return false
			}
		}
		_, err = d.Token()
		return err == nil
	default:
		return true
	}
}

func decisionObjectMembers(d *json.Decoder, name string, depth int) bool {
	shape, known := decisionMembers[name]
	seen := map[string]bool{}
	allowed := " " + shape.required + " " + shape.optional + " "
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return false
		}
		if known && (strings.Contains(key, " ") || !strings.Contains(allowed, " "+key+" ")) {
			return false
		}
		seen[key] = true
		if !decisionValue(d, key, depth+1) {
			return false
		}
	}
	for _, k := range strings.Fields(shape.required) {
		if !seen[k] {
			return false
		}
	}
	_, err := d.Token()
	return err == nil
}
