// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-340: an inbox envelope names the project it was read from, once, so an
// agent that later acks from another repository can tell which project a seq
// belongs to.
package format

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

func TestRenderOn_NamesProjectOnce(t *testing.T) {
	events := []Event{
		{Seq: 1, Task: "TEST-1", Sender: "sender", Body: "one"},
		{Seq: 2, Task: "TEST-2", Sender: "sender", Body: "two"},
		{Seq: 3, Task: "TEST-3", Sender: "sender", Body: "three"},
	}
	for _, tc := range []struct {
		name   string
		render func(string, string, []Event, Caps) (string, error)
	}{{"envelope", RenderEnvelopeOn}, {"prompt", RenderPromptOn}} {
		t.Run(tc.name, func(t *testing.T) {
			text, err := tc.render("worker", testBoard, events, Caps{})
			require.NoError(t, err)
			line := "project: '/work/lab board/it'\\''s'\n"
			assert.Equal(t, 1, strings.Count(text, "project: "), "named once per listing:\n%s", text)
			assert.Contains(t, text, Preamble+"\n\n"+line+"\n"+BeginMarker, "the line follows the preamble")
		})
	}
}

func TestRenderOn_NoBoard_NamesNoProject(t *testing.T) {
	events := []Event{{Seq: 1, Task: "TEST-1", Sender: "sender", Body: "x"}}
	text, err := RenderEnvelope("worker", events, Caps{})
	require.NoError(t, err)
	assert.NotContains(t, text, "project:")
}

func TestRenderOn_TotalCap_CountsProjectLine(t *testing.T) {
	agent := "worker"
	board := "/" + strings.Repeat("b", 400)
	events := []Event{{Seq: 1, Task: "TEST-1", Sender: "sender", Body: strings.Repeat("hello", 400)}}
	arg, err := BoardSelection(board)
	require.NoError(t, err)
	withoutLine := len(Preamble) + 2 + len(overflowLine(quoteRecipient(agent), arg, 1))
	withLine := withoutLine + len("project: "+quoteRecipient(board)+"\n\n")
	require.GreaterOrEqual(t, withoutLine, MinimumEnvelopeBytes, "the fixture sits above the minimum cap")
	for _, render := range []func(string, string, []Event, Caps) (string, error){RenderEnvelopeOn, RenderPromptOn} {
		text, renderErr := render(agent, board, events, Caps{MaxTotalBytes: withLine - 1})
		require.ErrorIs(t, renderErr, model.ErrInvalidInput, "a cap that holds only the framing without the project line is refused")
		assert.Empty(t, text)
		text, renderErr = render(agent, board, events, Caps{MaxTotalBytes: withLine})
		require.NoError(t, renderErr)
		assert.Equal(t, withLine, len(text), "the framing with the project line is exactly the cap")
	}
}
