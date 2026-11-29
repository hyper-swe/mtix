// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package hostguard

// RemoveTreeForTest exposes removeTree to the external test package.
func RemoveTreeForTest(root string) error { return removeTree(root) }

// SharedTempForTest exposes sharedTemp to the external test package.
func SharedTempForTest(dir string) bool { return sharedTemp(dir) }

// ChooseBaseForTest exposes chooseBase to the external test package.
func ChooseBaseForTest(env map[string]string, tempDir, realHome string) (string, error) {
	return chooseBase(func(k string) string { return env[k] }, tempDir, realHome)
}

// SweepConfigForTest exposes the sweep configuration (MTIX-322).
type SweepConfigForTest = sweepConfig

// SweepForTest runs one sweep and returns its error.
func SweepForTest(c sweepConfig, base string) error { return c.sweep(base) }

// SweepAndLogForTest runs the fail-soft sweep entry point.
func SweepAndLogForTest(c sweepConfig, base string) { c.sweepAndLog(base) }

// ProcessAliveForTest exposes the production liveness probe.
func ProcessAliveForTest(pid int, start string) bool { return processAlive(pid, start) }

// ProcessStartForTest exposes the start-identity reader.
func ProcessStartForTest(pid int) string { return processStart(pid) }

// ParseStartTimeForTest exposes the /proc stat parser.
func ParseStartTimeForTest(stat string) string { return parseStartTime(stat) }

// ParseOwnerNameForTest exposes the scratch-root name parser.
func ParseOwnerNameForTest(name string) (int, string, bool) { return parseOwnerName(name) }
