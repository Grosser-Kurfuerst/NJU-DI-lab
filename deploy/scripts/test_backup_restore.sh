#!/usr/bin/env bash
# backup_restore.sh 的流程自测：用假 docker 桩验证停写顺序、状态查询失败、失败处理、
# 退出码语义与恢复前置校验，不需要真实 Docker，也不会接触任何真实卷/数据库。
# 用法：deploy/scripts/test_backup_restore.sh
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TARGET_SCRIPT="${SCRIPT_DIR}/backup_restore.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "${WORK}"' EXIT

export FAKE_STATE="${WORK}/state"
export FAKE_LOG="${WORK}/calls.log"
mkdir -p "${FAKE_STATE}" "${WORK}/bin" "${WORK}/deploy" "${WORK}/backups"
export PATH="${WORK}/bin:${PATH}"

cat >"${WORK}/deploy/docker-compose.yml" <<'YML'
name: deploy
services: {}
YML
# 故意不写 POSTGRES_USER/POSTGRES_DB：脚本必须复用容器内实际生效的值。
cat >"${WORK}/deploy/.env" <<'ENV'
CREDENTIAL_ENC_KEY=MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=
ENV

# 假 docker：记录调用并模拟 compose/volume/tar/psql（数据库命令均在容器内 sh -c 执行）。
cat >"${WORK}/bin/docker" <<'STUB'
#!/usr/bin/env bash
set -uo pipefail
echo "$*" >>"${FAKE_LOG}"
STATE="${FAKE_STATE}"
args="$*"
# 部署相关 compose 必须在不带 -f 的部署目录内执行，否则 docker-compose.override.yml 不会被加载。
if [[ "$args" == "compose "* && "$args" != "compose version" ]]; then
  if [[ ! -f docker-compose.yml ]]; then
    echo "stub: compose 未在部署目录执行，无法自动加载 override" >>"${FAKE_LOG}"
    exit 1
  fi
  if [[ "$args" == *"docker-compose.yml"* ]]; then
    echo "stub: 显式 -f 会跳过 override" >>"${FAKE_LOG}"
    exit 1
  fi
fi
case "$args" in
  "compose version") exit 0 ;;
  "volume ls"*"volume=files")
    [[ ! -f "$STATE/volume_missing" ]] && echo "deploy_files"; exit 0 ;;
  "volume create"*)
    echo "created-volume" >>"$STATE/actions"
    [[ "${FAKE_UNLABELED_VOLUME:-0}" == "1" ]] || rm -f "$STATE/volume_missing" ;;
  "run"*"tar -czf -"*)
    if [[ "${FAKE_BAD_ARCHIVE:-0}" == "1" ]]; then printf 'not-a-gzip-archive'; exit 0; fi
    tmp=$(mktemp -d); mkdir -p "$tmp/.tmp"
    if [[ "${FAKE_EMPTY_VOLUME:-0}" != "1" ]]; then printf 'pdf' >"$tmp/a.pdf"; fi
    tar -czf - -C "$tmp" .; rm -rf "$tmp" ;;
  "run"*"find /data -type f"*) echo "${FAKE_FILE_COUNT:-1}" ;;
  "run"*"find /data -mindepth 1"*) echo "${FAKE_VOLUME_ENTRIES:-0}" ;;
  "run"*"tar -xzf -"*) cat >/dev/null; echo "restored-files" >>"$STATE/restored" ;;
  "compose -p deploy ps --status running -q backend")
    count=$(cat "$STATE/ps_count" 2>/dev/null || echo 0); count=$((count + 1))
    echo "$count" >"$STATE/ps_count"
    case "${FAKE_PS_FAIL_MODE:-none}" in
      always) exit 1 ;;
      after_stop) [[ ${count} -gt 1 ]] && exit 1 ;;
    esac
    [[ -f "$STATE/backend_running" ]] && echo "cid" ;;
  "compose -p deploy stop backend")
    echo "stopped" >>"$STATE/actions"
    [[ "${FAKE_PS_STUCK:-0}" == "1" ]] || rm -f "$STATE/backend_running" ;;
  "compose -p deploy start backend")
    [[ "${FAKE_START_FAIL:-0}" == "1" ]] && exit 1
    touch "$STATE/backend_running"; echo "started" >>"$STATE/actions" ;;
  "compose -p deploy up -d postgres") echo "up-postgres" >>"$STATE/actions" ;;
  "compose -p deploy up -d backend"|"compose -p deploy up -d nginx")
    echo "up-app" >>"$STATE/actions" ;;
  *"pg_isready"*) exit 0 ;;
  *"pg_dump"*)
    [[ "${FAKE_DUMP_FAIL:-0}" == "1" ]] && exit 1
    printf 'FAKE-PG-DUMP' ;;
  *"pg_restore -l"*) cat >/dev/null ;;
  *"pg_restore -U"*) cat >/dev/null; echo "restored-db" >>"$STATE/restored" ;;
  *"psql"*) echo "${FAKE_TABLE_COUNT:-0}" ;;
esac
exit 0
STUB
chmod +x "${WORK}/bin/docker"

pass=0
fail=0
ok() { printf '  ok  %s\n' "$1"; pass=$((pass + 1)); }
bad() { printf 'FAIL  %s\n' "$1"; fail=$((fail + 1)); }
reset_state() {
  rm -rf "${FAKE_STATE}" "${WORK}/backups"
  mkdir -p "${FAKE_STATE}" "${WORK}/backups"
  touch "${FAKE_STATE}/backend_running"
  : >"${FAKE_LOG}"
}
backup_dirs() { find "${WORK}/backups" -mindepth 1 -maxdepth 1 -type d 2>/dev/null | sort; }
make_backup() {
  "${TARGET_SCRIPT}" backup --deploy-dir "${WORK}/deploy" --backup-dir "${WORK}/backups" >/dev/null 2>&1
  backup_dirs | head -1
}
started_backend() { grep -q "start backend" "${FAKE_LOG}"; }
no_dump() { ! grep -q "pg_dump" "${FAKE_LOG}"; }

echo "场景 1：正常备份"
reset_state
"${TARGET_SCRIPT}" backup --deploy-dir "${WORK}/deploy" --backup-dir "${WORK}/backups" >/dev/null 2>&1 &&
  ok "备份成功" || bad "备份失败"
dir="$(backup_dirs | head -1)"
[[ -s "${dir}/db.dump" && -s "${dir}/files.tar.gz" && -f "${dir}/SHA256SUMS" && -f "${dir}/files.count" ]] &&
  ok "产物齐全（含 files.count 基线）" || bad "产物缺失"
(cd "${dir}" && sha256sum -c SHA256SUMS >/dev/null 2>&1) && ok "校验和通过" || bad "校验和失败"
grep -rq "CREDENTIAL_ENC_KEY" "${dir}" 2>/dev/null && bad "备份泄露密钥" || ok "备份不含密钥"
[[ -f "${FAKE_STATE}/backend_running" ]] && ok "备份后恢复 backend" || bad "backend 未恢复"
stop_line=$(grep -n "stop backend" "${FAKE_LOG}" | head -1 | cut -d: -f1)
dump_line=$(grep -n "pg_dump" "${FAKE_LOG}" | head -1 | cut -d: -f1)
[[ -n "${stop_line}" && -n "${dump_line}" && "${stop_line}" -lt "${dump_line}" ]] &&
  ok "停写先于 pg_dump" || bad "停写顺序错误"
if grep -q "compose -p deploy" "${FAKE_LOG}" && ! grep -q -- "-f " "${FAKE_LOG}"; then
  ok "compose 调用不带 -f（自动加载 docker-compose.override.yml）"
else
  bad "compose 调用显式 -f 或未在部署目录执行，会跳过 override"
fi
out=$("${TARGET_SCRIPT}" backup --deploy-dir "${WORK}/deploy" --backup-dir "${WORK}/backups" 2>&1)
resume_line=$(grep -n "恢复 backend 运行" <<<"${out}" | head -1 | cut -d: -f1)
verify_line=$(grep -n "校验文件卷归档可读性" <<<"${out}" | head -1 | cut -d: -f1)
[[ -n "${resume_line}" && -n "${verify_line}" && "${resume_line}" -lt "${verify_line}" ]] &&
  ok "归档可读性校验在停写窗口之外（恢复 backend 之后）" || bad "归档校验仍在停写窗口内"

echo "场景 2：数据库参数复用容器实际配置"
db_calls=$(grep -E "pg_dump|pg_restore|psql|pg_isready" "${FAKE_LOG}")
if grep -q 'pg_dump -U \"\$POSTGRES_USER\" -d \"\$POSTGRES_DB\"' <<<"${db_calls}"; then
  ok "数据库命令在容器内使用 POSTGRES_USER/POSTGRES_DB"
else
  bad "数据库命令未复用容器环境: ${db_calls}"
fi
grep -q "njudilab" "${FAKE_LOG}" && bad "日志出现硬编码数据库名/用户名" || ok "未硬编码数据库名与用户名"
grep -q "POSTGRES_PASSWORD" "${FAKE_LOG}" && bad "日志出现密码变量" || ok "日志不含密码"
# 自定义库名/用户名（容器内生效）与默认配置走同一条容器命令，不依赖主机侧解析。
custom_env="${WORK}/customdeploy"
mkdir -p "${custom_env}" && cp "${WORK}/deploy/docker-compose.yml" "${custom_env}/"
printf 'POSTGRES_USER=custom_user\nPOSTGRES_DB=custom_db\nCREDENTIAL_ENC_KEY=MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=\n' \
  >"${custom_env}/.env"
reset_state
"${TARGET_SCRIPT}" backup --deploy-dir "${custom_env}" --backup-dir "${WORK}/backups" >/dev/null 2>&1 &&
  ok "自定义数据库名/用户名备份成功" || bad "自定义配置备份失败"
grep -q "custom_db" "${FAKE_LOG}" && bad "主机侧解析了自定义库名（应交给容器）" || ok "自定义配置同样由容器生效"

echo "场景 3：初始状态查询失败立即中止"
reset_state
out=$(FAKE_PS_FAIL_MODE=always "${TARGET_SCRIPT}" backup \
  --deploy-dir "${WORK}/deploy" --backup-dir "${WORK}/backups" 2>&1); rc=$?
[[ ${rc} -ne 0 ]] && ok "查询失败返回非零" || bad "查询失败仍返回 0"
no_dump && ok "查询失败未执行 pg_dump" || bad "查询失败仍执行 pg_dump"
grep -q "tar -czf -" "${FAKE_LOG}" && bad "查询失败仍归档文件" || ok "查询失败未归档文件"
[[ -z "$(backup_dirs)" ]] && ok "未留下备份目录" || bad "残留备份目录"
echo "${out}" | grep -q "无法查询 backend 运行状态" && ok "错误信息指明状态查询失败" || bad "错误信息不明确: ${out}"

echo "场景 4：停止后复核失败中止并恢复原运行状态"
reset_state
out=$(FAKE_PS_FAIL_MODE=after_stop "${TARGET_SCRIPT}" backup \
  --deploy-dir "${WORK}/deploy" --backup-dir "${WORK}/backups" 2>&1); rc=$?
[[ ${rc} -ne 0 ]] && ok "复核失败返回非零" || bad "复核失败仍返回 0"
no_dump && ok "复核失败未执行 pg_dump" || bad "复核失败仍执行 pg_dump"
started_backend && ok "尝试恢复 backend" || bad "未尝试恢复 backend"
started_backend && [[ -f "${FAKE_STATE}/backend_running" ]] && ok "backend 恢复为运行状态" || bad "backend 未恢复"
[[ -z "$(backup_dirs)" ]] && ok "未留下备份目录" || bad "残留备份目录"

echo "场景 5：停止后仍在运行则中止"
reset_state
out=$(FAKE_PS_STUCK=1 "${TARGET_SCRIPT}" backup \
  --deploy-dir "${WORK}/deploy" --backup-dir "${WORK}/backups" 2>&1); rc=$?
[[ ${rc} -ne 0 ]] && ok "停止未生效返回非零" || bad "停止未生效仍返回 0"
no_dump && ok "停止未生效未执行 pg_dump" || bad "停止未生效仍执行 pg_dump"
echo "${out}" | grep -q "停止后仍在运行" && ok "提示指明停止未生效" || bad "提示不明确: ${out}"

echo "场景 6：零文件卷（仅目录）备份"
reset_state
FAKE_EMPTY_VOLUME=1 FAKE_FILE_COUNT=0 "${TARGET_SCRIPT}" backup \
  --deploy-dir "${WORK}/deploy" --backup-dir "${WORK}/backups" >/dev/null 2>&1 &&
  ok "零文件卷备份成功" || bad "零文件卷备份失败"
dir="$(backup_dirs | head -1)"
[[ "$(cat "${dir}/files.count")" == "0" ]] && ok "files.count = 0" || bad "files.count 不为 0"
FAKE_FILE_COUNT=0 "${TARGET_SCRIPT}" restore --from "${dir}" --deploy-dir "${WORK}/deploy" >/dev/null 2>&1 &&
  ok "零文件卷可恢复" || bad "零文件卷恢复失败"

echo "场景 7：备份成功但 backend 恢复失败"
reset_state
out=$(FAKE_START_FAIL=1 "${TARGET_SCRIPT}" backup \
  --deploy-dir "${WORK}/deploy" --backup-dir "${WORK}/backups" 2>&1); rc=$?
[[ ${rc} -ne 0 ]] && ok "恢复失败返回非零" || bad "恢复失败仍返回 0"
dir="$(backup_dirs | head -1)"
[[ -n "${dir}" && -f "${dir}/SHA256SUMS" && -s "${dir}/db.dump" ]] &&
  ok "完整有效备份仍保留" || bad "有效备份被误删"
echo "${out}" | grep -q "备份数据已完成并通过校验" && ok "提示备份有效但后端恢复失败" || bad "提示不明确: ${out}"
echo "${out}" | grep -q "start backend" && ok "给出手动恢复命令" || bad "缺少手动恢复命令"

echo "场景 8：备份失败且 backend 恢复失败"
reset_state
out=$(FAKE_DUMP_FAIL=1 FAKE_START_FAIL=1 "${TARGET_SCRIPT}" backup \
  --deploy-dir "${WORK}/deploy" --backup-dir "${WORK}/backups" 2>&1); rc=$?
[[ ${rc} -ne 0 ]] && ok "返回非零" || bad "失败却返回 0"
[[ -z "$(backup_dirs)" ]] && ok "不完整产物已清理" || bad "残留不完整产物"
echo "${out}" | grep -q "备份失败" && ok "备份失败原因可观察" || bad "缺少备份失败提示: ${out}"
echo "${out}" | grep -q "备份失败且 backend 恢复失败" && ok "backend 恢复失败可观察" || bad "缺少 backend 提示: ${out}"

echo "场景 9：backend 原本未运行时保持停止"
reset_state
rm -f "${FAKE_STATE}/backend_running"
"${TARGET_SCRIPT}" backup --deploy-dir "${WORK}/deploy" --backup-dir "${WORK}/backups" >/dev/null 2>&1 &&
  ok "原未运行时备份成功" || bad "原未运行时备份失败"
started_backend && bad "原未运行却被启动" || ok "未自动启动 backend"
grep -q "stop backend" "${FAKE_LOG}" && bad "对未运行的 backend 执行 stop" || ok "未对未运行 backend 执行 stop"

echo "场景 10：归档不可读判定备份失败"
reset_state
out=$(FAKE_BAD_ARCHIVE=1 "${TARGET_SCRIPT}" backup \
  --deploy-dir "${WORK}/deploy" --backup-dir "${WORK}/backups" 2>&1); rc=$?
[[ ${rc} -ne 0 ]] && ok "归档不可读返回非零" || bad "归档不可读仍返回 0"
[[ -z "$(backup_dirs)" ]] && ok "归档不可读清理本次目录" || bad "残留损坏备份目录"
[[ -f "${FAKE_STATE}/backend_running" ]] && ok "归档不可读时 backend 已恢复" || bad "backend 未恢复"
echo "${out}" | grep -q "归档不可读" && ok "提示指明归档不可读" || bad "提示不明确: ${out}"

echo "场景 11：损坏备份拒绝恢复"
reset_state
mkdir -p "${WORK}/backups/corrupt"
printf 'x' >"${WORK}/backups/corrupt/db.dump"
printf 'x' >"${WORK}/backups/corrupt/files.tar.gz"
printf 'deadbeef  db.dump\n' >"${WORK}/backups/corrupt/SHA256SUMS"
"${TARGET_SCRIPT}" restore --from "${WORK}/backups/corrupt" --deploy-dir "${WORK}/deploy" >/dev/null 2>&1 &&
  bad "损坏备份被接受" || ok "损坏备份被拒绝"
grep -q "up-app" "${FAKE_STATE}/actions" 2>/dev/null && bad "损坏备份后启动应用" || ok "未启动应用"

echo "场景 12：库/卷非空拒绝覆盖"
reset_state
good="$(make_backup)"
FAKE_TABLE_COUNT=5 "${TARGET_SCRIPT}" restore --from "${good}" --deploy-dir "${WORK}/deploy" >/dev/null 2>&1 &&
  bad "库非空仍恢复" || ok "库非空被拒绝"
grep -q "restored-db" "${FAKE_STATE}/restored" 2>/dev/null && bad "库非空仍写入" || ok "未写入数据"
FAKE_VOLUME_ENTRIES=2 "${TARGET_SCRIPT}" restore --from "${good}" --deploy-dir "${WORK}/deploy" >/dev/null 2>&1 &&
  bad "卷非空仍恢复" || ok "卷非空被拒绝"

echo "场景 13：空环境恢复顺序与缺卷补建"
reset_state
good="$(make_backup)"
touch "${FAKE_STATE}/volume_missing"
: >"${FAKE_LOG}"
"${TARGET_SCRIPT}" restore --from "${good}" --deploy-dir "${WORK}/deploy" >/dev/null 2>&1 &&
  ok "空环境恢复成功" || bad "空环境恢复失败"
grep -q "volume create" "${FAKE_LOG}" && ok "缺失卷已按约定补建" || bad "未补建缺失卷"
pg_line=$(grep -n "up -d postgres" "${FAKE_LOG}" | head -1 | cut -d: -f1)
db_line=$(grep -n "pg_restore -U" "${FAKE_LOG}" | head -1 | cut -d: -f1)
app_line=$(grep -n "up -d backend" "${FAKE_LOG}" | head -1 | cut -d: -f1)
[[ -n "${pg_line}" && -n "${db_line}" && -n "${app_line}" && "${pg_line}" -lt "${db_line}" && "${db_line}" -lt "${app_line}" ]] &&
  ok "顺序为 启动PG → 恢复 → 启动应用" || bad "恢复顺序错误"
grep -q -- "-f " "${FAKE_LOG}" && bad "恢复流程显式 -f 会跳过 override" || ok "恢复流程同样自动加载 override"
grep -q 'pg_restore -U \"\$POSTGRES_USER\" -d \"\$POSTGRES_DB\"' "${FAKE_LOG}" &&
  ok "恢复同样在容器内使用 POSTGRES_USER/POSTGRES_DB" || bad "恢复未复用容器环境"

echo "场景 14：无标签卷、文件数不一致与参数校验"
reset_state
good="$(make_backup)"
touch "${FAKE_STATE}/volume_missing"
out=$(FAKE_UNLABELED_VOLUME=1 "${TARGET_SCRIPT}" restore --from "${good}" --deploy-dir "${WORK}/deploy" 2>&1)
[[ $? -ne 0 ]] && ok "缺标签卷时拒绝恢复" || bad "缺标签卷仍继续"
echo "${out}" | grep -q "缺少 Compose 标签" && ok "提示明确要求处理无标签卷" || bad "提示不明确: ${out}"
FAKE_FILE_COUNT=9 "${TARGET_SCRIPT}" restore --from "${good}" --deploy-dir "${WORK}/deploy" >/dev/null 2>&1 &&
  bad "文件数不一致仍恢复" || ok "文件数不一致被拒绝"
"${TARGET_SCRIPT}" restore --deploy-dir "${WORK}/deploy" >/dev/null 2>&1 &&
  bad "缺 --from 未拒绝" || ok "缺 --from 被拒绝"
mkdir -p "${WORK}/envless" && cp "${WORK}/deploy/docker-compose.yml" "${WORK}/envless/"
"${TARGET_SCRIPT}" backup --deploy-dir "${WORK}/envless" --backup-dir "${WORK}/backups" >/dev/null 2>&1 &&
  bad "缺 .env 未拒绝" || ok "缺 .env 被拒绝"

echo
echo "通过 ${pass} 项，失败 ${fail} 项"
[[ ${fail} -eq 0 ]]
