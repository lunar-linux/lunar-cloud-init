package modules

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"

	"github.com/lunar-linux/lunar-cloud-init/internal/config"
	"github.com/lunar-linux/lunar-cloud-init/internal/runner"
)

const sudoersFile = "/etc/sudoers.d/90-cloud-init-users"

// user is a normalised users: entry.
type user struct {
	Name         string
	Gecos        string
	PrimaryGroup string
	Groups       []string
	Shell        string
	Homedir      string
	UID          string
	System       bool
	NoCreateHome bool
	LockPasswd   bool
	HashedPasswd string
	PlainPasswd  string
	SSHKeys      []string
	Sudo         []string
	IsDefault    bool
}

// usersFromConfig expands the users: list ("default", names, mappings).
func usersFromConfig(cfg config.Config) ([]user, error) {
	raw, set := cfg.Get("users")
	if !set || raw == nil {
		raw = []any{"default"}
	}
	var entries []any
	switch x := raw.(type) {
	case []any:
		entries = x
	case string:
		for _, n := range config.AsStringList(x, true) {
			entries = append(entries, n)
		}
	case map[string]any:
		// legacy: mapping of name -> properties
		names := make([]string, 0, len(x))
		for n := range x {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			m, _ := x[n].(map[string]any)
			if m == nil {
				m = map[string]any{}
			}
			m["name"] = n
			entries = append(entries, m)
		}
	default:
		return nil, fmt.Errorf("users: unexpected type %T", raw)
	}
	var out []user
	seen := map[string]bool{}
	for _, e := range entries {
		var u user
		var err error
		switch x := e.(type) {
		case string:
			if x == "default" {
				u, err = parseUser(defaultUser(cfg))
				u.IsDefault = true
			} else {
				u, err = parseUser(map[string]any{"name": x})
			}
		case map[string]any:
			u, err = parseUser(x)
		default:
			err = fmt.Errorf("users: unexpected entry %v", e)
		}
		if err != nil {
			return nil, err
		}
		if u.Name == "" || seen[u.Name] {
			continue
		}
		seen[u.Name] = true
		out = append(out, u)
	}
	return out, nil
}

func parseUser(m map[string]any) (user, error) {
	str := func(k string) string {
		s, _ := config.AsString(m[k])
		return strings.TrimSpace(s)
	}
	u := user{
		Name:         str("name"),
		Gecos:        str("gecos"),
		PrimaryGroup: str("primary_group"),
		Groups:       config.AsStringList(m["groups"], true),
		Shell:        str("shell"),
		Homedir:      str("homedir"),
		UID:          str("uid"),
		System:       config.AsBool(m["system"], false),
		NoCreateHome: config.AsBool(m["no_create_home"], false),
		LockPasswd:   config.AsBool(m["lock_passwd"], true),
		SSHKeys:      config.AsStringList(m["ssh_authorized_keys"], false),
	}
	if u.Name == "" {
		return u, nil
	}
	if !ValidName(u.Name) {
		return u, fmt.Errorf("invalid user name %q", u.Name)
	}
	for _, g := range append(append([]string{}, u.Groups...), u.PrimaryGroup) {
		if g != "" && !ValidName(g) {
			return u, fmt.Errorf("user %s: invalid group name %q", u.Name, g)
		}
	}
	if p := str("hashed_passwd"); p != "" {
		u.HashedPasswd = p
	} else if p := str("passwd"); p != "" {
		u.HashedPasswd = p // upstream: passwd is always a hash
	}
	u.PlainPasswd = str("plain_text_passwd")
	switch s := m["sudo"].(type) {
	case nil, bool:
		// false/null: no sudo rules
	default:
		for _, rule := range config.AsStringList(s, false) {
			if strings.ContainsAny(rule, "\n\r") {
				return u, fmt.Errorf("user %s: sudo rule contains a newline", u.Name)
			}
			u.Sudo = append(u.Sudo, rule)
		}
	}
	return u, nil
}

func runUsersGroups(c *Context) error {
	if err := createGroups(c); err != nil {
		return err
	}
	users, err := usersFromConfig(c.Cfg)
	if err != nil {
		return err
	}
	var sudoers strings.Builder
	for _, u := range users {
		if err := ensureUser(c, u); err != nil {
			return err
		}
		if len(u.Sudo) > 0 {
			fmt.Fprintf(&sudoers, "\n# User rules for %s\n", u.Name)
			for _, r := range u.Sudo {
				fmt.Fprintf(&sudoers, "%s %s\n", u.Name, r)
			}
		}
	}
	if err := addGroupMembers(c); err != nil {
		return err
	}
	if sudoers.Len() > 0 {
		return writeSudoers(c, "# Created by cloud-init. Changes will be overwritten on a new instance.\n"+sudoers.String())
	}
	return nil
}

// createGroups handles the top-level groups: list.
func createGroups(c *Context) error {
	for name := range groupSpecs(c.Cfg) {
		if err := ensureGroup(c, name); err != nil {
			return err
		}
	}
	return nil
}

// groupSpecs returns group name -> members from groups: (string, list of
// names or {name: [members]} mappings).
func groupSpecs(cfg config.Config) map[string][]string {
	out := map[string][]string{}
	add := func(v any) {
		switch x := v.(type) {
		case string:
			for _, n := range config.AsStringList(x, true) {
				if _, ok := out[n]; !ok {
					out[n] = nil
				}
			}
		case map[string]any:
			for n, members := range x {
				out[n] = append(out[n], config.AsStringList(members, true)...)
			}
		}
	}
	switch x := cfg["groups"].(type) {
	case []any:
		for _, e := range x {
			add(e)
		}
	default:
		add(x)
	}
	return out
}

func ensureGroup(c *Context, name string) error {
	if !ValidName(name) {
		return fmt.Errorf("invalid group name %q", name)
	}
	if _, ok := lookupGroup(c.Root, name); ok {
		return nil
	}
	_, err := c.Exec(runner.Cmd{Name: "groupadd", Args: c.ShadowArgs(name)})
	return err
}

func addGroupMembers(c *Context) error {
	specs := groupSpecs(c.Cfg)
	names := make([]string, 0, len(specs))
	for n := range specs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, g := range names {
		for _, m := range specs[g] {
			if _, ok := lookupUser(c.Root, m); !ok {
				c.Log.Warnf("groups: cannot add unknown user %s to %s", m, g)
				continue
			}
			if _, err := c.Exec(runner.Cmd{Name: "usermod", Args: c.ShadowArgs("-a", "-G", g, m)}); err != nil {
				return err
			}
		}
	}
	return nil
}

func ensureUser(c *Context, u user) error {
	for _, g := range u.Groups {
		if err := ensureGroup(c, g); err != nil {
			return err
		}
	}
	if _, exists := lookupUser(c.Root, u.Name); !exists {
		args := []string{}
		if u.Gecos != "" {
			args = append(args, "-c", u.Gecos)
		}
		if u.Homedir != "" {
			args = append(args, "-d", u.Homedir)
		}
		if u.PrimaryGroup != "" {
			if err := ensureGroup(c, u.PrimaryGroup); err != nil {
				return err
			}
			args = append(args, "-g", u.PrimaryGroup)
		}
		if len(u.Groups) > 0 {
			args = append(args, "-G", strings.Join(u.Groups, ","))
		}
		if u.Shell != "" {
			args = append(args, "-s", u.Shell)
		}
		if u.UID != "" {
			args = append(args, "-u", u.UID)
		}
		if u.System {
			args = append(args, "--system")
		}
		if u.NoCreateHome || u.System {
			args = append(args, "-M")
		} else {
			args = append(args, "-m")
		}
		args = append(args, u.Name)
		if _, err := c.Exec(runner.Cmd{Name: "useradd", Args: c.ShadowArgs(args...)}); err != nil {
			return err
		}
		c.Log.Infof("created user %s", u.Name)
	} else {
		c.Log.Infof("user %s already exists", u.Name)
		if len(u.Groups) > 0 {
			if _, err := c.Exec(runner.Cmd{Name: "usermod", Args: c.ShadowArgs("-a", "-G", strings.Join(u.Groups, ","), u.Name)}); err != nil {
				return err
			}
		}
	}
	switch {
	case u.HashedPasswd != "":
		if err := setPassword(c, u.Name, u.HashedPasswd, true); err != nil {
			return err
		}
	case u.PlainPasswd != "":
		if err := setPassword(c, u.Name, u.PlainPasswd, false); err != nil {
			return err
		}
	case u.LockPasswd:
		if err := lockPassword(c, u.Name); err != nil {
			return err
		}
	}
	if len(u.SSHKeys) > 0 {
		if err := addAuthorizedKeys(c, u.Name, u.SSHKeys, ""); err != nil {
			return err
		}
	}
	return nil
}

func setPassword(c *Context, name, pw string, hashed bool) error {
	args := []string{}
	if hashed {
		args = append(args, "-e")
	}
	c.Log.AddSecret(pw)
	_, err := c.Exec(runner.Cmd{Name: "chpasswd", Args: c.ShadowArgs(args...), Stdin: []byte(name + ":" + pw + "\n"), Secret: true})
	return err
}

// lockPassword implements lock_passwd. An account without a real password
// ("!" from useradd, or empty) gets "*": no password matches it, and unlike a
// "!" prefix it doesn't make sshd without PAM refuse key logins. An existing
// real password is locked reversibly with usermod -L, as upstream does.
func lockPassword(c *Context, name string) error {
	cur, _ := shadowPassword(c.Root, name)
	switch {
	case cur == "*":
		return nil
	case cur == "" || cur == "!" || cur == "!!" || cur == "!*":
		_, err := c.Exec(runner.Cmd{Name: "usermod", Args: c.ShadowArgs("-p", "*", name)})
		return err
	case strings.HasPrefix(cur, "!"):
		return nil // already locked
	default:
		c.Log.Infof("locking the existing password of %s (lock_passwd)", name)
		_, err := c.Exec(runner.Cmd{Name: "usermod", Args: c.ShadowArgs("-L", name)})
		return err
	}
}

func writeSudoers(c *Context, content string) error {
	tmp := sudoersFile + ".cloud-init-new"
	if err := c.Root.WriteFile(tmp, []byte(content), 0o440); err != nil {
		return err
	}
	if _, err := c.Exec(runner.Cmd{Name: "visudo", Args: []string{"-c", "-q", "-f", c.Root.Path(tmp)}}); err != nil {
		c.Root.Remove(tmp)
		return fmt.Errorf("generated sudoers rules are invalid: %w", err)
	}
	b, _ := c.Root.ReadFile(tmp)
	c.Root.Remove(tmp)
	if err := c.Root.WriteFile(sudoersFile, b, 0o440); err != nil {
		return err
	}
	c.Log.Infof("wrote %s", sudoersFile)
	return nil
}

// addAuthorizedKeys appends keys (prefixed with opts when set) that are not
// already present to a user's ~/.ssh/authorized_keys.
func addAuthorizedKeys(c *Context, name string, keys []string, opts string) error {
	pw, ok := lookupUser(c.Root, name)
	if !ok {
		return fmt.Errorf("authorized keys: unknown user %s", name)
	}
	home := pw.Home
	if home == "" {
		return fmt.Errorf("authorized keys: user %s has no home directory", name)
	}
	dir := path.Join(home, ".ssh")
	file := path.Join(dir, "authorized_keys")
	existing, _ := c.Root.ReadFile(file)
	have := map[string]bool{}
	for _, l := range strings.Split(string(existing), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			have[l] = true
		}
	}
	content := string(existing)
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	added := 0
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" || strings.ContainsAny(k, "\n\r") {
			continue
		}
		line := k
		if opts != "" {
			line = opts + " " + k
		}
		if have[line] {
			continue
		}
		have[line] = true
		content += line + "\n"
		added++
	}
	if added == 0 {
		return nil
	}
	if err := c.Root.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := c.Root.WriteFile(file, []byte(content), 0o600); err != nil {
		return err
	}
	for _, p := range []string{dir, file} {
		if err := c.Chown(c.Root.Path(p), pw.UID, pw.GID); err != nil {
			return fmt.Errorf("chown %s: %w", p, err)
		}
	}
	c.Log.Infof("added %d SSH key(s) for %s", added, name)
	return nil
}

func runSetPasswords(c *Context) error {
	def := DefaultUserName(c.Cfg)
	type change struct {
		name, pw string
		hashed   bool
	}
	var changes []change
	if pw, ok := c.Cfg.String("password"); ok && pw != "" {
		if def == "" {
			c.Log.Warnf("password: no default user to apply it to")
		} else {
			changes = append(changes, change{def, pw, IsHashed(pw)})
		}
	}
	chp := c.Cfg.Map("chpasswd")
	for _, e := range config.Config(chp).List("users") {
		m, ok := e.(map[string]any)
		if !ok {
			continue
		}
		name, _ := config.AsString(m["name"])
		pw, _ := config.AsString(m["password"])
		typ, _ := config.AsString(m["type"])
		if name == "" {
			continue
		}
		switch strings.ToLower(typ) {
		case "random", "r":
			c.Log.Warnf("chpasswd: random passwords are not supported; %s unchanged", name)
			continue
		case "hash":
			changes = append(changes, change{name, pw, true})
		case "text":
			changes = append(changes, change{name, pw, false})
		default:
			changes = append(changes, change{name, pw, IsHashed(pw)})
		}
	}
	for _, line := range chpasswdLines(chp["list"]) {
		name, pw, ok := strings.Cut(line, ":")
		if !ok || name == "" {
			continue
		}
		if strings.EqualFold(pw, "R") || strings.EqualFold(pw, "RANDOM") {
			c.Log.Warnf("chpasswd: random passwords are not supported; %s unchanged", name)
			continue
		}
		changes = append(changes, change{name, pw, IsHashed(pw)})
	}
	expire := config.AsBool(chp["expire"], true)
	for _, ch := range changes {
		if !ValidName(ch.name) {
			return fmt.Errorf("chpasswd: invalid user name %q", ch.name)
		}
		if _, ok := lookupUser(c.Root, ch.name); !ok {
			c.Log.Warnf("chpasswd: unknown user %s", ch.name)
			continue
		}
		if err := setPassword(c, ch.name, ch.pw, ch.hashed); err != nil {
			return err
		}
		c.Log.Infof("set password for %s", ch.name)
		if expire && !ch.hashed {
			// as upstream (22.3+), only plain-text passwords are expired
			if _, err := c.Exec(runner.Cmd{Name: "chage", Args: c.ShadowArgs("-d", "0", ch.name)}); err != nil {
				return err
			}
		}
	}
	return applySSHPwauth(c)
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
		return config.AsStringList(x, false)
	}
	return nil
}

const sshdDropIn = "/etc/ssh/sshd_config.d/50-cloud-init.conf"

func applySSHPwauth(c *Context) error {
	v, ok := c.Cfg.Get("ssh_pwauth")
	if !ok || v == nil {
		return nil
	}
	if s, isStr := v.(string); isStr && strings.EqualFold(s, "unchanged") {
		return nil
	}
	value := "no"
	if config.AsBool(v, false) {
		value = "yes"
	}
	main, err := c.Root.ReadFile(sshdConfig)
	if err != nil {
		c.Log.Warnf("ssh_pwauth: reading %s: %v; PasswordAuthentication not changed", sshdConfig, err)
		return nil
	}
	if hasDropInInclude(string(main)) {
		content := "# Created by cloud-init (ssh_pwauth).\nPasswordAuthentication " + value + "\n"
		if string(mustRead(c, sshdDropIn)) == content {
			return nil
		}
		if err := c.Root.WriteFile(sshdDropIn, []byte(content), 0o644); err != nil {
			return err
		}
		c.Log.Infof("PasswordAuthentication %s (%s)", value, sshdDropIn)
	} else {
		// Older configs (kept across openssh upgrades) have no Include:
		// edit the main file in place, as upstream cloud-init does.
		updated := setSSHDOption(string(main), "PasswordAuthentication", value)
		if updated == string(main) {
			return nil
		}
		mode := fs.FileMode(0o644)
		if st, err := os.Stat(c.Root.Path(sshdConfig)); err == nil {
			mode = st.Mode().Perm()
		}
		if err := c.Root.WriteFile(sshdConfig, []byte(updated), mode); err != nil {
			return err
		}
		c.Log.Infof("PasswordAuthentication %s (edited %s, which has no sshd_config.d Include)", value, sshdConfig)
	}
	if c.Root.IsHost() {
		// only acts if sshd is already running (re-runs); harmless otherwise
		c.Exec(runner.Cmd{Name: "systemctl", Args: []string{"try-reload-or-restart", "sshd.service"}})
	}
	return nil
}

const sshdConfig = "/etc/ssh/sshd_config"

// hasDropInInclude reports whether sshd_config has an active Include of
// sshd_config.d (comments don't count).
func hasDropInInclude(content string) bool {
	for _, l := range strings.Split(content, "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 && strings.EqualFold(f[0], "Include") && strings.Contains(l, "sshd_config.d") {
			return true
		}
	}
	return false
}

// setSSHDOption sets a global sshd option: every active occurrence before the
// first Match block is replaced; otherwise the first commented-out occurrence
// is; otherwise the option is inserted before the first Match block (or
// appended). sshd uses the first value it reads, and options after Match
// belong to that block, so only the global section is touched.
func setSSHDOption(content, key, value string) string {
	trailing := strings.HasSuffix(content, "\n")
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	if content == "" {
		lines = nil
	}
	want := key + " " + value
	limit := len(lines)
	for i, l := range lines {
		if f := strings.Fields(l); len(f) > 0 && strings.EqualFold(f[0], "Match") {
			limit = i
			break
		}
	}
	found := false
	for i := 0; i < limit; i++ {
		if f := strings.Fields(lines[i]); len(f) > 0 && strings.EqualFold(f[0], key) {
			lines[i] = want
			found = true
		}
	}
	if !found {
		for i := 0; i < limit; i++ {
			t := strings.TrimSpace(lines[i])
			if !strings.HasPrefix(t, "#") {
				continue
			}
			if f := strings.Fields(strings.TrimLeft(t, "# \t")); len(f) > 0 && strings.EqualFold(f[0], key) {
				lines[i] = want
				found = true
				break
			}
		}
	}
	if !found {
		lines = append(lines[:limit], append([]string{want}, lines[limit:]...)...)
	}
	out := strings.Join(lines, "\n")
	if trailing || !found {
		out += "\n"
	}
	return out
}

func mustRead(c *Context, p string) []byte {
	b, _ := c.Root.ReadFile(p)
	return b
}
