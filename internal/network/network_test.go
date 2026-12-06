package network

import (
	"strings"
	"testing"
)

func TestMaskToPrefix(t *testing.T) {
	for in, want := range map[string]int{"255.255.255.0": 24, "255.255.0.0": 16, "255.255.255.255": 32, "24": 24, "ffff:ffff:ffff:ffff::": 64} {
		if got, err := maskToPrefix(in); err != nil || got != want {
			t.Errorf("maskToPrefix(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	if _, err := maskToPrefix("255.0.255.0"); err == nil {
		t.Error("non-contiguous netmask accepted")
	}
}

func TestV1RoutesAndUnsupported(t *testing.T) {
	cfg, warns, err := Parse([]byte(`
network:
  version: 1
  config:
    - type: physical
      name: eth0
      mtu: 9000
      subnets:
        - type: static
          address: 10.0.0.5/24
          dns_nameservers: [10.0.0.53]
          routes:
            - {network: 10.1.0.0, netmask: 255.255.0.0, gateway: 10.0.0.1, metric: 100}
    - type: bond
      name: bond0
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "bond") {
		t.Fatalf("warnings %q", warns)
	}
	files := RenderNetworkd(cfg)
	got := files[0].Content
	for _, want := range []string{"Name=eth0", "MTUBytes=9000", "Address=10.0.0.5/24", "DNS=10.0.0.53", "Destination=10.1.0.0/16", "Gateway=10.0.0.1", "Metric=100"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
}

func TestV2Ethernets(t *testing.T) {
	cfg, warns, err := Parse([]byte(`
version: 2
ethernets:
  id0:
    match: {macaddress: "AA:BB:CC:DD:EE:FF"}
    addresses: [192.0.2.10/24, "2001:db8::10/64"]
    routes:
      - {to: default, via: 192.0.2.1}
      - {to: "::/0", via: "2001:db8::1"}
    nameservers: {addresses: [192.0.2.53], search: [example.org]}
bridges: {}
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(warns) != 1 {
		t.Fatalf("warnings %q", warns)
	}
	got := RenderNetworkd(cfg)[0].Content
	for _, want := range []string{"MACAddress=aa:bb:cc:dd:ee:ff", "Address=192.0.2.10/24", "Address=2001:db8::10/64", "Gateway=192.0.2.1", "Gateway=2001:db8::1", "DNS=192.0.2.53", "Domains=example.org"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
}

func TestParseErrors(t *testing.T) {
	for _, in := range []string{"config: []", "version: 3", "version: 1\nconfig:\n - {type: physical, subnets: []}", "version: 1\nconfig:\n - {type: physical, name: e, subnets: [{type: static, address: nonsense}]}"} {
		if _, _, err := Parse([]byte(in)); err == nil {
			t.Errorf("Parse(%q) succeeded", in)
		}
	}
}

func TestV2MatchNameAndDriver(t *testing.T) {
	cfg, warns, err := Parse([]byte(`
version: 2
ethernets:
  lan:
    match: {name: "en*"}
    dhcp4: true
  wan:
    match: {driver: virtio_net, macaddress: "AA:BB:CC:DD:EE:01"}
    dhcp4: true
  odd:
    match: {name: "eth1", pci: "0000:00:03.0"}
    dhcp4: true
  plain:
    dhcp4: true
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "pci") {
		t.Fatalf("warnings %q", warns)
	}
	match := map[string]string{}
	for _, f := range RenderNetworkd(cfg) {
		m := f.Content[strings.Index(f.Content, "[Match]\n")+len("[Match]\n"):]
		match[f.Path] = m[:strings.Index(m, "\n\n")]
	}
	for path, want := range map[string]string{
		NetworkdDir + "/" + FilePrefix + "lan.network":   "Name=en*",
		NetworkdDir + "/" + FilePrefix + "wan.network":   "MACAddress=aa:bb:cc:dd:ee:01\nDriver=virtio_net",
		NetworkdDir + "/" + FilePrefix + "odd.network":   "Name=eth1",
		NetworkdDir + "/" + FilePrefix + "plain.network": "Name=plain",
	} {
		if got, ok := match[path]; !ok || got != want {
			t.Errorf("%s [Match] = %q; want %q (files: %v)", path, got, want, match)
		}
	}
}
