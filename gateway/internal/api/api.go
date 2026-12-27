// Package api serves the gateway's /v1 HTTP API.
package api

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/shivemn/piegen/gateway/internal/approvals"
	"github.com/shivemn/piegen/gateway/internal/auth"
	"github.com/shivemn/piegen/gateway/internal/demo"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/mandates"
	"github.com/shivemn/piegen/gateway/internal/pipeline"
	"github.com/shivemn/piegen/gateway/internal/push"
	"github.com/shivemn/piegen/gateway/internal/receipt"
	"github.com/shivemn/piegen/gateway/internal/reversal"
	"github.com/shivemn/piegen/gateway/internal/stepup"
	"github.com/shivemn/piegen/gateway/internal/store"
	"github.com/shivemn/piegen/gateway/internal/stream"
	"github.com/shivemn/piegen/gateway/internal/tracing"
	"github.com/shivemn/piegen/gateway/internal/webpush"
)

// Deps are the services behind the API.
type Deps struct {
	Verifier *auth.Verifier
	Mandates *mandates.Service
	Intents  *intents.Service
	Decider  Decider   // optional: without it, payments stay "received"
	Payments Submitter // optional: without it, authorised payments wait for the reconciler
	// RailWebhook receives the rail's signed payment events. It is checked
	// by its own HMAC signature, not by request signing.
	RailWebhook http.Handler
	// RazorpayWebhook receives Razorpay's signed events (the Razorpay rail).
	RazorpayWebhook http.Handler
	Approvals       *approvals.Service // optional: the user's approval inbox
	PINs            *stepup.Service    // optional: lets users set the step-up PIN
	Agents          AgentAdmin         // optional: lets users reinstate a suspended agent
	Reversals       *reversal.Service  // optional: undo and the kill switch
	// Users, if set, answers GET /v1/users/me (the dashboard's sign-in check).
	Users interface {
		Name(ctx context.Context, userID string) (string, error)
	}
	// Lists, if set, serve the dashboard's lists of mandates, agents and payments.
	Lists Lists
	// Stream, if set, serves GET /v1/stream: the user's events, live.
	Stream *stream.Hub
	// DashboardOrigins may call the API from a browser (CORS), e.g.
	// https://piegen.pages.dev. Empty: no cross-origin access.
	DashboardOrigins []string
	Push             *push.Service   // optional: approval requests by web push
	PushKey          []byte          // the VAPID public key browsers subscribe with
	Receipts         *receipt.Signer // optional: signs receipts
	Ledger           Ledger          // optional: receipts' ledger rows and /v1/ledger/verify
	// AgentMandates and Budgets, both optional, let an agent read its own
	// mandates and what is left of them.
	AgentMandates AgentMandates
	Budgets       Budgets
	Log           *slog.Logger
	Metrics       *Metrics      // optional
	Demo          *demo.Service // the public demo; nil unless PIEGEN_DEMO=on
}

// Ledger reads the hash-chained ledger.
type Ledger interface {
	Rows(ctx context.Context, intentID string) ([]domain.LedgerEntry, error)
	Verify(ctx context.Context) (store.LedgerStatus, error)
}

// AgentAdmin reinstates suspended agents and clears their approval count.
type AgentAdmin interface {
	Reinstate(ctx context.Context, userID, agentID string) (bool, error)
	ResetFatigue(ctx context.Context, agentID string) error
}

// Lists reads what a user owns, for the dashboard.
type Lists interface {
	MandatesFor(ctx context.Context, userID string) ([]domain.Mandate, error)
	AgentsFor(ctx context.Context, userID string) ([]domain.Agent, error)
	PaymentsUnder(ctx context.Context, userID, mandateID string, limit int) ([]intents.Record, error)
	PlansUnder(ctx context.Context, userID, mandateID string) (map[string]domain.ReversalPlan, error)
	IntentFor(ctx context.Context, userID, intentID string) (intents.Record, error)
	LedgerFor(ctx context.Context, userID string, before int64, limit int) ([]store.LedgerRow, error)
}

// AgentMandates reads mandates for the agent they were granted to.
type AgentMandates interface {
	ForAgent(ctx context.Context, agentID string) ([]domain.Mandate, error)
	Latest(ctx context.Context, id string) (domain.Mandate, error)
}

// Budgets reads a mandate's spent and held money.
type Budgets interface {
	State(ctx context.Context, mandateID string) (spent, held domain.Money, err error)
}

// Submitter sends authorised payments to the rail.
type Submitter interface {
	Submit(ctx context.Context, rec intents.Record) (intents.Record, error)
}

// Decider is the decision pipeline.
type Decider interface {
	Decide(ctx context.Context, rec intents.Record) (pipeline.Result, error)
	Decision(ctx context.Context, intentID string) (domain.Decision, error)
}

// Handler returns the /v1 routes. Every route requires a signed request.
//
//	POST /v1/mandates/preview         user  bytes to sign for these terms
//	POST /v1/mandates                 user  create v1 (signed)
//	GET  /v1/mandates/{id}            user  latest version
//	POST /v1/mandates/{id}/versions   user  replace with a new signed version
//	POST /v1/mandates/{id}/revoke     user  end the active version
//	POST /v1/intents                  agent start a payment and get the decision (201, or 200 for a retry)
//	GET  /v1/intents/{id}             agent a payment's state and decision
//	GET  /v1/intents/{id}/receipt     agent a signed receipt for the payment
//	GET  /v1/agents/me/mandates       agent the agent's usable mandates and their limits
//	GET  /v1/mandates/{id}/budget     agent spent, held and remaining on one of its mandates
//	GET  /v1/approvals                user  payments waiting for this user
//	GET  /v1/approvals/{id}           user  one approval, with the decision's reasons
//	POST /v1/approvals/{id}/approve   user  let it go ahead (sent to the rail); {"pin"} for step-up
//	POST /v1/approvals/{id}/deny      user  refuse it (hold released)
//	POST /v1/users/me/pin             user  set the step-up PIN ({"pin"}, plus {"current_pin"} to change it)
//	POST /v1/agents/{id}/reinstate    user  make a suspended agent active again
//	GET  /v1/users/me                 user  who the signed-in user is
//	GET  /v1/mandates                 user  the user's mandates (latest versions) with what is left of each
//	GET  /v1/agents                   user  the user's agents
//	GET  /v1/mandates/{id}/payments   user  payments under one of the user's mandates, oldest first
//	GET  /v1/stream                   user  the user's events as Server-Sent Events (Last-Event-ID resumes)
//	POST /v1/intents/{id}/undo        user  refund a settled payment (200 reversed, 202 still reversing)
//	POST /v1/agents/{id}/contain      user  kill switch: revoke, cancel approvals, reverse payments
//	POST /v1/push/pairings            user  a one-time link that subscribes a browser to approval requests
//	GET  /v1/push/key                 open  the VAPID public key for PushManager.subscribe
//	POST /v1/push/subscriptions       code  save a browser's subscription (pairing code in the body)
//	GET  /v1/approval-links/{id}      token what a notification's link would decide (token not used up)
//	POST /v1/approval-links/{id}/approve|deny  token  decide; the token works once
//	GET  /v1/receipts/key             open  the public key receipts are signed with
//	GET  /v1/ledger/verify            open  recompute the ledger's hash chain
//	POST /v1/rail/webhooks            rail  payment results (HMAC-signed by the rail)
func Handler(d Deps) http.Handler {
	mux := http.NewServeMux()
	user := func(h http.HandlerFunc) http.Handler { return d.Verifier.Require(auth.KindUser, h) }
	agent := func(h http.HandlerFunc) http.Handler { return d.Verifier.Require(auth.KindAgent, h) }

	mux.Handle("POST /v1/intents", agent(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.FromContext(r.Context())
		var req intents.Request
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := decodeOne(dec, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, errBody("bad_request", "body is not a valid payment request"))
			return
		}
		rec, created, err := d.Intents.Create(r.Context(), p.ID, req)
		if err != nil {
			writeErr(w, err)
			return
		}
		status := http.StatusCreated
		if !created {
			status = http.StatusOK
			w.Header().Set("Idempotent-Replay", "true")
		}
		out := intentToJSON(rec)
		if span := tracing.FromContext(r.Context()); span != nil {
			span.Set("piegen.intent_id", rec.ID)
			span.Set("piegen.agent_id", rec.AgentID)
			span.Set("piegen.amount_paise", int64(rec.Amount))
		}
		if d.Decider != nil {
			// A retry of a payment that couldn't be decided runs the checks again.
			t0 := time.Now()
			dctx, dspan := tracing.Child(r.Context(), "decide", tracing.Internal)
			res, err := d.Decider.Decide(dctx, rec)
			if err == nil && res.Fresh {
				for _, st := range res.Spans {
					_, s := tracing.ChildAt(dctx, st.Name, tracing.Internal, st.Start)
					s.EndAt(st.Start.Add(st.Dur))
				}
				dspan.Set("piegen.verdict", string(res.Decision.Verdict))
				dspan.Set("piegen.reasons", strings.Join(reasonStrings(res.Decision.Reasons), ","))
				d.Metrics.decided(string(res.Decision.Verdict), time.Since(t0))
			}
			dspan.Fail(err)
			dspan.End()
			if err != nil {
				d.log().Error("decision failed", "intent", rec.ID, "err", err)
				w.Header().Set("Retry-After", "1")
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{
					"error": "decision_unavailable", "intent_id": rec.ID,
					"message": "the payment was recorded but not decided; no money moved. Retry with the same idempotency key.",
				})
				return
			}
			if res.Fresh {
				w.Header().Set("Server-Timing", serverTiming(res.Spans))
			}
			rec = res.Record
			out = intentToJSON(rec)
			out.Decision = decisionToJSON(res.Decision)
			if res.Fresh && d.Push != nil {
				// Ask or alert the user without making the agent wait for push services.
				go func(rec intents.Record, dec domain.Decision) {
					ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Second)
					defer cancel()
					if err := d.Push.AfterDecision(ctx, rec, dec); err != nil {
						d.log().Warn("push after decision failed", "intent", rec.ID, "err", err)
					}
				}(rec, res.Decision)
			}
		}
		if d.Payments != nil && rec.State == domain.StateAuthorised {
			// Send it now; if the rail is slow or down the payment waits in
			// "submitted" and the reconciler finishes the job.
			sent, err := d.Payments.Submit(r.Context(), rec)
			if err != nil {
				d.log().Warn("submit to rail failed; the reconciler will retry", "intent", rec.ID, "err", err)
			}
			dec := out.Decision
			out = intentToJSON(sent)
			out.Decision = dec
		}
		writeJSON(w, status, out)
	}))

	mux.Handle("GET /v1/intents/{id}", agent(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.FromContext(r.Context())
		rec, err := d.Intents.Get(r.Context(), p.ID, r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		out := intentToJSON(rec)
		if d.Decider != nil {
			dec, err := d.Decider.Decision(r.Context(), rec.ID)
			switch {
			case err == nil:
				out.Decision = decisionToJSON(dec)
			case !errors.Is(err, pipeline.ErrNoDecision):
				writeErr(w, err)
				return
			}
		}
		writeJSON(w, http.StatusOK, out)
	}))

	if d.RailWebhook != nil {
		mux.Handle("POST /v1/rail/webhooks", d.RailWebhook)
	}
	if d.RazorpayWebhook != nil {
		mux.Handle("POST /v1/rail/razorpay/webhooks", d.RazorpayWebhook)
	}
	if d.AgentMandates != nil {
		mux.Handle("GET /v1/agents/me/mandates", agent(func(w http.ResponseWriter, r *http.Request) {
			p, _ := auth.FromContext(r.Context())
			all, err := d.AgentMandates.ForAgent(r.Context(), p.ID)
			if err != nil {
				writeErr(w, err)
				return
			}
			out := []MandateJSON{}
			now := time.Now()
			for _, m := range all {
				if m.Usable(now) {
					j := toJSON(m)
					j.Signature, j.UserID = "", ""
					out = append(out, j)
				}
			}
			writeJSON(w, http.StatusOK, map[string]any{"mandates": out})
		}))
	}
	if d.AgentMandates != nil && d.Budgets != nil {
		mux.Handle("GET /v1/mandates/{id}/budget", agent(func(w http.ResponseWriter, r *http.Request) {
			p, _ := auth.FromContext(r.Context())
			m, err := d.AgentMandates.Latest(r.Context(), r.PathValue("id"))
			if err == nil && m.AgentID != p.ID {
				err = mandates.ErrNotFound // another agent's mandate is none of its business
			}
			if err != nil {
				writeErr(w, err)
				return
			}
			spent, held, err := d.Budgets.State(r.Context(), m.ID)
			if err != nil {
				writeErr(w, err)
				return
			}
			writeJSON(w, http.StatusOK, BudgetJSON{
				MandateID: m.ID, Version: m.Version, Status: string(m.Status), Usable: m.Usable(time.Now()),
				TotalCapPaise: int64(m.TotalCap), SpentPaise: int64(spent), HeldPaise: int64(held),
				RemainingPaise: max(0, int64(m.TotalCap-spent-held)), PerTxnCapPaise: int64(m.PerTxnCap),
				ApprovalThresholdPaise: int64(m.ApprovalThreshold), ValidUntil: m.ValidUntil.UTC(),
			})
		}))
	}
	if d.Receipts != nil && d.Ledger != nil {
		mux.Handle("GET /v1/intents/{id}/receipt", agent(func(w http.ResponseWriter, r *http.Request) {
			p, _ := auth.FromContext(r.Context())
			rec, err := d.Intents.Get(r.Context(), p.ID, r.PathValue("id"))
			if err != nil {
				writeErr(w, err)
				return
			}
			signed, err := d.receiptFor(r.Context(), rec)
			if err != nil {
				writeErr(w, err)
				return
			}
			writeJSON(w, http.StatusOK, signed)
		}))
		mux.HandleFunc("GET /v1/receipts/key", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "public, max-age=300")
			writeJSON(w, http.StatusOK, map[string]string{
				"key_id": d.Receipts.KeyID(), "algorithm": "ed25519",
				"public_key": base64.StdEncoding.EncodeToString(d.Receipts.Public()),
			})
		})
	}
	if d.Approvals != nil {
		mux.Handle("GET /v1/approvals", user(func(w http.ResponseWriter, r *http.Request) {
			p, _ := auth.FromContext(r.Context())
			vs, err := d.Approvals.Store.Pending(r.Context(), p.ID, time.Now())
			if err != nil {
				writeErr(w, err)
				return
			}
			out := make([]ApprovalJSON, 0, len(vs))
			for _, v := range vs {
				out = append(out, approvalToJSON(v))
			}
			writeJSON(w, http.StatusOK, map[string]any{"approvals": out})
		}))
		mux.Handle("GET /v1/approvals/{id}", user(func(w http.ResponseWriter, r *http.Request) {
			p, _ := auth.FromContext(r.Context())
			v, err := d.Approvals.Store.Get(r.Context(), p.ID, r.PathValue("id"))
			if err != nil {
				writeErr(w, err)
				return
			}
			writeJSON(w, http.StatusOK, approvalToJSON(v))
		}))
		decide := func(approve bool) http.Handler {
			return user(func(w http.ResponseWriter, r *http.Request) {
				p, _ := auth.FromContext(r.Context())
				var rec intents.Record
				var err error
				if approve {
					pin, ok := pinFrom(w, r)
					if !ok {
						return
					}
					rec, err = d.Approvals.Approve(r.Context(), p.ID, r.PathValue("id"), approvals.ViaInbox, pin)
				} else {
					rec, err = d.Approvals.Deny(r.Context(), p.ID, r.PathValue("id"), approvals.ViaInbox)
				}
				if err != nil {
					writeErr(w, err)
					return
				}
				writeJSON(w, http.StatusOK, intentToJSON(rec))
			})
		}
		mux.Handle("POST /v1/approvals/{id}/approve", decide(true))
		mux.Handle("POST /v1/approvals/{id}/deny", decide(false))
	}
	if d.Approvals != nil {
		token := func(r *http.Request) string { return r.Header.Get("Piegen-Approval-Token") }
		mux.HandleFunc("GET /v1/approval-links/{id}", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			v, err := d.Approvals.ViewWithToken(r.Context(), r.PathValue("id"), token(r))
			if err != nil {
				writeErr(w, err)
				return
			}
			writeJSON(w, http.StatusOK, approvalToJSON(v))
		})
		link := func(approve bool) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				var rec intents.Record
				var err error
				if approve {
					pin, ok := pinFrom(w, r)
					if !ok {
						return
					}
					rec, err = d.Approvals.ApproveWithToken(r.Context(), r.PathValue("id"), token(r), pin)
				} else {
					rec, err = d.Approvals.DenyWithToken(r.Context(), r.PathValue("id"), token(r))
				}
				if err != nil {
					writeErr(w, err)
					return
				}
				writeJSON(w, http.StatusOK, intentToJSON(rec))
			}
		}
		mux.HandleFunc("POST /v1/approval-links/{id}/approve", link(true))
		mux.HandleFunc("POST /v1/approval-links/{id}/deny", link(false))
	}
	if d.Agents != nil {
		mux.Handle("POST /v1/agents/{id}/reinstate", user(func(w http.ResponseWriter, r *http.Request) {
			p, _ := auth.FromContext(r.Context())
			id := r.PathValue("id")
			ok, err := d.Agents.Reinstate(r.Context(), p.ID, id)
			if err != nil {
				writeErr(w, err)
				return
			}
			if !ok {
				writeJSON(w, http.StatusConflict, errBody("not_suspended", "no suspended agent of yours with that id"))
				return
			}
			if err := d.Agents.ResetFatigue(r.Context(), id); err != nil {
				d.log().Warn("fatigue count not reset", "agent", id, "err", err)
			}
			writeJSON(w, http.StatusOK, map[string]string{"agent_id": id, "status": "active"})
		}))
	}
	if d.Reversals != nil {
		mux.Handle("POST /v1/intents/{id}/undo", user(func(w http.ResponseWriter, r *http.Request) {
			p, _ := auth.FromContext(r.Context())
			job, err := d.Reversals.Undo(r.Context(), p.ID, r.PathValue("id"))
			if err != nil {
				writeErr(w, err)
				return
			}
			out := reversalToJSON(job)
			switch job.Plan.Status {
			case domain.ReversalDone:
				writeJSON(w, http.StatusOK, out)
			case domain.ReversalFailed:
				writeJSON(w, http.StatusBadGateway, map[string]any{"error": "refund_failed",
					"message": "the refund failed; try again, or ask the payee", "reversal": out})
			default: // executing, or planned for a retry
				writeJSON(w, http.StatusAccepted, out)
			}
		}))
		mux.Handle("POST /v1/agents/{id}/contain", user(func(w http.ResponseWriter, r *http.Request) {
			p, _ := auth.FromContext(r.Context())
			sum, err := d.Reversals.Contain(r.Context(), p.ID, r.PathValue("id"))
			if err != nil {
				writeErr(w, err)
				return
			}
			writeJSON(w, http.StatusOK, sum)
		}))
	}
	if d.Lists != nil {
		mux.Handle("GET /v1/mandates", user(func(w http.ResponseWriter, r *http.Request) {
			p, _ := auth.FromContext(r.Context())
			ms, err := d.Lists.MandatesFor(r.Context(), p.ID)
			if err != nil {
				writeErr(w, err)
				return
			}
			out := []MandateSummary{}
			now := time.Now()
			for _, m := range ms {
				j := MandateSummary{MandateJSON: toJSON(m), Usable: m.Usable(now)}
				j.Signature = ""
				if d.Budgets != nil {
					spent, held, err := d.Budgets.State(r.Context(), m.ID)
					if err == nil {
						j.SpentPaise, j.HeldPaise = int64(spent), int64(held)
						j.RemainingPaise = max(0, int64(m.TotalCap-spent-held))
					}
				}
				out = append(out, j)
			}
			writeJSON(w, http.StatusOK, map[string]any{"mandates": out})
		}))
		mux.Handle("GET /v1/agents", user(func(w http.ResponseWriter, r *http.Request) {
			p, _ := auth.FromContext(r.Context())
			as, err := d.Lists.AgentsFor(r.Context(), p.ID)
			if err != nil {
				writeErr(w, err)
				return
			}
			out := []AgentJSON{}
			for _, a := range as {
				out = append(out, AgentJSON{ID: a.ID, Name: a.Name, Status: string(a.Status), CreatedAt: a.CreatedAt.UTC(),
					PublicKey: base64.StdEncoding.EncodeToString(a.PublicKey)})
			}
			writeJSON(w, http.StatusOK, map[string]any{"agents": out})
		}))
		mux.Handle("GET /v1/ledger", user(func(w http.ResponseWriter, r *http.Request) {
			p, _ := auth.FromContext(r.Context())
			before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			if limit <= 0 || limit > 200 {
				limit = 50
			}
			rows, err := d.Lists.LedgerFor(r.Context(), p.ID, max(before, 0), limit)
			if err != nil {
				writeErr(w, err)
				return
			}
			out := []LedgerRowJSON{}
			for _, x := range rows {
				out = append(out, LedgerRowJSON{Seq: x.Seq, IntentID: x.IntentID, Event: string(x.Event), AgentID: x.AgentID,
					PayeeVPA: x.PayeeVPA, AmountPaise: int64(x.Amount), PayloadHash: hex.EncodeToString(x.PayloadHash[:]),
					PrevHash: hex.EncodeToString(x.PrevHash[:]), Hash: hex.EncodeToString(x.Hash[:]), CreatedAt: x.CreatedAt.UTC(),
					HashOK: x.HashOK, LinkOK: x.LinkOK})
			}
			writeJSON(w, http.StatusOK, map[string]any{"rows": out})
		}))
		if d.Receipts != nil && d.Ledger != nil {
			// The same signed receipt an agent gets, for the user who owns the payment.
			mux.Handle("GET /v1/payments/{id}/receipt", user(func(w http.ResponseWriter, r *http.Request) {
				p, _ := auth.FromContext(r.Context())
				rec, err := d.Lists.IntentFor(r.Context(), p.ID, r.PathValue("id"))
				if err != nil {
					writeErr(w, err)
					return
				}
				signed, err := d.receiptFor(r.Context(), rec)
				if err != nil {
					writeErr(w, err)
					return
				}
				writeJSON(w, http.StatusOK, signed)
			}))
		}
		mux.Handle("GET /v1/mandates/{id}/payments", user(func(w http.ResponseWriter, r *http.Request) {
			p, _ := auth.FromContext(r.Context())
			recs, err := d.Lists.PaymentsUnder(r.Context(), p.ID, r.PathValue("id"), 500)
			if err != nil {
				writeErr(w, err)
				return
			}
			plans, err := d.Lists.PlansUnder(r.Context(), p.ID, r.PathValue("id"))
			if err != nil {
				writeErr(w, err)
				return
			}
			now := time.Now()
			out := []PaymentJSON{}
			for _, rec := range recs {
				pj := PaymentJSON{IntentJSON: intentToJSON(rec)}
				if plan, ok := plans[rec.ID]; ok {
					pj.Undo = &UndoJSON{Kind: string(plan.Kind), Status: string(plan.Status),
						Possible: rec.State == domain.StateSettled && plan.CanUndo(now)}
					if !plan.ReversibleUntil.IsZero() {
						t := plan.ReversibleUntil.UTC()
						pj.Undo.ReversibleUntil = &t
					}
				}
				out = append(out, pj)
			}
			writeJSON(w, http.StatusOK, map[string]any{"payments": out})
		}))
	}
	if d.Stream != nil {
		mux.Handle("GET /v1/stream", user(func(w http.ResponseWriter, r *http.Request) {
			p, _ := auth.FromContext(r.Context())
			d.Stream.Serve(w, r, p.ID)
		}))
	}
	if d.Users != nil {
		mux.Handle("GET /v1/users/me", user(func(w http.ResponseWriter, r *http.Request) {
			p, _ := auth.FromContext(r.Context())
			name, err := d.Users.Name(r.Context(), p.ID)
			if err != nil {
				writeErr(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"id": p.ID, "name": name})
		}))
	}
	if d.PINs != nil {
		mux.Handle("POST /v1/users/me/pin", user(func(w http.ResponseWriter, r *http.Request) {
			p, _ := auth.FromContext(r.Context())
			var body struct {
				PIN     string `json:"pin"`
				Current string `json:"current_pin"`
			}
			if err := decodeOne(json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)), &body); err != nil {
				writeJSON(w, http.StatusBadRequest, errBody("bad_request", `send {"pin": "...", "current_pin": "..."}`))
				return
			}
			if err := d.PINs.Set(r.Context(), p.ID, body.PIN, body.Current); err != nil {
				writeErr(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}))
	}
	if d.Push != nil {
		mux.Handle("POST /v1/push/pairings", user(func(w http.ResponseWriter, r *http.Request) {
			p, _ := auth.FromContext(r.Context())
			url, expires, err := d.Push.Pair(r.Context(), p.ID)
			if err != nil {
				writeErr(w, err)
				return
			}
			writeJSON(w, http.StatusCreated, map[string]any{"url": url, "expires_at": expires.UTC()})
		}))
		mux.HandleFunc("GET /v1/push/key", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "public, max-age=300")
			writeJSON(w, http.StatusOK, map[string]string{"public_key": webpush.B64.EncodeToString(d.PushKey)})
		})
		mux.HandleFunc("POST /v1/push/subscriptions", func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Code         string `json:"code"`
				Subscription struct {
					Endpoint string `json:"endpoint"`
					Keys     struct {
						P256dh string `json:"p256dh"`
						Auth   string `json:"auth"`
					} `json:"keys"`
				} `json:"subscription"`
			}
			if err := decodeOne(json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)), &body); err != nil {
				writeJSON(w, http.StatusBadRequest, errBody("bad_request", "send {code, subscription}"))
				return
			}
			p256dh, err1 := webpush.B64.DecodeString(strings.TrimRight(body.Subscription.Keys.P256dh, "="))
			authKey, err2 := webpush.B64.DecodeString(strings.TrimRight(body.Subscription.Keys.Auth, "="))
			if err1 != nil || err2 != nil {
				writeJSON(w, http.StatusUnprocessableEntity, errBody("invalid_subscription", "keys must be base64url"))
				return
			}
			err := d.Push.Subscribe(r.Context(), body.Code, webpush.Subscription{
				Endpoint: body.Subscription.Endpoint, P256dh: p256dh, Auth: authKey}, r.UserAgent())
			switch {
			case errors.Is(err, push.ErrBadCode):
				writeJSON(w, http.StatusForbidden, errBody("pairing_invalid", "this link was used or has expired; ask for a new one"))
			case err != nil:
				writeJSON(w, http.StatusUnprocessableEntity, errBody("invalid_subscription", err.Error()))
			default:
				writeJSON(w, http.StatusCreated, map[string]bool{"subscribed": true})
			}
		})
	}
	if d.Ledger != nil {
		mux.HandleFunc("GET /v1/ledger/verify", func(w http.ResponseWriter, r *http.Request) {
			st, err := d.Ledger.Verify(r.Context())
			if err != nil {
				writeErr(w, err)
				return
			}
			out := map[string]any{"ok": st.OK, "rows": st.Rows}
			if st.Rows > 0 {
				out["head_seq"], out["head_hash"] = st.HeadSeq, hex.EncodeToString(st.Head[:])
			}
			if !st.OK {
				out["first_broken_seq"] = st.FirstBroken
			}
			writeJSON(w, http.StatusOK, out)
		})
	}

	mux.Handle("POST /v1/mandates/preview", user(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.FromContext(r.Context())
		m, ok := decodeMandate(w, r)
		if !ok {
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"signing_bytes": base64.StdEncoding.EncodeToString(mandates.SigningBytes(p.ID, m)),
		})
	}))

	mux.Handle("POST /v1/mandates", user(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.FromContext(r.Context())
		m, ok := decodeMandate(w, r)
		if !ok {
			return
		}
		created, err := d.Mandates.Create(r.Context(), p.ID, m)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, toJSON(created))
	}))

	mux.Handle("GET /v1/mandates/{id}", user(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.FromContext(r.Context())
		m, err := d.Mandates.Get(r.Context(), p.ID, r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, toJSON(m))
	}))

	mux.Handle("POST /v1/mandates/{id}/versions", user(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.FromContext(r.Context())
		m, ok := decodeMandate(w, r)
		if !ok {
			return
		}
		if m.ID != r.PathValue("id") {
			writeJSON(w, http.StatusBadRequest, errBody("id_mismatch", "the body's id must match the URL"))
			return
		}
		next, err := d.Mandates.NewVersion(r.Context(), p.ID, m)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, toJSON(next))
	}))

	mux.Handle("POST /v1/mandates/{id}/revoke", user(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.FromContext(r.Context())
		m, err := d.Mandates.Revoke(r.Context(), p.ID, r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, toJSON(m))
	}))

	if d.Demo != nil {
		demoRoutes(mux, d, user)
	}
	return cors(d.DashboardOrigins, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	}))
}

// cors lets the dashboard, served from its own origin, call the API. Only
// the listed origins get the headers; requests are still authenticated by
// their signatures, never by cookies.
func cors(origins []string, next http.Handler) http.Handler {
	if len(origins) == 0 {
		return next
	}
	allowed := map[string]bool{}
	for _, o := range origins {
		allowed[strings.TrimRight(o, "/")] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == "" || !allowed[origin] {
			next.ServeHTTP(w, r)
			return
		}
		h := w.Header()
		h.Add("Vary", "Origin")
		h.Set("Access-Control-Allow-Origin", origin)
		h.Set("Access-Control-Expose-Headers", "Retry-After")
		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE")
			h.Set("Access-Control-Allow-Headers", "Content-Type, Last-Event-ID, "+strings.Join(auth.SignatureHeaders, ", "))
			h.Set("Access-Control-Max-Age", "600")
			if r.Header.Get("Access-Control-Request-Private-Network") == "true" {
				// A hosted dashboard calling a gateway on the user's own machine.
				h.Set("Access-Control-Allow-Private-Network", "true")
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// MandateJSON is the wire form of a mandate. Money is in paise.
type MandateJSON struct {
	ID                     string    `json:"id"`
	Version                int       `json:"version"`
	UserID                 string    `json:"user_id,omitempty"` // set by the server from the signer
	AgentID                string    `json:"agent_id"`
	Purpose                string    `json:"purpose"`
	TotalCapPaise          int64     `json:"total_cap_paise"`
	PerTxnCapPaise         int64     `json:"per_txn_cap_paise"`
	ApprovalThresholdPaise int64     `json:"approval_threshold_paise"`
	AllowedPayees          []string  `json:"allowed_payees"`
	AllowedCategories      []string  `json:"allowed_categories"`
	ValidFrom              time.Time `json:"valid_from"`
	ValidUntil             time.Time `json:"valid_until"`
	Signature              string    `json:"signature,omitempty"` // base64 Ed25519 over the signing bytes
	Status                 string    `json:"status,omitempty"`
}

func toJSON(m domain.Mandate) MandateJSON {
	return MandateJSON{
		ID: m.ID, Version: m.Version, UserID: m.UserID, AgentID: m.AgentID, Purpose: m.Purpose,
		TotalCapPaise: int64(m.TotalCap), PerTxnCapPaise: int64(m.PerTxnCap), ApprovalThresholdPaise: int64(m.ApprovalThreshold),
		AllowedPayees: nonNil(m.AllowedPayees), AllowedCategories: nonNil(m.AllowedCategories),
		ValidFrom: m.ValidFrom.UTC(), ValidUntil: m.ValidUntil.UTC(),
		Signature: base64.StdEncoding.EncodeToString(m.Signature), Status: string(m.Status),
	}
}

func decodeMandate(w http.ResponseWriter, r *http.Request) (domain.Mandate, bool) {
	var j MandateJSON
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := decodeOne(dec, &j); err != nil {
		writeJSON(w, http.StatusBadRequest, errBody("bad_request", "body is not a valid mandate"))
		return domain.Mandate{}, false
	}
	sig, err := base64.StdEncoding.DecodeString(j.Signature)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errBody("bad_request", "signature must be base64"))
		return domain.Mandate{}, false
	}
	return domain.Mandate{
		ID: j.ID, Version: j.Version, AgentID: j.AgentID, Purpose: j.Purpose,
		TotalCap: domain.Money(j.TotalCapPaise), PerTxnCap: domain.Money(j.PerTxnCapPaise),
		ApprovalThreshold: domain.Money(j.ApprovalThresholdPaise),
		AllowedPayees:     j.AllowedPayees, AllowedCategories: j.AllowedCategories,
		ValidFrom: j.ValidFrom, ValidUntil: j.ValidUntil, Signature: sig,
	}, true
}

// IntentJSON is the wire form of a payment intent.
type IntentJSON struct {
	ID             string        `json:"id"`
	State          string        `json:"state"`
	MandateID      string        `json:"mandate_id"`
	MandateVersion int           `json:"mandate_version"`
	PayeeVPA       string        `json:"payee_vpa"`
	Category       string        `json:"category"`
	AmountPaise    int64         `json:"amount_paise"`
	Purpose        string        `json:"purpose"`
	IdempotencyKey string        `json:"idempotency_key"`
	RailTxnID      string        `json:"rail_txn_id,omitempty"`
	CreatedAt      time.Time     `json:"created_at"`
	UpdatedAt      time.Time     `json:"updated_at"`
	Decision       *DecisionJSON `json:"decision,omitempty"`
}

// LedgerRowJSON is one of the user's ledger rows, rechecked as it was read.
type LedgerRowJSON struct {
	Seq         int64     `json:"seq"`
	IntentID    string    `json:"intent_id"`
	Event       string    `json:"event"`
	AgentID     string    `json:"agent_id"`
	PayeeVPA    string    `json:"payee_vpa"`
	AmountPaise int64     `json:"amount_paise"`
	PayloadHash string    `json:"payload_hash"`
	PrevHash    string    `json:"prev_hash"`
	Hash        string    `json:"hash"`
	CreatedAt   time.Time `json:"created_at"`
	HashOK      bool      `json:"hash_ok"` // the hash matches the row's contents
	LinkOK      bool      `json:"link_ok"` // prev_hash matches the row before
}

// PaymentJSON is a payment in a mandate's list, with whether it can be undone.
type PaymentJSON struct {
	IntentJSON
	Undo *UndoJSON `json:"undo,omitempty"`
}

// UndoJSON is a payment's reversal plan, as the dashboard needs it.
type UndoJSON struct {
	Kind            string     `json:"kind"`
	Status          string     `json:"status"`
	ReversibleUntil *time.Time `json:"reversible_until,omitempty"`
	Possible        bool       `json:"possible"` // settled, and Undo would run now
}

// DecisionJSON is the wire form of a decision.
type DecisionJSON struct {
	Verdict       string    `json:"verdict"`
	Reasons       []string  `json:"reasons"`
	RiskScore     int       `json:"risk_score"`
	PolicyVersion string    `json:"policy_version"`
	ModelVersion  string    `json:"model_version"`
	LatencyUS     int64     `json:"latency_us"`
	DecidedAt     time.Time `json:"decided_at"`
}

// ApprovalJSON is the wire form of an approval.
type ApprovalJSON struct {
	IntentID    string     `json:"intent_id"`
	AgentID     string     `json:"agent_id"`
	MandateID   string     `json:"mandate_id"`
	PayeeVPA    string     `json:"payee_vpa"`
	Purpose     string     `json:"purpose"`
	AmountPaise int64      `json:"amount_paise"`
	Amount      string     `json:"amount"`
	RiskScore   int        `json:"risk_score"`
	Reasons     []string   `json:"reasons"`
	Status      string     `json:"status"`
	StepUp      bool       `json:"step_up"`
	CreatedAt   time.Time  `json:"created_at"`
	ExpiresAt   time.Time  `json:"expires_at"`
	DecidedAt   *time.Time `json:"decided_at,omitempty"`
	DecidedVia  string     `json:"decided_via,omitempty"`
}

// MandateSummary is a mandate in the user's list, with what is left of it.
type MandateSummary struct {
	MandateJSON
	Usable         bool  `json:"usable"`
	SpentPaise     int64 `json:"spent_paise"`
	HeldPaise      int64 `json:"held_paise"`
	RemainingPaise int64 `json:"remaining_paise"`
}

// AgentJSON is one of the user's agents.
type AgentJSON struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Status    string    `json:"status"`
	PublicKey string    `json:"public_key"`
	CreatedAt time.Time `json:"created_at"`
}

// BudgetJSON is what is left of a mandate. Remaining counts held money as
// used: it may still be spent.
type BudgetJSON struct {
	MandateID              string    `json:"mandate_id"`
	Version                int       `json:"version"`
	Status                 string    `json:"status"`
	Usable                 bool      `json:"usable"` // active and inside its validity window
	TotalCapPaise          int64     `json:"total_cap_paise"`
	SpentPaise             int64     `json:"spent_paise"`
	HeldPaise              int64     `json:"held_paise"`
	RemainingPaise         int64     `json:"remaining_paise"`
	PerTxnCapPaise         int64     `json:"per_txn_cap_paise"`
	ApprovalThresholdPaise int64     `json:"approval_threshold_paise"`
	ValidUntil             time.Time `json:"valid_until"`
}

// ReversalJSON is a payment's reversal: the plan and how its runs went.
type ReversalJSON struct {
	IntentID        string     `json:"intent_id"`
	State           string     `json:"state"` // the payment's state
	AmountPaise     int64      `json:"amount_paise"`
	Kind            string     `json:"kind"`
	Status          string     `json:"status"`
	Attempts        int        `json:"attempts"`
	RequestedVia    string     `json:"requested_via,omitempty"`
	RefundID        string     `json:"refund_id,omitempty"`
	ReversibleUntil *time.Time `json:"reversible_until,omitempty"`
	NextAttemptAt   *time.Time `json:"next_attempt_at,omitempty"`
	LastError       string     `json:"last_error,omitempty"`
}

func reversalToJSON(j reversal.Job) ReversalJSON {
	out := ReversalJSON{IntentID: j.Intent.ID, State: string(j.Intent.State), AmountPaise: int64(j.Intent.Amount),
		Kind: string(j.Plan.Kind), Status: string(j.Plan.Status), Attempts: j.Attempts, RequestedVia: string(j.Via),
		RefundID: j.RefundID, LastError: j.LastError}
	if !j.Plan.ReversibleUntil.IsZero() {
		t := j.Plan.ReversibleUntil.UTC()
		out.ReversibleUntil = &t
	}
	if !j.NextAttemptAt.IsZero() {
		t := j.NextAttemptAt.UTC()
		out.NextAttemptAt = &t
	}
	return out
}

// receiptFor builds and signs a payment's receipt: its decision and ledger rows.
func (d Deps) receiptFor(ctx context.Context, rec intents.Record) (receipt.Signed, error) {
	var dec *domain.Decision
	if d.Decider != nil {
		if x, err := d.Decider.Decision(ctx, rec.ID); err == nil {
			dec = &x
		} else if !errors.Is(err, pipeline.ErrNoDecision) {
			return receipt.Signed{}, err
		}
	}
	rows, err := d.Ledger.Rows(ctx, rec.ID)
	if err != nil {
		return receipt.Signed{}, err
	}
	return d.Receipts.Sign(receipt.Build(rec.Intent, rec.MandateVersion, dec, rows, time.Now()))
}

func approvalToJSON(v approvals.View) ApprovalJSON {
	rs := make([]string, 0, len(v.Reasons))
	for _, r := range v.Reasons {
		rs = append(rs, string(r))
	}
	return ApprovalJSON{IntentID: v.IntentID, AgentID: v.AgentID, MandateID: v.MandateID, PayeeVPA: v.PayeeVPA,
		Purpose: v.Purpose, AmountPaise: int64(v.Amount), Amount: v.Amount.String(), RiskScore: v.RiskScore,
		Reasons: rs, Status: v.Status, StepUp: v.StepUp, CreatedAt: v.CreatedAt, ExpiresAt: v.ExpiresAt, DecidedAt: v.DecidedAt,
		DecidedVia: v.DecidedVia}
}

func decisionToJSON(d domain.Decision) *DecisionJSON {
	rs := make([]string, 0, len(d.Reasons))
	for _, r := range d.Reasons {
		rs = append(rs, string(r))
	}
	return &DecisionJSON{
		Verdict: string(d.Verdict), Reasons: rs, RiskScore: d.RiskScore, PolicyVersion: d.PolicyVersion,
		ModelVersion: d.ModelVersion, LatencyUS: d.Latency.Microseconds(), DecidedAt: d.DecidedAt.UTC(),
	}
}

func reasonStrings(rs []domain.Reason) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = string(r)
	}
	return out
}

// serverTiming renders the pipeline's steps for the Server-Timing header,
// which browser dev tools and curl -v show directly.
func serverTiming(spans []pipeline.Span) string {
	parts := make([]string, 0, len(spans))
	for _, s := range spans {
		parts = append(parts, fmt.Sprintf("%s;dur=%.3f", s.Name, float64(s.Dur.Microseconds())/1000))
	}
	return strings.Join(parts, ", ")
}

func (d Deps) log() *slog.Logger {
	if d.Log != nil {
		return d.Log
	}
	return slog.Default()
}

func intentToJSON(r intents.Record) IntentJSON {
	return IntentJSON{
		ID: r.ID, State: string(r.State), MandateID: r.MandateID, MandateVersion: r.MandateVersion,
		PayeeVPA: r.PayeeVPA, Category: r.Category, AmountPaise: int64(r.Amount), Purpose: r.Purpose,
		IdempotencyKey: r.IdempotencyKey, RailTxnID: r.RailTxnID, CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(),
	}
}

// writeErr maps service errors to HTTP answers with stable codes.
func writeErr(w http.ResponseWriter, err error) {
	var wrongPIN *stepup.WrongError
	var lockedPIN *stepup.LockedError
	switch {
	case errors.Is(err, domain.ErrInvalidIntent):
		writeJSON(w, http.StatusUnprocessableEntity, errBody("invalid_intent", err.Error()))
	case errors.Is(err, intents.ErrKeyReused):
		writeJSON(w, http.StatusUnprocessableEntity, errBody("idempotency_key_reused", err.Error()))
	case errors.Is(err, intents.ErrMandateNotFound):
		writeJSON(w, http.StatusUnprocessableEntity, errBody("mandate_not_found", err.Error()))
	case errors.Is(err, intents.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errBody("not_found", "no such payment"))
	case errors.Is(err, domain.ErrInvalidMandate):
		writeJSON(w, http.StatusUnprocessableEntity, errBody("invalid_mandate", err.Error()))
	case errors.Is(err, mandates.ErrBadSignature):
		writeJSON(w, http.StatusUnprocessableEntity, errBody("bad_mandate_signature", err.Error()))
	case errors.Is(err, mandates.ErrUnknownAgent):
		writeJSON(w, http.StatusUnprocessableEntity, errBody("unknown_agent", err.Error()))
	case errors.Is(err, mandates.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errBody("not_found", "no such mandate"))
	case errors.Is(err, mandates.ErrVersion):
		writeJSON(w, http.StatusConflict, errBody("version_conflict", err.Error()))
	case errors.Is(err, approvals.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errBody("not_found", "no such approval"))
	case errors.Is(err, approvals.ErrDecided):
		writeJSON(w, http.StatusConflict, errBody("already_decided", err.Error()))
	case errors.Is(err, approvals.ErrTokenUnknown):
		writeJSON(w, http.StatusNotFound, errBody("link_unknown", "this link is not valid"))
	case errors.Is(err, approvals.ErrTokenUsed):
		writeJSON(w, http.StatusConflict, errBody("link_used", "this link was already used"))
	case errors.Is(err, approvals.ErrTokenExpired):
		writeJSON(w, http.StatusGone, errBody("link_expired", "this link expired; the payment did not go ahead"))
	case errors.Is(err, approvals.ErrStepUpRequired):
		writeJSON(w, http.StatusForbidden, errBody("step_up_required", "this payment needs your PIN"))
	case errors.Is(err, stepup.ErrNotSet):
		writeJSON(w, http.StatusForbidden, errBody("pin_not_set", "set a PIN before approving payments this large"))
	case errors.Is(err, stepup.ErrFormat):
		writeJSON(w, http.StatusBadRequest, errBody("pin_format", "a PIN is 4 to 8 digits"))
	case errors.As(err, &wrongPIN):
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "pin_wrong", "message": "wrong PIN", "tries_left": wrongPIN.Left})
	case errors.As(err, &lockedPIN):
		w.Header().Set("Retry-After", strconv.Itoa(int(time.Until(lockedPIN.Until).Seconds())+1))
		writeJSON(w, http.StatusLocked, map[string]any{"error": "pin_locked", "message": "too many wrong PINs; try again later",
			"locked_until": lockedPIN.Until.UTC()})
	case errors.Is(err, approvals.ErrExpired):
		writeJSON(w, http.StatusGone, errBody("approval_expired", "this approval expired; the payment did not go ahead"))
	case errors.Is(err, reversal.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errBody("not_found", "no such payment"))
	case errors.Is(err, reversal.ErrAgentNotFound):
		writeJSON(w, http.StatusNotFound, errBody("not_found", "no such agent"))
	case errors.Is(err, reversal.ErrReversed):
		writeJSON(w, http.StatusConflict, errBody("already_reversed", "this payment was already undone"))
	case errors.Is(err, reversal.ErrNotSettled):
		writeJSON(w, http.StatusConflict, errBody("not_settled", err.Error()))
	case errors.Is(err, reversal.ErrIrreversible):
		writeJSON(w, http.StatusConflict, errBody("irreversible", "this payment cannot be undone"))
	case errors.Is(err, reversal.ErrWindowPassed):
		writeJSON(w, http.StatusConflict, errBody("undo_window_passed", err.Error()))
	case errors.Is(err, mandates.ErrNotActive):
		writeJSON(w, http.StatusConflict, errBody("not_active", err.Error()))
	default:
		writeJSON(w, http.StatusInternalServerError, errBody("internal", "unexpected error"))
	}
}

func errBody(code, msg string) map[string]string {
	return map[string]string{"error": code, "message": msg}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// pinFrom reads an optional {"pin": "..."} body.
func pinFrom(w http.ResponseWriter, r *http.Request) (string, bool) {
	if r.Body == nil {
		return "", true
	}
	var body *struct {
		PIN string `json:"pin"`
	}
	err := decodeOne(json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)), &body)
	if err == io.EOF {
		return "", true
	}
	if err != nil || body == nil {
		writeJSON(w, http.StatusBadRequest, errBody("bad_request", "invalid approval body"))
		return "", false
	}
	return body.PIN, true
}

// A request body represents exactly one JSON value.
func decodeOne(dec *json.Decoder, dst any) error {
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return errors.New("unexpected data after JSON body")
	}
	return nil
}
