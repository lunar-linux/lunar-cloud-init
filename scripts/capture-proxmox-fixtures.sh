#!/bin/bash
# Capture Proxmox-generated NoCloud seeds into testdata/proxmox/<case>/.
#
# Uses the Proxmox API (token auth). The VM needs a cloud-init drive; its
# cloud-init settings are rewritten for every case, so use a scratch VM.
#
#   PVE_URL=https://pve.example:8006 PVE_TOKEN_ID='user@realm!id' \
#   PVE_TOKEN_SECRET=... PVE_NODE=pve-home-05 PVE_VMID=141 \
#   scripts/capture-proxmox-fixtures.sh
#
# Requires: curl, python3. Token privileges: VM.Audit, VM.Config.Cloudinit.
# SSH keys used are throwaway keys generated for the fixtures.
set -euo pipefail

: "${PVE_URL:?}" "${PVE_TOKEN_ID:?}" "${PVE_TOKEN_SECRET:?}" "${PVE_NODE:?}" "${PVE_VMID:?}"
OUT=${OUT:-$(dirname "$0")/../testdata/proxmox}
API="$PVE_URL/api2/json/nodes/$PVE_NODE/qemu/$PVE_VMID"
AUTH="Authorization: PVEAPIToken=$PVE_TOKEN_ID=$PVE_TOKEN_SECRET"
KEY1='ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFn8SoN7C9XW/DPu0hiy7iVT5G05QZ4D/tNAb7css8wM fixture@lunar-cloud-init'
KEY2='ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKO/pPDBfC7dWB0rFLaXNAYgYuQl2l8+dPOKMHPJxREK fixture2@lunar-cloud-init'

urlenc() { python3 -c 'import sys,urllib.parse; print(urllib.parse.quote(sys.argv[1], safe=""))' "$1"; }

set_config() {
	local args=()
	for kv in "$@"; do args+=(--data-urlencode "$kv"); done
	curl -fsS -X PUT -H "$AUTH" "${args[@]}" "$API/config" >/dev/null
}

dump() {
	curl -fsS -G -H "$AUTH" --data-urlencode "type=$1" "$API/cloudinit/dump" |
		python3 -c 'import json,sys; sys.stdout.write(json.load(sys.stdin)["data"])'
}

capture() {
	local name=$1; shift
	[ $# -gt 0 ] && set_config "$@"
	mkdir -p "$OUT/$name"
	dump meta >"$OUT/$name/meta-data"
	dump user >"$OUT/$name/user-data"
	dump network >"$OUT/$name/network-config"
	echo "captured $name"
}

KEYS=$(printf '%s\n%s\n' "$KEY1" "$KEY2")

capture dhcp-user-keys ciuser=lunar "sshkeys=$(urlenc "$KEYS")" ciupgrade=1 ipconfig0=ip=dhcp
capture static4 ipconfig0=ip=192.168.210.50/24,gw=192.168.210.1 searchdomain=example.com
capture static6 ipconfig0=ip6=2001:db8:210::50/64,gw6=2001:db8:210::1
capture dualstack ipconfig0=ip=192.168.210.50/24,gw=192.168.210.1,ip6=2001:db8:210::50/64,gw6=2001:db8:210::1
capture slaac ipconfig0=ip=dhcp,ip6=auto
capture dhcp6 ipconfig0=ip=dhcp,ip6=dhcp
capture no-user delete=ciuser,sshkeys,searchdomain ipconfig0=ip=dhcp
capture password-only ciuser=admin cipassword=lunar-test-pw
capture no-upgrade ciupgrade=0 delete=cipassword ciuser=lunar
capture custom-user-keys-password ciuser=admin cipassword=lunar-test-pw "sshkeys=$(urlenc "$KEYS")" ciupgrade=1
capture multi-nic ipconfig0=ip=192.168.210.50/24,gw=192.168.210.1 ipconfig1=ip=10.99.0.5/24 ciuser=lunar delete=cipassword  # needs net1
