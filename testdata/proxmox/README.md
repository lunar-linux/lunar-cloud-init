# Proxmox NoCloud fixtures

Captured from Proxmox VE 9.1.9 (`GET /nodes/<node>/qemu/<vmid>/cloudinit/dump`)
on 2026-11-29 with `scripts/capture-proxmox-fixtures.sh`. `defaults` comes from
a VM with no cloud-init settings at all.

The SSH keys are throwaway keys generated for these fixtures; the password
hash is for `lunar-test-pw`.

Notes on what Proxmox generates:
- Without `ipconfigN` there is **no** `physical` entry, only `nameserver`.
- Interfaces are named `eth0`, `eth1`, … and always carry `mac_address`.
- Subnet types seen: `dhcp4`, `static`, `static6`, `dhcp6`, `ipv6_slaac`.
- `package_upgrade: true` is present unless `ciupgrade=0`.
- The instance-id changes whenever any cloud-init setting changes.
