// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"bytes"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/hyper-swe/mtix/internal/service"
)

// Decision mutations render one JSON result. Do not let delivery to a
// slow client delay another operator action or a local revocation.
type decisionDelivery struct {
	gin.ResponseWriter
	headers        http.Header
	body           bytes.Buffer
	status, limit  int
	overflow, hint bool
	receipt        *service.DecisionResult
}

func (d *decisionDelivery) Header() http.Header               { return d.headers }
func (d *decisionDelivery) WriteHeader(status int)            { d.status = status }
func (d *decisionDelivery) WriteHeaderNow()                   {}
func (d *decisionDelivery) Flush()                            {}
func (d *decisionDelivery) Status() int                       { return d.status }
func (d *decisionDelivery) Written() bool                     { return d.status != 0 }
func (d *decisionDelivery) Size() int                         { return d.body.Len() }
func (d *decisionDelivery) WriteString(v string) (int, error) { return d.Write([]byte(v)) }
func (d *decisionDelivery) Write(v []byte) (int, error) {
	if d.status == 0 {
		d.status = http.StatusOK
	}
	if d.overflow || len(v) > d.limit-d.body.Len() {
		d.overflow = true
		return len(v), nil
	}
	return d.body.Write(v)
}

func (i *decisionInstance) stage(c *gin.Context, run func() error) (*decisionDelivery, error) {
	limit := i.responseLimit
	if limit <= 0 {
		limit = 4 << 20
	}
	d := &decisionDelivery{ResponseWriter: c.Writer, headers: make(http.Header), limit: limit}
	c.Writer = d
	defer func() { c.Writer = d.ResponseWriter }()
	return d, run()
}

func (s *Server) deliver(c *gin.Context, d *decisionDelivery) {
	if d.hint {
		s.decisionHint(c)
	}
	if d.overflow {
		if d.receipt != nil {
			savedAnswerNotice(c, *d.receipt)
			return
		}
		writeDecisionError(c, 500, "INTERNAL_ERROR", "response too large", "refresh the page")
		return
	}
	for name, values := range d.headers {
		c.Writer.Header()[name] = values
	}
	c.Data(d.status, "application/json; charset=utf-8", d.body.Bytes())
}

func (s *Server) sessionWaitFailed(c *gin.Context, err error) bool {
	if !errors.Is(err, errSessionBusy) {
		return false
	}
	msg := "This attempt did not write. Check the card; retry the same answer with the same request key."
	if isReadMethod(c.Request.Method) {
		msg = "The session store is busy. Retry this read."
	}
	if c.FullPath() == sessionPath+"/session" {
		msg = "This attempt did not issue a session. Try again."
	}
	c.Header("Retry-After", decisionBusyRetryAfter)
	writeDecisionError(c, http.StatusServiceUnavailable, string(codeDecisionBusy), msg, "try again")
	return true
}

// ErrDecisionCleanupPending means retirement continues after stop returns.
var ErrDecisionCleanupPending = errors.New("decision registration cleanup pending")

// Decision endpoints return a single response. Charge body transfer and
// delivery separately, never the time spent saving the answer.
func decisionTransport(next http.Handler, limit time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isDecisionsPath(r.URL.Path) {
			if r.Body != nil && r.Body != http.NoBody {
				_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(limit))
			}
			w = &decisionSender{ResponseWriter: w, limit: limit}
		}
		next.ServeHTTP(w, r)
	})
}

type decisionSender struct {
	http.ResponseWriter
	limit   time.Duration
	started bool
}

func (w *decisionSender) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *decisionSender) begin() {
	if !w.started {
		w.started = true
		_ = http.NewResponseController(w.ResponseWriter).SetWriteDeadline(time.Now().Add(w.limit))
	}
}

func (w *decisionSender) WriteHeader(status int) {
	w.begin()
	w.ResponseWriter.WriteHeader(status)
}

func (w *decisionSender) Write(p []byte) (int, error) {
	w.begin()
	return w.ResponseWriter.Write(p)
}

func (w *decisionSender) Flush() {
	w.begin()
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}
