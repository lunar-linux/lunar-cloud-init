// Package datasource finds and reads NoCloud seeds from local sources only:
// a seed path given on the kernel command line or in the SMBIOS serial, the
// seed directory, or a filesystem labelled cidata/CIDATA.
package datasource

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/lunar-linux/lunar-cloud-init/internal/config"
	"github.com/lunar-linux/lunar-cloud-init/internal/logx"
	"github.com/lunar-linux/lunar-cloud-init/internal/runner"
	"github.com/lunar-linux/lunar-cloud-init/internal/sysroot"
)

const (
	SeedDir      = "/var/lib/cloud/seed/nocloud"
	SeedDirNet   = "/var/lib/cloud/seed/nocloud-net"
	MountBase    = "/run/cloud-init/tmp"
	CmdlineFile  = "/proc/cmdline"
	SMBIOSSerial = "/sys/class/dmi/id/product_serial"
)

// Seed is the content of a NoCloud seed.
type Seed struct {
	Source        string // human readable, e.g. "NoCloud [seed=/dev/sr0]"
	Device        string // block device the seed was read from, if any
	InstanceID    string
	LocalHostname string
	MetaData      config.Config
	MetaDataRaw   []byte
	UserData      []byte
	NetworkConfig []byte // nil when the seed has none
	VendorData    []byte // nil when the seed has none
}

// ReadDir reads a seed from a host directory. meta-data with an instance-id
// is required; the other files are optional.
func ReadDir(dir, source string) (*Seed, error) {
	meta, err := os.ReadFile(filepath.Join(dir, "meta-data"))
	if err != nil {
		return nil, err
	}
	md, err := config.Parse(meta)
	if err != nil {
		return nil, fmt.Errorf("meta-data: %w", err)
	}
	s := &Seed{Source: source, MetaData: md, MetaDataRaw: meta}
	s.InstanceID, _ = md.String("instance-id")
	s.InstanceID = strings.TrimSpace(s.InstanceID)
	if s.InstanceID == "" {
		return nil, errors.New("meta-data has no instance-id")
	}
	if h, ok := md.String("local-hostname"); ok {
		s.LocalHostname = strings.TrimSpace(h)
	} else if h, ok := md.String("hostname"); ok {
		s.LocalHostname = strings.TrimSpace(h)
	}
	if s.UserData, err = readOptional(filepath.Join(dir, "user-data")); err != nil {
		return nil, err
	}
	if s.NetworkConfig, err = readOptional(filepath.Join(dir, "network-config")); err != nil {
		return nil, err
	}
	if s.VendorData, err = readOptional(filepath.Join(dir, "vendor-data")); err != nil {
		return nil, err
	}
	return s, nil
}

func readOptional(p string) ([]byte, error) {
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

// DS is a parsed "ds=nocloud;s=..." specification.
type DS struct {
	NoCloud  bool
	SeedFrom string
}

// ParseDS parses a "ds=nocloud[-net][;s=URL][;seedfrom=URL]" value.
func ParseDS(s string) DS {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "ds=") {
		return DS{}
	}
	parts := strings.Split(strings.TrimPrefix(s, "ds="), ";")
	name := strings.ToLower(parts[0])
	if name != "nocloud" && name != "nocloud-net" {
		return DS{}
	}
	ds := DS{NoCloud: true}
	for _, p := range parts[1:] {
		k, v, ok := strings.Cut(p, "=")
		if !ok {
			continue
		}
		if k == "s" || k == "seedfrom" {
			ds.SeedFrom = v
		}
	}
	return ds
}

// Cmdline is what the kernel command line says about cloud-init.
type Cmdline struct {
	Disabled bool
	DS       DS
}

// ParseCmdline parses the kernel command line.
func ParseCmdline(s string) Cmdline {
	var c Cmdline
	for _, f := range strings.Fields(s) {
		switch {
		case f == "cloud-init=disabled":
			c.Disabled = true
		case strings.HasPrefix(f, "ds="):
			if ds := ParseDS(f); ds.NoCloud {
				c.DS = ds
			}
		}
	}
	return c
}

// Detector looks for a seed.
type Detector struct {
	Root   *sysroot.Root
	Runner runner.Runner
	Log    *logx.Logger
	// Cmdline replaces the kernel command line read from /proc/cmdline
	// when set (cloud-init installer-plan --cmdline).
	Cmdline string
}

// Detect returns the first seed found, or nil when there is none. It never
// touches the network and never waits.
func (d *Detector) Detect(ctx context.Context) (*Seed, error) {
	cmdline := d.Cmdline
	if cmdline == "" {
		cmdline = d.Root.ReadString(CmdlineFile)
	}
	cl := ParseCmdline(cmdline)
	ds := cl.DS
	if !ds.NoCloud {
		ds = ParseDS(d.Root.ReadString(SMBIOSSerial))
	}
	if ds.SeedFrom != "" {
		u := ds.SeedFrom
		if strings.HasPrefix(u, "file://") || strings.HasPrefix(u, "/") {
			p := strings.TrimPrefix(u, "file://")
			s, err := ReadDir(d.Root.Path(p), "NoCloud [seed="+p+"]")
			if err == nil {
				return s, nil
			}
			d.Log.Warnf("seed %s from ds=nocloud could not be read: %v", p, err)
		} else {
			d.Log.Warnf("network seed %q (ds=nocloud;s=...) is not supported yet; ignoring", u)
		}
	}
	for _, dir := range []string{SeedDir, SeedDirNet} {
		if d.Root.Exists(dir + "/meta-data") {
			s, err := ReadDir(d.Root.Path(dir), "NoCloud [seed="+dir+"]")
			if err != nil {
				return nil, fmt.Errorf("%s: %w", dir, err)
			}
			return s, nil
		}
	}
	devs, err := d.labelDevices(ctx)
	if err != nil {
		return nil, err
	}
	for _, dev := range devs {
		s, err := d.readDevice(ctx, dev)
		if err != nil {
			d.Log.Warnf("cidata device %s: %v", dev, err)
			continue
		}
		return s, nil
	}
	return nil, nil
}

// labelDevices lists block devices labelled cidata (any case): first via
// udev's by-label links, then via blkid when udev hasn't populated them.
func (d *Detector) labelDevices(ctx context.Context) ([]string, error) {
	var out []string
	links, err := d.Root.Glob("/dev/disk/by-label/*")
	if err != nil {
		return nil, err
	}
	for _, l := range links {
		if strings.EqualFold(filepath.Base(l), "cidata") {
			out = append(out, l)
		}
	}
	if len(out) > 0 || !d.Root.IsHost() {
		return out, nil
	}
	res, err := d.Runner.Run(ctx, runner.Cmd{Name: "blkid", Args: []string{"-o", "export"}})
	if err != nil {
		var ee *runner.ExitError
		if errors.As(err, &ee) && ee.Result.ExitCode == 2 {
			return nil, nil // no devices with the requested tags
		}
		return nil, nil // blkid missing or failing: treat as no seed
	}
	return parseBlkidExport(res.Stdout), nil
}

func parseBlkidExport(b []byte) []string {
	var out []string
	dev, label := "", ""
	flush := func() {
		if dev != "" && strings.EqualFold(label, "cidata") {
			out = append(out, dev)
		}
		dev, label = "", ""
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			flush()
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		switch k {
		case "DEVNAME":
			dev = v
		case "LABEL":
			label = v
		}
	}
	flush()
	return out
}

func (d *Detector) readDevice(ctx context.Context, dev string) (*Seed, error) {
	if err := d.Root.MkdirAll(MountBase, 0o700); err != nil {
		return nil, err
	}
	mnt, err := os.MkdirTemp(d.Root.Path(MountBase), "mnt-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(mnt)
	devPath := dev
	if !d.Root.IsHost() {
		devPath = d.Root.Path(dev)
	}
	if _, err := d.Runner.Run(ctx, runner.Cmd{Name: "mount", Args: []string{"-o", "ro", devPath, mnt}}); err != nil {
		return nil, err
	}
	defer d.Runner.Run(ctx, runner.Cmd{Name: "umount", Args: []string{mnt}})
	s, err := ReadDir(mnt, "NoCloud [seed="+dev+"]")
	if s != nil {
		s.Device = dev
	}
	return s, err
}
