#!/usr/bin/env bash
# relay-gate-mutants.sh - red-first evidence for the FR-21 section 11 release gate
# (MTIX-64.9.2). Lab tooling: nothing here ships to customers.
#
# For each gate scenario it applies one named mutant to a COPY of the production
# file it guards, supplies the copy through `go test -overlay` (the tree is never
# edited), runs that scenario's test and requires it to FAIL. A mutant the gate
# does not kill is a gate that proves nothing, so a survivor makes this script
# exit 1; so does a mutant that does not compile (it would "kill" for the wrong
# reason). Exit 0 means every mutant was killed by a failing assertion.
#
# Usage: scripts/relay-gate-mutants.sh [mutant-name ...]   (default: all)
#
# The scenario tests build the mtix binary with `go build`; GOFLAGS carries the
# overlay to that child build, so the CLI scenarios run the mutant too.
set -u
root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root" || exit 2
work=$(mktemp -d "${TMPDIR:-/tmp}/relay-gate-mutants.XXXXXX") || exit 2
echo "mutant workdir: $work (left in place; remove it when done)"

# name ~ production file ~ sed expression ~ package ~ -run pattern
mutants=(
  "s6-prune-ignores-lagging-peer~internal/relay/retention/retention.go~s/if behind := laggards\[s.No\]; len(behind) > 0 {/if behind := laggards[s.No]; false \&\& len(behind) > 0 {/~./e2e/relaygate/~TestRelayGate_PruneWithLaggingPeer"
  "s7-duplicate-event-applied-twice~internal/store/sqlite/sync_apply.go~s/^\tif already {/\tif false \&\& already {/;s/heldErr != nil || held {/heldErr != nil || (false \&\& held) {/~./e2e/~TestRelayGate_HybridGateway~2"
  "s7n-named-test-alone-kills-dedupe-mutant~internal/store/sqlite/sync_apply.go~s/^\tif already {/\tif false \&\& already {/;s/heldErr != nil || held {/heldErr != nil || (false \&\& held) {/~./e2e/~TestRelayGate_HybridGateway_ForwardsBothWaysAndAppliesDuplicateOnce\$~2"
  "s6b-clone-seeds-no-cursors-after-prune~internal/relay/bootstrap/stamp.go~0,/^\tfor _, peer := range peers {/s//\tfor _, peer := range peers[:0] {/~./e2e/relaygate/~TestRelayGate_PruneWithLaggingPeer"
  "s9b-inbox-ack-dropped~internal/store/sqlite/inbox_ack_coverage.go~s/acked_at) VALUES(?,?,?)/acked_at) SELECT ?,?,? WHERE 0/~./e2e/relaygate/~TestRelayGate_TickOnlyPeer"
  "s8-restored-publisher-skips-tail-verify~internal/relay/publisher/publisher.go~s/^\tif len(ids) == 0 {/\tif true {/~./e2e/relaygate/~TestRelayGate_PublisherRestoreDiverged"
  "s9-tick-skips-ingest~internal/relay/tick/tick.go~s/^\tif in != nil {/\tif false \&\& in != nil {/~./e2e/relaygate/~TestRelayGate_TickOnlyPeer"
  "s10a-scanner-offset-not-advanced~internal/relay/segment/reader.go~s/^\ts.offset += total$/\ts.offset += 0/~./e2e/relaygate/~TestRelayGate_FuzzTargetsExist"
  "s10b-sealed-damage-tolerated~internal/relay/segment/reader.go~s/^\tif !s.sealed || s.tolerate {/\tif true {/~./e2e/relaygate/~TestRelayGate_FuzzTargetsExist"
)
# A 6th field, when present, is how many lines the expression must change (default 1).
# Scenario 7 needs two: the event-id dedupe has two independent guards (the applied
# check and the own-event rule), and a mutant that disables only one is absorbed by
# the other.

failed=0
for entry in "${mutants[@]}"; do
  IFS='~' read -r name file expr pkg run want <<<"$entry"
  want=${want:-1}
  if [ "$#" -gt 0 ]; then
    case " $* " in *" $name "*) ;; *) continue ;; esac
  fi
  copy="$work/$name.go"
  sed "$expr" "$file" >"$copy" || { echo "MUTANT $name: sed failed"; failed=1; continue; }
  changed=$(diff "$file" "$copy" | grep -c '^>')
  if [ "$changed" -ne "$want" ]; then
    echo "MUTANT $name: expression changed $changed lines of $file, want exactly $want (stale mutant)"
    failed=1
    continue
  fi
  overlay="$work/$name.json"
  printf '{"Replace":{"%s":"%s"}}\n' "$root/$file" "$copy" >"$overlay"
  GOFLAGS="${GOFLAGS:+$GOFLAGS }-overlay=$overlay" go test -overlay="$overlay" -count=1 -timeout 20m "$pkg" -run "$run" >"$work/$name.out" 2>&1
  code=$?
  if [ "$code" -eq 0 ]; then
    echo "MUTANT $name: SURVIVED (test passed, exit 0) - the gate does not guard $file"
    failed=1
  elif grep -q '\[build failed\]\|\[setup failed\]' "$work/$name.out"; then
    echo "MUTANT $name: does not compile (exit $code), not a kill; evidence $work/$name.out"
    failed=1
  else
    echo "MUTANT $name: killed (exit $code) by $run; evidence $work/$name.out"
  fi
done
exit "$failed"
