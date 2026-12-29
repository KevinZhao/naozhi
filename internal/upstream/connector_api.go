package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"

	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/node"
	"github.com/naozhi/naozhi/internal/session/sessionview"
)

// Planner is what this node serves the primary of its Planner
// (docs/rfc/remote-planner.md §4): API answers the `api` RPC from a mux
// holding only node.IsAPIRoute, without the dashboard's auth chain (the link
// is the primary's credential); Purpose stamps fetch_sessions' snapshots as
// /api/sessions stamps them, so a dispatched session groups as one on the
// primary too, and Stamp the rest of what /api/sessions adds to a row (its
// project and health). PutAway reads the record of a dispatched session put
// away (dashboard/session.PutAwaySource), for fetch_events once the router no
// longer has it; nil reads none. A nil API means no Planner runs here:
// node.CapPlanner is not advertised and `api` answers unknown method.
type Planner struct {
	API     http.Handler
	Purpose func(key string) (purpose, title string)
	Stamp   func(snaps []sessionview.SessionSnapshot)
	PutAway func(ctx context.Context, key string, beforeMS int64, limit int) (entries []clievent.EventEntry, more, ok bool)
}

// ServePlanner wires the Planner RPC, the snapshots' stamps and the put-away
// records; call it before Run.
func (c *Connector) ServePlanner(p Planner) { c.planner = p }

// listSessions is fetch_sessions' answer: the router's snapshots stamped as
// /api/sessions stamps them, in key order so an unchanged list answers the
// same bytes and the primary's etag (node.AnswerListFetch) holds from one poll
// to the next.
func (c *Connector) listSessions() []sessionview.SessionSnapshot {
	snaps := c.router.ListSessions()
	slices.SortFunc(snaps, func(a, b sessionview.SessionSnapshot) int { return strings.Compare(a.Key, b.Key) })
	if c.planner.Purpose != nil {
		for i := range snaps {
			snaps[i].Purpose, snaps[i].PurposeTitle = c.planner.Purpose(snaps[i].Key)
		}
	}
	if c.planner.Stamp != nil {
		c.planner.Stamp(snaps)
	}
	return snaps
}

// putAwayEvents is fetch_events' answer for a session put away, in the shape
// one in the router gets. Its record no longer grows, so a catch-up (after > 0)
// is empty rather than the error the primary would log on every poll. ok is
// false when key is no such session.
func (c *Connector) putAwayEvents(ctx context.Context, key string, after, before int64, limit int) (res json.RawMessage, ok bool, err error) {
	if c.planner.PutAway == nil {
		return nil, false, nil
	}
	paged := before > 0 || limit > 0
	if limit <= 0 || limit > maxEventsPageLimit {
		limit = maxEventsPageLimit
	}
	entries, more, ok := c.planner.PutAway(ctx, key, before, limit)
	if !ok {
		return nil, false, nil
	}
	if after > 0 || entries == nil {
		entries = []clievent.EventEntry{}
	}
	if after <= 0 && paged {
		res, err = marshalResult(eventsPageResult{Events: clievent.ForWire(entries), HasMore: more})
	} else {
		res, err = marshalResult(clievent.ForWire(entries))
	}
	return res, true, err
}

// handleAPI runs one `api` call on the Planner routes. The node checks the
// route itself, whatever the primary checked.
func (c *Connector) handleAPI(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	if c.planner.API == nil {
		return nil, fmt.Errorf("unknown method: %q", "api")
	}
	var req node.APIRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, fmt.Errorf("api params: %w", err)
	}
	if err := node.CheckAPIRequest(req); err != nil {
		return marshalResult(node.APIResponse{Status: http.StatusNotFound, Body: []byte(`{"error":"not found"}`)})
	}
	u := &url.URL{Path: req.Path, RawQuery: req.Query}
	hr, err := http.NewRequestWithContext(ctx, req.Method, u.String(), bytes.NewReader(req.Body))
	if err != nil {
		return nil, fmt.Errorf("api request: %w", err)
	}
	if len(req.Body) > 0 {
		hr.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	c.planner.API.ServeHTTP(rec, hr)
	return marshalResult(node.APIResponse{Status: rec.Code, Body: rec.Body.Bytes()})
}
