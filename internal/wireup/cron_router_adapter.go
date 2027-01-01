// cron_router_adapter.go translates between session.* and cron.* types so
// internal/cron never imports internal/session; wireup is the seam that knows
// both type universes (main → wireup → {cron, session}).

package wireup

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/naozhi/naozhi/internal/apierr"
	"github.com/naozhi/naozhi/internal/cli"
	"github.com/naozhi/naozhi/internal/cli/clierr"
	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/costledger"
	"github.com/naozhi/naozhi/internal/cron"
	"github.com/naozhi/naozhi/internal/session"
	"github.com/naozhi/naozhi/internal/usermsg"
)

// Compile-time ordinal pins. The adapters below cast between cron.* and
// session.* by int without a value guard, so a diverging iota would silently
// miscast (an interrupt reported as "no session", a resumed session reported as
// new). Each pin subtracts one ordinal from the other and converts to uint: a
// negative constant fails to compile.
//
// The pins are BIDIRECTIONAL (#2552). Previously only cron−session was pinned,
// which catches cron < session but not the reverse, and an init() panic covered
// the other direction at boot. Pinning both differences makes the pair an
// equality assertion at compile time, so the init() is redundant — and a
// compile error beats a panic in a customer's process. wireup must not carry
// init() blocks at all: they make boot order implicit, which is what #2552 is
// unwinding.
//
// The pins only cover existing members: appending a value (e.g. after
// InterruptError) to one side still compiles, so add it to both enums and pin
// it here in the same change.
const (
	// InterruptOutcome (5 values)
	_ = uint(int(cron.InterruptSent) - int(session.InterruptSent))
	_ = uint(int(session.InterruptSent) - int(cron.InterruptSent))
	_ = uint(int(cron.InterruptNoSession) - int(session.InterruptNoSession))
	_ = uint(int(session.InterruptNoSession) - int(cron.InterruptNoSession))
	_ = uint(int(cron.InterruptNoTurn) - int(session.InterruptNoTurn))
	_ = uint(int(session.InterruptNoTurn) - int(cron.InterruptNoTurn))
	_ = uint(int(cron.InterruptUnsupported) - int(session.InterruptUnsupported))
	_ = uint(int(session.InterruptUnsupported) - int(cron.InterruptUnsupported))
	_ = uint(int(cron.InterruptError) - int(session.InterruptError))
	_ = uint(int(session.InterruptError) - int(cron.InterruptError))
	// SessionStatus (4 values)
	_ = uint(int(cron.SessionExisting) - int(session.SessionExisting))
	_ = uint(int(session.SessionExisting) - int(cron.SessionExisting))
	_ = uint(int(cron.SessionResumed) - int(session.SessionResumed))
	_ = uint(int(session.SessionResumed) - int(cron.SessionResumed))
	_ = uint(int(cron.SessionNew) - int(session.SessionNew))
	_ = uint(int(session.SessionNew) - int(cron.SessionNew))
	_ = uint(int(cron.SessionResumeLost) - int(session.SessionResumeLost))
	_ = uint(int(session.SessionResumeLost) - int(cron.SessionResumeLost))
)

// cronRouterAdapter implements cron.SessionRouter against *session.Router,
// translating the cron-local types into session-side equivalents.
type cronRouterAdapter struct{ r *session.Router }

// newCronRouterAdapter wraps a live *session.Router as a cron.SessionRouter.
func newCronRouterAdapter(r *session.Router) cron.SessionRouter {
	return cronRouterAdapter{r: r}
}

// Compile-time guards so method-set drift lands here, next to the adapters.
var _ cron.SessionRouter = cronRouterAdapter{}

var _ cron.Session = cronSessionAdapter{}

func (a cronRouterAdapter) RegisterCronStubWithChain(key, workspace, lastPrompt string, chain []string) {
	a.r.RegisterCronStubWithChain(key, workspace, lastPrompt, chain)
}

func (a cronRouterAdapter) Reset(key string) { a.r.Reset(key) }

func (a cronRouterAdapter) GetOrCreate(ctx context.Context, key string, opts cron.AgentOpts) (cron.Session, cron.SessionStatus, error) {
	sess, st, err := a.r.GetOrCreate(ctx, key, toSessionAgentOpts(opts))
	if err != nil {
		return nil, 0, wrapCronSpawnErr(err)
	}
	return cronSessionAdapter{sess}, cron.SessionStatus(int(st)), nil
}

var _ cron.ProcessReleaser = cronRouterAdapter{}

// ReleaseProcess satisfies cron.ProcessReleaser. The version bump is what
// moves the dashboard's row to the released state; nothing here needs saving.
func (a cronRouterAdapter) ReleaseProcess(key string) bool {
	s := a.r.SessionFor(key)
	if s == nil || !s.ReleaseIdleProcess() {
		return false
	}
	a.r.BumpVersion()
	return true
}

// wrapCronSpawnErr tags the router's capacity refusals with
// cron.ErrSessionCapacity, keeping the session sentinel in the chain, and
// names the cause of a CLI that exited in the Init handshake as the Send path
// does (exitFailure); cron keeps that run a session_error.
func wrapCronSpawnErr(err error) error {
	if errors.Is(err, session.ErrMaxExemptSessions) || errors.Is(err, session.ErrMaxProcs) {
		return fmt.Errorf("%w: %w", cron.ErrSessionCapacity, err)
	}
	return exitFailure(err)
}

// toSessionAgentOpts copies cron.AgentOpts → session.AgentOpts. ExtraArgs is
// cloned: the router treats AgentOpts.ExtraArgs as exclusively owned.
func toSessionAgentOpts(o cron.AgentOpts) session.AgentOpts {
	// AccessProfile is the agent's config-owned profile; dropping it would run
	// the job on the default account (#3106).
	out := session.AgentOpts{
		Model:         o.Model,
		Workspace:     o.Workspace,
		Backend:       o.Backend,
		Effort:        o.Effort,
		SystemPrompt:  o.SystemPrompt,
		AccessProfile: o.AccessProfile,
		Exempt:        o.Exempt,
	}
	if len(o.ExtraArgs) > 0 {
		out.ExtraArgs = append([]string(nil), o.ExtraArgs...)
	}
	return out
}

// cronSessionAdapter wraps *session.ManagedSession behind the narrow
// cron.Session contract; cron uses no attachments.
type cronSessionAdapter struct{ s *session.ManagedSession }

func (c cronSessionAdapter) Send(ctx context.Context, text string) (cron.SendResult, error) {
	usedTools := false
	r, err := c.s.Send(ctx, text, nil, func(ev clievent.Event) {
		if ev.Message != nil && slices.ContainsFunc(ev.Message.Content, func(b clievent.ContentBlock) bool { return b.Type == "tool_use" }) {
			usedTools = true
		}
	})
	if err != nil {
		err = exitFailure(err)
	}
	if r == nil {
		return cron.SendResult{UsedTools: usedTools}, err
	}
	if err == nil {
		err = turnFailure(r)
	}
	return cron.SendResult{Text: r.Text, SessionID: r.SessionID, UsedTools: usedTools}, err
}

// exitFailure wraps a cron.TurnFailedError around a CLI exit whose stderr
// names its cause (exitTurnCause), keeping err in the chain for run history;
// any other error, an unrecognised exit included, is returned as is.
func exitFailure(err error) error {
	var pe *clierr.ProcessExitedError
	if !errors.As(err, &pe) {
		return err
	}
	if cause, ok := exitTurnCause[pe.Class]; ok {
		return fmt.Errorf("%w: %w", &cron.TurnFailedError{Cause: cause}, err)
	}
	return err
}

// exitTurnCause maps the exit classes the notice can word. The respawn after a
// stale resume normally drops it (session's resumeDropReason), so that notice
// says the next run tries a new session rather than promising one.
var exitTurnCause = map[clierr.ExitClass]cron.TurnCause{
	clierr.ExitResumeNotFound: cron.TurnCauseResumeUnavailable,
	clierr.ExitAuth:           cron.TurnCauseBackendAuth,
	clierr.ExitMCPConfig:      cron.TurnCauseCLIConfig,
	clierr.ExitMissingRuntime: cron.TurnCauseCLIMissingRuntime,
}

// turnFailure wraps a cron.TurnFailedError (matching cron.ErrTurnFailed)
// around a result the backend flagged as an error, so the run is recorded as
// failed rather than succeeding with empty or raw-error text; nil for a
// healthy turn. An abort naozhi requested (the cron watchdog's interrupt) is
// not a failure, whether claude reports it as error_during_execution or an
// aborted_* terminal_reason. One claude made on its own without is_error
// (2.1.288's shape) is TurnCauseCLIAborted: its text is only part of an
// answer. The detail is for run history; the IM notice only ever shows the
// cause.
func turnFailure(r *clievent.SendResult) error {
	if r.Aborted && (r.SubType == "error_during_execution" || r.CLIAborted()) {
		return nil
	}
	if !r.IsError {
		if !r.CLIAborted() {
			return nil
		}
		tf := &cron.TurnFailedError{Cause: cron.TurnCauseCLIAborted}
		if r.Text != "" {
			return fmt.Errorf("%w (%s): %s", tf, r.TerminalReason, r.Text)
		}
		return fmt.Errorf("%w (%s)", tf, r.TerminalReason)
	}
	tf := &cron.TurnFailedError{Cause: turnCause(r)}
	if be := r.BackendError; be != nil {
		return fmt.Errorf("%w (%s): %s rpc code %d: %s", tf, r.SubType, be.Backend, be.Code, be.Message)
	}
	var err error = tf
	// "success" is claude's subtype for a turn an API error ended: said
	// beside "failed" it only misleads.
	if r.SubType != "success" {
		err = fmt.Errorf("%w (%s)", tf, r.SubType)
	}
	if r.Text != "" {
		err = fmt.Errorf("%w: %s", err, r.Text)
	}
	return err
}

// turnCause sorts a failed result the way an IM reply does: usermsg's turn
// class first, then, for claude's error text it leaves alone, apierr's
// category. Anything neither names is TurnCauseUnknown.
func turnCause(r *clievent.SendResult) cron.TurnCause {
	if _, class := usermsg.ForTurnResult(r); class != "" {
		return turnCauseByClass[class]
	}
	if r.Text == "" {
		return cron.TurnCauseUnknown
	}
	if k, ok := apierr.ClassifyError(r.Text); ok {
		return turnCauseByKind[k]
	}
	return cron.TurnCauseUnknown
}

// turnCauseByClass maps usermsg.ForTurnResult's class labels; turn_failed and
// backend_rejected name no cause, so they are absent (TurnCauseUnknown).
var turnCauseByClass = map[string]cron.TurnCause{
	"max_turns":               cron.TurnCauseMaxTurns,
	"max_budget":              cron.TurnCauseBudget,
	"refused":                 cron.TurnCauseRefused,
	"truncated":               cron.TurnCauseTruncated,
	"backend_overloaded":      cron.TurnCauseBackendOverloaded,
	"backend_rate_limited":    cron.TurnCauseBackendRateLimited,
	"backend_auth":            cron.TurnCauseBackendAuth,
	"backend_invalid_request": cron.TurnCauseBackendInvalid,
}

// turnCauseByKind maps apierr's categories; KindUnrecognized is absent.
var turnCauseByKind = map[apierr.Kind]cron.TurnCause{
	apierr.KindRateLimit:         cron.TurnCauseBackendRateLimited,
	apierr.KindOverloaded:        cron.TurnCauseBackendOverloaded,
	apierr.KindAuth:              cron.TurnCauseBackendAuth,
	apierr.KindQuota:             cron.TurnCauseQuota,
	apierr.KindContextLength:     cron.TurnCauseContextTooLong,
	apierr.KindPermission:        cron.TurnCausePermission,
	apierr.KindTimeout:           cron.TurnCauseBackendUnreachable,
	apierr.KindNetwork:           cron.TurnCauseBackendUnreachable,
	apierr.KindCredentialExpired: cron.TurnCauseCredentialExpired,
	apierr.KindRegion:            cron.TurnCauseRegion,
	apierr.KindRefusal:           cron.TurnCauseRefused,
}

// BeginCostWindow and EndCostWindow satisfy cron.CostWindow: the run books
// the spend reported while its Send is live, the session the rest.
func (c cronSessionAdapter) BeginCostWindow() { c.s.BeginCostWindow() }

func (c cronSessionAdapter) EndCostWindow() costledger.Increment { return c.s.EndCostWindow() }

var _ cron.CostWindow = cronSessionAdapter{}

// Backend satisfies cron.BackendReporter with the backend ID the session was
// spawned, restored, or reconnected under.
func (c cronSessionAdapter) Backend() string { return c.s.Backend() }

var _ cron.BackendReporter = cronSessionAdapter{}

// SendWatermark satisfies cron.SendWatermarker with the session's shim
// watermark, encoded for cronRouterAdapter.AdoptInFlight to parse back.
func (c cronSessionAdapter) SendWatermark() string {
	w, ok := c.s.TurnWatermark()
	if !ok {
		return ""
	}
	return w.String()
}

var _ cron.SendWatermarker = cronSessionAdapter{}

// SessionID lets the cron inflight broadcast fill in the CLI session id
// mid-Send. Assumes c.s is non-nil (always constructed with a live session).
func (c cronSessionAdapter) SessionID() string {
	return c.s.SessionID()
}

func (c cronSessionAdapter) InterruptViaControl() cron.InterruptOutcome {
	return cron.InterruptOutcome(int(c.s.InterruptViaControl()))
}

// ── run adoption (#2712 PR B) ───────────────────────────────────────────────

// Ordinal guards for AdoptVerdict ↔ AdoptState, same discipline as the
// InterruptOutcome pair above: the cast below is numeric, so divergence must
// fail compilation here rather than mis-map a verdict at runtime.
var (
	_ = uint(int(cron.AdoptDriftShutdown) - int(session.AdoptDriftShutdown))
	_ = uint(int(session.AdoptDriftShutdown) - int(cron.AdoptDriftShutdown))
)

// Compile-time guard: the production router adapter carries the adoption
// capability cron asserts for (cron test fakes deliberately do not).
var _ cron.InFlightAdopter = cronRouterAdapter{}

// AdoptInFlight bridges the capability: the router answers with the live
// *cli.Process (or a verdict explaining why not), and the adapter wraps it in
// cron's narrow InFlightRun so cron keeps importing neither session nor cli.
// after is SendWatermark's encoding; one that does not parse counts as none.
func (a cronRouterAdapter) AdoptInFlight(key, after string) (cron.InFlightRun, cron.AdoptVerdict) {
	w, known := cli.ParseTurnWatermark(after)
	proc, state := a.r.AdoptInFlight(key, w, known)
	if state != session.AdoptLive || proc == nil {
		return nil, cron.AdoptVerdict(int(state))
	}
	return adoptedRunAdapter{p: proc}, cron.AdoptLive
}

// adoptedRunAdapter narrows *cli.Process to the one question an adoption asks.
type adoptedRunAdapter struct{ p *cli.Process }

func (ar adoptedRunAdapter) AwaitAdopted(ctx context.Context) (cron.AdoptedRunOutcome, error) {
	out, err := ar.p.AdoptedOutcome(ctx)
	if err != nil {
		return cron.AdoptedRunOutcome{}, err
	}
	return toCronAdoptedOutcome(out), nil
}

// toCronAdoptedOutcome maps the latched turn onto cron's view. A completed
// turn the backend flagged as an error carries TurnErr; an aborted one, in
// either CLI's shape, is not completed.
func toCronAdoptedOutcome(out cli.AdoptedOutcome) cron.AdoptedRunOutcome {
	completed := out.End == cli.AdoptedEndResult &&
		out.Result.SubType != "error_during_execution" && !out.Result.CLIAborted()
	res := cron.AdoptedRunOutcome{
		Completed: completed,
		Text:      out.Result.Text,
		SubType:   out.Result.SubType,
		SessionID: out.Result.SessionID,
	}
	if completed {
		res.TurnErr = turnFailure(&out.Result)
	}
	return res
}
