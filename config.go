package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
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
	// A Duration overflows at about 106751 days and wraps negative, which
	// would make every backup forever due. No schedule needs a century.
	if i > 36500 {
		return fmt.Errorf("line %d: %q is too many days: at most 36500d", n.Line, n.Value)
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
	c := &Config{Every: 1, Keep: 14}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true) // a typo must not silently fall back to a default
	if err := dec.Decode(c); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%s: empty config file", file)
		}
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	// A second document would otherwise be ignored without a word.
	var extra any
	if err := dec.Decode(&extra); err == nil {
		return nil, fmt.Errorf("%s: more than one document: keep the whole config in one", file)
	} else if !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if c.Keep < 0 {
		return nil, fmt.Errorf("%s: keep must be at least 1", file)
	}
	if c.To == "" {
		return nil, fmt.Errorf("%s: `to` is required", file)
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
