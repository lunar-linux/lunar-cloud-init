package modules

import (
	"fmt"
	"sort"
	"strings"
)

// keyDocs describes every supported key; docs/supported-keys.md is generated
// from it (see TestSupportedKeysDoc), so the published list can't drift.
var keyDocs = map[string]string{
	"network":                   "`network: {config: disabled}` stops cloud-init from writing network configuration.",
	"growpart":                  "`mode: auto|off`, `devices: [\"/\"]`. Grows the partition with sfdisk + partx; the partition must be the last one on the disk.",
	"resize_rootfs":             "`true` (default), `false` or `noblock` (treated as `true`). ext2/3/4 via resize2fs, xfs via xfs_growfs, btrfs via `btrfs filesystem resize`.",
	"hostname":                  "Short host name; falls back to meta-data `local-hostname`.",
	"fqdn":                      "Fully qualified name, used in /etc/hosts.",
	"preserve_hostname":         "`true` leaves /etc/hostname alone.",
	"prefer_fqdn_over_hostname": "`true` writes the fqdn to /etc/hostname.",
	"manage_etc_hosts":          "`true` renders /etc/cloud/templates/hosts.lunar.tmpl every boot; `localhost` only updates the 127.0.1.1 line.",
	"bootcmd":                   "Commands run on every boot in the network stage (string: shell line, list: argv).",
	"write_files":               "`path`, `content`, `encoding` (b64, gzip, gz+b64), `owner`, `permissions`, `append`, `defer`. `source` is not supported.",
	"users":                     "`default`, names, or mappings with `name`, `gecos`, `groups`, `primary_group`, `shell`, `homedir`, `uid`, `system`, `no_create_home`, `lock_passwd`, `passwd`/`hashed_passwd`, `plain_text_passwd`, `ssh_authorized_keys`, `sudo`. `doas` and `snapuser` are not supported.",
	"groups":                    "Group names, or `{group: [members]}` mappings.",
	"user":                      "Overrides the default user: a string replaces the name, a mapping merges fields (Proxmox's *User* field).",
	"password":                  "Password for the default user (plain text or crypt hash; Proxmox sends a hash).",
	"chpasswd":                  "`expire` (default true; only applied to plain-text passwords), `users: [{name, password, type: hash|text}]`, legacy `list`. Random passwords are not supported.",
	"ssh_pwauth":                "`true`, `false` or `unchanged`. Written to /etc/ssh/sshd_config.d/50-cloud-init.conf, or, when sshd_config has no Include of sshd_config.d (configs kept across upgrades), set in sshd_config itself. Lunar default: false.",
	"ssh_authorized_keys":       "Keys for the default user (and, prefixed by `disable_root_opts`, for root).",
	"ssh_deletekeys":            "Delete SSH host keys on a new instance (default true).",
	"ssh_genkeytypes":           "Host key types to generate (default `[rsa, ecdsa, ed25519]`).",
	"disable_root":              "Default true: root's authorized_keys get a command that tells the user to log in as the default user.",
	"disable_root_opts":         "authorized_keys options used when `disable_root` is true (`$USER`, `$DISABLE_USER` are substituted).",
	"timezone":                  "Zone name under /usr/share/zoneinfo; /etc/localtime is linked to it.",
	"package_upgrade":           "Skipped unless `lunar: {allow_package_upgrade: true}` (it rebuilds every module from source); then `lin moonbase && lunar update` runs in the background.",
	"package_update":            "Treated like `package_upgrade`.",
	"runcmd":                    "Commands run once per instance in the final stage.",
	"system_info":               "`default_user` (merged field by field across config files).",
	"lunar":                     "Lunar-specific settings: `allow_package_upgrade` (default false).",
	"autoinstall":               "Unattended install settings, read by `cloud-init installer-plan` on the Lunar installer ISO. Ignored without a warning on an installed system.",
}

// SupportedKeysMarkdown renders docs/supported-keys.md.
func SupportedKeysMarkdown() string {
	var b strings.Builder
	b.WriteString("# Supported cloud-config keys\n\n")
	b.WriteString("Generated from the module registry by `go test ./internal/modules -update`; do not edit by hand.\n\n")
	b.WriteString("Any other top-level key is ignored with a warning, which shows up on the console, in `cloud-init status --long` and makes `cloud-init status` exit 2.\n\n")
	b.WriteString("User-data must be `#cloud-config` or a `#!` script (run once per instance in the final stage). Multipart MIME, `#include`, gzip, jinja templates and vendor-data are not supported yet.\n\n")
	b.WriteString("| Key | Module | Stage | Frequency | Notes |\n|---|---|---|---|---|\n")
	type row struct{ key, module, stage, freq string }
	var rows []row
	for _, m := range All {
		for _, k := range m.Keys {
			rows = append(rows, row{k, m.Name, m.Stage.String(), string(m.Freq)})
		}
	}
	for _, k := range []string{"system_info", "lunar", "autoinstall"} {
		rows = append(rows, row{k, "-", "all", "-"})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].key < rows[j].key })
	for _, r := range rows {
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s |\n", r.key, r.module, r.stage, r.freq, strings.ReplaceAll(keyDocs[r.key], "|", `\|`))
	}
	return b.String()
}
