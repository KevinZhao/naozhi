package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/naozhi/naozhi/internal/cli"
	"github.com/naozhi/naozhi/internal/config"
	"github.com/naozhi/naozhi/internal/cron"
	"github.com/naozhi/naozhi/internal/session"
	"github.com/naozhi/naozhi/internal/sessionkey"
)

// TestBuildAgentOpts covers the cfg.Agents → session/cron map translation
// extracted from main() in R237-ARCH-8 (#590): fields copy through, the
// cron view is the toCronAgentOpts projection, and both maps are non-nil
// even for an empty config.
func TestBuildAgentOpts(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Agents: map[string]config.AgentConfig{
			"general": {Model: "sonnet", Args: []string{"--foo"}},
			// Effort here also exercises the cron round-trip below via the
			// DeepEqual projection check: dropping it from either adapter
			// direction breaks that comparison.
			"planner": {Model: "opus", Effort: "max"},
			// #2493: agents[].system_prompt must survive both hops too.
			"reviewer": {Model: "sonnet", SystemPrompt: "You are a code review expert.", AccessProfile: "personal", Backend: "kiro"},
		},
	}
	agents, cronAgents := buildAgentOpts(cfg)

	// #3106: without this hop the agent's sessions spawn on the default
	// account while config check reports the pinned one.
	if got := agents["reviewer"].AccessProfile; got != "personal" {
		t.Errorf("agents[reviewer].AccessProfile = %q, want personal", got)
	}
	if got := agents["general"].AccessProfile; got != "" {
		t.Errorf("agents[general].AccessProfile = %q, want empty (unset in config)", got)
	}
	// Cron runs the agent's jobs on the same account (the cron → session half
	// lives in internal/wireup/cron_router_adapter_test.go).
	if got := cronAgents["reviewer"].AccessProfile; got != "personal" {
		t.Errorf("cronAgents[reviewer].AccessProfile = %q, want personal", got)
	}

	// agents[].backend is the agent tier, not the explicit one: as Backend it
	// would outrank the dashboard pick and resume continuity. Cron has no
	// picker, so there it becomes the job's backend.
	if got := agents["reviewer"]; got.DefaultBackend != "kiro" || got.Backend != "" {
		t.Errorf("agents[reviewer] Backend=%q DefaultBackend=%q, want \"\"/kiro", got.Backend, got.DefaultBackend)
	}
	if got := cronAgents["reviewer"].Backend; got != "kiro" {
		t.Errorf("cronAgents[reviewer].Backend = %q, want kiro", got)
	}

	if got := agents["reviewer"].SystemPrompt; got != "You are a code review expert." {
		t.Errorf("agents[reviewer].SystemPrompt = %q, want the configured prompt", got)
	}
	if got := cronAgents["reviewer"].SystemPrompt; got != "You are a code review expert." {
		t.Errorf("cronAgents[reviewer].SystemPrompt = %q, want the configured prompt", got)
	}
	delete(agents, "reviewer")
	delete(cronAgents, "reviewer")

	if len(agents) != 2 || len(cronAgents) != 2 {
		t.Fatalf("len(agents)=%d len(cronAgents)=%d, want 2/2", len(agents), len(cronAgents))
	}
	if got := agents["general"]; got.Model != "sonnet" || len(got.ExtraArgs) != 1 || got.ExtraArgs[0] != "--foo" {
		t.Errorf("agents[general] = %+v, want model=sonnet args=[--foo]", got)
	}
	// agents[].effort must survive the config → session.AgentOpts hop; without
	// it the per-agent tier silently never reaches spawn.
	if got := agents["planner"].Effort; got != "max" {
		t.Errorf("agents[planner].Effort = %q, want max", got)
	}
	if got := agents["general"].Effort; got != "" {
		t.Errorf("agents[general].Effort = %q, want empty (unset in config)", got)
	}
	// The cron projection must carry it too, so a job scheduled for that agent
	// inherits the tier. (The cron → session half lives in
	// internal/wireup/cron_router_adapter_test.go, which owns that function.)
	if got := cronAgents["planner"].Effort; got != "max" {
		t.Errorf("cronAgents[planner].Effort = %q, want max", got)
	}
	if agents["planner"].Model != "opus" {
		t.Errorf("agents[planner].Model = %q, want opus", agents["planner"].Model)
	}
	// cron view must agree with the dedicated translator for each id.
	for id, a := range agents {
		if !reflect.DeepEqual(cronAgents[id], toCronAgentOpts(a)) {
			t.Errorf("cronAgents[%q] = %+v, want toCronAgentOpts projection", id, cronAgents[id])
		}
	}

	// Empty config: non-nil empty maps (main ranges over them unconditionally).
	emptyAgents, emptyCron := buildAgentOpts(&config.Config{})
	if emptyAgents == nil || emptyCron == nil {
		t.Fatalf("buildAgentOpts(empty) returned nil map(s): %v / %v", emptyAgents, emptyCron)
	}
	if len(emptyAgents) != 0 || len(emptyCron) != 0 {
		t.Errorf("buildAgentOpts(empty) = %d/%d entries, want 0/0", len(emptyAgents), len(emptyCron))
	}
}

// The front Planner starts from the general agent's options and runs on
// claude. It takes that agent's arguments only when they are claude's, so it
// is told the backend the agent runs on: the one the agent names, else the
// router's default.
func TestPlannerBase(t *testing.T) {
	t.Parallel()
	agents, _ := buildAgentOpts(&config.Config{Agents: map[string]config.AgentConfig{
		"general":  {Args: []string{"--foo"}, SystemPrompt: "约定"},
		"reviewer": {Args: []string{"--bar"}, Backend: "codex"},
	}})
	if b := plannerBase(agents, "kiro"); b.DefaultBackend != "kiro" || !reflect.DeepEqual(b.ExtraArgs, []string{"--foo"}) || b.SystemPrompt != "约定" {
		t.Errorf("general naming no backend on a kiro router = %+v, want its options on kiro", b)
	}
	agents["general"] = agents["reviewer"]
	if b := plannerBase(agents, "claude"); b.DefaultBackend != "codex" {
		t.Errorf("general on codex = %+v, want the backend it names", b)
	}
	if b := plannerBase(nil, "claude"); b.DefaultBackend != "claude" || len(b.ExtraArgs) != 0 {
		t.Errorf("no general agent = %+v, want the router's default and nothing else", b)
	}
}

// The front Planner passes --system-prompt-snapshot only to a claude CLI
// whose help lists it: the claude backend's binary (cli.path, or the claude
// entry of cli.backends), whatever backend is the router's default. With the
// Planner off nothing is run, and with no claude backend there is nothing to
// ask.
func TestPlannerPromptFresh(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	dir := t.TempDir()
	asked := filepath.Join(dir, "asked")
	fake := func(name, help string) *cli.Wrapper {
		path := filepath.Join(dir, name)
		script := "#!/bin/sh\n: >> " + asked + "\n[ \"$1\" = --help ] && printf '" + help + "\\n'\n"
		if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		return &cli.Wrapper{BackendID: "claude", CLIPath: path}
	}
	newer := fake("newer", "  --system-prompt-snapshot <on|off>  Record the system prompt")
	older := fake("older", "  --system-prompt <prompt>  System prompt to use")
	// Another backend's binary lists the flag: it is not the one asked.
	other := fake("other", "  --system-prompt-snapshot <on|off>  Record the system prompt")
	runtimes := func(claude *cli.Wrapper) map[string]session.BackendRuntime {
		m := map[string]session.BackendRuntime{"kiro": {Wrapper: other}}
		if claude != nil {
			m["claude"] = session.BackendRuntime{Wrapper: claude}
		}
		return m
	}
	ctx := context.Background()
	if plannerPromptFresh(ctx, false, runtimes(newer)) {
		t.Error("the Planner off: the flag is passed")
	}
	if plannerPromptFresh(ctx, true, runtimes(nil)) {
		t.Error("no claude backend: the flag is passed")
	}
	if _, err := os.Stat(asked); err == nil {
		t.Fatal("a CLI was run with the Planner off, or one that is not claude's")
	}
	if !plannerPromptFresh(ctx, true, runtimes(newer)) {
		t.Error("a claude CLI listing the flag: not passed")
	}
	if plannerPromptFresh(ctx, true, runtimes(older)) {
		t.Error("a claude CLI without the flag: passed, and the front would not start")
	}
}

// The routing main hands to both the server and the upstream connector carries
// the resolver with the cron access-profile lookup: without it the server
// falls back to a resolver that lets a profile-pinned cron key go remote.
func TestBuildRouting_ResolverCarriesCronProfile(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Agents:        map[string]config.AgentConfig{"general": {}, "reviewer": {AccessProfile: "personal"}},
		AgentCommands: map[string]string{"review": "reviewer"},
	}
	agents, cronAgents := buildAgentOpts(cfg)
	sched := cron.NewScheduler(cron.SchedulerConfig{MaxJobs: 2, AllowNilRouter: true}, cron.SchedulerDeps{
		Agents: cronAgents, AgentCommands: cfg.AgentCommands,
	})
	job := &cron.Job{Schedule: "@every 30m", Prompt: "/review the diff", Paused: true}
	if err := sched.AddJob(job); err != nil {
		t.Fatalf("AddJob: %v", err)
	}

	routing := buildRouting(cfg, agents, nil, sched)
	if routing.Resolver == nil {
		t.Fatal("buildRouting left Resolver nil: the server would build its own, without the cron lookup")
	}
	if got := routing.Resolver.AccessProfileForKey(sessionkey.CronKey(job.ID)); got != "personal" {
		t.Errorf("cron key access profile = %q, want the routed agent's %q", got, "personal")
	}
	if !reflect.DeepEqual(routing.Agents, agents) || !reflect.DeepEqual(routing.AgentCommands, cfg.AgentCommands) {
		t.Errorf("routing maps = %v / %v, want the agents and cfg.AgentCommands", routing.Agents, routing.AgentCommands)
	}
}
