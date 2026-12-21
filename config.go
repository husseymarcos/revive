package main

import (
	"bytes"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Days is an interval written as "14d".
type Days int

func (d *Days) UnmarshalYAML(n *yaml.Node) error {
	v, ok := strings.CutSuffix(n.Value, "d")
	i, err := strconv.Atoi(v)
	if !ok || err != nil || i < 1 {
		return fmt.Errorf("line %d: %q is not an interval: write whole days, like 14d", n.Line, n.Value)
	}
	*d = Days(i)
	return nil
}

func (d Days) Duration() time.Duration { return time.Duration(d) * 24 * time.Hour }

type App struct {
	Path  string   `yaml:"path"`
	Every Days     `yaml:"every"`
	Keep  int      `yaml:"keep"`
	Skip  []string `yaml:"skip"`
}

type Config struct {
	Machine string          `yaml:"machine"`
	To      string          `yaml:"to"`
	Every   Days            `yaml:"every"`
	Keep    int             `yaml:"keep"`
	Apps    map[string]*App `yaml:"apps"`
}

// slug is what a machine or app name may look like, since both become part of a key.
var slug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

func LoadConfig(file string) (*Config, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	c := &Config{Every: 14, Keep: 6}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true) // a typo must not silently fall back to a default
	if err := dec.Decode(c); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if c.To == "" || len(c.Apps) == 0 {
		return nil, fmt.Errorf("%s: `to` and at least one app are required", file)
	}
	if !slug.MatchString(c.Machine) {
		return nil, fmt.Errorf("%s: `machine` is %q: name this machine with lowercase letters, digits and dashes", file, c.Machine)
	}
	for name, a := range c.Apps {
		if !slug.MatchString(name) {
			return nil, fmt.Errorf("%s: app name %q: use lowercase letters, digits and dashes", file, name)
		}
		if a == nil || !filepath.IsAbs(a.Path) {
			return nil, fmt.Errorf("%s: %s needs an absolute path", file, name)
		}
		if a.Every == 0 {
			a.Every = c.Every
		}
		if a.Keep == 0 {
			a.Keep = c.Keep
		}
		if a.Keep < 1 {
			return nil, fmt.Errorf("%s: %s: keep must be at least 1", file, name)
		}
		for _, p := range a.Skip {
			if _, err := path.Match(p, ""); err != nil {
				return nil, fmt.Errorf("%s: %s: bad skip pattern %q", file, name, p)
			}
		}
	}
	return c, nil
}
