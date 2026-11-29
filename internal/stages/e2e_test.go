package stages_test

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/lunar-linux/lunar-cloud-init/internal/logx"
	"github.com/lunar-linux/lunar-cloud-init/internal/modules"
	"github.com/lunar-linux/lunar-cloud-init/internal/runner"
	"github.com/lunar-linux/lunar-cloud-init/internal/stages"
	"github.com/lunar-linux/lunar-cloud-init/internal/state"
	"github.com/lunar-linux/lunar-cloud-init/internal/sysroot"
)

var update = flag.Bool("update", false, "rewrite golden files")

const repo = "../.."

// fakeSystem is a temporary root that looks enough like a Lunar VM.
type fakeSystem struct {
	t      *testing.T
	root   *sysroot.Root
	run    *runner.Fake
	logBuf *bytes.Buffer
	uid    int
}

func newFakeSystem(t *testing.T) *fakeSystem {
	t.Helper()
	dir := t.TempDir()
	fsys := &fakeSystem{t: t, root: sysroot.New(dir), logBuf: &bytes.Buffer{}, uid: 1000}
	w := func(p, content string, mode fs.FileMode) {
		if err := fsys.root.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	w("/etc/passwd", "root:x:0:0:root:/root:/bin/bash\n", 0o644)
	w("/etc/group", "root:x:0:\nwheel:x:30:\nadm:x:4:\n", 0o644)
	w("/etc/shadow", "root:!:20000::::::\n", 0o600)
	w("/etc/ssh/sshd_config", "Include /etc/ssh/sshd_config.d/*.conf\n\n#Port 22\nPermitRootLogin prohibit-password\n", 0o644)
	cfg, err := os.ReadFile(filepath.Join(repo, "dist/etc/cloud/cloud.cfg"))
	if err != nil {
		t.Fatal(err)
	}
	w("/etc/cloud/cloud.cfg", string(cfg), 0o644)
	w("/proc/cmdline", "BOOT_IMAGE=/vmlinuz root=PARTUUID=x ro console=ttyS0\n", 0o444)
	w("/proc/uptime", "12.34 20.00\n", 0o444)
	// root filesystem: /dev/vda3 (253:3), ext4, already filling the disk
	w("/proc/self/mountinfo", "22 1 253:3 / / rw,relatime shared:1 - ext4 /dev/vda3 rw\n", 0o444)
	const disk = "/sys/devices/pci0000:00/virtio2/block/vda"
	w(disk+"/size", "20971520\n", 0o444)
	w(disk+"/vda3/partition", "3\n", 0o444)
	w(disk+"/vda3/start", "2101248\n", 0o444)
	w(disk+"/vda3/size", "18870239\n", 0o444)
	w(disk+"/vda1/partition", "1\n", 0o444)
	w(disk+"/vda1/start", "2048\n", 0o444)
	fsys.symlink("../../devices/pci0000:00/virtio2/block/vda/vda3", "/sys/dev/block/253:3")
	fsys.symlink("../../devices/pci0000:00/virtio2/block/vda/vda3", "/sys/class/block/vda3")
	fsys.symlink("../../devices/pci0000:00/virtio2/block/vda", "/sys/class/block/vda")
	// NIC with the MAC Proxmox reports for net0 in the fixtures
	w("/sys/class/net/ens18/address", "bc:24:11:ce:f3:bc\n", 0o444)
	w("/sys/class/net/ens18/type", "1\n", 0o444)
	w("/sys/class/net/ens18/ifindex", "2\n", 0o444)
	fsys.root.MkdirAll("/sys/class/net/ens18/device", 0o755)
	w("/sys/class/net/lo/type", "772\n", 0o444)
	w("/usr/share/zoneinfo/Europe/Stockholm", "TZif", 0o644)
	fsys.root.MkdirAll("/etc/systemd/system/sysinit.target.wants", 0o755)
	fsys.symlink("/usr/lib/systemd/system/systemd-resolved.service", "/etc/systemd/system/sysinit.target.wants/systemd-resolved.service")
	fsys.run = &runner.Fake{Hook: fsys.hook}
	return fsys
}

func (f *fakeSystem) symlink(target, p string) {
	if err := f.root.Symlink(target, p); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeSystem) seed(fixture string) {
	f.t.Helper()
	src := filepath.Join(repo, "testdata/proxmox", fixture)
	for _, n := range []string{"meta-data", "user-data", "network-config"} {
		b, err := os.ReadFile(filepath.Join(src, n))
		if err != nil {
			f.t.Fatal(err)
		}
		f.root.WriteFile("/var/lib/cloud/seed/nocloud/"+n, b, 0o644)
	}
}

// hook emulates the system tools the modules call.
func (f *fakeSystem) hook(c runner.Cmd) (runner.Result, error, bool) {
	args := c.Args
	if len(args) >= 2 && args[0] == "--root" {
		args = args[2:]
	}
	edit := func(file string, fn func(lines []string) []string) {
		b, _ := f.root.ReadFile(file)
		mode := fs.FileMode(0o644)
		if st, err := os.Stat(f.root.Path(file)); err == nil {
			mode = st.Mode().Perm()
		}
		lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
		f.root.WriteFile(file, []byte(strings.Join(fn(lines), "\n")+"\n"), mode)
	}
	setShadow := func(name string, fn func(old string) string) {
		edit("/etc/shadow", func(lines []string) []string {
			for i, l := range lines {
				p := strings.SplitN(l, ":", 3)
				if p[0] == name {
					lines[i] = p[0] + ":" + fn(p[1]) + ":" + p[2]
				}
			}
			return lines
		})
	}
	switch c.Name {
	case "groupadd":
		name := args[len(args)-1]
		f.root.AppendFile("/etc/group", []byte(fmt.Sprintf("%s:x:%d:\n", name, 2000+len(name))), 0o644)
	case "useradd":
		name := args[len(args)-1]
		gecos, shell, home := "", "/bin/sh", "/home/"+name
		for i := 0; i < len(args)-1; i++ {
			switch args[i] {
			case "-c":
				gecos = args[i+1]
			case "-s":
				shell = args[i+1]
			case "-d":
				home = args[i+1]
			}
		}
		f.uid++
		f.root.AppendFile("/etc/passwd", []byte(fmt.Sprintf("%s:x:%d:%d:%s:%s:%s\n", name, f.uid, f.uid, gecos, home, shell)), 0o644)
		f.root.AppendFile("/etc/shadow", []byte(name+":!:20000:0:99999:7:::\n"), 0o600)
		f.root.MkdirAll(home, 0o755)
	case "usermod":
		name := args[len(args)-1]
		switch {
		case len(args) >= 3 && args[0] == "-p":
			setShadow(name, func(string) string { return args[1] })
		case args[0] == "-L":
			setShadow(name, func(old string) string { return "!" + old })
		}
	case "chpasswd":
		line := strings.TrimSpace(string(c.Stdin))
		name, pw, _ := strings.Cut(line, ":")
		hashed := len(args) > 0 && args[0] == "-e"
		setShadow(name, func(string) string {
			if hashed {
				return pw
			}
			return "HASHED(" + pw + ")"
		})
	case "ssh-keygen":
		for i, a := range args {
			if a == "-f" {
				os.WriteFile(args[i+1], []byte("PRIVATE"), 0o600)
				os.WriteFile(args[i+1]+".pub", []byte("PUBLIC"), 0o644)
			}
		}
	case "sfdisk":
		if len(args) > 0 && args[0] == "--dump" {
			return runner.Result{Stdout: []byte("label: gpt\n")}, nil, true
		}
	}
	return runner.Result{}, nil, true
}

// boot runs all three stages and returns their exit codes.
func (f *fakeSystem) boot() []int {
	f.t.Helper()
	var codes []int
	for _, s := range []modules.Stage{modules.Local, modules.Network, modules.Final} {
		log := logx.New(f.logBuf)
		codes = append(codes, stages.Run(context.Background(), stages.Options{
			Root: f.root, Runner: f.run, Log: log, Version: "test",
			Chown: func(string, int, int) error { return nil },
		}, s))
	}
	return codes
}

// snapshot renders the interesting state of the root for golden comparison.
func (f *fakeSystem) snapshot(codes []int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "== exit codes %v\n", codes)
	b.WriteString("== commands\n")
	for _, c := range f.run.Commands() {
		b.WriteString(strings.ReplaceAll(c, f.root.Dir, "$ROOT") + "\n")
	}
	st := state.State{Root: f.root}.ReadStatus()
	b.WriteString("== warnings\n")
	for _, k := range state.AllStages {
		for _, w := range st.V1.Stages[k].RecoverableErrors["WARNING"] {
			fmt.Fprintf(&b, "%s: %s\n", k, w)
		}
		for _, e := range st.V1.Stages[k].Errors {
			fmt.Fprintf(&b, "%s: ERROR %s\n", k, e)
		}
	}
	var files []string
	filepath.WalkDir(f.root.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel := "/" + strings.TrimPrefix(strings.TrimPrefix(p, f.root.Dir), "/")
		for _, skip := range []string{"/proc", "/sys", "/var", "/run", "/usr", "/etc/cloud"} {
			if rel == skip || strings.HasPrefix(rel, skip+"/") {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}
		if !d.IsDir() {
			files = append(files, rel)
		}
		return nil
	})
	sort.Strings(files)
	for _, p := range files {
		info, _ := os.Lstat(f.root.Path(p))
		if info.Mode()&fs.ModeSymlink != 0 {
			target, _ := os.Readlink(f.root.Path(p))
			fmt.Fprintf(&b, "== link %s -> %s\n", p, target)
			continue
		}
		content, _ := f.root.ReadFile(p)
		fmt.Fprintf(&b, "== file %s (%#o)\n%s", p, info.Mode().Perm(), content)
		if len(content) > 0 && content[len(content)-1] != '\n' {
			b.WriteString("\n")
		}
	}
	return b.String()
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	p := filepath.Join(repo, "testdata/golden", name+".txt")
	if *update {
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("missing golden file (run go test ./... -update): %v", err)
	}
	if string(want) != got {
		t.Errorf("%s differs from golden file %s (run with -update to accept)\n--- got ---\n%s", name, p, got)
	}
}

func TestProxmoxFixtures(t *testing.T) {
	cases, err := os.ReadDir(filepath.Join(repo, "testdata/proxmox"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if !c.IsDir() {
			continue
		}
		t.Run(c.Name(), func(t *testing.T) {
			f := newFakeSystem(t)
			f.seed(c.Name())
			codes := f.boot()
			golden(t, "proxmox-"+c.Name(), f.snapshot(codes))
		})
	}
}

func TestSecondBootIsIdempotent(t *testing.T) {
	f := newFakeSystem(t)
	f.seed("dualstack")
	f.boot()
	f.run.Calls = nil
	codes := f.boot()
	got := f.run.Commands()
	// resize2fs is cheap and runs every boot (as upstream); nothing else may
	want := []string{"resize2fs /dev/vda3"}
	if fmt.Sprint(got) != fmt.Sprint(want) || fmt.Sprint(codes) != "[0 0 0]" {
		t.Fatalf("second boot: codes %v, commands %q, want %q", codes, got, want)
	}
}

func TestNewInstanceRegeneratesHostKeys(t *testing.T) {
	f := newFakeSystem(t)
	f.seed("dhcp-user-keys")
	f.boot()
	f.root.WriteFile("/etc/ssh/ssh_host_rsa_key", []byte("OLD"), 0o600)
	f.root.WriteFile("/var/lib/cloud/seed/nocloud/meta-data", []byte("instance-id: changed-in-proxmox\n"), 0o644)
	f.run.Calls = nil
	f.boot()
	if b, _ := f.root.ReadFile("/etc/ssh/ssh_host_rsa_key"); string(b) != "PRIVATE" {
		t.Fatalf("host key not regenerated on a new instance: %q", b)
	}
	for _, c := range f.run.Commands() {
		if strings.HasPrefix(c, "useradd") {
			t.Fatalf("existing user re-created: %s", c)
		}
	}
	if prev := (state.State{Root: f.root}).PreviousInstanceID(); prev == "" || prev == "changed-in-proxmox" {
		t.Fatalf("previous-instance-id = %q", prev)
	}
}

func TestNoSeedStaysInactive(t *testing.T) {
	f := newFakeSystem(t)
	codes := f.boot()
	if fmt.Sprint(codes) != "[0 0 0]" {
		t.Fatalf("codes %v", codes)
	}
	if len(f.run.Calls) != 0 {
		t.Fatalf("commands run without a seed: %q", f.run.Commands())
	}
	if f.root.Exists("/etc/hostname") || f.root.Exists(state.EnabledFile) {
		t.Fatal("files written without a seed")
	}
	if st := (state.State{Root: f.root}).ReadStatus(); !st.V1.Disabled {
		t.Fatal("status not marked disabled")
	}
}

func TestPasswordsNeverLogged(t *testing.T) {
	f := newFakeSystem(t)
	f.seed("password-only")
	f.boot()
	ud, _ := os.ReadFile(filepath.Join(repo, "testdata/proxmox/password-only/user-data"))
	var hash string
	for _, l := range strings.Split(string(ud), "\n") {
		if strings.HasPrefix(l, "password: ") {
			hash = strings.TrimPrefix(l, "password: ")
		}
	}
	if hash == "" {
		t.Fatal("fixture has no password")
	}
	if strings.Contains(f.logBuf.String(), hash) {
		t.Fatal("password hash appears in the log")
	}
	if strings.Contains(strings.Join(f.run.Commands(), "\n"), hash) {
		t.Fatal("password hash recorded in command lines")
	}
}

func TestUnknownKeysAndSnippet(t *testing.T) {
	f := newFakeSystem(t)
	f.root.WriteFile("/var/lib/cloud/seed/nocloud/meta-data", []byte("instance-id: snippet-1\nlocal-hostname: snippet\n"), 0o644)
	f.root.WriteFile("/var/lib/cloud/seed/nocloud/user-data", []byte(`#cloud-config
hostname: web01
fqdn: web01.example.com
timezone: Europe/Stockholm
users:
  - default
  - name: deploy
    gecos: Deploy user
    groups: [wheel, docker]
    shell: /bin/bash
    sudo: "ALL=(ALL) NOPASSWD:/usr/bin/systemctl"
    ssh_authorized_keys:
      - ssh-ed25519 AAAAdeploy deploy@ci
write_files:
  - path: /etc/motd
    content: hello
    permissions: '0600'
  - path: /etc/app.conf
    encoding: b64
    content: a2V5PXZhbHVlCg==
  - path: /etc/late.conf
    content: late
    defer: true
runcmd:
  - echo hi
  - [touch, "/tmp/a file"]
packages: [htop]
apt: {}
`), 0o644)
	codes := f.boot()
	golden(t, "snippet-unknown-keys", f.snapshot(codes))
}

func TestCidataLabelDevice(t *testing.T) {
	f := newFakeSystem(t)
	f.root.WriteFile("/dev/disk/by-label/cidata", nil, 0o644) // stands in for the udev link
	fixture := filepath.Join(repo, "testdata/proxmox/static4")
	f.run.Hook = func(c runner.Cmd) (runner.Result, error, bool) {
		if c.Name == "mount" {
			mnt := c.Args[len(c.Args)-1]
			for _, n := range []string{"meta-data", "user-data", "network-config"} {
				b, _ := os.ReadFile(filepath.Join(fixture, n))
				os.WriteFile(filepath.Join(mnt, n), b, 0o644)
			}
			return runner.Result{}, nil, true
		}
		if c.Name == "umount" {
			entries, _ := os.ReadDir(c.Args[0])
			for _, e := range entries {
				os.Remove(filepath.Join(c.Args[0], e.Name()))
			}
			return runner.Result{}, nil, true
		}
		return f.hook(c)
	}
	codes := f.boot()
	if fmt.Sprint(codes) != "[0 0 0]" {
		t.Fatalf("codes %v\n%s", codes, f.logBuf)
	}
	b, err := f.root.ReadFile("/etc/systemd/network/10-cloud-init-eth0.network")
	if err != nil || !strings.Contains(string(b), "Address=192.168.210.50/24") {
		t.Fatalf("network file from cidata device: %q, %v", b, err)
	}
	if src := f.root.ReadString(state.EnabledFile); !strings.Contains(src, "/dev/disk/by-label/cidata") {
		t.Fatalf("datasource source %q", src)
	}
}

func TestSSHPwauthWithoutInclude(t *testing.T) {
	f := newFakeSystem(t)
	// an sshd_config kept from before openssh shipped the Include line
	f.root.WriteFile("/etc/ssh/sshd_config", []byte("#Port 22\nPermitRootLogin yes\n#PasswordAuthentication yes\nMatch User anoncvs\n\tPasswordAuthentication yes\n"), 0o600)
	f.seed("dhcp-user-keys")
	codes := f.boot()
	got, _ := f.root.ReadFile("/etc/ssh/sshd_config")
	want := "#Port 22\nPermitRootLogin yes\nPasswordAuthentication no\nMatch User anoncvs\n\tPasswordAuthentication yes\n"
	if string(got) != want {
		t.Fatalf("sshd_config:\n%s\nwant:\n%s", got, want)
	}
	if st, _ := os.Stat(f.root.Path("/etc/ssh/sshd_config")); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode changed to %v", st.Mode().Perm())
	}
	if f.root.Exists("/etc/ssh/sshd_config.d/50-cloud-init.conf") {
		t.Fatal("drop-in written although sshd_config has no Include")
	}
	if fmt.Sprint(codes) != "[0 0 0]" || len((state.State{Root: f.root}).ReadStatus().V1.Stages[state.StageNetwork].RecoverableErrors) != 0 {
		t.Fatalf("codes %v or warnings recorded", codes)
	}
}

func TestGrowpartGrowsLastPartition(t *testing.T) {
	f := newFakeSystem(t)
	f.root.WriteFile("/sys/devices/pci0000:00/virtio2/block/vda/size", []byte("41943040\n"), 0o444) // disk doubled
	f.seed("dhcp-user-keys")
	f.boot()
	cmds := strings.Join(f.run.Commands(), "\n")
	for _, want := range []string{
		"sfdisk --dump /dev/vda",
		"sfdisk --relocate gpt-bak-std /dev/vda",
		"sfdisk --no-reread --no-tell-kernel -N 3 /dev/vda <<< , +",
		"partx --update --nr 3 /dev/vda",
		"resize2fs /dev/vda3",
	} {
		if !strings.Contains(cmds, want) {
			t.Errorf("missing command %q in:\n%s", want, cmds)
		}
	}
}
