// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"
	"os"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/oplocal"
	"github.com/hyper-swe/mtix/internal/procinfo"
)

// maxEvidenceAncestors bounds the process walk recorded as evidence.
const maxEvidenceAncestors = 8

// decisionEnv is everything a decision command reads from the process: the
// terminal check, the environment and the evidence sources. Tests inject it
// through appContext.decisionEnv; the zero value of that field means the real
// process (ADR-008 section 5.2).
type decisionEnv struct {
	promptTTY  func(io.Writer) bool
	isTTY      func() bool // stdin and stdout are both terminals
	environ    func() []string
	ancestors  func() []string
	ttySession func() *int64 // nil = no controlling terminal
	now        func() time.Time
	width      func() int // terminal columns; nil = read the terminal, then COLUMNS
}

// currentDecisionEnv returns the injected environment or the real process.
func currentDecisionEnv() decisionEnv {
	if app.decisionEnv != nil {
		return *app.decisionEnv
	}
	return decisionEnv{
		promptTTY: func(w io.Writer) bool {
			f, ok := w.(*os.File)
			return ok && oplocal.OperatorTerminal(f)
		},
		isTTY: func() bool {
			return oplocal.OperatorTerminal(os.Stdin) && oplocal.OperatorTerminal(os.Stdout)
		},
		environ:    os.Environ,
		ancestors:  processAncestorNames,
		ttySession: terminalSession,
		now:        utcNow,
	}
}

// human reports whether this process may answer as a person: a terminal on
// stdin and stdout and no harness session marker (ADR-008 section 5.2). The
// marker names found are returned for the refusal text. No flag changes it.
func (e decisionEnv) human() (ok bool, markers []string) {
	markers = oplocal.HarnessSessionMarkers(e.environ())
	return e.isTTY() && len(markers) == 0, markers
}

// evidence captures the declared terminal evidence of an answer: ancestor
// process names, the terminal session id and the marker names that were unset.
func (e decisionEnv) evidence() model.DecisionEvidence {
	return model.DecisionEvidence{
		Ancestors:    e.ancestors(),
		TTYSession:   e.ttySession(),
		MarkersUnset: oplocal.HarnessMarkersUnset(e.environ()),
	}
}

// processAncestorNames lists the names of this process's ancestors, nearest
// first. A platform that cannot read the process table records none.
func processAncestorNames() []string {
	var names []string
	pid := os.Getppid()
	for depth := 0; pid > 1 && depth < maxEvidenceAncestors; depth++ {
		p, err := procinfo.Info(pid)
		if err != nil {
			break
		}
		names = append(names, p.Name)
		pid = p.PPID
	}
	return names
}
