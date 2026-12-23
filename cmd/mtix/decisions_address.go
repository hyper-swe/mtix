// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/hyper-swe/mtix/internal/service"
)

const decisionServeHint = "Could not verify a local decision server for this board. Start mtix serve here."

// Keep this local presentation data off list items and shared card resources.
type decisionShowJSON struct {
	decisionCardJSON
	URL     string `json:"url,omitempty"`
	URLHint string `json:"url_hint,omitempty"`
}

func (show decisionShowJSON) writeAddress(w io.Writer) error {
	line := show.URL
	if line == "" {
		line = show.URLHint
	}
	if _, err := fmt.Fprintln(w, line); err != nil {
		return fmt.Errorf("write decision address: %w", err)
	}
	return nil
}

func decisionShowResource(ctx context.Context, view service.DecisionView) decisionShowJSON {
	show := decisionShowJSON{decisionCardJSON: cardJSON(view), URLHint: decisionServeHint}
	if app.mtixDir == "" {
		return show
	}
	record, ok := loadServeRecord(app.mtixDir)
	if !ok {
		return show
	}
	// This board file is not authority to contact arbitrary hosts. Validate
	// before probing and use only canonical numeric addresses for the request.
	hosts := []string{record.Host}
	if strings.EqualFold(record.Host, "localhost") {
		hosts = []string{"127.0.0.1", "::1"}
	}
	ctx, cancel := context.WithTimeout(ctx, serveHealthTimeout)
	defer cancel()
	for _, host := range hosts {
		ip := net.ParseIP(host)
		if !ip.IsLoopback() {
			show.URLHint = "The recorded server is not on loopback. Start mtix serve --addr 127.0.0.1 for this board."
			return show
		}
		base := "http://" + net.JoinHostPort(ip.String(), strconv.Itoa(record.Port))
		if decisionServerReady(ctx, base, record) {
			show.URL = base + "/decisions/" + url.PathEscape(view.ID)
			show.URLHint = ""
			break
		}
	}
	return show
}

// The local folder binding rejects copied records. Comparing the launch
// identifier guards against a server mix-up, not a hostile local program.
func decisionServerReady(ctx context.Context, base string, record serveRecord) bool {
	board, boardErr := serveBoardDir(app.mtixDir)
	if boardErr != nil || board != record.BoardDir || record.InstanceID == "" || !isProcessAlive(record.PID) {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/health", nil)
	if err != nil {
		return false
	}
	// Direct request only: no proxy, credentials, redirect or decision id.
	transport := &http.Transport{DisableKeepAlives: true}
	response, err := transport.RoundTrip(req)
	if err != nil {
		return false
	}
	defer func() { _ = response.Body.Close() }()
	ids := response.Header.Values("X-Mtix-Serve-Instance")
	return response.StatusCode == http.StatusOK && len(ids) == 1 &&
		ids[0] == record.InstanceID && validServeHealth(response)
}
