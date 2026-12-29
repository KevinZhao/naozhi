package session

// router_tuning.go — per-session model/effort override entry point for the
// dashboard override API. docs/rfc/dashboard-model-effort-control.md §4.3/§4.4.
//
// Apply matrix (§4.4), by field × process state:
//
//	model, no effective effort, live proc → RPC (set_model), no restart.
//	model, effective effort non-empty, EffortTier backend, live proc →
//	    respawn: kiro's set_model resets the tier to the new model's
//	    default and has no runtime restore channel, so the RPC fast path
//	    would silently drop the tier.
//	effort (any change), live proc → respawn.
//	suspended (no live proc) → record only; next spawn injects via flags.
//
// "Respawn" is LAZY: Close the CLI process and keep the ManagedSession, so
// the next message resumes through the normal suspended→GetOrCreate path
// with the new argv, matching the popover's "生效时机 = 下一轮". A message that
// arrives during the close waits for it (closeForRespawn, RFC §6 R6).

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/naozhi/naozhi/internal/cli"
	"github.com/naozhi/naozhi/internal/cli/clierr"
	"github.com/naozhi/naozhi/internal/osutil"
	"github.com/naozhi/naozhi/internal/session/sessionview"
	"github.com/naozhi/naozhi/internal/tuningspec"
)

// Tuning apply modes returned to the override API and the IM commands; the
// values live in sessionview so dispatch can match on them.
const (
	TuningAppliedRPC      = sessionview.TuningAppliedRPC
	TuningAppliedRespawn  = sessionview.TuningAppliedRespawn
	TuningAppliedDeferred = sessionview.TuningAppliedDeferred
)

// pendingTuning is a model/effort pick recorded for a key that has no
// ManagedSession yet (picks.tuning). A freshly created dashboard
// session exists only client-side until its first message spawns the CLI,
// yet its header chips are already clickable — so the pick is parked here
// and the spawn moves it onto the new entry. Empty field = no override.
type pendingTuning struct {
	Model  string
	Effort string
}

// maxTuningOverrides caps picks.tuning for the same reason as
// maxBackendOverrides: an authenticated caller can POST unique keys and an
// abandoned pick is only cleared on spawn / Reset / Remove.
const maxTuningOverrides = 1024

// ErrTuningCapacity is returned when a pre-spawn pick cannot be recorded
// because picks.tuning is at maxTuningOverrides.
var ErrTuningCapacity = errors.New("too many pending tuning overrides")

// ErrTuningEffortUnsupported is sessionview's, re-exported for callers that
// spell it session.*.
var ErrTuningEffortUnsupported = sessionview.ErrTuningEffortUnsupported

// SetSessionTuning validates, records, persists and applies a per-session
// model/effort override. nil = leave unchanged; pointer to "" = clear (config
// chain reapplies on next spawn); pointer to a value = set. Returns the apply
// mode taken (TuningApplied*), or an error when nothing was recorded —
// validation failures, or clierr.ErrSetModelRejected, where the override is NOT
// recorded (§6 R8 ack-before-persist) and the CLI's rejection text is in the error.
//
// Concurrency: the decide+record phase is one transaction. The RPC wait and
// proc.Close run outside it — a concurrent mutation between phases resolves
// as last-write-wins (RFC §6 R5). A respawn that meets a spawn in flight for
// the key waits it out first and decides again.
func (r *Router) SetSessionTuning(ctx context.Context, key string, model, effort *string) (string, error) {
	if model == nil && effort == nil {
		return "", fmt.Errorf("no tuning field provided")
	}
	if model != nil {
		if err := tuningspec.ValidateModel("tuning model", *model); err != nil {
			return "", err
		}
	}
	if effort != nil {
		if err := tuningspec.ValidateEffort("tuning effort", *effort); err != nil {
			return "", err
		}
	}

	// ---- decide + (conditionally) record, in one transaction ----
	var (
		sess                        *ManagedSession
		proc                        processIface
		err                         error
		pending, noop               bool
		modelChanged, effortChanged bool
		respawnNeeded, rpcPath      bool
		alive                       bool
		guard                       chan struct{}
	)
	waitErr := r.updatePastSpawn(ctx, func(tx sessTx) (wait chan struct{}) {
		if sess = tx.Get(key); sess == nil {
			pending, err = true, r.setPendingTuning(tx, key, model, effort)
			return
		}
		wrapper, backendID := r.backends.wrapperFor(sess.Backend())
		// A missing wrapper degrades to zero caps: a model override is still
		// safe to record (only feeds the next spawn's flags); an effort tier
		// needs a capability we cannot confirm, so it is rejected below.
		var caps cli.Caps
		if wrapper != nil {
			caps = cli.ProtocolCaps(wrapper.Protocol)
		}
		if effort != nil && *effort != "" && !caps.EffortTier {
			err = fmt.Errorf("%w: %s", ErrTuningEffortUnsupported, backendID)
			return
		}

		effortChanged = effort != nil && *effort != sess.TuningEffort()
		modelChanged = model != nil && *model != sess.TuningModel()
		if !effortChanged && !modelChanged {
			noop = true // already at the requested values
			return
		}

		// Effective tier AFTER this call decides the RPC-vs-respawn split. Only
		// the backend default and the tuning override are visible here; the
		// agents[].effort layer arrives via AgentOpts at send time, so an
		// agent-tiered session on a tier-less kiro backend may take the RPC path
		// and lose its agent tier until the next respawn (kiro-effort-control §4.5.1).
		effectiveEffort := r.backends.backendDefaultsFor(backendID).Effort
		if effort != nil {
			if *effort != "" {
				effectiveEffort = *effort
			}
		} else if te := sess.TuningEffort(); te != "" {
			effectiveEffort = te
		}

		// Clearing the model override ("恢复默认") has no model id to hand the
		// CLI (set_model("") blanks kiro's header / is rejected by claude), so
		// it always takes the respawn/deferred path and the config chain
		// reapplies on the next spawn (RFC §4.3 清除语义).
		modelCleared := modelChanged && *model == ""
		respawnNeeded = effortChanged || modelCleared ||
			(modelChanged && caps.EffortTier && effectiveEffort != "")

		proc = sess.loadProcess()
		alive = sess.takesTurns()
		if respawnNeeded && alive {
			if guard, wait = beginCloseForRespawn(tx, key, sess, "tuning_respawn"); wait != nil {
				return
			}
		}

		// RPC fast path defers recording until the CLI acks (§6 R8); every
		// other path records now, in the same transaction as the decision.
		// `*model != ""` is implied by !respawnNeeded but spelled out so "never
		// RPC an empty model" survives refactors.
		rpcPath = modelChanged && *model != "" && !respawnNeeded && alive
		if !rpcPath {
			if modelChanged {
				sess.SetTuningModel(*model)
			}
			if effortChanged {
				sess.SetTuningEffort(*effort)
			}
			tx.MarkChanged()
		}
		return
	})
	if waitErr != nil {
		return "", waitErr
	}
	switch {
	case err != nil:
		return "", err
	case pending:
		slog.Info("session tuning recorded for a session not yet spawned",
			"key", osutil.SanitizeForLog(key, 64), "model_set", model != nil, "effort_set", effort != nil)
		return TuningAppliedDeferred, nil
	case noop:
		return TuningAppliedDeferred, nil
	}

	logKey := osutil.SanitizeForLog(key, 64)

	// ---- apply, outside the transaction ----
	if rpcPath {
		err := procSetModel(ctx, proc, *model)
		switch {
		case err == nil:
			// Ack success → record + persist (the only deferred-record path).
			r.ss.Update(func(tx sessTx) {
				if cur := tx.Get(key); cur != nil {
					cur.SetTuningModel(*model)
					cur.SetModel(*model) // persisted display mirror (F11)
					tx.MarkChanged()
				}
			})
			r.notifyChange()
			slog.Info("session tuning applied via rpc", "key", logKey, "model", *model)
			return TuningAppliedRPC, nil
		case errors.Is(err, clierr.ErrSetModelRejected):
			// CLI refused. Nothing was recorded; surface verbatim (text
			// already sanitized at the protocol layer).
			slog.Warn("session tuning rejected by CLI", "key", logKey, "err", err)
			return "", err
		default:
			// Transport failure / no runtime channel / pre-handshake / ack
			// timeout: degrade to record-only, applies on next spawn
			// (§4.4 "失败则降级为记 override + 提示下次生效").
			r.ss.Update(func(tx sessTx) {
				if cur := tx.Get(key); cur != nil {
					cur.SetTuningModel(*model)
					tx.MarkChanged()
				}
			})
			r.notifyChange()
			slog.Warn("session tuning rpc failed; recorded for next spawn",
				"key", logKey, "err", err)
			return TuningAppliedDeferred, nil
		}
	}

	if guard != nil {
		r.closeForRespawn(key, proc, guard)
		r.notifyChange()
		slog.Info("session tuning applied via respawn", "key", logKey,
			"model_changed", modelChanged, "effort_changed", effortChanged)
		return TuningAppliedRespawn, nil
	}

	r.notifyChange()
	slog.Info("session tuning recorded (deferred to next spawn)", "key", logKey,
		"model_changed", modelChanged, "effort_changed", effortChanged)
	return TuningAppliedDeferred, nil
}

// updatePastSpawn runs fn in a transaction, and again after each spawn it
// answers with has ended; fn must change nothing when it returns one.
func (r *Router) updatePastSpawn(ctx context.Context, fn func(tx sessTx) (wait chan struct{})) error {
	for {
		var wait chan struct{}
		r.ss.Update(func(tx sessTx) { wait = fn(tx) })
		if wait == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wait:
		}
	}
}

// beginCloseForRespawn claims key for closeForRespawn, inside the transaction
// that records what the respawn is for: from here on a GetOrCreate parks on
// the spawn marker instead of getting s, whose live CLI is on its way out. A
// non-nil wait is a spawn already in flight, which holds the marker; nothing
// was claimed.
func beginCloseForRespawn(tx sessTx, key string, s *ManagedSession, reason string) (guard, wait chan struct{}) {
	ch, owned := tx.Ext().spawns.BeginSpawn(key)
	if !owned {
		return nil, ch
	}
	s.process.Load().closing.Store(true)
	storeAtomicString(&s.deathReason, reason)
	return ch, nil
}

// closeForRespawn closes proc and keeps its session: the next message, or one
// parked since beginCloseForRespawn, resumes it under the new argv. The marker
// ends however this returns, a panic included, or the key would never spawn
// again; it is held until the shim socket is gone so that spawn does not hit
// the "refusing to clobber" guard.
func (r *Router) closeForRespawn(key string, proc processIface, guard chan struct{}) {
	defer r.ss.Update(func(tx sessTx) {
		// Recount rather than -1: the total stays in lockstep with the table
		// when a reset or removal took the session out meanwhile. Broadcast in
		// a transaction so Shutdown's wait predicate cannot re-evaluate
		// between Close and the wakeup.
		r.countActive(tx)
		tx.Broadcast()
		tx.Ext().spawns.EndSpawn(key, guard)
	})
	proc.Close()
	if !waitSocketGoneForKey(key) {
		slog.Warn("respawn close: shim socket still bound; the next spawn may be refused",
			"key", osutil.SanitizeForLog(key, 64))
	}
}

// procSetModel adapts the processIface (which test fakes implement without a
// SetModel method) to the live *cli.Process SetModel. A process that cannot
// switch models at runtime — codex protocol, or a fake — reports
// ErrSetModelUnsupported and the caller degrades to the deferred path.
func procSetModel(ctx context.Context, proc processIface, model string) error {
	ms, ok := proc.(interface {
		SetModel(ctx context.Context, model string) error
	})
	if !ok {
		return clierr.ErrSetModelUnsupported
	}
	return ms.SetModel(ctx, model)
}

// setPendingTuning records (or clears) the pre-spawn pick for key.
// nil leaves a field as is; "" clears it; a record with both fields empty is
// deleted so a "恢复默认" on a never-spawned session leaves no residue.
func (r *Router) setPendingTuning(tx sessTx, key string, model, effort *string) error {
	picks := &tx.Ext().picks
	cur, exists := picks.tuning[key]
	if model != nil {
		cur.Model = *model
	}
	if effort != nil {
		cur.Effort = *effort
	}
	if cur.Model == "" && cur.Effort == "" {
		delete(picks.tuning, key)
		return nil
	}
	if !exists && len(picks.tuning) >= maxTuningOverrides {
		return ErrTuningCapacity
	}
	if picks.tuning == nil {
		picks.tuning = make(map[string]pendingTuning)
	}
	picks.tuning[key] = cur
	return nil
}
