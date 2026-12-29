package config

// IsolationConfig is for an isolated instance: one whose state root is not
// ~/.naozhi in the account's own home (a temporary HOME or store_path). Such
// an instance runs no scheduled job that reads an outside source — the scout
// and its pre-meeting briefs, the cron jobs' scheduled runs — never
// installs an update, and shows its notifications on its own dashboard only
// (no system notification, no Web Push), so a test instance started from a
// copy of the real config and state neither reads the user's mail, replaces
// the binary it shares nor tells the user that their naozhi crashed.
// A manual cron run still goes.
type IsolationConfig struct {
	// RunSchedules does all of it anyway, as on the account's own instance.
	RunSchedules bool `yaml:"run_schedules,omitempty"`
}
