package modules

import (
	"fmt"
	"strings"

	"github.com/lunar-linux/lunar-cloud-init/internal/config"
	"github.com/lunar-linux/lunar-cloud-init/internal/runner"
)

const defaultDisableRootOpts = `no-port-forwarding,no-agent-forwarding,no-X11-forwarding,command="echo 'Please login as the user \"$USER\" rather than the user \"$DISABLE_USER\".';echo;sleep 10;exit 142"`

var validKeyTypes = map[string]bool{"rsa": true, "ecdsa": true, "ed25519": true}

func runSSH(c *Context) error {
	if c.NewInstance && c.Cfg.Bool(true, "ssh_deletekeys") {
		keys, _ := c.Root.Glob("/etc/ssh/ssh_host_*key*")
		for _, k := range keys {
			if err := c.Root.Remove(k); err != nil {
				return err
			}
		}
		if len(keys) > 0 {
			c.Log.Infof("removed %d old SSH host key file(s)", len(keys))
		}
	}
	types := []string{"rsa", "ecdsa", "ed25519"}
	if v, ok := c.Cfg.Get("ssh_genkeytypes"); ok {
		types = config.AsStringList(v, true)
	}
	for _, t := range types {
		if !validKeyTypes[t] {
			c.Log.Warnf("ssh_genkeytypes: unsupported key type %q", t)
			continue
		}
		file := "/etc/ssh/ssh_host_" + t + "_key"
		if c.Root.Exists(file) {
			continue
		}
		if err := c.Root.MkdirAll("/etc/ssh", 0o755); err != nil {
			return err
		}
		if _, err := c.Exec(runner.Cmd{Name: "ssh-keygen", Args: []string{"-q", "-t", t, "-N", "", "-C", "", "-f", c.Root.Path(file)}}); err != nil {
			return err
		}
	}

	keys := config.AsStringList(c.Cfg["ssh_authorized_keys"], false)
	if len(keys) == 0 {
		return nil
	}
	def := DefaultUserName(c.Cfg)
	if def != "" && def != "root" {
		if _, ok := lookupUser(c.Root, def); ok {
			if err := addAuthorizedKeys(c, def, keys, ""); err != nil {
				return err
			}
		} else {
			c.Log.Warnf("ssh_authorized_keys: default user %s does not exist", def)
		}
	}
	if def == "root" || !c.Cfg.Bool(true, "disable_root") {
		return addAuthorizedKeys(c, "root", keys, "")
	}
	opts, ok := c.Cfg.String("disable_root_opts")
	if !ok {
		opts = defaultDisableRootOpts
	}
	user := def
	if user == "" {
		user = "NONE"
	}
	opts = strings.NewReplacer("$USER", user, "$DISABLE_USER", "root").Replace(opts)
	if err := addAuthorizedKeys(c, "root", keys, opts); err != nil {
		return fmt.Errorf("root authorized_keys: %w", err)
	}
	return nil
}
