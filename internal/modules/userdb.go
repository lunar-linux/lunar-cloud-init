package modules

import (
	"bufio"
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/lunar-linux/lunar-cloud-init/internal/sysroot"
)

// passwdEntry is a line of /etc/passwd.
type passwdEntry struct {
	Name  string
	UID   int
	GID   int
	Home  string
	Shell string
}

var validName = regexp.MustCompile(`^[a-z_][a-z0-9_-]*\$?$`)

// ValidName reports whether s is a safe user or group name.
func ValidName(s string) bool {
	return len(s) <= 32 && validName.MatchString(s)
}

func lookupUser(root *sysroot.Root, name string) (passwdEntry, bool) {
	b, err := root.ReadFile("/etc/passwd")
	if err != nil {
		return passwdEntry{}, false
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Split(sc.Text(), ":")
		if len(f) < 7 || f[0] != name {
			continue
		}
		uid, _ := strconv.Atoi(f[2])
		gid, _ := strconv.Atoi(f[3])
		return passwdEntry{Name: f[0], UID: uid, GID: gid, Home: f[5], Shell: f[6]}, true
	}
	return passwdEntry{}, false
}

func lookupGroup(root *sysroot.Root, name string) (int, bool) {
	b, err := root.ReadFile("/etc/group")
	if err != nil {
		return 0, false
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Split(sc.Text(), ":")
		if len(f) < 3 || f[0] != name {
			continue
		}
		gid, _ := strconv.Atoi(f[2])
		return gid, true
	}
	return 0, false
}

// shadowPassword returns the password field of a user in /etc/shadow.
func shadowPassword(root *sysroot.Root, name string) (string, bool) {
	b, err := root.ReadFile("/etc/shadow")
	if err != nil {
		return "", false
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Split(sc.Text(), ":")
		if len(f) >= 2 && f[0] == name {
			return f[1], true
		}
	}
	return "", false
}

// resolveOwner turns "user", "user:group" or ":group" into uid/gid.
func resolveOwner(root *sysroot.Root, owner string) (int, int, error) {
	if owner == "" {
		owner = "root:root"
	}
	u, g, hasGroup := strings.Cut(owner, ":")
	uid, gid := 0, 0
	if u != "" {
		if n, err := strconv.Atoi(u); err == nil {
			uid = n
		} else {
			e, ok := lookupUser(root, u)
			if !ok {
				return 0, 0, fmt.Errorf("unknown user %q", u)
			}
			uid, gid = e.UID, e.GID
		}
	}
	if hasGroup && g != "" {
		if n, err := strconv.Atoi(g); err == nil {
			gid = n
		} else {
			n, ok := lookupGroup(root, g)
			if !ok {
				return 0, 0, fmt.Errorf("unknown group %q", g)
			}
			gid = n
		}
	}
	return uid, gid, nil
}

var hashedPassword = regexp.MustCompile(`^\$(1|2[abxy]?|5|6|7|y|gy|sha1|md5)\$`)

// IsHashed reports whether a password value is already crypt(3)-hashed.
func IsHashed(p string) bool {
	return hashedPassword.MatchString(p)
}

// shellQuote quotes s for /bin/sh.
func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("@%_-+=:,./", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}
