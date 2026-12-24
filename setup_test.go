package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/minio/minio-go/v7"
)

func answer(t *testing.T, lines ...string) (*Setup, *strings.Builder, *[]string) {
	t.Helper()
	for _, k := range []string{"RESEND_API_KEY", "ALERT_FROM", "ALERT_TO"} {
		t.Setenv(k, "")
	}
	root, out, ran := t.TempDir(), &strings.Builder{}, &[]string{}
	must(t, os.MkdirAll(filepath.Join(root, "units"), 0o755))
	return &Setup{
		In: bufio.NewReader(strings.NewReader(strings.Join(lines, "\n") + "\n")), Out: out,
		Config: filepath.Join(root, "etc/revive.yml"), Units: filepath.Join(root, "units"), Volumes: filepath.Join(root, "volumes"),
		Run: func(name string, args ...string) error {
			*ran = append(*ran, name+" "+strings.Join(args, " "))
			return nil
		},
	}, out, ran
}

func TestSetup(t *testing.T) {
	got := fakeResend(t)
	store, extra := t.TempDir(), filepath.Join(t.TempDir(), "My Site")
	put(t, filepath.Join(extra, "index.html"), "hi")
	s, out, ran := answer(t,
		"My Server!", // becomes my-server
		"2", "not/absolute", "2", store,
		"9", "1", // not on the list, then the first volume
		"relative", extra, "", "",
		"zero", "14", "6",
		"wrong", "a@example.com", "b@example.com", "key", "a@example.com", "b@example.com")
	put(t, filepath.Join(s.Volumes, "bulto_storage/_data/photo"), "photo")
	put(t, filepath.Join(s.Volumes, "cache_data/_data/x"), "x")
	put(t, filepath.Join(s.Volumes, "pg_data/_data/PG_VERSION"), "17")
	put(t, filepath.Join(s.Volumes, strings.Repeat("a", 64), "_data/x"), "x")
	if err := s.Do(ctx); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	c, err := LoadConfig(s.Config)
	must(t, err)
	if c.Machine != "my-server" || c.Every != 14 || c.Keep != 6 || len(c.Apps) != 2 || c.Apps["bulto"] == nil || c.Apps["my-site"].Path != extra {
		t.Errorf("%+v", c)
	}
	r := &Reviver{c, folderStore(store), nil, out}
	if saved, err := r.Saved(ctx); err != nil || strings.Join(saved, ",") != "bulto,my-site" {
		t.Errorf("first backups: %v %v", saved, err)
	}
	if st, err := os.Stat(filepath.Join(filepath.Dir(s.Config), "env")); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("the keys must be private: %v %v", st, err)
	}
	if strings.Join(*ran, ";") != "systemctl daemon-reload;systemctl enable --now revive.timer" {
		t.Error(*ran)
	}
	if !strings.Contains(*got, "Revive is set up on my-server") {
		t.Error("no test email")
	}
	if !strings.Contains(out.String(), "pg: ") || strings.Contains(out.String(), "aaaa") {
		t.Errorf("volume list:\n%s", out)
	}
}

func TestSetupOnAReplacementMachineFindsTheOldBackups(t *testing.T) {
	dir, _ := liveApp(t)
	store := t.TempDir()
	old, _ := reviver(t, dir, folderStore(store))
	must(t, old.Run(ctx, []string{"bulto"}, false))
	s, out, _ := answer(t, "bulbasaur", "2", store, "", "", "", "")
	must(t, s.Do(ctx))
	if !strings.Contains(out.String(), "already has backups of: bulto.") {
		t.Error(out)
	}
	must(t, command(ctx, s.Config, "restore", []string{"bulto", filepath.Join(t.TempDir(), "back")}))
}

func TestSetupStoppedHalfwayChangesNothing(t *testing.T) {
	s, _, ran := answer(t, "box", "2", t.TempDir())
	if s.Do(ctx) == nil {
		t.Error("finished without its answers")
	}
	if _, err := os.Stat(s.Config); err == nil || len(*ran) > 0 {
		t.Error("left something behind")
	}
}

func TestSetupKeepsAnExistingConfig(t *testing.T) {
	s, _, _ := answer(t, "")
	put(t, s.Config, "mine")
	must(t, s.Do(ctx))
	if b, _ := os.ReadFile(s.Config); string(b) != "mine" {
		t.Error("replaced without asking")
	}
}

func TestKeysAreCheckedAsTheyAreTyped(t *testing.T) {
	id, secret := strings.Repeat("a1", 16), strings.Repeat("b2", 32)
	var out strings.Builder
	s := &Setup{In: bufio.NewReader(strings.NewReader("cfat_x\n" + secret + "\n" + id + "\n")), Out: &out}
	got, err := s.askKey(s.askPlain, "Access Key ID", accessKeyID, "32 letters and digits")
	if err != nil || got != id {
		t.Fatalf("got %q, %v", got, err)
	}
	if !strings.Contains(out.String(), "Token value") || !strings.Contains(out.String(), "should be 32") {
		t.Errorf("mistakes were not explained:\n%s", out.String())
	}
	for typed, want := range map[string]string{
		id: id,
		"https://" + id + ".r2.cloudflarestorage.com":           id,
		"https://" + id + ".eu.r2.cloudflarestorage.com/revive": id + ".eu",
		"https://example.com":                                   "",
		secret:                                                  "",
	} {
		if got := accountID.FindString(typed); got != want {
			t.Errorf("%s: got %q, want %q", typed, got, want)
		}
	}
}

func TestSetupPromptStopsWhenCancelled(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Ctrl+C, already pressed, before the prompt is answered
	s := &Setup{In: bufio.NewReader(r), Out: &strings.Builder{}, Ctx: ctx}
	if _, err := s.ask("Machine name", "server"); !errors.Is(err, errSetupStopped) {
		t.Errorf("a cancelled prompt hung or answered anyway: %v", err)
	}
}

func TestReplacementMachineDoesNotShadowTheOldBackups(t *testing.T) {
	oldDir, _ := liveApp(t)
	put(t, filepath.Join(oldDir, "marker.txt"), "old")
	store := t.TempDir()
	old, _ := reviver(t, oldDir, folderStore(store))
	must(t, old.Run(ctx, []string{"bulto"}, false))

	newDir := filepath.Join(t.TempDir(), "bulto")
	put(t, filepath.Join(newDir, "marker.txt"), "new")
	s, out, _ := answer(t, "bulbasaur", "2", store, newDir, "", "", "", "", "")
	must(t, s.Do(ctx))
	if !strings.Contains(out.String(), "already has backups, so no first backup") {
		t.Fatalf("no warning about the skipped first backup:\n%s", out)
	}
	c, err := LoadConfig(s.Config)
	must(t, err)
	r := &Reviver{c, folderStore(store), nil, io.Discard}
	if n := len(mustBackups(t, r)); n != 1 {
		t.Fatalf("%d backups, want only the old one", n)
	}
	to := filepath.Join(t.TempDir(), "back")
	must(t, r.Restore(ctx, "bulto", to, ""))
	if body, err := os.ReadFile(filepath.Join(to, "marker.txt")); err != nil || string(body) != "old" {
		t.Errorf("restore the newest brought back %q (%v), not the old data", body, err)
	}
}

func mustBackups(t *testing.T, r *Reviver) []Backup {
	t.Helper()
	all, err := r.Backups(ctx, "bulto")
	must(t, err)
	return all
}

func TestReadOnlyTokenIsExplained(t *testing.T) {
	denied := minio.ErrorResponse{Code: "AccessDenied"}
	if err := explain(denied, true); !strings.Contains(err.Error(), "only read") {
		t.Error(err)
	}
	if err := explain(denied, false); !strings.Contains(err.Error(), "no access") {
		t.Error(err)
	}
}
