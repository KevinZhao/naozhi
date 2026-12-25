package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"github.com/naozhi/naozhi/internal/datadir"
	"github.com/naozhi/naozhi/internal/osutil"
	"github.com/naozhi/naozhi/internal/planner/scout"
	"github.com/naozhi/naozhi/internal/session/sessionview"
)

// Tools is the back Planner's built-in tool set: the file reads and CC's own
// cross-session channel. Bash for gh's reads (ghRead) and the MCP servers'
// read tools come on top (scope, docs/rfc/planner.md D129). The front has
// what any session has (frontScope, D149).
//
// ToolSearch is what lets the CLI defer the MCP tools' definitions: without it
// every one of the servers' tools is defined in each call, some 100k tokens.
var Tools = []string{"Read", "Grep", "Glob", "ListAgents", "SendMessage", "ToolSearch"}

// The servers the back Planner reads the web and the internal pages through,
// by their names in cli.mcp_config.
const (
	serverExa       = "exa"
	serverAgentCore = "agentcore-websearch"
	serverBuilder   = "builder-mcp"
)

// mcpServers are the MCP servers the back Planner reads through, by their
// names in cli.mcp_config: the scout's and the web's.
var mcpServers = []string{scout.ServerOutlook, scout.ServerSlack, scout.ServerAsana,
	serverExa, serverAgentCore, serverBuilder}

// moreRead are read tools the back Planner has beyond the scout's, by the
// names the servers list (tools/list, checked 2026-11-10 / 11-20): the web
// search and fetch, and what a question asked in conversation needs and a
// scout run does not. Of builder-mcp's many tools (Taskei, CR, ticket
// writes among them) only these reads.
var moreRead = map[string][]string{
	scout.ServerOutlook: {"calendar_availability"},
	scout.ServerSlack:   {"get_canvas_content"},
	scout.ServerAsana:   {"asana___AsanaSearch", "asana___GetProject", "asana___GetTasksFromProject", "asana___GetSubtasksForTask"},
	serverExa:           {"web_search_exa", "web_fetch_exa"},
	serverAgentCore:     {"web-search-tool___WebSearch"},
	serverBuilder:       {"ReadInternalWebsites", "InternalSearch", "InternalCodeSearch", "TicketingReadActions", "SearchAcronymCentral"},
}

// ghRead are the Bash commands the back Planner may run: gh's reads of pull
// requests, issues, runs and releases, so it tells a PR's or a run's state
// from GitHub rather than from a report. `gh api` is left out: it writes.
// The CLI splits a compound command and checks each part, so a rule does
// not carry what is chained after it, and it holds the Read deny rules
// against the file commands it lets through unasked (cat, ls, head; checked
// on 2026-11-20 with the Planner's own settings file).
var ghRead = []string{
	"Bash(gh pr view:*)", "Bash(gh pr list:*)", "Bash(gh pr checks:*)", "Bash(gh pr diff:*)", "Bash(gh pr status:*)",
	"Bash(gh issue view:*)", "Bash(gh issue list:*)",
	"Bash(gh run list:*)", "Bash(gh run view:*)",
	"Bash(gh release list:*)", "Bash(gh release view:*)",
	"Bash(gh repo view:*)", "Bash(gh search:*)",
}

// mcpRead and mcpWrite are the Planner's read tools of servers, and the
// write tools denied by name, as the CLI names them, in server order.
func mcpRead(servers []string) (read, write []string) {
	for _, s := range servers {
		for _, t := range slices.Concat(scout.ReadTools(s), moreRead[s]) {
			read = append(read, scout.MCPTool(s, t))
		}
		for _, t := range scout.WriteTools(s) {
			write = append(write, scout.MCPTool(s, t))
		}
	}
	return read, write
}

// scope is what a Planner session's process starts with beyond its fixed
// spec: its tools, its permission rules and its MCP servers. All of it rides
// in the spawn options; a live process started on another is restarted on its
// conversation once idle (refreshScope), so the front the upgrade to D149
// finds on the read tools takes a session's own then.
type scope struct {
	tools, allow, deny []string
	// inbound is the session's crossSessionInbound: a live process started
	// on another is restarted, so the front takes "hold" at the upgrade.
	inbound string
	// mcpPath is the --mcp-config written for it, "" with no server; mcpSum
	// is that file's content hash, so a rotated key restarts the process too.
	mcpPath, mcpSum string
	// base is what else of Config.Base the front's argv carries. The front
	// has no idle expiry to take a change of the general agent's at, as the
	// sessions it is modelled on do, so a change of these restarts it too.
	base []string
}

// sum fingerprints s for agent.json (persisted.Scope).
func (s scope) sum() string {
	h := sha256.New()
	for _, part := range [][]string{s.tools, s.allow, s.deny, {s.mcpPath, s.mcpSum, s.inbound}} {
		for _, v := range part {
			h.Write([]byte(v))
			h.Write([]byte{0})
		}
		h.Write([]byte{1})
	}
	// Only the front's: the back's fingerprint stays what its live process
	// was recorded with.
	for _, v := range s.base {
		h.Write([]byte(v))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// apply puts s into opts.
func (s scope) apply(opts *sessionview.AgentOpts) {
	opts.Tools, opts.PermissionsAllow, opts.PermissionsDeny, opts.MCPConfig = s.tools, s.allow, s.deny, s.mcpPath
}

// frontScope is the front's scope: what a session the user opens starts with
// (Config.Base: every built-in tool, the router-wide MCP servers and
// permission mode), and the credential deny rules on top. They are rules on
// the read tools; that a shell command is held to them under the mode a
// session runs in is not relied on. They slow the front down, and are no
// boundary (§15.24, D149).
func (a *Agent) frontScope() scope {
	b := a.cfg.Base
	return scope{tools: b.Tools, allow: b.PermissionsAllow, mcpPath: b.MCPConfig, inbound: a.pol.inbound,
		deny: slices.Concat(b.PermissionsDeny, frontDeny, a.denyRules(a.cfg.Workspaces.LocalAliases())),
		base: append([]string{b.SystemPrompt, b.AccessProfile}, a.frontArgs()...)}
}

// frontDeny are the tools the front is left without. AskUserQuestion: its
// card's answer goes to the session the card is shown in, and the Planner
// page shows the front's conversation outside any session's pane, so an
// answer picked there would reach whichever session was open last. The front
// asks in its reply, or with an ask block. A rule naming a tool takes it out
// of the CLI's tool list under any permission mode (checked 2026-11-30, CLI
// 2.1.330, which offers this one to no headless session anyway).
var frontDeny = []string{"AskUserQuestion"}

// baseArgs are the general agent's extra arguments as the front takes them:
// none when that agent runs on another backend (Config.Base.DefaultBackend),
// whose flags the claude CLI would not start with.
func (a *Agent) baseArgs() []string {
	if b := a.cfg.Base.DefaultBackend; b != "" && b != backendClaude {
		return nil
	}
	return a.cfg.Base.ExtraArgs
}

// scope reads the session's scope as it is now. The back's is the read rules
// over the registered workspaces, and the read tools of the servers
// cli.mcp_config defines, whose cut-down copy it writes when it changed.
// Without servers (no cli.mcp_config, or none of mcpServers in it) it has its
// built-in tools only; Bash comes with the naozhi-owned settings file alone
// (Config.OwnSettings).
func (a *Agent) scope() scope {
	if !a.cfg.Back {
		return a.frontScope()
	}
	allow, deny := a.readRules()
	s := scope{tools: slices.Clone(Tools), allow: allow, deny: deny, inbound: a.pol.inbound}
	if a.cfg.OwnSettings {
		s.tools = append(s.tools, "Bash")
		s.allow = append(s.allow, ghRead...)
	}
	if !a.cfg.Enabled || a.cfg.MCPConfig == "" {
		return s
	}
	data, servers, err := scout.CutMCPConfig(a.cfg.MCPConfig, mcpServers)
	if err != nil {
		// Every reconcile comes here: not worth a warning each minute.
		slog.Debug("planner: MCP servers unavailable; built-in tools only", "err", err)
		return s
	}
	path := a.cfg.Layout.PlannerMCPConfigPath()
	if old, err := os.ReadFile(path); err != nil || !bytes.Equal(old, data) {
		if err := datadir.EnsureDir(filepath.Dir(path)); err != nil {
			slog.Warn("planner: MCP config directory", "err", err)
			return s
		}
		if err := osutil.WriteFileAtomic(path, data, 0o600); err != nil {
			slog.Warn("planner: write MCP config", "path", path, "err", err)
			return s
		}
	}
	read, write := mcpRead(servers)
	sum := sha256.Sum256(data)
	s.tools = append(s.tools, read...)
	s.allow = append(s.allow, read...)
	s.deny = append(s.deny, write...)
	s.mcpPath, s.mcpSum = path, hex.EncodeToString(sum[:])
	return s
}
