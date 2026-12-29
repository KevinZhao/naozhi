package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/monitor/health"
	"github.com/naozhi/naozhi/internal/project"
	"github.com/naozhi/naozhi/internal/session"
	"github.com/naozhi/naozhi/internal/session/sessionview"
)

// What a node hands the primary is what its own page gets: a row's project
// and health, and the record of a dispatched session put away.
func TestNodePlanner_StampsRowsAndReadsPutAway(t *testing.T) {
	root := t.TempDir()
	demo := filepath.Join(root, "demo")
	if err := os.Mkdir(demo, 0o755); err != nil {
		t.Fatal(err)
	}
	mgr, err := project.NewManager(root, project.PlannerDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Scan(); err != nil {
		t.Fatal(err)
	}
	const known, loose, away = "dashboard:direct:1:general", "dashboard:direct:2:general", "task:aaaaaaaaaaaa"
	opts := ServerOptions{
		Addr:           ":0",
		Router:         session.NewRouter(session.RouterConfig{}),
		Backend:        "claude",
		ProjectManager: mgr,
		Health: func() health.Snapshot {
			return health.Snapshot{Units: []health.Unit{{ID: known, State: health.Failed, Since: time.UnixMilli(1000)}}}
		},
		PutAway: frontPutAway{away: {{Time: 1000, Type: "text"}}},
	}
	srv := NewWithOptions(opts)
	t.Cleanup(srv.appCancel)
	p := srv.NodePlanner()

	rows := []sessionview.SessionSnapshot{{Key: known, Workspace: demo}, {Key: loose, Workspace: "/elsewhere/other"}}
	p.Stamp(rows)
	if rows[0].Project != "demo" || rows[0].ProjectFallback {
		t.Errorf("registered workspace: project %q fallback %v", rows[0].Project, rows[0].ProjectFallback)
	}
	if h := rows[0].Health; h == nil || h.State != string(health.Failed) {
		t.Errorf("health = %+v, want failed", h)
	}
	if rows[1].Project != "other" || !rows[1].ProjectFallback || rows[1].Health != nil {
		t.Errorf("unregistered workspace: %+v", rows[1])
	}
	if es, _, ok := p.PutAway(context.Background(), away, 0, 50); !ok || len(es) != 1 {
		t.Errorf("put-away record = %v, %v", es, ok)
	}

	opts.PutAway = nil
	bare := NewWithOptions(opts)
	t.Cleanup(bare.appCancel)
	if bare.NodePlanner().PutAway != nil {
		t.Error("no record source: PutAway must stay nil")
	}
}
