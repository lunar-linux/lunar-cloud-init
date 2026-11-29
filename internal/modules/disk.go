package modules

import (
	"bufio"
	"bytes"
	"fmt"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/lunar-linux/lunar-cloud-init/internal/config"
	"github.com/lunar-linux/lunar-cloud-init/internal/runner"
)

// mount is a mountinfo entry.
type mount struct {
	MajMin, Point, FSType, Source string
}

// findMount returns the (last, i.e. visible) mount at point.
func findMount(c *Context, point string) (mount, bool) {
	b, err := c.Root.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return mount{}, false
	}
	var found mount
	ok := false
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		sep := -1
		for i, x := range f {
			if x == "-" {
				sep = i
				break
			}
		}
		if sep < 5 || len(f) < sep+3 || f[4] != point {
			continue
		}
		found = mount{MajMin: f[2], Point: f[4], FSType: f[sep+1], Source: f[sep+2]}
		ok = true
	}
	return found, ok
}

// blockName returns the kernel name (e.g. vda3) of a mount's device.
func blockName(c *Context, m mount) string {
	if target, err := c.Root.Readlink("/sys/dev/block/" + m.MajMin); err == nil {
		return path.Base(target)
	}
	if strings.HasPrefix(m.Source, "/dev/") {
		if real, err := filepath.EvalSymlinks(c.Root.Path(m.Source)); err == nil {
			return filepath.Base(real)
		}
		return path.Base(m.Source)
	}
	return ""
}

func readInt(c *Context, p string) (int64, bool) {
	s := c.Root.ReadString(p)
	if s == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}

func runGrowpart(c *Context) error {
	gp := c.Cfg.Map("growpart")
	mode := "auto"
	if v, ok := gp["mode"]; ok {
		if s, isStr := config.AsString(v); isStr {
			mode = strings.ToLower(s)
		}
		if b, isBool := v.(bool); isBool && !b {
			mode = "off"
		}
	}
	if mode == "off" || mode == "false" {
		return nil
	}
	if mode != "auto" && mode != "growpart" && mode != "gpart" {
		c.Log.Warnf("growpart mode %q is not supported; using auto", mode)
	}
	devices := config.AsStringList(gp["devices"], false)
	if _, set := gp["devices"]; !set {
		devices = []string{"/"}
	}
	for _, dev := range devices {
		if err := growOne(c, dev); err != nil {
			return fmt.Errorf("growpart %s: %w", dev, err)
		}
	}
	return nil
}

func growOne(c *Context, dev string) error {
	var name string
	if strings.HasPrefix(dev, "/dev/") {
		name = path.Base(dev)
		if real, err := filepath.EvalSymlinks(c.Root.Path(dev)); err == nil {
			name = filepath.Base(real)
		}
	} else {
		m, ok := findMount(c, dev)
		if !ok {
			return fmt.Errorf("%s is not a mount point", dev)
		}
		name = blockName(c, m)
	}
	if name == "" {
		c.Log.Infof("growpart: cannot determine the block device for %s; skipped", dev)
		return nil
	}
	sys := "/sys/class/block/" + name
	partNo, ok := readInt(c, sys+"/partition")
	if !ok {
		c.Log.Infof("growpart: %s is not a partition; skipped", name)
		return nil
	}
	link, err := c.Root.Readlink(sys)
	if err != nil {
		return fmt.Errorf("resolving %s: %w", sys, err)
	}
	disk := path.Base(path.Dir(link))
	start, ok1 := readInt(c, sys+"/start")
	size, ok2 := readInt(c, sys+"/size")
	diskSize, ok3 := readInt(c, "/sys/class/block/"+disk+"/size")
	if !ok1 || !ok2 || !ok3 {
		return fmt.Errorf("incomplete sysfs information for %s", name)
	}
	others, _ := c.Root.Glob("/sys/class/block/" + disk + "/*/partition")
	for _, p := range others {
		dir := path.Dir(p)
		if path.Base(dir) == name {
			continue
		}
		if s, ok := readInt(c, dir+"/start"); ok && s > start {
			c.Log.Infof("growpart: %s is not the last partition on %s; skipped", name, disk)
			return nil
		}
	}
	// Leave room for the GPT backup header (33 sectors) plus alignment slack.
	free := diskSize - (start + size)
	if free <= 34+2048 {
		c.Log.Infof("growpart: %s already uses all of %s", name, disk)
		return nil
	}
	diskDev := "/dev/" + disk
	dump, err := c.Exec(runner.Cmd{Name: "sfdisk", Args: []string{"--dump", diskDev}})
	if err != nil {
		return err
	}
	if strings.Contains(string(dump.Stdout), "label: gpt") {
		// After a disk resize the backup GPT header is no longer at the end.
		if _, err := c.Exec(runner.Cmd{Name: "sfdisk", Args: []string{"--relocate", "gpt-bak-std", diskDev}}); err != nil {
			return err
		}
	}
	n := strconv.FormatInt(partNo, 10)
	if _, err := c.Exec(runner.Cmd{
		Name:  "sfdisk",
		Args:  []string{"--no-reread", "--no-tell-kernel", "-N", n, diskDev},
		Stdin: []byte(", +\n"),
	}); err != nil {
		return err
	}
	if _, err := c.Exec(runner.Cmd{Name: "partx", Args: []string{"--update", "--nr", n, diskDev}}); err != nil {
		return err
	}
	c.Log.Infof("growpart: grew %s on %s by %d MiB", name, disk, free*512/(1<<20))
	return nil
}

func runResizefs(c *Context) error {
	if v, ok := c.Cfg.Get("resize_rootfs"); ok {
		if s, isStr := v.(string); !(isStr && strings.EqualFold(s, "noblock")) && !config.AsBool(v, true) {
			return nil
		}
	}
	m, ok := findMount(c, "/")
	if !ok {
		c.Log.Infof("resizefs: / not found in mountinfo; skipped")
		return nil
	}
	name := blockName(c, m)
	var cmd runner.Cmd
	switch m.FSType {
	case "ext2", "ext3", "ext4":
		if name == "" {
			c.Log.Infof("resizefs: cannot determine the root device; skipped")
			return nil
		}
		cmd = runner.Cmd{Name: "resize2fs", Args: []string{"/dev/" + name}}
	case "xfs":
		cmd = runner.Cmd{Name: "xfs_growfs", Args: []string{"/"}}
	case "btrfs":
		cmd = runner.Cmd{Name: "btrfs", Args: []string{"filesystem", "resize", "max", "/"}}
	default:
		c.Log.Infof("resizefs: %s filesystems are not resized", m.FSType)
		return nil
	}
	_, err := c.Exec(cmd)
	return err
}
