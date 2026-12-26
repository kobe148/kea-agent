#!/bin/zsh -f
# macOS Finder launcher. Only start the local service. Opening the console
# in the right Chrome profile is a separate user action. Keep --no-open
# for existing callers. Ctrl+C or a closing terminal stops our child.
set -eu
unsetopt BG_NICE
cd -- "${0:A:h}"
if (( $# > 1 )) || [[ -n "${1-}" && "${1-}" != --no-open ]]; then
  print -u2 'Usage: ./Kea.command [--no-open]'
  exit 2
fi
if [[ ! -x bin/kea ]]; then
  print -u2 '请先在项目根目录运行 make build，再双击 Kea.command。'
  exit 1
fi
if [[ ! -e var-ui && ! -L var-ui ]]; then
  ./bin/kea init -dir var-ui -workflow-examples
fi
if [[ -L var-ui || ! -d var-ui || ! -f var-ui/owner.token || -L var-ui/owner.token ]]; then
  print -u2 '请检查 var-ui 私有目录和登录文件。不会重置已有配置。'
  exit 1
fi

# Only advertise the address after our own child binds the port. Never
# send credentials to, or probe, a different process already using it.
coproc exec ./bin/kea serve -dir var-ui -addr 127.0.0.1:8090 -workers 2
kea_pid=$!
stop_kea_console() {
  trap - INT HUP TERM
  kill -TERM "$kea_pid" 2>/dev/null || true
  wait "$kea_pid" 2>/dev/null || true
}
trap 'stop_kea_console; exit 0' INT HUP TERM
url=http://127.0.0.1:8090
if ! IFS= read -rp line || [[ "$line" != "Kea listening on $url with 2 workers" ]]; then
  stop_kea_console
  print -u2 '未启动新实例。请检查端口 8090 是否已占用，以及 var-ui 配置是否正确。'
  exit 1
fi
print -r -- "Kea 控制台  $url/"
print -r -- '请在已打开的 Chrome 中手动访问控制台。'
print -r -- "请选择令牌文件  $PWD/var-ui/owner.token"
print -r -- '保留本窗口，按 Ctrl+C 停止服务。'
wait "$kea_pid"
