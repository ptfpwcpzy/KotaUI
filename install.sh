#!/bin/sh
set -eu

# ---------------- 样式 ----------------
if [ -t 2 ] && [ -z "${NO_COLOR:-}" ]; then
  TTY=1
  _e=$(printf '\033')
  C_RST="${_e}[0m"; C_BOLD="${_e}[1m"; C_DIM="${_e}[2m"
  C_GREEN="${_e}[32m"; C_CYAN="${_e}[36m"; C_YELLOW="${_e}[33m"; C_RED="${_e}[31m"
  C_B1="${_e}[38;5;87m"; C_B2="${_e}[38;5;81m"; C_B3="${_e}[38;5;75m"
  C_B4="${_e}[38;5;99m"; C_B5="${_e}[38;5;141m"; C_B6="${_e}[38;5;177m"
  unset _e
else
  C_RST=''; C_BOLD=''; C_DIM=''
  C_GREEN=''; C_CYAN=''; C_YELLOW=''; C_RED=''
  C_B1=''; C_B2=''; C_B3=''; C_B4=''; C_B5=''; C_B6=''
  TTY=0
fi

# ---------------- Banner ----------------
banner_k='██   ██
██  ██ 
████   
████   
██  ██ 
██   ██'
banner_o=' ██████ 
██    ██
██    ██
██    ██
██    ██
 ██████ '
banner_t='████████
   ██   
   ██   
   ██   
   ██   
   ██   '
banner_a='   ██   
  ████  
 ██  ██ 
████████
██    ██
██    ██'
banner_u='██    ██
██    ██
██    ██
██    ██
██    ██
 ██████ '
banner_i='████████
   ██   
   ██   
   ██   
   ██   
████████'
banner_art(){
  case "$1" in
    k) printf '%s\n' "$banner_k";;
    o) printf '%s\n' "$banner_o";;
    t) printf '%s\n' "$banner_t";;
    a) printf '%s\n' "$banner_a";;
    u) printf '%s\n' "$banner_u";;
    i) printf '%s\n' "$banner_i";;
  esac
}
print_banner(){
  cols=$(tput cols 2>/dev/null || echo 80)
  case "$cols" in ''|*[!0-9]*) cols=80;; esac
  if [ "$cols" -lt 60 ]; then
    ti=$(( (cols - 22) / 2 ))
    [ "$ti" -lt 0 ] && ti=0
    tpad=$(printf '%*s' "$ti" '')
    printf '%s%s轻量 sing-box 管理面板%s\n' "$tpad" "$C_DIM" "$C_RST" >&2
    return 0
  fi
  indent=2
  if [ "$cols" -gt 63 ]; then indent=$(( (cols - 59) / 2 )); fi
  pad=$(printf '%*s' "$indent" '')
  row=1
  while [ "$row" -le 6 ]; do
    line="$pad"
    for L in k o t a u i; do
      ln=$(banner_art "$L" | sed -n "${row}p")
      case "$L" in
        k) c=$C_B1;; o) c=$C_B2;; t) c=$C_B3;;
        a) c=$C_B4;; u) c=$C_B5;; i) c=$C_B6;;
      esac
      line="${line}${c}${ln}${C_RST}  "
    done
    printf '%s\n' "$line" >&2
    row=$((row + 1))
  done
  printf '%s%s               轻量 sing-box 管理面板%s\n' "$pad" "$C_DIM" "$C_RST" >&2
}

# ---------------- 步骤 / 任务 ----------------
clear_screen(){ if [ -n "${TERM:-}" ] && command -v clear >/dev/null 2>&1; then clear 2>/dev/null || printf '\033c'; else printf '\033c'; fi; }
fail(){ printf '  %s✗ %s%s\n' "$C_RED" "$1" "$C_RST" >&2; exit 1; }
ask(){
  printf '%s' "$1" >&2
  answer=''
  # 读到 EOF（管道输入耗尽/终端关闭）直接失败，不能返回空串让上层无限循环重问。
  if ! IFS= read -r answer && [ -z "$answer" ]; then
    fail '输入已结束，安装取消。'
  fi
  printf '%s' "$answer"
}

# 单引号转义一个值，写进 runtime.env / conf.d 时用（shell 和面板解析器都认）。
sq(){ printf "'%s'" "$(printf '%s' "$1" | sed "s/'/'\\\\''/g")"; }

# 原子替换一个文件：先装到同目录临时文件再 mv。直接 install 到目标
# 在部分 BusyBox 构建上是截断原文件，目标正被运行（面板/核心/脚本）
# 时会写坏正在执行的程序；mv 换 inode，运行中的进程不受影响。
install_file(){
  if_tmp="$3.tmp.$$"
  if install -m "$1" "$2" "$if_tmp"; then mv -f "$if_tmp" "$3"; else rm -f "$if_tmp"; return 1; fi
}

# 原子重写 runtime.env 里一个键：值经 ENVIRON 传给 awk（不经 -v 的
# 反斜杠转义），单引号转义后写出；重复键只保留一行，缺失时追加，
# 原文件末尾没有换行也不会拼坏最后一行。临时文件先以 600 建好，
# 不留 sed -i 那种权限/半写窗口。
rewrite_runtime_var(){
  rr_file=$1; rr_key=$2; rr_tmp="$rr_file.tmp.$$"
  install -m 600 /dev/null "$rr_tmp" || return 1
  if KOTAUI_REWRITE_KEY=$rr_key KOTAUI_REWRITE_VALUE=$3 awk 'BEGIN{k=ENVIRON["KOTAUI_REWRITE_KEY"]; v=ENVIRON["KOTAUI_REWRITE_VALUE"]; q="\047"; gsub(q, q "\\" q q, v); done=0} $0 ~ "^[[:space:]]*" k "=" { if(!done){print k "=" q v q; done=1} next } {print} END{ if(!done) print k "=" q v q }' "$rr_file" > "$rr_tmp"; then
    mv -f "$rr_tmp" "$rr_file"
  else
    rm -f "$rr_tmp"; return 1
  fi
}

# runtime.env 在面板可写的数据目录里，绝不能被 root 脚本 source
# 执行：只按白名单键逐行解析键值，值里的 $(...)、反引号、$变量
# 一律当普通文字。兼容既有格式：单引号（sq 转义）、双引号、
# 未加引号（旧哈希含 $600000）、export 前缀、等号两侧空格、
# 行尾注释；不在白名单的键直接忽略。安装器只用它读旧安装的证书归属记录。
_re_cr=$(printf '\r')
runtime_env_unquote(){
  reu_raw=$1; reu_value=''
  while case $reu_raw in ' '*|'	'*) true;; *) false;; esac; do reu_raw=${reu_raw#?}; done
  while [ -n "$reu_raw" ]; do
    case $reu_raw in
      ' '*|'	'*) break;;
      "'"*)
        reu_raw=${reu_raw#?}
        case $reu_raw in
          *"'"*) reu_value=$reu_value${reu_raw%%"'"*}; reu_raw=${reu_raw#*"'"};;
          *) reu_value=$reu_value$reu_raw; reu_raw='';;
        esac;;
      '"'*)
        reu_raw=${reu_raw#?}
        while [ -n "$reu_raw" ]; do
          case $reu_raw in
            '"'*) reu_raw=${reu_raw#?}; break;;
            '\'*)
              reu_rest=${reu_raw#?}
              case $reu_rest in
                '"'|'\'|'$'|'`') reu_value=$reu_value${reu_rest%"${reu_rest#?}"}; reu_raw=${reu_rest#?};;
                '') reu_value="$reu_value\\"; reu_raw='';;
                *) reu_value="$reu_value\\"; reu_raw=$reu_rest;;
              esac;;
            *) reu_rest=${reu_raw#?}; reu_value=$reu_value${reu_raw%"$reu_rest"}; reu_raw=$reu_rest;;
          esac
        done;;
      '\'*)
        reu_rest=${reu_raw#?}
        if [ -n "$reu_rest" ]; then reu_value=$reu_value${reu_rest%"${reu_rest#?}"}; reu_raw=${reu_rest#?}; else reu_raw=''; fi;;
      *) reu_rest=${reu_raw#?}; reu_value=$reu_value${reu_raw%"$reu_rest"}; reu_raw=$reu_rest;;
    esac
  done
}
load_runtime_env(){
  [ -r "$1" ] || return 1
  while IFS= read -r lre_line || [ -n "$lre_line" ]; do
    lre_line=${lre_line%"$_re_cr"}
    lre_line=$(printf '%s' "$lre_line" | sed 's/^[[:space:]]*//')
    case $lre_line in ''|'#'*) continue;; esac
    case $lre_line in 'export '*) lre_line=${lre_line#export }; lre_line=$(printf '%s' "$lre_line" | sed 's/^[[:space:]]*//');; esac
    case $lre_line in *=*) ;; *) continue;; esac
    lre_key=${lre_line%%=*}; lre_raw=${lre_line#*=}
    lre_key=$(printf '%s' "$lre_key" | sed 's/[[:space:]]*$//')
    case $lre_key in KOTAUI_DOMAIN|KOTAUI_CERT_TYPE|KOTAUI_CERT_OWNED) ;; *) continue;; esac
    runtime_env_unquote "$lre_raw"
    case $lre_key in
      KOTAUI_DOMAIN) OLD_CERT_DOMAIN=$reu_value;;
      KOTAUI_CERT_TYPE) OLD_CERT_TYPE=$reu_value;;
      KOTAUI_CERT_OWNED) OLD_CERT_OWNED=$reu_value;;
    esac
  done < "$1"
}

# 只读 /etc/os-release 的 ID 行，不 source 执行系统文件。
os_id(){ sed -n 's/^ID=//p' /etc/os-release 2>/dev/null | head -n 1 | tr -d "\"'"; }

# 校验证书 SAN 确实包含目标域名/IP，防止 --cert-name 链错到
# 同名旧 lineage 或 -0001 证书。openssl -checkhost/-checkip
# 退出码恒为 0，只能看输出；老 openssl 不支持时解析 SAN 文本
# （IPv6 用 python3 比对规范化地址）。
verify_cert_san(){
  [ -r "$1" ] || return 1
  command -v openssl >/dev/null 2>&1 || return 1
  if [ "$2" = ip ]; then
    vs_out=$(openssl x509 -noout -checkip "$3" -in "$1" 2>/dev/null || true)
  else
    vs_out=$(openssl x509 -noout -checkhost "$3" -in "$1" 2>/dev/null || true)
  fi
  case "$vs_out" in
    *"does match"*) return 0;;
    *"does NOT match"*) return 1;;
  esac
  vs_san=$(openssl x509 -noout -ext subjectAltName -in "$1" 2>/dev/null || true)
  if [ -z "$vs_san" ]; then
    vs_san=$(openssl x509 -noout -text -in "$1" 2>/dev/null | grep -A1 'Subject Alternative Name' || true)
  fi
  if [ "$2" = ip ]; then
    case "$3" in
      *:*)
        command -v python3 >/dev/null 2>&1 || return 1
        printf '%s\n' "$vs_san" | tr ',' '\n' | sed 's/.*IP Address://' | python3 -c '
import ipaddress, sys
target = ipaddress.ip_address(sys.argv[1])
for line in sys.stdin:
    try:
        if ipaddress.ip_address(line.strip()) == target:
            sys.exit(0)
    except ValueError:
        pass
sys.exit(1)
' "$3"
        return $?;;
      *)
        printf '%s\n' "$vs_san" | tr ',' '\n' | sed 's/^[[:space:]]*//;s/[[:space:]]*$//' | grep -qxF "IP Address:$3"
        return $?;;
    esac
  fi
  printf '%s\n' "$vs_san" | tr ',' '\n' | sed 's/^[[:space:]]*//;s/[[:space:]]*$//' | grep -qxF "DNS:$3"
}

# OpenRC 面板/核心日志轮转（与 kota 更新时写入的同一份）。
write_logrotate_config(){
  install -d -m 755 /etc/logrotate.d || return 1
  lr_tmp="/etc/logrotate.d/.kotaui.tmp.$$"
  cat > "$lr_tmp" <<'EOF'
/var/log/kotaui.log /var/log/kotaui-singbox.log {
    daily
    rotate 7
    compress
    missingok
    notifempty
    copytruncate
    su root root
    create 600 root root
}
EOF
  chmod 644 "$lr_tmp" && mv -f "$lr_tmp" /etc/logrotate.d/kotaui || { rm -f "$lr_tmp"; return 1; }
}

# ---- 安装备份与失败回滚 ----
# 替换任何文件前先按清单备份将被覆盖/删除的文件（700 临时目录，
# 含 runtime.env 副本）；安装中途失败（证书、服务注册、健康
# 检查任一步）时 EXIT trap 按清单恢复，原来不存在的删除；
# 全新安装失败则停服务并清掉新建的数据/程序目录，不留半套。
# 系统软件包、已签发的证书 lineage 不回滚（删证书浪费签发配额，
# 重装时会复用）；Go 工具链/certbot venv 各自有先建新再换旧。
INSTALL_BACKUP_DIR=''
INSTALL_DONE=0
INSTALL_HAD_RUNTIME=0
INSTALL_HAD_DATA_DIR=0
INSTALL_HAD_PREFIX=0
SOURCE_TMP_DIR=''
CERT_OWNED_PRESERVE=0
install_backup_count=0
backup_install_file(){
  install_backup_count=$((install_backup_count + 1))
  printf '%s %s\n' "$install_backup_count" "$1" >> "$INSTALL_BACKUP_DIR/manifest" || return 1
  if [ -e "$1" ] || [ -L "$1" ]; then
    cp -Pp "$1" "$INSTALL_BACKUP_DIR/$install_backup_count" || return 1
  fi
  return 0
}
make_install_backup(){
  INSTALL_BACKUP_DIR=$(mktemp -d /var/tmp/kotaui-install-backup.XXXXXX) || return 1
  chmod 700 "$INSTALL_BACKUP_DIR" || return 1
  : > "$INSTALL_BACKUP_DIR/manifest" || return 1
  install_backup_count=0
  INSTALL_HAD_RUNTIME=0; INSTALL_HAD_DATA_DIR=0; INSTALL_HAD_PREFIX=0
  [ -r "$DATA_DIR/runtime.env" ] && INSTALL_HAD_RUNTIME=1
  [ -e "$DATA_DIR" ] && INSTALL_HAD_DATA_DIR=1
  [ -e "$PREFIX" ] && INSTALL_HAD_PREFIX=1
  [ "${VENV_CREATED_PREFIX:-0}" = 1 ] && INSTALL_HAD_PREFIX=0
  # 旧安装的证书归属：同域名且记录为 KotaUI 新建时保留标记，
  # 重装复用证书后卸载仍能删；其余情况按已存在/共享处理。
  CERT_OWNED_PRESERVE=0
  OLD_CERT_DOMAIN=''; OLD_CERT_TYPE=''; OLD_CERT_OWNED=''
  if [ "$INSTALL_HAD_RUNTIME" = 1 ]; then
    load_runtime_env "$DATA_DIR/runtime.env" || true
    if [ "$OLD_CERT_DOMAIN" = "$CERT_SUBJECT" ] && [ "$OLD_CERT_OWNED" = 1 ]; then
      CERT_OWNED_PRESERVE=1
    fi
  fi
  backup_install_file "$PREFIX/kotaui" || return 1
  backup_install_file "$PREFIX/sing-box-v2ray" || return 1
  backup_install_file "$PREFIX/sing-box-v2ray.fingerprint" || return 1
  backup_install_file "$PREFIX/bin/kota-build-singbox-stats" || return 1
  for bf_f in "$PREFIX/share/kotaui/patches/"*.patch; do
    if [ -e "$bf_f" ]; then backup_install_file "$bf_f" || return 1; fi
  done
  backup_install_file "$BIN_DIR/kota" || return 1
  backup_install_file "$BIN_DIR/kota-cert-renew" || return 1
  backup_install_file "$BIN_DIR/kota-autoupdate" || return 1
  backup_install_file /usr/local/lib/kotaui/kotaui-update-run || return 1
  backup_install_file /usr/local/lib/kotaui/kotaui-wait-singbox-config || return 1
  backup_install_file "$DATA_DIR/runtime.env" || return 1
  backup_install_file "$DATA_DIR/installed.commit" || return 1
  backup_install_file "$DATA_DIR/certs/fullchain.pem" || return 1
  backup_install_file "$DATA_DIR/certs/privkey.pem" || return 1
  backup_install_file /etc/systemd/system/kotaui.service || return 1
  backup_install_file /etc/systemd/system/kotaui-singbox.service || return 1
  backup_install_file /etc/systemd/system/kota-update.service || return 1
  backup_install_file /etc/systemd/system/kota-cert-renew.service || return 1
  backup_install_file /etc/systemd/system/kota-cert-renew.timer || return 1
  backup_install_file /etc/init.d/kotaui || return 1
  backup_install_file /etc/init.d/kotaui-singbox || return 1
  backup_install_file /etc/conf.d/kotaui || return 1
  backup_install_file /etc/periodic/daily/kota-cert-renew || return 1
  backup_install_file /etc/periodic/daily/kota-autoupdate || return 1
  backup_install_file /etc/periodic/6hourly/kota-cert-renew || return 1
  backup_install_file /etc/logrotate.d/kotaui || return 1
}
rollback_install(){
  printf '  安装失败，正在恢复安装前状态…\n' >&2
  # 先停服务，避免恢复文件时新旧进程还在跑。
  if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
    systemctl stop kotaui-singbox kotaui kota-cert-renew.timer >/dev/null 2>&1 || true
  elif command -v rc-service >/dev/null 2>&1; then
    rc-service kotaui-singbox stop >/dev/null 2>&1 || true
    rc-service kotaui stop >/dev/null 2>&1 || true
  fi
  rm -f "$PREFIX/share/kotaui/patches/"*.patch 2>/dev/null || true
  while read -r rb_idx rb_path; do
    [ -n "$rb_idx" ] || continue
    if [ -e "$INSTALL_BACKUP_DIR/$rb_idx" ] || [ -L "$INSTALL_BACKUP_DIR/$rb_idx" ]; then
      install -d -m 755 "$(dirname -- "$rb_path")" 2>/dev/null || true
      rb_tmp="$rb_path.restore.$$"
      rm -f "$rb_tmp"
      if cp -Pp "$INSTALL_BACKUP_DIR/$rb_idx" "$rb_tmp" 2>/dev/null; then
        mv -f "$rb_tmp" "$rb_path" || rm -f "$rb_tmp"
      else
        rm -f "$rb_tmp"
      fi
    else
      rm -f "$rb_path"
    fi
  done < "$INSTALL_BACKUP_DIR/manifest"
  if [ "$INSTALL_HAD_RUNTIME" = 1 ]; then
    # 原有安装：恢复后把服务拉回旧版本。
    if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
      systemctl daemon-reload >/dev/null 2>&1 || true
      systemctl enable --now kota-cert-renew.timer >/dev/null 2>&1 || true
      systemctl restart kotaui kotaui-singbox >/dev/null 2>&1 || true
    elif command -v rc-service >/dev/null 2>&1; then
      rc-service kotaui restart >/dev/null 2>&1 || true
      rc-service kotaui-singbox restart >/dev/null 2>&1 || true
    fi
    printf '  已恢复安装前版本。\n' >&2
  else
    # 全新安装失败：注销服务启用状态，清掉新建目录，不留半套。
    if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
      systemctl disable kotaui kotaui-singbox kota-cert-renew.timer >/dev/null 2>&1 || true
      systemctl daemon-reload >/dev/null 2>&1 || true
    elif command -v rc-update >/dev/null 2>&1; then
      rc-update del kotaui default >/dev/null 2>&1 || true
      rc-update del kotaui-singbox default >/dev/null 2>&1 || true
    fi
    if [ "$INSTALL_HAD_DATA_DIR" = 0 ]; then rm -rf "$DATA_DIR"; fi
    if [ "$INSTALL_HAD_PREFIX" = 0 ]; then rm -rf "$PREFIX"; fi
    printf '  已清理本次安装的文件。\n' >&2
  fi
}
install_exit_trap(){
  trap_rc=$?
  trap - EXIT INT TERM HUP
  for bg_pid in ${PREBUILT_BG_PID:-} ${CERT_BG_PID:-}; do
    kill "$bg_pid" 2>/dev/null || true
  done
  if [ -n "$SOURCE_TMP_DIR" ]; then
    case "$SOURCE_TMP_DIR" in /tmp/*|/var/tmp/*) rm -rf "$SOURCE_TMP_DIR";; esac
    SOURCE_TMP_DIR=''
  fi
  if [ "$INSTALL_DONE" != 1 ] && [ -n "$INSTALL_BACKUP_DIR" ] && [ -f "$INSTALL_BACKUP_DIR/manifest" ]; then
    rollback_install || true
  fi
  if [ -n "$INSTALL_BACKUP_DIR" ]; then
    case "$INSTALL_BACKUP_DIR" in /var/tmp/kotaui-install-backup.*) rm -rf "$INSTALL_BACKUP_DIR";; esac
    INSTALL_BACKUP_DIR=''
  fi
  exit "$trap_rc"
}

# 带超时的命令执行：有 timeout 命令就用它；没有（部分 BusyBox 构建）
# 用后台看门狗兜底，避免 git clone 网络挂死时无限等下去。
run_timeout(){
  rt_secs=$1; shift
  if command -v timeout >/dev/null 2>&1; then
    timeout "$rt_secs" "$@"
    return $?
  fi
  "$@" &
  rt_pid=$!
  ( trap 'kill "$rt_wpid" 2>/dev/null; exit 0' TERM
    sleep "$rt_secs" & rt_wpid=$!
    wait "$rt_wpid" 2>/dev/null
    kill -TERM "$rt_pid" 2>/dev/null
    sleep 5 & rt_wpid=$!
    wait "$rt_wpid" 2>/dev/null
    kill -KILL "$rt_pid" 2>/dev/null ) &
  rt_watchdog=$!
  rt_rc=0
  wait "$rt_pid" || rt_rc=$?
  kill "$rt_watchdog" 2>/dev/null || true
  wait "$rt_watchdog" 2>/dev/null || true
  return "$rt_rc"
}

# 交互式步骤：开始 / 完成（含结果摘要）
istep(){ printf '\n  %s→%s %s%s %s%s\n' "$C_CYAN" "$C_RST" "$C_BOLD" "$1" "$2" "$C_RST" >&2; }
idone(){ printf '  %s✓%s %s%s %s%s %s· %s%s\n' "$C_GREEN" "$C_RST" "$C_BOLD" "$1" "$2" "$C_RST" "$C_DIM" "$3" "$C_RST" >&2; }
warn(){ printf '    %s%s%s\n' "$C_YELLOW" "$1" "$C_RST" >&2; }

# 长步骤：开始（不换行，首个任务刷新会复用本行）/ 结束（清行并打印 ✓ + 用时）
S_NAME=''; S_START=0
step_begin(){
  S_NAME="$1 $2"; S_START=$(date +%s)
  if [ "$TTY" = 1 ]; then
    printf '  %s→%s %s%s%s' "$C_CYAN" "$C_RST" "$C_BOLD" "$S_NAME" "$C_RST" >&2
  else
    printf '  → %s\n' "$S_NAME" >&2
  fi
}
step_end(){
  el=$(($(date +%s) - S_START))
  if [ "$TTY" = 1 ]; then
    printf '\r\033[2K  %s✓%s %s%s%s %s(用时 %ss)%s\n' "$C_GREEN" "$C_RST" "$C_BOLD" "$S_NAME" "$C_RST" "$C_DIM" "$el" "$C_RST" >&2
  else
    printf '  ✓ %s (用时 %ss)\n' "$S_NAME" "$el" >&2
  fi
}
sub_ok(){ printf '    %s✓%s %s\n' "$C_GREEN" "$C_RST" "$1" >&2; }
sub_note(){ printf '    %s%s%s\n' "$C_DIM" "$1" "$C_RST" >&2; }

progress(){
  n=${1%%/*}
  filled=$((n * 3)); bar=""; i=0
  while [ "$i" -lt 18 ]; do
    if [ "$i" -lt "$filled" ]; then bar="${bar}█"; else bar="${bar}░"; fi
    i=$((i + 1))
  done
  printf '\n  %s安装进度%s %s%s%s %s%s%s\n' "$C_DIM" "$C_RST" "$C_CYAN" "$bar" "$C_RST" "$C_BOLD" "$1" "$C_RST" >&2
}

# 长任务：后台执行，前台 spinner + 已用时间；失败时打印尾部日志并保留日志文件
task(){
  desc=$1; shift
  if [ "${TASK_QUIET:-0}" = 1 ]; then "$@"; return $?; fi
  log=$(mktemp); rc=""; start=$(date +%s)
  if [ "$TTY" = 0 ]; then printf '    … %s\n' "$desc" >&2; fi
  "$@" >"$log" 2>&1 &
  pid=$!
  if [ "$TTY" = 1 ]; then
  i=0
  while kill -0 "$pid" 2>/dev/null; do
    i=$((i + 1))
    case $((i % 4)) in
      0) f='|';; 1) f='/';; 2) f='-';;
      3) f='\';; 
    esac
    el=$(($(date +%s) - start))
    printf '\r\033[2K    %s%s%s %s %s(%ss)%s' "$C_YELLOW" "$f" "$C_RST" "$desc" "$C_DIM" "$el" "$C_RST" >&2
    sleep 0.3
  done
  fi
  wait "$pid" || rc=$?
  rc=${rc:-0}
  el=$(($(date +%s) - start))
  if [ "$rc" -eq 0 ]; then
    if [ "$TTY" = 1 ]; then
      printf '\r\033[2K    %s✓%s %s %s(用时 %ss)%s\n' "$C_GREEN" "$C_RST" "$desc" "$C_DIM" "$el" "$C_RST" >&2
    else
      printf '    ✓ %s (用时 %ss)\n' "$desc" "$el" >&2
    fi
    rm -f "$log"
  else
    if [ "$TTY" = 1 ]; then
      printf '\r\033[2K    %s✗%s %s 失败 %s(用时 %ss)%s\n' "$C_RED" "$C_RST" "$desc" "$C_DIM" "$el" "$C_RST" >&2
    else
      printf '    ✗ %s 失败 (用时 %ss)\n' "$desc" "$el" >&2
    fi
    tail -n 20 "$log" >&2
    printf '    %s完整日志保留在：%s%s\n' "$C_DIM" "$log" "$C_RST" >&2
    return "$rc"
  fi
}

# ---------------- 基础 ----------------
prepare_go_cache() {
  # /var/tmp 是 sticky 目录，普通用户可预置同名软链把 root 的构建
  # 目录引到别处；发现软链直接拒绝，不跟随。
  if [ -L /var/tmp/kotaui-build ]; then
    printf '%s\n' '/var/tmp/kotaui-build 是软链接，拒绝使用。' >&2; return 1
  fi
  install -d -m 700 /var/tmp/kotaui-build
  export TMPDIR=/var/tmp/kotaui-build
  export GOTMPDIR=/var/tmp/kotaui-build
  if [ -z "${HOME:-}" ] || [ "$HOME" = / ]; then export HOME=/root; fi
  # Alpine often mounts /var/tmp on tmpfs. A module cache there is discarded,
  # so every update downloads modules and recompiles. Reuse the persistent
  # cache under $HOME instead.
  unset GOPATH GOMODCACHE GOCACHE
  install -d -m 700 "$HOME/go/pkg/mod" "$HOME/.cache/go-build"
}

# 安装路径固定，不提供自定义入口：服务单元、脚本、面板都按这三个
# 路径写死，自定义只会装出一套对不上的文件。环境里残留的旧路径
# 变量一律忽略并清掉，不让它带偏安装或子进程。
PREFIX=/opt/kotaui
DATA_DIR=/var/lib/kotaui
BIN_DIR=/usr/local/bin
unset KOTAUI_PREFIX KOTAUI_BIN_DIR
KOTAUI_DATA_DIR=$DATA_DIR
SOURCE_DIR=${KOTAUI_SOURCE_DIR:-}
PANEL_PORT=${KOTAUI_PANEL_PORT:-}
PANEL_PATH=${KOTAUI_PANEL_PATH:-}
ADMIN_USER=${KOTAUI_ADMIN_USER:-}
ADMIN_PASSWORD=${KOTAUI_ADMIN_PASSWORD:-}
CERT_TYPE=${KOTAUI_CERT_TYPE:-}
CERT_SUBJECT=${KOTAUI_CERT_SUBJECT:-}
CERT_EMAIL=${KOTAUI_CERT_EMAIL:-}
CERTBOT_BIN=${KOTAUI_CERTBOT_BIN:-certbot}
GO_BIN=${KOTAUI_GO_BIN:-}
GO_VERSION=${KOTAUI_GO_VERSION:-go1.26.12}
GO_TOOLCHAIN_DIR=$PREFIX/go

[ "$(id -u)" -eq 0 ] || { printf '%s\n' '请使用 root 身份运行安装器。' >&2; exit 1; }
export GIT_TERMINAL_PROMPT=0

welcome(){
  clear_screen
  print_banner
  printf '\n  本次安装将依次完成：\n' >&2
  printf '    %s1/6%s 选择证书类型（域名 / IP）\n' "$C_BOLD" "$C_RST" >&2
  printf '    %s2/6%s 设置面板端口与访问路径\n' "$C_BOLD" "$C_RST" >&2
  printf '    %s3/6%s 设置管理员账号与密码\n' "$C_BOLD" "$C_RST" >&2
  printf '    %s4/6%s 安装运行环境\n' "$C_BOLD" "$C_RST" >&2
  printf '    %s5/6%s 安装面板与核心\n' "$C_BOLD" "$C_RST" >&2
  printf '    %s6/6%s 申请证书、启动服务\n' "$C_BOLD" "$C_RST" >&2
  printf '\n  %s适用 Alpine、Debian、Ubuntu；建议单核 512MB 以上内存。\n' "$C_DIM" >&2
  printf '  请确认域名或 IP 已指向本服务器，且 TCP 80 端口可访问。%s\n' "$C_RST" >&2
}

validate_port(){ case "$1" in ''|*[!0-9]*) return 1;; esac; [ "$1" -ge 1024 ] && [ "$1" -le 65535 ]; }
validate_path(){ case "$1" in ''|*[!A-Za-z0-9_-]*) return 1;; esac; [ "${#1}" -le 48 ]; }

# 域名校验：标签字母/数字/连字符、不以连字符开头结尾、至少一个点、
# 顶级域不是纯数字（那是 IP 不是域名）。证书申请前拦住明显写错的值，
# 也避免特殊字符拼进证书路径和 runtime.env。
valid_domain(){
  case "$1" in ''|.*|*.|*..*|*[!A-Za-z0-9.-]*) return 1;; esac
  case "$1" in *.*) ;; *) return 1;; esac
  [ "${#1}" -le 253 ] || return 1
  vd_rest=$1
  while :; do
    case "$vd_rest" in
      *.*) vd_label=${vd_rest%%.*}; vd_rest=${vd_rest#*.};;
      *) vd_label=$vd_rest; vd_rest='';;
    esac
    case "$vd_label" in ''|-*|*-) return 1;; esac
    [ "${#vd_label}" -le 63 ] || return 1
    [ -n "$vd_rest" ] || break
  done
  vd_tld=${1##*.}
  case "$vd_tld" in *[!0-9]*) ;; *) return 1;; esac
  [ "${#vd_tld}" -ge 2 ]
}

valid_ipv4(){
  case "$1" in ''|*[!0-9.]*|.*|*.|*..*) return 1;; esac
  vi_rest=$1; vi_count=0
  while :; do
    case "$vi_rest" in
      *.*) vi_octet=${vi_rest%%.*}; vi_rest=${vi_rest#*.};;
      *) vi_octet=$vi_rest; vi_rest='';;
    esac
    case "$vi_octet" in ''|*[!0-9]*) return 1;; esac
    [ "${#vi_octet}" -le 3 ] || return 1
    # 去掉前导零再比大小，避免八进制误读和超长数字。
    vi_num=$(printf '%s' "$vi_octet" | sed 's/^0*//')
    vi_num=${vi_num:-0}
    [ "$vi_num" -le 255 ] || return 1
    vi_count=$((vi_count + 1))
    [ -n "$vi_rest" ] || break
  done
  [ "$vi_count" -eq 4 ]
}

valid_ip(){
  case "$1" in
    *:*)
      # IPv6 校验：:: 最多出现一次；每组 1-4 位十六进制，末组可为
      # 内嵌 IPv4；无 :: 时必须正好 8 组（内嵌 IPv4 算 2 组），
      # 有 :: 时显式组数必须少于 8。只查字符集会放过 1::2::3、
      # 12345:: 这类值，等证书申请（安装最后一步）才失败。
      case "$1" in *[!0-9A-Fa-f:.]*|*:::*) return 1;; esac
      case "$1" in ::*|*::) ;; :*|*:) return 1;; esac
      vi_rest=$1; vi_groups=0; vi_double=0
      case "$vi_rest" in *::*)
        vi_double=1
        case "${vi_rest#*::}" in *::*) return 1;; esac
        ;;
      esac
      while [ -n "$vi_rest" ]; do
        case "$vi_rest" in
          ::*) vi_rest=${vi_rest#::}; continue;;
          *:*)
            vi_group=${vi_rest%%:*}; vi_rest=${vi_rest#*:}
            [ -n "$vi_group" ] || return 1
            # 组后紧跟第二个冒号即 :: 分隔符，吃掉它再继续下一组。
            case "$vi_rest" in :*) vi_rest=${vi_rest#:};; esac
            ;;
          *) vi_group=$vi_rest; vi_rest='';;
        esac
        case "$vi_group" in
          *.*)
            # 内嵌 IPv4 只能在末尾，且后面不能再有组。
            [ -z "$vi_rest" ] || return 1
            valid_ipv4 "$vi_group" || return 1
            vi_groups=$((vi_groups + 2))
            ;;
          *)
            case "$vi_group" in ''|*[!0-9A-Fa-f]*) return 1;; esac
            [ "${#vi_group}" -le 4 ] || return 1
            vi_groups=$((vi_groups + 1))
            ;;
        esac
      done
      if [ "$vi_double" = 1 ]; then [ "$vi_groups" -lt 8 ]; else [ "$vi_groups" -eq 8 ]; fi
      ;;
    *) valid_ipv4 "$1";;
  esac
}

valid_email(){
  case "$1" in *@*@*|@*|*@) return 1;; *@*) ;; *) return 1;; esac
  ve_local=${1%@*}; ve_domain=${1#*@}
  case "$ve_local" in ''|*[!A-Za-z0-9._%+-]*) return 1;; esac
  valid_domain "$ve_domain"
}

go_meets_requirement(){
	output=$("$1" version 2>/dev/null || true)
	minor=$(printf '%s' "$output" | sed -n 's/.* go1\.\([0-9][0-9]*\)\..*/\1/p')
	patch=$(printf '%s' "$output" | sed -n 's/.* go1\.[0-9][0-9]*\.\([0-9][0-9]*\).*/\1/p')
	[ -n "$minor" ] && { [ "$minor" -gt 26 ] || { [ "$minor" -eq 26 ] && [ -n "$patch" ] && [ "$patch" -ge 12 ]; }; }
}

prepare_go_toolchain(){
	# 校验哈希钉死在 go1.26.12；改 GO_VERSION 只会下载后校验必失败，
	# 提前说清而不是下载两遍才报错。
	if [ "$GO_VERSION" != go1.26.12 ]; then
		fail "KOTAUI_GO_VERSION 只支持 go1.26.12（校验哈希钉死该版本），当前为 $GO_VERSION。"
	fi
	if [ -n "$GO_BIN" ] && command -v "$GO_BIN" >/dev/null 2>&1 && go_meets_requirement "$GO_BIN"; then return 0; fi
	if command -v go >/dev/null 2>&1 && go_meets_requirement go; then GO_BIN=$(command -v go); return 0; fi
	case "$(uname -m)" in
		x86_64|amd64) GO_ARCH=amd64; GO_SHA256=625e6b3f7170876645a980a9c5813c1bba8b3182ba2d06f002b8dcbb599b9f1f;;
		aarch64|arm64) GO_ARCH=arm64; GO_SHA256=f9d17b1a3568a74cf5ff519f43de64dd6b90460fb0fc875324b3df8aba991428;;
		*) fail "当前 CPU 架构 $(uname -m) 未提供受控 Go 工具链。";;
	esac
	command -v curl >/dev/null 2>&1 || fail '未找到 curl，无法下载 Go 工具链。'
	command -v sha256sum >/dev/null 2>&1 || fail '未找到 sha256sum，无法校验 Go 工具链。'
	command -v tar >/dev/null 2>&1 || fail '未找到 tar，无法解压 Go 工具链。'
	archive=$(mktemp)
	installed=0
	if task "下载 Go ${GO_VERSION} 工具链" curl -fsSL --retry 3 --connect-timeout 10 --max-time 600 "https://go.dev/dl/${GO_VERSION}.linux-${GO_ARCH}.tar.gz" -o "$archive" && printf '%s  %s\n' "$GO_SHA256" "$archive" | sha256sum -c - >/dev/null; then
		installed=1
	elif task "下载 Go ${GO_VERSION} 工具链（备用源）" curl -fsSL --retry 3 --connect-timeout 10 --max-time 600 "https://dl.google.com/go/${GO_VERSION}.linux-${GO_ARCH}.tar.gz" -o "$archive" && printf '%s  %s\n' "$GO_SHA256" "$archive" | sha256sum -c - >/dev/null; then
		installed=1
	fi
	if [ "$installed" = 1 ]; then
		parent=$(dirname "$GO_TOOLCHAIN_DIR")
		install -d -m 755 "$parent"
		# 先解压到临时目录并校验 go version，确认可用才替换旧目录；
		# 解压/校验失败时旧工具链原样保留，不先删旧 Go。
		go_tmp=$(mktemp -d "$parent/.go-new.XXXXXX")
		if ! task "解压 Go 工具链" tar -C "$go_tmp" -xzf "$archive" \
			|| [ ! -x "$go_tmp/go/bin/go" ] || ! go_meets_requirement "$go_tmp/go/bin/go"; then
			case "$go_tmp" in "$parent"/.go-new.*) rm -rf "$go_tmp";; esac
			rm -f "$archive"
			fail 'Go 工具链解压或版本校验失败，保留旧工具链。'
		fi
		rm -f "$archive"
		go_old="$parent/.go-old.$$"
		case "$go_old" in "$parent"/.go-old.*) rm -rf "$go_old";; esac
		if [ -e "$GO_TOOLCHAIN_DIR" ]; then mv "$GO_TOOLCHAIN_DIR" "$go_old"; fi
		if ! mv "$go_tmp/go" "$GO_TOOLCHAIN_DIR"; then
			if [ -e "$go_old" ]; then mv "$go_old" "$GO_TOOLCHAIN_DIR" || true; fi
			case "$go_tmp" in "$parent"/.go-new.*) rm -rf "$go_tmp";; esac
			fail '替换 Go 工具链失败，已恢复旧工具链。'
		fi
		rmdir "$go_tmp" 2>/dev/null || true
		case "$go_old" in "$parent"/.go-old.*) rm -rf "$go_old";; esac
		GO_BIN="$GO_TOOLCHAIN_DIR/bin/go"
		go_meets_requirement "$GO_BIN" || fail 'Go 工具链版本不符合项目要求。'
		sub_ok "Go 工具链 ${GO_VERSION} 就绪。"
		return 0
	fi
	rm -f "$archive"
	fail '下载 Go 工具链失败。'
}


# ---------- 预编译成品 ----------
# CI 把面板+核心成品发到本仓库 Release。安装优先下载最新成品包，
# 校验 sha256 后解包，不装 Go、不现场编译；下载不到或校验不过
# 返回失败，调用方回落源码编译，绝不装未经校验的包。
PREBUILT_BASE=${KOTAUI_PREBUILT_BASE_URL:-https://github.com/ptfpwcpzy/KotaUI/releases}
PREBUILT_COMMIT=''

prebuilt_arch(){
  case "$(uname -m)" in
    x86_64|amd64) printf amd64;;
    aarch64|arm64) printf arm64;;
    *) return 1;;
  esac
}

# 替换前按清单检查全部必需文件存在，且新脚本 sh -n 语法预检通过；
# 缺任何一个都不能开始替换，否则会装出一套半新半旧的文件。
check_update_files(){
  cf_dir=$1
  # 第二个参数为 1 时只查脚本/服务文件（源码安装时二进制还没编译）。
  if [ "${2:-0}" != 1 ]; then
    [ -x "$cf_dir/kotaui" ] && [ -x "$cf_dir/sing-box-v2ray" ] || return 1
  fi
  for cf_f in service/kota service/kota-cert-renew service/kota-autoupdate \
    service/kota-build-singbox-stats service/kotaui-update-run \
    service/kotaui-wait-singbox-config service/kotaui.service \
    service/kotaui-singbox.service service/kota-update.service \
    service/kota-cert-renew.service service/kota-cert-renew.timer \
    service/kotaui.openrc service/kotaui-singbox.openrc; do
    [ -f "$cf_dir/$cf_f" ] || return 1
  done
  cf_patch=0
  for cf_f in "$cf_dir/service/patches/"*.patch; do
    if [ -f "$cf_f" ]; then cf_patch=1; fi
  done
  [ "$cf_patch" = 1 ] || return 1
  for cf_f in service/kota service/kota-cert-renew service/kota-autoupdate \
    service/kota-build-singbox-stats service/kotaui-update-run \
    service/kotaui-wait-singbox-config service/kotaui.openrc \
    service/kotaui-singbox.openrc; do
    sh -n "$cf_dir/$cf_f" 2>/dev/null || return 1
  done
  return 0
}

# download_prebuilt <包所在目录URL> <解包目录> [期望commit]
download_prebuilt(){
  dl_url=$1; dl_dest=$2; dl_expect=${3:-}
  dl_arch=$(prebuilt_arch) || return 1
  # 全新 Alpine 可能还没装 curl：先用 BusyBox wget 后台下载，
  # 与装依赖并行；wget 失败后装完依赖还会用 curl 重试一次。
  command -v curl >/dev/null 2>&1 || command -v wget >/dev/null 2>&1 || return 1
  command -v sha256sum >/dev/null 2>&1 || return 1
  command -v tar >/dev/null 2>&1 || return 1
  dl_pkg="kotaui-linux-${dl_arch}.tar.gz"
  dl_tmp=$(mktemp -d) || return 1
  # 包和校验文件并行下载，校验逻辑不变。
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --retry 2 --connect-timeout 10 --max-time 600 --max-filesize 536870912 "$dl_url/$dl_pkg" -o "$dl_tmp/pkg.tar.gz" 2>/dev/null &
    dl_pkg_pid=$!
    curl -fsSL --retry 2 --connect-timeout 10 --max-time 60 "$dl_url/$dl_pkg.sha256" -o "$dl_tmp/pkg.sha256" 2>/dev/null &
    dl_sha_pid=$!
  else
    wget -q -T 30 -t 3 -O "$dl_tmp/pkg.tar.gz" "$dl_url/$dl_pkg" 2>/dev/null &
    dl_pkg_pid=$!
    wget -q -T 30 -t 3 -O "$dl_tmp/pkg.sha256" "$dl_url/$dl_pkg.sha256" 2>/dev/null &
    dl_sha_pid=$!
  fi
  dl_ok=1
  wait "$dl_pkg_pid" || dl_ok=0
  wait "$dl_sha_pid" || dl_ok=0
  if [ "$dl_ok" != 1 ]; then
    rm -rf "$dl_tmp"; return 1
  fi
  dl_want=$(awk 'NR==1{print $1}' "$dl_tmp/pkg.sha256")
  dl_got=$(sha256sum "$dl_tmp/pkg.tar.gz" | cut -d' ' -f1)
  case "$dl_want" in *[!0-9a-f]*|'') rm -rf "$dl_tmp"; return 1;; esac
  if [ "${#dl_want}" -ne 64 ] || [ "$dl_want" != "$dl_got" ]; then
    rm -rf "$dl_tmp"; return 1
  fi
  # 解包前拒绝非常规条目：只允许普通文件(-)和目录(d)，symlink/hardlink/
  # 设备/FIFO 等一律拒绝。tar -tv 首字符是条目类型，GNU tar 与 BusyBox
  # tar 格式一致。先落文件再查，避免管道掩盖 tar 本身的失败。
  if ! tar -tvzf "$dl_tmp/pkg.tar.gz" > "$dl_tmp/list.verbose" 2>/dev/null; then
    rm -rf "$dl_tmp"; return 1
  fi
  if grep -vqE '^[-d]' "$dl_tmp/list.verbose"; then
    rm -rf "$dl_tmp"; return 1
  fi
  # BusyBox tar 列表里 hardlink 首字符可能仍是 '-'，但会带 link target
  # （GNU 显示 " link to "，BusyBox 显示 " -> "），一并拒绝。
  if grep -Eq ' -> | link to ' "$dl_tmp/list.verbose"; then
    rm -rf "$dl_tmp"; return 1
  fi
  # 包内路径不许有绝对路径或 ..，防解包写到目录外。
  if ! tar -tzf "$dl_tmp/pkg.tar.gz" > "$dl_tmp/list.names" 2>/dev/null; then
    rm -rf "$dl_tmp"; return 1
  fi
  if grep -Eq '^/|(^|/)\.\.(/|$)' "$dl_tmp/list.names"; then
    rm -rf "$dl_tmp"; return 1
  fi
  install -d -m 755 "$dl_dest"
  if ! tar -xzf "$dl_tmp/pkg.tar.gz" -C "$dl_dest" 2>/dev/null; then
    rm -rf "$dl_tmp"; return 1
  fi
  rm -rf "$dl_tmp"
  check_update_files "$dl_dest" || return 1
  [ -f "$dl_dest/COMMIT" ] || return 1
  [ -s "$dl_dest/core.fingerprint" ] || return 1
  dl_commit=$(tr -d '[:space:]' < "$dl_dest/COMMIT")
  case "$dl_commit" in *[!0-9a-f]*|'') return 1;; esac
  [ "${#dl_commit}" -eq 40 ] || return 1
  if [ -n "$dl_expect" ] && [ "$dl_commit" != "$dl_expect" ]; then return 1; fi
  PREBUILT_COMMIT=$dl_commit
  return 0
}

# 用了自定义核心版本/标签/源码/预置核心/补丁目录时成品对不上，只能源码编译。
prebuilt_allowed(){
  [ -z "${KOTAUI_SINGBOX_VERSION:-}" ] && [ -z "${KOTAUI_SINGBOX_BUILD_TAGS:-}" ] \
    && [ -z "${KOTAUI_SINGBOX_SOURCE_URL:-}" ] && [ -z "${KOTAUI_SINGBOX_STATS_CORE:-}" ] \
    && [ -z "${KOTAUI_SINGBOX_PATCH_DIR:-}" ]
}


# 成品下载与装依赖并行：问完参数就后台下载，装完依赖直接用，
# 不再串行等 20MB。失败照旧回落源码编译，校验逻辑不变。
PREBUILT_BG_PID=''; PREBUILT_BG_FAILED=0
start_prebuilt_bg(){
  [ -z "$SOURCE_DIR" ] && prebuilt_allowed || return 0
  { command -v curl >/dev/null 2>&1 || command -v wget >/dev/null 2>&1; } \
    && command -v sha256sum >/dev/null 2>&1 \
    && command -v tar >/dev/null 2>&1 && prebuilt_arch >/dev/null || return 0
  SOURCE_DIR=$(mktemp -d) || { SOURCE_DIR=''; return 0; }
  SOURCE_TMP_DIR=$SOURCE_DIR
  ( if download_prebuilt "$PREBUILT_BASE/latest/download" "$SOURCE_DIR"; then
      printf '%s\n' "$PREBUILT_COMMIT" > "$SOURCE_DIR/.bg-commit"
      printf '0\n' > "$SOURCE_DIR/.bg-rc"
    else
      printf '1\n' > "$SOURCE_DIR/.bg-rc"
    fi ) >/dev/null 2>&1 &
  PREBUILT_BG_PID=$!
  sub_note "预编译成品正在后台下载，与安装运行环境并行…"
}

VENV_CREATED_PREFIX=0

choose_certificate(){
  istep "1/6" "选择证书类型"
  if [ -z "$CERT_TYPE" ]; then
    printf '    1) 域名证书（推荐）\n    2) IP 证书（有效期6天，严重依赖自动续签）\n' >&2
    choice=$(ask '    请选择 [默认 1：域名]： ')
    case "${choice:-1}" in 1) CERT_TYPE=domain;; 2) CERT_TYPE=ip;; *) fail '证书类型无效。';; esac
  fi
  if [ "$CERT_TYPE" = domain ]; then
    if [ -n "$CERT_SUBJECT" ]; then
      valid_domain "$CERT_SUBJECT" || fail "域名格式无效：$CERT_SUBJECT"
    else
      while :; do
        CERT_SUBJECT=$(ask '    请输入域名： ')
        if valid_domain "$CERT_SUBJECT"; then break; fi
        warn '域名格式不对，请输入完整域名，如 panel.example.com。'
        CERT_SUBJECT=''
      done
    fi
  elif [ "$CERT_TYPE" = ip ]; then
    detected=''
    if [ -z "$CERT_SUBJECT" ]; then
      detected=$(curl -4fsS --max-time 5 https://api.ipify.org 2>/dev/null || true)
    fi
    if [ -n "$CERT_SUBJECT" ]; then
      valid_ip "$CERT_SUBJECT" || fail "IP 格式无效：$CERT_SUBJECT"
    else
      while :; do
        CERT_SUBJECT=$(ask "    请输入 IP [默认：${detected:-请手动输入}]： ")
        CERT_SUBJECT=${CERT_SUBJECT:-$detected}
        if valid_ip "$CERT_SUBJECT"; then break; fi
        warn 'IP 格式不对，请输入正确的 IPv4 或 IPv6 地址。'
        CERT_SUBJECT=''
      done
    fi
  else fail '证书类型必须为 domain 或 ip。'; fi
  if [ -n "$CERT_EMAIL" ]; then
    valid_email "$CERT_EMAIL" || fail "邮箱格式无效：$CERT_EMAIL"
  else
    token=$(od -An -N8 -tx1 /dev/urandom 2>/dev/null | tr -d ' \n' || true)
    token=${token:-$(date +%s)}
    CERT_EMAIL="kotaui-${token}@gmail.com"
  fi
  if [ "$CERT_TYPE" = domain ]; then idone "1/6" "选择证书类型" "域名证书 · $CERT_SUBJECT";
  else idone "1/6" "选择证书类型" "IP 证书 · $CERT_SUBJECT"; fi
}

choose_panel(){
  istep "2/6" "设置面板访问参数"
  while :; do
    [ -n "$PANEL_PORT" ] || PANEL_PORT=$(ask '    自定义面板端口 [默认 1989]： ')
    PANEL_PORT=${PANEL_PORT:-1989}
    # 去掉前导零：001989 写进 KOTAUI_LISTEN 后与面板解析出的端口
    # 字符串对不上，面板会直接拒绝启动。
    PANEL_PORT=$(printf '%s' "$PANEL_PORT" | sed 's/^0*//'); PANEL_PORT=${PANEL_PORT:-0}
    validate_port "$PANEL_PORT" && break
    warn '端口必须是 1024–65535 的数字。'; PANEL_PORT=
  done
  while :; do
    [ -n "$PANEL_PATH" ] || PANEL_PATH=$(ask '    自定义面板路径 [默认 ptf]： ')
    PANEL_PATH=${PANEL_PATH:-ptf}; PANEL_PATH=$(printf '%s' "$PANEL_PATH" | tr -d '/')
    validate_path "$PANEL_PATH" && break
    warn '路径只允许字母、数字、下划线或连字符。'; PANEL_PATH=
  done
  idone "2/6" "设置面板访问参数" "${PANEL_PORT} · /${PANEL_PATH}"
}

# 账号规则：3-20 个常规字符（字母、数字及 _ . - @）；密码规则：6-20 个常规字符。
valid_credential(){
  case "$1" in
    ''|*[!A-Za-z0-9_.@-]*) return 1;;
  esac
  [ "${#1}" -ge 3 ] && [ "${#1}" -le 20 ]
}

# 密码规则：6-20 个常规字符（字母、数字及 _ . - @）。
valid_password(){
  case "$1" in
    ''|*[!A-Za-z0-9_.@-]*) return 1;;
  esac
  [ "${#1}" -ge 6 ] && [ "${#1}" -le 20 ]
}

choose_admin(){
  istep "3/6" "设置管理员账号和密码"
  while :; do
    [ -n "$ADMIN_USER" ] || ADMIN_USER=$(ask '    管理员账号： ')
    if valid_credential "$ADMIN_USER"; then break; fi
    warn '账号需为 3-20 个字符，仅支持字母、数字及 _ . - @。'
    ADMIN_USER=
  done
  while :; do
    [ -n "$ADMIN_PASSWORD" ] || ADMIN_PASSWORD=$(ask '    管理员密码（输入内容会显示，仅输入一次）： ')
    if valid_password "$ADMIN_PASSWORD"; then break; fi
    warn '密码需为 6-20 个字符，仅支持字母、数字及 _ . - @。'
    ADMIN_PASSWORD=
  done
  idone "3/6" "设置管理员账号和密码" "$ADMIN_USER"
}

# 运行依赖：成品路径下不需要 Go 和 git——自动更新靠 GitHub API
# 判版（git 只作可选兜底），成品拿不到回落源码时才补装 git。
# flock 是更新/续签互斥锁的依赖：Alpine 包名就叫 flock，
# Debian/Ubuntu 在 util-linux 里。没它更新/续签会拒绝无锁运行，必须装上。
# 只装缺的包：已装的跳过，全齐时连包索引都不拉（apk --no-cache
# 每次拉索引、apt-get update 每次刷列表，都是白等）。pip/venv 只
# 有 IP 证书建专用 Certbot 时才需要，域名证书不装。
_install_deps(){
  case "$(os_id)" in
    alpine)
      id_pkgs='ca-certificates curl certbot openssl iputils flock'
      [ "$CERT_TYPE" = ip ] && id_pkgs="$id_pkgs python3 py3-pip py3-virtualenv"
      id_missing=''
      for id_p in $id_pkgs; do
        apk info -e "$id_p" >/dev/null 2>&1 || id_missing="$id_missing $id_p"
      done
      [ -n "$id_missing" ] || return 0
      # shellcheck disable=SC2086
      apk add --no-cache $id_missing
      ;;
    debian|ubuntu)
      id_pkgs='ca-certificates curl certbot openssl iputils-ping util-linux'
      [ "$CERT_TYPE" = ip ] && id_pkgs="$id_pkgs python3 python3-venv python3-pip"
      id_missing=''
      for id_p in $id_pkgs; do
        dpkg -s "$id_p" >/dev/null 2>&1 || id_missing="$id_missing $id_p"
      done
      [ -n "$id_missing" ] || return 0
      # 索引 1 天内刷过就不重复 update；装失败（索引过期/包改名）
      # 再 update 重试一次，不弱化最终结果。
      if [ -z "$(find /var/lib/apt/lists -maxdepth 1 -name '*_Packages*' -mtime -1 2>/dev/null | head -n 1)" ]; then
        apt-get update -qq
      fi
      # shellcheck disable=SC2086
      DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends $id_missing \
        || { apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends $id_missing; }
      ;;
  esac
}

# 构建依赖：只有回落源码编译时才装。
_install_build_deps(){
  command -v git >/dev/null 2>&1 || case "$(os_id)" in
    alpine) apk add --no-cache git ;;
    debian|ubuntu) DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends git ;;
  esac
  # golang-go 只在没有可用 Go 时才装（工具链回落另行下载钉死版本）。
  if [ "$(os_id)" != alpine ] && ! { command -v go >/dev/null 2>&1 && go_meets_requirement go; }; then
    DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends golang-go || true
  fi
}

install_packages(){
  case "$(os_id)" in alpine|debian|ubuntu) ;; *) fail '当前仅支持 Alpine、Debian 和 Ubuntu。';; esac
  task "安装系统依赖" _install_deps || fail '安装运行环境失败。请执行 df -h 查看磁盘是否已满，清理后再重新安装。'
  command -v flock >/dev/null 2>&1 || fail '未找到 flock（更新/续签互斥锁依赖），请手动安装后重试：Alpine 执行 apk add flock，Debian/Ubuntu 执行 apt-get install util-linux。'
}

# certbot --help all 要起 Python，慢；同一路径只查一次。
CSI_CACHE_BIN=''; CSI_CACHE_RC=1
certbot_supports_ip(){
  [ -x "$1" ] || command -v "$1" >/dev/null 2>&1 || return 1
  if [ "$CSI_CACHE_BIN" = "$1" ]; then return "$CSI_CACHE_RC"; fi
  CSI_CACHE_BIN=$1
  if "$1" --help all 2>&1 | grep -q -- '--ip-address'; then CSI_CACHE_RC=0; else CSI_CACHE_RC=1; fi
  return "$CSI_CACHE_RC"
}

# 在程序目录重建专用 Certbot venv。venv 放程序目录：续签 unit 在
# 面板沙箱外以 root 运行这个 venv，放数据目录的话面板进程（可写
# 数据目录）能篡改它逃出沙箱；程序目录对面板只读。更新替换不清
# 理这个目录，卸载删 PREFIX 一并带走。
build_ip_certbot_venv(){
  venv="$PREFIX/certbot-venv"
  venv_old="$PREFIX/.certbot-venv.old.$$"
  install -d -m 755 "$PREFIX" || return 1
  case "$venv_old" in "$PREFIX"/.certbot-venv.old.*) rm -rf "$venv_old" || return 1;; *) return 1;; esac
  # 旧 venv 先挪开保存，新 venv 在原路径建好验证后才删旧的；
  # 建失败恢复旧 venv。venv 脚本 shebang 写死绝对路径，
  # 不能在临时目录建好再 mv 过来。certbot 钉 >=5.4,<6。
  if [ -e "$venv" ] || [ -L "$venv" ]; then
    mv "$venv" "$venv_old" || return 1
  fi
  # 先试不带 pip 的 venv（ensurepip 在 1 核机器上约 8 秒）：
  # 用系统 pip --python 把 certbot 装进 venv，体积也小一截。
  # 失败再回落带 pip 的旧建法，结果不变。
  if { task "创建 Certbot 运行环境" python3 -m venv --without-pip "$venv" \
      && task "安装新版 Certbot" python3 -m pip --python "$venv/bin/python" install --quiet --disable-pip-version-check --no-input --no-compile --upgrade 'certbot>=5.4,<6' \
      && certbot_supports_ip "$venv/bin/certbot"; } \
    || { task "创建 Certbot 运行环境" python3 -m venv "$venv" \
      && task "安装新版 Certbot" "$venv/bin/pip" install --quiet --disable-pip-version-check --no-input --no-compile --upgrade 'certbot>=5.4,<6' \
      && certbot_supports_ip "$venv/bin/certbot"; }; then
    case "$venv_old" in "$PREFIX"/.certbot-venv.old.*) rm -rf "$venv_old";; esac
    return 0
  fi
  case "$venv" in */certbot-venv) rm -rf "$venv" 2>/dev/null || true;; esac
  if [ -e "$venv_old" ] || [ -L "$venv_old" ]; then
    mv "$venv_old" "$venv" || warn "旧 Certbot 运行环境恢复失败：$venv_old"
  fi
  return 1
}

# 清理旧版放在数据目录的 venv（面板可写）。只在新位置已确认可用
# 后调用；删不掉只警告，不挡安装/续签。
cleanup_old_certbot_venv(){
  old_venv="$DATA_DIR/certbot-venv"
  [ -e "$old_venv" ] || [ -L "$old_venv" ] || return 0
  case "$old_venv" in */certbot-venv) rm -rf "$old_venv" 2>/dev/null || warn "旧 Certbot 运行环境清理失败：$old_venv";; esac
}

prepare_ip_certbot(){
  [ "$CERT_TYPE" = ip ] || return 0
  venv="$PREFIX/certbot-venv"
  old_venv="$DATA_DIR/certbot-venv"
  # 程序目录 venv 已可用：直接用，并清掉旧数据目录 venv。
  if certbot_supports_ip "$venv/bin/certbot"; then
    CERTBOT_BIN="$venv/bin/certbot"
    cleanup_old_certbot_venv
  elif [ -e "$old_venv" ] || [ -L "$old_venv" ]; then
    # 旧安装的 venv 还在面板可写的数据目录：迁移（重建）到程序
    # 目录。迁移失败绝不回落执行数据目录里的旧 venv（面板可写，
    # root 执行等于提权后门）；系统 certbot 能用才先用它。
    sub_note "正在把专用 Certbot 迁移到程序目录…"
    if build_ip_certbot_venv; then
      CERTBOT_BIN="$venv/bin/certbot"
      cleanup_old_certbot_venv
    elif certbot_supports_ip "$CERTBOT_BIN"; then
      warn "专用 Certbot 迁移失败，本次先用系统 Certbot。"
    else
      fail '无法安装支持 IP 证书的 Certbot，请检查网络后重试。'
    fi
  elif certbot_supports_ip "$CERTBOT_BIN"; then
    return 0
  else
    sub_note "系统 Certbot 不支持 IP 证书，正在准备专用版本…"
    build_ip_certbot_venv || fail '无法安装支持 IP 证书的 Certbot，请检查网络后重试。'
    CERTBOT_BIN="$venv/bin/certbot"
  fi
  # runtime.env 在申请证书之前就写好了，里面记的还是系统 certbot；
  # 不回写这一行，续签就会用旧 certbot 报不认 --ip-address。
  if [ "${CERT_BG:-0}" != 1 ] && [ -f "$DATA_DIR/runtime.env" ]; then
    rewrite_runtime_var "$DATA_DIR/runtime.env" KOTAUI_CERTBOT_BIN "$CERTBOT_BIN" \
      || fail '回写 runtime.env 的 Certbot 路径失败。'
  fi
}

acquire_certificate(){
  cert_dir="/etc/letsencrypt/live/$CERT_SUBJECT"
  prepare_ip_certbot
  # 申请前先记 lineage 是否已存在：安装前已存在/共享的证书
  # 卸载时不删；本次新建的才记 KOTAUI_CERT_OWNED=1。
  # 重装同域名且旧记录为新建时保留归属（CERT_OWNED_PRESERVE）。
  cert_existed_before=0
  if [ -e "$cert_dir/fullchain.pem" ] || [ -e "/etc/letsencrypt/renewal/$CERT_SUBJECT.conf" ]; then
    cert_existed_before=1
  fi
  # 复用已有证书前确认私钥匹配且 SAN 对得上：只查有效期的话，
  # 密钥被换过/链错 lineage 时面板 TLS 起不来或拿错证书。
  cert_reuse=0; cert_force=''
  if [ -r "$cert_dir/fullchain.pem" ] && [ -r "$cert_dir/privkey.pem" ] \
    && openssl x509 -checkend 86400 -noout -in "$cert_dir/fullchain.pem" >/dev/null 2>&1; then
    ac_pub_cert=$(openssl x509 -pubkey -noout -in "$cert_dir/fullchain.pem" 2>/dev/null || true)
    ac_pub_key=$(openssl pkey -pubout -in "$cert_dir/privkey.pem" 2>/dev/null || true)
    if [ -n "$ac_pub_cert" ] && [ "$ac_pub_cert" = "$ac_pub_key" ] \
      && verify_cert_san "$cert_dir/fullchain.pem" "$CERT_TYPE" "$CERT_SUBJECT"; then
      cert_reuse=1
    else
      # 证书未到期但密钥/SAN 对不上：--keep-until-expiring 会
      # 跳过签发修不好，必须带 --cert-name 强制重签同一 lineage。
      cert_force='--force-renewal'
      sub_note "已有证书与私钥或域名/IP 不匹配，正在重新申请…"
    fi
  fi
  if [ "$cert_reuse" = 1 ]; then
    sub_note "已有有效证书，本次不再向证书机构申请。"
  else
    # 带 --cert-name 定向签发，防 certbot 新建 -0001 lineage
    # 让面板继续链旧证书。
    if [ "$CERT_TYPE" = domain ]; then
      # shellcheck disable=SC2086
      task "申请域名证书" "$CERTBOT_BIN" certonly --standalone --non-interactive --agree-tos --keep-until-expiring $cert_force -m "$CERT_EMAIL" --cert-name "$CERT_SUBJECT" -d "$CERT_SUBJECT" \
        || fail '证书申请失败，请检查域名解析与 TCP 80 端口。'
    else
      # shellcheck disable=SC2086
      task "申请 IP 证书" "$CERTBOT_BIN" certonly --standalone --non-interactive --agree-tos --keep-until-expiring --preferred-profile shortlived $cert_force -m "$CERT_EMAIL" --cert-name "$CERT_SUBJECT" --ip-address "$CERT_SUBJECT" \
        || fail '证书申请失败，请检查 IP 与 TCP 80 端口。'
    fi
  fi
  [ -r "$cert_dir/fullchain.pem" ] && [ -r "$cert_dir/privkey.pem" ] || fail '证书文件未生成。'
  # 申请/复用后验 SAN 与密钥匹配，链错证书直接失败并回滚，
  # 不装一套拿错证书的面板。
  verify_cert_san "$cert_dir/fullchain.pem" "$CERT_TYPE" "$CERT_SUBJECT" \
    || fail "证书 SAN 与 $CERT_SUBJECT 不匹配，请检查 $cert_dir。"
  ac_pub_cert=$(openssl x509 -pubkey -noout -in "$cert_dir/fullchain.pem" 2>/dev/null || true)
  ac_pub_key=$(openssl pkey -pubout -in "$cert_dir/privkey.pem" 2>/dev/null || true)
  if [ -z "$ac_pub_cert" ] || [ "$ac_pub_cert" != "$ac_pub_key" ]; then
    fail '证书与私钥不匹配，请检查证书文件。'
  fi
  cert_owned=0
  if [ "$cert_existed_before" = 0 ] || [ "$CERT_OWNED_PRESERVE" = 1 ]; then
    cert_owned=1
  fi
  if [ "${CERT_BG:-0}" = 1 ]; then
    # 后台模式只签发验证，结果写文件；链接与 runtime.env 回写由
    # 主流程在 install_program 写完配置后做，避免并发改同一文件。
    printf '%s\n' "$cert_owned" > "$CERT_BG_DIR/owned"
    printf '%s\n' "$CERTBOT_BIN" > "$CERT_BG_DIR/certbot_bin"
    return 0
  fi
  finish_certificate_link "$cert_owned"
}

finish_certificate_link(){
  rewrite_runtime_var "$DATA_DIR/runtime.env" KOTAUI_CERT_OWNED "$1" \
    || fail '记录证书归属失败。'
  rewrite_runtime_var "$DATA_DIR/runtime.env" KOTAUI_CERTBOT_BIN "$CERTBOT_BIN" \
    || fail '回写 runtime.env 的 Certbot 路径失败。'
  install -d -m 700 "$DATA_DIR/certs" "$DATA_DIR/sing-box"
  install -d -m 755 "$PREFIX/bin"
  ln -sfn "/etc/letsencrypt/live/$CERT_SUBJECT/fullchain.pem" "$DATA_DIR/certs/fullchain.pem"
  ln -sfn "/etc/letsencrypt/live/$CERT_SUBJECT/privkey.pem" "$DATA_DIR/certs/privkey.pem"
  sub_ok "证书已就绪并已链接到 KotaUI。"
}

# 证书申请与安装面板并行：依赖装完就后台签发（venv 准备也在
# 后台链里），install_program 下载/替换文件的同时证书在签，
# 不再串行等 Let's Encrypt。签发失败照旧在启动服务前报错回滚。
CERT_BG_PID=''; CERT_BG_DIR=''
start_certificate_bg(){
  # 证书后台链可能先建 PREFIX（venv），备份回滚要知道它不是旧安装。
  [ -e "$PREFIX" ] || VENV_CREATED_PREFIX=1
  CERT_BG_DIR=$(mktemp -d) || { CERT_BG_DIR=''; return 0; }
  ( CERT_BG=1; TASK_QUIET=1; export CERT_BG TASK_QUIET
    if acquire_certificate; then printf '0\n' > "$CERT_BG_DIR/rc";
    else printf '1\n' > "$CERT_BG_DIR/rc"; fi ) > "$CERT_BG_DIR/log" 2>&1 &
  CERT_BG_PID=$!
  sub_note "证书正在后台申请，与安装面板并行…"
}

finish_certificate(){
  if [ -z "$CERT_BG_PID" ]; then acquire_certificate; return; fi
  wait "$CERT_BG_PID" 2>/dev/null || true
  CERT_BG_PID=''
  if [ "$(cat "$CERT_BG_DIR/rc" 2>/dev/null)" != 0 ]; then
    cat "$CERT_BG_DIR/log" >&2
    rm -rf "$CERT_BG_DIR"; CERT_BG_DIR=''
    fail '证书申请失败，安装已取消。'
  fi
  CERTBOT_BIN=$(cat "$CERT_BG_DIR/certbot_bin" 2>/dev/null)
  cert_owned=$(cat "$CERT_BG_DIR/owned" 2>/dev/null)
  rm -rf "$CERT_BG_DIR"; CERT_BG_DIR=''
  case "$cert_owned" in 0|1) ;; *) cert_owned=0;; esac
  [ -n "$CERTBOT_BIN" ] || CERTBOT_BIN=certbot
  finish_certificate_link "$cert_owned"
}

# 编译到临时文件再 mv：重装时旧面板可能还在运行，直接 -o 覆盖
# 正在执行的二进制会失败或写坏。
_build_panel(){
  bp_tmp="$PREFIX/.kotaui.new.$$"
  if (cd "$SOURCE_DIR" && CGO_ENABLED=0 GOTOOLCHAIN=local "$GO_BIN" build -trimpath -ldflags='-s -w' -o "$bp_tmp" ./cmd/kotaui); then
    chmod 755 "$bp_tmp" && mv -f "$bp_tmp" "$PREFIX/kotaui"
  else
    rm -f "$bp_tmp"; return 1
  fi
}

install_program(){
  PREBUILT=0
  if [ -n "$PREBUILT_BG_PID" ]; then
    wait "$PREBUILT_BG_PID" 2>/dev/null || true
    PREBUILT_BG_PID=''
    if [ "$(cat "$SOURCE_DIR/.bg-rc" 2>/dev/null)" = 0 ]; then
      PREBUILT=1
      PREBUILT_COMMIT=$(tr -d '[:space:]' < "$SOURCE_DIR/.bg-commit")
      rm -f "$SOURCE_DIR/.bg-rc" "$SOURCE_DIR/.bg-commit"
      sub_ok "预编译成品下载完成。"
    else
      PREBUILT_BG_FAILED=1
      sub_note "成品后台下载失败，装完依赖后重试一次…"
      rm -rf "$SOURCE_DIR"; SOURCE_DIR=''; SOURCE_TMP_DIR=''
    fi
  fi
  if [ "$PREBUILT" = 0 ] && [ -z "$SOURCE_DIR" ] && prebuilt_allowed; then
    SOURCE_DIR=$(mktemp -d); SOURCE_TMP_DIR=$SOURCE_DIR
    sub_note "正在下载预编译成品…"
    if download_prebuilt "$PREBUILT_BASE/latest/download" "$SOURCE_DIR"; then
      PREBUILT=1
      PREBUILT_COMMIT=$(tr -d '[:space:]' < "$SOURCE_DIR/COMMIT")
      sub_ok "预编译成品下载完成。"
    else
      sub_note "成品下载失败，改走源码编译…"
      rm -rf "$SOURCE_DIR"; SOURCE_DIR=''; SOURCE_TMP_DIR=''
    fi
  fi
  if [ -z "$SOURCE_DIR" ]; then
    task "安装构建依赖" _install_build_deps || fail '安装构建依赖失败。'
    command -v git >/dev/null 2>&1 || fail '未找到 git，无法获取源码，请先安装 git。'
    SOURCE_DIR=$(mktemp -d); SOURCE_TMP_DIR=$SOURCE_DIR
    task "获取 KotaUI 源码" run_timeout 300 git clone --depth=1 https://github.com/ptfpwcpzy/KotaUI.git "$SOURCE_DIR" || fail '源码获取失败，请检查网络后重试。'
  fi
  # 安装任何文件前按清单检查必需文件，并对新脚本做 sh -n 预检。
  if [ "$PREBUILT" = 1 ]; then
    check_update_files "$SOURCE_DIR" || fail '预编译成品不完整。'
  else
    [ -f "$SOURCE_DIR/go.mod" ] || fail '未找到 KotaUI Go 源码。'
    check_update_files "$SOURCE_DIR" 1 || fail '源码文件不完整或脚本语法错误。'
  fi
  # 替换任何文件前先备份，之后任一步失败都由 EXIT trap 回滚。
  make_install_backup || fail '备份现有安装失败，未开始替换。'
  install -d -m 755 "$PREFIX" "$PREFIX/bin" "$BIN_DIR" /usr/local/lib/kotaui
  install -d -m 700 "$DATA_DIR" "$DATA_DIR/sing-box" "$DATA_DIR/certs"
  install_file 755 "$SOURCE_DIR/service/kotaui-update-run" /usr/local/lib/kotaui/kotaui-update-run
  install_file 755 "$SOURCE_DIR/service/kota" "$BIN_DIR/kota"
	install_file 755 "$SOURCE_DIR/service/kota-cert-renew" "$BIN_DIR/kota-cert-renew"
	install_file 755 "$SOURCE_DIR/service/kota-autoupdate" "$BIN_DIR/kota-autoupdate"
	install_file 755 "$SOURCE_DIR/service/kota-build-singbox-stats" "$PREFIX/bin/kota-build-singbox-stats"
	install -d -m 755 "$PREFIX/share/kotaui/patches"
	rm -f "$PREFIX/share/kotaui/patches/"*.patch
	install -m 644 "$SOURCE_DIR/service/patches/"*.patch "$PREFIX/share/kotaui/patches/"
	install_file 755 "$SOURCE_DIR/service/kotaui-wait-singbox-config" /usr/local/lib/kotaui/kotaui-wait-singbox-config
  sub_ok "管理脚本已安装。"
  if [ "$PREBUILT" = 1 ]; then
    install_file 755 "$SOURCE_DIR/kotaui" "$PREFIX/kotaui"
    install_file 755 "$SOURCE_DIR/sing-box-v2ray" "$PREFIX/sing-box-v2ray"
    install -m 644 "$SOURCE_DIR/core.fingerprint" "$PREFIX/.sing-box-v2ray.fingerprint.tmp.$$"
    mv -f "$PREFIX/.sing-box-v2ray.fingerprint.tmp.$$" "$PREFIX/sing-box-v2ray.fingerprint"
    sub_ok "面板与核心已安装（预编译成品）。"
  else
    prepare_go_cache
    prepare_go_toolchain
    task "编译面板" _build_panel || fail '面板编译失败。'
    task "构建流量统计核心" env GOTOOLCHAIN=local KOTAUI_GO_BIN="$GO_BIN" "$PREFIX/bin/kota-build-singbox-stats" "$PREFIX/sing-box-v2ray" || fail '流量统计核心构建失败。'
  fi
  # 优先存密码哈希（面板二进制此时已安装）；生成失败回落明文，
  # 面板首次启动会自动迁移，不能让安装因此失败。
  admin_pw_line="KOTAUI_ADMIN_PASSWORD=$(sq "$ADMIN_PASSWORD")"
  admin_hash=$(printf %s "$ADMIN_PASSWORD" | "$PREFIX/kotaui" hash-password 2>/dev/null) || admin_hash=''
  case "$admin_hash" in
    ''|*"'"*|*\\*|*[[:space:]]*) ;;
    *) admin_pw_line="KOTAUI_ADMIN_PASSWORD_HASH=$(sq "$admin_hash")" ;;
  esac
  # runtime.env 所有值统一单引号转义；先写 600 临时文件再 mv，
  # 不留先 644 后 chmod 的窗口，读者也不会看到写一半的配置。
  tmp_env=$(mktemp "$DATA_DIR/.runtime.env.XXXXXX")
  chmod 600 "$tmp_env"
  cat > "$tmp_env" <<EOF
KOTAUI_DATA_DIR=$(sq "$DATA_DIR")
KOTAUI_LISTEN=$(sq "0.0.0.0:$PANEL_PORT")
KOTAUI_PANEL_PORT=$(sq "$PANEL_PORT")
KOTAUI_PANEL_PATH=$(sq "/$PANEL_PATH")
KOTAUI_SUBSCRIPTION_PORT='1109'
KOTAUI_DOMAIN=$(sq "$CERT_SUBJECT")
KOTAUI_CERT_TYPE=$(sq "$CERT_TYPE")
KOTAUI_CERT_OWNED=$(sq "$CERT_OWNED_PRESERVE")
KOTAUI_TLS_CERT=$(sq "$DATA_DIR/certs/fullchain.pem")
KOTAUI_TLS_KEY=$(sq "$DATA_DIR/certs/privkey.pem")
KOTAUI_ADMIN_USER=$(sq "$ADMIN_USER")
$admin_pw_line
KOTAUI_CERTBOT_BIN=$(sq "$CERTBOT_BIN")
KOTAUI_CERT_EMAIL=$(sq "$CERT_EMAIL")
KOTAUI_GO_BIN=$(sq "${GO_BIN:-go}")
KOTAUI_SINGBOX_BIN=$(sq "$PREFIX/sing-box-v2ray")
KOTAUI_SINGBOX_CONFIG=$(sq "$DATA_DIR/sing-box/config.json")
KOTAUI_MANAGE_SINGBOX='1'
KOTAUI_STATS_PORT='9090'
EOF
  mv -f "$tmp_env" "$DATA_DIR/runtime.env"
  if [ "$PREBUILT" = 1 ]; then
    commit_value=$PREBUILT_COMMIT
  else
    commit_value=$(git -C "$SOURCE_DIR" rev-parse HEAD 2>/dev/null || true)
  fi
  if [ -n "$commit_value" ]; then
    install -m 600 /dev/null "$DATA_DIR/.installed.commit.tmp.$$"
    printf '%s\n' "$commit_value" > "$DATA_DIR/.installed.commit.tmp.$$"
    mv -f "$DATA_DIR/.installed.commit.tmp.$$" "$DATA_DIR/installed.commit"
  fi
  sub_ok "面板配置已生成。"
}

_install_services(){
  if [ "$(os_id)" = alpine ]; then
    install -d -m 755 /etc/init.d /etc/conf.d /etc/periodic/daily
	install_file 755 "$SOURCE_DIR/service/kotaui.openrc" /etc/init.d/kotaui
	install_file 755 "$SOURCE_DIR/service/kotaui-singbox.openrc" /etc/init.d/kotaui-singbox
    printf 'KOTAUI_RUNTIME_ENV=%s\n' "$(sq "$DATA_DIR/runtime.env")" > /etc/conf.d/kotaui
    chmod 644 /etc/conf.d/kotaui || return 1
    write_logrotate_config || return 1
    for perm_log in /var/log/kotaui.log /var/log/kotaui-singbox.log; do
      ( umask 077; >> "$perm_log" ) 2>/dev/null || true
      chmod 600 "$perm_log" 2>/dev/null || true
    done
    rm -f /etc/periodic/6hourly/kota-cert-renew
    install_file 700 "$BIN_DIR/kota-cert-renew" /etc/periodic/daily/kota-cert-renew
    install_file 700 "$BIN_DIR/kota-autoupdate" /etc/periodic/daily/kota-autoupdate
    # enable/restart 失败必须报错，不能吞掉装出一套没自启的服务。
    # rc-update 重复 add 可能返回非零，已在 runlevel 里（软链存在）视为成功。
    rc-update add kotaui default >/dev/null 2>&1 || [ -e /etc/runlevels/default/kotaui ] || return 1
    rc-update add kotaui-singbox default >/dev/null 2>&1 || [ -e /etc/runlevels/default/kotaui-singbox ] || return 1
    # 每日续签/自动更新靠 crond 跑 /etc/periodic/daily；crond 没启用
    # 时两个脚本永远不会执行（IP 证书 6 天就过期），必须一并启用。
    rc-update add crond default >/dev/null 2>&1 || [ -e /etc/runlevels/default/crond ] || return 1
    rc-service crond start >/dev/null 2>&1 || rc-service crond status >/dev/null 2>&1 || return 1
    # 面板与核心并行重启，健康检查统一等就绪。
    rc-service kotaui restart & svc_pid1=$!
    rc-service kotaui-singbox restart & svc_pid2=$!
    svc_rc=0
    wait "$svc_pid1" || svc_rc=1
    wait "$svc_pid2" || svc_rc=1
    [ "$svc_rc" = 0 ] || return 1
  else
    install_file 644 "$SOURCE_DIR/service/kotaui.service" /etc/systemd/system/kotaui.service
    install_file 644 "$SOURCE_DIR/service/kotaui-singbox.service" /etc/systemd/system/kotaui-singbox.service
    install_file 644 "$SOURCE_DIR/service/kota-update.service" /etc/systemd/system/kota-update.service
    install_file 644 "$SOURCE_DIR/service/kota-cert-renew.service" /etc/systemd/system/kota-cert-renew.service
	install_file 644 "$SOURCE_DIR/service/kota-cert-renew.timer" /etc/systemd/system/kota-cert-renew.timer
    systemctl daemon-reload || return 1
    systemctl reset-failed kotaui-singbox >/dev/null 2>&1 || true
    systemctl enable --now kotaui kotaui-singbox kota-cert-renew.timer || return 1
  fi
}

health_check(){
  start=$(date +%s); attempt=0
  if [ "$TTY" = 1 ]; then
    printf '  %s→%s %s执行服务健康检查%s' "$C_CYAN" "$C_RST" "$C_BOLD" "$C_RST" >&2
  else
    printf '  → 执行服务健康检查\n' >&2
  fi
  until "$BIN_DIR/kota" check >/dev/null 2>&1; do
    attempt=$((attempt + 1)); el=$(($(date +%s) - start))
    if [ "$TTY" = 1 ]; then
      printf '\r\033[2K  %s→%s %s执行服务健康检查%s %s(%ss)%s' "$C_CYAN" "$C_RST" "$C_BOLD" "$C_RST" "$C_DIM" "$el" "$C_RST" >&2
    fi
    if [ "$attempt" -ge 75 ]; then [ "$TTY" = 1 ] && printf '\n' >&2; fail 'KotaUI 健康检查失败，请执行 kota 查看状态和日志。'; fi
    sleep 0.2
  done
  el=$(($(date +%s) - start))
  if [ "$TTY" = 1 ]; then
    printf '\r\033[2K  %s✓%s %s执行服务健康检查%s %s(用时 %ss)%s\n' "$C_GREEN" "$C_RST" "$C_BOLD" "$C_RST" "$C_DIM" "$el" "$C_RST" >&2
  else
    printf '  ✓ 执行服务健康检查 (用时 %ss)\n' "$el" >&2
  fi
}

final_screen(){
  clear_screen
  printf '\n  %s✓%s %sKotaUI 安装完成%s\n' "$C_GREEN" "$C_RST" "$C_BOLD" "$C_RST" >&2
  printf '  %s━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━%s\n' "$C_DIM" "$C_RST" >&2
  case "$CERT_SUBJECT" in *:*) fs_host="[$CERT_SUBJECT]";; *) fs_host=$CERT_SUBJECT;; esac
  printf '  管理地址：  %shttps://%s:%s/%s%s\n' "$C_CYAN" "$fs_host" "$PANEL_PORT" "$PANEL_PATH" "$C_RST" >&2
  printf '  管理员账号：%s\n' "$ADMIN_USER" >&2
  printf '  管理员密码：%s\n' "$ADMIN_PASSWORD" >&2
  printf '\n  %s证书已签发，自动续签已启用。%s\n' "$C_DIM" "$C_RST" >&2
  printf '  %s━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━%s\n' "$C_DIM" "$C_RST" >&2
  printf '  下次管理 KotaUI，请在终端输入 %skota%s 呼出主菜单。\n' "$C_BOLD" "$C_RST" >&2
}

trap 'install_exit_trap' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP
welcome
choose_certificate
choose_panel
choose_admin
start_prebuilt_bg
progress "4/6"; step_begin "4/6" "安装运行环境"; install_packages; step_end
# venv 准备在证书后台链里一并做，不再单独起后台任务。
start_certificate_bg
progress "5/6"; step_begin "5/6" "安装面板与核心"; install_program; step_end
progress "6/6"; step_begin "6/6" "申请证书、启动服务"; finish_certificate
task "注册系统服务" _install_services || fail '系统服务注册失败。'
step_end
health_check
INSTALL_DONE=1
final_screen
