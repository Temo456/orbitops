#!/bin/bash
# Internal second stage. Only the unpacker creates this private directory.
set -euo pipefail
umask 022
die() { echo "OrbitOps: $*" >&2; exit 1; }
work=${0%/*}
[[ $work =~ ^/usr/local/bin/\.orbitops-setup\.[a-zA-Z0-9]{8}$ && -x $work/orbitops ]] || die '请直接使用 .run 安装包'
if [[ $1 == delayed ]]; then
    trap 'rm -rf -- "$work"' EXIT
    sleep 5
fi
shift
exec 9>/run/orbitops-install.lock
flock -n 9 || die '已有安装任务正在运行'

exe=/usr/local/bin/orbitops
unit=/etc/systemd/system/orbitops.service
profile='@PROFILE@'
account=${SUDO_USER:-root}
data=''
args=()
fresh=0
if [[ -L $unit || -L $exe ]]; then
    die '检测到自定义软链接，请手动安装'
elif [[ -f $unit ]]; then
    [[ -f $exe && -x $exe ]] || die '已有服务缺少可执行文件，请检查服务配置'
    [[ $# == 0 ]] || die '升级将沿用现有配置，请省略首次安装参数'
else
    [[ ! -e $exe && ! -e $unit && ! -e $unit.d && ! -L $unit.d ]] || die '已有程序或服务配置，请先检查，未覆盖文件'
    [[ $(systemctl show -p LoadState orbitops.service) == LoadState=not-found ]] || die '检测到其他来源的服务，请手动安装'
    fresh=1
    selected=''
    while (( $# )); do
        case $1 in
            --local|--remote)
                [[ -z $selected ]] || die '只能选择一种监听模式'
                selected=$1
                profile=${1#--} ;;
            --user|--data)
                [[ $# -ge 2 && -n $2 && $2 != -* ]] || die "$1 需要参数"
                if [[ $1 == --user ]]; then account=$2; else data=$2; fi
                args+=("$1" "$2")
                shift ;;
            *) die "未知参数 $1，请查看 --help" ;;
        esac
        shift
    done
    if [[ $profile != local ]]; then args+=("-$profile"); fi
fi

running() {
    local pid
    systemctl is-active --quiet orbitops || return 1
    pid=$(systemctl show -p MainPID orbitops) || return 1
    pid=${pid#MainPID=}
    [[ $pid =~ ^[1-9][0-9]*$ && /proc/$pid/exe -ef $exe ]]
}

verify() {
    local attempt
    for attempt in 1 2 3 4 5; do
        sleep 1
        running || continue
        # Upgrades may keep custom IPs, ports, TLS or a reverse proxy.
        # Probe known fresh listeners only. Never read credentials or disable TLS.
        if (( fresh )) && command -v curl >/dev/null; then
            local port=@PORT@
            if [[ $profile == '@PROFILE@' ]]; then port=@PROFILE_PORT@; fi
            curl -qfsS --noproxy '*' --max-time 3 "http://127.0.0.1:$port/orbitops-api/health" |
                grep -q '"service":"OrbitOps"' || continue
        fi
        return 0
    done
    return 1
}

backup=''
if (( !fresh )); then
    if cmp -s "$work/orbitops" "$exe" && running; then
        echo 'OrbitOps 已是当前版本，服务运行正常，无需重启。'
        exit 0
    fi
    mkdir -p /var/backups/orbitops
    backup=$(mktemp -d /var/backups/orbitops/upgrade.XXXXXXXX)/orbitops
    cp -p "$exe" "$backup"
    cmp "$backup" "$exe"
    echo "旧版已备份至 $backup"
fi

apply_update() {
    "$work/orbitops" install-service "${args[@]}" >"$work/install.log" || return 1
    cmp "$work/orbitops" "$exe" || return 1
    if (( fresh )); then
        systemctl start orbitops || return 1
    else
        systemctl restart orbitops || return 1
    fi
    verify || return 1
    if (( fresh )); then systemctl enable orbitops || return 1; fi
}

if ! apply_update; then
    echo '安装未完成。查看日志请用 sudo journalctl -u orbitops -n 40 --no-pager' >&2
    if (( fresh )); then
        # A failed first run must not leave a restart loop or a partial install.
        if [[ -f $exe ]] && cmp -s "$work/orbitops" "$exe"; then
            if [[ -f $unit ]]; then
                systemctl stop orbitops
                systemctl disable orbitops
            fi
            rm -f -- "$unit" "$exe"
            if [[ $profile != local ]]; then
                rm -f -- "$unit.d/$profile.conf"
                rmdir "$unit.d" 2>/dev/null || true
            fi
            systemctl daemon-reload
        fi
    elif ! cmp -s "$backup" "$exe"; then
        cp -p "$backup" "$work/restore"
        mv -f -- "$work/restore" "$exe"
        systemctl daemon-reload
        systemctl reset-failed orbitops || true
        systemctl restart orbitops
        verify || die "旧版已还原但未启动，请检查日志和 $backup"
        echo '已回滚并启动旧版本。' >&2
    fi
    exit 1
fi

echo 'OrbitOps 服务运行正常。查看状态请用 sudo systemctl status orbitops --no-pager'
if (( fresh )); then
    echo '已设置开机自启。'
    case $profile in
        local) echo '控制台 http://127.0.0.1:@PORT@/' ;;
        remote) echo '控制台 http://服务器IP:@PORT@/，请限制访问并使用 HTTPS 代理。' ;;
        *) echo '@PROFILE_HINT@' ;;
    esac
    printf '在服务器上查看登录令牌请运行 sudo -H -u %q /usr/local/bin/orbitops' "$account"
    if [[ -n $data ]]; then printf ' -data %q' "$data"; fi
    printf ' -show-token\n'
else
    echo '已保留原有配置、数据和开机自启设置，请用原令牌重新登录。'
fi
