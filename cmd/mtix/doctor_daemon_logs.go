// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/hyper-swe/mtix/internal/service"
)

const daemonLogWarningBytes = 10 * 1024 * 1024

const daemonLogRetentionFix = "Preserve needed records, then configure the platform retention recipe in the generated sync skill (mtix-sync / sync): " +
	"on macOS use sudo /usr/sbin/newsyslog -f /etc/newsyslog.d/mtix-daemon.conf; " +
	"where logrotate is installed use sudo logrotate /etc/logrotate.d/mtix-daemon. " +
	"These commands require an administrator-installed configuration first; doctor --fix does not rotate logs."

// registerDaemonLogsCheck inspects only the two supervisor capture files. It
// deliberately has no fixer: even --fix must leave diagnostic records intact.
func registerDaemonLogsCheck(svc *service.DoctorService) error {
	if app.mtixDir == "" {
		return nil
	}
	row := service.DoctorResult{Status: service.DoctorPass}
	var details, remedies []string
	for _, name := range []string{"daemon.out.log", "daemon.err.log"} {
		result, present := inspectDaemonLog(filepath.Join(app.mtixDir, "logs", name), name)
		if !present {
			continue
		}
		details = append(details, result.Detail)
		if result.Status == service.DoctorWarn {
			row.Status = service.DoctorWarn
			if len(remedies) == 0 || remedies[len(remedies)-1] != result.Fix {
				remedies = append(remedies, result.Fix)
			}
		}
	}
	if len(details) == 0 {
		return nil
	}
	row.Detail, row.Fix = strings.Join(details, "; "), strings.Join(remedies, " ")
	return svc.Register(service.DoctorCheck{ID: "daemon.logs", Run: func(context.Context) service.DoctorResult { return row }})
}

// inspectDaemonLog reads metadata, never contents, and refuses to treat a
// symlink or another nonregular file as an ordinary rotation target.
func inspectDaemonLog(path, name string) (service.DoctorResult, bool) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return service.DoctorResult{}, false
	}
	row := service.DoctorResult{Status: service.DoctorWarn,
		Fix: "Inspect .mtix/logs ownership, permissions and file types manually before configuring retention; doctor --fix leaves these paths unchanged."}
	if err != nil {
		row.Detail = fmt.Sprintf("cannot inspect .mtix/logs/%s: %v", name, err)
		return row, true
	}
	if info.Mode()&os.ModeSymlink != 0 {
		row.Detail = fmt.Sprintf(".mtix/logs/%s is a symlink, not inspected; size unknown", name)
		return row, true
	}
	if !info.Mode().IsRegular() {
		row.Detail = fmt.Sprintf(".mtix/logs/%s is not a regular file", name)
		return row, true
	}
	row.Detail = fmt.Sprintf(".mtix/logs/%s: %d bytes (warning above %d bytes / 10 MiB)", name, info.Size(), daemonLogWarningBytes)
	if info.Size() > daemonLogWarningBytes {
		row.Fix = daemonLogRetentionFix
	} else {
		row.Status, row.Fix = service.DoctorPass, ""
	}
	return row, true
}

// daemonLogRotationCheckID is the doctor row for the daemon's own log (MTIX-259.2).
const daemonLogRotationCheckID = "daemon.log.rotation"

// registerDaemonLogRotationCheck reports the daemon's own log (MTIX-259.2),
// always, so an agent's verify step can reach a pass: pass while the log files
// together stay within daemon.log.max_size x (keep+1) and no failure is on
// record (also when the daemon has not logged yet); warn when they exceed it,
// when a rotation or open failure is recorded in
// .mtix/logs/daemon.log.rotation.json, or when .mtix/logs or a log file is not
// a regular file or directory. It reads metadata and the small state file only,
// and has no fixer: even --fix leaves diagnostic records intact.
func registerDaemonLogRotationCheck(svc *service.DoctorService) error {
	if app.mtixDir == "" {
		return nil
	}
	maxSize, keep := service.DefaultDaemonLogMaxSize, service.DefaultDaemonLogKeep
	if app.configSvc != nil {
		maxSize, keep = app.configSvc.DaemonLogMaxSize(), app.configSvc.DaemonLogKeep()
	}
	row := inspectDaemonOwnLog(filepath.Join(app.mtixDir, "logs"), maxSize, keep)
	return svc.Register(service.DoctorCheck{ID: daemonLogRotationCheckID, Run: func(context.Context) service.DoctorResult { return row }})
}

// daemonOwnLogScan is what doctor found in .mtix/logs.
type daemonOwnLogScan struct {
	total   int64
	files   int
	odd     []string // names that are not regular files (or the directory itself)
	beyond  []string // rotated files numbered above keep
	failure *daemonLogRotationState
	readErr error
}

// scanDaemonOwnLog totals daemon.log and daemon.log.N, reads the failure
// record and never follows a link. A missing directory is an empty scan.
func scanDaemonOwnLog(dir string, keep int) daemonOwnLogScan {
	var s daemonOwnLogScan
	info, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return s
	case err != nil:
		s.readErr = err
		return s
	case !info.IsDir():
		s.odd = append(s.odd, "logs (the directory itself)")
		return s
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		s.readErr = err
		return s
	}
	for _, e := range entries {
		name := e.Name()
		if name == daemonLogStateName {
			s.failure = readRotationState(filepath.Join(dir, name))
			if !e.Type().IsRegular() {
				s.odd = append(s.odd, name)
			}
			continue
		}
		n, rotated := rotatedNumber(name)
		if name != daemonLogName && !rotated {
			continue
		}
		fi, ierr := e.Info()
		if ierr != nil || !fi.Mode().IsRegular() {
			s.odd = append(s.odd, name)
			continue
		}
		s.total, s.files = s.total+fi.Size(), s.files+1
		if rotated && n > keep {
			s.beyond = append(s.beyond, name)
		}
	}
	return s
}

// inspectDaemonOwnLog builds the daemon.log.rotation row.
func inspectDaemonOwnLog(dir string, maxSize int64, keep int) service.DoctorResult {
	s := scanDaemonOwnLog(dir, keep)
	limit := maxSize * int64(keep+1)
	row := service.DoctorResult{Status: service.DoctorPass,
		Detail: fmt.Sprintf(".mtix/logs/%s: %d files, %d bytes (warning above %d bytes = daemon.log.max_size %d x (daemon.log.keep %d + 1))",
			daemonLogName, s.files, s.total, limit, maxSize, keep),
		Data: map[string]any{"total_bytes": s.total, "limit_bytes": limit, "files": s.files,
			"max_size": maxSize, "keep": keep, "rotation_failed": s.failure != nil}}
	if s.files == 0 && s.failure == nil && len(s.odd) == 0 && s.readErr == nil {
		row.Detail = fmt.Sprintf("no daemon own log has been written yet (.mtix/logs/%s appears when the daemon first logs); "+
			"it is capped at %d bytes = daemon.log.max_size %d x (daemon.log.keep %d + 1)", daemonLogName, limit, maxSize, keep)
		return row
	}
	var fixes []string
	if s.readErr != nil {
		row.Status = service.DoctorWarn
		row.Detail += fmt.Sprintf("; cannot inspect .mtix/logs: %v", s.readErr)
		fixes = append(fixes, "Inspect .mtix/logs ownership and permissions manually; doctor --fix leaves these paths unchanged.")
	}
	if s.failure != nil {
		row.Status = service.DoctorWarn
		row.Detail += fmt.Sprintf("; the last rotation or open failed at %s: %s", s.failure.FailedAt, s.failure.Error)
		row.Data["failed_at"], row.Data["error"] = s.failure.FailedAt, s.failure.Error
		fixes = append(fixes, daemonLogFailureFix(s.failure.Error))
	}
	if s.total > limit {
		row.Status = service.DoctorWarn
		fixes = append(fixes, daemonLogLowerCapFix(maxSize, keep, s.beyond))
	}
	if len(s.odd) > 0 {
		row.Status = service.DoctorWarn
		row.Detail += fmt.Sprintf("; not regular files, not counted: %s", strings.Join(s.odd, ", "))
		fixes = append(fixes, "Inspect .mtix/logs file types manually (it must be a real directory, and daemon.log and daemon.log.N regular files); doctor --fix leaves these paths unchanged.")
	}
	row.Fix = strings.Join(fixes, " ")
	return row
}

// daemonLogFailureFix names the recorded cause and the runnable commands.
func daemonLogFailureFix(cause string) string {
	return fmt.Sprintf("The recorded cause: %s. Fix that cause (free disk space; ownership and mode of .mtix/logs and daemon.log; "+
		"no symlink or directory at a daemon.log path; .mtix/logs a real directory), then run: mtix daemon stop && mtix daemon start. "+
		"The next successful rotation removes .mtix/logs/daemon.log.rotation.json; once the cause is fixed you may remove it now with: "+
		"rm -- .mtix/logs/daemon.log.rotation.json. doctor --fix does not touch logs.", cause)
}

// daemonLogLowerCapFix computes runnable commands from the current values:
// the cap halved (never below the minimum, then the keep count is halved) and
// the rotated files to remove by hand.
func daemonLogLowerCapFix(maxSize int64, keep int, beyond []string) string {
	half, newKeep := maxSize/2, keep
	if half < service.MinDaemonLogMaxSize {
		half = service.MinDaemonLogMaxSize
		if newKeep > 1 {
			newKeep = (newKeep + 1) / 2
		}
	}
	fix := fmt.Sprintf("Lower the cap, then restart the daemon: mtix config set daemon.log.max_size %s && mtix config set daemon.log.keep %d && "+
		"mtix daemon stop && mtix daemon start. A restart removes rotated files numbered above daemon.log.keep; files larger than the new "+
		"max_size age out as they rotate.", formatDaemonLogSize(half), newKeep)
	remove := []string{fmt.Sprintf(".mtix/logs/%s.%d", daemonLogName, keep)}
	if len(beyond) > 0 {
		remove = remove[:0]
		for _, name := range beyond {
			remove = append(remove, ".mtix/logs/"+name)
		}
	}
	return fix + " To reclaim space now, preserve any needed records, then run: rm -- " + strings.Join(remove, " ") +
		". doctor --fix does not delete logs."
}

// formatDaemonLogSize renders bytes the way daemon.log.max_size accepts them.
func formatDaemonLogSize(n int64) string {
	switch {
	case n%(1<<30) == 0:
		return fmt.Sprintf("%dGiB", n>>30)
	case n%(1<<20) == 0:
		return fmt.Sprintf("%dMiB", n>>20)
	case n%(1<<10) == 0:
		return fmt.Sprintf("%dKiB", n>>10)
	}
	return fmt.Sprintf("%d", n)
}

// readRotationState parses the failure record; a record that cannot be read
// still counts as a failure, so the row never passes over it.
func readRotationState(path string) *daemonLogRotationState {
	st := &daemonLogRotationState{Error: "the failure record could not be read"}
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return st
	}
	f, err := os.Open(path)
	if err != nil {
		return st
	}
	body, rerr := io.ReadAll(io.LimitReader(f, 8192))
	if cerr := f.Close(); rerr != nil || cerr != nil {
		return st
	}
	var parsed daemonLogRotationState
	if json.Unmarshal(body, &parsed) != nil {
		return st
	}
	return &parsed
}
