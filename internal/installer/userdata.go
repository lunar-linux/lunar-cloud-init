package installer

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"

	"github.com/lunar-linux/lunar-cloud-init/internal/config"
)

// targetUserData builds the installed system's cloud-config (M4-9): the
// seed's top-level cloud-config without autoinstall:, merged with
// autoinstall.user-data and what identity: and ssh: produce. A key set in
// two places is an error naming both.
func targetUserData(e *errList, top config.Config, ai *autoinstall) config.Config {
	out := config.Config{}
	from := map[string]string{}
	set := func(key string, v any, where string) {
		if prev, dup := from[key]; dup {
			e.add(where, "%s is also set in %s; set it in one place only", key, prev)
			return
		}
		out[key], from[key] = v, where
	}
	for _, k := range top.Keys() {
		if k != "autoinstall" {
			set(k, top[k], "the top-level user-data")
		}
	}
	for _, k := range ai.UserData.Keys() {
		set(k, ai.UserData[k], "autoinstall.user-data")
	}
	if id := ai.Identity; id != nil && id.Username != "" {
		u := map[string]any{
			"name":   id.Username,
			"groups": []any{"wheel"},
			"sudo":   "ALL=(ALL) NOPASSWD:ALL",
			"shell":  "/bin/bash",
		}
		if id.Realname != "" {
			u["gecos"] = id.Realname
		}
		if id.Password != "" {
			u["passwd"] = id.Password
			u["lock_passwd"] = false
		}
		if len(ai.SSHKeys) > 0 {
			u["ssh_authorized_keys"] = anyList(ai.SSHKeys)
		}
		set("users", []any{u}, "autoinstall.identity")
		if id.Hostname != "" {
			set("hostname", id.Hostname, "autoinstall.identity.hostname")
		}
	} else if len(ai.SSHKeys) > 0 {
		set("ssh_authorized_keys", anyList(ai.SSHKeys), "autoinstall.ssh.authorized-keys")
	}
	if ai.AllowPW != nil {
		set("ssh_pwauth", *ai.AllowPW, "autoinstall.ssh.allow-pw")
	}
	return out
}

func anyList(s []string) []any {
	out := make([]any, len(s))
	for i, x := range s {
		out[i] = x
	}
	return out
}

// fingerprint returns "SHA256:… (type)" for an authorized_keys line, as
// ssh-keygen -l shows it.
func fingerprint(line string) (string, error) {
	if strings.ContainsAny(line, "\r\n") {
		return "", errors.New("an SSH key must be one line")
	}
	f := strings.Fields(line)
	for i := 0; i+1 < len(f); i++ {
		t := f[i]
		if !strings.HasPrefix(t, "ssh-") && !strings.HasPrefix(t, "ecdsa-sha2-") && !strings.HasPrefix(t, "sk-") {
			continue
		}
		blob, err := base64.StdEncoding.DecodeString(f[i+1])
		if err != nil || len(blob) < 4 {
			return "", fmt.Errorf("%s key: the key data is not valid base64", t)
		}
		n := binary.BigEndian.Uint32(blob)
		if uint64(len(blob)) < 4+uint64(n) || string(blob[4:4+n]) != t {
			return "", fmt.Errorf("%s key: the key data is not a %s key", t, t)
		}
		sum := sha256.Sum256(blob)
		return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]) + " (" + t + ")", nil
	}
	return "", errors.New("not an SSH public key (expected e.g. \"ssh-ed25519 AAAA… comment\")")
}

// shellQuote quotes s as one word for bash: unchanged when it is plain,
// single quotes otherwise, and $'…' when it has control characters such as
// newlines, so the result is always a single line.
func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("@%_-+=:,./", r))
	}) < 0 {
		return s
	}
	if strings.IndexFunc(s, isControl) < 0 {
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	var b strings.Builder
	b.WriteString("$'")
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\':
			b.WriteString(`\\`)
		case '\'':
			b.WriteString(`\'`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if c < 0x20 || c == 0x7f {
				fmt.Fprintf(&b, `\x%02x`, c)
			} else {
				b.WriteByte(c)
			}
		}
	}
	b.WriteString("'")
	return b.String()
}

func isControl(r rune) bool { return r < 0x20 || r == 0x7f }
