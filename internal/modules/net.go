package modules

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/lunar-linux/lunar-cloud-init/internal/network"
	"github.com/lunar-linux/lunar-cloud-init/internal/state"
)

const (
	resolvStub     = "/run/systemd/resolve/stub-resolv.conf"
	networkHashRel = "/network-config.hash"
)

func runNetwork(c *Context) error {
	if s, _ := c.Cfg.String("network", "config"); strings.EqualFold(s, "disabled") {
		c.Log.Infof("network configuration disabled (network: {config: disabled})")
		return nil
	}
	var cfg *network.Config
	if c.Seed != nil && len(c.Seed.NetworkConfig) > 0 {
		parsed, warns, err := network.Parse(c.Seed.NetworkConfig)
		if err != nil {
			return err
		}
		for _, w := range warns {
			c.Log.Warnf("%s", w)
		}
		cfg = parsed
	}
	if cfg == nil || len(cfg.Interfaces) == 0 {
		// No network-config, or one without interfaces (Proxmox without
		// ipconfig0): DHCP on the first NIC, keeping any nameservers.
		fb := network.Fallback(c.Root)
		if fb == nil {
			c.Log.Warnf("no network configuration and no ethernet interface found")
			return nil
		}
		if cfg != nil {
			fb.DNS = cfg.DNS
		}
		c.Log.Infof("no interfaces in network-config; using DHCP on %s (%s)", fb.Interfaces[0].Name, fb.Interfaces[0].MAC)
		cfg = fb
	}
	files := network.RenderNetworkd(cfg)
	sum := sha256.New()
	for _, f := range files {
		sum.Write([]byte(f.Path + "\n" + f.Content))
	}
	hash := hex.EncodeToString(sum.Sum(nil))
	hashFile := state.InstanceDir(c.IID) + networkHashRel
	if !c.NewInstance && c.Root.ReadString(hashFile) == hash {
		c.Log.Infof("network configuration unchanged")
		return nil
	}
	if err := network.Apply(c.Root, files); err != nil {
		return err
	}
	for _, f := range files {
		c.Log.Infof("wrote %s", f.Path)
	}
	if err := c.Root.WriteFile(hashFile, []byte(hash+"\n"), 0o644); err != nil {
		return err
	}
	if hasDNS(cfg) {
		ensureResolved(c)
	}
	return nil
}

func hasDNS(cfg *network.Config) bool {
	if len(cfg.DNS.Servers) > 0 || len(cfg.DNS.Search) > 0 {
		return true
	}
	for _, i := range cfg.Interfaces {
		if len(i.DNS.Servers) > 0 || len(i.DNS.Search) > 0 {
			return true
		}
	}
	return false
}

// ensureResolved points /etc/resolv.conf at systemd-resolved's stub, which
// is what makes DNS= in .network files effective, but only when resolved is
// enabled.
func ensureResolved(c *Context) {
	if target, err := c.Root.Readlink("/etc/resolv.conf"); err == nil && strings.HasPrefix(target, "/run/systemd/resolve/") {
		return
	}
	enabled, _ := c.Root.Glob("/etc/systemd/system/*.wants/systemd-resolved.service")
	if len(enabled) == 0 {
		c.Log.Warnf("network-config sets DNS servers but systemd-resolved is not enabled; /etc/resolv.conf left unchanged")
		return
	}
	if err := c.Root.Symlink(resolvStub, "/etc/resolv.conf"); err != nil {
		c.Log.Warnf("linking /etc/resolv.conf to %s: %v", resolvStub, err)
		return
	}
	c.Log.Infof("/etc/resolv.conf now points to %s", resolvStub)
}
