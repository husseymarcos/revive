package main

// Reproducible benchmarks. Fixtures are generated from seeded filler
// (see seededBytes in stress_test.go), so the same bytes go in on every
// machine; only the timings differ. Run:
//
//	go test -run '^$' -bench . -benchmem -count=1
//	go test -run '^$' -bench BenchmarkPackSmallApp -benchtime 3x   # a quick smoke
//
// They never run as part of `go test ./...` without -bench.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func mustB(b *testing.B, err error) {
	b.Helper()
	if err != nil {
		b.Fatal(err)
	}
}

func benchWrite(b *testing.B, file string, body []byte) {
	b.Helper()
	mustB(b, os.MkdirAll(filepath.Dir(file), 0o755))
	mustB(b, os.WriteFile(file, body, 0o640))
}

// benchDB writes a database with rows rows of text and closes it, so the
// fixture is a plain checkpointed file, identical on every run.
func benchDB(b *testing.B, dir string, rows int) {
	b.Helper()
	db, err := open(filepath.Join(dir, "database.sqlite"), false)
	mustB(b, err)
	defer db.Close()
	_, err = db.Exec("CREATE TABLE orders(name TEXT, note TEXT)")
	mustB(b, err)
	// One transaction: five thousand autocommits made fixture setup the
	// slowest part of running the benchmarks on a slow disk.
	tx, err := db.Begin()
	mustB(b, err)
	stmt, err := tx.Prepare("INSERT INTO orders VALUES(?, ?)")
	mustB(b, err)
	defer stmt.Close()
	for i := range rows {
		_, err := stmt.Exec(fmt.Sprintf("order-%d", i), "a note with some text to compress")
		mustB(b, err)
	}
	mustB(b, tx.Commit())
}

func benchSmallApp(b *testing.B) string {
	b.Helper()
	dir := b.TempDir()
	benchDB(b, dir, 200)
	benchWrite(b, filepath.Join(dir, "uploads/photo.webp"), seededBytes(64<<10, 1))
	benchWrite(b, filepath.Join(dir, "index.html"), []byte("<html>hello</html>\n"))
	return dir
}

// packToFile packs into a reused temp file, as a backup run does.
func packToFile(b *testing.B, dir string) *os.File {
	b.Helper()
	out, err := os.OpenFile(filepath.Join(b.TempDir(), "archive"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	mustB(b, err)
	b.Cleanup(func() { out.Close() })
	return out
}

func BenchmarkPackSmallApp(b *testing.B) {
	dir := benchSmallApp(b)
	out := packToFile(b, dir)
	tmp := b.TempDir()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		mustB(b, out.Truncate(0))
		_, err := out.Seek(0, 0)
		mustB(b, err)
		_, err = Pack(ctx, dir, nil, tmp, out)
		mustB(b, err)
	}
}

func BenchmarkPackManyFiles(b *testing.B) {
	dir := b.TempDir()
	body := seededBytes(4<<10, 9)
	for i := range 1000 {
		benchWrite(b, filepath.Join(dir, fmt.Sprintf("d%02d/f%03d.bin", i%10, i)), body)
	}
	out := packToFile(b, dir)
	tmp := b.TempDir()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		mustB(b, out.Truncate(0))
		_, err := out.Seek(0, 0)
		mustB(b, err)
		_, err = Pack(ctx, dir, nil, tmp, out)
		mustB(b, err)
	}
}

func BenchmarkPackLargeFile(b *testing.B) {
	dir := b.TempDir()
	benchWrite(b, filepath.Join(dir, "big.bin"), seededBytes(16<<20, 42))
	out := packToFile(b, dir)
	tmp := b.TempDir()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		mustB(b, out.Truncate(0))
		_, err := out.Seek(0, 0)
		mustB(b, err)
		_, err = Pack(ctx, dir, nil, tmp, out)
		mustB(b, err)
	}
}

func BenchmarkUnpackSmallApp(b *testing.B) {
	dir := benchSmallApp(b)
	var arc bytes.Buffer
	_, err := Pack(ctx, dir, nil, b.TempDir(), &arc)
	mustB(b, err)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		to, err := os.MkdirTemp("", "revive-bench-")
		mustB(b, err)
		_, err = Unpack(ctx, bytes.NewReader(arc.Bytes()), to)
		mustB(b, err)
		mustB(b, os.RemoveAll(to))
	}
}

func BenchmarkSQLiteFullCheck(b *testing.B) {
	dir := b.TempDir()
	benchDB(b, dir, 5000)
	file := filepath.Join(dir, "database.sqlite")
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		mustB(b, checkDatabase(ctx, file, fullCheck))
	}
}

var benchSink int

func BenchmarkParseBackups(b *testing.B) {
	keys := make([]string, 2000)
	for i := range keys {
		keys[i] = fmt.Sprintf("bulbasaur/bulto/2026%02d%02dT060000Z.tar.gz", i%12+1, i%28+1)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		benchSink = len(parseBackups("bulbasaur/bulto", keys))
	}
}
