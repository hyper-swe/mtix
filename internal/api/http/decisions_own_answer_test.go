// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
)

// MTIX-219.76: the REST answer passes own_answer to the service, which holds
// the input rules; a body without it stays a plain answer.
func TestDecisionRESTOwnAnswer(t *testing.T) {
	api := &stubDecisionAPI{view: fixtureView(), result: service.DecisionResult{EventID: "e1", DecisionID: decTestID, State: service.DecisionAnswered}}
	s := newDecisionServer(t, "127.0.0.1", api)
	post := func(body string) int {
		return do(s, decReq{method: http.MethodPost, path: "/api/v1/decisions/" + decTestID + "/answers", body: body, origin: ownOrigin, principal: "cookie"}).Code
	}

	require.Equal(t, http.StatusCreated, post(`{"own_answer":true,"note":"wait","request_key":"k1"}`))
	assert.True(t, api.answer.OwnAnswer)
	assert.Empty(t, api.answer.Answer.Option)
	assert.Equal(t, "wait", api.answer.Answer.Note)

	require.Equal(t, http.StatusCreated, post(`{"note":"wait","request_key":"k2"}`))
	assert.False(t, api.answer.OwnAnswer)
}
