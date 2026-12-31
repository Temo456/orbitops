#!/usr/bin/env bash
# This test writes real systemd files. Run only on a disposable hosted runner.
set -euo pipefail

if [[ ${GITHUB_ACTIONS:-} != true || ${ORBITOPS_TEST_RUNNER:-} != github-hosted ||
      ${RUNNER_OS:-} != Linux || $EUID == 0 || ! -d /run/systemd/system ]] ||
   ! grep -qx 'ID=ubuntu' /etc/os-release; then
    echo 'Installer integration tests require a GitHub-hosted Ubuntu runner.' >&2
    exit 1
fi

pkg=dist/public/orbitops-install.run
binary=/usr/local/bin/orbitops
unit=/etc/systemd/system/orbitops.service
guard=/run/systemd/system/orbitops.service.d
check_fresh() {
    for path in "$binary" "$unit" "$unit.d" "$guard"; do
        if [[ -e $path || -L $path ]]; then
            echo "Refusing to touch an existing installation at $path" >&2
            exit 1
        fi
    done
    [[ $(systemctl show orbitops.service -p LoadState --value) == not-found ]]
}

check_fresh
work=$(mktemp -d "$RUNNER_TEMP/orbitops.XXXXXXXX")
data="$work/private data"
sh "$pkg" --check
# Damage the compressed payload, leaving the shell launcher intact.
python3 - "$pkg" "$work/broken.run" <<'PY'
from pathlib import Path
import sys
data = bytearray(Path(sys.argv[1]).read_bytes())
for i in (len(data) // 4, 3 * len(data) // 4):
    data[i] ^= 1
Path(sys.argv[2]).write_bytes(data)
PY
if sh "$work/broken.run" --check; then
    echo 'A corrupt installer passed verification' >&2
    exit 1
fi
check_fresh

check_service() {
    systemctl is-enabled --quiet orbitops.service
    systemctl is-active --quiet orbitops.service
    [[ $(systemctl show orbitops.service -p User --value) == "$(id -un)" ]]
    curl -fsS --max-time 3 --retry 4 --retry-connrefused http://127.0.0.1:17650/orbitops-api/health |
        python3 -c 'import json, sys; s=json.load(sys.stdin); assert s["service"]=="OrbitOps" and s["status"]=="ok"'
    local pid
    pid=$(systemctl show orbitops.service -p MainPID --value)
    sudo test "/proc/$pid/exe" -ef "$binary"
}

trap 'sudo systemctl disable --now orbitops.service >/dev/null 2>&1 || true' EXIT
sudo sh "$pkg" --data "$data"
check_service
[[ -x $binary && -s "$data/token" ]]
[[ $(stat -c '%a' "$data/token") == 600 ]]
before=$(sha256sum "$unit" "$data/token")
pid=$(systemctl show orbitops.service -p MainPID --value)
[[ $pid != 0 ]]

# Re-running the same package must not clear active sessions or change the data path.
sudo sh "$pkg"
check_service
[[ $(systemctl show orbitops.service -p MainPID --value) == "$pid" ]]
[[ $(sha256sum "$unit" "$data/token") == "$before" ]]

# A trailing byte keeps the ELF runnable while simulating a different build.
cp "$binary" "$work/new"
cp "$binary" "$work/old"
printf '\n' >> "$work/old"
sudo "$work/old" install-service
sudo systemctl restart orbitops.service
check_service
old_pid=$(systemctl show orbitops.service -p MainPID --value)

# Reject only the replacement until the installer restores the previous binary.
sudo mkdir "$guard"
sudo tee "$guard/test.conf" >/dev/null <<EOF
[Unit]
StartLimitIntervalSec=0
[Service]
Restart=no
ExecStartPre=/usr/bin/cmp -s $binary "$work/old"
EOF
sudo systemctl daemon-reload
if sudo sh "$pkg"; then
    echo 'Upgrade unexpectedly succeeded with a failing startup check' >&2
    exit 1
fi
check_service
[[ $(systemctl show orbitops.service -p MainPID --value) != "$old_pid" ]]
cmp "$binary" "$work/old"
[[ $(sha256sum "$unit" "$data/token") == "$before" ]]

sudo unlink "$guard/test.conf"
sudo rmdir "$guard"
sudo systemctl daemon-reload
sudo sh "$pkg"
check_service
cmp "$binary" "$work/new"
[[ $(sha256sum "$unit" "$data/token") == "$before" ]]
echo 'Installer verification, first boot, repeat install, rollback and upgrade passed.'
