package installer

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/lunar-linux/lunar-cloud-init/internal/config"
	"github.com/lunar-linux/lunar-cloud-init/internal/modules"
)

// errList collects validation errors; every error is reported, not just
// the first.
type errList []string

func (e *errList) add(path, format string, args ...any) {
	*e = append(*e, path+": "+fmt.Sprintf(format, args...))
}

// unsupportedHints explain why a well-known Ubuntu key is rejected.
var unsupportedHints = map[string]string{
	"autoinstall.network":                      "put network configuration in the seed's network-config file",
	"autoinstall.keyboard.variant":             "keyboard.layout takes a console keymap name (e.g. sv-latin1), which includes the variant",
	"autoinstall.keyboard.toggle":              "console keymaps have no layout toggle",
	"autoinstall.early-commands":               "not supported by the Lunar installer",
	"autoinstall.packages":                     "not supported by the Lunar installer; install modules with lin in late-commands or after first boot",
	"autoinstall.apt":                          "Lunar has no apt",
	"autoinstall.snaps":                        "Lunar has no snaps",
	"autoinstall.interactive-sections":         "the Lunar installer is either interactive or unattended",
	"autoinstall.storage.config":               "custom partitioning is not supported; only storage.layout (direct) is",
	"autoinstall.storage.layout.password":      "LUKS is not supported",
	"autoinstall.storage.layout.sizing-policy": "only the direct layout is supported",
}

// checkKeys reports every key of m not in allowed.
func checkKeys(e *errList, path string, m map[string]any, allowed ...string) {
	ok := map[string]bool{}
	for _, a := range allowed {
		ok[a] = true
	}
	var bad []string
	for k := range m {
		if !ok[k] {
			bad = append(bad, k)
		}
	}
	sort.Strings(bad)
	for _, k := range bad {
		p := path + "." + k
		if hint := unsupportedHints[p]; hint != "" {
			e.add(p, "unsupported key (%s)", hint)
		} else {
			e.add(p, "unsupported key")
		}
	}
}

// mapping returns v as a mapping; ok=false (with an error) for other types.
// A missing (nil) value is an empty mapping.
func mapping(e *errList, path string, v any, present bool) (map[string]any, bool) {
	if !present {
		return nil, true
	}
	switch m := v.(type) {
	case map[string]any:
		return m, true
	case config.Config:
		return m, true
	}
	e.add(path, "must be a mapping, got %s", typeName(v))
	return nil, false
}

func str(e *errList, path string, v any) (string, bool) {
	s, ok := v.(string)
	if !ok {
		e.add(path, "must be a string, got %s", typeName(v))
		return "", false
	}
	return s, true
}

func boolean(e *errList, path string, v any) (bool, bool) {
	b, ok := v.(bool)
	if !ok {
		e.add(path, "must be true or false, got %s", typeName(v))
	}
	return b, ok
}

func typeName(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return fmt.Sprintf("string %q", x)
	case bool:
		return fmt.Sprintf("boolean %v", x)
	case int, int64, uint64, float64:
		return fmt.Sprintf("number %v", x)
	case []any:
		return "a list"
	case map[string]any, config.Config, map[any]any:
		return "a mapping"
	}
	return fmt.Sprintf("%T", v)
}

// autoinstall is the validated autoinstall: section.
type autoinstall struct {
	Match        *diskMatch // nil without storage.layout.match
	SwapMB       int64
	Keymap       string // "" = not set
	Locale       string
	Timezone     string
	Identity     *identity
	SSHKeys      []string
	AllowPW      *bool
	SSHD         bool
	LateCommands []string // shell lines for late-commands.sh
	Shutdown     string
	UserData     config.Config
	CPU          string
}

type identity struct {
	Hostname, Username, Password, Realname string
}

type diskMatch struct {
	Path, Serial, Model, Size string
}

// parseAutoinstall validates the autoinstall: section (schema version 1).
// Checks that need the running system (keymaps, locales, time zones, disks)
// are done by the caller.
func parseAutoinstall(e *errList, v any) *autoinstall {
	const p = "autoinstall"
	ai := &autoinstall{SSHD: true, Shutdown: "reboot", CPU: "generic"}
	m, ok := mapping(e, p, v, true)
	if !ok {
		return nil
	}
	checkKeys(e, p, m, "version", "storage", "keyboard", "locale", "timezone",
		"identity", "ssh", "late-commands", "shutdown", "user-data", "lunar")

	switch ver, set := m["version"]; {
	case !set:
		e.add(p+".version", "required (must be 1)")
	case ver != 1:
		e.add(p+".version", "must be 1, got %s", typeName(ver))
	}

	if v, set := m["storage"]; set {
		parseStorage(e, ai, v)
	}
	if v, set := m["keyboard"]; set {
		if kb, ok := mapping(e, p+".keyboard", v, true); ok {
			checkKeys(e, p+".keyboard", kb, "layout")
			if l, set := kb["layout"]; set {
				if s, ok := str(e, p+".keyboard.layout", l); ok {
					if s == "" {
						e.add(p+".keyboard.layout", "must not be empty")
					}
					ai.Keymap = s
				}
			}
		}
	}
	if v, set := m["locale"]; set {
		if s, ok := str(e, p+".locale", v); ok {
			ai.Locale = s
		}
	}
	if v, set := m["timezone"]; set {
		if s, ok := str(e, p+".timezone", v); ok {
			ai.Timezone = s
		}
	}
	if v, set := m["identity"]; set {
		ai.Identity = parseIdentity(e, v)
	}
	if v, set := m["ssh"]; set {
		parseSSH(e, ai, v)
	}
	if v, set := m["late-commands"]; set {
		ai.LateCommands = parseCommands(e, p+".late-commands", v)
	}
	if v, set := m["shutdown"]; set {
		if s, ok := str(e, p+".shutdown", v); ok {
			if s != "reboot" && s != "poweroff" {
				e.add(p+".shutdown", "must be reboot or poweroff, got %q", s)
			}
			ai.Shutdown = s
		}
	}
	if v, set := m["user-data"]; set {
		if ud, ok := mapping(e, p+".user-data", v, true); ok {
			ai.UserData = config.Config(ud)
		}
	}
	if v, set := m["lunar"]; set {
		if l, ok := mapping(e, p+".lunar", v, true); ok {
			checkKeys(e, p+".lunar", l, "cpu")
			if c, set := l["cpu"]; set {
				if s, ok := str(e, p+".lunar.cpu", c); ok {
					if s != "generic" && s != "native" {
						e.add(p+".lunar.cpu", "must be generic or native, got %q", s)
					}
					ai.CPU = s
				}
			}
		}
	}
	return ai
}

func parseStorage(e *errList, ai *autoinstall, v any) {
	const p = "autoinstall.storage"
	st, ok := mapping(e, p, v, true)
	if !ok {
		return
	}
	checkKeys(e, p, st, "layout", "swap")
	if v, set := st["layout"]; set {
		if lay, ok := mapping(e, p+".layout", v, true); ok {
			checkKeys(e, p+".layout", lay, "name", "match")
			if n, set := lay["name"]; set {
				if s, ok := str(e, p+".layout.name", n); ok && s != "direct" {
					e.add(p+".layout.name", "only direct is supported, got %q", s)
				}
			}
			if v, set := lay["match"]; set {
				ai.Match = parseMatch(e, v)
			}
		}
	}
	if v, set := st["swap"]; set {
		if sw, ok := mapping(e, p+".swap", v, true); ok {
			checkKeys(e, p+".swap", sw, "size")
			if s, set := sw["size"]; set {
				mb, err := parseSize(s)
				if err != nil {
					e.add(p+".swap.size", "%v", err)
				}
				ai.SwapMB = mb
			}
		}
	}
}

func parseMatch(e *errList, v any) *diskMatch {
	const p = "autoinstall.storage.layout.match"
	m, ok := mapping(e, p, v, true)
	if !ok {
		return nil
	}
	checkKeys(e, p, m, "path", "serial", "model", "size")
	dm := &diskMatch{}
	glob := func(key string, dst *string) {
		v, set := m[key]
		if !set {
			return
		}
		s, ok := str(e, p+"."+key, v)
		if !ok {
			return
		}
		if _, err := filepath.Match(s, ""); err != nil || s == "" {
			e.add(p+"."+key, "invalid pattern %q", s)
			return
		}
		*dst = s
	}
	glob("path", &dm.Path)
	glob("serial", &dm.Serial)
	glob("model", &dm.Model)
	if v, set := m["size"]; set {
		if s, ok := str(e, p+".size", v); ok {
			if s != "largest" && s != "smallest" {
				e.add(p+".size", "must be largest or smallest, got %q", s)
			}
			dm.Size = s
		}
	}
	if len(m) == 0 {
		e.add(p, "must name at least one of path, serial, model or size")
	}
	return dm
}

var sizeRe = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)\s*([KMGT]?)(?:I?B)?$`)

// parseSize turns a swap size (bytes, or a number with K/M/G/T) into MiB,
// rounding up.
func parseSize(v any) (int64, error) {
	var s string
	switch x := v.(type) {
	case int:
		s = strconv.Itoa(x)
	case string:
		s = strings.TrimSpace(x)
	default:
		return 0, fmt.Errorf("must be a size such as 512M or 2G, got %s", typeName(v))
	}
	m := sizeRe.FindStringSubmatch(strings.ToUpper(s))
	if m == nil {
		return 0, fmt.Errorf("must be a size such as 512M or 2G, got %q", s)
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	mult := map[string]float64{"": 1, "K": 1 << 10, "M": 1 << 20, "G": 1 << 30, "T": 1 << 40}[m[2]]
	mb := math.Ceil(n * mult / (1 << 20))
	if mb > 1<<30 {
		return 0, fmt.Errorf("size %q is too large", s)
	}
	return int64(mb), nil
}

func parseIdentity(e *errList, v any) *identity {
	const p = "autoinstall.identity"
	m, ok := mapping(e, p, v, true)
	if !ok {
		return nil
	}
	checkKeys(e, p, m, "hostname", "username", "password", "realname")
	id := &identity{}
	get := func(key string) string {
		v, set := m[key]
		if !set {
			return ""
		}
		s, _ := str(e, p+"."+key, v)
		return strings.TrimSpace(s)
	}
	id.Hostname = get("hostname")
	id.Username = get("username")
	id.Password = get("password")
	id.Realname = get("realname")
	switch {
	case id.Username == "":
		e.add(p+".username", "required")
	case !modules.ValidName(id.Username):
		e.add(p+".username", "invalid user name %q", id.Username)
	}
	if _, set := m["hostname"]; set && !modules.ValidHostname(id.Hostname) {
		e.add(p+".hostname", "invalid host name %q", id.Hostname)
	}
	if _, set := m["password"]; set && !modules.IsHashed(id.Password) {
		e.add(p+".password", "must be a crypt hash, e.g. from `openssl passwd -6`")
	}
	if strings.ContainsAny(id.Realname, ":\n") {
		e.add(p+".realname", "must not contain ':' or a newline")
	}
	return id
}

func parseSSH(e *errList, ai *autoinstall, v any) {
	const p = "autoinstall.ssh"
	m, ok := mapping(e, p, v, true)
	if !ok {
		return
	}
	checkKeys(e, p, m, "authorized-keys", "allow-pw", "install-server")
	if v, set := m["authorized-keys"]; set {
		l, ok := v.([]any)
		if !ok {
			e.add(p+".authorized-keys", "must be a list of keys, got %s", typeName(v))
		}
		for i, k := range l {
			kp := fmt.Sprintf("%s.authorized-keys[%d]", p, i)
			s, ok := str(e, kp, k)
			if !ok {
				continue
			}
			s = strings.TrimSpace(s)
			if _, err := fingerprint(s); err != nil {
				e.add(kp, "%v", err)
				continue
			}
			ai.SSHKeys = append(ai.SSHKeys, s)
		}
	}
	if v, set := m["allow-pw"]; set {
		if b, ok := boolean(e, p+".allow-pw", v); ok {
			ai.AllowPW = &b
		}
	}
	if v, set := m["install-server"]; set {
		if b, ok := boolean(e, p+".install-server", v); ok {
			ai.SSHD = b
		}
	}
}

// parseCommands turns late-commands into shell lines: a string is shell
// code run by its own "sh -c" (as Ubuntu does), a list is an argv.
func parseCommands(e *errList, p string, v any) []string {
	l, ok := v.([]any)
	if !ok {
		e.add(p, "must be a list of commands, got %s", typeName(v))
		return nil
	}
	var out []string
	for i, c := range l {
		cp := fmt.Sprintf("%s[%d]", p, i)
		switch x := c.(type) {
		case string:
			if strings.TrimSpace(x) == "" {
				e.add(cp, "empty command")
				continue
			}
			out = append(out, "sh -c "+shellQuote(x))
		case []any:
			if len(x) == 0 {
				e.add(cp, "empty command")
				continue
			}
			words := make([]string, 0, len(x))
			for j, w := range x {
				s, ok := config.AsString(w)
				if !ok {
					e.add(fmt.Sprintf("%s[%d]", cp, j), "must be a string, got %s", typeName(w))
					continue
				}
				words = append(words, shellQuote(s))
			}
			out = append(out, strings.Join(words, " "))
		default:
			e.add(cp, "must be a string or a list of strings, got %s", typeName(c))
		}
	}
	return out
}

var tzRe = regexp.MustCompile(`^[A-Za-z0-9_+-]+(/[A-Za-z0-9_+-]+)*$`)

// validTimezone reports whether name is a zone file under zoneinfo.
func validTimezone(zoneinfo, name string) bool {
	if !tzRe.MatchString(name) {
		return false
	}
	st, err := os.Stat(filepath.Join(zoneinfo, name))
	return err == nil && st.Mode().IsRegular()
}
