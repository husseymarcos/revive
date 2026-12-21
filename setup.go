package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"golang.org/x/term"
)

//go:embed systemd/revive.service
var serviceUnit []byte

//go:embed systemd/revive.timer
var timerUnit []byte

// Setup asks what Revive needs to know, tests every answer it can, and turns
// the timer on. Nothing is written until the answers work.
type Setup struct {
	In      *bufio.Reader
	Out     io.Writer
	Config  string // where to write revive.yml; the keys go beside it, in env
	Units   string // systemd's folder
	Volumes string // Docker's volumes
	Run     func(name string, args ...string) error
}

func NewSetup(config string) *Setup {
	volumes := "/var/lib/docker/volumes"
	if out, err := exec.Command("docker", "info", "-f", "{{.DockerRootDir}}").Output(); err == nil {
		if root := strings.TrimSpace(string(out)); filepath.IsAbs(root) {
			volumes = filepath.Join(root, "volumes")
		}
	}
	return &Setup{bufio.NewReader(os.Stdin), os.Stdout, config, "/etc/systemd/system", volumes,
		func(name string, args ...string) error {
			out, err := exec.Command(name, args...).CombinedOutput()
			if err != nil {
				return fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, out)
			}
			return nil
		}}
}

func (s *Setup) say(format string, args ...any) { fmt.Fprintf(s.Out, format+"\n", args...) }

// ask returns the line typed, or def when it is empty.
func (s *Setup) ask(question, def string) (string, error) {
	if def != "" {
		question += " [" + def + "]"
	}
	fmt.Fprint(s.Out, question+": ")
	line, err := s.In.ReadString('\n')
	if err != nil && (line == "" || !errors.Is(err, io.EOF)) {
		return "", errors.New("setup stopped before the end: nothing was changed")
	}
	return cmp.Or(strings.TrimSpace(line), def), nil
}

// askSecret does not show what is typed.
func (s *Setup) askSecret(question string) (string, error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) || s.In.Buffered() > 0 {
		return s.ask(question, "")
	}
	fmt.Fprint(s.Out, question+" (hidden): ")
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(s.Out)
	return strings.TrimSpace(string(b)), err
}

func (s *Setup) askNumber(question string, def int) (int, error) {
	for {
		v, err := s.ask(question, strconv.Itoa(def))
		if err != nil {
			return 0, err
		}
		if n, err := strconv.Atoi(v); err == nil && n >= 1 {
			return n, nil
		}
		s.say("  Type a whole number, 1 or more.")
	}
}

var notSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slugify(name string) string {
	return strings.Trim(notSlug.ReplaceAllString(strings.ToLower(name), "-"), "-")
}

func (s *Setup) Do(ctx context.Context) error {
	if _, err := os.Stat(s.Config); err == nil {
		s.say("Revive is already set up. To add an app, edit %s instead.", s.Config)
		if v, err := s.ask("Start over and replace it? Backups are kept. (y/N)", "N"); err != nil || !yes(v) {
			return err
		}
	}

	host, _ := os.Hostname()
	s.say("Backups are grouped by machine. If this one replaces a machine that died, type the old name.")
	var machine string
	for !slug.MatchString(machine) {
		v, err := s.ask("Machine name", cmp.Or(slugify(host), "server"))
		if err != nil {
			return err
		}
		machine = slugify(v)
	}

	to, env, store, err := s.askStore(ctx, machine)
	if err != nil {
		return err
	}
	r := &Reviver{&Config{Machine: machine}, store, time.Now, s.Out}
	old, err := r.Saved(ctx)
	if err != nil {
		return err
	}
	if len(old) > 0 {
		s.say("\nThis machine already has backups of: %s.", strings.Join(old, ", "))
		s.say("To bring one back after setup: sudo revive restore <app> <new folder>")
	}

	apps, err := s.askApps()
	if err != nil {
		return err
	}
	s.say("\nThe days between backups are the most data you can lose.")
	every, err := s.askNumber("Back up every how many days", 1)
	if err != nil {
		return err
	}
	keep, err := s.askNumber("How many backups to keep of each app", 14)
	if err != nil {
		return err
	}
	mail, err := s.askAlerts(ctx, machine)
	if err != nil {
		return err
	}
	return s.install(ctx, machine, to, every, keep, apps, append(env, mail...))
}

func yes(v string) bool { return strings.HasPrefix(strings.ToLower(v), "y") }

var (
	accessKeyID = regexp.MustCompile(`^[0-9a-f]{32}$`)
	secretKey   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// Buckets tied to a region have it in their address: <account>.eu.r2...
	accountID = regexp.MustCompile(`\b[0-9a-f]{32}\b(\.(eu|us|fedramp)\b)?`)
)

func (s *Setup) askPlain(question string) (string, error) { return s.ask(question, "") }

// askKey asks again until the answer has the shape Cloudflare gives it.
func (s *Setup) askKey(ask func(string) (string, error), question string, shape *regexp.Regexp, looks string) (string, error) {
	for {
		v, err := ask(question)
		if err != nil {
			return "", err
		}
		if found := shape.FindString(v); found != "" {
			return found, nil
		}
		if strings.HasPrefix(v, "cf") {
			s.say("  That is the \"Token value\". Copy the one labelled for S3 clients, further down.")
		} else {
			s.say("  That is not it: it should be %s.", looks)
		}
	}
}

// explain turns R2's answers into what to do about them.
func explain(err error, canRead bool) error {
	switch code := minio.ToErrorResponse(err).Code; {
	case code == "NoSuchBucket":
		return errors.New("there is no bucket with that name in this account")
	case code == "AccessDenied" && canRead:
		return errors.New(`this token can only read. Create another with "Object Read & Write"`)
	case code == "AccessDenied":
		return errors.New("this token has no access to that bucket. Check the bucket name, and which buckets the token is for")
	case code == "InvalidAccessKeyId", code == "SignatureDoesNotMatch", code == "Unauthorized":
		return errors.New("Cloudflare does not accept these keys. Copy both again from the same page")
	}
	return err
}

func (s *Setup) askStore(ctx context.Context, machine string) (string, []string, Store, error) {
	s.say(`
Where should the backups go?
  1. Cloudflare R2 (10 GB free)
  2. A folder, such as a mounted disk. Not on this machine's own disk: it would be lost with it.`)
	for {
		choice, err := s.ask("1 or 2", "1")
		if err != nil {
			return "", nil, nil, err
		}
		var to string
		var env []string
		switch choice {
		case "1":
			s.say(`
1. Create a bucket: https://dash.cloudflare.com/?to=/:account/r2/overview
2. Create a token: https://dash.cloudflare.com/?to=/:account/r2/api-tokens
   Permission "Object Read & Write" (not "Read only"), for that bucket only.
3. Cloudflare then shows a page with everything asked here, once. Keep it open.
`)
			bucket, err := s.ask("Bucket name", "revive")
			if err != nil {
				return "", nil, nil, err
			}
			id, err := s.askKey(s.askPlain, "Access Key ID", accessKeyID, "32 letters and digits")
			if err != nil {
				return "", nil, nil, err
			}
			secret, err := s.askKey(s.askSecret, "Secret Access Key", secretKey, "64 letters and digits")
			if err != nil {
				return "", nil, nil, err
			}
			account, err := s.askKey(s.askPlain, "The https://... address under them", accountID, "like https://<32 letters and digits>.r2.cloudflarestorage.com")
			if err != nil {
				return "", nil, nil, err
			}
			to = "r2://" + bucket
			env = []string{"R2_ACCOUNT_ID=" + account, "R2_ACCESS_KEY_ID=" + id, "R2_SECRET_ACCESS_KEY=" + secret}
		case "2":
			if to, err = s.ask("Folder", ""); err != nil {
				return "", nil, nil, err
			}
		default:
			continue
		}
		setEnv(env, true)
		store, err := OpenStore(to)
		if err == nil {
			err = tryStore(ctx, store, machine)
		}
		if err == nil {
			s.say("  Works: wrote, read and deleted a test file.")
			return to, env, store, nil
		}
		s.say("  That did not work: %v\n  Check the values and try again, or press Ctrl+C to stop.", err)
	}
}

// tryStore finds out now, not on the first bad day, whether the key can do
// everything Revive needs.
func tryStore(ctx context.Context, store Store, machine string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	f, err := os.CreateTemp("", "revive-test-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	const body = "Revive wrote this to test the setup. It is safe to delete."
	_, err = f.WriteString(body)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	key := machine + "/setup-test/test.txt"
	if err := store.Put(ctx, key, f.Name()); err != nil {
		_, readErr := store.List(ctx, machine)
		return fmt.Errorf("writing: %w", explain(err, readErr == nil))
	}
	in, err := store.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("reading: %w", err)
	}
	got, err := io.ReadAll(in)
	in.Close()
	if err != nil {
		return fmt.Errorf("reading: %w", err)
	}
	if string(got) != body {
		return errors.New("reading: the test file came back different")
	}
	if _, err := store.List(ctx, machine); err != nil {
		return fmt.Errorf("listing: %w", err)
	}
	if err := store.Delete(ctx, key); err != nil {
		return fmt.Errorf("deleting: %w", err)
	}
	return nil
}

type namedApp struct {
	name, path, note string
}

var anonymous = regexp.MustCompile(`^[0-9a-f]{64}$`)

// inspect says what a folder holds, or why Revive can't back it up.
func inspect(path string) (string, error) {
	_, dbs, files, err := scan(path, nil)
	if err != nil {
		return "", err
	}
	if len(dbs)+len(files) == 0 {
		return "", errors.New("it is empty")
	}
	var size int64
	for _, f := range append(slices.Clone(dbs), files...) {
		size += f.info.Size()
	}
	return fmt.Sprintf("%.1f MB, %d SQLite, %d other files", float64(size)/1e6, len(dbs), len(files)), nil
}

func (s *Setup) findApps() (found, refused []namedApp) {
	dirs, _ := filepath.Glob(filepath.Join(s.Volumes, "*", "_data"))
	for _, dir := range dirs {
		volume := filepath.Base(filepath.Dir(dir))
		if anonymous.MatchString(volume) {
			continue
		}
		name := slugify(volume)
		for _, suffix := range []string{"-storage", "-data"} {
			name = cmp.Or(strings.TrimSuffix(name, suffix), name)
		}
		note, err := inspect(dir)
		if err != nil {
			refused = append(refused, namedApp{name, dir, err.Error()})
			continue
		}
		found = append(found, namedApp{unique(name, found), dir, note})
	}
	return found, refused
}

func unique(name string, taken []namedApp) string {
	name = cmp.Or(name, "app")
	for n, try := 2, name; ; n++ {
		if !slices.ContainsFunc(taken, func(a namedApp) bool { return a.name == try }) {
			return try
		}
		try = fmt.Sprintf("%s-%d", name, n)
	}
}

func (s *Setup) askApps() ([]namedApp, error) {
	found, refused := s.findApps()
	var apps []namedApp
	if len(refused) > 0 {
		s.say("\nDocker volumes Revive can't back up:")
		for _, a := range refused {
			s.say("  %s: %s", a.name, a.note)
		}
	}
	if len(found) > 0 {
		s.say("\nDocker volumes on this machine:")
		for i, a := range found {
			s.say("  %d. %s (%s)", i+1, a.name, a.note)
		}
		for apps == nil {
			v, err := s.ask("Which ones? Numbers like 1,3, or all, or none", "all")
			if err != nil {
				return nil, err
			}
			if v == "none" {
				break
			}
			if v == "all" {
				apps = slices.Clone(found)
				break
			}
			for _, part := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' }) {
				n, err := strconv.Atoi(part)
				if err != nil || n < 1 || n > len(found) {
					s.say("  %q is not on the list.", part)
					apps = nil
					break
				}
				if !slices.Contains(apps, found[n-1]) {
					apps = append(apps, found[n-1])
				}
			}
		}
	}
	for {
		path, err := s.ask("\nAnother folder to back up? Its full path, or Enter to go on", "")
		if err != nil {
			return nil, err
		}
		if path == "" {
			return apps, nil
		}
		path = filepath.Clean(path)
		if !filepath.IsAbs(path) {
			s.say("  Type the full path, starting with /.")
			continue
		}
		note, err := inspect(path)
		if err != nil {
			s.say("  Revive can't back that up: %v", err)
			continue
		}
		v, err := s.ask("Name for it", unique(slugify(filepath.Base(path)), apps))
		if err != nil {
			return nil, err
		}
		a := namedApp{unique(slugify(v), apps), path, note}
		apps = append(apps, a)
		s.say("  Added %s (%s).", a.name, a.note)
	}
}

func (s *Setup) askAlerts(ctx context.Context, machine string) ([]string, error) {
	s.say("\nRevive can email you when a backup fails, with a free resend.com account.")
	for {
		key, err := s.askSecret("Resend API key, or Enter to skip")
		if err != nil {
			return nil, err
		}
		if key == "" {
			s.say("  No emails. `sudo revive list` shows whether backups are up to date.")
			return nil, nil
		}
		from, err := s.ask("Send from (an address on your Resend domain)", "")
		if err != nil {
			return nil, err
		}
		to, err := s.ask("Send to", "")
		if err != nil {
			return nil, err
		}
		env := []string{"RESEND_API_KEY=" + key, "ALERT_FROM=" + from, "ALERT_TO=" + to}
		setEnv(env, true)
		if err := mail(ctx, "Revive is set up on "+machine, "You will get an email like this one if a backup fails."); err == nil {
			s.say("  Sent you a test email.")
			return env, nil
		} else {
			s.say("  That did not work: %v", err)
		}
	}
}

func (s *Setup) install(ctx context.Context, machine, to string, every, keep int, apps []namedApp, env []string) error {
	var b bytes.Buffer
	fmt.Fprintf(&b, "# Revive reads this on every run: edit it and you are done.\n"+
		"# Every setting: https://github.com/husseymarcos/revive#settings\n\n"+
		"machine: %s\nto: %q\nevery: %dd\nkeep: %d\n\napps:", machine, to, every, keep)
	if len(apps) == 0 {
		b.WriteString(" {}")
	}
	b.WriteString("\n")
	for _, a := range apps {
		fmt.Fprintf(&b, "  %s:\n    path: %q\n", a.name, a.path)
	}
	dir := filepath.Dir(s.Config)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := writePrivate(filepath.Join(dir, "env"), []byte(strings.Join(append(env, ""), "\n"))); err != nil {
		return err
	}
	if err := writePrivate(s.Config, b.Bytes()); err != nil {
		return err
	}
	config, err := LoadConfig(s.Config)
	if err != nil {
		return err
	}
	s.say("\nSaved %s", s.Config)

	if _, err := os.Stat(s.Units); errors.Is(err, fs.ErrNotExist) {
		s.say("This machine has no systemd: run `revive run` once a day, as root, with cron.")
	} else {
		err := errors.Join(
			os.WriteFile(filepath.Join(s.Units, "revive.service"), serviceUnit, 0o644),
			os.WriteFile(filepath.Join(s.Units, "revive.timer"), timerUnit, 0o644))
		if err != nil {
			return err
		}
		if err := s.Run("systemctl", "daemon-reload"); err != nil {
			return err
		}
	}
	if len(apps) > 0 {
		s.say("Taking the first backup...")
		store, err := OpenStore(config.To)
		if err != nil {
			return err
		}
		r := &Reviver{config, store, time.Now, s.Out}
		// A failure here must not leave the machine without its timer.
		err = r.Run(ctx, r.names(), true)
		if err := errors.Join(err, s.enable()); err != nil {
			return err
		}
	} else if err := s.enable(); err != nil {
		return err
	}
	s.say("\nDone. Revive checks every day which apps are due.\n" +
		"  sudo revive list      see your backups\n" +
		"  sudo revive restore   bring one back")
	return nil
}

func (s *Setup) enable() error {
	if _, err := os.Stat(s.Units); err != nil {
		return nil
	}
	return s.Run("systemctl", "enable", "--now", "revive.timer")
}

func writePrivate(file string, body []byte) error {
	tmp := file + ".new"
	os.Remove(tmp)
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

// setEnv applies NAME=value lines. Without force, what the caller set wins.
func setEnv(lines []string, force bool) {
	for _, l := range lines {
		name, value, ok := strings.Cut(strings.TrimSpace(l), "=")
		if !ok || strings.HasPrefix(name, "#") {
			continue
		}
		if _, set := os.LookupEnv(name); force || !set {
			os.Setenv(name, value)
		}
	}
}
