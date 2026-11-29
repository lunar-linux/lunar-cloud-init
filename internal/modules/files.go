package modules

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strconv"
	"strings"

	"github.com/lunar-linux/lunar-cloud-init/internal/config"
)

func runWriteFiles(c *Context) error         { return writeFiles(c, false) }
func runWriteFilesDeferred(c *Context) error { return writeFiles(c, true) }

func writeFiles(c *Context, deferred bool) error {
	for i, e := range c.Cfg.List("write_files") {
		m, ok := e.(map[string]any)
		if !ok {
			return fmt.Errorf("write_files[%d]: not a mapping", i)
		}
		if config.AsBool(m["defer"], false) != deferred {
			continue
		}
		if err := writeFile(c, config.Config(m)); err != nil {
			return fmt.Errorf("write_files[%d]: %w", i, err)
		}
	}
	return nil
}

func writeFile(c *Context, m config.Config) error {
	p, _ := m.String("path")
	p = strings.TrimSpace(p)
	if !path.IsAbs(p) {
		return fmt.Errorf("path %q is not absolute", p)
	}
	p = path.Clean(p)
	if m.Has("source") {
		c.Log.Warnf("write_files %s: 'source' is not supported; using 'content' only", p)
	}
	content, _ := m.String("content")
	enc, _ := m.String("encoding")
	data, err := decodeContent(content, enc)
	if err != nil {
		return fmt.Errorf("%s: %w", p, err)
	}
	mode := fs.FileMode(0o644)
	if v, ok := m.Get("permissions"); ok && v != nil {
		mode, err = parseMode(v)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
	}
	if m.Bool(false, "append") {
		err = c.Root.AppendFile(p, data, mode)
	} else {
		err = c.Root.WriteFile(p, data, mode)
	}
	if err != nil {
		return err
	}
	owner, _ := m.String("owner")
	uid, gid, err := resolveOwner(c.Root, owner)
	if err != nil {
		return fmt.Errorf("%s: owner: %w", p, err)
	}
	if err := c.Chown(c.Root.Path(p), uid, gid); err != nil {
		return fmt.Errorf("chown %s: %w", p, err)
	}
	c.Log.Infof("wrote %s (%d bytes, mode %#o)", p, len(data), mode)
	return nil
}

func decodeContent(content, enc string) ([]byte, error) {
	switch strings.ToLower(strings.TrimSpace(enc)) {
	case "", "text/plain":
		return []byte(content), nil
	case "b64", "base64":
		return base64.StdEncoding.DecodeString(strings.TrimSpace(content))
	case "gz", "gzip":
		return gunzip([]byte(content))
	case "gz+b64", "gz+base64", "gzip+b64", "gzip+base64":
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(content))
		if err != nil {
			return nil, err
		}
		return gunzip(raw)
	default:
		return nil, fmt.Errorf("unsupported encoding %q", enc)
	}
}

func gunzip(b []byte) ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

// parseMode accepts "0644"/"644"/"0o644" strings (octal) and YAML integers
// (YAML already turns an unquoted 0644 into 420).
func parseMode(v any) (fs.FileMode, error) {
	switch x := v.(type) {
	case int:
		if x < 0 || x > 0o7777 {
			return 0, fmt.Errorf("invalid permissions %d", x)
		}
		return fs.FileMode(x), nil
	case string:
		s := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(x), "0o"), "0O")
		n, err := strconv.ParseUint(s, 8, 32)
		if err != nil || n > 0o7777 {
			return 0, fmt.Errorf("invalid permissions %q", x)
		}
		return fs.FileMode(n), nil
	}
	return 0, fmt.Errorf("invalid permissions %v", v)
}
