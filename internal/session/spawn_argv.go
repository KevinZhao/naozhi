package session

import "github.com/naozhi/naozhi/internal/cli"

// LaunchSpec is the per-session launch spec a shim.SpawnOverlay carries, in
// the form ArgvSpawnOptions renders: the overlay's flag-bearing fields plus
// the per-session settings file its settings overrides resolved to.
// launchSpecFor builds it for both the spawn and the drift check.
type LaunchSpec struct {
	Tools []string
	// PermissionMode "" keeps the router-wide mode (cli.PermissionModeByName).
	PermissionMode  string
	Name            string
	StrictMCPConfig bool
	// MCPConfigFile is the session's own --mcp-config, in place of the
	// router-wide one; "" keeps that.
	MCPConfigFile string
	// SettingsFile is the per-session settings path, "" when the session has
	// no settings overrides.
	SettingsFile string
	// ProjectSettings loads the workspace's project settings (CLAUDE.md,
	// .claude/); every session but the Planner's and the one-shot ones.
	ProjectSettings bool
}

// ArgvSpawnOptions builds the SpawnOptions subset that Protocol.BuildArgs turns
// into argv. THE one place it is built: the real spawn (reserveSpawn), the
// arg-drift comparison (driftCompareArgs) and `naozhi config check --effective`
// all come through here, so a field set on one path only cannot make them
// disagree. An argv-bearing field missing from the spawn side reads as permanent
// drift and kills every surviving shim on each naozhi restart; missing from the
// report side, it makes `config check` describe a spawn that never happens.
//
// The inputs are positional on purpose: a caller that forgets one does not
// compile. Add new argv-bearing fields HERE, not at a call site. debugFile is a
// parameter because spawn hardens the file and the other two paths stay read-only.
func ArgvSpawnOptions(model, effort, debugFile, systemPrompt string, extraArgs []string, launch LaunchSpec, settingsFile, mcpConfigFile string, permissionMode cli.PermissionMode) cli.SpawnOptions {
	if launch.PermissionMode != "" {
		permissionMode = cli.PermissionModeByName(launch.PermissionMode)
	}
	// --strict-mcp-config still loads the --mcp-config file, so a strict
	// session gets none: it is meant to have no MCP servers at all.
	if launch.StrictMCPConfig {
		mcpConfigFile = ""
	}
	if launch.MCPConfigFile != "" {
		mcpConfigFile = launch.MCPConfigFile
	}
	return cli.SpawnOptions{
		Model:              model,
		Effort:             effort,
		ExtraArgs:          extraArgs,
		DebugFile:          debugFile,
		AppendSystemPrompt: systemPrompt,
		// "" unless the operator opted into naozhi-owned isolated settings
		// (RFC naozhi-owned-settings-v3); only ClaudeProtocol acts on it.
		SettingsFile: settingsFile,
		// "" unless the operator configured cli.mcp_config; only ClaudeProtocol acts on it.
		MCPConfigFile: mcpConfigFile,
		// cli.permission_mode unless the session overrides it; only ClaudeProtocol acts on it.
		PermissionMode: permissionMode,
		// Per-session launch spec; only ClaudeProtocol acts on it.
		Tools:               launch.Tools,
		Name:                launch.Name,
		StrictMCPConfig:     launch.StrictMCPConfig,
		SessionSettingsFile: launch.SettingsFile,
		ProjectSettings:     launch.ProjectSettings,
	}
}

// argvSpawnOptions is ArgvSpawnOptions with the router-owned paths and
// permission mode filled in from the spawn facet.
func (c *spawnConfig) argvSpawnOptions(model, effort, debugFile, systemPrompt string, extraArgs []string, launch LaunchSpec) cli.SpawnOptions {
	return ArgvSpawnOptions(model, effort, debugFile, systemPrompt, extraArgs, launch, c.naozhiSettingsFile, c.mcpConfigFile, c.permissionMode)
}
