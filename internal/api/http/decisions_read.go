// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/hyper-swe/mtix/internal/service"
)

// decisionViewerJSON is the list envelope's viewer (ADR-008 section 14.1).
type decisionViewerJSON struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Channel string `json:"channel"`
}

// decisionListJSON is the list envelope (section 14.1). Now is empty while
// the ETag is computed.
type decisionListJSON struct {
	Items      []decisionResource  `json:"items"`
	NextCursor string              `json:"next_cursor"`
	Now        string              `json:"now,omitempty"`
	SyncedAt   *string             `json:"synced_at,omitempty"`
	Viewer     *decisionViewerJSON `json:"viewer,omitempty"`
	Legacy     []LegacyDecision    `json:"legacy"`
	// History only (view=history); absent from every other list.
	View               string `json:"view,omitempty"`
	UnknownTimeLeftOut *int   `json:"unknown_time_left_out,omitempty"`
	AwaitingOutcome    *int   `json:"awaiting_outcome,omitempty"`
}

func viewerID(p *DecisionPrincipal) string {
	if p == nil {
		return ""
	}
	return p.ID
}

// etagMatches reports whether an If-None-Match header names etag: a list of
// entity tags (weak tags compare equal, RFC 9110 section 13.1.2) or "*".
func etagMatches(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimPrefix(strings.TrimSpace(part), "W/")
		if part == "*" || part == etag {
			return true
		}
	}
	return false
}

// respondWithETag writes body as JSON with a strong ETag: the SHA-256 of the
// serialized body with now removed (ADR-008 section 9.2). The caller passes
// a build function that serializes with or without now. A body that cannot be
// serialized is a server fault: 500 and no ETag.
func (s *Server) respondWithETag(c *gin.Context, build func(now string) any) {
	raw, err := json.Marshal(build(""))
	if err != nil {
		handleDecisionError(c, fmt.Errorf("encode decision response: %w", err))
		return
	}
	sum := sha256.Sum256(raw)
	etag := `"` + hex.EncodeToString(sum[:]) + `"`
	c.Header("ETag", etag)
	if inm := c.GetHeader("If-None-Match"); inm != "" && etagMatches(inm, etag) {
		c.Status(http.StatusNotModified)
		return
	}
	c.JSON(http.StatusOK, build(rfc3339(s.clock())))
}

// decisionShow serves GET /api/v1/decisions/{id}.
func (s *Server) decisionShow(c *gin.Context) {
	p := decisionPrincipal(c)
	v, err := s.readerFor(c).Show(c.Request.Context(), c.Param("id"), viewerID(p))
	if err != nil {
		handleDecisionError(c, err)
		return
	}
	res := s.buildDecisionResource(v)
	s.respondWithETag(c, func(now string) any {
		res.Now = now
		return res
	})
}

// checkStateFilter refuses a state that no card can have, so that a typing
// error is not answered with an empty page. Empty means no filter.
func checkStateFilter(state string) error {
	if state == "" {
		return nil
	}
	var known []string
	for _, s := range service.DecisionStates() {
		if state == string(s) {
			return nil
		}
		known = append(known, string(s))
	}
	return decisionBadBody("state must be one of " + strings.Join(known, ", "))
}

// parseDecisionQuery reads the section 9.2 list parameters. A category is free
// text chosen by the asker, so an unknown one is not an error.
func parseDecisionQuery(c *gin.Context) (service.DecisionFilter, error) {
	f := service.DecisionFilter{Addressee: c.Query("to"), State: c.Query("state"),
		Category: c.Query("category"), Key: c.Query("key"), Cursor: c.Query("cursor")}
	if err := checkStateFilter(f.State); err != nil {
		return f, err
	}
	if raw := c.Query("since"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return f, decisionBadBody("since must be an RFC 3339 time")
		}
		f.Since = t
	}
	if raw := c.Query("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return f, decisionBadBody("limit must be a non-negative integer")
		}
		f.Limit = n
	}
	err := parseHistoryQuery(c, &f)
	return f, err
}

// decisionList serves GET /api/v1/decisions.
func (s *Server) decisionList(c *gin.Context) {
	p := decisionPrincipal(c)
	if err := refuseFrontendHistory(c, p); err != nil {
		handleDecisionError(c, err)
		return
	}
	f, err := parseDecisionQuery(c)
	if err != nil {
		handleDecisionError(c, err)
		return
	}
	ctx := c.Request.Context()
	page, err := s.readerFor(c).List(ctx, viewerID(p), f)
	if err != nil {
		handleDecisionError(c, err)
		return
	}
	env := s.decisionListEnvelope(page, p, f.History)
	if s.decisionCfg.SyncedAt != nil {
		if t := s.decisionCfg.SyncedAt(ctx); t != nil {
			str := rfc3339(*t)
			env.SyncedAt = &str
		}
	}
	// History never lists plain comments: none of them is a closed decision.
	if s.decisionCfg.ReadLegacy != nil && !f.History {
		if err := s.addLegacy(c, &env, p, f); err != nil {
			handleDecisionError(c, err)
			return
		}
	} else if s.decisionCfg.Legacy != nil && !f.History {
		if l := s.decisionCfg.Legacy(ctx); l != nil {
			env.Legacy = l
		}
	}
	s.respondWithETag(c, func(now string) any {
		env.Now = now
		for i := range env.Items {
			env.Items[i].Now = now
		}
		return env
	})
}

func (s *Server) decisionListEnvelope(page service.DecisionPage, p *DecisionPrincipal, history bool) decisionListJSON {
	items := make([]decisionResource, 0, len(page.Views))
	for _, v := range page.Views {
		items = append(items, s.buildDecisionResource(v))
	}
	env := decisionListJSON{Items: items, NextCursor: page.Next, Legacy: []LegacyDecision{}}
	if history {
		env.fillHistory(page)
	}
	if p != nil {
		env.Viewer = &decisionViewerJSON{ID: p.ID, Kind: p.Kind, Channel: p.Channel}
	}
	return env
}

func (s *Server) addLegacy(c *gin.Context, env *decisionListJSON, p *DecisionPrincipal, f service.DecisionFilter) error {
	if f.Cursor != "" || f.Key != "" || f.Category != "" || f.State != "" || !f.Since.IsZero() {
		return nil
	}
	to := f.Addressee
	if p != nil {
		if p.Route == DecisionRouteFrontend || p.ID == "" || to != "" && to != p.ID {
			return nil
		}
		to = p.ID
	}
	entries, err := s.decisionCfg.ReadLegacy(c.Request.Context(), to)
	if err != nil {
		return fmt.Errorf("read legacy requests: %w", err)
	}
	if entries != nil {
		env.Legacy = entries
	}
	return nil
}
