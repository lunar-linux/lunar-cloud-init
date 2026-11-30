package installer

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/lunar-linux/lunar-cloud-init/internal/sysroot"
)

// Disk is a whole disk as seen in sysfs.
type Disk struct {
	Name   string // kernel name, e.g. vda
	Model  string
	Serial string
	Size   int64 // bytes
	// Excluded says why the disk can't be installed to ("" = candidate).
	Excluded string
}

// Path is the device node.
func (d Disk) Path() string { return "/dev/" + d.Name }

func (d Disk) String() string {
	s := d.Path()
	if d.Model != "" {
		s += ", model " + d.Model
	}
	if d.Serial != "" {
		s += ", serial " + d.Serial
	}
	s += ", " + humanSize(d.Size)
	if d.Excluded != "" {
		s += " (excluded: " + d.Excluded + ")"
	}
	return s
}

func humanSize(b int64) string {
	const gib = 1 << 30
	if b >= gib {
		return fmt.Sprintf("%.1f GiB", float64(b)/gib)
	}
	return fmt.Sprintf("%d MiB", b>>20)
}

var diskNameRe = regexp.MustCompile(`^(sd[a-z]+|vd[a-z]+|xvd[a-z]+|nvme[0-9]+n[0-9]+|mmcblk[0-9]+)$`)

// diskScanner reads disks from a sysfs tree; udev's database and mountinfo
// come from root.
type diskScanner struct {
	Sys  string // host path of /sys
	Root *sysroot.Root
}

func (s diskScanner) read(p string) string {
	b, err := os.ReadFile(filepath.Join(s.Sys, p))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// udevProps reads E: lines from udev's database for a block device.
func (s diskScanner) udevProps(name string) map[string]string {
	out := map[string]string{}
	dev := s.read("block/" + name + "/dev")
	if dev == "" {
		return out
	}
	b, err := s.Root.ReadFile("/run/udev/data/b" + dev)
	if err != nil {
		return out
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "E:") {
			continue
		}
		if k, v, ok := strings.Cut(line[2:], "="); ok {
			out[k] = v
		}
	}
	return out
}

// Disks lists the whole disks, sorted by name, marking the ones that can't
// be installed to. exclude maps a disk name to the reason.
func (s diskScanner) Disks(exclude map[string]string) ([]Disk, error) {
	entries, err := os.ReadDir(filepath.Join(s.Sys, "block"))
	if err != nil {
		return nil, fmt.Errorf("listing disks: %w", err)
	}
	var out []Disk
	for _, e := range entries {
		name := e.Name()
		if !diskNameRe.MatchString(name) {
			continue
		}
		base := "block/" + name
		d := Disk{Name: name}
		if n, err := strconv.ParseInt(s.read(base+"/size"), 10, 64); err == nil {
			d.Size = n * 512
		}
		udev := s.udevProps(name)
		d.Model = s.read(base + "/device/model")
		if d.Model == "" {
			d.Model = strings.ReplaceAll(udev["ID_MODEL"], "_", " ")
		}
		d.Serial = udev["ID_SERIAL_SHORT"]
		for _, p := range []string{base + "/serial", base + "/device/serial"} {
			if d.Serial == "" {
				d.Serial = s.read(p)
			}
		}
		if d.Serial == "" {
			d.Serial = vpdSerial(s.read(base + "/device/vpd_pg80"))
		}
		switch {
		case exclude[name] != "":
			d.Excluded = exclude[name]
		case s.read(base+"/removable") == "1":
			d.Excluded = "removable"
		case s.read(base+"/ro") == "1":
			d.Excluded = "read-only"
		case d.Size == 0:
			d.Excluded = "no medium"
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// vpdSerial extracts the serial number from SCSI VPD page 0x80 (4-byte
// header, then the ASCII serial).
func vpdSerial(s string) string {
	if len(s) <= 4 {
		return ""
	}
	return strings.TrimFunc(s[4:], func(r rune) bool { return r <= ' ' || r > '~' })
}

// diskOf returns the whole disk a block device (disk or partition) belongs
// to, from a sysfs link such as class/block/sdb1 or dev/block/8:17, whose
// target ends in ".../block/sdb/sdb1".
func (s diskScanner) diskOf(link string) string {
	target, err := os.Readlink(filepath.Join(s.Sys, link))
	if err != nil {
		return ""
	}
	parts := strings.Split(filepath.ToSlash(target), "/")
	for i := len(parts) - 2; i >= 0; i-- {
		if parts[i] == "block" {
			return parts[i+1]
		}
	}
	return ""
}

// liveDisk returns the disk holding the live system's boot medium (the
// dracut dmsquash-live mount /run/initramfs/live), or "".
func (s diskScanner) liveDisk() string {
	b, err := s.Root.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return ""
	}
	disk := ""
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) > 4 && f[4] == "/run/initramfs/live" {
			disk = s.diskOf("dev/block/" + f[2])
		}
	}
	return disk
}

// deviceDisk returns the disk a /dev path (possibly a udev symlink such as
// /dev/disk/by-label/cidata) belongs to.
func (s diskScanner) deviceDisk(dev string) string {
	if dev == "" {
		return ""
	}
	name := path.Base(dev)
	if target, err := s.Root.Readlink(dev); err == nil {
		name = path.Base(target)
	}
	return s.diskOf("class/block/" + name)
}

// chooseDisk applies storage.layout.match (D22) to the candidate disks.
func chooseDisk(disks []Disk, m *diskMatch) (Disk, error) {
	var cands []Disk
	for _, d := range disks {
		if d.Excluded == "" {
			cands = append(cands, d)
		}
	}
	list := func() string {
		if len(disks) == 0 {
			return "\n  (no disks found)"
		}
		var b strings.Builder
		for _, d := range disks {
			b.WriteString("\n  " + d.String())
		}
		return b.String()
	}
	if m == nil {
		switch len(cands) {
		case 1:
			return cands[0], nil
		case 0:
			return Disk{}, fmt.Errorf("no disk to install to; disks:%s", list())
		default:
			return Disk{}, fmt.Errorf("%d disks could be installed to; choose one with storage.layout.match:%s", len(cands), list())
		}
	}
	var matched []Disk
	for _, d := range cands {
		if globMatch(m.Path, d.Path()) && globMatch(m.Serial, d.Serial) && globMatch(m.Model, d.Model) {
			matched = append(matched, d)
		}
	}
	if len(matched) == 0 {
		return Disk{}, fmt.Errorf("no disk matches storage.layout.match; disks:%s", list())
	}
	if m.Size != "" {
		sort.SliceStable(matched, func(i, j int) bool {
			if m.Size == "largest" {
				return matched[i].Size > matched[j].Size
			}
			return matched[i].Size < matched[j].Size
		})
		if len(matched) > 1 && matched[0].Size == matched[1].Size {
			return Disk{}, fmt.Errorf("storage.layout.match: %s and %s are both the %s disk; add path, serial or model to choose:%s",
				matched[0].Path(), matched[1].Path(), m.Size, list())
		}
		return matched[0], nil
	}
	if len(matched) > 1 {
		var names []string
		for _, d := range matched {
			names = append(names, d.Path())
		}
		return Disk{}, fmt.Errorf("storage.layout.match matches %d disks (%s); it must match exactly one:%s",
			len(matched), strings.Join(names, ", "), list())
	}
	return matched[0], nil
}

// globMatch matches a shell pattern; an empty pattern matches anything.
func globMatch(pattern, s string) bool {
	if pattern == "" {
		return true
	}
	ok, _ := filepath.Match(pattern, s)
	return ok
}
