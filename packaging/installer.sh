#!/bin/sh
# build.py appends a gzip archive after the final exit.
set -eu
die() { printf 'OrbitOps: %s\n' "$*" >&2; exit 1; }

case ${1-} in
  --help|-h)
    cat <<'HELP'
OrbitOps · Linux 离线安装与升级（x86_64 / ARM64）
  sudo sh ./@FILE@                      安装或升级
  sh ./@FILE@ --check                   仅校验内置文件
  sh ./@FILE@ --licenses                查看许可证

首次安装@DEFAULT@，启动服务并设置开机自启。
  --local                  仅本机访问
  --remote                 监听所有 IPv4 网卡，请自行限制访问
  --user 账户              默认使用调用 sudo 的用户，直接以 root 执行时使用 root
  --data 绝对路径          默认使用运行账户的 ~/.orbitops

已有服务请直接运行安装包。升级保留服务配置和数据，重启后需重新登录。
仅升级时可加 --background 让 systemd 独立完成更新，稍后查看任务日志。
HELP
    exit 0 ;;
  --check|--licenses) [ "$#" -eq 1 ] || die "检查模式不接受额外参数"; mode=$1 ;;
  *) mode=install ;;
esac

if [ "$mode" = install ]; then
    [ "$(uname -s)" = Linux ] || die "请在 Linux 上运行"
    case $(uname -m) in
        x86_64|amd64) arch=amd64 ;;
        aarch64|arm64) arch=arm64 ;;
        *) die "不支持的处理器架构 $(uname -m)" ;;
    esac
    [ "$(id -u)" = 0 ] || die "请用 sudo sh $0 执行"
    PATH=/usr/sbin:/usr/bin:/sbin:/bin
    export PATH
    [ -d /run/systemd/system ] || die "需要正在运行的 systemd"
    for tool in systemctl flock bash cmp; do
        command -v "$tool" >/dev/null || die "缺少 $tool"
    done
    # Staging here also works on hosts with a noexec /tmp.
    mkdir -p /usr/local/bin
    parent=/usr/local/bin
else
    parent=${TMPDIR:-/tmp}
fi
work=$(mktemp -d "$parent/.orbitops-setup.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
trap 'exit 1' HUP INT TERM
tail -n +@START@ -- "$0" > "$work/files.tar.gz"
actual=$(sha256sum "$work/files.tar.gz")
[ "${actual%% *}" = '@DIGEST@' ] || die "安装包损坏，请重新传输原文件"

case "$mode" in
    --check)
        tar -tzf "$work/files.tar.gz" >/dev/null
        echo 'OrbitOps · amd64 + arm64 · SHA-256 OK'
        exit 0 ;;
    --licenses)
        tar -xOzf "$work/files.tar.gz" LICENSE LICENSE-mvdan-sh.txt
        exit 0 ;;
esac

echo "OrbitOps · Linux $arch · SHA-256 OK"
tar -xzf "$work/files.tar.gz" -C "$work" apply.sh "orbitops-$arch"
mv "$work/orbitops-$arch" "$work/orbitops"
chmod 755 "$work/orbitops"
rm -f "$work/files.tar.gz"

# A restart kills child processes of orbitops.service, including an in-app
# installer. Hand the verified copy to a separate, short-lived systemd unit.
if [ "${1-}" = --background ] || grep -Eq '/orbitops\.service(/|$)' /proc/self/cgroup; then
    [ "${1-}" != --background ] || shift
    [ "$#" = 0 ] && [ -f /etc/systemd/system/orbitops.service ] || die "后台升级仅适用于已有服务，请省略其他参数"
    job=orbitops-upgrade-${work##*.}
    systemd-run --unit="$job" /bin/bash "$work/apply.sh" delayed
    trap - EXIT
    echo "已提交后台升级，稍后查看 sudo journalctl -u $job --no-pager"
else
    /bin/bash "$work/apply.sh" direct "$@"
fi
exit 0
