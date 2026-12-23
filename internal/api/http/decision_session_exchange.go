// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"bytes"
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/hyper-swe/mtix/internal/service"
)

const (
	linkTTL     = 5 * time.Minute
	webTTL      = 12 * time.Hour
	sessionPath = "/api/v1/decisions"
)

// Mint verifies the chosen local server again before replacing the pending link.
func (s *DecisionSessions) Mint(ctx context.Context, endpoint DecisionEndpoint, id string, now time.Time) (string, error) {
	r := endpoint.record
	if !r.valid(s.key) {
		return "", errSessionStore
	}
	err := s.lockedContext(ctx, false, func(root *os.Root, _ *sessionState) error {
		return r.checkRegistration(root)
	})
	if err != nil {
		return "", err
	}
	if !r.live(ctx) || ctx.Err() != nil {
		return "", errSessionStore
	}
	return s.mintLink(r, id, now)
}

func (r instanceRecord) checkRegistration(root *os.Root) error {
	raw, err := readSessionFile(root, r.name())
	var current instanceRecord
	if err != nil || !completeRecord(raw, &current) || current != r {
		return errSessionStore
	}
	active, err := activeRegistration(root, r.name())
	if err != nil || !active {
		return errSessionStore
	}
	return nil
}

func (s *DecisionSessions) mintLink(r instanceRecord, id string, now time.Time) (string, error) {
	if !r.valid(s.key) || strings.TrimSpace(id) == "" || id == "cli" {
		return "", errSessionStore
	}
	token := randomSessionValue()
	err := s.locked(false, func(root *os.Root, state *sessionState) error {
		if checkErr := r.checkRegistration(root); checkErr != nil {
			return checkErr
		}
		state.Owner = id
		state.TokenHash = sessionHash(token)
		state.Instance = r.ID
		state.Issued = now.UTC()
		state.Expires = state.Issued.Add(linkTTL)
		return s.save(root, state)
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

type webSession struct {
	bound      *service.DecisionSession
	secretHash string
	epoch      uint64
	expires    time.Time
	deadline   time.Duration
}

func (i *decisionInstance) cookieName() string { return "mtix_dsess_" + i.record.Port }

// Call only under the store lock. Never move the observed wall clock back.
func (i *decisionInstance) observe(now time.Time) (time.Time, bool) {
	wall := now.UTC()
	if wall.Before(i.latest) {
		return wall, false
	}
	i.latest = wall
	elapsed := i.elapsed()
	for k, v := range i.sessions {
		if !wall.Before(v.expires) || elapsed >= v.deadline {
			delete(i.sessions, k)
		}
	}
	return wall, true
}

func (i *decisionInstance) exactOrigin(r *http.Request) bool {
	origin := DecisionEndpoint{i.record}.Origin()
	origins := r.Header.Values("Origin")
	return len(origins) == 1 && origins[0] == origin && "http://"+r.Host == origin
}

func exchangeToken(r *http.Request) string {
	h := r.Header
	if len(h.Values("X-Requested-With")) != 1 || h.Get("X-Requested-With") != "mtix" ||
		len(h.Values("X-Mtix-Frontend-Token")) != 0 || len(h.Values("X-Mtix-Session")) != 0 ||
		len(h.Values("Content-Type")) != 1 {
		return ""
	}
	media, _, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1025))
	if err != nil || len(raw) > 1024 {
		return ""
	}
	return decodeLink(raw)
}

func decodeLink(raw []byte) string {
	d := json.NewDecoder(bytes.NewReader(raw))
	for _, want := range []any{json.Delim('{'), "token"} {
		got, err := d.Token()
		if err != nil || got != want {
			return ""
		}
	}
	var token string
	if d.Decode(&token) != nil || !sessionValueOK(token) {
		return ""
	}
	end, err := d.Token()
	if err != nil || end != json.Delim('}') {
		return ""
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return ""
	}
	return token
}

func invalidLink() error {
	return &DecisionAPIError{Status: http.StatusUnauthorized, Code: "TOKEN_INVALID", Msg: "use a new link from mtix decisions open"}
}

func (s *Server) decisionExchange(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if err := s.requireLoopback(c); err != nil {
		s.refuseDecision(c, err)
		return
	}
	i := s.decisionInstance
	if i == nil {
		s.refuseDecision(c, invalidLink())
		return
	}
	if !i.exactOrigin(c.Request) {
		s.refuseDecision(c, &DecisionAPIError{Status: http.StatusForbidden, Code: codeOriginMismatch, Msg: "use the exact origin of the local server"})
		return
	}
	token := exchangeToken(c.Request)
	if token == "" {
		s.refuseDecision(c, invalidLink())
		return
	}
	var result *decisionDelivery
	err := i.store.lockedContext(c.Request.Context(), false, func(root *os.Root, state *sessionState) error {
		var issueErr error
		result, issueErr = i.stage(c, func() error { return s.consumeLink(c, root, state, sessionHash(token)) })
		return issueErr
	})
	if result != nil && result.Written() {
		s.deliver(c, result)
		return
	}
	if err != nil && !s.sessionWaitFailed(c, err) {
		var refusal *DecisionAPIError
		if !errors.As(err, &refusal) {
			err = invalidLink()
		}
		s.refuseDecision(c, err)
	}
}

func (s *Server) consumeLink(c *gin.Context, root *os.Root, state *sessionState, hash string) error {
	i := s.decisionInstance
	if state.Instance != i.record.ID || !hmac.Equal([]byte(hash), []byte(state.TokenHash)) {
		return invalidLink()
	}
	if _, err := s.linkTime(state); err != nil {
		return err
	}
	svc, ok := s.decisionReads.(*service.DecisionService)
	if !ok || s.decisionWrites == nil {
		return invalidLink()
	}
	bound, err := svc.BindSession(state.Owner, "web")
	if err != nil || c.Request.Context().Err() != nil {
		return invalidLink()
	}
	if markLink(root, i.store.key, hash) != nil || i.store.checkPublish("issue") != nil {
		return invalidLink()
	}
	now, err := s.linkTime(state)
	if err != nil {
		return err
	}
	if c.Request.Context().Err() != nil {
		return invalidLink()
	}
	i.issue(c, bound, state.Epoch, now)
	return nil
}

func markLink(root *os.Root, key, hash string) (err error) {
	dir, err := sessionSubdir(root, key+".consumed", true, true)
	if err != nil {
		return errSessionStore
	}
	defer func() { err = errors.Join(err, dir.Close()) }()
	file, err := sessionFile(dir, hash, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
	if err != nil {
		return errSessionStore
	}
	return errors.Join(file.Sync(), file.Close())
}

func (i *decisionInstance) issue(c *gin.Context, bound *service.DecisionSession, epoch uint64, now time.Time) {
	value := randomSessionValue() + "." + strconv.FormatUint(epoch, 10)
	secret := randomSessionValue()
	if i.sessions == nil {
		i.sessions = make(map[string]webSession)
	}
	i.sessions[sessionHash(value)] = webSession{bound: bound, secretHash: sessionHash(secret), epoch: epoch, expires: now.Add(webTTL), deadline: i.elapsed() + webTTL}
	http.SetCookie(c.Writer, &http.Cookie{Name: i.cookieName(), Value: value, Path: sessionPath, HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: int(webTTL / time.Second)})
	c.JSON(http.StatusOK, gin.H{"secret": secret})
}

// Links cross processes. A backward wall adjustment within the five-minute
// window that the server never observes can extend an unspent link.
func (s *Server) linkTime(state *sessionState) (time.Time, error) {
	now, ok := s.decisionInstance.observe(s.clock())
	if !ok || now.Before(state.Issued) || !now.Before(state.Expires) || !state.Expires.Equal(state.Issued.Add(linkTTL)) {
		return now, &DecisionAPIError{Status: http.StatusUnauthorized, Code: "TOKEN_EXPIRED", Msg: "open a new link"}
	}
	return now, nil
}
