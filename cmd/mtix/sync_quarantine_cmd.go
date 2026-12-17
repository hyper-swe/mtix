// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/service"
)

// newSyncQuarantineCmd creates `mtix sync quarantine`, inspection and local audit of
// the pulled events `mtix sync pull` holds in the local quarantine
// (MTIX-95.11) and of the own events `mtix sync push` holds (MTIX-95.12).
func newSyncQuarantineCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "quarantine",
		Short: "Inspect retained events, acknowledge invalid-id pulled events, resolve skipped relay records",
		Long: `Inspect the events held in the local quarantine: pulled events that
'mtix sync pull' could not take (they failed the pull's checks, the FR-18.7
caps and the sync.max_lamport_jump bound, or their apply), and events of
this replica that 'mtix sync push' holds because the hub would refuse them
(such as a field over the 64 KB sync limit). Pulled events are not applied;
every pull retries them. Held push events are not pushed. A hold for the
clock is released automatically once the event's stamp is within 24 h of
this machine's clock, together with the events of its task's subtree
that the hub would accept; every other push hold stays.

Acknowledge records a local audit receipt for a reviewed invalid-node-id
pulled event, with a required reason; it stays retained and unapplied.

Records that relay ingest skipped (source relay) are listed here too, with their
peer and relay sequence; 'resolve' settles them.`,
		Args: cobra.NoArgs,
	}
	cmd.AddCommand(newSyncQuarantineListCmd(), newSyncQuarantineAcknowledgeCmd(), newSyncQuarantineResolveCmd())
	return cmd
}

// newSyncQuarantineListCmd creates `mtix sync quarantine list`.
func newSyncQuarantineListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List quarantined and held events (read-only)",
		Long: `List the events held in the local quarantine, in Lamport clock order,
then event id: handle, event id, node, op, author, failed attempts, first seen,
last attempt and the reason the event was quarantined. The author is who the
event says wrote it, with control characters escaped, or unknown. --json adds the Lamport
clock, the event_id_sha256, the source (pull or sweep for a pulled event, push for an event
push holds, relay for a record relay ingest skipped) and the mtix version that recorded it.
A relay row carries a relay object: peer, relay sequence, state, resolution and the
record payload as received. Acknowledged rows show
their retained local receipt, including author, reason, time and raw SHA256.

The handle is at least 12 hex characters of the SHA-256 of the exact event
id bytes (longer when two retained events share the shorter prefix): always printable and typeable, even when the id holds NUL, invalid
UTF-8 or shell metacharacters. Use it with 'mtix sync quarantine acknowledge
--handle'.

Read-only and local: it never retries, removes or changes an event and
does not contact the hub. 'mtix sync pull' retries every quarantined
pulled event, first before it contacts the hub. Push releases a held push
event automatically only in two cases: a reason that starts with
"temporary: clock:" once the event's stamp is within 24 h of this
machine's clock, and one that starts with "depends on held create of"
once no creation above it (for a link, made before it) is held and the
hub would accept it (if not, it stays held under its own reason). Every other hold stays. 'mtix sync
doctor' names the fix for each held push event.`,
		Args: syncExactArgs(0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runSyncQuarantineList(cmd.Context(), cmd.OutOrStdout())
		},
	}
}

// runSyncQuarantineList prints the quarantine through the service layer
// (SyncService.ListQuarantined), as a table or, with --json, as an array
// (`[]` when empty). Text that comes from hub rows is printed on one line
// without control characters.
func runSyncQuarantineList(ctx context.Context, stdout io.Writer) error {
	if app.mtixDir == "" {
		return fmt.Errorf("mtix sync quarantine list: not in an mtix project (run 'mtix init' first)")
	}
	if app.syncSvc == nil {
		return fmt.Errorf("mtix sync quarantine list: local store not initialized")
	}
	events, err := app.syncSvc.ListQuarantined(ctx)
	if err != nil {
		return fmt.Errorf("mtix sync quarantine list: %w", err)
	}
	if app.jsonOutput {
		body, err := json.MarshalIndent(events, "", "  ")
		if err != nil {
			return fmt.Errorf("mtix sync quarantine list: encode: %w", err)
		}
		_, err = fmt.Fprintln(stdout, string(body))
		return err
	}
	return printQuarantineTable(stdout, events)
}

// printQuarantineTable writes one row per quarantined event, or a line
// saying there are none.
func printQuarantineTable(w io.Writer, events []service.QuarantinedEvent) error {
	if len(events) == 0 {
		_, err := fmt.Fprintln(w, "no quarantined events")
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "HANDLE\tEVENT ID\tNODE\tOP\tAUTHOR\tATTEMPTS\tFIRST SEEN\tLAST ATTEMPT\tREASON")
	for _, q := range events {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			q.Handle, format.EventID(q.EventID), oneLine(q.NodeID), oneLine(q.OpType), oneLine(q.Author), strconv.Itoa(q.Attempts),
			oneLine(q.FirstSeen), oneLine(q.LastAttempt), oneLine(quarantineDisplayReason(q)))
	}
	return tw.Flush()
}
