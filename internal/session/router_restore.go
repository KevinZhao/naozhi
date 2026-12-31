package session

import (
	"cmp"
	"context"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/naozhi/naozhi/internal/cli"
	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/costledger"
	"github.com/naozhi/naozhi/internal/history"
	"github.com/naozhi/naozhi/internal/history/merged"
	"github.com/naozhi/naozhi/internal/sessionkey"
	"github.com/naozhi/naozhi/internal/shim"
	"github.com/naozhi/naozhi/internal/textutil"
	"github.com/naozhi/naozhi/internal/tuningspec"
)

// restoreStore publishes the sessions loaded from the store, each advanced
// to its ledger mark when that is ahead of the store (adoptCostMark).
func (r *Router) restoreStore(tx sessTx, restored map[string]*storeEntry, marks map[costMarkKey]costledger.SessionMark) {
	for key, entry := range restored {
		// SECURITY: reject sys: entries even though saveStore already skips
		// them (RFC v2.1 §3.4). A sys: entry on disk means a tampered
		// sessions.json; resurrecting it would let an attacker pre-seed a
		// ManagedSession with chosen label_origin etc. Daemons re-register
		// stubs at startup, so dropping the persisted copy is safe.
		if sessionkey.IsSysKey(key) {
			slog.Warn("session store: dropping unexpected sys: entry",
				"key", key,
				"hint", "sys entries should never persist; possible sessions.json tampering")
			continue
		}
		r.restoreSessionFromEntry(tx, key, entry)
		if s := tx.Get(key); s != nil {
			if m, ok := marks[costMarkKey{key, s.createdAt.Load()}]; ok {
				s.adoptCostMark(m)
			}
		}
	}
}

// restoreSessionFromEntry rebuilds a single persisted ManagedSession from its
// on-disk storeEntry and publishes it into the router's maps + indexes. The
// caller owns the IsSysKey skip guard and the loadStore range.
func (r *Router) restoreSessionFromEntry(tx sessTx, key string, entry *storeEntry) {
	// Resolve the wrapper that owned this session's backend so the snapshot
	// carries the correct CLI identity after a pure restore (no shim reconnect).
	// Pre-multi-backend entries have empty Backend → router default.
	restoreWrapper, restoreBackendID := r.backends.wrapperFor(entry.Backend)
	cliName, cliVersion := r.backends.CLIName(), r.backends.CLIVersion()
	if restoreWrapper != nil {
		cliName = restoreWrapper.CLIName
		cliVersion = restoreWrapper.CLIVersion
	}
	s := &ManagedSession{
		key:            key,
		prevSessionIDs: entry.PrevSessionIDs,
		exempt:         isExemptKey(key),
		runStore:       r.runs.runs,
		costAcct:       r.runs.cost,
	}
	storeTotalCost(&s.totalCost, entry.TotalCost)
	// Legacy stores (predating cost_spent) seed costSpent from TotalCost so the
	// established total keeps showing; lastCumulativeCost stays 0 there, which
	// is safe — the first post-upgrade raw cumulative is a fresh delta against 0.
	if entry.CostSpent > 0 {
		storeTotalCost(&s.costSpent, entry.CostSpent)
	} else {
		storeTotalCost(&s.costSpent, entry.TotalCost)
	}
	storeTotalCost(&s.lastCumulativeCost, entry.LastCumulativeCost)
	// The store keeps only the USD baseline: a shim-reconnected CLI keeps
	// counting from there, but its per-model rows are unknown until the next
	// result, so the first turn reports no model drill-down.
	s.lastCumulative = costledger.Cumulative{USD: entry.LastCumulativeCost}
	s.modelsBaselineUnknown = entry.LastCumulativeCost > 0
	s.setWorkspace(entry.Workspace)
	s.SetBackend(restoreBackendID)
	// Restore the recorded access profile so a resume relocks the same auth
	// chain rather than re-resolving from a since-changed project binding (RFC §7).
	s.SetAccessProfile(entry.AccessProfile)
	s.SetAccessProfilePinned(entry.AccessProfilePinned)
	s.SetCLIName(cliName)
	s.SetCLIVersion(cliVersion)
	if entry.UserLabel != "" {
		s.SetUserLabel(entry.UserLabel)
	}
	// Empty LabelOrigin in pre-v2.1 stores means "user" to daemons (RFC §7.3),
	// so no default is synthesised here.
	if entry.LabelOrigin != "" {
		s.setLabelOrigin(entry.LabelOrigin)
	}
	// Seed model from the store so the dashboard renders it on post-restart
	// reattach, before the first new turn re-emits system/init.
	if entry.Model != "" {
		s.SetModel(entry.Model)
	}
	// SECURITY: these values feed --model/--effort argv on the next spawn and
	// sessions.json is hand-editable, so re-validate with the same validators
	// as SetSessionTuning / config; drop-with-warn so one corrupt entry cannot
	// block the whole store load (docs/rfc/dashboard-model-effort-control.md §4.3).
	if entry.TuningModel != "" {
		if err := tuningspec.ValidateModel("stored tuning_model", entry.TuningModel); err != nil {
			slog.Warn("dropping invalid persisted tuning_model", "key", entry.Key, "err", err)
		} else {
			s.SetTuningModel(entry.TuningModel)
		}
	}
	if entry.TuningEffort != "" {
		if err := tuningspec.ValidateEffort("stored tuning_effort", entry.TuningEffort); err != nil {
			slog.Warn("dropping invalid persisted tuning_effort", "key", entry.Key, "err", err)
		} else {
			s.SetTuningEffort(entry.TuningEffort)
		}
	}
	s.setCodeChanges(restoredCodeChanges(entry.Key, entry.CodeChanges))
	board := newWorkflowBoard(r.hist.projectsRoot)
	board.setNotify(func() { r.ss.Update(markChanged); r.notifyChange() }, r.BumpVersion)
	board.restore(entry.Key, entry.Workflows, entry.Workspace, time.Now())
	s.workflows.Store(board)
	s.setSessionID(entry.SessionID)
	if entry.LastActive != 0 {
		s.lastActive.Store(entry.LastActive)
	}
	// Sidebar order anchor: prefer persisted CreatedAt, fall back to LastActive
	// for pre-feature stores; if both are zero stamp now so the entry still
	// gets a stable comparator key.
	switch {
	case entry.CreatedAt != 0:
		s.createdAt.Store(entry.CreatedAt)
	case entry.LastActive != 0:
		s.createdAt.Store(entry.LastActive)
	default:
		s.initCreatedAtIfUnset()
	}
	// publishSession funnels attachHistorySource + map insert + index
	// update so the triple-index invariant is a property of the publish step.
	r.publishSession(tx, key, s, false)
	r.kid.Track(entry.SessionID)
	tx.SetID(entry.SessionID, key)
}

// startBackgroundHistoryLoaders starts one history-load goroutine per restored
// session: the naozhi event log first, then the Claude JSONL only when the log
// has no rows for it (see injectRestoredHistory). A shim-managed session waits
// shimGrace (shimReconnectGraceDelay in NewRouter) before its JSONL read so
// ReconnectShims can fill it first. One historyLoadSem bounds all history I/O
// and is not held during the grace wait. The loads finish BEFORE the process's PersistSink is installed,
// so replayed entries are tagged replayPhase=true and dropped. NewRouter-only.
func (r *Router) startBackgroundHistoryLoaders(shimGrace time.Duration) {
	historyLoadSem := make(chan struct{}, historyLoadConcurrency)
	var sessions []*ManagedSession
	r.ss.View(func(v sessView) {
		sessions = make([]*ManagedSession, 0, v.Len())
		for _, s := range v.All() {
			sessions = append(sessions, s)
		}
	})
	var shimKeys map[string]bool
	if r.hist.claudeDir != "" {
		shimKeys = r.backends.shimManagedKeys()
	}
	for _, s := range sessions {
		jsonl := r.hist.claudeDir != "" && s.getSessionID() != ""
		if r.hist.persister == nil && !jsonl {
			continue
		}
		var grace time.Duration
		if jsonl && shimKeys[s.key] {
			grace = shimGrace
		}
		r.hist.wg.Add(1)
		s.historyLoading.Store(true)
		go func() {
			defer r.hist.wg.Done()
			defer s.historyLoading.Store(false)
			if r.hist.loadStartupHistory(s, historyLoadSem, jsonl, grace) {
				r.notifyChange()
			}
		}()
	}
}

// loadStartupHistory is one session's startup load: the event log under sem,
// then, if it had no rows and jsonl is set, the JSONL tail under sem again,
// after a wait of grace when it is non-zero. Reports whether it injected.
func (h *HistoryIO) loadStartupHistory(s *ManagedSession, sem chan struct{}, jsonl bool, grace time.Duration) (injected bool) {
	ctx := h.ctx
	found := false
	if !withHistorySem(ctx, sem, func() {
		found, injected = h.injectEventLogHistory(ctx, s, restoreViaStartup)
	}) || found || !jsonl {
		return injected
	}
	if grace > 0 {
		// NewTimer + Stop (not time.After) so a fast shutdown does not leak a
		// timer per goroutine for the whole grace window.
		graceTimer := time.NewTimer(grace)
		select {
		case <-graceTimer.C:
		case <-ctx.Done():
			graceTimer.Stop()
			return false
		}
		if s.hasInjectedHistory() {
			return false
		}
		slog.Info("shim-managed session missing history after reconnect grace, falling back to JSONL load",
			"key", s.key)
	}
	withHistorySem(ctx, sem, func() {
		if !s.hasInjectedHistory() {
			// SnapshotChainIDs clones under historyMu: a cron stub refresh may
			// reassign the slice header under the table lock (#2055).
			injected = h.injectJSONLHistory(ctx, s, s.SnapshotChainIDs(), restoreViaStartup)
		}
	})
	return injected
}

// withHistorySem runs fn holding a sem slot, or reports false when ctx is
// cancelled first.
func withHistorySem(ctx context.Context, sem chan struct{}, fn func()) bool {
	select {
	case sem <- struct{}{}:
	case <-ctx.Done():
		return false
	}
	defer func() { <-sem }()
	fn()
	return true
}

// Callers of injectRestoredHistory, logged as "via".
const (
	restoreViaStartup       = "startup"
	restoreViaShimReconnect = "shim_reconnect"
	restoreViaShimDrift     = "shim_drift"
)

// injectRestoredHistory fills an empty s with its restored history and
// reports whether this call's inject won. The naozhi event log comes first: it
// keeps images, AskQuestion and tool turns the Claude JSONL tail over ids
// cannot represent, and once it has rows the JSONL is read only for what the
// log missed (fillPersistGaps, fillDowntime). Every
// startup and shim inject goes through here and through InjectHistoryIfEmpty
// (#1812), so whichever caller wins injects the same view, and nothing is
// appended under the gap fill the event-log winner computed.
func (h *HistoryIO) injectRestoredHistory(ctx context.Context, s *ManagedSession, ids []string, via string) bool {
	if found, injected := h.injectEventLogHistory(ctx, s, via); found {
		return injected
	}
	return h.injectJSONLHistory(ctx, s, ids, via)
}

// injectEventLogHistory injects the event-log tail into an empty s, then reads
// the persist_gap fill for it. found reports the log had rows; the inject may
// still lose to another reader of the same log. The sidebar's title and preview
// come from the whole log: a run of subagent events can fill the tail with
// neither a user message nor a reply in it.
func (h *HistoryIO) injectEventLogHistory(ctx context.Context, s *ManagedSession, via string) (found, injected bool) {
	if h.persister == nil {
		return false, false
	}
	all, err := newEventLogLocalSource(h.eventLogDir, s.key).LoadLatest(ctx, math.MaxInt)
	if err != nil || len(all) == 0 {
		return false, false
	}
	entries := all[max(0, len(all)-maxPersistedHistory):]
	if !s.InjectHistoryIfEmpty(entries) {
		return true, false
	}
	slog.Info("loaded session history from naozhi event log",
		"key", s.key, "entries", len(entries), "via", via)
	if len(all) > len(entries) && (loadAtomicString(&s.lastPrompt) == "" || loadAtomicString(&s.lastResponse) == "") {
		prompt, _, response := scanLastSummaries(all)
		fillAtomicString(&s.lastPrompt, prompt)
		fillAtomicString(&s.lastResponse, response)
	}
	// The extra look-back lets a gap record just below the cut count.
	s.fillPersistGaps(ctx, all[max(0, len(all)-2*maxPersistedHistory):], entries[0].Time)
	return true, true
}

// injectJSONLHistory injects the Claude JSONL tail of the ids chain into an
// empty s. No-op without a claudeDir or ids.
func (h *HistoryIO) injectJSONLHistory(ctx context.Context, s *ManagedSession, ids []string, via string) bool {
	if h.claudeDir == "" || len(ids) == 0 {
		return false
	}
	entries := h.loader.LoadHistoryChainTail(ctx, h.claudeDir, ids, s.Workspace(), maxPersistedHistory)
	if len(entries) == 0 || !s.InjectHistoryIfEmpty(entries) {
		return false
	}
	slog.Info("loaded session history from Claude JSONL",
		"key", s.key, "entries", len(entries), "chain", len(ids), "via", via)
	return true
}

// eventLogTail is the newest entries of key's event log, nil without a
// persister. Call it while nothing writes the log: before the shim is dialed.
func (h *HistoryIO) eventLogTail(parent context.Context, key string) []clievent.EventEntry {
	if h.persister == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, shimReconnectTimeout)
	defer cancel()
	// A shim lost while naozhi runs leaves entries the persister still holds;
	// read without them they would look missing.
	if err := h.persister.Flush(ctx); err != nil {
		return nil
	}
	// A bound, not LoadLatest: only the bounded read seeks by the index.
	tail, err := newEventLogLocalSource(h.eventLogDir, key).LoadBefore(ctx, math.MaxInt64, 2*maxPersistedHistory)
	if err != nil {
		return nil
	}
	return tail
}

// fillDowntime adds to s's history and event log what its CLI wrote to the
// transcript while no naozhi was attached: a turn that ended during a restart
// is in neither, and once the log has rows nothing else reads the transcript.
// tail is the event log's tail, read before the shim was dialed at dialed.
//
// User messages are left out: naozhi logged each before sending it, and the
// transcript does not say which the gateway sent, so one restored from there
// would read as the user's own.
//
// A reply counts only when the shim replayed it: a replayed frame never comes
// live as well, and a line the CLI wrote to the transcript alone was no reply.
// Without a replay (nil), and for what is no reply, the time decides: past
// dialed it may come live.
//
// It must run after s's history was restored and before s gets a process: the
// entries go to the log here and into the process with the rest of its
// replayed history, which no result sink or push sees.
//
// Claude only: a kiro transcript does not date its replies. See
// fillReplayedTurn for the others.
func (h *HistoryIO) fillDowntime(parent context.Context, s *ManagedSession, key, backendID string, tail []clievent.EventEntry, dialed time.Time, replays []shim.ServerMsg, proto cli.Protocol) {
	ms, ok := s.loadHistorySource().(*merged.Source)
	if !ok || len(tail) == 0 || cmp.Or(backendID, "claude") != "claude" {
		return
	}
	ctx, cancel := context.WithTimeout(parent, shimReconnectTimeout)
	defer cancel()
	fill := ms.TailFill(ctx, tail, time.Now().UnixMilli(), maxPersistedHistory)
	var replayed map[string]bool
	fill = slices.DeleteFunc(fill, func(e clievent.EventEntry) bool {
		switch {
		case e.Type == clievent.KindUser:
			return true
		case e.Type != clievent.KindText || replays == nil:
			return e.Time > dialed.UnixMilli()
		}
		if replayed == nil {
			replayed = replayedTexts(proto, replays)
		}
		return !replayed[e.Detail]
	})
	h.storeDowntime(ctx, s, key, fill)
}

// fillReplayedTurn is fillDowntime for a backend whose reply comes in chunks
// (kiro, codex): the texts of the last turn that ended in the replay and the
// log lacks. Their times are unknown but before dialed. What the turn has not
// finished saying yet comes live, from the process.
func (h *HistoryIO) fillReplayedTurn(parent context.Context, s *ManagedSession, key string, tail []clievent.EventEntry, dialed time.Time, replays []shim.ServerMsg, proto cli.Protocol, sessionID string) {
	if len(tail) == 0 {
		return
	}
	texts, ended := cli.ReplayedTurnTexts(proto, sessionID, replays)
	entries := make([]clievent.EventEntry, 0, len(texts))
	for i, text := range texts {
		for _, e := range cli.EventEntriesFromEventAt(clievent.Event{Type: "assistant", Message: &clievent.AssistantMessage{
			Content: []clievent.ContentBlock{{Type: "text", Text: text}},
		}}, dialed.UnixMilli()-int64(len(texts)-i)) {
			e.UUID = textutil.DeriveLegacyUUID(e.Time, e.Type, e.Summary, e.Detail)
			entries = append(entries, e)
		}
	}
	entries = notLogged(entries, tail, ended)
	if len(entries) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(parent, shimReconnectTimeout)
	defer cancel()
	h.storeDowntime(ctx, s, key, entries)
}

// notLogged returns the texts of the last replayed turn that tail, the event
// log's, does not hold. The naozhi that logged it left at some point of the
// turn, so those are the ones after the last it did log.
func notLogged(texts, tail []clievent.EventEntry, ended bool) []clievent.EventEntry {
	if len(texts) == 0 {
		return nil
	}
	turn := len(tail)
	for turn > 0 && tail[turn-1].Type != clievent.KindUser {
		turn--
	}
	next := 0
	for _, e := range tail[turn:] {
		if e.Type == clievent.KindResult && ended {
			return nil
		}
		if e.Type != clievent.KindText {
			continue
		}
		if i := slices.IndexFunc(texts[next:], func(t clievent.EventEntry) bool { return t.Detail == e.Detail }); i >= 0 {
			next += i + 1
		}
	}
	if next > 0 {
		return texts[next:]
	}
	if turn == 0 {
		// The turn began before tail does: what it logged first is unknown.
		return nil
	}
	if ended {
		// The CLI may not have answered the last message with a frame yet:
		// the replayed turn is then the one before it, logged when it ended.
		for _, e := range slices.Backward(tail[:turn-1]) {
			if e.Type == clievent.KindText {
				if strings.HasSuffix(e.Detail, texts[len(texts)-1].Detail) {
					return nil
				}
				break
			}
		}
	}
	return texts
}

// storeDowntime adds fill to s's event log and history.
func (h *HistoryIO) storeDowntime(ctx context.Context, s *ManagedSession, key string, fill []clievent.EventEntry) {
	if len(fill) == 0 || !h.appendToEventLog(ctx, s, key, fill) {
		return
	}
	// An empty history means its load failed; filled now it would keep the
	// startup loader from injecting the rest.
	if s.hasInjectedHistory() {
		s.InjectHistory(fill)
		// The inject keeps the preview the older history set; without a
		// process (drift) nothing else would move it to the reply restored.
		if _, _, response := scanLastSummaries(fill); response != "" {
			storeAtomicString(&s.lastResponse, response)
		}
	}
	slog.Info("restored what the CLI wrote while naozhi was not attached", "key", key, "entries", len(fill))
}

// appendToEventLog writes entries to key's event log unless s was removed
// (bindUnlessRetired), and reports whether it did.
func (h *HistoryIO) appendToEventLog(ctx context.Context, s *ManagedSession, key string, entries []clievent.EventEntry) bool {
	h.awaitRetire(ctx, key, retireWaitMax)
	h.retireMu.Lock()
	defer h.retireMu.Unlock()
	if s.historyRetired {
		return false
	}
	newEventLogSink(h.persister.SinkFor(key), nil, "")(entries, false)
	return true
}

// replayedTexts is the set of reply texts in a shim replay, cut as the
// transcript's readers cut them.
func replayedTexts(proto cli.Protocol, replays []shim.ServerMsg) map[string]bool {
	out := map[string]bool{}
	for _, m := range replays {
		if m.Type != "replay" || !strings.Contains(m.Line, `"type":"assistant"`) {
			continue
		}
		events, _, err := proto.ReadEvent(m.Line)
		if err != nil {
			continue
		}
		for _, ev := range events {
			if ev.Message == nil {
				continue
			}
			for _, b := range ev.Message.Content {
				if b.Type == "text" {
					out[textutil.TruncateRunes(b.Text, history.DetailMaxRunes)] = true
				}
			}
		}
	}
	return out
}
