// Revive backs up every app's data on a schedule, and proves each backup restores.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

const usage = `Revive backs up your apps, and proves each backup restores.

revive [-config file] <command>

  setup                     answer a few questions and start
  install-units             rewrite the systemd units for this config (updates run this)
  run [-force] [app...]     back up the apps that are due; -force ignores the interval
  list [app...]             show the backups and when the next one is due
  check [app...]            download the newest backup and test that it restores
  restore <app> <dir> [backup]
                            restore the newest backup, or the one named, into an empty dir
  version
`

var version = "dev" // set by the release build

const stamp = "20060102T150405Z"
const suffix = ".tar.gz"

type Reviver struct {
	*Config
	Store Store
	Now   func() time.Time
	Out   io.Writer
}

type Backup struct {
	Key string
	At  time.Time
}

// Backups lists an app's backups, newest first. Anything else in the bucket is
// ignored, so it is never pruned either.
func (s *Reviver) Backups(ctx context.Context, app string) ([]Backup, error) {
	folder := s.Machine + "/" + app
	keys, err := s.Store.List(ctx, folder)
	if err != nil {
		return nil, fmt.Errorf("listing backups: %w", err)
	}
	return parseBackups(folder, keys), nil
}

// AllBackups lists the backups of every app that has any, in the config or
// not, by app. It asks the store once rather than once per app.
func (s *Reviver) AllBackups(ctx context.Context) (map[string][]Backup, error) {
	keys, err := s.Store.ListApps(ctx, s.Machine)
	if err != nil {
		return nil, fmt.Errorf("listing backups: %w", err)
	}
	byApp := map[string][]string{}
	for _, k := range keys {
		if app, _, ok := strings.Cut(strings.TrimPrefix(k, s.Machine+"/"), "/"); ok && slug.MatchString(app) {
			byApp[app] = append(byApp[app], k)
		}
	}
	all := map[string][]Backup{}
	for app, keys := range byApp {
		if backups := parseBackups(s.Machine+"/"+app, keys); len(backups) > 0 {
			all[app] = backups
		}
	}
	return all, nil
}

func parseBackups(folder string, keys []string) []Backup {
	var out []Backup
	for _, k := range keys {
		name, ok := strings.CutSuffix(strings.TrimPrefix(k, folder+"/"), suffix)
		if at, err := time.Parse(stamp, name); ok && err == nil {
			out = append(out, Backup{k, at})
		}
	}
	slices.SortFunc(out, func(a, b Backup) int { return b.At.Compare(a.At) })
	return out
}

func (s *Reviver) Run(ctx context.Context, apps []string, force bool) error {
	var all map[string][]Backup
	if !force && len(apps) > 1 {
		// On an error, each app lists its own backups and reports what is wrong.
		all, _ = s.AllBackups(ctx)
	}
	var errs []error
	for _, app := range apps {
		// Only good enough to skip an app. One that is due lists its backups
		// again: the apps before it may have taken hours.
		if !force && s.notDue(app, all[app]) {
			continue
		}
		if err := s.backUp(ctx, app, force); err != nil {
			err = fmt.Errorf("%s: %w", app, err)
			fmt.Fprintln(s.Out, "FAILED", err)
			errs = append(errs, err) // the other apps still get their backup
		}
	}
	return errors.Join(errs...)
}

// notDue reports, and says, that an app's newest backup is recent enough.
func (s *Reviver) notDue(app string, backups []Backup) bool {
	if len(backups) == 0 {
		return false
	}
	due := nextDue(backups[0].At, s.Apps[app].Every)
	if !s.Now().Before(due) {
		return false
	}
	fmt.Fprintf(s.Out, "%s: next backup %s\n", app, due.Format(time.DateOnly))
	return true
}

func (s *Reviver) backUp(ctx context.Context, app string, force bool) error {
	a := s.Apps[app]
	old, err := s.Backups(ctx, app)
	if err != nil {
		return err
	}
	if !force && s.notDue(app, old) {
		return nil
	}
	now := s.Now().UTC()

	tmp, err := os.MkdirTemp("", "revive-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	file := filepath.Join(tmp, "archive")
	out, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = Pack(ctx, a.Path, a.Skip, tmp, out)
	if err = errors.Join(err, out.Close()); err != nil {
		return err
	}
	st, err := os.Stat(file)
	if err != nil {
		return err
	}
	b := Backup{s.Machine + "/" + app + "/" + now.Format(stamp) + suffix, now}
	if err := s.Store.Put(ctx, b.Key, file); err != nil {
		return fmt.Errorf("uploading: %w", err)
	}
	m, err := s.check(ctx, b)
	if err != nil {
		// Left in place it would count as the newest backup and delay the next try.
		return errors.Join(fmt.Errorf("the uploaded backup does not restore: %w", err), s.Store.Delete(context.WithoutCancel(ctx), b.Key))
	}
	fmt.Fprintf(s.Out, "%s: saved %s, %d files, %.1f MB, restore tested\n", app, b.Key, len(m), float64(st.Size())/1e6)

	// Prune only now that a newer backup is known to restore.
	for _, o := range append([]Backup{b}, old...)[min(a.Keep, len(old)+1):] {
		if err := s.Store.Delete(ctx, o.Key); err != nil {
			return fmt.Errorf("deleting %s: %w", o.Key, err)
		}
		fmt.Fprintf(s.Out, "%s: deleted %s\n", app, o.Key)
	}
	return nil
}

func (s *Reviver) check(ctx context.Context, b Backup) (Manifest, error) {
	dir, err := os.MkdirTemp("", "revive-check-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	return s.unpack(ctx, b, dir)
}

func (s *Reviver) unpack(ctx context.Context, b Backup, dir string) (Manifest, error) {
	in, err := s.Store.Get(ctx, b.Key)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	return Unpack(ctx, in, dir)
}

func (s *Reviver) Check(ctx context.Context, apps []string) error {
	var errs []error
	for _, app := range apps {
		all, err := s.Backups(ctx, app)
		if err == nil && len(all) == 0 {
			err = errors.New("no backups yet")
		}
		if err == nil {
			var m Manifest
			if m, err = s.check(ctx, all[0]); err == nil {
				fmt.Fprintf(s.Out, "%s: %s restores, %d files\n", app, all[0].Key, len(m))
				continue
			}
		}
		errs = append(errs, fmt.Errorf("%s: %w", app, err))
	}
	return errors.Join(errs...)
}

// List shows the apps' backups, and with others, which apps have backups but
// are not in the config.
func (s *Reviver) List(ctx context.Context, apps []string, others bool) error {
	all, err := s.AllBackups(ctx)
	if err != nil {
		return err
	}
	for _, app := range apps {
		backups := all[app]
		next := "now"
		if len(backups) > 0 {
			if due := nextDue(backups[0].At, s.Apps[app].Every); due.After(s.Now()) {
				next = due.Format(time.DateOnly)
			}
		}
		fmt.Fprintf(s.Out, "%s: every %dd, keeps %d, next %s\n", app, s.Apps[app].Every, s.Apps[app].Keep, next)
		for _, b := range backups {
			fmt.Fprintf(s.Out, "  %s\n", b.Key)
		}
	}
	if others {
		for _, app := range slices.Sorted(maps.Keys(all)) {
			if s.Apps[app] == nil {
				fmt.Fprintf(s.Out, "%s: has backups, but is not in the config\n", app)
			}
		}
	}
	return nil
}

func (s *Reviver) Restore(ctx context.Context, app, dir, key string) error {
	all, err := s.Backups(ctx, app)
	if err != nil {
		return err
	}
	i := 0
	if key != "" {
		i = slices.IndexFunc(all, func(b Backup) bool { return b.Key == key })
	}
	if i < 0 || i >= len(all) {
		return fmt.Errorf("%s has no such backup: see `revive list %s`", app, app)
	}
	if st, err := os.Stat(dir); err == nil && !st.IsDir() {
		return fmt.Errorf("%s is a file, not a folder", dir)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) > 0 {
		return errors.Join(err, fmt.Errorf("%s is not empty: restore into a new folder, then swap it in", dir))
	}
	m, err := s.unpack(ctx, all[i], dir)
	if err == nil {
		fmt.Fprintf(s.Out, "restored %s into %s: %d files, all verified\n", all[i].Key, dir, len(m))
		return nil
	}
	// The folder was empty when this restore began, so everything now in
	// it is this attempt's partial output. Take it away: the folder is
	// empty again, and an immediate retry is possible.
	if entries, rerr := os.ReadDir(dir); rerr == nil {
		for _, e := range entries {
			os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
	return err
}

var resend = "https://api.resend.com/emails"

func canMail(secrets Secrets) bool {
	return secrets.Get("RESEND_API_KEY") != "" && secrets.Get("ALERT_FROM") != "" && secrets.Get("ALERT_TO") != ""
}

// mail sends through the process environment's keys. Production paths use
// sendMail with the loaded config's secrets; this stays for callers that
// have not loaded one.
func mail(ctx context.Context, subject, text string) error {
	return sendMail(ctx, nil, subject, text)
}

func sendMail(ctx context.Context, secrets Secrets, subject, text string) error {
	body, _ := json.Marshal(map[string]any{
		"from": secrets.Get("ALERT_FROM"), "to": []string{secrets.Get("ALERT_TO")}, "subject": subject, "text": text,
	})
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", resend, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+secrets.Get("RESEND_API_KEY"))
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		why, _ := io.ReadAll(io.LimitReader(res.Body, 300))
		return fmt.Errorf("sending email: Resend answered %s: %s", res.Status, why)
	}
	return nil
}

func (s *Reviver) names() []string { return slices.Sorted(maps.Keys(s.Apps)) }

// Saved lists the apps with backups in the store, in the config or not.
func (s *Reviver) Saved(ctx context.Context) ([]string, error) {
	all, err := s.AllBackups(ctx)
	return slices.Sorted(maps.Keys(all)), err
}

func (s *Reviver) pick(names []string) ([]string, error) {
	for _, n := range names {
		if s.Apps[n] == nil {
			return nil, fmt.Errorf("no app called %q in the config", n)
		}
	}
	if len(names) == 0 {
		names = s.names()
	}
	// `revive run shop shop` is one request, not two backups.
	seen := map[string]bool{}
	out := names[:0]
	for _, n := range names {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out, nil
}

// lockRun takes the run lock beside the config, without waiting. The
// daily timer and a hand-run `revive run` must not back up the same app
// at once: their uploads and pruning would race. If the lock file cannot
// be opened at all (an unusual config folder), the run proceeds unlocked
// rather than not at all; only actual contention is an error.
func lockRun(file string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(filepath.Dir(file), "revive.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return func() {}, nil
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.New("a backup run is already in progress: wait for it, or check with `revive list`")
		}
		return func() {}, nil // locking unsupported here: run unlocked rather than not at all
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

func command(ctx context.Context, file, name string, args []string) error {
	_, err := runWithLoaded(ctx, file, name, args)
	return err
}

// runWithLoaded runs a command and returns what it loaded, so a failed
// `run` can still mail its alert with the same keys, without loading the
// config a second time. The config and its keys are loaded together, once.
func runWithLoaded(ctx context.Context, file, name string, args []string) (*Loaded, error) {
	switch name {
	case "version":
		fmt.Println("Revive backups", version)
		return nil, nil
	case "setup", "install-units", "run", "list", "check", "restore":
	default:
		return nil, fmt.Errorf("unknown command %q\n\n%s", name, usage)
	}
	if name == "setup" {
		if os.Geteuid() != 0 {
			return nil, errors.New("setup needs root: sudo revive setup")
		}
		s := NewSetup(file)
		s.Ctx = ctx
		return nil, s.Do(ctx)
	}
	if name == "install-units" {
		if os.Geteuid() != 0 {
			return nil, errors.New("install-units needs root: sudo revive install-units")
		}
		job := NewInstalledJob(file)
		if !job.HasSystemd() {
			fmt.Println("This machine has no systemd: nothing to install.")
			return nil, nil
		}
		if err := job.Refresh(); err != nil {
			return nil, err
		}
		fmt.Println("Revive's systemd units are up to date.")
		return nil, nil
	}
	loaded, err := Load(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("Revive is not set up yet: sudo revive setup")
	}
	if err != nil {
		return nil, err
	}
	store, err := loaded.Store()
	if err != nil {
		return loaded, err
	}
	s := &Reviver{loaded.Config, store, time.Now, os.Stdout}
	if name == "restore" {
		if len(args) < 2 || len(args) > 3 {
			return loaded, errors.New("usage: revive restore <app> <empty folder> [backup]\n`revive list` shows the backups")
		}
		return loaded, s.Restore(ctx, args[0], args[1], strings.Join(args[2:], ""))
	}
	flags := flag.NewFlagSet(name, flag.ExitOnError)
	force := false
	if name == "run" {
		flags.BoolVar(&force, "force", false, "back up now, due or not")
	}
	flags.Parse(args)
	apps, err := s.pick(flags.Args())
	if err != nil {
		return loaded, err
	}
	switch name {
	case "run":
		if len(apps) == 0 {
			// The installed job's nothing-to-do rule: setup may finish
			// with no apps (a replacement machine restored first), and
			// the daily run is then a quiet no-op, not a daily failure.
			fmt.Fprintf(os.Stdout, "no apps to back up yet: add one to %s\n", file)
			return loaded, nil
		}
		unlock, err := lockRun(file)
		if err != nil {
			return loaded, err
		}
		defer unlock()
		return loaded, s.Run(ctx, apps, force)
	case "list":
		return loaded, s.List(ctx, apps, flags.NArg() == 0)
	case "check":
		return loaded, s.Check(ctx, apps)
	}
	return loaded, nil
}

func main() {
	file := flag.String("config", defaultConfig, "config file")
	flag.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	loaded, err := runWithLoaded(ctx, *file, flag.Arg(0), flag.Args()[1:])
	if err == nil {
		return
	}
	fmt.Fprintln(os.Stderr, "revive:", err)
	if flag.Arg(0) == "run" {
		machine, _ := os.Hostname() // the config itself may be what failed
		var secrets Secrets
		if loaded != nil {
			machine, secrets = loaded.Machine, loaded.Secrets
		} else if keys, kerr := loadSecrets(filepath.Join(filepath.Dir(*file), "env")); kerr == nil {
			secrets = keys
		}
		text := err.Error() + "\n\nIt will try again tomorrow. Logs: journalctl -u revive"
		if !canMail(secrets) {
			fmt.Fprintln(os.Stderr, "revive: no email sent: alerts are not set up")
		} else if err := sendMail(context.WithoutCancel(ctx), secrets, "Revive: a backup failed on "+machine, text); err != nil {
			fmt.Fprintln(os.Stderr, "revive:", err)
		}
	}
	os.Exit(1)
}
