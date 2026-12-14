#!/usr/bin/env bash
# backup_restore.sh 的流程自测：用假 docker 桩验证停写顺序、失败处理与恢复前置校验，
# 不需要真实 Docker，也不会接触任何真实卷/数据库。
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
cat >"${WORK}/deploy/.env" <<'ENV'
POSTGRES_USER=njudilab
POSTGRES_DB=njudilab
CREDENTIAL_ENC_KEY=MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=
ENV

# 假 docker：仅记录调用并模拟 compose/volume/tar/psql 行为。
cat >"${WORK}/bin/docker" <<'STUB'
#!/usr/bin/env bash
set -uo pipefail
echo "$*" >>"${FAKE_LOG}"
STATE="${FAKE_STATE}"
args="$*"
case "$args" in
  "compose version"|"volume ls"*"volume=files") # volume ls 由下方分支细化
    [[ "$args" == "compose version" ]] && exit 0
    [[ ! -f "$STATE/volume_missing" ]] && echo "deploy_files"; exit 0 ;;
  "volume create"*)
    echo "created-volume" >>"$STATE/actions"
    [[ "${FAKE_UNLABELED_VOLUME:-0}" == "1" ]] || rm -f "$STATE/volume_missing" ;;
  "run"*"tar -czf -"*)
    tmp=$(mktemp -d); mkdir -p "$tmp/.tmp"
    if [[ "${FAKE_EMPTY_VOLUME:-0}" != "1" ]]; then printf 'pdf' >"$tmp/a.pdf"; fi
    tar -czf - -C "$tmp" .; rm -rf "$tmp" ;;
  "run"*"find /data -type f"*) echo "${FAKE_FILE_COUNT:-1}" ;;
  "run"*"find /data -mindepth 1"*) echo "${FAKE_VOLUME_ENTRIES:-0}" ;;
  "run"*"tar -xzf -"*) cat >/dev/null; echo "restored-files" >>"$STATE/restored" ;;
  "compose -p deploy -f docker-compose.yml stop backend")
    rm -f "$STATE/backend_running"; echo "stopped" >>"$STATE/actions" ;;
  "compose -p deploy -f docker-compose.yml start backend")
    [[ "${FAKE_START_FAIL:-0}" == "1" ]] && exit 1
    touch "$STATE/backend_running"; echo "started" >>"$STATE/actions" ;;
  "compose -p deploy -f docker-compose.yml up -d postgres") echo "up-postgres" >>"$STATE/actions" ;;
  "compose -p deploy -f docker-compose.yml up -d backend"|"compose -p deploy -f docker-compose.yml up -d nginx")
    echo "up-app" >>"$STATE/actions" ;;
  "compose -p deploy -f docker-compose.yml ps --status running -q backend")
    [[ -f "$STATE/backend_running" ]] && echo "cid" ;;
  "compose -p deploy -f docker-compose.yml exec -T postgres pg_isready"*) exit 0 ;;
  "compose -p deploy -f docker-compose.yml exec -T postgres pg_dump"*)
    [[ "${FAKE_DUMP_FAIL:-0}" == "1" ]] && exit 1
    printf 'FAKE-PG-DUMP' ;;
  "compose -p deploy -f docker-compose.yml exec -T postgres pg_restore -l") cat >/dev/null ;;
  "compose -p deploy -f docker-compose.yml exec -T postgres pg_restore -U"*)
    cat >/dev/null; echo "restored-db" >>"$STATE/restored" ;;
  "compose -p deploy -f docker-compose.yml exec -T postgres psql"*) echo "${FAKE_TABLE_COUNT:-0}" ;;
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
make_backup() {
  "${TARGET_SCRIPT}" backup --deploy-dir "${WORK}/deploy" --backup-dir "${WORK}/backups" >/dev/null 2>&1
  find "${WORK}/backups" -mindepth 1 -maxdepth 1 -type d | head -1
}

echo "场景 1：正常备份"
reset_state
"${TARGET_SCRIPT}" backup --deploy-dir "${WORK}/deploy" --backup-dir "${WORK}/backups" >/dev/null 2>&1 &&
  ok "备份成功" || bad "备份失败"
dir="$(find "${WORK}/backups" -mindepth 1 -maxdepth 1 -type d | head -1)"
[[ -s "${dir}/db.dump" && -s "${dir}/files.tar.gz" && -f "${dir}/SHA256SUMS" && -f "${dir}/files.count" ]] &&
  ok "产物齐全（含 files.count 基线）" || bad "产物缺失"
(cd "${dir}" && sha256sum -c SHA256SUMS >/dev/null 2>&1) && ok "校验和通过" || bad "校验和失败"
grep -rq "CREDENTIAL_ENC_KEY" "${dir}" 2>/dev/null && bad "备份泄露密钥" || ok "备份不含密钥"
[[ -f "${FAKE_STATE}/backend_running" ]] && ok "备份后恢复 backend" || bad "backend 未恢复"
stop_line=$(grep -n "stop backend" "${FAKE_LOG}" | head -1 | cut -d: -f1)
dump_line=$(grep -n "pg_dump" "${FAKE_LOG}" | head -1 | cut -d: -f1)
[[ -n "${stop_line}" && -n "${dump_line}" && "${stop_line}" -lt "${dump_line}" ]] &&
  ok "停写先于 pg_dump" || bad "停写顺序错误"

echo "场景 2：零文件卷（仅目录）备份"
reset_state
FAKE_EMPTY_VOLUME=1 FAKE_FILE_COUNT=0 "${TARGET_SCRIPT}" backup \
  --deploy-dir "${WORK}/deploy" --backup-dir "${WORK}/backups" >/dev/null 2>&1 &&
  ok "零文件卷备份成功" || bad "零文件卷备份失败（files.count 统计不应中断）"
dir="$(find "${WORK}/backups" -mindepth 1 -maxdepth 1 -type d | head -1)"
[[ "$(cat "${dir}/files.count")" == "0" ]] && ok "files.count = 0" || bad "files.count 不为 0"
FAKE_FILE_COUNT=0 "${TARGET_SCRIPT}" restore --from "${dir}" --deploy-dir "${WORK}/deploy" >/dev/null 2>&1 &&
  ok "零文件卷可恢复" || bad "零文件卷恢复失败"

echo "场景 3：备份失败清理与 backend 恢复"
reset_state
FAKE_DUMP_FAIL=1 "${TARGET_SCRIPT}" backup --deploy-dir "${WORK}/deploy" --backup-dir "${WORK}/backups" >/dev/null 2>&1 &&
  bad "失败备份返回 0" || ok "备份失败返回非零"
[[ -z "$(find "${WORK}/backups" -mindepth 1 -maxdepth 1 -type d | head -1)" ]] &&
  ok "失败产物已清理" || bad "失败产物残留"
[[ -f "${FAKE_STATE}/backend_running" ]] && ok "失败后恢复 backend" || bad "backend 未恢复"

echo "场景 4：损坏备份拒绝恢复"
reset_state
mkdir -p "${WORK}/backups/corrupt"
printf 'x' >"${WORK}/backups/corrupt/db.dump"
printf 'x' >"${WORK}/backups/corrupt/files.tar.gz"
printf 'deadbeef  db.dump\n' >"${WORK}/backups/corrupt/SHA256SUMS"
"${TARGET_SCRIPT}" restore --from "${WORK}/backups/corrupt" --deploy-dir "${WORK}/deploy" >/dev/null 2>&1 &&
  bad "损坏备份被接受" || ok "损坏备份被拒绝"
grep -q "up-app" "${FAKE_STATE}/actions" 2>/dev/null && bad "损坏备份后启动应用" || ok "未启动应用"

echo "场景 5：库/卷非空拒绝覆盖"
reset_state
good="$(make_backup)"
: >"${FAKE_LOG}"
FAKE_TABLE_COUNT=5 "${TARGET_SCRIPT}" restore --from "${good}" --deploy-dir "${WORK}/deploy" >/dev/null 2>&1 &&
  bad "库非空仍恢复" || ok "库非空被拒绝"
grep -q "restored-db" "${FAKE_STATE}/restored" 2>/dev/null && bad "库非空仍写入" || ok "未写入数据"
: >"${FAKE_LOG}"
FAKE_VOLUME_ENTRIES=2 "${TARGET_SCRIPT}" restore --from "${good}" --deploy-dir "${WORK}/deploy" >/dev/null 2>&1 &&
  bad "卷非空仍恢复" || ok "卷非空被拒绝"

echo "场景 6：空环境恢复顺序与缺卷补建"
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

echo "场景 7：无 Compose 标签的同名卷明确报错"
reset_state
good="$(make_backup)"
touch "${FAKE_STATE}/volume_missing"
: >"${FAKE_LOG}"
out=$(FAKE_UNLABELED_VOLUME=1 "${TARGET_SCRIPT}" restore --from "${good}" --deploy-dir "${WORK}/deploy" 2>&1)
[[ $? -ne 0 ]] && ok "缺标签卷时拒绝恢复" || bad "缺标签卷仍继续"
echo "${out}" | grep -q "缺少 Compose 标签" && ok "提示明确要求处理无标签卷" || bad "提示不明确: ${out}"
grep -q "restored-db" "${FAKE_STATE}/restored" 2>/dev/null && bad "缺标签卷仍写入" || ok "未写入数据"

echo "场景 8：备份成功后 backend 无法恢复时告警可见"
reset_state
out=$(FAKE_START_FAIL=1 "${TARGET_SCRIPT}" backup \
  --deploy-dir "${WORK}/deploy" --backup-dir "${WORK}/backups" 2>&1)
echo "${out}" | grep -q "backend 启动失败" && ok "告警写入 stderr 可观测" || bad "告警缺失: ${out}"
dir="$(find "${WORK}/backups" -mindepth 1 -maxdepth 1 -type d | head -1)"
[[ -f "${dir}/SHA256SUMS" ]] && ok "备份数据本身仍完整" || bad "备份产物被误删"

echo "场景 9：文件数不一致与参数校验"
reset_state
good="$(make_backup)"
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
