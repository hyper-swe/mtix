// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func TestReceiptFlags_SequencePresence_Preserved(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "null"},
		{[]string{"--receipt-run", "job"}, `{"run":"job"}`},
		{[]string{"--receipt-seq", "0"}, `{"seq":0}`},
		{[]string{"--receipt-seq", "9"}, `{"seq":9}`},
	} {
		cmd := &cobra.Command{}
		var opts receiptOpts
		registerReceiptFlags(cmd, &opts)
		require.NoError(t, cmd.ParseFlags(tc.args))
		raw, err := json.Marshal(opts.receipt(cmd))
		require.NoError(t, err)
		require.JSONEq(t, tc.want, string(raw))
	}
}
