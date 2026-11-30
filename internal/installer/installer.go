// Package installer implements "cloud-init installer-plan": it validates a
// seed's autoinstall: section, picks the install disk and writes a plan the
// Lunar installer (lunar-autoinstall) can source.
package installer

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/lunar-linux/lunar-cloud-init/internal/config"
	"github.com/lunar-linux/lunar-cloud-init/internal/datasource"
	"github.com/lunar-linux/lunar-cloud-init/internal/logx"
	"github.com/lunar-linux/lunar-cloud-init/internal/modules"
	"github.com/lunar-linux/lunar-cloud-init/internal/runner"
	"github.com/lunar-linux/lunar-cloud-init/internal/sysroot"
)

// Exit codes of installer-plan.
const (
	ExitOK      = 0 // plan written
	ExitInvalid = 1 // invalid seed or invocation; nothing written
	ExitNoPlan  = 2 // no seed, or a seed without autoinstall:
)

// PlanVersion is the plan.sh format version.
const PlanVersion = 1

// Defaults written to plan.sh when the seed doesn't set them; the same as
// the cloud image.
const (
	DefaultKeymap   = "us"
	DefaultLocale   = "en_US.UTF-8"
	DefaultTimezone = "UTC"
)

// Options configures a plan run.
type Options struct {
	Root   *sysroot.Root // the live system (cmdline, cloud.cfg, zoneinfo, udev, mounts)
	Runner runner.Runner // localectl, mount
	Out    string        // output directory
	// SeedDir reads the seed from this host directory instead of detecting it.
	SeedDir string
	// Sys is the host path of sysfs (default: /sys inside Root).
	Sys string
	// CmdlineFile is the host path of the kernel command line (default:
	// /proc/cmdline inside Root).
	CmdlineFile string
	Version     string
	Stderr      io.Writer
}

// Plan is a validated install plan.
type Plan struct {
	Seed            *datasource.Seed
	Disk            Disk
	SwapMB          int64
	Keymap          string
	Locale          string
	Timezone        string
	SSHD            bool
	AllowPW         *bool
	Shutdown        string
	CPU             string
	LateCommands    []string
	UserData        config.Config
	Users           []modules.PlannedUser
	Hostname        string
	ConsoleArgs     []string
	AutoinstallFlag bool
}

// Run is the installer-plan command.
func Run(ctx context.Context, o Options) int {
	if o.Stderr == nil {
		o.Stderr = os.Stderr
	}
	if o.Sys == "" {
		o.Sys = o.Root.Path("/sys")
	}
	if o.CmdlineFile == "" {
		o.CmdlineFile = o.Root.Path(datasource.CmdlineFile)
	}
	cmdlineBytes, err := os.ReadFile(o.CmdlineFile)
	if err != nil {
		fmt.Fprintf(o.Stderr, "installer-plan: reading the kernel command line: %v\n", err)
		return ExitInvalid
	}
	cmdline := strings.TrimSpace(string(cmdlineBytes))

	log := logx.New()
	log.SetConsole(o.Stderr)
	var seed *datasource.Seed
	if o.SeedDir != "" {
		seed, err = datasource.ReadDir(o.SeedDir, "NoCloud [seed="+o.SeedDir+"]")
	} else {
		d := &datasource.Detector{Root: o.Root, Runner: o.Runner, Log: log, Cmdline: cmdline}
		seed, err = d.Detect(ctx)
	}
	if err != nil {
		fmt.Fprintf(o.Stderr, "installer-plan: reading the seed: %v\n", err)
		return ExitInvalid
	}
	if seed == nil {
		fmt.Fprintln(o.Stderr, "installer-plan: no NoCloud seed found")
		return ExitNoPlan
	}
	ud, err := config.ParseUserData(seed.UserData)
	if err != nil {
		fmt.Fprintf(o.Stderr, "installer-plan: %s: %v\n", seed.Source, err)
		return ExitInvalid
	}
	if ud.Kind != config.KindCloudConfig || !ud.Config.Has("autoinstall") {
		fmt.Fprintf(o.Stderr, "installer-plan: %s has no autoinstall: section\n", seed.Source)
		return ExitNoPlan
	}

	p, errs := build(ctx, o, seed, ud.Config, cmdline)
	if len(errs) > 0 {
		fmt.Fprintf(o.Stderr, "installer-plan: the autoinstall seed (%s) is invalid; nothing was written:\n", seed.Source)
		for _, e := range errs {
			fmt.Fprintf(o.Stderr, "  - %s\n", strings.ReplaceAll(e, "\n", "\n    "))
		}
		return ExitInvalid
	}
	if err := write(o, p); err != nil {
		fmt.Fprintf(o.Stderr, "installer-plan: writing the plan: %v\n", err)
		return ExitInvalid
	}
	fmt.Fprintf(o.Stderr, "installer-plan: plan for %s written to %s\n", p.Disk.Path(), o.Out)
	return ExitOK
}

// build validates everything and returns the plan or every error found.
func build(ctx context.Context, o Options, seed *datasource.Seed, top config.Config, cmdline string) (*Plan, []string) {
	var e errList
	ai := parseAutoinstall(&e, top["autoinstall"])
	if ai == nil {
		return nil, e
	}
	p := &Plan{
		Seed: seed, SwapMB: ai.SwapMB, Keymap: ai.Keymap, Locale: ai.Locale,
		Timezone: ai.Timezone, SSHD: ai.SSHD, AllowPW: ai.AllowPW, Shutdown: ai.Shutdown,
		CPU: ai.CPU, LateCommands: ai.LateCommands,
	}
	for _, f := range strings.Fields(cmdline) {
		switch {
		case strings.HasPrefix(f, "console="):
			p.ConsoleArgs = append(p.ConsoleArgs, f)
		case f == "autoinstall":
			p.AutoinstallFlag = true
		}
	}

	if p.Keymap != "" {
		checkListed(ctx, &e, o.Runner, "autoinstall.keyboard.layout", p.Keymap, "list-keymaps",
			"unknown console keymap %q; use a name from `localectl list-keymaps` such as sv-latin1 or de-latin1 (XKB layout names such as se are not console keymaps)")
	} else {
		p.Keymap = DefaultKeymap
	}
	if p.Locale != "" {
		checkListed(ctx, &e, o.Runner, "autoinstall.locale", p.Locale, "list-locales",
			"unknown locale %q; use a name from `localectl list-locales` such as en_US.UTF-8")
	} else {
		p.Locale = DefaultLocale
	}
	if p.Timezone != "" {
		if !validTimezone(o.Root.Path("/usr/share/zoneinfo"), p.Timezone) {
			e.add("autoinstall.timezone", "unknown time zone %q (no such file under /usr/share/zoneinfo)", p.Timezone)
		}
	} else {
		p.Timezone = DefaultTimezone
	}

	// disk
	sc := diskScanner{Sys: o.Sys, Root: o.Root}
	exclude := map[string]string{}
	if d := sc.liveDisk(); d != "" {
		exclude[d] = "holds the live system"
	}
	if d := sc.deviceDisk(seed.Device); d != "" {
		exclude[d] = "holds the seed"
	}
	if disks, err := sc.Disks(exclude); err != nil {
		e.add("autoinstall.storage", "%v", err)
	} else if d, err := chooseDisk(disks, ai.Match); err != nil {
		e.add("autoinstall.storage", "%v", err)
	} else {
		p.Disk = d
	}

	// the installed system's user-data and the login check (M4-8)
	p.UserData = targetUserData(&e, top, ai)
	sys, err := config.LoadSystem(o.Root)
	if err != nil {
		e.add("/etc/cloud/cloud.cfg", "%v", err)
		sys = config.Config{}
	}
	cfg := config.Merge(sys, p.UserData)
	users, err := modules.PlannedUsers(cfg)
	if err != nil {
		e.add("user-data", "%v", err)
	} else {
		p.Users = users
		login := false
		for _, u := range users {
			login = login || u.CanLogIn()
		}
		if !login {
			e.add("autoinstall", "nobody could log in to the installed system: give a user (or root) a password or an SSH key, e.g. with identity.password or ssh.authorized-keys")
		}
	}
	p.Hostname, _ = cfg.String("hostname")
	if p.Hostname == "" {
		p.Hostname = seed.LocalHostname
	}

	if strings.IndexFunc(seed.InstanceID, isControl) >= 0 {
		e.add("meta-data", "instance-id contains control characters")
	}
	if len(e) > 0 {
		return nil, e
	}
	return p, nil
}

// checkListed checks value against the output of "localectl <cmd>".
func checkListed(ctx context.Context, e *errList, r runner.Runner, path, value, cmd, msg string) {
	res, err := r.Run(ctx, runner.Cmd{Name: "localectl", Args: []string{cmd, "--no-pager"}})
	if err != nil {
		e.add(path, "cannot check %q: localectl %s: %v", value, cmd, err)
		return
	}
	for _, l := range strings.Split(string(res.Stdout), "\n") {
		if strings.TrimSpace(l) == value {
			return
		}
	}
	e.add(path, msg, value)
}

// PlanSH renders plan.sh.
func (p *Plan) PlanSH(version string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Generated by cloud-init installer-plan (lunar-cloud-init %s). Do not edit.\n", version)
	kv := func(k, v string) {
		fmt.Fprintf(&b, "%s='%s'\n", k, strings.ReplaceAll(v, "'", `'\''`))
	}
	flag := "0"
	if p.AutoinstallFlag {
		flag = "1"
	}
	kv("PLAN_VERSION", strconv.Itoa(PlanVersion))
	kv("INSTANCE_ID", p.Seed.InstanceID)
	kv("AUTOINSTALL_FLAG", flag)
	kv("DISK", p.Disk.Path())
	kv("SWAP_SIZE_MB", strconv.FormatInt(p.SwapMB, 10))
	kv("KEYMAP", p.Keymap)
	kv("ILANG", p.Locale)
	kv("TZ", p.Timezone)
	kv("SSHD", strconv.FormatBool(p.SSHD))
	kv("SHUTDOWN", p.Shutdown)
	kv("CPU", p.CPU)
	kv("CONSOLE_ARGS", strings.Join(p.ConsoleArgs, " "))
	return b.String()
}

// LateCommandsSH renders late-commands.sh.
func (p *Plan) LateCommandsSH() string {
	var b strings.Builder
	b.WriteString("#!/bin/bash\n")
	b.WriteString("# autoinstall late-commands, one per line (generated by cloud-init installer-plan).\n")
	b.WriteString("# Runs with TARGET=/target; the first command that fails stops the install.\n")
	b.WriteString("set -e\n")
	for _, c := range p.LateCommands {
		b.WriteString(c + "\n")
	}
	return b.String()
}

// UserDataYAML renders seed/user-data.
func (p *Plan) UserDataYAML() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString("#cloud-config\n")
	if len(p.UserData) == 0 {
		return buf.Bytes(), nil
	}
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(map[string]any(p.UserData)); err != nil {
		return nil, err
	}
	return buf.Bytes(), enc.Close()
}

// Summary renders summary.txt.
func (p *Plan) Summary() string {
	var b strings.Builder
	row := func(k, format string, args ...any) {
		fmt.Fprintf(&b, "%-14s %s\n", k+":", fmt.Sprintf(format, args...))
	}
	b.WriteString("Lunar automated install\n\n")
	row("Seed", "%s, instance-id %s", p.Seed.Source, p.Seed.InstanceID)
	row("Disk", "%s  -- EVERYTHING ON IT WILL BE ERASED", p.Disk.String())
	swap := "no swap"
	if p.SwapMB > 0 {
		swap = fmt.Sprintf("%d MiB swapfile", p.SwapMB)
	}
	row("Layout", "1 MiB BIOS boot, 1 GiB ESP on /boot, ext4 root on the rest; %s", swap)
	row("Keyboard", "%s", p.Keymap)
	row("Locale", "%s", p.Locale)
	row("Timezone", "%s", p.Timezone)
	host := p.Hostname
	if host == "" {
		host = "(not set)"
	}
	row("Hostname", "%s", host)
	if len(p.Users) == 0 {
		row("Users", "(none)")
	}
	for i, u := range p.Users {
		k := ""
		if i == 0 {
			k = "Users:"
		}
		var how []string
		if u.Password {
			how = append(how, "password")
		}
		if len(u.Keys) == 1 {
			how = append(how, "1 SSH key")
		} else if len(u.Keys) > 1 {
			how = append(how, fmt.Sprintf("%d SSH keys", len(u.Keys)))
		}
		if len(how) == 0 {
			how = append(how, "no login")
		}
		name := u.Name
		if u.IsDefault {
			name += " (default user)"
		}
		fmt.Fprintf(&b, "%-14s %s: %s\n", k, name, strings.Join(how, ", "))
		for _, key := range u.Keys {
			fp, err := fingerprint(key)
			if err != nil {
				fp = "unreadable key: " + err.Error()
			}
			fmt.Fprintf(&b, "%-14s   %s\n", "", fp)
		}
	}
	ssh := "disabled"
	if p.SSHD {
		ssh = "enabled"
		switch {
		case p.AllowPW == nil:
		case *p.AllowPW:
			ssh += ", password logins allowed"
		default:
			ssh += ", key logins only"
		}
	}
	row("SSH server", "%s", ssh)
	row("CPU", "%s", map[string]string{"generic": "generic (x86-64-v2)", "native": "native (this machine only)"}[p.CPU])
	row("Late commands", "%d", len(p.LateCommands))
	row("Afterwards", "%s", p.Shutdown)
	return b.String()
}

// write writes the plan files into o.Out.
func write(o Options, p *Plan) error {
	ud, err := p.UserDataYAML()
	if err != nil {
		return fmt.Errorf("seed/user-data: %w", err)
	}
	dir, err := filepath.Abs(o.Out)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dir, "seed"), 0o700); err != nil {
		return err
	}
	host := sysroot.New("/")
	files := []struct {
		name string
		data []byte
		mode os.FileMode
	}{
		{"seed/meta-data", p.Seed.MetaDataRaw, 0o644},
		{"seed/network-config", p.Seed.NetworkConfig, 0o644},
		{"seed/user-data", ud, 0o600},
		{"late-commands.sh", []byte(p.LateCommandsSH()), 0o700},
		{"summary.txt", []byte(p.Summary()), 0o644},
		{"plan.sh", []byte(p.PlanSH(o.Version)), 0o644}, // last: its presence means the plan is complete
	}
	for _, f := range files {
		path := filepath.Join(dir, f.name)
		if f.data == nil {
			if err := host.Remove(path); err != nil {
				return err
			}
			continue
		}
		if err := host.WriteFile(path, f.data, f.mode); err != nil {
			return err
		}
	}
	return nil
}
