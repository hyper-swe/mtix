// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package relaygate_test

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/hyper-swe/mtix/internal/testutil/hostguard"
	"github.com/stretchr/testify/require"
)

// The CLI half of the FR-21 §11 release gate (MTIX-64.9.2): the scenarios that
// the spec says must pass through `mtix` itself drive a real binary built from
// this tree, each peer being its own project directory with its own store,
// sharing nothing with the others but the relay directory (and the key epoch
// files an operator copies out of band).

// cliPeer is one mtix project directory driven through the built binary.
type cliPeer struct {
	t    *testing.T
	bin  string
	dir  string
	id   string
	keys string
}

// cliResult is what one invocation printed and how it ended.
type cliResult struct {
	Stdout, Stderr string
	Err            error
}

// All is both streams, for assertions about a message wherever it was printed.
func (r cliResult) All() string { return r.Stdout + r.Stderr }

// mtixBuild is the one binary every CLI scenario in this package run shares.
// It is built on first use, into a directory under the TMPDIR hostguard
// isolated for the process, so hostguard removes it when the run ends.
var mtixBuild struct {
	once sync.Once
	bin  string
	err  error
}

// buildMtix returns the path of the CLI compiled from the module under test,
// building it once per package run however many tests ask. The Go environment
// hostguard recorded keeps the build cache warm.
func buildMtix(t *testing.T) string {
	t.Helper()
	mtixBuild.once.Do(func() { mtixBuild.bin, mtixBuild.err = compileMtix() })
	require.NoError(t, mtixBuild.err, "build mtix once for the package run")
	return mtixBuild.bin
}

func compileMtix() (string, error) {
	root, err := goCmd(".", "list", "-m", "-f", "{{.Dir}}")
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "mtix-bin-")
	if err != nil {
		return "", fmt.Errorf("make build directory: %w", err)
	}
	name := "mtix"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	bin := filepath.Join(dir, name)
	if _, err = goCmd(root, "build", "-o", bin, "./cmd/mtix"); err != nil {
		return "", err
	}
	return bin, nil
}

func goOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := goCmd(dir, args...)
	require.NoError(t, err)
	return out
}

func goRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", args...)
	cmd.Dir, cmd.Env = dir, hostguard.Environ()
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "go %s:\n%s", strings.Join(args, " "), out)
	return string(out)
}

// goCmd runs the go tool in dir and returns its trimmed output; a failure
// carries the tool's stderr.
func goCmd(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir, cmd.Env = dir, hostguard.Environ()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go %s: %w\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out)), nil
}

// newCLIPeer creates an initialised project with the given relay peer id.
func newCLIPeer(t *testing.T, bin, name, peerID string) *cliPeer {
	t.Helper()
	p := &cliPeer{t: t, bin: bin, dir: filepath.Join(t.TempDir(), name), id: peerID}
	require.NoError(t, os.Mkdir(p.dir, 0o700))
	p.keys = filepath.Join(p.dir, ".mtix", "relay", "keys")
	p.must("init", "TEST")
	p.must("config", "set", "sync.relay.peer_id", peerID)
	return p
}

// run executes mtix in the peer's project directory.
func (p *cliPeer) run(args ...string) cliResult {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.bin, args...)
	cmd.Dir, cmd.Env = p.dir, hostguard.Environ()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return cliResult{Stdout: stdout.String(), Stderr: stderr.String(), Err: err}
}

// must runs mtix and fails the test on a non-zero exit, returning stdout.
func (p *cliPeer) must(args ...string) string {
	p.t.Helper()
	res := p.run(args...)
	require.NoError(p.t, res.Err, "mtix %s:\n%s", strings.Join(args, " "), res.All())
	return res.Stdout
}

// child creates a task under TEST-1. A peer with a relay and no hub cannot
// number a root task, so every task after the relay is attached is a child.
func (p *cliPeer) child(title string) { p.must("create", title, "--under", "TEST-1") }

// relayDir points the peer at the shared directory.
func (p *cliPeer) relayDir(dir string) { p.must("config", "set", "sync.relay.dir", dir) }

// tick runs one relay pass and returns both streams, failing on a bad exit.
func (p *cliPeer) tick() string {
	p.t.Helper()
	res := p.run("sync", "relay", "tick")
	require.NoError(p.t, res.Err, "relay tick:\n%s", res.All())
	return res.All()
}

// installKeysFrom copies every key epoch file from another peer, the step an
// operator performs out of band (never through the relay).
func (p *cliPeer) installKeysFrom(src *cliPeer) {
	p.t.Helper()
	require.NoError(p.t, os.MkdirAll(p.keys, 0o700))
	files, err := os.ReadDir(src.keys)
	require.NoError(p.t, err)
	require.NotEmpty(p.t, files)
	for _, f := range files {
		raw, readErr := os.ReadFile(filepath.Join(src.keys, f.Name()))
		require.NoError(p.t, readErr)
		require.NoError(p.t, os.WriteFile(filepath.Join(p.keys, f.Name()), raw, 0o600))
	}
}

// dbPath is the peer's store file.
func (p *cliPeer) dbPath() string { return filepath.Join(p.dir, ".mtix", "data", "mtix.db") }

// eventIDs returns the sorted event ids in the peer's journal. No mtix
// process may be running against the store while it is read.
func (p *cliPeer) eventIDs() []string {
	p.t.Helper()
	st, err := sqlite.New(p.dbPath(), slog.New(slog.DiscardHandler))
	require.NoError(p.t, err)
	defer func() { require.NoError(p.t, st.Close()) }()
	return queryStrings(p.t, st.ReadDB(), `SELECT event_id FROM sync_events ORDER BY event_id`)
}

// titles returns the sorted titles of the peer's tasks.
func (p *cliPeer) titles() []string {
	p.t.Helper()
	st, err := sqlite.New(p.dbPath(), slog.New(slog.DiscardHandler))
	require.NoError(p.t, err)
	defer func() { require.NoError(p.t, st.Close()) }()
	return queryStrings(p.t, st.ReadDB(), `SELECT title FROM nodes WHERE deleted_at IS NULL ORDER BY title`)
}

// queryer is the read surface of a store's reader pool.
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func queryStrings(t *testing.T, db queryer, query string) []string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), query)
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()
	var out []string
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(t, rows.Err())
	sort.Strings(out)
	return out
}

// startRelay makes the first peer's project the relay's origin: one task of
// history, a relay in a fresh shared directory, one publish pass.
func startRelay(t *testing.T, bin string) (origin *cliPeer, relay string) {
	t.Helper()
	origin = newCLIPeer(t, bin, "origin", "0123456789abcdef")
	origin.must("create", "origin task")
	relay = filepath.Join(t.TempDir(), "relay")
	require.NoError(t, os.Mkdir(relay, 0o700))
	origin.must("sync", "relay", "init", relay)
	origin.relayDir(relay)
	origin.tick()
	return origin, relay
}

// joinByClone adds a peer the documented way: a snapshot exported by the
// origin, keys copied out of band, then `relay clone`.
func joinByClone(t *testing.T, bin, name, peerID string, origin *cliPeer, relay string) *cliPeer {
	t.Helper()
	origin.must("sync", "relay", "clone", "--export")
	p := newCLIPeer(t, bin, name, peerID)
	p.installKeysFrom(origin)
	p.relayDir(relay)
	p.must("sync", "relay", "clone")
	return p
}
