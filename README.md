# lunar-cloud-init

A small, cloud-init compatible first-boot agent for [Lunar Linux](https://lunar-linux.org),
written in Go. It reads **NoCloud** seeds, the format Proxmox VE generates from a VM's
*Cloud-Init* tab, and sets up users, passwords, SSH keys, hostname, network and disk size
the way Ubuntu or Debian cloud images do.

It ships as one static binary, `/usr/bin/cloud-init`, with upstream's command names,
file layout and systemd units, so habits and tooling carry over:

```
cloud-init status --wait --long
cloud-init clean --logs --machine-id     # turn a VM into a template
cloud-init query instance-id
```

It is not a port of upstream cloud-init. Only the keys in
[docs/supported-keys.md](docs/supported-keys.md) are implemented. Every other key is
ignored with a warning, which shows up on the console and in `cloud-init status --long`,
and makes `cloud-init status` exit 2. Nothing is skipped silently.

## How it works

| Unit                       | Stage                                | Does                                                                                                         |
|----------------------------|--------------------------------------|--------------------------------------------------------------------------------------------------------------|
| `cloud-init-local.service` | before networkd                      | find the seed, write networkd files, grow the root partition and filesystem, set the hostname and /etc/hosts |
| `cloud-init.service`       | after the network is up, before sshd | bootcmd, write_files, users and groups, passwords, sudo, SSH host keys and authorized keys, timezone         |
| `cloud-final.service`      | end of boot                          | package_upgrade (off by default), deferred write_files, runcmd, user-data scripts, summary                   |

The units are enabled on every Lunar system through a systemd preset. Without a seed
the local stage finds nothing within a few milliseconds and the later stages don't run.
The local stage pulls in `network-online.target` only when it finds a seed, so a system
without one never waits on `systemd-networkd-wait-online`.
Seeds are only looked for locally, and the agent never waits on the network:

1. `ds=nocloud;s=file:///path/` on the kernel command line or in the SMBIOS serial
2. `/var/lib/cloud/seed/nocloud/`
3. a filesystem labelled `cidata` or `CIDATA` (the Proxmox cloud-init drive)

State follows upstream: `/var/lib/cloud/instances/<instance-id>/`, semaphores, and
`/run/cloud-init/status.json`. Proxmox derives the instance-id from the cloud-init
settings, so changing them in the UI makes the next boot a new instance. Users, keys,
hostname and network are applied again, and the SSH host keys are regenerated
(`ssh_deletekeys: false` keeps them).

### Lunar specifics

- **Default user** `lunar` (groups wheel and adm, passwordless sudo). The password is
  disabled with `*` rather than locked with `!`, so key logins keep working even when
  sshd runs without PAM.
- **SSH password authentication is off by default** (`ssh_pwauth: false`, through
  `/etc/ssh/sshd_config.d/50-cloud-init.conf`). A password set in Proxmox works on the
  console.
- **`package_upgrade`**, which Proxmox enables by default, is skipped and logged. On a
  source-based distribution it would rebuild everything on every clone. Enable it with
  `lunar: {allow_package_upgrade: true}`.
- **Network** is written as systemd-networkd `.network` files that match NICs by MAC.
  Proxmox calls them `eth0`, but Lunar uses predictable names. Version 2 configs can
  also match by `name` and `driver` (globs, as in networkd); other `match` keys are
  skipped with a warning. DNS goes through
  systemd-resolved. If network-config has no interfaces, which is what Proxmox sends
  when no IP is configured, the first NIC uses DHCP. `network: {config: disabled}`
  turns all of this off.

## Unattended installs (`installer-plan`)

On the Lunar installer ISO, `cloud-init installer-plan --out DIR` reads the seed's
`autoinstall:` section (Ubuntu's field names, schema version 1), checks it, picks the
install disk and writes a plan for `lunar-autoinstall`:

| File                                    | Content                                                                                                                                                                      |
|-----------------------------------------|------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| `plan.sh`                               | `KEY='value'` lines to source: `DISK`, `SWAP_SIZE_MB`, `KEYMAP`, `ILANG`, `TZ`, `SSHD`, `SHUTDOWN`, `CPU`, `CONSOLE_ARGS`, `INSTANCE_ID`, `AUTOINSTALL_FLAG`, `PLAN_VERSION` |
| `seed/meta-data`, `seed/network-config` | copied from the seed unchanged                                                                                                                                               |
| `seed/user-data`                        | cloud-config for the installed system, without `autoinstall:`                                                                                                                |
| `late-commands.sh`                      | the late-commands, one per line                                                                                                                                              |
| `summary.txt`                           | disk, layout, settings, users and key fingerprints                                                                                                                           |

Exit status: 0 plan written; 1 invalid seed (every problem is listed and nothing is
written); 2 no seed, or a seed without `autoinstall:`. Unlike the first-boot stages,
any unknown key is an error here, so a typo never reaches the disk. On an installed
system, a top-level `autoinstall:` key is ignored without a warning.

The schema and the installer side are documented in lunar-iso (`docs/autoinstall.md`).

## Building

```
make build          # static linux/amd64 ./cloud-init
make test           # go vet + go test -race
make update-golden  # accept intended output changes (golden files, supported-keys.md)
make release VERSION=0.1.0
```

The tests run all three stages against a fake root populated with seeds captured
from a real Proxmox VE 9.1 (`testdata/proxmox/`). The system tools the agent calls
are emulated, and the files it writes and the commands it runs are compared with
`testdata/golden/`. `scripts/capture-proxmox-fixtures.sh` captures the seeds again.

Lunar installs the release tarball through the `lunar-cloud-init` module in
moonbase-core.
