package modules

import (
	"fmt"
	"strings"
)

// sethostname sets the kernel hostname; replaced in tests and non-Linux builds.
var sethostname = sysSethostname

// hostnames returns (short hostname, fqdn) from the config and meta-data.
func hostnames(c *Context) (string, string) {
	host, _ := c.Cfg.String("hostname")
	fqdn, _ := c.Cfg.String("fqdn")
	host, fqdn = strings.TrimSpace(host), strings.TrimSpace(fqdn)
	if host == "" && c.Seed != nil {
		host = c.Seed.LocalHostname
	}
	if host == "" && fqdn != "" {
		host = fqdn
	}
	if fqdn == "" {
		fqdn = host
	}
	if i := strings.IndexByte(host, '.'); i > 0 {
		host = host[:i] // a dotted hostname is an fqdn; fqdn already holds it if unset
	}
	return host, fqdn
}

func runSetHostname(c *Context) error {
	if c.Cfg.Bool(false, "preserve_hostname") {
		c.Log.Infof("preserve_hostname is set; not changing the hostname")
		return nil
	}
	host, fqdn := hostnames(c)
	if host == "" {
		c.Log.Infof("no hostname in config or meta-data")
		return nil
	}
	name := host
	if c.Cfg.Bool(false, "prefer_fqdn_over_hostname") && fqdn != "" {
		name = fqdn
	}
	if !ValidHostname(name) {
		return fmt.Errorf("invalid hostname %q", name)
	}
	if err := c.Root.WriteFile("/etc/hostname", []byte(name+"\n"), 0o644); err != nil {
		return err
	}
	if c.Root.IsHost() {
		if err := sethostname(name); err != nil {
			c.Log.Warnf("setting the running hostname to %s: %v", name, err)
		}
	}
	c.Log.Infof("hostname set to %s (fqdn %s)", name, fqdn)
	return nil
}

// ValidHostname checks RFC 1123 host names (labels of [A-Za-z0-9-]).
func ValidHostname(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

const hostsTemplate = "/etc/cloud/templates/hosts.lunar.tmpl"

const defaultHostsTemplate = `## This file is managed by cloud-init (manage_etc_hosts: true).
## Changes will be overwritten on every boot; edit
## /etc/cloud/templates/hosts.lunar.tmpl instead, or set
## manage_etc_hosts: false in /etc/cloud/cloud.cfg.d/.
127.0.1.1 {{fqdn}} {{hostname}}
127.0.0.1 localhost
::1 localhost ip6-localhost ip6-loopback
`

func runUpdateEtcHosts(c *Context) error {
	v, ok := c.Cfg.Get("manage_etc_hosts")
	if !ok || v == nil {
		return nil
	}
	host, fqdn := hostnames(c)
	if host == "" {
		return nil
	}
	names := fqdn + " " + host
	if fqdn == host {
		names = host
	}
	if s, isStr := v.(string); isStr && strings.EqualFold(s, "localhost") {
		return updateLocalhostLine(c, names)
	}
	if !c.Cfg.Bool(false, "manage_etc_hosts") {
		return nil
	}
	tmpl := defaultHostsTemplate
	if b, err := c.Root.ReadFile(hostsTemplate); err == nil {
		tmpl = string(b)
	}
	out := strings.NewReplacer("{{fqdn}}", fqdn, "{{hostname}}", host).Replace(tmpl)
	if fqdn == host {
		out = strings.ReplaceAll(out, host+" "+host, host)
	}
	return c.Root.WriteFile("/etc/hosts", []byte(out), 0o644)
}

// updateLocalhostLine rewrites (or appends) only the 127.0.1.1 line.
func updateLocalhostLine(c *Context, names string) error {
	b, _ := c.Root.ReadFile("/etc/hosts")
	var lines []string
	found := false
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if f := strings.Fields(l); len(f) > 0 && f[0] == "127.0.1.1" {
			if !found {
				lines = append(lines, "127.0.1.1 "+names)
				found = true
			}
			continue
		}
		if l != "" || len(lines) > 0 {
			lines = append(lines, l)
		}
	}
	if !found {
		lines = append(lines, "127.0.1.1 "+names)
	}
	return c.Root.WriteFile("/etc/hosts", []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

func runTimezone(c *Context) error {
	tz, ok := c.Cfg.String("timezone")
	tz = strings.TrimSpace(tz)
	if !ok || tz == "" {
		return nil
	}
	if strings.Contains(tz, "..") || strings.HasPrefix(tz, "/") {
		return fmt.Errorf("invalid timezone %q", tz)
	}
	zone := "/usr/share/zoneinfo/" + tz
	if !c.Root.Exists(zone) {
		return fmt.Errorf("unknown timezone %q (%s not found)", tz, zone)
	}
	if err := c.Root.Symlink(zone, "/etc/localtime"); err != nil {
		return err
	}
	c.Log.Infof("timezone set to %s", tz)
	return nil
}
