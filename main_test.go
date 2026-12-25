package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

var ctx = context.Background()

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func put(t *testing.T, file, body string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(file), 0o755))
	must(t, os.WriteFile(file, []byte(body), 0o640))
}

// liveApp is a volume whose database is open, in WAL mode, with rows that have
// not reached the main file: the state of an app in production.
func liveApp(t *testing.T) (string, *sql.DB) {
	t.Helper()
	dir := t.TempDir()
	db, err := open(filepath.Join(dir, "database.sqlite"), false)
	must(t, err)
	t.Cleanup(func() { db.Close() })
	for _, q := range []string{
		"PRAGMA journal_mode=WAL", "PRAGMA wal_autocheckpoint=0",
		"CREATE TABLE orders(name TEXT)", "INSERT INTO orders VALUES('one'),('two')",
	} {
		_, err := db.Exec(q)
		must(t, err)
	}
	put(t, filepath.Join(dir, "uploads/photo.webp"), "photo")
	put(t, filepath.Join(dir, "cache/junk"), "junk")
	return dir, db
}

func reviver(t *testing.T, dir string, store Store) (*Reviver, *time.Time) {
	now := time.Date(2026, 12, 21, 0, 0, 5, 0, time.UTC)
	c := &Config{Machine: "bulbasaur", Apps: map[string]*App{"bulto": {Path: dir, Every: 14, Keep: 2, Skip: []string{"cache"}}}}
	return &Reviver{c, store, func() time.Time { return now }, io.Discard}, &now
}

func count(t *testing.T, s *Reviver) int {
	t.Helper()
	all, err := s.Backups(ctx, "bulto")
	must(t, err)
	return len(all)
}

func TestBackUpAndRestoreALiveApp(t *testing.T) {
	fake := httptest.NewServer(gofakes3.New(s3mem.New()).Server())
	defer fake.Close()
	client, err := minio.New(strings.TrimPrefix(fake.URL, "http://"), &minio.Options{Creds: credentials.NewStaticV4("id", "secret", ""), Region: "auto"})
	must(t, err)
	must(t, client.MakeBucket(ctx, "backups", minio.MakeBucketOptions{}))

	for name, store := range map[string]Store{"folder": folderStore(t.TempDir()), "s3": &bucketStore{client, "backups"}} {
		t.Run(name, func(t *testing.T) {
			dir, _ := liveApp(t)
			s, _ := reviver(t, dir, store)
			must(t, s.Run(ctx, []string{"bulto"}, false))
			must(t, s.Check(ctx, []string{"bulto"}))

			to := filepath.Join(t.TempDir(), "restored")
			must(t, s.Restore(ctx, "bulto", to, ""))
			db, err := open(filepath.Join(to, "database.sqlite"), false)
			must(t, err)
			defer db.Close()
			var n int
			must(t, db.QueryRow("SELECT count(*) FROM orders").Scan(&n))
			if n != 2 {
				t.Errorf("restored %d orders, want the 2 that were only in the WAL", n)
			}
			body, err := os.ReadFile(filepath.Join(to, "uploads/photo.webp"))
			if err != nil || string(body) != "photo" {
				t.Errorf("upload: %q %v", body, err)
			}
			st, err := os.Stat(filepath.Join(to, "uploads/photo.webp"))
			must(t, err)
			if st.Mode().Perm() != 0o640 {
				t.Errorf("mode %v", st.Mode())
			}
			for _, gone := range []string{"cache", "database.sqlite-wal", manifestName} {
				if _, err := os.Stat(filepath.Join(to, gone)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s should not be restored", gone)
				}
			}
			if s.Restore(ctx, "bulto", to, "") == nil {
				t.Error("restored over a folder in use")
			}
		})
	}
}

// Every request to R2 is a round trip, so listing must not cost one per app.
func TestListingAsksTheBucketOnce(t *testing.T) {
	requests := 0
	s3 := gofakes3.New(s3mem.New()).Server()
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		s3.ServeHTTP(w, r)
	}))
	defer fake.Close()
	client, err := minio.New(strings.TrimPrefix(fake.URL, "http://"), &minio.Options{Creds: credentials.NewStaticV4("id", "secret", ""), Region: "auto"})
	must(t, err)
	must(t, client.MakeBucket(ctx, "backups", minio.MakeBucketOptions{}))

	for name, store := range map[string]Store{"folder": folderStore(t.TempDir()), "s3": &bucketStore{client, "backups"}} {
		t.Run(name, func(t *testing.T) {
			dir, _ := liveApp(t)
			s, _ := reviver(t, dir, store)
			for _, app := range []string{"blog", "gone", "shop"} {
				s.Apps[app] = s.Apps["bulto"]
			}
			must(t, s.Run(ctx, s.names(), false))
			delete(s.Apps, "gone")
			// Neither is an app's backup.
			file := filepath.Join(t.TempDir(), "x")
			put(t, file, "x")
			must(t, store.Put(ctx, "bulbasaur/notes", file))
			must(t, store.Put(ctx, "bulbasaur/empty/notes.txt", file))

			var out strings.Builder
			s.Out = &out
			requests = 0
			must(t, s.List(ctx, s.names(), true))
			if got := strings.Count(out.String(), suffix); got != 3 || !strings.Contains(out.String(), "gone: has backups") || strings.Contains(out.String(), "empty") {
				t.Errorf("list:\n%s", out.String())
			}
			out.Reset()
			must(t, s.Run(ctx, s.names(), false))
			if got := strings.Count(out.String(), "next backup"); got != 3 {
				t.Errorf("run with nothing due:\n%s", out.String())
			}
			if name == "s3" && requests != 2 {
				t.Errorf("list and run made %d requests, want 1 each", requests)
			}
		})
	}
}

func TestInterval(t *testing.T) {
	dir, _ := liveApp(t)
	s, now := reviver(t, dir, folderStore(t.TempDir()))
	start := *now
	for day := 0; day <= 28; day++ {
		*now = start.AddDate(0, 0, day).Add(-time.Duration(day%5) * time.Second) // the timer is never exact
		must(t, s.Run(ctx, []string{"bulto"}, false))
		if want := min(day/14+1, 2); count(t, s) != want {
			t.Fatalf("day %d: %d backups, want %d", day, count(t, s), want)
		}
	}
	all, _ := s.Backups(ctx, "bulto")
	if got := all[0].At.Sub(all[1].At).Round(24 * time.Hour); got != 14*24*time.Hour {
		t.Errorf("backups are %v apart", got)
	}
}

func TestMachinesShareABucket(t *testing.T) {
	dir, _ := liveApp(t)
	store := folderStore(t.TempDir())
	a, _ := reviver(t, dir, store)
	b, _ := reviver(t, dir, store)
	b.Machine = "ivysaur"
	must(t, a.Run(ctx, []string{"bulto"}, false))
	if count(t, b) != 0 {
		t.Fatal("ivysaur sees bulbasaur's backups")
	}
	b.Apps["bulto"].Keep = 1
	must(t, b.Run(ctx, []string{"bulto"}, true))
	if count(t, a) != 1 || count(t, b) != 1 {
		t.Error("one machine touched the other's backups")
	}
}

// broken stores an archive cut in half, as an interrupted upload would.
type broken struct{ folderStore }

func (b broken) Put(ctx context.Context, key, file string) error {
	body, _ := os.ReadFile(file)
	os.WriteFile(file, body[:len(body)/2], 0o600)
	return b.folderStore.Put(ctx, key, file)
}

func TestABadUploadNeverReplacesAGoodBackup(t *testing.T) {
	dir, _ := liveApp(t)
	good := folderStore(t.TempDir())
	s, now := reviver(t, dir, good)
	s.Apps["bulto"].Keep = 1
	must(t, s.Run(ctx, []string{"bulto"}, false))
	*now = now.AddDate(0, 0, 14)
	s.Store = broken{good}
	if s.Run(ctx, []string{"bulto"}, false) == nil {
		t.Fatal("a cut upload passed")
	}
	if count(t, s) != 1 {
		t.Fatal("the good backup must stay, and the bad one must go")
	}
	must(t, s.Check(ctx, []string{"bulto"}))
}

func TestOneBrokenAppDoesNotStopTheOthers(t *testing.T) {
	dir, _ := liveApp(t)
	s, _ := reviver(t, dir, folderStore(t.TempDir()))
	s.Apps["aaa"] = &App{Path: filepath.Join(dir, "missing"), Every: 14, Keep: 2}
	if s.Run(ctx, []string{"aaa", "bulto"}, false) == nil {
		t.Error("the missing volume went unnoticed")
	}
	if count(t, s) != 1 {
		t.Error("bulto was not backed up")
	}
}

func TestPruneLeavesOtherFilesAlone(t *testing.T) {
	dir, _ := liveApp(t)
	to := t.TempDir()
	put(t, filepath.Join(to, "bulbasaur/bulto/notes.txt"), "mine")
	s, now := reviver(t, dir, folderStore(to))
	for range 4 {
		must(t, s.Run(ctx, []string{"bulto"}, true))
		*now = now.Add(time.Minute)
	}
	if count(t, s) != 2 {
		t.Errorf("%d backups, want 2", count(t, s))
	}
	if _, err := os.Stat(filepath.Join(to, "bulbasaur/bulto/notes.txt")); err != nil {
		t.Error(err)
	}
}

// Knowable's vector index needs an extension that Revive doesn't have.
func TestDatabaseWithAnUnknownExtension(t *testing.T) {
	dir, db := liveApp(t)
	for _, q := range []string{
		"PRAGMA writable_schema=ON",
		"INSERT INTO sqlite_schema VALUES('table','vectors','vectors',0,'CREATE VIRTUAL TABLE vectors USING vec0(embedding float[4])')",
		"PRAGMA writable_schema=OFF",
	} {
		_, err := db.Exec(q)
		must(t, err)
	}
	s, _ := reviver(t, dir, folderStore(t.TempDir()))
	must(t, s.Run(ctx, []string{"bulto"}, false))
}

func TestCorruptDatabaseIsReported(t *testing.T) {
	dir := t.TempDir()
	put(t, filepath.Join(dir, "database.sqlite"), "SQLite format 3\x00"+strings.Repeat("x", 5000))
	s, _ := reviver(t, dir, folderStore(t.TempDir()))
	if s.Run(ctx, []string{"bulto"}, false) == nil || count(t, s) != 0 {
		t.Error("a corrupt database was backed up as good")
	}
}

// Only the full check notices this, and a restore relies on Pack having run it.
func TestIndexThatDisagreesWithItsTableIsReported(t *testing.T) {
	dir, db := liveApp(t)
	for _, q := range []string{
		"CREATE TABLE t(a, b)", "INSERT INTO t VALUES(1, 2)", "CREATE INDEX i ON t(a)",
		"PRAGMA writable_schema=ON", "UPDATE sqlite_schema SET sql='CREATE INDEX i ON t(b)' WHERE name='i'",
	} {
		_, err := db.Exec(q)
		must(t, err)
	}
	s, _ := reviver(t, dir, folderStore(t.TempDir()))
	if err := s.Run(ctx, []string{"bulto"}, false); err == nil || !strings.Contains(err.Error(), fullCheck) || count(t, s) != 0 {
		t.Errorf("a database with a wrong index was backed up as good: %v", err)
	}
}

func TestConfig(t *testing.T) {
	load := func(body string) (*Config, error) {
		file := filepath.Join(t.TempDir(), "c.yml")
		put(t, file, body)
		return LoadConfig(file)
	}
	c, err := load("machine: m\nto: /b\nevery: 14d\napps:\n  a: {path: /a}\n  b: {path: /b, every: 10d, keep: 3}\n")
	must(t, err)
	if c.Apps["a"].Every != 14 || c.Apps["a"].Keep != 14 || c.Apps["b"].Every != 10 || c.Apps["b"].Keep != 3 {
		t.Errorf("%+v %+v", c.Apps["a"], c.Apps["b"])
	}
	for _, bad := range []string{
		"machine: m\nto: /b\nevery: 14\napps: {a: {path: /a}}", "machine: m\nto: /b\nevery: 0d\napps: {a: {path: /a}}",
		"machine: m\nto: /b\nevry: 14d\napps: {a: {path: /a}}", "machine: m\nto: /b\napps: {a: {path: a}}",
		"machine: m\nto: /b\napps: {a: {path: /a, keep: -1}}", "machine: m\nto: /b\napps: {../a: {path: /a}}", "machine: m\nto: /b\napps: {a: }",
	} {
		if _, err := load(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, err := load("to: /b\napps: {a: {path: /a}}"); err == nil {
		t.Error("accepted a config with no machine name")
	}
}

func fakeResend(t *testing.T) *string {
	got := new(string)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		*got = r.Header.Get("Authorization") + string(body)
		if r.Header.Get("Authorization") != "Bearer key" {
			w.WriteHeader(401)
		}
	}))
	real := resend
	resend = srv.URL
	t.Cleanup(func() { srv.Close(); resend = real })
	return got
}

func TestMail(t *testing.T) {
	got := fakeResend(t)
	t.Setenv("RESEND_API_KEY", "key")
	t.Setenv("ALERT_FROM", "a@example.com")
	t.Setenv("ALERT_TO", "b@example.com")
	must(t, mail(ctx, "failed on ivysaur", "bulto: disk full"))
	if !strings.Contains(*got, "failed on ivysaur") || !strings.Contains(*got, "bulto: disk full") {
		t.Error(*got)
	}
	t.Setenv("RESEND_API_KEY", "wrong")
	if mail(ctx, "x", "x") == nil {
		t.Error("a refused email looked sent")
	}
}

// hookWriter runs f on its first write: the app saving an upload (and its
// row) while Pack is in the middle of copying databases.
type hookWriter struct {
	bytes.Buffer
	f func()
}

func (h *hookWriter) Write(p []byte) (int, error) {
	if h.f != nil {
		f := h.f
		h.f = nil
		f()
	}
	return h.Buffer.Write(p)
}

func TestPackKeepsUploadsSavedWhileDatabasesAreCopied(t *testing.T) {
	dir, db := liveApp(t)
	h := &hookWriter{f: func() {
		put(t, filepath.Join(dir, "uploads/late.webp"), "late")
		_, err := db.Exec("INSERT INTO orders VALUES('late')")
		must(t, err)
	}}
	_, err := Pack(ctx, dir, nil, t.TempDir(), h)
	must(t, err)
	to := t.TempDir()
	_, err = Unpack(ctx, &h.Buffer, to)
	must(t, err)
	r, err := open(filepath.Join(to, "database.sqlite"), false)
	must(t, err)
	defer r.Close()
	var n int
	must(t, r.QueryRow("SELECT count(*) FROM orders WHERE name='late'").Scan(&n))
	if n != 1 {
		t.Fatal("the restored database lost the late row")
	}
	if _, err := os.Stat(filepath.Join(to, "uploads/late.webp")); err != nil {
		t.Fatal("the upload the late row mentions is missing from the backup")
	}
}

func TestRootReviveJSONClashesWithTheManifest(t *testing.T) {
	dir := t.TempDir()
	put(t, filepath.Join(dir, "revive.json"), "{}")
	put(t, filepath.Join(dir, "a.txt"), "a")
	s, _ := reviver(t, dir, folderStore(t.TempDir()))
	if err := s.Run(ctx, []string{"bulto"}, false); err == nil || !strings.Contains(err.Error(), "clash") {
		t.Errorf("a root revive.json was backed up over the manifest: %v", err)
	}
	// Nested, it is just another file.
	put(t, filepath.Join(dir, "sub/revive.json"), "{}")
	os.Remove(filepath.Join(dir, "revive.json"))
	must(t, s.Run(ctx, []string{"bulto"}, false))
}

func TestFolderStoreMissingDestinationIsAnError(t *testing.T) {
	gone := folderStore(filepath.Join(t.TempDir(), "mnt/backups"))
	if _, err := gone.List(ctx, "bulbasaur/bulto"); err == nil {
		t.Error("a missing destination listed as no backups yet")
	}
	file := filepath.Join(t.TempDir(), "archive")
	put(t, file, "x")
	if err := gone.Put(ctx, "bulbasaur/bulto/a.tar.gz", file); err == nil {
		t.Error("a backup was created on the local disk instead of failing")
	}
	if _, err := os.Stat(filepath.Join(t.TempDir(), "mnt")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the missing destination was created")
	}
	// An existing destination with no folder for the app yet is just empty.
	fresh := folderStore(t.TempDir())
	if keys, err := fresh.List(ctx, "bulbasaur/bulto"); err != nil || keys != nil {
		t.Errorf("a new app should list empty: %v %v", keys, err)
	}
	if keys, err := fresh.List(ctx, "bulbasaur/bulto/"); err != nil || keys != nil {
		t.Errorf("a trailing slash should still list empty: %v %v", keys, err)
	}
}

func TestRunWithNoAppsIsANoOp(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "revive.yml")
	put(t, file, "machine: m\nto: "+t.TempDir()+"\napps: {}\n")
	must(t, command(ctx, file, "run", nil))
}

func TestLoadSecretsCallerEnvironmentWins(t *testing.T) {
	dir := t.TempDir()
	put(t, filepath.Join(dir, "revive.yml"), "machine: m\nto: /b\napps: {a: {path: /a}}\n")
	put(t, filepath.Join(dir, "env"), "R2_ACCESS_KEY_ID=file-key\nRESEND_API_KEY=file-mail\n")
	t.Setenv("R2_ACCESS_KEY_ID", "caller-key")
	loaded, err := Load(filepath.Join(dir, "revive.yml"))
	must(t, err)
	if got := loaded.Secrets.Get("R2_ACCESS_KEY_ID"); got != "caller-key" {
		t.Errorf("caller environment should win: %q", got)
	}
	if got := loaded.Secrets.Get("RESEND_API_KEY"); got != "file-mail" {
		t.Errorf("the env file should supply the rest: %q", got)
	}
	store, err := loaded.Store()
	must(t, err)
	if _, ok := store.(folderStore); !ok {
		t.Errorf("store = %T", store)
	}
}

func TestFailedRunReturnsItsLoadedSecrets(t *testing.T) {
	fakeResend(t)
	t.Setenv("RESEND_API_KEY", "key")
	t.Setenv("ALERT_FROM", "a@example.com")
	t.Setenv("ALERT_TO", "b@example.com")
	dir := t.TempDir()
	file := filepath.Join(dir, "revive.yml")
	put(t, file, "machine: m\nto: "+t.TempDir()+"\napps: {a: {path: /definitely/missing}}\n")
	loaded, err := runWithLoaded(ctx, file, "run", nil)
	if err == nil {
		t.Fatal("a run over a missing app folder should fail")
	}
	if loaded == nil || !canMail(loaded.Secrets) {
		t.Fatal("a failed run should return the keys it loaded, for its alert")
	}
	must(t, sendMail(ctx, loaded.Secrets, "Revive: a backup failed on m", err.Error()))
}

func TestSendMailWithLoadedSecrets(t *testing.T) {
	got := fakeResend(t)
	secrets := Secrets{"RESEND_API_KEY": "key", "ALERT_FROM": "a@example.com", "ALERT_TO": "b@example.com"}
	if !canMail(secrets) {
		t.Fatal("loaded secrets should be enough to mail")
	}
	must(t, sendMail(ctx, secrets, "failed on ivysaur", "bulto: disk full"))
	if !strings.Contains(*got, "failed on ivysaur") {
		t.Error(*got)
	}
	if canMail(Secrets{"RESEND_API_KEY": "key"}) {
		t.Error("mail without from/to should not be attempted by canMail")
	}
}

func TestDatabaseServersAreRefused(t *testing.T) {
	dir, _ := liveApp(t)
	put(t, filepath.Join(dir, "pg/PG_VERSION"), "17")
	s, _ := reviver(t, dir, folderStore(t.TempDir()))
	if err := s.Run(ctx, []string{"bulto"}, false); err == nil || !strings.Contains(err.Error(), "Postgres") {
		t.Errorf("a running Postgres was copied: %v", err)
	}
	s.Apps["bulto"].Skip = []string{"pg"}
	must(t, s.Run(ctx, []string{"bulto"}, false))
}
