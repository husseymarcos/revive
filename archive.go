package main

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"modernc.org/sqlite"
)

const manifestName = "revive.json"

// Entry is what the manifest, the archive's last file, records about each file.
type Entry struct {
	SHA256 string `json:"sha256"`
	SQLite bool   `json:"sqlite,omitempty"`
}

type Manifest map[string]Entry

func open(file string, readOnly bool) (*sql.DB, error) {
	// The integrity check looks up every index entry in its table. SQLite's
	// default 2 MB cache turns most of those into a read from the file, so
	// allow 64 MB (cache_size counts KiB when negative).
	u := url.URL{Scheme: "file", Path: file, RawQuery: "_pragma=busy_timeout(10000)&_pragma=cache_size(-64000)"}
	if readOnly {
		u.RawQuery += "&mode=ro"
	}
	db, err := sql.Open("sqlite", u.String())
	if err == nil {
		db.SetMaxOpenConns(1)
	}
	return db, err
}

// copyDatabase takes a consistent copy of a database that may be in use. It
// copies pages with SQLite's backup API rather than VACUUM INTO, which can
// renumber the rowids that search and vector indexes point at.
func copyDatabase(ctx context.Context, from, to string) error {
	db, err := open(from, true)
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Raw(func(driver any) error {
		b, err := driver.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		}).NewBackup(to)
		if err != nil {
			return err
		}
		_, err = b.Step(-1) // every page in one step, so no write lands in between
		return errors.Join(err, b.Finish())
	})
}

// The checks SQLite offers. Only the full one compares every index with its
// table, which is most of its cost.
const (
	fullCheck  = "integrity_check"
	quickCheck = "quick_check"
)

func checkDatabase(ctx context.Context, file, check string) error {
	db, err := open(file, false)
	if err != nil {
		return err
	}
	defer db.Close()
	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA "+check+"(1)").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("%s: %s", check, result)
	}
	// Leaves the copy as one file, with no -wal beside it.
	return db.QueryRowContext(ctx, "PRAGMA journal_mode=DELETE").Scan(&result)
}

func isDatabase(file string) (bool, error) {
	if st, err := os.Stat(file + "-wal"); err == nil && st.Size() > 0 {
		return true, nil // a new database can live entirely in its WAL
	}
	f, err := os.Open(file)
	if err != nil {
		return false, err
	}
	defer f.Close()
	head := make([]byte, 16)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return false, err
	}
	return string(head[:n]) == "SQLite format 3\x00", nil
}

func skipped(rel string, patterns []string) bool {
	for _, p := range patterns {
		for _, name := range []string{rel, path.Base(rel)} {
			if ok, _ := path.Match(p, name); ok {
				return true
			}
		}
	}
	return false
}

// Files that give away a database server. Only SQLite can be copied in use.
var servers = map[string]string{"PG_VERSION": "Postgres", "ibdata1": "MySQL", "WiredTiger": "MongoDB"}

type found struct {
	rel  string
	info fs.FileInfo
}

func scan(root string, skip []string) (dirs, dbs, files []found, err error) {
	// The volume itself may be a symlink; nothing below it is followed.
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return
	}
	databases := map[string]bool{}
	err = filepath.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if file == root {
			return nil
		}
		rel, _ := filepath.Rel(root, file)
		if skipped(filepath.ToSlash(rel), skip) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			dirs = append(dirs, found{rel, info})
		case info.Mode().IsRegular():
			if filepath.ToSlash(rel) == manifestName {
				return fmt.Errorf("%s at the top of %s would clash with Revive's own manifest of the same name: rename it, or add it to skip", manifestName, root)
			}
			if server := servers[d.Name()]; server != "" {
				return fmt.Errorf("%s holds a %s database, and copying its files while it runs can corrupt the backup: dump it to a file and back that up, or add it to skip", cmp.Or(filepath.Dir(rel), "."), server)
			}
			db, err := isDatabase(file)
			if err != nil {
				return err
			}
			if db {
				databases[rel] = true
				dbs = append(dbs, found{rel, info})
			} else {
				files = append(files, found{rel, info})
			}
		default:
			return fmt.Errorf("%s is not a regular file: add it to skip", rel)
		}
		return nil
	})
	// The copy of a database already holds what is in its sidecar files.
	kept := files[:0]
	for _, f := range files {
		base := f.rel
		for _, s := range []string{"-wal", "-shm", "-journal"} {
			base = strings.TrimSuffix(base, s)
		}
		if base == f.rel || !databases[base] {
			kept = append(kept, f)
		}
	}
	return dirs, dbs, kept, err
}

// Pack writes everything under root to a tar.gz. Databases are copied
// first and the files are listed only afterwards, so an upload saved while
// its row is being copied into a database is on disk when the files are
// listed, and so is in the backup its row is in. Listing the files first
// (as a single scan does) breaks that promise: the row arrives with the
// database copy, the upload does not.
func Pack(ctx context.Context, root string, skip []string, tmp string, out io.Writer) (Manifest, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	dirs, dbs, _, err := scan(root, skip)
	if err != nil {
		return nil, err
	}
	// The fastest level takes about a third of the default's time on a
	// database. Plain text comes out somewhat larger, some databases smaller.
	zw, err := gzip.NewWriterLevel(out, gzip.BestSpeed)
	if err != nil {
		return nil, err
	}
	tw := tar.NewWriter(zw)
	m := Manifest{}

	add := func(f found, source string, db bool) error {
		in, err := os.Open(source)
		if err != nil {
			return err
		}
		defer in.Close()
		st, err := in.Stat()
		if err != nil {
			return err
		}
		h, err := tar.FileInfoHeader(f.info, "") // the original's mode and owner
		if err != nil {
			return err
		}
		h.Name, h.Size = filepath.ToSlash(f.rel), st.Size()
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		sum := sha256.New()
		if _, err := io.CopyN(io.MultiWriter(tw, sum), in, st.Size()); err != nil {
			return err
		}
		m[h.Name] = Entry{hex.EncodeToString(sum.Sum(nil)), db}
		return nil
	}

	for _, d := range dirs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		h, err := tar.FileInfoHeader(d.info, "")
		if err != nil {
			return nil, err
		}
		h.Name = filepath.ToSlash(d.rel) + "/"
		if err := tw.WriteHeader(h); err != nil {
			return nil, err
		}
	}
	for _, f := range dbs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		copied := filepath.Join(tmp, "copy.sqlite")
		err := copyDatabase(ctx, filepath.Join(root, f.rel), copied)
		if err == nil {
			err = checkDatabase(ctx, copied, fullCheck)
		}
		if err == nil {
			err = add(f, copied, true)
		}
		if rerr := os.Remove(copied); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			err = errors.Join(err, rerr)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.rel, err)
		}
	}
	// Only now list the files: everything the databases mention is on disk.
	_, _, files, err := scan(root, skip)
	if err != nil {
		return nil, err
	}
	if len(dbs)+len(files) == 0 {
		return nil, fmt.Errorf("%s has nothing to back up", root)
	}
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		err := add(f, filepath.Join(root, f.rel), false)
		if errors.Is(err, fs.ErrNotExist) {
			continue // deleted by the app since the scan
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.rel, err)
		}
	}

	body, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	if err := tw.WriteHeader(&tar.Header{Name: manifestName, Mode: 0o600, Size: int64(len(body)), ModTime: time.Now()}); err != nil {
		return nil, err
	}
	if _, err := tw.Write(body); err != nil {
		return nil, err
	}
	return m, errors.Join(tw.Close(), zw.Close())
}

// Unpack restores an archive into dir and proves it: every file must match the
// manifest's hash and every database must pass SQLite's quick check. The full
// check would add nothing: Pack ran it on these very bytes, as the hash shows.
func Unpack(ctx context.Context, in io.Reader, dir string) (Manifest, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	zr, err := gzip.NewReader(in)
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(zr)
	sums := map[string]string{}
	var m Manifest
	var dirs []*tar.Header
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Pack writes only folders and regular files. Anything else (a
		// link, a device) is not a backup Revive made, and taking it for
		// a file would silently store the wrong thing.
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeRegA && h.Typeflag != tar.TypeDir {
			return nil, fmt.Errorf("unsupported entry in archive: %q", h.Name)
		}
		if h.Name == manifestName {
			if m != nil {
				return nil, fmt.Errorf("the archive has more than one manifest")
			}
			if err := json.NewDecoder(tr).Decode(&m); err != nil {
				return nil, fmt.Errorf("manifest: %w", err)
			}
			continue
		}
		if !filepath.IsLocal(h.Name) {
			return nil, fmt.Errorf("unsafe path in archive: %q", h.Name)
		}
		target := filepath.Join(dir, filepath.FromSlash(h.Name))
		if h.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(target, 0o700); err != nil {
				return nil, err
			}
			dirs = append(dirs, h)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return nil, err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, err
		}
		sum := sha256.New()
		_, err = io.Copy(io.MultiWriter(out, sum), tr)
		if err = errors.Join(err, out.Close(), own(target, h)); err != nil {
			return nil, err
		}
		sums[h.Name] = hex.EncodeToString(sum.Sum(nil))
	}
	// The tar reader stops at the archive's end marks, before the gzip
	// stream's own checksum: read to the end of the stream, so a cut or
	// corrupted tail is an error here, not a silent pass.
	if _, err := io.Copy(io.Discard, zr); err != nil {
		return nil, err
	}
	if len(m) == 0 {
		return nil, errors.New("the archive has no manifest: it is incomplete")
	}
	if len(m) != len(sums) {
		return nil, fmt.Errorf("the archive holds %d files and its manifest lists %d", len(sums), len(m))
	}
	for name, e := range m {
		// The manifest is checked as strictly as the archive's own paths:
		// a name that escapes dir must never reach the database check
		// below, and a name the archive does not hold is not a match,
		// however empty a hash may look.
		if !filepath.IsLocal(filepath.FromSlash(name)) {
			return nil, fmt.Errorf("unsafe path in manifest: %q", name)
		}
		if got, ok := sums[name]; !ok || got != e.SHA256 {
			return nil, fmt.Errorf("%s does not match its hash", name)
		}
		if e.SQLite {
			if err := checkDatabase(ctx, filepath.Join(dir, filepath.FromSlash(name)), quickCheck); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
		}
	}
	// Last, and deepest first: a read-only directory would block its own files.
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := own(filepath.Join(dir, filepath.FromSlash(dirs[i].Name)), dirs[i]); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// own restores the mode and, as root, the owner: the apps' containers don't run as root.
func own(file string, h *tar.Header) error {
	if os.Geteuid() == 0 {
		if err := os.Chown(file, h.Uid, h.Gid); err != nil {
			return err
		}
	}
	return os.Chmod(file, h.FileInfo().Mode().Perm())
}
