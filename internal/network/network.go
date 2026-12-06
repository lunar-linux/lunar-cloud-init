// Package network parses cloud-init network-config (v1, v2 ethernets) into a
// small model and renders systemd-networkd .network files from it.
package network

import (
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"

	"github.com/lunar-linux/lunar-cloud-init/internal/config"
)

// Config is the rendered-independent network model.
type Config struct {
	Interfaces []Interface
	DNS        DNS // global nameservers/search domains
}

// Interface is one physical NIC.
type Interface struct {
	Name      string // name from the config (Proxmox: eth0); used for the file name
	MAC       string // lower-case; preferred for matching
	MatchName string // v2 match.name: interface name or glob
	Driver    string // v2 match.driver: kernel driver name or glob
	MTU       int
	DHCP4     bool
	DHCP6     bool
	AcceptRA  bool
	Addresses []string // CIDR
	Gateway4  string
	Gateway6  string
	DNS       DNS
	Routes    []Route
}

// DNS holds nameservers and search domains.
type DNS struct {
	Servers []string
	Search  []string
}

// Route is a static route.
type Route struct {
	To     string // CIDR
	Via    string
	Metric int
}

// Parse parses a network-config document. Unsupported entries produce
// warnings and are skipped.
func Parse(b []byte) (*Config, []string, error) {
	doc, err := config.Parse(b)
	if err != nil {
		return nil, nil, err
	}
	// Some sources wrap the document in a top-level "network:" key.
	if inner, ok := doc["network"].(map[string]any); ok {
		if _, hasVersion := doc["version"]; !hasVersion {
			doc = config.Config(inner)
		}
	}
	v, ok := doc["version"]
	if !ok {
		return nil, nil, fmt.Errorf("network-config has no version")
	}
	switch fmt.Sprint(v) {
	case "1":
		return parseV1(doc)
	case "2":
		return parseV2(doc)
	default:
		return nil, nil, fmt.Errorf("unsupported network-config version %v", v)
	}
}

func parseV1(doc config.Config) (*Config, []string, error) {
	out := &Config{}
	var warns []string
	for i, e := range doc.List("config") {
		m, ok := e.(map[string]any)
		if !ok {
			warns = append(warns, fmt.Sprintf("network-config v1: entry %d is not a mapping", i))
			continue
		}
		c := config.Config(m)
		typ, _ := c.String("type")
		switch typ {
		case "physical":
			ifc, w, err := parseV1Physical(c)
			if err != nil {
				return nil, nil, err
			}
			warns = append(warns, w...)
			out.Interfaces = append(out.Interfaces, ifc)
		case "nameserver":
			out.DNS.Servers = appendUnique(out.DNS.Servers, config.AsStringList(m["address"], false)...)
			out.DNS.Search = appendUnique(out.DNS.Search, config.AsStringList(m["search"], false)...)
		default:
			warns = append(warns, fmt.Sprintf("network-config v1: entry type %q is not supported; skipped", typ))
		}
	}
	return out, warns, nil
}

func parseV1Physical(c config.Config) (Interface, []string, error) {
	var warns []string
	ifc := Interface{}
	ifc.Name, _ = c.String("name")
	if mac, ok := c.String("mac_address"); ok {
		ifc.MAC = strings.ToLower(strings.TrimSpace(mac))
	}
	if ifc.Name == "" && ifc.MAC == "" {
		return ifc, nil, fmt.Errorf("network-config v1: physical entry without name or mac_address")
	}
	if mtu, ok := c.String("mtu"); ok {
		ifc.MTU, _ = strconv.Atoi(mtu)
	}
	for _, s := range c.List("subnets") {
		sm, ok := s.(map[string]any)
		if !ok {
			continue
		}
		sc := config.Config(sm)
		typ, _ := sc.String("type")
		switch typ {
		case "dhcp", "dhcp4":
			ifc.DHCP4 = true
		case "dhcp6", "ipv6_dhcpv6-stateful":
			ifc.DHCP6 = true
		case "ipv6_dhcpv6-stateless", "ipv6_slaac":
			ifc.AcceptRA = true
		case "static", "static6":
			addr, err := subnetAddress(sc)
			if err != nil {
				return ifc, nil, fmt.Errorf("network-config v1 %s: %w", ifc.label(), err)
			}
			ifc.Addresses = append(ifc.Addresses, addr)
			if gw, ok := sc.String("gateway"); ok && gw != "" {
				if strings.Contains(gw, ":") {
					ifc.Gateway6 = gw
				} else {
					ifc.Gateway4 = gw
				}
			}
		default:
			warns = append(warns, fmt.Sprintf("network-config v1 %s: subnet type %q is not supported; skipped", ifc.label(), typ))
			continue
		}
		ifc.DNS.Servers = appendUnique(ifc.DNS.Servers, config.AsStringList(sm["dns_nameservers"], false)...)
		ifc.DNS.Search = appendUnique(ifc.DNS.Search, config.AsStringList(sm["dns_search"], false)...)
		for _, r := range sc.List("routes") {
			rm, ok := r.(map[string]any)
			if !ok {
				continue
			}
			route, err := v1Route(config.Config(rm))
			if err != nil {
				warns = append(warns, fmt.Sprintf("network-config v1 %s: %v; route skipped", ifc.label(), err))
				continue
			}
			ifc.Routes = append(ifc.Routes, route)
		}
	}
	return ifc, warns, nil
}

// subnetAddress returns the subnet's address in CIDR form, from "address"
// with an optional /prefix, "netmask" or "prefix".
func subnetAddress(sc config.Config) (string, error) {
	addr, _ := sc.String("address")
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return "", fmt.Errorf("static subnet without address")
	}
	if strings.Contains(addr, "/") {
		if _, _, err := net.ParseCIDR(addr); err != nil {
			return "", fmt.Errorf("invalid address %q", addr)
		}
		return addr, nil
	}
	ip := net.ParseIP(addr)
	if ip == nil {
		return "", fmt.Errorf("invalid address %q", addr)
	}
	if p, ok := sc.String("prefix"); ok {
		return addr + "/" + p, nil
	}
	if nm, ok := sc.String("netmask"); ok {
		prefix, err := maskToPrefix(nm)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s/%d", addr, prefix), nil
	}
	if ip.To4() != nil {
		return addr + "/32", nil
	}
	return addr + "/128", nil
}

func maskToPrefix(nm string) (int, error) {
	nm = strings.TrimSpace(nm)
	if n, err := strconv.Atoi(nm); err == nil {
		return n, nil
	}
	ip := net.ParseIP(nm)
	if ip == nil {
		return 0, fmt.Errorf("invalid netmask %q", nm)
	}
	var mask net.IPMask
	if v4 := ip.To4(); v4 != nil {
		mask = net.IPMask(v4)
	} else {
		mask = net.IPMask(ip.To16())
	}
	ones, bits := mask.Size()
	if bits == 0 {
		return 0, fmt.Errorf("non-contiguous netmask %q", nm)
	}
	return ones, nil
}

func v1Route(c config.Config) (Route, error) {
	r := Route{}
	netw, _ := c.String("network")
	if netw == "" {
		netw, _ = c.String("destination")
	}
	if netw == "" {
		return r, fmt.Errorf("route without network")
	}
	if !strings.Contains(netw, "/") {
		if p, ok := c.String("prefix"); ok {
			netw += "/" + p
		} else if nm, ok := c.String("netmask"); ok {
			p, err := maskToPrefix(nm)
			if err != nil {
				return r, err
			}
			netw = fmt.Sprintf("%s/%d", netw, p)
		}
	}
	r.To = netw
	r.Via, _ = c.String("gateway")
	if m, ok := c.String("metric"); ok {
		r.Metric, _ = strconv.Atoi(m)
	}
	return r, nil
}

func parseV2(doc config.Config) (*Config, []string, error) {
	out := &Config{}
	var warns []string
	for _, k := range doc.Keys() {
		switch k {
		case "version", "ethernets", "renderer":
		default:
			warns = append(warns, fmt.Sprintf("network-config v2: %q is not supported; skipped", k))
		}
	}
	eths := doc.Map("ethernets")
	names := make([]string, 0, len(eths))
	for n := range eths {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		m, ok := eths[name].(map[string]any)
		if !ok {
			continue
		}
		c := config.Config(m)
		ifc := Interface{Name: name}
		for _, mk := range config.Config(c.Map("match")).Keys() {
			switch mk {
			case "macaddress", "name", "driver":
			default:
				warns = append(warns, fmt.Sprintf("network-config v2 %s: match %q is not supported; skipped", name, mk))
			}
		}
		ifc.MatchName, _ = c.String("match", "name")
		ifc.Driver, _ = c.String("match", "driver")
		if mac, ok := c.String("match", "macaddress"); ok {
			ifc.MAC = strings.ToLower(mac)
		} else if mac, ok := c.String("macaddress"); ok {
			ifc.MAC = strings.ToLower(mac)
		}
		if n, ok := c.String("set-name"); ok {
			ifc.Name = n
		}
		if mtu, ok := c.String("mtu"); ok {
			ifc.MTU, _ = strconv.Atoi(mtu)
		}
		ifc.DHCP4 = c.Bool(false, "dhcp4")
		ifc.DHCP6 = c.Bool(false, "dhcp6")
		if c.Has("accept-ra") {
			ifc.AcceptRA = c.Bool(false, "accept-ra")
		}
		for _, a := range config.AsStringList(m["addresses"], false) {
			if _, _, err := net.ParseCIDR(a); err != nil {
				return nil, nil, fmt.Errorf("network-config v2 %s: invalid address %q", name, a)
			}
			ifc.Addresses = append(ifc.Addresses, a)
		}
		ifc.Gateway4, _ = c.String("gateway4")
		ifc.Gateway6, _ = c.String("gateway6")
		for _, r := range c.List("routes") {
			rm, ok := r.(map[string]any)
			if !ok {
				continue
			}
			rc := config.Config(rm)
			to, _ := rc.String("to")
			via, _ := rc.String("via")
			if to == "default" || to == "0.0.0.0/0" || to == "::/0" {
				if strings.Contains(via, ":") {
					ifc.Gateway6 = via
				} else {
					ifc.Gateway4 = via
				}
				continue
			}
			route := Route{To: to, Via: via}
			if met, ok := rc.String("metric"); ok {
				route.Metric, _ = strconv.Atoi(met)
			}
			ifc.Routes = append(ifc.Routes, route)
		}
		ifc.DNS.Servers = config.AsStringList(c.Map("nameservers")["addresses"], false)
		ifc.DNS.Search = config.AsStringList(c.Map("nameservers")["search"], false)
		out.Interfaces = append(out.Interfaces, ifc)
	}
	return out, warns, nil
}

func (i Interface) label() string {
	if i.Name != "" {
		return i.Name
	}
	return i.MAC
}

func appendUnique(list []string, items ...string) []string {
	for _, it := range items {
		it = strings.TrimSpace(it)
		if it == "" {
			continue
		}
		dup := false
		for _, l := range list {
			if l == it {
				dup = true
				break
			}
		}
		if !dup {
			list = append(list, it)
		}
	}
	return list
}
