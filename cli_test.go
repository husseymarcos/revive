package main

// End-to-end CLI tests: the real binary, with real process exit codes.
// runWithLoaded covers argument validation in-process, but flag parsing
// exits the process by design, and only an exec can prove what a user
// at a terminal actually gets.

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

var buildBinaryOnce = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "revive-cli-")
	if err != nil {
		return "", err
	}
	bin := filepath.Join(dir, "revive")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("go build: %w\n%s", err, out.String())
	}
	return bin, nil
})

func reviveBinary(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skipf("no go toolchain to build the binary: %v", err)
	}
	bin, err := buildBinaryOnce()
	must(t, err)
	return bin
}

func runRevive(t *testing.T, bin string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	err := cmd.Run()
	if err == nil {
		return out.String(), errBuf.String(), 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return out.String(), errBuf.String(), exitErr.ExitCode()
	}
	t.Fatalf("running %v: %v", args, err)
	return "", "", -1
}

func TestCLI(t *testing.T) {
	for _, k := range secretKeys {
		t.Setenv(k, "")
	}
	bin := reviveBinary(t)

	root := t.TempDir()
	app := filepath.Join(root, "app")
	put(t, filepath.Join(app, "a.txt"), "hello cli")
	store := filepath.Join(root, "store")
	must(t, os.MkdirAll(store, 0o755)) // a folder destination must exist, like a mounted disk
	config := filepath.Join(root, "revive.yml")
	put(t, config, fmt.Sprintf("machine: probe\nto: %s\napps:\n  shop:\n    path: %s\n", store, app))

	cases := []struct {
		name     string
		args     []string
		code     int
		contains string
	}{
		{"no arguments", nil, 2, "Revive backs up your apps"},
		{"help", []string{"-h"}, 0, "revive [-config file] <command>"},
		{"version", []string{"version"}, 0, "Revive backups"},
		{"unknown command", []string{"bogus"}, 1, `unknown command "bogus"`},
		{"bad run flag", []string{"-config", config, "run", "-bogus"}, 2, "flag provided but not defined: -bogus"},
		{"missing config", []string{"-config", filepath.Join(root, "absent.yml"), "run"}, 1, "not set up yet"},
		{"run unknown app", []string{"-config", config, "run", "nope"}, 1, `no app called "nope"`},
		{"list unknown app", []string{"-config", config, "list", "nope"}, 1, `no app called "nope"`},
		{"restore needs arguments", []string{"-config", config, "restore", "shop"}, 1, "usage: revive restore"},
		{"restore unknown backup", []string{"-config", config, "restore", "shop", filepath.Join(root, "out"), "probe/shop/19990101T000000Z.tar.gz"}, 1, "has no such backup"},
		{"check with no backups", []string{"-config", config, "check", "shop"}, 1, "no backups yet"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stdout, stderr, code := runRevive(t, bin, c.args...)
			if code != c.code {
				t.Errorf("exit %d, want %d (stdout %q, stderr %q)", code, c.code, stdout, stderr)
			}
			if !strings.Contains(stdout+stderr, c.contains) {
				t.Errorf("output %q + %q does not contain %q", stdout, stderr, c.contains)
			}
		})
	}

	t.Run("a whole backup cycle", func(t *testing.T) {
		stdout, stderr, code := runRevive(t, bin, "-config", config, "run", "-force", "shop")
		if code != 0 || !strings.Contains(stdout, "restore tested") {
			t.Fatalf("run: exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
		_, stderr, code = runRevive(t, bin, "-config", config, "list")
		if code != 0 {
			t.Fatalf("list: exit %d, %q", code, stderr)
		}
		stdout, _, code = runRevive(t, bin, "-config", config, "check", "shop")
		if code != 0 || !strings.Contains(stdout, "restores") {
			t.Fatalf("check: exit %d, %q", code, stdout)
		}
		out := filepath.Join(root, "restored")
		stdout, stderr, code = runRevive(t, bin, "-config", config, "restore", "shop", out)
		if code != 0 || !strings.Contains(stdout, "restored") {
			t.Fatalf("restore: exit %d, %q %q", code, stdout, stderr)
		}
		if body, err := os.ReadFile(filepath.Join(out, "a.txt")); err != nil || string(body) != "hello cli" {
			t.Errorf("restored body = %q, %v", body, err)
		}
		_, stderr, code = runRevive(t, bin, "-config", config, "restore", "shop", out)
		if code != 1 || !strings.Contains(stderr, "is not empty") {
			t.Errorf("second restore: exit %d, %q", code, stderr)
		}
	})
}
