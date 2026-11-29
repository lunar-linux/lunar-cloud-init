// Package config loads cloud.cfg(.d), parses user-data and merges them.
package config

import (
	"bytes"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/lunar-linux/lunar-cloud-init/internal/sysroot"
)

const (
	CloudCfg  = "/etc/cloud/cloud.cfg"
	CloudCfgD = "/etc/cloud/cloud.cfg.d"
)

// Config is a parsed cloud-config document.
type Config map[string]any

// Parse parses a YAML mapping. An empty document yields an empty Config.
func Parse(b []byte) (Config, error) {
	var v any
	if err := yaml.Unmarshal(b, &v); err != nil {
		return nil, err
	}
	switch m := v.(type) {
	case nil:
		return Config{}, nil
	case map[string]any:
		return Config(m), nil
	default:
		return nil, fmt.Errorf("expected a mapping at the top level, got %T", v)
	}
}

// LoadSystem loads /etc/cloud/cloud.cfg and then cloud.cfg.d/*.cfg in
// lexical order, each replacing top-level keys of the previous ones.
func LoadSystem(root *sysroot.Root) (Config, error) {
	out := Config{}
	files := []string{}
	if root.Exists(CloudCfg) {
		files = append(files, CloudCfg)
	}
	extra, err := root.Glob(CloudCfgD + "/*.cfg")
	if err != nil {
		return nil, err
	}
	files = append(files, extra...)
	for _, f := range files {
		b, err := root.ReadFile(f)
		if err != nil {
			return nil, err
		}
		c, err := Parse(b)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		out = Merge(out, c)
	}
	return out, nil
}

// Merge returns base with over applied: top-level keys are replaced, except
// system_info (merged per key) and system_info.default_user (merged per field).
func Merge(base, over Config) Config {
	out := Config{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range over {
		if k == "system_info" {
			out[k] = mergeSystemInfo(asMap(out[k]), asMap(v))
			continue
		}
		out[k] = v
	}
	return out
}

func mergeSystemInfo(base, over map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range over {
		if k == "default_user" {
			du := map[string]any{}
			for dk, dv := range asMap(out[k]) {
				du[dk] = dv
			}
			for dk, dv := range asMap(v) {
				du[dk] = dv
			}
			out[k] = du
			continue
		}
		out[k] = v
	}
	return out
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	if m, ok := v.(Config); ok {
		return m
	}
	return map[string]any{}
}

// Get walks a path of keys.
func (c Config) Get(path ...string) (any, bool) {
	var cur any = map[string]any(c)
	for _, p := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[p]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

// Has reports whether a path is set (even to null).
func (c Config) Has(path ...string) bool {
	_, ok := c.Get(path...)
	return ok
}

// Bool returns the boolean at path, or def when unset or not boolean-like.
func (c Config) Bool(def bool, path ...string) bool {
	v, ok := c.Get(path...)
	if !ok {
		return def
	}
	return AsBool(v, def)
}

// String returns the scalar at path as a string.
func (c Config) String(path ...string) (string, bool) {
	v, ok := c.Get(path...)
	if !ok || v == nil {
		return "", false
	}
	return AsString(v)
}

// Map returns the mapping at path (empty if unset or not a mapping).
func (c Config) Map(path ...string) map[string]any {
	v, _ := c.Get(path...)
	return asMap(v)
}

// List returns the sequence at path (nil if unset or not a sequence).
func (c Config) List(path ...string) []any {
	v, _ := c.Get(path...)
	l, _ := v.([]any)
	return l
}

// AsBool interprets YAML 1.1 style booleans (true/yes/on/1 and their opposites).
func AsBool(v any, def bool) bool {
	switch x := v.(type) {
	case bool:
		return x
	case int:
		return x != 0
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "yes", "on", "y", "1":
			return true
		case "false", "no", "off", "n", "0":
			return false
		}
	}
	return def
}

// AsString renders a scalar as a string; mappings and sequences are not scalars.
func AsString(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case bool:
		return strconv.FormatBool(x), true
	case int:
		return strconv.Itoa(x), true
	case int64:
		return strconv.FormatInt(x, 10), true
	case uint64:
		return strconv.FormatUint(x, 10), true
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), true
	}
	return "", false
}

// AsStringList accepts a scalar (optionally comma-separated when split is
// true) or a sequence of scalars.
func AsStringList(v any, split bool) []string {
	switch x := v.(type) {
	case nil:
		return nil
	case []any:
		out := []string{}
		for _, e := range x {
			if s, ok := AsString(e); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	default:
		s, ok := AsString(x)
		if !ok {
			return nil
		}
		if !split {
			if strings.TrimSpace(s) == "" {
				return nil
			}
			return []string{s}
		}
		out := []string{}
		for _, p := range strings.Split(s, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		return out
	}
}

// Keys returns the sorted top-level keys.
func (c Config) Keys() []string {
	out := make([]string, 0, len(c))
	for k := range c {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Secrets returns every password-like value in c, for log redaction.
func Secrets(c Config) []string {
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				switch k {
				case "password", "passwd", "hashed_passwd", "plain_text_passwd":
					if s, ok := AsString(val); ok {
						out = append(out, s)
					}
				case "list":
					// legacy chpasswd list: "user:pass" lines or a sequence of them
					for _, line := range chpasswdLines(val) {
						if i := strings.Index(line, ":"); i >= 0 {
							out = append(out, line[i+1:])
						}
					}
				}
				walk(val)
			}
		case Config:
			walk(map[string]any(x))
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(map[string]any(c))
	return out
}

func chpasswdLines(v any) []string {
	switch x := v.(type) {
	case string:
		var out []string
		for _, l := range strings.Split(x, "\n") {
			if l = strings.TrimSpace(l); l != "" {
				out = append(out, l)
			}
		}
		return out
	case []any:
		return AsStringList(x, false)
	}
	return nil
}

// Kind classifies user-data.
type Kind int

const (
	KindEmpty Kind = iota
	KindCloudConfig
	KindScript
	KindUnsupported
)

// UserData is parsed user-data.
type UserData struct {
	Kind   Kind
	Raw    []byte
	Config Config // KindCloudConfig only
	Reason string // KindUnsupported only
}

// ParseUserData classifies and, for #cloud-config, parses user-data.
func ParseUserData(b []byte) (UserData, error) {
	ud := UserData{Raw: b}
	trimmed := bytes.TrimLeft(b, " \t\r\n")
	switch {
	case len(trimmed) == 0:
		ud.Kind = KindEmpty
		return ud, nil
	case bytes.HasPrefix(b, []byte{0x1f, 0x8b}):
		ud.Kind, ud.Reason = KindUnsupported, "gzip-compressed user-data"
		return ud, nil
	}
	first := string(trimmed)
	if i := strings.IndexByte(first, '\n'); i >= 0 {
		first = first[:i]
	}
	first = strings.TrimSpace(first)
	lower := strings.ToLower(first)
	switch {
	case strings.HasPrefix(first, "#cloud-config-archive"):
		ud.Kind, ud.Reason = KindUnsupported, "#cloud-config-archive user-data"
	case strings.HasPrefix(first, "#cloud-config"):
		c, err := Parse(trimmed)
		if err != nil {
			return ud, fmt.Errorf("user-data: %w", err)
		}
		ud.Kind, ud.Config = KindCloudConfig, c
	case strings.HasPrefix(first, "#!"):
		ud.Kind = KindScript
	case strings.HasPrefix(first, "#include"):
		ud.Kind, ud.Reason = KindUnsupported, "#include user-data"
	case strings.HasPrefix(first, "#cloud-boothook"), strings.HasPrefix(first, "#part-handler"):
		ud.Kind, ud.Reason = KindUnsupported, first+" user-data"
	case strings.HasPrefix(lower, "## template:"):
		ud.Kind, ud.Reason = KindUnsupported, "jinja template user-data"
	case strings.HasPrefix(lower, "content-type:"), strings.HasPrefix(lower, "mime-version:"):
		ud.Kind, ud.Reason = KindUnsupported, "multipart MIME user-data"
	default:
		ud.Kind, ud.Reason = KindUnsupported, "unrecognised user-data format"
	}
	return ud, nil
}
