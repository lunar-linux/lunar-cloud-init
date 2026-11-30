// Package modules implements the cloud-config modules and the registry of
// supported top-level keys.
package modules

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/lunar-linux/lunar-cloud-init/internal/config"
	"github.com/lunar-linux/lunar-cloud-init/internal/datasource"
	"github.com/lunar-linux/lunar-cloud-init/internal/logx"
	"github.com/lunar-linux/lunar-cloud-init/internal/runner"
	"github.com/lunar-linux/lunar-cloud-init/internal/state"
	"github.com/lunar-linux/lunar-cloud-init/internal/sysroot"
)

// Stage is a boot stage.
type Stage int

const (
	Local Stage = iota
	Network
	Final
)

func (s Stage) String() string {
	return [...]string{"local", "network", "final"}[s]
}

// Context is everything a module needs.
type Context struct {
	Ctx         context.Context
	Root        *sysroot.Root
	Run         runner.Runner
	Log         *logx.Logger
	Cfg         config.Config // merged system config + user-data
	UserData    config.UserData
	Seed        *datasource.Seed
	State       state.State
	IID         string
	NewInstance bool
	Version     string
	// Chown changes ownership of a host path; tests replace it.
	Chown func(path string, uid, gid int) error
	// Notices are informational lines for the console summary (e.g. skipped
	// package upgrades) that are not errors.
	Notices []string
}

// Exec runs a command, logging it and appending its output to
// cloud-init-output.log.
func (c *Context) Exec(cmd runner.Cmd) (runner.Result, error) {
	c.Log.Infof("running: %s", cmd.String())
	res, err := c.Run.Run(c.Ctx, cmd)
	out := c.Log.Output()
	if len(res.Stdout) > 0 {
		out.Write(res.Stdout)
	}
	if len(res.Stderr) > 0 {
		out.Write(res.Stderr)
	}
	return res, err
}

// ShadowArgs prefixes args with --root when operating on an image root.
func (c *Context) ShadowArgs(args ...string) []string {
	if c.Root.IsHost() {
		return args
	}
	return append([]string{"--root", c.Root.Dir}, args...)
}

// Notice records an informational summary line.
func (c *Context) Notice(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	c.Log.Infof("%s", msg)
	c.Notices = append(c.Notices, msg)
}

// Module is one unit of work.
type Module struct {
	Name  string
	Stage Stage
	Freq  state.Frequency
	// Keys are the top-level cloud-config keys this module consumes.
	Keys []string
	Run  func(c *Context) error
}

// All lists the modules in execution order.
var All = []Module{
	{Name: "network", Stage: Local, Freq: state.PerAlways, Keys: []string{"network"}, Run: runNetwork},
	{Name: "growpart", Stage: Local, Freq: state.PerAlways, Keys: []string{"growpart"}, Run: runGrowpart},
	{Name: "resizefs", Stage: Local, Freq: state.PerAlways, Keys: []string{"resize_rootfs"}, Run: runResizefs},
	{Name: "set_hostname", Stage: Local, Freq: state.PerInstance, Keys: []string{"hostname", "fqdn", "preserve_hostname", "prefer_fqdn_over_hostname"}, Run: runSetHostname},
	{Name: "update_etc_hosts", Stage: Local, Freq: state.PerAlways, Keys: []string{"manage_etc_hosts"}, Run: runUpdateEtcHosts},

	{Name: "bootcmd", Stage: Network, Freq: state.PerAlways, Keys: []string{"bootcmd"}, Run: runBootcmd},
	{Name: "write_files", Stage: Network, Freq: state.PerInstance, Keys: []string{"write_files"}, Run: runWriteFiles},
	{Name: "users_groups", Stage: Network, Freq: state.PerInstance, Keys: []string{"users", "groups", "user"}, Run: runUsersGroups},
	{Name: "set_passwords", Stage: Network, Freq: state.PerInstance, Keys: []string{"password", "chpasswd", "ssh_pwauth"}, Run: runSetPasswords},
	{Name: "ssh", Stage: Network, Freq: state.PerInstance, Keys: []string{"ssh_authorized_keys", "ssh_deletekeys", "ssh_genkeytypes", "disable_root", "disable_root_opts"}, Run: runSSH},
	{Name: "timezone", Stage: Network, Freq: state.PerInstance, Keys: []string{"timezone"}, Run: runTimezone},

	{Name: "package_update_upgrade", Stage: Final, Freq: state.PerInstance, Keys: []string{"package_upgrade", "package_update"}, Run: runPackageUpgrade},
	{Name: "write_files_deferred", Stage: Final, Freq: state.PerInstance, Run: runWriteFilesDeferred},
	{Name: "runcmd", Stage: Final, Freq: state.PerInstance, Keys: []string{"runcmd"}, Run: runRuncmd},
	{Name: "scripts_user", Stage: Final, Freq: state.PerInstance, Run: runScriptsUser},
	{Name: "final_message", Stage: Final, Freq: state.PerAlways, Run: runFinalMessage},
}

// systemKeys are accepted without a module: settings read by other code or
// that only make sense in cloud.cfg.
var systemKeys = []string{
	"system_info", "lunar", "datasource", "datasource_list",
	"cloud_init_modules", "cloud_config_modules", "cloud_final_modules",
	"merge_how", "merge_type", "_doc",
	// read by "cloud-init installer-plan" on the live installer; an
	// installed system ignores it, as upstream does
	"autoinstall",
}

// KnownKeys returns every supported top-level key.
func KnownKeys() map[string]bool {
	k := map[string]bool{}
	for _, m := range All {
		for _, key := range m.Keys {
			k[key] = true
		}
	}
	for _, key := range systemKeys {
		k[key] = true
	}
	return k
}

// UnknownKeys returns the sorted top-level keys of c that no module handles.
func UnknownKeys(c config.Config) []string {
	known := KnownKeys()
	var out []string
	for key := range c {
		if !known[key] {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}

// DefaultUserName returns the effective default user's name.
func DefaultUserName(cfg config.Config) string {
	u := defaultUser(cfg)
	name, _ := config.AsString(u["name"])
	return name
}

// defaultUser returns system_info.default_user with a top-level "user:"
// override applied (a string replaces the name, a mapping merges fields).
func defaultUser(cfg config.Config) map[string]any {
	du := map[string]any{}
	for k, v := range cfg.Map("system_info", "default_user") {
		du[k] = v
	}
	switch u := cfg["user"].(type) {
	case string:
		if strings.TrimSpace(u) != "" {
			du["name"] = strings.TrimSpace(u)
		}
	case map[string]any:
		for k, v := range u {
			du[k] = v
		}
	}
	return du
}

func defaultChown(path string, uid, gid int) error {
	return os.Lchown(path, uid, gid)
}

// NewContext fills defaults.
func NewContext(c *Context) *Context {
	if c.Chown == nil {
		c.Chown = defaultChown
	}
	if c.Ctx == nil {
		c.Ctx = context.Background()
	}
	return c
}
