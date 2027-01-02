#!/usr/bin/env sh
# SB-01 内置巡检 Skill 包校验器（POSIX sh，macOS / BSD 兼容；不依赖 bash 4、不依赖 GNU coreutils 特性）
#
# 一条命令跑完全部内置巡检 Skill 包：
#   A0. 静态契约（skills_builtin 下全部内置包，含无脚本包）：SKILL.md、frontmatter 的
#       name/description、无绝对路径与 ..、required_mcp 对齐 spec 2.4、附属文件 ≤16 个且 ≤1 MiB、
#       scripts/*.sh 可执行（spec 2.1 / 2.2 / 2.4）
#   A. 静态：所有包含 scripts/inspect.sh 的脚本包 sh -n + shellcheck -s sh
#   B. docker 真跑：python3 正路径 + 无 python3 降级路径 + app-web 凭据脱敏场景
#   C. 协议断言（spec 4.1）：status ∈ {pass,warning,critical}、status/summary/metrics/checks 齐备、
#      metrics/checks 字段与命名、无 status=skipped、产物完整不截断、无 userinfo 凭据
#   D. 验收红线 2：同盘多挂载点 disk_total_bytes 不翻倍（4 个去重夹具）+
#      container-runtime 正常/异常路径（2 个 shim 夹具）
#   E. SF-08 鲁棒性矩阵：畸形环境下真跑 6 包与 vm-host 专项夹具（超长单行、非 UTF-8 字节、
#      C/ja locale、TZ、逐命令缺失 df/free/awk/python3、/proc/meminfo 与 /proc/loadavg 异常、
#      符号链接环、含空格与中文的挂载路径、5000 挂载点），断言退出码 0 且产物仍为合法协议 JSON，
#      并逐场景给出「是否降级 + 降级理由」结论
#   F. SB-02 能力补齐：host.disk_io（/proc/diskstats 可控输入，含分区/虚拟设备排除与延迟告警）
#      与 k8s.metrics（kubectl top 正向 + metrics-server 不可用降级），正向与降级都真跑并断言指标
#
# 用法：
#   sh verify.sh                跑全部脚本包（夹具与鲁棒性矩阵始终全跑）
#   sh verify.sh <slug> [...]   只跑指定脚本包
#   SB01_STATIC_ONLY=1 sh verify.sh   只跑 A0（不需要 docker/python/shellcheck）
#   SB01_ROBUST_ONLY=1 sh verify.sh   只跑 E 鲁棒性矩阵
#
# CI（.github/workflows/ci.yml 的 skills-packages job）：
#   SB01_IMG_PYTHON=sb01-inspect-test:ci SB01_IMG_SHELL=alpine:3 sh verify.sh
#   该 job 先 docker build 一个公开基础镜像（python:3.12-slim + e2fsprogs + util-linux）
#   作为 SB01_IMG_PYTHON，因为去重与 loop 夹具需要 mkfs.ext4 / mount -o loop。
#   CI 验的是脚本逻辑与产物协议，生产镜像一致性由发布流程（BUILD_DEPLOY_SOP.md 第三/四节）保证；
#   缺镜像一律显式 FAIL，绝不「没有镜像就跳过」。
#
# 环境变量：
#   SB01_STATIC_ONLY   1 = 只跑 A0 静态契约层
#   SB01_ROBUST_ONLY   1 = 只跑 E 鲁棒性矩阵
#   SB01_IMG_PYTHON    含 python3 的镜像（默认 doops-t2-agent:v0.3.21）
#   SB01_IMG_SHELL     无 python3 的镜像（默认 alpine:3）
#   SB01_NO_PRIVILEGED 1 = 宿主 docker 无特权：4 个需 --privileged 的夹具/场景不执行，
#                        在汇总表打 WARN（reason=no_privileged_docker）后继续，不算失败。
#                        CI 走特权真跑；本分支只用于本地/受限环境。
#   SB01_DOCKER / SB01_PYTHON / SB01_SHELLCHECK   工具路径覆盖
#
# 缺工具或镜像一律显式 FAIL，不静默跳过。退出码 0 = 全部通过（WARN 不改变退出码）。

set -u

VROOT=$(cd "$(dirname "$0")" && pwd)
REPO=$VROOT
while [ ! -f "$REPO/AGENTS.md" ] && [ "$REPO" != "/" ]; do
  REPO=$(dirname "$REPO")
done
W="$REPO/backend/agent/internal/builtinskills/skills_builtin"
ASSERT="$VROOT/assert_payload.py"
FIX="$VROOT/fixtures"
ROBUST="$FIX/robust"
CAP="$FIX/capability"
ROBUST_CHECK="$VROOT/robust_check.py"

DOCKER=${SB01_DOCKER:-docker}
PY=${SB01_PYTHON:-python3}
SHELLCHECK=${SB01_SHELLCHECK:-shellcheck}
IMG_PY=${SB01_IMG_PYTHON:-doops-t2-agent:v0.3.21}
IMG_SH=${SB01_IMG_SHELL:-alpine:3}
CANARY=sb01-canary-pass

STATIC_ONLY=${SB01_STATIC_ONLY:-0}
ROBUST_ONLY=${SB01_ROBUST_ONLY:-0}
ALL_PKGS=""
ALL_SLUGS=""
for pkg_dir in "$W"/*; do
  [ -d "$pkg_dir" ] || continue
  slug=${pkg_dir##*/}
  case "$slug" in
    _*) continue ;;
  esac
  ALL_PKGS="${ALL_PKGS}${ALL_PKGS:+ }${slug}"
  if [ -f "$pkg_dir/scripts/inspect.sh" ]; then
    ALL_SLUGS="${ALL_SLUGS}${ALL_SLUGS:+ }${slug}"
  fi
done
if [ -z "$ALL_PKGS" ]; then
  echo "FATAL: skills_builtin 下未发现内置包" >&2
  exit 2
fi
if [ -z "$ALL_SLUGS" ]; then
  echo "FATAL: skills_builtin 下未发现 scripts/inspect.sh" >&2
  exit 2
fi
ROBUST_ALL_PKGS=$(printf '%s\n' "$ALL_SLUGS" | tr ' ' ';')
python_gap() {
  case "$1" in
    inspect-host) echo 'runtime.python3:runtime:python3' ;;
    inspect-k8s-cluster) echo 'k8s.client:k8s.client:python3' ;;
    host-security) echo 'sec.runtime:runtime:python3' ;;
    inspect-app-web) echo 'app.python3:runtime:python3' ;;
    machine-workload-discovery) echo 'discovery.python3:runtime:python3' ;;
    dosecurity-surface) echo 'surface.python3:dosecurity-surface:python3' ;;
    *) echo "缺少 $1 无 Python 时的盲区断言" >&2; return 1 ;;
  esac
}
ROBUST_ALL_FALLBACK=""
for slug in $ALL_SLUGS; do
  gap=$(python_gap "$slug") || exit 2
  ROBUST_ALL_FALLBACK="${ROBUST_ALL_FALLBACK}${slug}:status=pass,gap=${gap};"
done
NO_PRIV=${SB01_NO_PRIVILEGED:-0}
if [ "$#" -gt 0 ]; then
  SLUGS="$*"
else
  SLUGS="$ALL_SLUGS"
fi

TMP=$(mktemp -d 2>/dev/null) || TMP=$(mktemp -d -t sb01verify)
trap 'rm -rf "$TMP"' EXIT INT TERM
ROWS="$TMP/rows"
: > "$ROWS"
TOTAL=0
PASSED=0
FAILED=0
WARNED=0

now() { date +%s; }

record() { # status name seconds reason
  TOTAL=$((TOTAL + 1))
  if [ "$1" = PASS ]; then
    PASSED=$((PASSED + 1))
  else
    FAILED=$((FAILED + 1))
  fi
  printf '%s|%s|%s|%s\n' "$2" "$1" "$3" "$4" >> "$ROWS"
  printf '  [%s] %s %s\n' "$1" "$2" "$4"
}

record_warn() { # name seconds reason
  TOTAL=$((TOTAL + 1))
  WARNED=$((WARNED + 1))
  printf '%s|%s|%s|%s\n' "$1" WARN "$2" "$3" >> "$ROWS"
  printf '  [WARN] %s %s\n' "$1" "$3"
}

fatal() {
  echo "FATAL: $1" >&2
  exit 2
}

[ -f "$ASSERT" ] || fatal "缺少协议校验器 $ASSERT"
[ -f "$ROBUST_CHECK" ] || fatal "缺少鲁棒性校验器 $ROBUST_CHECK"
[ -d "$ROBUST" ] || fatal "缺少鲁棒性夹具目录 $ROBUST"
[ -d "$CAP" ] || fatal "缺少能力夹具目录 $CAP"
if [ "$STATIC_ONLY" != 1 ]; then
  command -v "$DOCKER" >/dev/null 2>&1 || [ -x "$DOCKER" ] || fatal "未找到 docker（${DOCKER}）"
  command -v "$PY" >/dev/null 2>&1 || [ -x "$PY" ] || fatal "未找到 python3（${PY}）"
  command -v "$SHELLCHECK" >/dev/null 2>&1 || [ -x "$SHELLCHECK" ] || fatal "未找到 shellcheck（${SHELLCHECK}）"
fi

image_ok() { "$DOCKER" image inspect "$1" >/dev/null 2>&1; }

docker_sh() { # img out cmd [docker-run-args...]
  _img=$1
  _out=$2
  _cmd=$3
  shift 3
  "$DOCKER" run --rm --entrypoint sh "$@" -v "$W:/w:ro" -v "$FIX:/f:ro" "$_img" -c "$_cmd" > "$_out" 2>"$_out.err"
}

run_assert() { # out slug [assert-args...] -> 失败时向 stdout 打印原因并返回 1
  _out=$1
  _slug=$2
  shift 2
  if "$PY" "$ASSERT" "$_out" "$_slug" "$@" > "$TMP/assert.log" 2>&1; then
    return 0
  fi
  head -1 "$TMP/assert.log"
  return 1
}

# spec 2.4 规定的能力入口；空串 = 该包默认形态不应声明 required_mcp
expected_mcp() {
  case "$1" in
    inspect-k8s-cluster) printf 'doops' ;;
    *) printf '' ;;
  esac
}

check_static() { # slug -> 包目录/frontmatter/路径/字节/执行位/required_mcp（spec 2.1/2.2/2.4）
  slug=$1
  t0=$(now)
  dir="$W/$slug"
  md="$dir/SKILL.md"
  if [ ! -d "$dir" ]; then
    record FAIL "static:$slug" "0" "缺少包目录"
    return
  fi
  if [ ! -f "$md" ]; then
    record FAIL "static:$slug" "0" "缺少 SKILL.md"
    return
  fi
  if ! printf '%s' "$slug" | LC_ALL=C grep -Eq '^[a-z0-9][a-z0-9-]*$' || [ "${#slug}" -gt 63 ]; then
    record FAIL "static:$slug" "0" "slug 不匹配 ^[a-z0-9][a-z0-9-]{0,62}$"
    return
  fi
  fm="$TMP/fm-$slug"
  awk 'NR==1 && $0!="---" {exit} NR==1 {next} $0=="---" {exit} {print}' "$md" > "$fm"
  if [ ! -s "$fm" ]; then
    record FAIL "static:$slug" "0" "SKILL.md 无 frontmatter"
    return
  fi
  if ! awk '/^name:/ {if ($0 ~ /^name:[[:space:]]*[^[:space:]]/) ok=1} END {exit !ok}' "$fm"; then
    record FAIL "static:$slug" "0" "frontmatter 缺少 name"
    return
  fi
  if ! awk '/^description:/ {if ($0 ~ /^description:[[:space:]]*[^[:space:]]/) ok=1} END {exit !ok}' "$fm"; then
    record FAIL "static:$slug" "0" "frontmatter 缺少 description"
    return
  fi
  if ! awk '/^(name|description):/ {next} /(^|[[:space:]])[.][.](\/|[[:space:]]|$)|:[[:space:]]*\// {bad=1} END {exit bad}' "$fm"; then
    record FAIL "static:$slug" "0" "frontmatter 含绝对路径或 .."
    return
  fi
  want=$(expected_mcp "$slug")
  have=$(awk '$1=="required_mcp:" {v=$2; gsub(/"/, "", v); print v; exit}' "$fm")
  if [ -z "$want" ]; then
    if [ -n "$have" ]; then
      record FAIL "static:$slug" "0" "spec 2.4 未列 required_mcp，实际声明 $have"
      return
    fi
  elif [ "$have" != "$want" ]; then
    record FAIL "static:$slug" "0" "required_mcp 应为 $want，实际 ${have:-无}"
    return
  fi
  if [ "$slug" = inspect-host ]; then
    if ! grep -q 'managed_ssh_channel' "$md"; then
      record FAIL "static:$slug" "0" "SKILL.md 未声明受管通道退化分支 check id=managed_ssh_channel"
      return
    fi
    if ! grep -q 'doops_ssh' "$md"; then
      record FAIL "static:$slug" "0" "SKILL.md 未点名唯一受管 SSH 通道 doops_ssh"
      return
    fi
  fi
  files=$(find "$dir" -type f | wc -l | tr -d ' ')
  att=$((files - 1))
  if [ "$att" -gt 16 ]; then
    record FAIL "static:$slug" "0" "附属文件 $att 个 > 16"
    return
  fi
  bytes=$(find "$dir" -type f -exec cat {} + | wc -c | tr -d ' ')
  if [ "$bytes" -gt 1048576 ]; then
    record FAIL "static:$slug" "0" "总字节 $bytes > 1 MiB"
    return
  fi
  if [ -d "$dir/scripts" ]; then
    for s in "$dir"/scripts/*.sh; do
      [ -e "$s" ] || continue
      if [ ! -x "$s" ]; then
        record FAIL "static:$slug" "0" "脚本不可执行: ${s##*/}"
        return
      fi
    done
  fi
  record PASS "static:$slug" "$(($(now) - t0))" ""
}

check_pkg() {
  slug=$1
  t0=$(now)
  script="$W/$slug/scripts/inspect.sh"
  if [ ! -f "$script" ]; then
    record FAIL "$slug" "$(($(now) - t0))" "缺少 scripts/inspect.sh"
    return
  fi
  if ! sh -n "$script" 2>"$TMP/syn"; then
    record FAIL "$slug" "$(($(now) - t0))" "sh -n 失败: $(head -1 "$TMP/syn")"
    return
  fi
  if ! "$SHELLCHECK" -s sh "$script" > "$TMP/sc" 2>&1; then
    record FAIL "$slug" "$(($(now) - t0))" "shellcheck: $(head -1 "$TMP/sc")"
    return
  fi
  if [ "$slug" = host-security ]; then
    py_script="$W/$slug/scripts/collect.py"
    [ -f "$py_script" ] || py_script="$script"
    pports=$(sed -n 's/^PROXY_PORTS = //p' "$py_script" | head -1)
    pwanted='{"1080", "3128", "7890", "7891", "8118", "10808", "20170"}'
    if [ "$pports" != "$pwanted" ]; then
      record FAIL "$slug" "$(($(now) - t0))" "PROXY_PORTS 未与 spec 2.4 端口表严格一致: $pports"
      return
    fi
  fi
  if ! image_ok "$IMG_PY"; then
    record FAIL "$slug" "$(($(now) - t0))" "缺少镜像 ${IMG_PY}（不静默跳过）"
    return
  fi

  out="$TMP/$slug.py.md"
  if ! docker_sh "$IMG_PY" "$out" "sh /w/$slug/scripts/inspect.sh"; then
    record FAIL "$slug" "$(($(now) - t0))" "python3 正路径退出码非 0: $(tail -1 "$out.err" 2>/dev/null)"
    return
  fi
  extra="--require-target"
  if [ "$slug" = inspect-host ]; then
    extra="--require-target --require-metric disk_total_bytes --require-metric disk_used_bytes --require-metric disk_percent"
  fi
  # shellcheck disable=SC2086
  if ! reason=$(run_assert "$out" "$slug" $extra); then
    record FAIL "$slug" "$(($(now) - t0))" "python3 正路径协议断言: $reason"
    return
  fi

  case "$slug" in
    inspect-host|inspect-k8s-cluster)
      if ! image_ok "$IMG_SH"; then
        record FAIL "$slug" "$(($(now) - t0))" "缺少无 python3 镜像 $IMG_SH"
        return
      fi
      out2="$TMP/$slug.sh.md"
      if ! docker_sh "$IMG_SH" "$out2" "sh /w/$slug/scripts/inspect.sh"; then
        record FAIL "$slug" "$(($(now) - t0))" "无 python3 降级路径退出码非 0: $(tail -1 "$out2.err" 2>/dev/null)"
        return
      fi
      if ! reason=$(run_assert "$out2" "$slug" --expect-status pass --expect-gap "$(python_gap "$slug")" --require-target); then
        record FAIL "$slug" "$(($(now) - t0))" "降级路径协议断言: $reason"
        return
      fi
      ;;
  esac

  case "$slug" in
    inspect-app-web|dosecurity-surface)
      out3="$TMP/${slug}.cred.md"
      if ! docker_sh "$IMG_PY" "$out3" "sh /w/$slug/scripts/inspect.sh" -e "DOOPS_INSPECT_URLS=http://sb01user:$CANARY@127.0.0.1:9/health"; then
        record FAIL "$slug" "$(($(now) - t0))" "凭据脱敏场景退出码非 0"
        return
      fi
      if ! reason=$(run_assert "$out3" "$slug" --forbid-substring "$CANARY"); then
        record FAIL "$slug" "$(($(now) - t0))" "凭据脱敏失败: $reason"
        return
      fi
      ;;
  esac

  record PASS "$slug" "$(($(now) - t0))" ""
}

check_fixture() { # name file marker [docker-run-args...]
  name=$1
  file=$2
  marker=$3
  shift 3
  t0=$(now)
  if [ ! -f "$FIX/$file" ]; then
    record FAIL "fixture:$name" "0" "缺少 $FIX/$file"
    return
  fi
  if ! sh -n "$FIX/$file" 2>"$TMP/fsyn"; then
    record FAIL "fixture:$name" "$(($(now) - t0))" "sh -n 失败: $(head -1 "$TMP/fsyn")"
    return
  fi
  if ! "$SHELLCHECK" -s sh "$FIX/$file" > "$TMP/fsc" 2>&1; then
    record FAIL "fixture:$name" "$(($(now) - t0))" "shellcheck: $(head -1 "$TMP/fsc")"
    return
  fi
  if ! image_ok "$IMG_PY"; then
    record FAIL "fixture:$name" "$(($(now) - t0))" "缺少镜像 ${IMG_PY}（不静默跳过）"
    return
  fi
  out="$TMP/fix-$name.log"
  if ! docker_sh "$IMG_PY" "$out" "sh /f/$file" "$@"; then
    record FAIL "fixture:$name" "$(($(now) - t0))" "夹具执行失败，详情 $out / $out.err"
    return
  fi
  if ! grep -q -- "$marker" "$out"; then
    record FAIL "fixture:$name" "$(($(now) - t0))" "缺少断言标记 $marker"
    return
  fi
  record PASS "fixture:$name" "$(($(now) - t0))" ""
}

_check_case() { # label dir subdir name file spec [docker-run-args...]
  c_label=$1
  c_dir=$2
  c_sub=$3
  c_name=$4
  c_file=$5
  c_spec=$6
  shift 6
  t0=$(now)
  # _lib.sh 按目录可选（capability 复用 robust 的库），场景文件与断言器必须存在
  for cf in "$c_dir/$c_file" "$ROBUST_CHECK"; do
    [ -f "$cf" ] || { record FAIL "$c_label:$c_name" "0" "缺少 $cf"; return; }
  done
  for cf in "$c_dir/_lib.sh" "$c_dir/$c_file"; do
    [ -f "$cf" ] || continue
    if ! sh -n "$cf" 2>"$TMP/rsyn"; then
      record FAIL "$c_label:$c_name" "$(($(now) - t0))" "sh -n 失败 ${cf##*/}: $(head -1 "$TMP/rsyn")"
      return
    fi
    if ! "$SHELLCHECK" -s sh "$cf" > "$TMP/rsc" 2>&1; then
      record FAIL "$c_label:$c_name" "$(($(now) - t0))" "shellcheck ${cf##*/}: $(head -1 "$TMP/rsc")"
      return
    fi
  done
  if ! image_ok "$IMG_PY"; then
    record FAIL "$c_label:$c_name" "$(($(now) - t0))" "缺少镜像 ${IMG_PY}（不静默跳过）"
    return
  fi
  rdir="$TMP/$c_label-$c_name"
  mkdir -p "$rdir"
  log="$TMP/$c_label-$c_name.log"
  if ! "$DOCKER" run --rm --entrypoint sh "$@" \
      -v "$W:/w:ro" -v "$FIX:/f:ro" -v "$rdir:/out" \
      -e "CASE=$c_name" -e "OUT=/out" -e "W=/w" \
      "$IMG_PY" -c "sh /f/$c_sub/$c_file" > "$log" 2>&1; then
    record FAIL "$c_label:$c_name" "$(($(now) - t0))" "夹具执行失败: $(tail -1 "$log")"
    return
  fi
  if ! grep -q -- "ROBUST_OK $c_name" "$log"; then
    record FAIL "$c_label:$c_name" "$(($(now) - t0))" "缺少 ROBUST_OK 标记: $(tail -1 "$log")"
    return
  fi
  printf '%s\n' "$c_spec" | tr ';' '\n' > "$TMP/rspec-$c_label-$c_name"
  summary=""
  while IFS= read -r item; do
    item=$(printf '%s' "$item" | sed 's/^[[:space:]]*//;s/[[:space:]]*$//')
    [ -n "$item" ] || continue
    rslug=${item%%:*}
    ropts=""
    case "$item" in
      *:*) ropts=${item#*:} ;;
    esac
    rout="$rdir/$c_name.$rslug.md"
    if [ ! -f "$rout" ]; then
      record FAIL "$c_label:$c_name" "$(($(now) - t0))" "缺少产物 $rslug"
      return
    fi
    if ! rline=$("$PY" "$ROBUST_CHECK" "$rout" "$rslug" --spec "$ropts" 2>&1); then
      record FAIL "$c_label:$c_name" "$(($(now) - t0))" "$rline"
      return
    fi
    summary="${summary}${rline#ROBUST_CHECK }; "
  done < "$TMP/rspec-$c_label-$c_name"
  record PASS "$c_label:$c_name" "$(($(now) - t0))" "$summary"
}

check_robust() { _check_case robust "$ROBUST" robust "$@"; }

check_capability() { _check_case capability "$CAP" capability "$@"; }

check_fixture_or_warn() { # name file marker —— 需 --privileged，受限环境下显式 WARN
  if [ "$NO_PRIV" = 1 ]; then
    record_warn "fixture:$1" 0 "no_privileged_docker（SB01_NO_PRIVILEGED=1：需 --privileged 的夹具未执行，不静默跳过）"
  else
    check_fixture "$1" "$2" "$3" --privileged
  fi
}

check_robust_or_warn() { # name file spec —— 需 --privileged，受限环境下显式 WARN
  if [ "$NO_PRIV" = 1 ]; then
    record_warn "robust:$1" 0 "no_privileged_docker（SB01_NO_PRIVILEGED=1：需 --privileged 的场景未执行，不静默跳过）"
  else
    check_robust "$@" --privileged
  fi
}

check_capability_or_warn() { # name file spec —— 需 --privileged（bind mount /proc），受限环境下显式 WARN
  if [ "$NO_PRIV" = 1 ]; then
    record_warn "capability:$1" 0 "no_privileged_docker（SB01_NO_PRIVILEGED=1：需 --privileged 的能力夹具未执行，不静默跳过）"
  else
    check_capability "$@" --privileged
  fi
}

echo "SB-01 校验开始：python3 镜像=${IMG_PY}；无 python3 镜像=${IMG_SH}；NO_PRIVILEGED=${NO_PRIV}"
echo "工作区 W=$W"
echo ""
if [ "$ROBUST_ONLY" != 1 ]; then
  echo "-- 包静态契约（spec 2.1 / 2.2 / 2.4；全部内置包） --"
  for pkg in $ALL_PKGS; do
    check_static "$pkg"
  done
else
  echo "（SB01_ROBUST_ONLY=1：只跑 E 鲁棒性矩阵）"
fi

if [ "$STATIC_ONLY" = 1 ]; then
  echo ""
  echo "（SB01_STATIC_ONLY=1：跳过 docker 动态检查）"
else
  if [ "$ROBUST_ONLY" != 1 ]; then
    echo ""
    echo "-- 脚本包 --"
    for slug in $SLUGS; do
      check_pkg "$slug"
    done

    echo ""
    echo "-- 红线 2 去重夹具 --"
    check_fixture_or_warn dedup_mount dedup_vmhost.sh DEDUP_MOUNT_OK
    check_fixture dedup_overlay_shim dedup_overlay_shim.sh DEDUP_OVERLAY_OK
    check_fixture_or_warn dedup_overlay_lowerdir dedup_overlay_lowerdir.sh DEDUP_LOWERDIR_OK
    check_fixture dedup_virtual_approx dedup_virtual_approx_shim.sh DEDUP_APPROX_OK

    echo ""
    echo "-- 运行时正常/异常路径夹具 --"
    check_fixture runtime_stats runtime_stats_shim.sh RUNTIME_STATS_OK
    check_fixture runtime_stats_fail runtime_stats_fail_shim.sh RUNTIME_STATS_FAIL_OK

    echo ""
    echo "-- SB-02 能力补齐：host.disk_io（分区/虚拟设备排除 + 延迟告警）与 k8s.metrics（正向 + 降级） --"
    check_capability_or_warn disk_io cap_disk_io.sh 'inspect-host:check=host.disk_io,checkstatus=host.disk_io:pass,metric=disk_io_reads|disk_io_writes|disk_io_read_bytes|disk_io_write_bytes|disk_io_latency_ms,metricval=disk_io_reads:4000|disk_io_writes:6000|disk_io_read_bytes:419430400|disk_io_write_bytes:629145600|disk_io_latency_ms:0.67'
    check_capability_or_warn disk_io_latency cap_disk_io_latency.sh 'inspect-host:status=warning,check=host.disk_io,checkstatus=host.disk_io:warning,metricval=disk_io_latency_ms:60'
    check_capability_or_warn disk_io_missing cap_disk_io_missing.sh 'inspect-host:check=host.disk_io,checkstatus=host.disk_io:warning,nometric=disk_io_reads|disk_io_write_bytes,detail=/proc/diskstats'
    check_capability k8s_metrics cap_k8s_metrics.sh 'inspect-k8s-cluster:status=pass,check=k8s.metrics,checkstatus=k8s.metrics:pass,metricval=k8s_node_cpu_millicores:2000|k8s_node_memory_bytes:4294967296|k8s_pod_cpu_millicores:300|k8s_pod_memory_bytes:671088640|pod_usage:2'
    check_capability k8s_metrics_gap cap_k8s_metrics_gap.sh 'inspect-k8s-cluster:status=pass,check=k8s.metrics,gap=k8s.metrics:k8s.metrics:Metrics API|k8s.namespace_usage:k8s.metrics:Metrics API,nometric=k8s_node_cpu_millicores|k8s_node_memory_bytes|k8s_pod_cpu_millicores|k8s_pod_memory_bytes|pod_usage|ns_usage|ns_cpu|ns_mem,detail=Metrics API'
  fi

  echo ""
  echo "-- SF-08 鲁棒性矩阵（畸形环境真跑；每行给出是否降级与理由） --"
  check_robust longline case_longline.sh 'inspect-host:minbytes=300000,contains=SB01_LONG_LINE,forbid=output.size'
  check_robust nonutf8 case_nonutf8.sh 'inspect-host:minmounts=1,forbid=未采集到可去重'
  check_robust locale_c case_locale_c.sh "$ROBUST_ALL_PKGS"
  check_robust locale_ja case_locale_ja.sh "$ROBUST_ALL_PKGS"
  check_robust tz case_tz.sh 'inspect-host;inspect-k8s-cluster'
  check_robust no_df case_no_df.sh 'inspect-host:status=warning,degraded=1,check=host.disk,checkstatus=host.disk:warning,detail=df 不可用,nometric=disk_percent|disk_total_bytes|disk_used_bytes'
  check_robust no_free case_no_free.sh "$ROBUST_ALL_PKGS"
  check_robust no_awk case_no_awk.sh "$ROBUST_ALL_PKGS"
  check_robust no_python3 case_no_python3.sh "$ROBUST_ALL_FALLBACK"
  check_robust_or_warn proc_meminfo case_proc_meminfo.sh 'inspect-host:gap=host.cpu_memory:cpu_memory:内存使用率不可得,nometric=memory_percent|memory_total_bytes|memory_used_bytes|memory_shared_bytes|memory_available_bytes|swap_used_bytes'
  check_robust_or_warn proc_loadavg case_proc_loadavg.sh 'inspect-host:gap=host.cpu_memory:cpu_memory:1 分钟负载不可得,nometric=load_1m'
  check_robust mounts_symlink case_mounts_symlink.sh 'inspect-host:mount=/tmp/lp/a'
  check_robust mounts_space case_mounts_space.sh 'inspect-host:mount=/mnt/我的 数据'
  check_robust mounts_many case_mounts_many.sh 'inspect-host:minmounts=5000,nocheck=output.size'
fi

echo ""
echo "================ SB-01 校验汇总 ================"
printf '%-30s %-6s %-9s %s\n' "包 / 夹具" "结果" "耗时(s)" "失败原因"
while IFS='|' read -r name st secs reason; do
  printf '%-30s %-6s %-9s %s\n' "$name" "$st" "$secs" "$reason"
done < "$ROWS"
echo "------------------------------------------------"
printf '合计 %d 项：通过 %d，失败 %d，降级 %d\n' "$TOTAL" "$PASSED" "$FAILED" "$WARNED"
if [ "$FAILED" -gt 0 ]; then
  exit 1
fi
if [ "$WARNED" -gt 0 ]; then
  echo "SB-01 VERIFY_PASS_WITH_WARNINGS"
else
  echo "SB-01 VERIFY_ALL_PASS"
fi
