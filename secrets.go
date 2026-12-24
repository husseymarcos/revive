package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Secrets are the keys Revive needs, loaded once with the config instead of
// being smuggled through the process environment. A nil Secrets reads the
// process environment; a loaded one holds the env file beside the config,
// with what the caller already had in its environment winning over the file.
type Secrets map[string]string

// secretKeys are every key Revive reads.
var secretKeys = []string{
	"R2_ACCOUNT_ID", "R2_ACCESS_KEY_ID", "R2_SECRET_ACCESS_KEY",
	"RESEND_API_KEY", "ALERT_FROM", "ALERT_TO",
}

func (s Secrets) Get(name string) string {
	if s == nil {
		return os.Getenv(name)
	}
	return s[name]
}

// Loaded is a config and its keys, loaded together.
type Loaded struct {
	*Config
	Secrets Secrets
}

// Load reads the config at file and the env file beside it. A missing env
// file is fine (a folder destination and no alerts need no keys); an
// unreadable one is not, since Revive would open the store without its keys.
func Load(file string) (*Loaded, error) {
	secrets, err := loadSecrets(filepath.Join(filepath.Dir(file), "env"))
	if err != nil {
		return nil, err
	}
	config, err := LoadConfig(file)
	if err != nil {
		return nil, err
	}
	return &Loaded{config, secrets}, nil
}

// Store opens the destination the config names, with its keys.
func (l *Loaded) Store() (Store, error) { return OpenStore(l.To, l.Secrets) }

// loadSecrets parses an env file and lets the caller's environment win.
func loadSecrets(file string) (Secrets, error) {
	raw, err := os.ReadFile(file)
	if errors.Is(err, os.ErrPermission) {
		return nil, errors.New("only root can read Revive's keys: use sudo")
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	secrets := parseSecrets(strings.Split(string(raw), "\n"))
	for _, name := range secretKeys {
		if v, set := os.LookupEnv(name); set {
			secrets[name] = v
		}
	}
	return secrets, nil
}

// parseSecrets reads NAME=value lines, as setup writes them.
func parseSecrets(lines []string) Secrets {
	secrets := Secrets{}
	for _, l := range lines {
		name, value, ok := strings.Cut(strings.TrimSpace(l), "=")
		if !ok || name == "" || strings.HasPrefix(name, "#") {
			continue
		}
		secrets[strings.TrimSpace(name)] = value
	}
	return secrets
}

// lines renders the secrets as an env file: the known keys first, in a
// fixed order, then any others, sorted.
func (s Secrets) lines() []string {
	var out, extra []string
	for _, name := range secretKeys {
		if v, ok := s[name]; ok {
			out = append(out, name+"="+v)
		}
	}
	for name := range s {
		if !slices.Contains(secretKeys, name) {
			extra = append(extra, name)
		}
	}
	slices.Sort(extra)
	for _, name := range extra {
		out = append(out, name+"="+s[name])
	}
	return out
}
