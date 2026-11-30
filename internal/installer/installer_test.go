package installer

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/lunar-linux/lunar-cloud-init/internal/runner"
	"github.com/lunar-linux/lunar-cloud-init/internal/sysroot"
)

const (
	aliceKey  = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGWe1pdqp2ccor6gCgSpuDugUubLx0dmTOwNrjwcgMKm alice@test"
	aliceFP   = "SHA256:5GHcfItrEUpnqyb2GrFVtSSE2DlD76HkA/8BSR13nC8 (ssh-ed25519)"
	aliceHash = "$6$rounds=4096$salt$Kx1N0Xr9t3x/h.tTjKpq5r6W2I1Yr2sUo0E2qM7aJ0z3cE1f5J2N4bW8Q9yY1uT3pL6oR0sV2xZ4wA6dF8hG0"
)

// fakeDisk describes a disk in the fake sysfs tree.
type fakeDisk struct {
	name, dev, model, serial string
	sectors                  int64
	removable, ro            bool
	parts                    []string // partition names
}

// fixture is a fake live system: a root with cloud.cfg, zoneinfo and a
// kernel command line, a sysfs tree and a seed directory.
type fixture struct {
	t       *testing.T
	root    *sysroot.Root
	sys     string
	seed    string
	out     string
	run     *runner.Fake
	cmdline string
}

func newFixture(t *testing.T, disks ...fakeDisk) *fixture {
	t.Helper()
	base := t.TempDir()
	f := &fixture{
		t: t, root: sysroot.New(filepath.Join(base, "root")), sys: filepath.Join(base, "sys"),
		seed: filepath.Join(base, "seed"), out: filepath.Join(base, "out"),
		cmdline: "BOOT_IMAGE=/isolinux/linux root=live:CDLABEL=LUNAR rd.live.image loglevel=3 console=tty0 console=ttyS0,38400n8 autoinstall",
	}
	cfg, err := os.ReadFile("../../dist/etc/cloud/cloud.cfg")
	if err != nil {
		t.Fatal(err)
	}
	f.write(f.root.Path("/etc/cloud/cloud.cfg"), string(cfg))
	f.write(f.root.Path("/usr/share/zoneinfo/UTC"), "TZif")
	f.write(f.root.Path("/usr/share/zoneinfo/Europe/Stockholm"), "TZif")
	if len(disks) == 0 {
		disks = []fakeDisk{{name: "vda", dev: "253:0", serial: "lunar-disk", sectors: 25165824}}
	}
	for _, d := range disks {
		f.addDisk(d)
	}
	f.run = &runner.Fake{Results: map[string]runner.Result{
		"localectl list-keymaps --no-pager": {Stdout: []byte("de-latin1\nsv-latin1\nus\n")},
		"localectl list-locales --no-pager": {Stdout: []byte("C.UTF-8\nen_US.UTF-8\nsv_SE.UTF-8\n")},
	}}
	f.writeSeed("instance-id: iid-test\nlocal-hostname: from-meta\n", "")
	return f
}

func (f *fixture) write(p, content string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) link(target, p string) {
	f.t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.Symlink(target, p); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) addDisk(d fakeDisk) {
	dev := "devices/pci0000:00/0000:00:05.0/block/" + d.name
	b := func(s bool) string {
		if s {
			return "1"
		}
		return "0"
	}
	f.write(filepath.Join(f.sys, dev, "size"), itoa(d.sectors))
	f.write(filepath.Join(f.sys, dev, "removable"), b(d.removable))
	f.write(filepath.Join(f.sys, dev, "ro"), b(d.ro))
	f.write(filepath.Join(f.sys, dev, "dev"), d.dev)
	if d.model != "" {
		f.write(filepath.Join(f.sys, dev, "device/model"), d.model+"   \n")
	}
	if d.serial != "" {
		f.write(filepath.Join(f.sys, dev, "serial"), d.serial)
	}
	f.link("../"+dev, filepath.Join(f.sys, "block", d.name))
	f.link("../../"+dev, filepath.Join(f.sys, "class/block", d.name))
	f.link("../../"+dev, filepath.Join(f.sys, "dev/block", d.dev))
	for i, p := range d.parts {
		pdev := dev + "/" + p
		f.write(filepath.Join(f.sys, pdev, "partition"), itoa(int64(i+1)))
		f.link("../../"+pdev, filepath.Join(f.sys, "class/block", p))
		majmin := strings.Split(d.dev, ":")[0] + ":" + itoa(int64(i+1))
		f.link("../../"+pdev, filepath.Join(f.sys, "dev/block", majmin))
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func (f *fixture) writeSeed(meta, userData string) {
	f.write(filepath.Join(f.seed, "meta-data"), meta)
	f.write(filepath.Join(f.seed, "user-data"), userData)
}

func (f *fixture) runPlan(userData string) (int, string) {
	f.t.Helper()
	if userData != "" {
		f.write(filepath.Join(f.seed, "user-data"), userData)
	}
	cmdline := filepath.Join(f.t.TempDir(), "cmdline")
	f.write(cmdline, f.cmdline+"\n")
	var stderr bytes.Buffer
	code := Run(context.Background(), Options{
		Root: f.root, Runner: f.run, Out: f.out, SeedDir: f.seed, Sys: f.sys,
		CmdlineFile: cmdline, Version: "test", Stderr: &stderr,
	})
	return code, stderr.String()
}

func (f *fixture) read(name string) string {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.out, name))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(b)
}

// sourcePlan sources plan.sh in bash and returns the variables.
func (f *fixture) sourcePlan() map[string]string {
	f.t.Helper()
	keys := []string{"PLAN_VERSION", "INSTANCE_ID", "AUTOINSTALL_FLAG", "DISK", "SWAP_SIZE_MB", "KEYMAP", "ILANG", "TZ", "SSHD", "SHUTDOWN", "CPU", "CONSOLE_ARGS"}
	script := "set -eu; . \"$1\"; for k in " + strings.Join(keys, " ") + "; do printf '%s=%s\\0' \"$k\" \"${!k}\"; done"
	out, err := exec.Command("bash", "-c", script, "bash", filepath.Join(f.out, "plan.sh")).Output()
	if err != nil {
		f.t.Fatalf("sourcing plan.sh: %v", err)
	}
	vars := map[string]string{}
	for _, kv := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		k, v, _ := strings.Cut(kv, "=")
		vars[k] = v
	}
	return vars
}

const fullSeed = `#cloud-config
# top-level cloud-config goes to the installed system
runcmd:
  - [touch, /etc/first-boot-ran]
autoinstall:
  version: 1
  storage:
    layout:
      name: direct
      match:
        serial: lunar-*
    swap:
      size: 512M
  keyboard:
    layout: sv-latin1
  locale: sv_SE.UTF-8
  timezone: Europe/Stockholm
  identity:
    hostname: web01
    username: alice
    realname: Alice Example
    password: "` + aliceHash + `"
  ssh:
    install-server: true
    allow-pw: false
    authorized-keys:
      - ` + aliceKey + `
  late-commands:
    - echo installed > /target/etc/autoinstall-marker
    - [in-target, systemctl, enable, foo.service]
  shutdown: poweroff
  user-data:
    write_files:
      - path: /etc/motd
        content: hello
  lunar:
    cpu: native
`

func TestFullPlan(t *testing.T) {
	f := newFixture(t,
		fakeDisk{name: "vda", dev: "253:0", serial: "lunar-disk", sectors: 25165824},
		fakeDisk{name: "vdb", dev: "253:16", serial: "data-disk", sectors: 50331648},
	)
	f.write(filepath.Join(f.seed, "network-config"), "version: 1\nconfig: []\n")
	code, stderr := f.runPlan(fullSeed)
	if code != ExitOK {
		t.Fatalf("exit %d:\n%s", code, stderr)
	}
	got := f.sourcePlan()
	want := map[string]string{
		"PLAN_VERSION": "1", "INSTANCE_ID": "iid-test", "AUTOINSTALL_FLAG": "1", "DISK": "/dev/vda",
		"SWAP_SIZE_MB": "512", "KEYMAP": "sv-latin1", "ILANG": "sv_SE.UTF-8", "TZ": "Europe/Stockholm",
		"SSHD": "true", "SHUTDOWN": "poweroff", "CPU": "native", "CONSOLE_ARGS": "console=tty0 console=ttyS0,38400n8",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("plan.sh:\n got %v\nwant %v", got, want)
	}
	if m := f.read("seed/meta-data"); m != "instance-id: iid-test\nlocal-hostname: from-meta\n" {
		t.Errorf("meta-data not copied unchanged: %q", m)
	}
	if n := f.read("seed/network-config"); n != "version: 1\nconfig: []\n" {
		t.Errorf("network-config not copied unchanged: %q", n)
	}

	ud := f.read("seed/user-data")
	if !strings.HasPrefix(ud, "#cloud-config\n") {
		t.Errorf("user-data lacks the #cloud-config header:\n%s", ud)
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(ud), &doc); err != nil {
		t.Fatal(err)
	}
	wantDoc := map[string]any{
		"runcmd":      []any{[]any{"touch", "/etc/first-boot-ran"}},
		"write_files": []any{map[string]any{"path": "/etc/motd", "content": "hello"}},
		"hostname":    "web01",
		"ssh_pwauth":  false,
		"users": []any{map[string]any{
			"name": "alice", "gecos": "Alice Example", "groups": []any{"wheel"},
			"sudo": "ALL=(ALL) NOPASSWD:ALL", "shell": "/bin/bash", "lock_passwd": false,
			"passwd": aliceHash, "ssh_authorized_keys": []any{aliceKey},
		}},
	}
	if !reflect.DeepEqual(doc, wantDoc) {
		t.Errorf("user-data:\n got %#v\nwant %#v", doc, wantDoc)
	}
	if st, _ := os.Stat(filepath.Join(f.out, "seed/user-data")); st.Mode().Perm() != 0o600 {
		t.Errorf("user-data mode %v, want 0600", st.Mode().Perm())
	}

	lc := f.read("late-commands.sh")
	for _, line := range []string{"set -e", "sh -c 'echo installed > /target/etc/autoinstall-marker'", "in-target systemctl enable foo.service"} {
		if !strings.Contains(lc, "\n"+line+"\n") {
			t.Errorf("late-commands.sh lacks %q:\n%s", line, lc)
		}
	}

	sum := f.read("summary.txt")
	for _, s := range []string{"/dev/vda, serial lunar-disk, 12.0 GiB", "512 MiB swapfile", "sv-latin1", "sv_SE.UTF-8",
		"Europe/Stockholm", "web01", "alice: password, 1 SSH key", aliceFP, "key logins only", "poweroff", "native"} {
		if !strings.Contains(sum, s) {
			t.Errorf("summary lacks %q:\n%s", s, sum)
		}
	}
	if strings.Contains(sum, aliceHash) || strings.Contains(sum, "AAAAC3") {
		t.Errorf("summary shows a password hash or a whole key:\n%s", sum)
	}
}

func TestMinimalPlanDefaults(t *testing.T) {
	f := newFixture(t)
	f.cmdline = "root=live:CDLABEL=LUNAR quiet"
	code, stderr := f.runPlan("#cloud-config\nautoinstall:\n  version: 1\n  ssh:\n    authorized-keys: [\"" + aliceKey + "\"]\n")
	if code != ExitOK {
		t.Fatalf("exit %d:\n%s", code, stderr)
	}
	got := f.sourcePlan()
	for k, v := range map[string]string{"DISK": "/dev/vda", "SWAP_SIZE_MB": "0", "KEYMAP": "us", "ILANG": "en_US.UTF-8",
		"TZ": "UTC", "SSHD": "true", "SHUTDOWN": "reboot", "CPU": "generic", "CONSOLE_ARGS": "", "AUTOINSTALL_FLAG": "0"} {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	// without identity, keys go to the default user
	if ud := f.read("seed/user-data"); ud != "#cloud-config\nssh_authorized_keys:\n  - "+aliceKey+"\n" {
		t.Errorf("user-data:\n%s", ud)
	}
	if sum := f.read("summary.txt"); !strings.Contains(sum, "lunar (default user): 1 SSH key") || !strings.Contains(sum, "from-meta") {
		t.Errorf("summary:\n%s", sum)
	}
	if lc := f.read("late-commands.sh"); !strings.HasSuffix(lc, "set -e\n") {
		t.Errorf("late-commands.sh without commands:\n%s", lc)
	}
	if _, err := os.Stat(filepath.Join(f.out, "seed/network-config")); !os.IsNotExist(err) {
		t.Errorf("seed/network-config written although the seed has none")
	}
}

func TestSchemaErrors(t *testing.T) {
	const keys = "  ssh:\n    authorized-keys: [\"" + aliceKey + "\"]\n"
	cases := []struct{ name, ai, want string }{
		{"version 2", "  version: 2\n", "autoinstall.version: must be 1, got number 2"},
		{"version missing", "  locale: C.UTF-8\n", "autoinstall.version: required"},
		{"unknown top key", "  version: 1\n  packages: [vim]\n", "autoinstall.packages: unsupported key"},
		{"network hint", "  version: 1\n  network: {}\n", "autoinstall.network: unsupported key (put network configuration in the seed's network-config file)"},
		{"early-commands", "  version: 1\n  early-commands: [true]\n", "autoinstall.early-commands: unsupported key"},
		{"nested unknown", "  version: 1\n  storage:\n    layout:\n      name: direct\n      reset-partition: true\n", "autoinstall.storage.layout.reset-partition: unsupported key"},
		{"storage config", "  version: 1\n  storage:\n    config: []\n", "autoinstall.storage.config: unsupported key"},
		{"storage not a mapping", "  version: 1\n  storage: direct\n", `autoinstall.storage: must be a mapping, got string "direct"`},
		{"lvm", "  version: 1\n  storage:\n    layout:\n      name: lvm\n", `autoinstall.storage.layout.name: only direct is supported, got "lvm"`},
		{"zfs", "  version: 1\n  storage:\n    layout:\n      name: zfs\n", `only direct is supported, got "zfs"`},
		{"match size", "  version: 1\n  storage:\n    layout:\n      match:\n        size: biggest\n", `match.size: must be largest or smallest, got "biggest"`},
		{"match unknown", "  version: 1\n  storage:\n    layout:\n      match:\n        ssd: true\n", "autoinstall.storage.layout.match.ssd: unsupported key"},
		{"match bad glob", "  version: 1\n  storage:\n    layout:\n      match:\n        path: \"/dev/[\"\n", `match.path: invalid pattern "/dev/["`},
		{"swap size", "  version: 1\n  storage:\n    swap:\n      size: lots\n", `autoinstall.storage.swap.size: must be a size such as 512M or 2G, got "lots"`},
		{"swap filename", "  version: 1\n  storage:\n    swap:\n      filename: /swap.img\n", "autoinstall.storage.swap.filename: unsupported key"},
		{"xkb layout", "  version: 1\n  keyboard:\n    layout: se\n", `autoinstall.keyboard.layout: unknown console keymap "se"; use a name from ` + "`localectl list-keymaps`" + ` such as sv-latin1`},
		{"keyboard variant", "  version: 1\n  keyboard:\n    layout: sv-latin1\n    variant: nodeadkeys\n", "autoinstall.keyboard.variant: unsupported key"},
		{"keyboard layout type", "  version: 1\n  keyboard:\n    layout: 5\n", "autoinstall.keyboard.layout: must be a string, got number 5"},
		{"locale", "  version: 1\n  locale: xx_XX.UTF-8\n", `autoinstall.locale: unknown locale "xx_XX.UTF-8"`},
		{"timezone", "  version: 1\n  timezone: Mars/Olympus\n", `autoinstall.timezone: unknown time zone "Mars/Olympus"`},
		{"timezone escape", "  version: 1\n  timezone: ../../etc/cloud/cloud.cfg\n", "autoinstall.timezone: unknown time zone"},
		{"timezone dir", "  version: 1\n  timezone: Europe\n", `unknown time zone "Europe"`},
		{"identity username", "  version: 1\n  identity:\n    hostname: web01\n", "autoinstall.identity.username: required"},
		{"identity bad username", "  version: 1\n  identity:\n    username: Alice\n", `autoinstall.identity.username: invalid user name "Alice"`},
		{"identity plain password", "  version: 1\n  identity:\n    username: alice\n    password: secret\n", "autoinstall.identity.password: must be a crypt hash"},
		{"identity hostname", "  version: 1\n  identity:\n    username: alice\n    hostname: web_01\n", `autoinstall.identity.hostname: invalid host name "web_01"`},
		{"identity unknown", "  version: 1\n  identity:\n    username: alice\n    groups: [adm]\n", "autoinstall.identity.groups: unsupported key"},
		{"ssh key", "  version: 1\n  ssh:\n    authorized-keys: [\"not a key\"]\n", "autoinstall.ssh.authorized-keys[0]: not an SSH public key"},
		{"ssh key corrupt", "  version: 1\n  ssh:\n    authorized-keys: [\"ssh-ed25519 AAAAB3NzaC1yc2EAAAADAQABAAABAQ== x\"]\n", "autoinstall.ssh.authorized-keys[0]: ssh-ed25519 key: the key data is not a ssh-ed25519 key"},
		{"ssh keys not a list", "  version: 1\n  ssh:\n    authorized-keys: \"" + aliceKey + "\"\n", "autoinstall.ssh.authorized-keys: must be a list of keys"},
		{"allow-pw type", "  version: 1\n  ssh:\n    allow-pw: \"yes\"\n", `autoinstall.ssh.allow-pw: must be true or false, got string "yes"`},
		{"install-server type", "  version: 1\n  ssh:\n    install-server: 1\n", "autoinstall.ssh.install-server: must be true or false, got number 1"},
		{"late-commands mapping", "  version: 1\n  late-commands: {a: b}\n", "autoinstall.late-commands: must be a list of commands, got a mapping"},
		{"late-command entry", "  version: 1\n  late-commands:\n    - {run: x}\n", "autoinstall.late-commands[0]: must be a string or a list of strings, got a mapping"},
		{"late-command empty", "  version: 1\n  late-commands:\n    - []\n", "autoinstall.late-commands[0]: empty command"},
		{"shutdown", "  version: 1\n  shutdown: halt\n", `autoinstall.shutdown: must be reboot or poweroff, got "halt"`},
		{"user-data type", "  version: 1\n  user-data: [a]\n", "autoinstall.user-data: must be a mapping, got a list"},
		{"lunar cpu", "  version: 1\n  lunar:\n    cpu: fast\n", `autoinstall.lunar.cpu: must be generic or native, got "fast"`},
		{"lunar unknown", "  version: 1\n  lunar:\n    mirror: https://example.org\n", "autoinstall.lunar.mirror: unsupported key"},
		{"autoinstall not a mapping", "", "autoinstall: must be a mapping, got null"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			ai := c.ai
			if ai != "" && !strings.Contains(ai, "ssh:") {
				ai += keys
			}
			code, stderr := f.runPlan("#cloud-config\nautoinstall:\n" + ai)
			if code != ExitInvalid {
				t.Fatalf("exit %d, want %d:\n%s", code, ExitInvalid, stderr)
			}
			if !strings.Contains(stderr, c.want) {
				t.Errorf("stderr lacks %q:\n%s", c.want, stderr)
			}
			if _, err := os.Stat(f.out); !os.IsNotExist(err) {
				t.Errorf("output directory created for an invalid seed")
			}
		})
	}
}

func TestAllErrorsReported(t *testing.T) {
	f := newFixture(t)
	code, stderr := f.runPlan("#cloud-config\nautoinstall:\n  version: 2\n  shutdown: halt\n  apt: {}\n  keyboard: {layout: se}\n")
	if code != ExitInvalid {
		t.Fatalf("exit %d", code)
	}
	for _, s := range []string{"autoinstall.version", "autoinstall.shutdown", "autoinstall.apt", "autoinstall.keyboard.layout", "nobody could log in"} {
		if !strings.Contains(stderr, s) {
			t.Errorf("stderr lacks %q:\n%s", s, stderr)
		}
	}
}

func TestNoPlan(t *testing.T) {
	cases := []struct {
		name, userData string
		code           int
		want           string
	}{
		{"no autoinstall", "#cloud-config\nhostname: x\n", ExitNoPlan, "has no autoinstall: section"},
		{"empty user-data", "", ExitNoPlan, "has no autoinstall: section"},
		{"script user-data", "#!/bin/sh\necho hi\n", ExitNoPlan, "has no autoinstall: section"},
		{"invalid yaml", "#cloud-config\nautoinstall: [\n", ExitInvalid, "user-data"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.write(filepath.Join(f.seed, "user-data"), c.userData)
			code, stderr := f.runPlan("")
			if code != c.code || !strings.Contains(stderr, c.want) {
				t.Errorf("exit %d, stderr %q; want %d, %q", code, stderr, c.code, c.want)
			}
			if _, err := os.Stat(f.out); !os.IsNotExist(err) {
				t.Errorf("output directory created")
			}
		})
	}
	// no seed at all: detection finds nothing
	f := newFixture(t)
	cmdline := filepath.Join(t.TempDir(), "cmdline")
	f.write(cmdline, "quiet\n")
	var stderr bytes.Buffer
	code := Run(context.Background(), Options{Root: f.root, Runner: f.run, Out: f.out, Sys: f.sys, CmdlineFile: cmdline, Stderr: &stderr})
	if code != ExitNoPlan || !strings.Contains(stderr.String(), "no NoCloud seed found") {
		t.Errorf("no seed: exit %d, %q", code, stderr.String())
	}
}

func TestDetectedSeedDevice(t *testing.T) {
	// The seed is on a cidata partition of a non-removable disk (vdb): that
	// disk is excluded, so vda is the only candidate.
	f := newFixture(t,
		fakeDisk{name: "vda", dev: "253:0", sectors: 25165824},
		fakeDisk{name: "vdb", dev: "253:16", sectors: 2048, parts: []string{"vdb1"}},
	)
	f.write(filepath.Join(f.seed, "user-data"), "#cloud-config\nautoinstall:\n  version: 1\n  ssh:\n    authorized-keys: [\""+aliceKey+"\"]\n")
	f.link("../../vdb1", f.root.Path("/dev/disk/by-label/cidata"))
	f.run.Hook = func(c runner.Cmd) (runner.Result, error, bool) {
		if c.Name != "mount" {
			return runner.Result{}, nil, false
		}
		mnt := c.Args[len(c.Args)-1]
		for _, n := range []string{"meta-data", "user-data"} {
			b, _ := os.ReadFile(filepath.Join(f.seed, n))
			os.WriteFile(filepath.Join(mnt, n), b, 0o644)
		}
		return runner.Result{}, nil, true
	}
	cmdline := filepath.Join(t.TempDir(), "cmdline")
	f.write(cmdline, "quiet autoinstall\n")
	var stderr bytes.Buffer
	code := Run(context.Background(), Options{Root: f.root, Runner: f.run, Out: f.out, Sys: f.sys, CmdlineFile: cmdline, Stderr: &stderr})
	if code != ExitOK {
		t.Fatalf("exit %d:\n%s", code, stderr.String())
	}
	if got := f.sourcePlan()["DISK"]; got != "/dev/vda" {
		t.Errorf("DISK = %s, want /dev/vda", got)
	}
	if sum := f.read("summary.txt"); !strings.Contains(sum, "NoCloud [seed=/dev/disk/by-label/cidata]") {
		t.Errorf("summary:\n%s", sum)
	}
}

func TestDiskChoice(t *testing.T) {
	disks := []fakeDisk{
		{name: "sda", dev: "8:0", model: "Samsung SSD 870", serial: "S5Y1NX0R", sectors: 1953525168, parts: []string{"sda1"}},
		{name: "sdb", dev: "8:16", model: "WDC WD40EFRX", serial: "WD-WCC4E1", sectors: 7814037168},
		{name: "sdc", dev: "8:32", model: "USB Stick", serial: "USB1", sectors: 60000000, removable: true},
		{name: "nvme0n1", dev: "259:0", model: "Samsung SSD 980", serial: "S64DNX0R", sectors: 1953525168},
		{name: "sr0", dev: "11:0", model: "QEMU DVD-ROM", sectors: 2000000},
		{name: "vdz", dev: "253:400", sectors: 1000, ro: true},
		{name: "loop0", dev: "7:0", sectors: 1000},
		{name: "sdd", dev: "8:48", sectors: 0},
	}
	f := newFixture(t, disks...)
	sc := diskScanner{Sys: f.sys, Root: f.root}
	all, err := sc.Disks(nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, d := range all {
		n := d.Name
		if d.Excluded != "" {
			n += "(" + d.Excluded + ")"
		}
		names = append(names, n)
	}
	if got := strings.Join(names, " "); got != "nvme0n1 sda sdb sdc(removable) sdd(no medium) vdz(read-only)" {
		t.Errorf("disks: %s", got)
	}
	if all[1].Model != "Samsung SSD 870" || all[1].Serial != "S5Y1NX0R" || all[1].Size != 1953525168*512 {
		t.Errorf("sda read as %+v", all[1])
	}

	cases := []struct {
		name  string
		match *diskMatch
		want  string // disk name, or "!" + error substring
	}{
		{"no match, three candidates", nil, "!3 disks could be installed to; choose one with storage.layout.match"},
		{"serial", &diskMatch{Serial: "WD-*"}, "sdb"},
		{"model glob", &diskMatch{Model: "Samsung*980"}, "nvme0n1"},
		{"path glob", &diskMatch{Path: "/dev/nvme*"}, "nvme0n1"},
		{"largest", &diskMatch{Size: "largest"}, "sdb"},
		{"smallest tie", &diskMatch{Size: "smallest"}, "!/dev/nvme0n1 and /dev/sda are both the smallest disk"},
		{"smallest among models", &diskMatch{Model: "Samsung SSD 870", Size: "smallest"}, "sda"},
		{"several match", &diskMatch{Model: "Samsung*"}, "!matches 2 disks (/dev/nvme0n1, /dev/sda); it must match exactly one"},
		{"removable never matches", &diskMatch{Serial: "USB1"}, "!no disk matches storage.layout.match"},
		{"two keys combine", &diskMatch{Model: "Samsung*", Path: "/dev/sd?"}, "sda"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, err := chooseDisk(all, c.match)
			if strings.HasPrefix(c.want, "!") {
				if err == nil || !strings.Contains(err.Error(), c.want[1:]) {
					t.Fatalf("got %v, %v; want error %q", d.Name, err, c.want[1:])
				}
				// every disk is listed, excluded ones with the reason
				if !strings.Contains(err.Error(), "/dev/sdc, model USB Stick, serial USB1") || !strings.Contains(err.Error(), "(excluded: removable)") {
					t.Errorf("error does not list the disks:\n%v", err)
				}
				return
			}
			if err != nil || d.Name != c.want {
				t.Fatalf("got %q, %v; want %s", d.Name, err, c.want)
			}
		})
	}

	// the disk the live system was booted from is excluded
	f.write(f.root.Path("/proc/self/mountinfo"), "30 25 8:1 / /run/initramfs/live ro,relatime shared:12 - iso9660 /dev/sda1 ro\n")
	if got := sc.liveDisk(); got != "sda" {
		t.Errorf("liveDisk = %q, want sda", got)
	}
}

func TestOnlyCandidateIsLiveDisk(t *testing.T) {
	f := newFixture(t, fakeDisk{name: "sda", dev: "8:0", sectors: 60000000, parts: []string{"sda1"}})
	f.write(f.root.Path("/proc/self/mountinfo"), "30 25 8:1 / /run/initramfs/live ro - iso9660 /dev/sda1 ro\n")
	code, stderr := f.runPlan("#cloud-config\nautoinstall:\n  version: 1\n  ssh:\n    authorized-keys: [\"" + aliceKey + "\"]\n")
	if code != ExitInvalid || !strings.Contains(stderr, "no disk to install to") || !strings.Contains(stderr, "excluded: holds the live system") {
		t.Errorf("exit %d:\n%s", code, stderr)
	}
}

func TestLoginCheck(t *testing.T) {
	cases := []struct {
		name, userData string
		ok             bool
	}{
		{"nothing", "autoinstall:\n  version: 1\n", false},
		{"identity without password or key", "autoinstall:\n  version: 1\n  identity: {username: alice}\n", false},
		{"identity with password", "autoinstall:\n  version: 1\n  identity: {username: alice, password: \"" + aliceHash + "\"}\n", true},
		{"identity with key", "autoinstall:\n  version: 1\n  identity: {username: alice}\n  ssh:\n    authorized-keys: [\"" + aliceKey + "\"]\n", true},
		{"default user key", "autoinstall:\n  version: 1\n  ssh:\n    authorized-keys: [\"" + aliceKey + "\"]\n", true},
		{"default user password", "password: \"" + aliceHash + "\"\nautoinstall:\n  version: 1\n", true},
		{"root via chpasswd", "chpasswd:\n  users: [{name: root, password: \"" + aliceHash + "\"}]\nautoinstall:\n  version: 1\n", true},
		{"random password", "chpasswd:\n  users: [{name: root, type: RANDOM}]\nautoinstall:\n  version: 1\n", false},
		{"locked hash", "autoinstall:\n  version: 1\n  user-data:\n    users: [{name: bob, passwd: \"!" + aliceHash + "\"}]\n", false},
		{"user-data users", "autoinstall:\n  version: 1\n  user-data:\n    users: [{name: bob, ssh_authorized_keys: [\"" + aliceKey + "\"]}]\n", true},
		{"root key under disable_root", "disable_root: true\nusers: []\nssh_authorized_keys: [\"" + aliceKey + "\"]\nautoinstall:\n  version: 1\n", false},
		{"root key without disable_root", "disable_root: false\nusers: []\nssh_authorized_keys: [\"" + aliceKey + "\"]\nautoinstall:\n  version: 1\n", true},
		{"password for a user that isn't created", "users: []\npassword: \"" + aliceHash + "\"\nautoinstall:\n  version: 1\n", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			code, stderr := f.runPlan("#cloud-config\n" + c.userData)
			refused := strings.Contains(stderr, "nobody could log in")
			if c.ok && (code != ExitOK || refused) || !c.ok && (code != ExitInvalid || !refused) {
				t.Errorf("exit %d (want ok=%v):\n%s", code, c.ok, stderr)
			}
		})
	}
}

func TestUserDataConflicts(t *testing.T) {
	const keys = "  ssh:\n    authorized-keys: [\"" + aliceKey + "\"]\n"
	cases := []struct{ name, userData, want string }{
		{"top-level and autoinstall.user-data", "runcmd: [a]\nautoinstall:\n  version: 1\n  user-data:\n    runcmd: [b]\n" + keys,
			"autoinstall.user-data: runcmd is also set in the top-level user-data"},
		{"identity hostname and user-data", "hostname: other\nautoinstall:\n  version: 1\n  identity: {username: alice, hostname: web01}\n" + keys,
			"autoinstall.identity.hostname: hostname is also set in the top-level user-data"},
		{"identity and users", "autoinstall:\n  version: 1\n  identity: {username: alice}\n  user-data:\n    users: [default]\n" + keys,
			"autoinstall.identity: users is also set in autoinstall.user-data"},
		{"ssh keys without identity", "ssh_authorized_keys: [\"" + aliceKey + "\"]\nautoinstall:\n  version: 1\n" + keys,
			"autoinstall.ssh.authorized-keys: ssh_authorized_keys is also set in the top-level user-data"},
		{"allow-pw and ssh_pwauth", "ssh_pwauth: true\nautoinstall:\n  version: 1\n  ssh:\n    allow-pw: false\n    authorized-keys: [\"" + aliceKey + "\"]\n",
			"autoinstall.ssh.allow-pw: ssh_pwauth is also set in the top-level user-data"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			code, stderr := f.runPlan("#cloud-config\n" + c.userData)
			if code != ExitInvalid || !strings.Contains(stderr, c.want) {
				t.Errorf("exit %d, want stderr with %q:\n%s", code, c.want, stderr)
			}
		})
	}
}

func TestQuoting(t *testing.T) {
	f := newFixture(t)
	f.writeSeed("instance-id: \"iid-$HOME 'x' `id`\"\n", "")
	out := filepath.Join(t.TempDir(), "late.out")
	code, stderr := f.runPlan(`#cloud-config
autoinstall:
  version: 1
  identity:
    username: alice
    password: '` + aliceHash + `'
  late-commands:
    - [printf, "%s|\n", "it's \"quoted\" $HOME", "two\nlines\ttab", "back\\slash", ""]
    - |
      printf '%s|\n' "multi" >> "$OUT"
      printf '%s|\n' "line script" >> "$OUT"
    - printf '%s|\n' "$TARGET" >> "$OUT"
`)
	if code != ExitOK {
		t.Fatalf("exit %d:\n%s", code, stderr)
	}
	if got := f.sourcePlan()["INSTANCE_ID"]; got != "iid-$HOME 'x' `id`" {
		t.Errorf("INSTANCE_ID = %q", got)
	}
	lc := f.read("late-commands.sh")
	if n := strings.Count(lc, "\n"); n != 4+3 {
		t.Errorf("late-commands.sh has %d lines, want one per command:\n%s", n, lc)
	}
	// the first command prints to stdout; capture it via the script's output
	cmd := exec.Command("bash", filepath.Join(f.out, "late-commands.sh"))
	cmd.Env = append(os.Environ(), "OUT="+out, "TARGET=/target", "HOME=/home/test")
	stdout, err := cmd.Output()
	if err != nil {
		t.Fatalf("running late-commands.sh: %v\n%s", err, lc)
	}
	if want := "it's \"quoted\" $HOME|\ntwo\nlines\ttab|\nback\\slash|\n|\n"; string(stdout) != want {
		t.Errorf("array command printed %q, want %q", stdout, want)
	}
	b, _ := os.ReadFile(out)
	if want := "multi|\nline script|\n/target|\n"; string(b) != want {
		t.Errorf("string commands wrote %q, want %q", b, want)
	}
	// the password hash survives into user-data unchanged
	var doc struct {
		Users []map[string]any `yaml:"users"`
	}
	if err := yaml.Unmarshal([]byte(f.read("seed/user-data")), &doc); err != nil || len(doc.Users) != 1 || doc.Users[0]["passwd"] != aliceHash {
		t.Errorf("user-data passwd: %v, %+v", err, doc.Users)
	}
}

func TestLateCommandFailureStops(t *testing.T) {
	p := &Plan{LateCommands: []string{"sh -c 'exit 3'", "touch " + shellQuote(filepath.Join(t.TempDir(), "never"))}}
	script := filepath.Join(t.TempDir(), "late.sh")
	os.WriteFile(script, []byte(p.LateCommandsSH()), 0o700)
	err := exec.Command("bash", script).Run()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 3 {
		t.Fatalf("late-commands.sh: %v, want exit 3", err)
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[any]int64{"512M": 512, "2G": 2048, "2g": 2048, 0: 0, "0": 0, 1048576: 1, "1.5G": 1536, "100K": 1, "1GiB": 1024, "1T": 1 << 20} {
		if got, err := parseSize(in); err != nil || got != want {
			t.Errorf("parseSize(%v) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []any{"lots", "-1", "1P", true, "", 1.5} {
		if _, err := parseSize(bad); err == nil {
			t.Errorf("parseSize(%v) accepted", bad)
		}
	}
}

func TestFingerprint(t *testing.T) {
	if fp, err := fingerprint(aliceKey); err != nil || fp != aliceFP {
		t.Errorf("fingerprint = %q, %v; want %q", fp, err, aliceFP)
	}
	// authorized_keys options before the key are allowed
	if fp, err := fingerprint(`no-pty,from="10.0.0.0/8" ` + aliceKey); err != nil || fp != aliceFP {
		t.Errorf("with options: %q, %v", fp, err)
	}
	if _, err := fingerprint(aliceKey + "\nssh-rsa AAAA"); err == nil {
		t.Error("two lines accepted")
	}
}

func TestShellQuote(t *testing.T) {
	for _, s := range []string{"", "plain", "a b", "it's", `"$x"`, "a\nb", "\x01\x7f", "back\\slash'\n", "ünïcode"} {
		out, err := exec.Command("bash", "-c", "printf %s "+shellQuote(s)).Output()
		if err != nil || string(out) != s {
			t.Errorf("shellQuote(%q) = %s round-trips to %q, %v", s, shellQuote(s), out, err)
		}
		if strings.Contains(shellQuote(s), "\n") {
			t.Errorf("shellQuote(%q) spans lines", s)
		}
	}
}
