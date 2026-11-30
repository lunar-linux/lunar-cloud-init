# Supported cloud-config keys

Generated from the module registry by `go test ./internal/modules -update`; do not edit by hand.

Any other top-level key is ignored with a warning, which shows up on the console, in `cloud-init status --long` and makes `cloud-init status` exit 2.

User-data must be `#cloud-config` or a `#!` script (run once per instance in the final stage). Multipart MIME, `#include`, gzip, jinja templates and vendor-data are not supported yet.

| Key | Module | Stage | Frequency | Notes |
|---|---|---|---|---|
| `autoinstall` | - | all | - | Unattended install settings, read by `cloud-init installer-plan` on the Lunar installer ISO. Ignored without a warning on an installed system. |
| `bootcmd` | bootcmd | network | always | Commands run on every boot in the network stage (string: shell line, list: argv). |
| `chpasswd` | set_passwords | network | once-per-instance | `expire` (default true; only applied to plain-text passwords), `users: [{name, password, type: hash\|text}]`, legacy `list`. Random passwords are not supported. |
| `disable_root` | ssh | network | once-per-instance | Default true: root's authorized_keys get a command that tells the user to log in as the default user. |
| `disable_root_opts` | ssh | network | once-per-instance | authorized_keys options used when `disable_root` is true (`$USER`, `$DISABLE_USER` are substituted). |
| `fqdn` | set_hostname | local | once-per-instance | Fully qualified name, used in /etc/hosts. |
| `groups` | users_groups | network | once-per-instance | Group names, or `{group: [members]}` mappings. |
| `growpart` | growpart | local | always | `mode: auto\|off`, `devices: ["/"]`. Grows the partition with sfdisk + partx; the partition must be the last one on the disk. |
| `hostname` | set_hostname | local | once-per-instance | Short host name; falls back to meta-data `local-hostname`. |
| `lunar` | - | all | - | Lunar-specific settings: `allow_package_upgrade` (default false). |
| `manage_etc_hosts` | update_etc_hosts | local | always | `true` renders /etc/cloud/templates/hosts.lunar.tmpl every boot; `localhost` only updates the 127.0.1.1 line. |
| `network` | network | local | always | `network: {config: disabled}` stops cloud-init from writing network configuration. |
| `package_update` | package_update_upgrade | final | once-per-instance | Treated like `package_upgrade`. |
| `package_upgrade` | package_update_upgrade | final | once-per-instance | Skipped unless `lunar: {allow_package_upgrade: true}` (it rebuilds every module from source); then `lin moonbase && lunar update` runs in the background. |
| `password` | set_passwords | network | once-per-instance | Password for the default user (plain text or crypt hash; Proxmox sends a hash). |
| `prefer_fqdn_over_hostname` | set_hostname | local | once-per-instance | `true` writes the fqdn to /etc/hostname. |
| `preserve_hostname` | set_hostname | local | once-per-instance | `true` leaves /etc/hostname alone. |
| `resize_rootfs` | resizefs | local | always | `true` (default), `false` or `noblock` (treated as `true`). ext2/3/4 via resize2fs, xfs via xfs_growfs, btrfs via `btrfs filesystem resize`. |
| `runcmd` | runcmd | final | once-per-instance | Commands run once per instance in the final stage. |
| `ssh_authorized_keys` | ssh | network | once-per-instance | Keys for the default user (and, prefixed by `disable_root_opts`, for root). |
| `ssh_deletekeys` | ssh | network | once-per-instance | Delete SSH host keys on a new instance (default true). |
| `ssh_genkeytypes` | ssh | network | once-per-instance | Host key types to generate (default `[rsa, ecdsa, ed25519]`). |
| `ssh_pwauth` | set_passwords | network | once-per-instance | `true`, `false` or `unchanged`. Written to /etc/ssh/sshd_config.d/50-cloud-init.conf, or, when sshd_config has no Include of sshd_config.d (configs kept across upgrades), set in sshd_config itself. Lunar default: false. |
| `system_info` | - | all | - | `default_user` (merged field by field across config files). |
| `timezone` | timezone | network | once-per-instance | Zone name under /usr/share/zoneinfo; /etc/localtime is linked to it. |
| `user` | users_groups | network | once-per-instance | Overrides the default user: a string replaces the name, a mapping merges fields (Proxmox's *User* field). |
| `users` | users_groups | network | once-per-instance | `default`, names, or mappings with `name`, `gecos`, `groups`, `primary_group`, `shell`, `homedir`, `uid`, `system`, `no_create_home`, `lock_passwd`, `passwd`/`hashed_passwd`, `plain_text_passwd`, `ssh_authorized_keys`, `sudo`. `doas` and `snapuser` are not supported. |
| `write_files` | write_files | network | once-per-instance | `path`, `content`, `encoding` (b64, gzip, gz+b64), `owner`, `permissions`, `append`, `defer`. `source` is not supported. |
