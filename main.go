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
	var out []Backup
	for _, k := range keys {
		name, ok := strings.CutSuffix(strings.TrimPrefix(k, folder+"/"), suffix)
		if at, err := time.Parse(stamp, name); ok && err == nil {
			out = append(out, Backup{k, at})
		}
	}
	slices.SortFunc(out, func(a, b Backup) int { return b.At.Compare(a.At) })
	return out, nil
}

// nextDue leaves an hour of slack: the timer fires daily, and a backup taken a
// few seconds after midnight must not push the next one back a whole day.
func nextDue(last time.Time, every Days) time.Time { return last.Add(every.Duration() - time.Hour) }

func (s *Reviver) Run(ctx context.Context, apps []string, force bool) error {
	var errs []error
	for _, app := range apps {
		if err := s.backUp(ctx, app, force); err != nil {
			err = fmt.Errorf("%s: %w", app, err)
			fmt.Fprintln(s.Out, "FAILED", err)
			errs = append(errs, err) // the other apps still get their backup
		}
	}
	return errors.Join(errs...)
}

func (s *Reviver) backUp(ctx context.Context, app string, force bool) error {
	a := s.Apps[app]
	old, err := s.Backups(ctx, app)
	if err != nil {
		return err
	}
	now := s.Now().UTC()
	if len(old) > 0 && !force {
		if due := nextDue(old[0].At, a.Every); now.Before(due) {
			fmt.Fprintf(s.Out, "%s: next backup %s\n", app, due.Format(time.DateOnly))
			return nil
		}
	}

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

func (s *Reviver) List(ctx context.Context, apps []string) error {
	for _, app := range apps {
		all, err := s.Backups(ctx, app)
		if err != nil {
			return fmt.Errorf("%s: %w", app, err)
		}
		next := "now"
		if len(all) > 0 {
			if due := nextDue(all[0].At, s.Apps[app].Every); due.After(s.Now()) {
				next = due.Format(time.DateOnly)
			}
		}
		fmt.Fprintf(s.Out, "%s: every %d days, keeps %d, next %s\n", app, s.Apps[app].Every, s.Apps[app].Keep, next)
		for _, b := range all {
			fmt.Fprintf(s.Out, "  %s\n", b.Key)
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
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) > 0 {
		return errors.Join(err, fmt.Errorf("%s is not empty: restore into a new folder, then swap it in", dir))
	}
	m, err := s.unpack(ctx, all[i], dir)
	if err == nil {
		fmt.Fprintf(s.Out, "restored %s into %s: %d files, all verified\n", all[i].Key, dir, len(m))
	}
	return err
}

var resend = "https://api.resend.com/emails"

func canMail() bool {
	return os.Getenv("RESEND_API_KEY") != "" && os.Getenv("ALERT_FROM") != "" && os.Getenv("ALERT_TO") != ""
}

func mail(ctx context.Context, subject, text string) error {
	body, _ := json.Marshal(map[string]any{
		"from": os.Getenv("ALERT_FROM"), "to": []string{os.Getenv("ALERT_TO")}, "subject": subject, "text": text,
	})
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", resend, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+os.Getenv("RESEND_API_KEY"))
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

// Saved lists the apps with a folder in the store, in the config or not.
func (s *Reviver) Saved(ctx context.Context) ([]string, error) {
	keys, err := s.Store.List(ctx, s.Machine)
	if err != nil {
		return nil, err
	}
	var apps []string
	for _, k := range keys {
		app := strings.Trim(strings.TrimPrefix(k, s.Machine+"/"), "/")
		if !slug.MatchString(app) {
			continue
		}
		all, err := s.Backups(ctx, app)
		if err != nil {
			return nil, err
		}
		if len(all) > 0 {
			apps = append(apps, app)
		}
	}
	return apps, nil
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
	return names, nil
}

func command(ctx context.Context, file, name string, args []string) error {
	switch name {
	case "version":
		fmt.Println("Revive backups", version)
		return nil
	case "setup", "run", "list", "check", "restore":
	default:
		return fmt.Errorf("unknown command %q\n\n%s", name, usage)
	}
	if name == "setup" {
		if os.Geteuid() != 0 {
			return errors.New("setup needs root: sudo revive setup")
		}
		return NewSetup(file).Do(ctx)
	}
	// The keys sit beside the config, so no command needs them loaded first.
	env, err := os.ReadFile(filepath.Join(filepath.Dir(file), "env"))
	if errors.Is(err, os.ErrPermission) {
		return errors.New("only root can read Revive's keys: use sudo")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	setEnv(strings.Split(string(env), "\n"), false)
	config, err := LoadConfig(file)
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("Revive is not set up yet: sudo revive setup")
	}
	if err != nil {
		return err
	}
	store, err := OpenStore(config.To)
	if err != nil {
		return err
	}
	s := &Reviver{config, store, time.Now, os.Stdout}
	if name == "restore" {
		if len(args) < 2 || len(args) > 3 {
			return errors.New("usage: revive restore <app> <empty folder> [backup]\n`revive list` shows the backups")
		}
		return s.Restore(ctx, args[0], args[1], strings.Join(args[2:], ""))
	}
	flags := flag.NewFlagSet(name, flag.ExitOnError)
	force := false
	if name == "run" {
		flags.BoolVar(&force, "force", false, "back up now, due or not")
	}
	flags.Parse(args)
	apps, err := s.pick(flags.Args())
	if err != nil {
		return err
	}
	switch name {
	case "run":
		if len(apps) == 0 {
			return fmt.Errorf("no apps to back up yet: add one to %s", file)
		}
		return s.Run(ctx, apps, force)
	case "list":
		if err := s.List(ctx, apps); err != nil || len(flags.Args()) > 0 {
			return err
		}
		saved, err := s.Saved(ctx)
		for _, app := range saved {
			if s.Apps[app] == nil {
				fmt.Printf("%s: has backups, but is not in the config\n", app)
			}
		}
		return err
	case "check":
		return s.Check(ctx, apps)
	}
	return nil
}

func main() {
	file := flag.String("config", "/etc/revive/revive.yml", "config file")
	flag.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := command(ctx, *file, flag.Arg(0), flag.Args()[1:])
	if err == nil {
		return
	}
	fmt.Fprintln(os.Stderr, "revive:", err)
	if flag.Arg(0) == "run" {
		machine, _ := os.Hostname() // the config itself may be what failed
		if c, err := LoadConfig(*file); err == nil {
			machine = c.Machine
		}
		text := err.Error() + "\n\nIt will try again tomorrow. Logs: journalctl -u revive"
		if !canMail() {
			fmt.Fprintln(os.Stderr, "revive: no email sent: alerts are not set up")
		} else if err := mail(context.WithoutCancel(ctx), "Revive: a backup failed on "+machine, text); err != nil {
			fmt.Fprintln(os.Stderr, "revive:", err)
		}
	}
	os.Exit(1)
}
