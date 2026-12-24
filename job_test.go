package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServiceUnitNamesTheConfigItWasInstalledFor(t *testing.T) {
	job := NewInstalledJob("/srv/revive/prod.yml")
	if got := string(job.ServiceUnit()); !strings.Contains(got, "ExecStart="+defaultBinary+" -config /srv/revive/prod.yml run") {
		t.Errorf("custom config never reaches the unit:\n%s", got)
	}
	// The checked-in unit is the default-config rendering of the same job.
	job = NewInstalledJob(defaultConfig)
	want, err := os.ReadFile(filepath.Join("systemd", "revive.service"))
	must(t, err)
	if got := job.ServiceUnit(); string(got) != string(want) {
		t.Errorf("generated service unit drifted from systemd/revive.service:\n%s\nwant:\n%s", got, want)
	}
	wantTimer, err := os.ReadFile(filepath.Join("systemd", "revive.timer"))
	must(t, err)
	if got := job.TimerUnit(); string(got) != string(wantTimer) {
		t.Errorf("generated timer unit drifted from systemd/revive.timer:\n%s\nwant:\n%s", got, wantTimer)
	}
	if !strings.Contains(string(job.TimerUnit()), fmt.Sprintf("OnCalendar=*-*-* %02d:00:00 UTC", tickHour)) {
		t.Error("timer unit does not fire at the schedule's tick")
	}
}

func TestInstalledJobInstallsUnits(t *testing.T) {
	units := t.TempDir()
	var ran []string
	job := InstalledJob{ConfigPath: "/x/revive.yml", Units: units, Binary: defaultBinary,
		Run: func(name string, args ...string) error {
			ran = append(ran, name+" "+strings.Join(args, " "))
			return nil
		}}
	must(t, job.Install())
	for _, f := range []string{"revive.service", "revive.timer"} {
		if _, err := os.Stat(filepath.Join(units, f)); err != nil {
			t.Error(err)
		}
	}
	must(t, job.Refresh())
	must(t, job.Enable())
	want := "systemctl daemon-reload;systemctl daemon-reload;systemctl try-restart revive.timer;systemctl enable --now revive.timer"
	if strings.Join(ran, ";") != want {
		t.Error(ran)
	}

	// No systemd folder: installing is a no-op, not an error.
	missing := InstalledJob{ConfigPath: "/x/revive.yml", Units: filepath.Join(t.TempDir(), "absent"), Binary: defaultBinary, Run: job.Run}
	if missing.HasSystemd() || missing.Install() != nil || missing.Refresh() != nil || missing.Enable() != nil {
		t.Error("a machine without systemd should be left alone")
	}
}

func TestQuoteUnitArg(t *testing.T) {
	for in, want := range map[string]string{
		"/etc/revive/revive.yml": "/etc/revive/revive.yml",
		"/srv/my backups/r.yml":  `"/srv/my backups/r.yml"`,
	} {
		if got := quoteUnitArg(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}
