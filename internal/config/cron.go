package config

import (
	"strings"
	"time"
)

type CronConfig struct {
	StorePath        string `yaml:"store_path"`
	MaxJobs          int    `yaml:"max_jobs"`
	ExecutionTimeout string `yaml:"execution_timeout"`
	// Timezone is the IANA name (e.g. "Asia/Shanghai") for cron expressions
	// and, at startup, for the process's local time.
	// Empty or "Local" uses local time (respects $TZ); "UTC" forces UTC.
	Timezone string `yaml:"timezone"`
	// NotifyDefault is the fallback IM target for jobs with Notify=true but no
	// per-job target; empty fields disable the default.
	NotifyDefault CronNotifyTarget `yaml:"notify_default,omitempty"`
	// JitterMax caps the random delay before each tick to flatten on-the-hour
	// bursts. Default 2m; "0" disables. Effective jitter is min(JitterMax,
	// period/4); TriggerNow bypasses it (docs/rfc/cron-v2-polish.md §3.2).
	JitterMax string `yaml:"jitter_max,omitempty"`
	// AutoPauseAfterFailures pauses a job after this many consecutive failed
	// or timed-out runs; a transient backend failure does not count, though
	// this many transient failures spanning 6h pause the job too. 0/omitted =
	// default 5; negative disables auto-pause.
	AutoPauseAfterFailures int `yaml:"auto_pause_after_failures,omitempty"`
}

// CronNotifyTarget identifies an IM channel used as the fallback delivery
// target for cron job completion notifications.
type CronNotifyTarget struct {
	Platform string `yaml:"platform"` // "feishu" / "slack" / "discord" / "weixin"
	ChatID   string `yaml:"chat_id"`
}

// ParseExecutionTimeout returns the cron execution timeout duration (cached after Load).
func (c *Config) ParseExecutionTimeout() time.Duration {
	return c.cachedExecTimeout
}

// ParseCronTimezone returns the *time.Location used for cron schedule evaluation.
// Empty or "Local" returns time.Local (respects $TZ or the system tz).
// An invalid zone falls back to time.Local; Load reports it as a config diag.
func (c *Config) ParseCronTimezone() *time.Location {
	name := strings.TrimSpace(c.Cron.Timezone)
	if name == "" || strings.EqualFold(name, "Local") {
		return time.Local
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.Local
	}
	return loc
}

// ParseCollectDelay returns the queue collect delay (cached after Load).
func (c *Config) ParseCollectDelay() time.Duration {
	return c.cachedCollectDelay
}

// ParseCronJitterMax returns the cron scheduling jitter cap (cached after Load).
// 0 means jitter is disabled. See cron.Scheduler.applyJitter.
func (c *Config) ParseCronJitterMax() time.Duration {
	return c.cachedJitterMax
}
