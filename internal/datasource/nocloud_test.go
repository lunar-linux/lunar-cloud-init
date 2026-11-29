package datasource

import (
	"reflect"
	"testing"
)

func TestParseCmdline(t *testing.T) {
	c := ParseCmdline("root=/dev/vda3 ro ds=nocloud;s=file:///srv/seed/ console=ttyS0")
	if !c.DS.NoCloud || c.DS.SeedFrom != "file:///srv/seed/" || c.Disabled {
		t.Fatalf("%+v", c)
	}
	if !ParseCmdline("quiet cloud-init=disabled").Disabled {
		t.Fatal("cloud-init=disabled not detected")
	}
	if ParseCmdline("ds=ec2").DS.NoCloud {
		t.Fatal("ds=ec2 treated as nocloud")
	}
	if ds := ParseDS("ds=nocloud-net;seedfrom=http://10.0.0.1/"); ds.SeedFrom != "http://10.0.0.1/" {
		t.Fatalf("%+v", ds)
	}
}

func TestParseBlkidExport(t *testing.T) {
	out := "DEVNAME=/dev/vda1\nLABEL=EFI\nTYPE=vfat\n\nDEVNAME=/dev/sr0\nLABEL=cidata\nTYPE=iso9660\n\nDEVNAME=/dev/sr1\nLABEL=CIDATA\n"
	got := parseBlkidExport([]byte(out))
	if want := []string{"/dev/sr0", "/dev/sr1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}
