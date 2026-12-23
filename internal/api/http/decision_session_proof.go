// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const proofPath = "/api/v1/decisions/session/proof"

type instanceRecord struct {
	ID, Board, Host, Port, Key string
	PID                        int
}

type decisionInstance struct {
	responseLimit int
	store         *DecisionSessions
	record        instanceRecord
	latest        time.Time
	elapsed       func() time.Duration
	sessions      map[string]webSession
}

// DecisionEndpoint is a verified local server. Credentials are never exported.
type DecisionEndpoint struct {
	record instanceRecord
}

// Port identifies this endpoint to the operator.
func (e DecisionEndpoint) Port() string { return e.record.Port }

// Origin is the local address used for the web page.
func (e DecisionEndpoint) Origin() string {
	return "http://" + net.JoinHostPort(e.record.Host, e.record.Port)
}

func sessionValueOK(s string) bool {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(s)
	return len(s) == 43 && err == nil && len(raw) == 32
}

func (r instanceRecord) valid(key string) bool {
	p, err := strconv.ParseUint(r.Port, 10, 16)
	return err == nil && p > 0 && strconv.FormatUint(p, 10) == r.Port && r.PID > 0 &&
		r.Board == key && sessionValueOK(r.ID) && sessionValueOK(r.Key) &&
		(r.Host == "127.0.0.1" || r.Host == "::1")
}

func (r instanceRecord) name() string { return r.Board + "." + r.ID + ".serve" }

// publishDecisionInstance registers a private discovery record before serving.
// The returned cleanup removes only this instance's record.
func (s *Server) publishDecisionInstance(store *DecisionSessions, addr net.Addr) (func() error, error) {
	local, ok := addr.(*net.TCPAddr)
	if !ok || local == nil || local.Zone != "" {
		return nil, errSessionStore
	}
	r := instanceRecord{ID: randomSessionValue(), Board: store.key, Host: local.IP.String(),
		Port: strconv.Itoa(local.Port), Key: randomSessionValue(), PID: os.Getpid()}
	if !r.valid(store.key) {
		return nil, errSessionStore
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return nil, errSessionStore
	}
	if holdErr := store.holdBoard(); holdErr != nil {
		return nil, holdErr
	}
	var held *os.File
	err = store.locked(true, func(root *os.Root, _ *sessionState) error {
		if writeErr := store.replaceSessionFile(root, r.name(), raw); writeErr != nil {
			return writeErr
		}
		var lockErr error
		held, lockErr = sessionLock(root, r.name(), false)
		return lockErr
	})
	if err != nil {
		cause := errSessionStore
		if errors.Is(err, errSessionFormat) {
			cause = errSessionFormat
		}
		if errors.Is(err, errSessionBusy) {
			cause = errSessionBusy
		}
		return nil, errors.Join(cause, store.stopInstance("", held))
	}
	started := time.Now()
	s.decisionInstance = &decisionInstance{store: store, record: r, elapsed: func() time.Duration { return time.Since(started) }}
	return func() error { return store.stopInstance(r.name(), held) }, nil
}

// Check the registration while holding the board lock.
func activeRegistration(root *os.Root, name string) (bool, error) {
	lock, err := sessionLock(root, name, false)
	if errors.Is(err, errSessionBusy) {
		return true, nil
	}
	if err != nil {
		return false, errSessionStore
	}
	if errors.Join(root.Remove(name), lock.Close()) != nil {
		return false, errSessionStore
	}
	return false, nil
}

// Discover checks each candidate without holding the state lock during I/O.
func (s *DecisionSessions) Discover(ctx context.Context) ([]DecisionEndpoint, []string, error) {
	return s.DiscoverPort(ctx, "")
}

// DiscoverPort checks only the selected port, or all ports if none was selected.
func (s *DecisionSessions) DiscoverPort(ctx context.Context, port string) ([]DecisionEndpoint, []string, error) {
	var candidates []instanceRecord
	err := s.lockedContext(ctx, true, func(root *os.Root, _ *sessionState) error {
		entries, err := fs.ReadDir(root.FS(), ".")
		if err != nil {
			return errSessionStore
		}
		for _, entry := range entries {
			name := entry.Name()
			if !strings.HasPrefix(name, s.key+".") || !strings.HasSuffix(name, ".serve") {
				continue
			}
			raw, readErr := readSessionFile(root, name)
			var r instanceRecord
			if readErr != nil {
				return errSessionStore
			}
			if !completeRecord(raw, &r) || !r.valid(s.key) || r.name() != name {
				return errSessionFormat
			}
			if port != "" && r.Port != port {
				continue
			}
			active, checkErr := activeRegistration(root, name)
			if checkErr != nil {
				return checkErr
			}
			if active {
				candidates = append(candidates, r)
			}
		}
		return nil
	})
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if err != nil {
		return nil, nil, err
	}
	var live []DecisionEndpoint
	var stale []string
	for _, r := range candidates {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if r.live(ctx) {
			live = append(live, DecisionEndpoint{r})
		} else {
			stale = append(stale, r.Port)
		}
	}
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	return live, stale, nil
}

func (r instanceRecord) proof(nonce string) string {
	key, err := base64.RawURLEncoding.DecodeString(r.Key)
	if err != nil {
		return ""
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(strings.Join([]string{nonce, r.ID, r.Board, r.Host, r.Port}, "\x00")))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (r instanceRecord) live(ctx context.Context) bool {
	if !r.valid(r.Board) {
		return false
	}
	client := &http.Client{
		Timeout:       2 * time.Second,
		Transport:     &http.Transport{DisableKeepAlives: true, MaxResponseHeaderBytes: 8192},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	nonce := randomSessionValue()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, (DecisionEndpoint{r}).Origin()+proofPath, nil)
	if err != nil {
		return false
	}
	req.Header.Set("X-Requested-With", "mtix")
	req.Header.Set("X-Mtix-Nonce", nonce)
	res, err := client.Do(req)
	if err != nil {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 44))
	err = errors.Join(err, res.Body.Close())
	return err == nil && res.StatusCode == http.StatusOK && hmac.Equal(data, []byte(r.proof(nonce)))
}

func (s *Server) decisionProof(c *gin.Context) {
	instance := s.decisionInstance
	nonces := c.Request.Header.Values("X-Mtix-Nonce")
	local, ok := c.Request.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	if instance == nil || instance.store.closing.Load() || s.requireLoopback(c) != nil || len(nonces) != 1 || !sessionValueOK(nonces[0]) ||
		!ok || local == nil || local.String() != c.Request.Host || len(c.Request.Header.Values("Origin")) != 0 ||
		c.Request.Header.Get("X-Requested-With") != "mtix" ||
		c.Request.Host != net.JoinHostPort(instance.record.Host, instance.record.Port) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "text/plain", []byte(instance.record.proof(nonces[0])))
}
