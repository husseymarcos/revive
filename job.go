package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// defaultBinary is where install.sh puts Revive, and so what the installed
// service runs.
const defaultBinary = "/usr/local/bin/revive"

// defaultUnits is systemd's folder.
const defaultUnits = "/etc/systemd/system"

// defaultConfig is the config path the binary itself defaults to.
const defaultConfig = "/etc/revive/revive.yml"

// InstalledJob is everything the daily job needs, in one place: which
// binary, which config it runs, the service and timer units that run it,
// and on what tick. Setup installs it, `install-units` refreshes it after
// an update, and the timer unit is generated from the same tickHour the
// schedule counts, so the units and the schedule cannot drift apart.
type InstalledJob struct {
	ConfigPath string
	Units      string // systemd's folder
	Binary     string
	Run        func(name string, args ...string) error
}

func NewInstalledJob(configPath string) InstalledJob {
	return InstalledJob{ConfigPath: configPath, Units: defaultUnits, Binary: defaultBinary, Run: runCommand}
}

func runCommand(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, out)
	}
	return nil
}

func (j InstalledJob) runner() func(string, ...string) error {
	if j.Run != nil {
		return j.Run
	}
	return runCommand
}

// HasSystemd reports whether this machine has systemd's folder to write to.
func (j InstalledJob) HasSystemd() bool {
	_, err := os.Stat(j.Units)
	return err == nil
}

// ServiceUnit is the oneshot service. It names the very config setup wrote:
// a bare `revive run` would look for the default config and find nothing
// (or the wrong machine's config) when setup used a custom -config path.
func (j InstalledJob) ServiceUnit() []byte {
	binary := j.Binary
	if binary == "" {
		binary = defaultBinary
	}
	exec := binary + " -config " + quoteUnitArg(j.ConfigPath) + " run"
	return []byte(fmt.Sprintf(`[Unit]
Description=Revive: back up the apps that are due
Wants=network-online.target
After=network-online.target

[Service]
Type=oneshot
ExecStart=%s
PrivateTmp=yes
Nice=10
IOSchedulingClass=idle
TimeoutStartSec=6h
`, exec))
}

// TimerUnit fires the service daily at the schedule's tick.
func (j InstalledJob) TimerUnit() []byte {
	return []byte(fmt.Sprintf(`[Unit]
Description=Ask Revive every day which apps are due

[Timer]
OnCalendar=*-*-* %02d:00:00 UTC
Persistent=true

[Install]
WantedBy=timers.target
`, tickHour))
}

func quoteUnitArg(arg string) string {
	// systemd expands %-specifiers in ExecStart even inside quotes, so a
	// config path holding one must double it to stay literal.
	escaped := strings.ReplaceAll(arg, "%", "%%")
	if arg != "" && !strings.ContainsAny(arg, " \t\"'") {
		return escaped
	}
	escaped = strings.ReplaceAll(escaped, "\\", "\\\\")
	escaped = strings.ReplaceAll(escaped, "\"", "\\\"")
	return "\"" + escaped + "\""
}

// Install writes both units and reloads systemd. Without systemd it does
// nothing: the caller tells the user to run Revive from cron instead.
func (j InstalledJob) Install() error {
	if !j.HasSystemd() {
		return nil
	}
	if err := os.WriteFile(filepath.Join(j.Units, "revive.service"), j.ServiceUnit(), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(j.Units, "revive.timer"), j.TimerUnit(), 0o644); err != nil {
		return err
	}
	return j.runner()("systemctl", "daemon-reload")
}

// Refresh reinstalls the units and restarts the timer if it is running, so
// an update picks up unit changes without enabling a timer the user
// turned off. Used by `install-units` after the binary is replaced.
func (j InstalledJob) Refresh() error {
	if err := j.Install(); err != nil {
		return err
	}
	if !j.HasSystemd() {
		return nil
	}
	return j.runner()("systemctl", "try-restart", "revive.timer")
}

// Enable starts the timer now and on boot.
func (j InstalledJob) Enable() error {
	if !j.HasSystemd() {
		return nil
	}
	return j.runner()("systemctl", "enable", "--now", "revive.timer")
}
