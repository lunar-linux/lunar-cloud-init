package modules

import (
	"strings"

	"github.com/lunar-linux/lunar-cloud-init/internal/config"
)

// PlannedUser is an account the modules would set up from a configuration,
// as far as logging in is concerned.
type PlannedUser struct {
	Name      string
	IsDefault bool
	// Password is true when the account gets a usable password.
	Password bool
	// Keys are the SSH keys that allow a normal login (root's keys under
	// disable_root only print a message and don't count).
	Keys []string
}

// CanLogIn reports whether the account can be logged in to.
func (u PlannedUser) CanLogIn() bool { return u.Password || len(u.Keys) > 0 }

// PlannedUsers works out, without touching a system, which accounts cfg (the
// system config merged with user-data) creates and how they can log in. It
// follows users_groups, set_passwords and ssh: users: entries, the default
// user's password:, chpasswd, and ssh_authorized_keys. root is included when
// it gets a password or a usable key.
func PlannedUsers(cfg config.Config) ([]PlannedUser, error) {
	users, err := usersFromConfig(cfg)
	if err != nil {
		return nil, err
	}
	var out []PlannedUser
	idx := map[string]int{}
	for _, u := range users {
		idx[u.Name] = len(out)
		out = append(out, PlannedUser{
			Name:      u.Name,
			IsDefault: u.IsDefault,
			Password:  usablePassword(u.HashedPasswd) || u.PlainPasswd != "",
			Keys:      append([]string{}, u.SSHKeys...),
		})
	}
	// get returns the index of an existing account (one created above, or
	// root), or -1: set_passwords and ssh skip unknown users.
	get := func(name string) int {
		if i, ok := idx[name]; ok {
			return i
		}
		if name != "root" {
			return -1
		}
		idx[name] = len(out)
		out = append(out, PlannedUser{Name: "root"})
		return len(out) - 1
	}
	setPassword := func(name string) {
		if i := get(name); i >= 0 {
			out[i].Password = true
		}
	}

	def := DefaultUserName(cfg)
	if pw, ok := cfg.String("password"); ok && usablePassword(pw) && def != "" {
		setPassword(def)
	}
	chp := config.Config(cfg.Map("chpasswd"))
	for _, e := range chp.List("users") {
		m, _ := e.(map[string]any)
		name, _ := config.AsString(m["name"])
		pw, _ := config.AsString(m["password"])
		typ, _ := config.AsString(m["type"])
		if t := strings.ToLower(typ); t != "random" && t != "r" && usablePassword(pw) {
			setPassword(name)
		}
	}
	for _, line := range chpasswdLines(chp["list"]) {
		name, pw, _ := strings.Cut(line, ":")
		if !strings.EqualFold(pw, "R") && !strings.EqualFold(pw, "RANDOM") && usablePassword(pw) {
			setPassword(name)
		}
	}
	if keys := config.AsStringList(cfg["ssh_authorized_keys"], false); len(keys) > 0 {
		if def != "" && def != "root" {
			if i := get(def); i >= 0 {
				out[i].Keys = append(out[i].Keys, keys...)
			}
		}
		if def == "root" || !cfg.Bool(true, "disable_root") {
			i := get("root")
			out[i].Keys = append(out[i].Keys, keys...)
		}
	}
	// drop a root entry that was only looked up
	var kept []PlannedUser
	for _, u := range out {
		if u.Name == "root" && !u.CanLogIn() {
			if _, created := findUser(users, "root"); !created {
				continue
			}
		}
		kept = append(kept, u)
	}
	return kept, nil
}

// usablePassword reports whether a password value can be typed in: crypt
// hashes that are locked ("!…") or impossible ("*", "x") don't count.
func usablePassword(pw string) bool {
	pw = strings.TrimSpace(pw)
	return pw != "" && pw != "*" && pw != "x" && !strings.HasPrefix(pw, "!")
}

func findUser(users []user, name string) (user, bool) {
	for _, u := range users {
		if u.Name == name {
			return u, true
		}
	}
	return user{}, false
}
