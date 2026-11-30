const { defineConfig, devices } = require('@playwright/test');

// The suite runs in the timezone where it is midday now. The fixtures date
// their events from the clock ("ten minutes ago", "in an hour", "10:00
// today"), and the page writes a time of today as HH:MM and any other with
// its day: run near midnight in the machine's own zone, those land on two
// days and the same assertions fail. The zone is the tests' own (TZ: the
// fixtures and the mock server build local times too) and the browser's.
const hoursEast = 12 - new Date().getUTCHours();
// The POSIX sign: Etc/GMT-8 is eight hours east of UTC.
const NOON_TZ = 'Etc/GMT' + (hoursEast > 0 ? '-' : '+') + Math.abs(hoursEast);
process.env.TZ = NOON_TZ;

module.exports = defineConfig({
  testDir: '.',
  timeout: 30000,
  // One retry under CI absorbs a one-off flake; locally a failure stays red.
  retries: process.env.CI ? 1 : 0,
  reporter: 'list',
  use: {
    // Keep the trace of every failed attempt for the test-results/ artifact
    // CI uploads.
    trace: 'retain-on-failure',
    timezoneId: NOON_TZ,
  },
  projects: [
    {
      name: 'desktop-chrome',
      use: { ...devices['Desktop Chrome'] },
    },
  ],
});
