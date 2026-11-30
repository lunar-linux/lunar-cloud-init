package modules

import (
	"io/fs"
	"testing"

	"github.com/lunar-linux/lunar-cloud-init/internal/config"
)

func TestBuildScript(t *testing.T) {
	got, err := buildScript([]any{"echo $HOME > /tmp/x", []any{"touch", "/tmp/a file", "it's"}})
	want := "#!/bin/sh\necho $HOME > /tmp/x\ntouch '/tmp/a file' 'it'\"'\"'s'\n"
	if err != nil || got != want {
		t.Fatalf("buildScript = %q, %v; want %q", got, err, want)
	}
	if _, err := buildScript([]any{map[string]any{}}); err == nil {
		t.Error("mapping entry accepted")
	}
}

func TestParseMode(t *testing.T) {
	for in, want := range map[any]fs.FileMode{"0644": 0o644, "600": 0o600, "0o755": 0o755, 420: 0o644, 0o4755: 0o4755} {
		if got, err := parseMode(in); err != nil || got != want {
			t.Errorf("parseMode(%v) = %#o, %v; want %#o", in, got, err, want)
		}
	}
	for _, bad := range []any{"0999", "rw-r--r--", 100000, -1} {
		if _, err := parseMode(bad); err == nil {
			t.Errorf("parseMode(%v) accepted", bad)
		}
	}
}

func TestDecodeContent(t *testing.T) {
	// "hello" gzipped then base64
	got, err := decodeContent("H4sIAAAAAAAAA8tIzcnJBwCGphA2BQAAAA==", "gz+b64")
	if err != nil || string(got) != "hello" {
		t.Fatalf("gz+b64: %q, %v", got, err)
	}
	if _, err := decodeContent("x", "rot13"); err == nil {
		t.Error("unknown encoding accepted")
	}
}

func TestNamesAndHashes(t *testing.T) {
	for _, ok := range []string{"lunar", "_svc", "a-b_c", "host$"} {
		if !ValidName(ok) {
			t.Errorf("ValidName(%q) = false", ok)
		}
	}
	for _, bad := range []string{"", "Root", "a b", "x:y", "../etc", "-a", "a\nb"} {
		if ValidName(bad) {
			t.Errorf("ValidName(%q) = true", bad)
		}
	}
	for _, h := range []string{"$6$salt$hash", "$5$b5QwbVRY$Ext", "$y$j9T$a$b", "$2b$10$x"} {
		if !IsHashed(h) {
			t.Errorf("IsHashed(%q) = false", h)
		}
	}
	for _, p := range []string{"secret", "$notahash", "6$a$b"} {
		if IsHashed(p) {
			t.Errorf("IsHashed(%q) = true", p)
		}
	}
	for _, h := range []string{"web01", "web01.example.com", "a-1"} {
		if !ValidHostname(h) {
			t.Errorf("ValidHostname(%q) = false", h)
		}
	}
	for _, h := range []string{"", "-a", "a_b", "a..b", "a b"} {
		if ValidHostname(h) {
			t.Errorf("ValidHostname(%q) = true", h)
		}
	}
}

func TestSetSSHDOption(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"replace active", "Port 22\nPasswordAuthentication yes\n", "Port 22\nPasswordAuthentication no\n"},
		{"replace commented", "#Port 22\n#PasswordAuthentication yes\nUsePAM yes\n", "#Port 22\nPasswordAuthentication no\nUsePAM yes\n"},
		{"active wins over commented", "#PasswordAuthentication yes\npasswordauthentication yes\n", "#PasswordAuthentication yes\nPasswordAuthentication no\n"},
		{"insert before Match", "Port 22\nMatch User anoncvs\n\tPasswordAuthentication yes\n", "Port 22\nPasswordAuthentication no\nMatch User anoncvs\n\tPasswordAuthentication yes\n"},
		{"append", "Port 22\n", "Port 22\nPasswordAuthentication no\n"},
		{"empty", "", "PasswordAuthentication no\n"},
	}
	for _, c := range cases {
		if got := setSSHDOption(c.in, "PasswordAuthentication", "no"); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
	if hasDropInInclude("# Include /etc/ssh/sshd_config.d/*.conf\n") {
		t.Error("commented Include counted")
	}
	if !hasDropInInclude("Include /etc/ssh/sshd_config.d/*.conf\n") {
		t.Error("Include not detected")
	}
}

func TestAutoinstallKeyIgnored(t *testing.T) {
	// a seed CD left attached after an unattended install must not make
	// cloud-init status report an unsupported key
	cfg, err := config.Parse([]byte("hostname: x\nautoinstall:\n  version: 1\nbogus: 1\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := UnknownKeys(cfg); len(got) != 1 || got[0] != "bogus" {
		t.Errorf("UnknownKeys = %v, want [bogus]", got)
	}
}
