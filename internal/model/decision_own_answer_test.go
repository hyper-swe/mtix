// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package model_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/hyper-swe/mtix/internal/model"
)

// MTIX-219.76: every open decision takes an own answer in free text beside the
// listed options: no option id, a non-empty note, no input value.
func TestValidateDecisionAnswer_OwnAnswerBesideListedOptions(t *testing.T) {
	trim := func(s string) (string, error) { return strings.TrimSpace(s), nil }
	request := model.DecisionPayload{DecisionRequest: &model.DecisionRequest{Options: []model.DecisionOption{{ID: "yes", Label: "Yes"}}}}
	for _, tc := range []struct {
		name  string
		a     model.DecisionAnswer
		valid bool
	}{
		{"own words", model.DecisionAnswer{Note: "Neither: wait for the audit."}, true},
		{"no note", model.DecisionAnswer{}, false},
		{"blank note", model.DecisionAnswer{Note: " \n "}, false},
		{"with input value", model.DecisionAnswer{Note: "wait", InputValue: "x"}, false},
		{"unknown option stays refused", model.DecisionAnswer{Option: "wait", Note: "wait"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := model.ValidateDecisionAnswer(request, model.DecisionPayload{DecisionAnswer: &tc.a}, trim)
			if tc.valid {
				assert.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, model.ErrInvalidInput)
		})
	}
}
