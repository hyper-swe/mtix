// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/hyper-swe/mtix/internal/service"
)

// verifyRequest is the body of POST /api/v1/admin/verify; no id means the
// whole board.
type verifyRequest struct {
	ID string `json:"id,omitempty"`
}

// routeVerify asks the running server to verify one node, or the whole board
// for an empty id, and ends like the local command: same text, same JSON, same
// exit code (FR-14.1b, MTIX-368).
func routeVerify(route adminRoute, id string, port int) error {
	payload, err := json.Marshal(verifyRequest{ID: id})
	if err != nil {
		return fmt.Errorf("create verify request: %w", err)
	}
	url := fmt.Sprintf("http://127.0.0.1:%d%s", port, route.path)
	req, err := http.NewRequestWithContext(context.Background(), route.method, url, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("create verify request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "mtix") // the server refuses a POST without it (NFR-5.5)

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("route to server: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return verifyRouteError(resp.StatusCode, body)
	}
	report, err := readVerifyReport(id, body)
	if err != nil {
		return err
	}
	return finishVerify(report)
}

// readVerifyReport reads the server's answer for id and refuses one that has a
// field twice or as null, lacks a required field or contradicts itself, before
// anything is printed. That holds for a failure report too: it must say what
// was found.
func readVerifyReport(id string, body []byte) (*service.IntegrityReport, error) {
	var answer struct {
		service.IntegrityReport
		// These take their fields instead of the embedded ones, to tell a missing
		// field from 0 and false. A missing status is empty, which never fits.
		Total    *int  `json:"total_nodes"`
		Verified *bool `json:"verified"`
		UIDsOK   *bool `json:"uid_unique_ok"`
	}
	err := service.CheckVerifyJSON(body)
	if err == nil {
		err = json.Unmarshal(body, &answer)
	}
	if err != nil {
		return nil, fmt.Errorf("the verify report of the running mtix server cannot be used, so it proves nothing: %w; "+
			"stop the server, or restart it with this version, then run mtix verify again", err)
	}
	report := &answer.IntegrityReport
	// An older server sends neither list: it compared no hash and ignored the id,
	// so its "ok" must not be passed on as proven.
	if report.Mismatches == nil || report.NoHash == nil || report.ID != id {
		return nil, errors.New("the running mtix server is an older version that does not check content hashes; " +
			"stop it, or restart it with this version, then run mtix verify again")
	}
	complete := answer.Total != nil && answer.Verified != nil && answer.UIDsOK != nil
	if complete {
		report.TotalNodes, report.Verified, report.UIDUniqueOK = *answer.Total, *answer.Verified, *answer.UIDsOK
	}
	if !complete || !report.Consistent() {
		return nil, errors.New("the verify report of the running mtix server is incomplete or contradicts itself, so it proves nothing; " +
			"stop the server, or restart it with this version, then run mtix verify again")
	}
	return report, nil
}

// verifyRouteError turns an error answer of the server (FR-7.7) into an error.
func verifyRouteError(status int, body []byte) error {
	var answer struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &answer) == nil && answer.Error.Message != "" {
		return fmt.Errorf("server error: %s", answer.Error.Message)
	}
	return fmt.Errorf("server returned %d: %s", status, string(body))
}
