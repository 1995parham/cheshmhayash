package httpsrv

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v5"

	"github.com/1995parham/cheshmhayash/internal/ops/approval"
	"github.com/1995parham/cheshmhayash/internal/ops/audit"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/store"
	"github.com/1995parham/cheshmhayash/internal/ops/manifest"
)

// refusal is an HTTP status and message for a request that loadSigned
// refused.
type refusal struct {
	status int
	msg    string
}

// loadSigned validates the manifest ID, reads the manifest and checks the
// token for purpose against its current content. The manifest is read
// first because the token is bound to its digest.
func (s *Server) loadSigned(ctx context.Context, id, token string, p approval.Purpose) (*manifest.Manifest, *refusal) {
	if !store.ValidID(id) {
		return nil, &refusal{http.StatusBadRequest, "invalid manifest id"}
	}

	m, err := s.store.Get(ctx, id)
	if err != nil {
		return nil, &refusal{http.StatusNotFound, "manifest not found"}
	}

	if err := s.signer.Verify(p, id, m, token); err != nil {
		if errors.Is(err, approval.ErrExpired) || errors.Is(err, approval.ErrInvalid) {
			return nil, &refusal{http.StatusUnauthorized, err.Error()}
		}

		return nil, &refusal{http.StatusInternalServerError, err.Error()}
	}

	return m, nil
}

// checkApplied answers 410 Gone for a manifest that an approval URL has
// already applied.
func (s *Server) checkApplied(ctx context.Context, id string) *refusal {
	applied, err := s.store.Applied(ctx, id)
	if err != nil {
		return &refusal{http.StatusInternalServerError, err.Error()}
	}

	if applied {
		return &refusal{http.StatusGone, store.ErrApplied.Error()}
	}

	return nil
}

func (s *Server) refuse(c *echo.Context, kind, id string, r *refusal) error {
	ev := audit.Event{Kind: kind, Source: c.RealIP(), Error: r.msg}
	// Only a valid ID goes into the audit log, like into a response.
	if r.status != http.StatusBadRequest {
		ev.Manifest = id
	}

	_ = s.audit.Log(ev)

	return c.JSON(r.status, map[string]string{"error": r.msg})
}

func (s *Server) previewApproval(c *echo.Context) error {
	const kind = "approve.preview"

	ctx := c.Request().Context()
	id := c.Param("id")

	m, r := s.loadSigned(ctx, id, c.QueryParam("token"), approval.Approve)
	if r == nil {
		r = s.checkApplied(ctx, id)
	}

	if r != nil {
		return s.refuse(c, kind, id, r)
	}

	_ = s.audit.Log(audit.Event{
		Kind: kind, Manifest: id, Source: c.RealIP(),
		Entries: len(m.Entries),
	})

	// id has already passed store.ValidID (alphanumerics plus ._-, no
	// HTML-significant characters) and the response is text/plain, so this is
	// not exploitable; escape it anyway as defense-in-depth and to keep the
	// reflected-XSS dataflow provably sanitised at the sink.
	var body strings.Builder
	fmt.Fprintf(&body, "Confirm cleanup for manifest %s (%d entries):\n\n", html.EscapeString(id), len(m.Entries))

	for i, e := range m.Entries {
		if i >= 20 {
			fmt.Fprintf(&body, "...and %d more\n", len(m.Entries)-20)

			break
		}

		fmt.Fprintf(&body, "  %s/%s (pending=%d)\n", e.Stream, e.Consumer, e.NumPending)
	}

	body.WriteString("\nPOST the same URL to confirm. The URL works once. Re-verification\n")
	body.WriteString("runs at apply time; any consumer that's become active since the\n")
	body.WriteString("manifest was generated will be preserved automatically.\n")

	c.Response().Header().Set(echo.HeaderContentType, "text/plain; charset=utf-8")
	c.Response().WriteHeader(http.StatusOK)
	_, err := c.Response().Write([]byte(body.String()))

	return err
}

func (s *Server) doApproval(c *echo.Context) error {
	const kind = "approve.apply"

	ctx := c.Request().Context()
	id := c.Param("id")

	m, r := s.loadSigned(ctx, id, c.QueryParam("token"), approval.Approve)
	if r != nil {
		return s.refuse(c, kind, id, r)
	}

	// Claim the manifest before applying it, so two clicks on one URL
	// apply it at most once.
	if err := s.store.MarkApplied(ctx, id); err != nil {
		if errors.Is(err, store.ErrApplied) {
			return s.refuse(c, kind, id, &refusal{http.StatusGone, err.Error()})
		}

		return s.refuse(c, kind, id, &refusal{http.StatusInternalServerError, err.Error()})
	}

	// Record the start, so the audit log shows an approved apply even when
	// the process dies while it deletes.
	_ = s.audit.Log(audit.Event{
		Kind: kind + ".start", Manifest: id, Source: c.RealIP(), Entries: len(m.Entries),
	})

	// The URL is used up now, so the apply runs to its end even when the
	// person closes the page; each NATS request has its own timeout.
	ctx = context.WithoutCancel(ctx)
	result, err := applyManifest(ctx, m, s.connect, s.protect)

	// Record outcomes and how long the manifest waited for approval. Done for
	// both the success and error paths — partial applies still delete things.
	s.metrics.ObserveApply(result.Deleted, result.Preserved, result.Gone, result.Skipped, result.Failed, time.Since(m.GeneratedAt))

	// An apply that failed and deleted nothing gives the URL back, so the
	// person can retry it. An unreachable cluster is not an err: Apply
	// counts its entries as failed.
	if result.Deleted == 0 && (err != nil || result.Failed > 0) {
		if uerr := s.store.UnmarkApplied(ctx, id); uerr != nil {
			s.logf("approve %s: release applied marker: %v", id, uerr)
		}
	}

	if err != nil {
		_ = s.audit.Log(audit.Event{
			Kind: kind, Manifest: id, Source: c.RealIP(),
			Entries: len(m.Entries), Result: result.Summary(), Error: err.Error(),
		})

		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error":   err.Error(),
			"summary": result.Summary(),
		})
	}

	_ = s.audit.Log(audit.Event{
		Kind: kind, Manifest: id, Source: c.RealIP(),
		Entries: len(m.Entries), Result: result.Summary(),
	})

	return c.JSON(http.StatusOK, map[string]any{
		"id":      id,
		"summary": result.Summary(),
		"events":  result.Events,
	})
}
