package main

// Edge-case and stress tests: archives Revive did not make, trees that
// cannot be copied as they are, hostile configs and keys, cancelled
// contexts, and concurrent use. The ordinary behaviour they protect
// lives in main_test.go and friends; everything here starts from
// something already wrong.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type archiveEntry struct {
	name     string
	typeflag byte
	body     []byte
	linkname string
}

func craftArchive(t *testing.T, entries ...archiveEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.typeflag, Linkname: e.linkname, Mode: 0o644, Size: int64(len(e.body))}
		if e.typeflag == tar.TypeDir {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if len(e.body) > 0 {
			if _, err := tw.Write(e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func craftManifest(t *testing.T, m Manifest) []byte {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func hashOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func putBytes(t *testing.T, file string, body []byte) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(file), 0o755))
	must(t, os.WriteFile(file, body, 0o640))
}

func makeFifo(t *testing.T, path string) {
	t.Helper()
	must(t, syscall.Mkfifo(path, 0o644))
}

// seededBytes is deterministic filler: the same bytes on every run, so
// archive sizes and hashes in these tests never drift.
func seededBytes(n int, seed uint64) []byte {
	r := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	b := make([]byte, n)
	i := 0
	for ; i+8 <= n; i += 8 {
		binary.LittleEndian.PutUint64(b[i:], r.Uint64())
	}
	for ; i < n; i++ {
		b[i] = byte(r.Uint64())
	}
	return b
}

func unpackErr(t *testing.T, arc []byte) error {
	t.Helper()
	_, err := Unpack(ctx, bytes.NewReader(arc), t.TempDir())
	return err
}

func TestStressUnpackRejectsCorruptArchives(t *testing.T) {
	good := []byte("hello")
	manifest := Manifest{"a.txt": {SHA256: hashOf(good)}}
	valid := craftArchive(t,
		archiveEntry{name: "a.txt", typeflag: tar.TypeReg, body: good},
		archiveEntry{name: manifestName, typeflag: tar.TypeReg, body: craftManifest(t, manifest)},
	)
	garbageDB := append([]byte("SQLite format 3\x00"), seededBytes(5000, 7)...)
	cases := map[string][]byte{
		"empty input":            {},
		"plain text":             []byte("this is not a gzip stream at all, however long the tail"),
		"truncated gzip":         valid[:len(valid)/2],
		"cut mid-file":           valid[:len(valid)-10],
		"gzip of nothing":        craftArchive(t),
		"no manifest":            craftArchive(t, archiveEntry{name: "a.txt", typeflag: tar.TypeReg, body: good}),
		"manifest not json":      craftArchive(t, archiveEntry{name: "a.txt", typeflag: tar.TypeReg, body: good}, archiveEntry{name: manifestName, typeflag: tar.TypeReg, body: []byte("{oops")}),
		"manifest empty object":  craftArchive(t, archiveEntry{name: "a.txt", typeflag: tar.TypeReg, body: good}, archiveEntry{name: manifestName, typeflag: tar.TypeReg, body: []byte("{}")}),
		"wrong hash":             craftArchive(t, archiveEntry{name: "a.txt", typeflag: tar.TypeReg, body: good}, archiveEntry{name: manifestName, typeflag: tar.TypeReg, body: craftManifest(t, Manifest{"a.txt": {SHA256: hashOf([]byte("other"))}})}),
		"manifest lists a ghost": craftArchive(t, archiveEntry{name: "a.txt", typeflag: tar.TypeReg, body: good}, archiveEntry{name: manifestName, typeflag: tar.TypeReg, body: craftManifest(t, Manifest{"a.txt": {SHA256: hashOf(good)}, "ghost.txt": {SHA256: hashOf(good)}})}),
		"manifest omits a file":  craftArchive(t, archiveEntry{name: "a.txt", typeflag: tar.TypeReg, body: good}, archiveEntry{name: "b.txt", typeflag: tar.TypeReg, body: good}, archiveEntry{name: manifestName, typeflag: tar.TypeReg, body: craftManifest(t, manifest)}),
		"duplicate file entry": craftArchive(t,
			archiveEntry{name: "a.txt", typeflag: tar.TypeReg, body: good},
			archiveEntry{name: "a.txt", typeflag: tar.TypeReg, body: good},
			archiveEntry{name: manifestName, typeflag: tar.TypeReg, body: craftManifest(t, manifest)}),
		"two manifests": craftArchive(t,
			archiveEntry{name: "a.txt", typeflag: tar.TypeReg, body: good},
			archiveEntry{name: manifestName, typeflag: tar.TypeReg, body: craftManifest(t, manifest)},
			archiveEntry{name: manifestName, typeflag: tar.TypeReg, body: craftManifest(t, manifest)}),
		"corrupt database, honest hash": craftArchive(t,
			archiveEntry{name: "bad.sqlite", typeflag: tar.TypeReg, body: garbageDB},
			archiveEntry{name: manifestName, typeflag: tar.TypeReg, body: craftManifest(t, Manifest{"bad.sqlite": {SHA256: hashOf(garbageDB), SQLite: true}})}),
	}
	for name, arc := range cases {
		t.Run(name, func(t *testing.T) {
			if err := unpackErr(t, arc); err == nil {
				t.Fatalf("a %s archive restored without complaint", name)
			}
		})
	}
	// And the honest archive beside them still restores.
	dir := t.TempDir()
	m, err := Unpack(ctx, bytes.NewReader(valid), dir)
	must(t, err)
	if len(m) != 1 {
		t.Errorf("manifest = %v", m)
	}
	if body, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(body) != "hello" {
		t.Errorf("restored %q", body)
	}
}

func TestStressUnpackRejectsUnsafeEntries(t *testing.T) {
	good := []byte("x")
	oneFile := func(name string, e archiveEntry) []byte {
		return craftArchive(t, e,
			archiveEntry{name: manifestName, typeflag: tar.TypeReg,
				body: craftManifest(t, Manifest{name: {SHA256: hashOf(good)}})})
	}
	cases := map[string][]byte{
		"parent escape":     oneFile("../evil.txt", archiveEntry{name: "../evil.txt", typeflag: tar.TypeReg, body: good}),
		"absolute path":     oneFile("/evil.txt", archiveEntry{name: "/evil.txt", typeflag: tar.TypeReg, body: good}),
		"nested escape":     oneFile("a/../../evil.txt", archiveEntry{name: "a/../../evil.txt", typeflag: tar.TypeReg, body: good}),
		"escaping folder":   craftArchive(t, archiveEntry{name: "../evildir/", typeflag: tar.TypeDir}),
		"symlink entry":     oneFile("link.txt", archiveEntry{name: "link.txt", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"}),
		"hardlink entry":    oneFile("link.txt", archiveEntry{name: "link.txt", typeflag: tar.TypeLink, linkname: "/etc/passwd"}),
		"device entry":      oneFile("dev", archiveEntry{name: "dev", typeflag: tar.TypeChar}),
		"manifest is a dir": craftArchive(t, archiveEntry{name: manifestName, typeflag: tar.TypeDir}),
	}
	for name, arc := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "restore")
			must(t, os.MkdirAll(dir, 0o755))
			if _, err := Unpack(ctx, bytes.NewReader(arc), dir); err == nil {
				t.Fatalf("a %s archive restored without complaint", name)
			}
			entries, err := os.ReadDir(root)
			must(t, err)
			for _, e := range entries {
				if e.Name() != "restore" {
					t.Errorf("%s escaped the restore folder: %s", name, e.Name())
				}
			}
		})
	}
}

// Regression: a manifest naming a file outside the restore folder, with
// an empty hash, once passed verification by checking that outside file.
func TestStressUnpackManifestCannotEscape(t *testing.T) {
	root := t.TempDir()
	victim := filepath.Join(root, "victim.sqlite")
	db, err := open(victim, false)
	must(t, err)
	_, err = db.Exec("CREATE TABLE t(x)")
	must(t, err)
	db.Close()

	for name, entry := range map[string]Entry{
		"as a database":         {SHA256: "", SQLite: true},
		"as a plain file":       {SHA256: ""},
		"ghost with empty hash": {SHA256: ""},
	} {
		key := "../../victim.sqlite"
		if strings.HasPrefix(name, "ghost") {
			key = "ghost.txt"
		}
		arc := craftArchive(t,
			archiveEntry{name: "a.txt", typeflag: tar.TypeReg, body: []byte("a")},
			archiveEntry{name: manifestName, typeflag: tar.TypeReg, body: craftManifest(t, Manifest{key: entry})})
		dir := filepath.Join(root, "deep", "restore")
		must(t, os.MkdirAll(dir, 0o755))
		if _, err := Unpack(ctx, bytes.NewReader(arc), dir); err == nil {
			t.Errorf("%s: the manifest was believed", name)
		}
		// The victim outside must be untouched: still a working database.
		db, err := open(victim, false)
		must(t, err)
		var n string
		must(t, db.QueryRow("SELECT count(*) FROM sqlite_schema").Scan(&n))
		db.Close()
	}
}

func TestStressPackRejectsIrregularTrees(t *testing.T) {
	pack := func(t *testing.T, dir string) error {
		t.Helper()
		var buf bytes.Buffer
		_, err := Pack(ctx, dir, nil, t.TempDir(), &buf)
		return err
	}
	t.Run("symlink to a file", func(t *testing.T) {
		dir := t.TempDir()
		put(t, filepath.Join(dir, "a.txt"), "a")
		must(t, os.Symlink(filepath.Join(dir, "a.txt"), filepath.Join(dir, "link.txt")))
		if err := pack(t, dir); err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Errorf("err = %v", err)
		}
		// Skipping it is the documented way out, and it works.
		var buf bytes.Buffer
		_, err := Pack(ctx, dir, []string{"link.txt"}, t.TempDir(), &buf)
		must(t, err)
	})
	t.Run("symlink to a folder", func(t *testing.T) {
		dir := t.TempDir()
		put(t, filepath.Join(dir, "real/a.txt"), "a")
		must(t, os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "alias")))
		if err := pack(t, dir); err == nil {
			t.Error("a symlinked folder was followed")
		}
	})
	t.Run("fifo", func(t *testing.T) {
		dir := t.TempDir()
		put(t, filepath.Join(dir, "a.txt"), "a")
		makeFifo(t, filepath.Join(dir, "pipe"))
		if err := pack(t, dir); err == nil || !strings.Contains(err.Error(), "pipe") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("only empty folders", func(t *testing.T) {
		dir := t.TempDir()
		must(t, os.MkdirAll(filepath.Join(dir, "empty/sub"), 0o755))
		if err := pack(t, dir); err == nil || !strings.Contains(err.Error(), "nothing to back up") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("root is a file", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "a.txt")
		put(t, file, "a")
		if err := pack(t, file); err == nil {
			t.Error("a single file packed as an app")
		}
	})
	t.Run("root does not exist", func(t *testing.T) {
		if err := pack(t, filepath.Join(t.TempDir(), "missing")); err == nil {
			t.Error("a missing app folder packed")
		}
	})
	t.Run("unreadable folder", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads through permissions")
		}
		dir := t.TempDir()
		put(t, filepath.Join(dir, "a.txt"), "a")
		must(t, os.Chmod(dir, 0o000))
		defer os.Chmod(dir, 0o755)
		if err := pack(t, dir); err == nil {
			t.Error("an unreadable app folder packed")
		}
	})
}

func roundTrip(t *testing.T, dir string, skip []string) (Manifest, string) {
	t.Helper()
	var buf bytes.Buffer
	m, err := Pack(ctx, dir, skip, t.TempDir(), &buf)
	must(t, err)
	to := t.TempDir()
	m2, err := Unpack(ctx, bytes.NewReader(buf.Bytes()), to)
	must(t, err)
	if len(m) != len(m2) {
		t.Fatalf("pack listed %d files, unpack proved %d", len(m), len(m2))
	}
	return m, to
}

func TestStressPackHandlesExtremeTrees(t *testing.T) {
	t.Run("many files in deep folders", func(t *testing.T) {
		dir := t.TempDir()
		for i := range 300 {
			put(t, filepath.Join(dir, fmt.Sprintf("d%02d/sub/f%03d.txt", i%10, i)), "x")
		}
		deep := dir
		for range 40 {
			deep = filepath.Join(deep, "n")
		}
		put(t, filepath.Join(deep, "bottom.txt"), "deep")
		m, to := roundTrip(t, dir, nil)
		if len(m) != 301 {
			t.Errorf("%d files in the manifest, want 301", len(m))
		}
		rel, err := filepath.Rel(dir, filepath.Join(deep, "bottom.txt"))
		must(t, err)
		if body, _ := os.ReadFile(filepath.Join(to, rel)); string(body) != "deep" {
			t.Errorf("the deepest file restored as %q", body)
		}
	})
	t.Run("a large file", func(t *testing.T) {
		dir := t.TempDir()
		want := seededBytes(8<<20, 42)
		putBytes(t, filepath.Join(dir, "big.bin"), want)
		_, to := roundTrip(t, dir, nil)
		got, err := os.ReadFile(filepath.Join(to, "big.bin"))
		must(t, err)
		if hashOf(got) != hashOf(want) {
			t.Error("the large file did not survive")
		}
	})
	t.Run("awkward names", func(t *testing.T) {
		dir := t.TempDir()
		for _, name := range []string{"with space.txt", "café ☃.txt", ".hidden", "UPPER.TXT", "a=b,c.txt", "dir with spaces/f.txt"} {
			put(t, filepath.Join(dir, name), "body of "+name)
		}
		_, to := roundTrip(t, dir, nil)
		for _, name := range []string{"with space.txt", "café ☃.txt", ".hidden", "UPPER.TXT", "a=b,c.txt", "dir with spaces/f.txt"} {
			body, err := os.ReadFile(filepath.Join(to, name))
			if err != nil || string(body) != "body of "+name {
				t.Errorf("%s: %q %v", name, body, err)
			}
		}
	})
	t.Run("database only, empty file beside it", func(t *testing.T) {
		dir := t.TempDir()
		db, err := open(filepath.Join(dir, "only.sqlite"), false)
		must(t, err)
		_, err = db.Exec("CREATE TABLE t(x); INSERT INTO t VALUES('row')")
		must(t, err)
		db.Close()
		put(t, filepath.Join(dir, "empty.txt"), "")
		m, to := roundTrip(t, dir, nil)
		if !m["only.sqlite"].SQLite || m["empty.txt"].SQLite {
			t.Errorf("manifest = %v", m)
		}
		r, err := open(filepath.Join(to, "only.sqlite"), false)
		must(t, err)
		defer r.Close()
		var v string
		must(t, r.QueryRow("SELECT x FROM t").Scan(&v))
		if v != "row" {
			t.Errorf("restored row %q", v)
		}
	})
	t.Run("sidecars: database journal dropped, lookalikes kept", func(t *testing.T) {
		// At scan level: a real sidecar of a database is dropped (the copy
		// already holds it), a lookalike text file is not. A fake journal
		// cannot go through Pack itself: opened read-only beside a hot
		// journal SQLite must refuse, and that refusal is its own test
		// in main_test.go's corrupt-database cases.
		dir := t.TempDir()
		db, err := open(filepath.Join(dir, "database.sqlite"), false)
		must(t, err)
		_, err = db.Exec("CREATE TABLE t(x)")
		must(t, err)
		db.Close()
		put(t, filepath.Join(dir, "database.sqlite-journal"), "stale journal bytes")
		put(t, filepath.Join(dir, "database.sqlite-shm"), "stale shm bytes")
		put(t, filepath.Join(dir, "notes-wal"), "a text file ending in -wal")
		_, dbs, files, err := scan(dir, nil)
		must(t, err)
		if len(dbs) != 1 {
			t.Fatalf("scan found %d databases", len(dbs))
		}
		for _, f := range files {
			if f.rel == "database.sqlite-journal" || f.rel == "database.sqlite-shm" {
				t.Errorf("scan kept the sidecar %s", f.rel)
			}
		}
		kept := false
		for _, f := range files {
			kept = kept || f.rel == "notes-wal"
		}
		if !kept {
			t.Error("scan dropped an unrelated -wal text file")
		}
		// End to end, the lookalike beside a live database is backed up.
		liveDir, liveDB := liveApp(t)
		put(t, filepath.Join(liveDir, "notes-wal"), "a text file ending in -wal")
		m, to := roundTrip(t, liveDir, nil)
		if _, ok := m["notes-wal"]; !ok {
			t.Error("an unrelated -wal text file was not backed up")
		}
		if _, err := os.Stat(filepath.Join(to, "notes-wal")); err != nil {
			t.Error(err)
		}
		liveDB.Close()
	})
	t.Run("skip patterns match names and paths", func(t *testing.T) {
		dir := t.TempDir()
		put(t, filepath.Join(dir, "a.log"), "log")
		put(t, filepath.Join(dir, "deep/b.log"), "log")
		put(t, filepath.Join(dir, "cache/junk"), "junk")
		put(t, filepath.Join(dir, "keep/c.txt"), "keep")
		m, _ := roundTrip(t, dir, []string{"*.log", "cache"})
		if len(m) != 1 {
			t.Errorf("manifest = %v, want only keep/c.txt", m)
		}
	})
}

func TestStressContextCancellation(t *testing.T) {
	cancelled := func() (context.Context, context.CancelFunc) {
		c, cancel := context.WithCancel(context.Background())
		cancel()
		return c, cancel
	}
	t.Run("pack stops", func(t *testing.T) {
		dir := t.TempDir()
		put(t, filepath.Join(dir, "a.txt"), "a")
		c, cancel := cancelled()
		defer cancel()
		var buf bytes.Buffer
		if _, err := Pack(c, dir, nil, t.TempDir(), &buf); !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	})
	t.Run("pack stops mid-archive", func(t *testing.T) {
		dir := t.TempDir()
		for i := range 50 {
			put(t, filepath.Join(dir, fmt.Sprintf("f%02d.txt", i)), strings.Repeat("x", 1000))
		}
		c, cancel := context.WithCancel(context.Background())
		defer cancel()
		h := &hookWriter{f: cancel}
		if _, err := Pack(c, dir, nil, t.TempDir(), h); !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	})
	t.Run("unpack stops", func(t *testing.T) {
		dir := t.TempDir()
		put(t, filepath.Join(dir, "a.txt"), "a")
		var buf bytes.Buffer
		must(t, func() error { _, err := Pack(ctx, dir, nil, t.TempDir(), &buf); return err }())
		c, cancel := cancelled()
		defer cancel()
		if _, err := Unpack(c, bytes.NewReader(buf.Bytes()), t.TempDir()); !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	})
	t.Run("nil contexts are tolerated", func(t *testing.T) {
		dir := t.TempDir()
		put(t, filepath.Join(dir, "a.txt"), "a")
		var buf bytes.Buffer
		m, err := Pack(nil, dir, nil, t.TempDir(), &buf) //nolint:staticcheck // deliberately nil
		must(t, err)
		if len(m) != 1 {
			t.Errorf("manifest = %v", m)
		}
		if _, err := Unpack(nil, bytes.NewReader(buf.Bytes()), t.TempDir()); err != nil { //nolint:staticcheck // deliberately nil
			t.Errorf("err = %v", err)
		}
	})
}

func TestStressConcurrentPackAndUnpack(t *testing.T) {
	dir, _ := liveApp(t)
	var arc bytes.Buffer
	must(t, func() error { _, err := Pack(ctx, dir, nil, t.TempDir(), &arc); return err }())
	errs := make(chan error, 8)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			var buf bytes.Buffer
			_, err := Pack(ctx, dir, nil, t.TempDir(), &buf)
			if err == nil {
				_, err = Unpack(ctx, bytes.NewReader(buf.Bytes()), t.TempDir())
			}
			errs <- err
		}()
		go func() {
			defer wg.Done()
			_, err := Unpack(ctx, bytes.NewReader(arc.Bytes()), t.TempDir())
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
}

func TestStressConfigRejectsMalformed(t *testing.T) {
	load := func(body string) (*Config, error) {
		file := filepath.Join(t.TempDir(), "c.yml")
		put(t, file, body)
		return LoadConfig(file)
	}
	bad := map[string]string{
		"duplicate key":        "machine: a\nmachine: b\nto: /b\napps: {a: {path: /a}}\n",
		"second document":      "machine: m\nto: /b\napps: {a: {path: /a}}\n---\nmachine: other\n",
		"empty file":           "",
		"comment only":         "# nothing here\n",
		"top level list":       "- just\n- a\n- list\n",
		"apps as a list":       "machine: m\nto: /b\napps: [a]\n",
		"uppercase machine":    "machine: MyServer\nto: /b\napps: {a: {path: /a}}\n",
		"machine leading dash": "machine: -bad\nto: /b\napps: {a: {path: /a}}\n",
		"machine underscore":   "machine: a_b\nto: /b\napps: {a: {path: /a}}\n",
		"no destination":       "machine: m\napps: {a: {path: /a}}\n",
		"fractional days":      "machine: m\nto: /b\nevery: 1.5d\napps: {a: {path: /a}}\n",
		"negative days":        "machine: m\nto: /b\nevery: -3d\napps: {a: {path: /a}}\n",
		"days over a century":  "machine: m\nto: /b\nevery: 200000d\napps: {a: {path: /a}}\n",
		"days just over":       "machine: m\nto: /b\nevery: 36501d\napps: {a: {path: /a}}\n",
		"negative top keep":    "machine: m\nto: /b\nkeep: -5\napps: {a: {path: /a, keep: 3}}\n",
		"zero keep inherited":  "machine: m\nto: /b\nkeep: 0\napps: {a: {path: /a}}\n",
		"keep as text":         "machine: m\nto: /b\napps: {a: {path: /a, keep: many}}\n",
		"bad skip pattern":     "machine: m\nto: /b\napps: {a: {path: /a, skip: ['[']}}\n",
		"app without path":     "machine: m\nto: /b\napps: {a: {every: 1d}}\n",
	}
	for name, body := range bad {
		if _, err := load(body); err == nil {
			t.Errorf("%s: accepted:\n%s", name, body)
		}
	}
	// The boundaries on the accepted side.
	c, err := load("machine: a\nto: /b\nevery: 36500d\napps: {0app: {path: /a, every: \"14d\", keep: 1}}\n")
	must(t, err)
	if c.Machine != "a" || c.Every != 36500 || c.Apps["0app"].Every != 14 || c.Apps["0app"].Keep != 1 {
		t.Errorf("boundary config: %+v", c)
	}
	if d := c.Every.Duration(); d <= 0 {
		t.Errorf("36500d as a Duration is %v", d)
	}
}

func TestStressNextDueBoundaries(t *testing.T) {
	for _, c := range []struct {
		last  time.Time
		every Days
		want  time.Time
	}{
		{at(2026, 12, 21, 5, 0), 1, at(2026, 12, 22, 6, 0)},  // exactly at the slack edge: counts for today's tick
		{at(2026, 12, 21, 4, 59), 1, at(2026, 12, 21, 6, 0)}, // a minute earlier: yesterday's tick
		{at(2026, 12, 21, 6, 0), 1, at(2026, 12, 22, 6, 0)},
		{at(2026, 12, 31, 15, 0), 1, at(2027, 1, 1, 6, 0)},   // year boundary
		{at(2028, 2, 29, 15, 0), 1, at(2028, 3, 1, 6, 0)},    // leap day
		{at(2026, 12, 21, 15, 0), 7, at(2026, 12, 28, 6, 0)}, // a week on, same tick shape
	} {
		if got := nextDue(c.last, c.every); !got.Equal(c.want) {
			t.Errorf("nextDue(%v, %dd) = %v, want %v", c.last, c.every, got, c.want)
		}
	}
	// A large interval stays in the future and on a tick.
	got := nextDue(at(2026, 12, 21, 15, 0), 36500)
	if !got.After(at(2026, 12, 21, 15, 0)) || got.Hour() != tickHour || got.Minute() != 0 {
		t.Errorf("nextDue with 36500d = %v", got)
	}
	// Zones convert: 20:00 at +14 is 06:00 UTC, that morning's tick.
	plus14 := time.FixedZone("x", 14*3600)
	last := time.Date(2026, 12, 21, 20, 0, 0, 0, plus14)
	if got := nextDue(last, 1); !got.Equal(at(2026, 12, 22, 6, 0)) {
		t.Errorf("nextDue in +14 = %v", got)
	}
}

func TestStressSecretsParsing(t *testing.T) {
	got := parseSecrets([]string{
		"# a comment", "", "   ", "no-equals-here",
		"R2_ACCESS_KEY_ID=abc", "  SPACED =value", "EMPTY=", "WITH_EQUALS=a=b=c",
		"R2_ACCESS_KEY_ID=last-wins", "CRLF=carriage\r",
	})
	for key, want := range map[string]string{
		"R2_ACCESS_KEY_ID": "last-wins", "EMPTY": "", "WITH_EQUALS": "a=b=c", "CRLF": "carriage",
	} {
		if got[key] != want {
			t.Errorf("%s = %q, want %q (all: %v)", key, got[key], want, got)
		}
	}
	if _, ok := got["SPACED"]; !ok {
		t.Errorf("a name with spaces was dropped: %v", got)
	}
	if os.Geteuid() != 0 {
		dir := t.TempDir()
		put(t, filepath.Join(dir, "env"), "R2_ACCESS_KEY_ID=x\n")
		must(t, os.Chmod(filepath.Join(dir, "env"), 0o000))
		defer os.Chmod(filepath.Join(dir, "env"), 0o600)
		if _, err := loadSecrets(filepath.Join(dir, "env")); err == nil || !strings.Contains(err.Error(), "only root") {
			t.Errorf("an unreadable env file: %v", err)
		}
	}
}

func TestStressIsDatabase(t *testing.T) {
	dir := t.TempDir()
	header := []byte("SQLite format 3\x00")
	for name, body := range map[string][]byte{
		"header only":  header,
		"short prefix": header[:15],
		"empty":        {},
		"text":         []byte("SQLite format 3 and some plain text pretending"),
	} {
		file := filepath.Join(dir, name+".db")
		putBytes(t, file, body)
		isdb, err := isDatabase(file)
		must(t, err)
		if want := name == "header only"; isdb != want {
			t.Errorf("%s: isDatabase = %v, want %v", name, isdb, want)
		}
	}
	// A database living only in its WAL: no main file yet, WAL non-empty.
	walOnly := filepath.Join(dir, "walonly.sqlite")
	putBytes(t, walOnly+"-wal", []byte("frames"))
	if isdb, err := isDatabase(walOnly); err != nil || !isdb {
		t.Errorf("WAL-only: isDatabase = %v, %v", isdb, err)
	}
	// An empty WAL proves nothing.
	putBytes(t, walOnly+"-wal", nil)
	putBytes(t, walOnly, nil)
	if isdb, _ := isDatabase(walOnly); isdb {
		t.Error("an empty main file and empty WAL read as a database")
	}
}

func TestStressSlugAndQuotingHelpers(t *testing.T) {
	for in, want := range map[string]string{
		"My Server!": "my-server", "!!!": "", "--a--": "a", "Café": "caf", "a_b": "a-b", "": "",
	} {
		if got := slugify(in); got != want {
			t.Errorf("slugify(%q) = %q, want %q", in, got, want)
		}
	}
	taken := []namedApp{{name: "app"}, {name: "app-2"}}
	if got := unique("app", taken); got != "app-3" {
		t.Errorf("unique collision = %q", got)
	}
	if got := unique("", taken); got != "app-3" {
		t.Errorf("unique empty = %q", got)
	}
	for in, want := range map[string]string{
		"/x/%h.yml":           "/x/%%h.yml",
		"/x/with%spec.yml":    "/x/with%%spec.yml",
		"/x/a\"b":             `"/x/a\"b"`,
		"/x/with'quote":       `"/x/with'quote"`,
		"/x/with \"both\" %h": `"/x/with \"both\" %%h"`,
		"":                    `""`,
	} {
		if got := quoteUnitArg(in); got != want {
			t.Errorf("quoteUnitArg(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestStressFolderStoreConfinesKeys(t *testing.T) {
	root := t.TempDir()
	store := folderStore(filepath.Join(root, "backups"))
	must(t, os.MkdirAll(string(store), 0o755))
	src := filepath.Join(root, "src.txt")
	put(t, src, "payload")
	for _, key := range []string{"../escape.txt", "a/../../escape.txt", "/abs.txt", ".."} {
		if err := store.Put(ctx, key, src); err == nil {
			t.Errorf("Put(%q) wrote outside the store", key)
		}
		if _, err := store.Get(ctx, key); err == nil {
			t.Errorf("Get(%q) read outside the store", key)
		}
		if err := store.Delete(ctx, key); err == nil {
			t.Errorf("Delete(%q) removed outside the store", key)
		}
	}
	for _, folder := range []string{"../escape", "a/../../escape", ".."} {
		if _, err := store.List(ctx, folder); err == nil {
			t.Errorf("List(%q) looked outside the store", folder)
		}
	}
	// A leading slash is normalized away by both adapters, staying inside.
	if keys, err := store.List(ctx, "/abs.txt"); err != nil || len(keys) != 0 {
		t.Errorf("List(/abs.txt) = %v, %v", keys, err)
	}
	entries, err := os.ReadDir(root)
	must(t, err)
	for _, e := range entries {
		if e.Name() != "backups" && e.Name() != "src.txt" {
			t.Errorf("something escaped into %s", e.Name())
		}
	}
}

func TestStressFolderStoreBasics(t *testing.T) {
	root := t.TempDir()
	store := folderStore(root)
	src1 := filepath.Join(t.TempDir(), "one")
	src2 := filepath.Join(t.TempDir(), "two")
	put(t, src1, "longer-content")
	put(t, src2, "short")
	must(t, store.Put(ctx, "m/a/20260101T000000Z.tar.gz", src1))
	must(t, store.Put(ctx, "m/a/20260101T000000Z.tar.gz", src2)) // a shorter overwrite, whole
	rc, err := store.Get(ctx, "m/a/20260101T000000Z.tar.gz")
	must(t, err)
	body, _ := io.ReadAll(rc)
	rc.Close()
	if string(body) != "short" {
		t.Errorf("overwritten key held %q", body)
	}
	if _, err := store.Get(ctx, "m/a/missing.tar.gz"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Get missing: %v", err)
	}
	// Deleting what is already gone is fine, twice over.
	must(t, store.Delete(ctx, "m/a/missing.tar.gz"))
	must(t, store.Delete(ctx, "m/a/20260101T000000Z.tar.gz"))
	must(t, store.Delete(ctx, "m/a/20260101T000000Z.tar.gz"))
	// Listing a machine with no folder yet is empty, not an error.
	if keys, err := store.ListApps(ctx, "never-heard-of-it"); err != nil || len(keys) != 0 {
		t.Errorf("ListApps missing machine: %v %v", keys, err)
	}
	// A dangling symlink named like an app must not break listing the rest.
	must(t, store.Put(ctx, "m/real/20260101T000000Z.tar.gz", src1))
	must(t, os.Symlink(filepath.Join(root, "gone"), filepath.Join(root, "m", "dangling")))
	keys, err := store.ListApps(ctx, "m")
	must(t, err)
	if len(keys) != 1 || keys[0] != "m/real/20260101T000000Z.tar.gz" {
		t.Errorf("ListApps with a dangling symlink: %v", keys)
	}
}

func TestStressFolderStoreConcurrentPut(t *testing.T) {
	root := t.TempDir()
	store := folderStore(root)
	const writers = 8
	srcs := make([]string, writers)
	bodies := make([]string, writers)
	for i := range writers {
		bodies[i] = fmt.Sprintf("writer-%d-%s", i, strings.Repeat("x", 5000))
		srcs[i] = filepath.Join(t.TempDir(), fmt.Sprintf("src%d", i))
		put(t, srcs[i], bodies[i])
	}
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := range writers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- store.Put(ctx, "m/a/same.tar.gz", srcs[i])
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		must(t, err)
	}
	rc, err := store.Get(ctx, "m/a/same.tar.gz")
	must(t, err)
	body, _ := io.ReadAll(rc)
	rc.Close()
	if !slices.Contains(bodies, string(body)) {
		t.Errorf("concurrent puts interleaved: %d bytes held", len(body))
	}
	entries, err := os.ReadDir(filepath.Join(root, "m/a"))
	must(t, err)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".revive-part-") {
			t.Errorf("temporary file left behind: %s", e.Name())
		}
	}
}

func TestStressOpenStoreValidation(t *testing.T) {
	full := Secrets{"R2_ACCOUNT_ID": "acct", "R2_ACCESS_KEY_ID": "id", "R2_SECRET_ACCESS_KEY": "secret"}
	for _, to := range []string{"r2://", "r2://a/b", "r2://has space", "r2://tab\there", "relative/path", ""} {
		if _, err := OpenStore(to, full); err == nil {
			t.Errorf("OpenStore(%q) accepted", to)
		}
	}
	if _, err := OpenStore("r2://good-bucket", Secrets{}); err == nil || !strings.Contains(err.Error(), "missing environment") {
		t.Errorf("r2 without keys: %v", err)
	}
	if s, err := OpenStore("r2://good-bucket", full); err != nil || s == nil {
		t.Errorf("r2 with keys: %v %v", s, err)
	}
	if s, err := OpenStore(t.TempDir(), nil); err != nil || s == nil {
		t.Errorf("folder destination: %v %v", s, err)
	}
}

func TestStressParseBackups(t *testing.T) {
	folder := "bulbasaur/bulto"
	keys := []string{
		folder + "/20261220T060000Z.tar.gz",
		folder + "/20261221T060000Z.tar.gz",
		folder + "/notes.txt",
		folder + "/20261301T060000Z.tar.gz",     // month 13
		folder + "/20261221t060000z.tar.gz",     // lowercase
		folder + "/sub/20261222T060000Z.tar.gz", // nested deeper than an app folder
		folder + "/20261221T060000Z.tar",        // wrong suffix
		"other/app/20261223T060000Z.tar.gz",     // another folder entirely
	}
	got := parseBackups(folder, keys)
	if len(got) != 2 {
		t.Fatalf("parsed %d backups from %v", len(got), got)
	}
	if got[0].Key != folder+"/20261221T060000Z.tar.gz" || got[1].Key != folder+"/20261220T060000Z.tar.gz" {
		t.Errorf("newest first: %v", got)
	}
	if got := parseBackups(folder, []string{folder + "/20261221T060000Z.tar.gz", folder + "/20261221T060000Z.tar.gz"}); len(got) != 2 {
		t.Errorf("duplicate keys counted %d times", len(got))
	}
	if got := parseBackups(folder, nil); len(got) != 0 {
		t.Errorf("no keys parsed %v", got)
	}
}

func TestStressRestoreSpecificBackup(t *testing.T) {
	dir := t.TempDir()
	put(t, filepath.Join(dir, "version.txt"), "first")
	s, now := reviver(t, dir, folderStore(t.TempDir()))
	s.Apps["bulto"].Keep = 9
	must(t, s.Run(ctx, []string{"bulto"}, true))
	*now = now.Add(time.Hour)
	put(t, filepath.Join(dir, "version.txt"), "second")
	must(t, s.Run(ctx, []string{"bulto"}, true))

	all, err := s.Backups(ctx, "bulto")
	must(t, err)
	if len(all) != 2 {
		t.Fatalf("%d backups", len(all))
	}
	old := filepath.Join(t.TempDir(), "old")
	must(t, s.Restore(ctx, "bulto", old, all[1].Key))
	if body, _ := os.ReadFile(filepath.Join(old, "version.txt")); string(body) != "first" {
		t.Errorf("restoring by key gave %q, want the older backup", body)
	}
	newest := filepath.Join(t.TempDir(), "newest")
	must(t, s.Restore(ctx, "bulto", newest, ""))
	if body, _ := os.ReadFile(filepath.Join(newest, "version.txt")); string(body) != "second" {
		t.Errorf("restoring the newest gave %q", body)
	}
	// A bare file name is not a key: list shows the whole key, and so does restore want it.
	if err := s.Restore(ctx, "bulto", filepath.Join(t.TempDir(), "x"), filepath.Base(all[0].Key)); err == nil {
		t.Error("a bare file name restored")
	}
}

func TestStressFailedRestoreLeavesAnEmptyFolder(t *testing.T) {
	dir := t.TempDir()
	put(t, filepath.Join(dir, "a.txt"), "good")
	storeRoot := t.TempDir()
	s, _ := reviver(t, dir, folderStore(storeRoot))
	must(t, s.Run(ctx, []string{"bulto"}, true))
	all, err := s.Backups(ctx, "bulto")
	must(t, err)
	// Corrupt the stored archive the way an interrupted copy would.
	held := filepath.Join(storeRoot, filepath.FromSlash(all[0].Key))
	body, err := os.ReadFile(held)
	must(t, err)
	must(t, os.WriteFile(held, body[:len(body)/2], 0o600))

	to := filepath.Join(t.TempDir(), "restored")
	if err := s.Restore(ctx, "bulto", to, ""); err == nil {
		t.Fatal("a cut archive restored")
	}
	entries, err := os.ReadDir(to)
	must(t, err)
	if len(entries) != 0 {
		t.Errorf("a failed restore left %d entries behind; a retry would refuse the folder", len(entries))
	}
	if err := s.Restore(ctx, "bulto", to, ""); err == nil {
		t.Error("the retry restored a cut archive")
	}
	if err := s.Check(ctx, []string{"bulto"}); err == nil {
		t.Error("check passed a cut archive")
	}
}

func TestStressRestoreAndCheckMissingThings(t *testing.T) {
	dir := t.TempDir()
	put(t, filepath.Join(dir, "a.txt"), "a")
	s, _ := reviver(t, dir, folderStore(t.TempDir()))
	if err := s.Check(ctx, []string{"bulto"}); err == nil || !strings.Contains(err.Error(), "no backups yet") {
		t.Errorf("check with no backups: %v", err)
	}
	if err := s.Restore(ctx, "bulto", filepath.Join(t.TempDir(), "out"), ""); err == nil {
		t.Error("restore with no backups succeeded")
	}
	afile := filepath.Join(t.TempDir(), "afile")
	put(t, afile, "x")
	must(t, s.Run(ctx, []string{"bulto"}, true))
	if err := s.Restore(ctx, "bulto", afile, ""); err == nil || !strings.Contains(err.Error(), "is a file") {
		t.Errorf("restore into a file: %v", err)
	}
	s.Apps["blog"] = s.Apps["bulto"]
	if got, err := s.pick([]string{"bulto", "bulto"}); err != nil || len(got) != 1 {
		t.Errorf("pick duplicates: %v %v", got, err)
	}
	if got, err := s.pick([]string{"bulto", "blog", "bulto"}); err != nil {
		t.Fatal(err)
	} else if len(got) != 2 || got[0] != "bulto" {
		t.Errorf("pick dedupe order: %v", got)
	}
	if _, err := s.pick([]string{"nope"}); err == nil || !strings.Contains(err.Error(), "no app called") {
		t.Errorf("pick unknown: %v", err)
	}
}

func TestStressSecondRunIsRefused(t *testing.T) {
	dir := t.TempDir()
	put(t, filepath.Join(dir, "a.txt"), "a")
	store := t.TempDir()
	file := filepath.Join(dir, "revive.yml")
	put(t, file, fmt.Sprintf("machine: m\nto: %s\napps: {shop: {path: %s}}\n", store, dir))
	lock, err := os.OpenFile(filepath.Join(dir, "revive.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	must(t, err)
	defer lock.Close()
	must(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	if _, err := runWithLoaded(ctx, file, "run", []string{"-force"}); err == nil || !strings.Contains(err.Error(), "already in progress") {
		t.Errorf("a second run while one holds the lock: %v", err)
	}
	must(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_UN))
	must(t, lock.Close())
	loaded, err := runWithLoaded(ctx, file, "run", []string{"-force"})
	must(t, err)
	if loaded == nil {
		t.Error("a finished run lost its loaded config")
	}
	s := &Reviver{loaded.Config, folderStore(store), time.Now, io.Discard}
	all, err := s.Backups(ctx, "shop")
	must(t, err)
	if len(all) != 1 {
		t.Errorf("%d backups after the lock released", len(all))
	}
}

func TestStressMailFailures(t *testing.T) {
	fakeResend(t)
	secrets := Secrets{"RESEND_API_KEY": "key", "ALERT_FROM": "a@example.com", "ALERT_TO": "b@example.com"}
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sendMail(cctx, secrets, "x", "x"); err == nil {
		t.Error("a cancelled send looked sent")
	}
	for name, s := range map[string]Secrets{
		"nothing": {}, "key only": {"RESEND_API_KEY": "k"},
		"no recipient": {"RESEND_API_KEY": "k", "ALERT_FROM": "a@x"},
		"complete":     secrets,
	} {
		if want := name == "complete"; canMail(s) != want {
			t.Errorf("canMail(%s) = %v, want %v", name, canMail(s), want)
		}
	}
}

func TestStressExamplesLoad(t *testing.T) {
	for _, file := range []string{"examples/folder.yml", "examples/r2.yml"} {
		c, err := LoadConfig(file)
		must(t, err)
		if c.Machine == "" || c.To == "" || len(c.Apps) == 0 {
			t.Errorf("%s loaded as %+v", file, c)
		}
		for name, a := range c.Apps {
			if !filepath.IsAbs(a.Path) {
				t.Errorf("%s: app %s path %q is not absolute", file, name, a.Path)
			}
		}
	}
}
