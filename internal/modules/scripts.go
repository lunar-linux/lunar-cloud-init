package modules

import (
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/lunar-linux/lunar-cloud-init/internal/config"
	"github.com/lunar-linux/lunar-cloud-init/internal/runner"
	"github.com/lunar-linux/lunar-cloud-init/internal/state"
)

// buildScript turns a bootcmd/runcmd list into a shell script: strings are
// used as-is, lists are shell-quoted argv.
func buildScript(entries []any) (string, error) {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	for i, e := range entries {
		switch x := e.(type) {
		case string:
			b.WriteString(x + "\n")
		case []any:
			var parts []string
			for _, a := range x {
				s, ok := config.AsString(a)
				if !ok {
					return "", fmt.Errorf("entry %d: arguments must be scalars", i)
				}
				parts = append(parts, shellQuote(s))
			}
			b.WriteString(strings.Join(parts, " ") + "\n")
		default:
			return "", fmt.Errorf("entry %d: expected a string or a list", i)
		}
	}
	return b.String(), nil
}

// runScriptList writes the list under the instance's scripts directory and
// runs it with /bin/sh.
func runScriptList(c *Context, key string) error {
	entries := c.Cfg.List(key)
	if len(entries) == 0 {
		if v, ok := c.Cfg.Get(key); ok && v != nil {
			return fmt.Errorf("%s must be a list", key)
		}
		return nil
	}
	script, err := buildScript(entries)
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	p := path.Join(state.InstanceDir(c.IID), "scripts", key)
	if err := c.Root.WriteFile(p, []byte(script), 0o700); err != nil {
		return err
	}
	if !c.Root.IsHost() {
		c.Log.Infof("%s: written to %s (not run outside the host root)", key, p)
		return nil
	}
	if _, err := c.Exec(runner.Cmd{Name: "/bin/sh", Args: []string{p}}); err != nil {
		return fmt.Errorf("%s failed: %w", key, err)
	}
	return nil
}

func runBootcmd(c *Context) error { return runScriptList(c, "bootcmd") }
func runRuncmd(c *Context) error  { return runScriptList(c, "runcmd") }

func runScriptsUser(c *Context) error {
	if c.UserData.Kind != config.KindScript {
		return nil
	}
	p := path.Join(state.InstanceDir(c.IID), "scripts", "part-001")
	if err := c.Root.WriteFile(p, c.UserData.Raw, 0o700); err != nil {
		return err
	}
	if !c.Root.IsHost() {
		return nil
	}
	if _, err := c.Exec(runner.Cmd{Name: p}); err != nil {
		return fmt.Errorf("user-data script failed: %w", err)
	}
	return nil
}

func runPackageUpgrade(c *Context) error {
	if !c.Cfg.Bool(false, "package_upgrade") && !c.Cfg.Bool(false, "package_update") {
		return nil
	}
	if !c.Cfg.Bool(false, "lunar", "allow_package_upgrade") {
		c.Notice("package_upgrade requested but skipped: it would rebuild every module from source. Enable with 'lunar: {allow_package_upgrade: true}' in /etc/cloud/cloud.cfg.d/")
		return nil
	}
	if !c.Root.IsHost() {
		return nil
	}
	_, err := c.Exec(runner.Cmd{Name: "systemd-run", Args: []string{
		"--unit=cloud-init-lunar-update", "--no-block", "--collect",
		"/bin/sh", "-c", "lin moonbase && lunar update",
	}})
	if err == nil {
		c.Notice("package upgrade started in the background (journalctl -u cloud-init-lunar-update)")
	}
	return err
}

// runFinalMessage prints the SSH host key fingerprints and marks the boot
// as finished; the stage prints the summary line.
func runFinalMessage(c *Context) error {
	if c.Root.IsHost() {
		pubs, _ := c.Root.Glob("/etc/ssh/ssh_host_*_key.pub")
		if len(pubs) > 0 {
			c.Log.Consolef("-----BEGIN SSH HOST KEY FINGERPRINTS-----")
			for _, p := range pubs {
				res, err := c.Run.Run(c.Ctx, runner.Cmd{Name: "ssh-keygen", Args: []string{"-l", "-f", p}})
				if err == nil {
					c.Log.Consolef("%s", strings.TrimSpace(string(res.Stdout)))
				}
			}
			c.Log.Consolef("-----END SSH HOST KEY FINGERPRINTS-----")
		}
	}
	finished := fmt.Sprintf("%s\n%s\n", time.Now().UTC().Format(time.RFC3339), c.Version)
	return c.Root.WriteFile(path.Join(state.InstanceDir(c.IID), "boot-finished"), []byte(finished), 0o644)
}
