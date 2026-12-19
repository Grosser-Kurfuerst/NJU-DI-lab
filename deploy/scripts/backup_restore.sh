#!/usr/bin/env bash
# 生产数据备份与空环境恢复：PostgreSQL 逻辑备份 + /data/files 完整归档。
# 用法：
#   ./backup_restore.sh backup  [--deploy-dir DIR] [--backup-dir DIR]
#   ./backup_restore.sh restore --from DIR [--deploy-dir DIR]
# 默认部署目录 /opt/njudilab/deploy，Compose 项目名 deploy，备份根目录 /opt/njudilab/backups。
#
# 安全边界：CREDENTIAL_ENC_KEY 属于独立密钥，绝不写入数据备份包或日志，须单独保管；
# 恢复时沿用原密钥才能解密历史 SSH 与 ClickHouse 凭据。
set -euo pipefail

PROJECT="deploy"
DEPLOY_DIR="${DEPLOY_DIR:-/opt/njudilab/deploy}"
BACKUP_ROOT="${BACKUP_ROOT:-/opt/njudilab/backups}"
FROM_DIR=""

# 不显式指定 -f：让 Compose 在部署目录自动加载 docker-compose.yml 与机器专属的
# docker-compose.override.yml（如本机 Docker Socket 挂载），与 normal 部署使用同一组配置。
COMPOSE=(docker compose -p "${PROJECT}")

log() { printf '[%s] %s\n' "$(date '+%F %T')" "$*"; }
die() { printf '错误: %s\n' "$*" >&2; exit 1; }

usage() {
  sed -n '2,9p' "$0" | sed 's/^# \{0,1\}//'
  exit 1
}

parse_args() {
  local action="${1:-}"
  shift || true
  case "${action}" in
    backup | restore) COMMAND="${action}" ;;
    *) usage ;;
  esac
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --deploy-dir) DEPLOY_DIR="${2:?缺少目录}"; shift 2 ;;
      --backup-dir) BACKUP_ROOT="${2:?缺少目录}"; shift 2 ;;
      --from) FROM_DIR="${2:?缺少目录}"; shift 2 ;;
      *) die "未知参数 $1" ;;
    esac
  done
  DEPLOY_DIR="$(cd "${DEPLOY_DIR}" 2>/dev/null && pwd)" || die "部署目录不存在：${DEPLOY_DIR}"
  [[ -f "${DEPLOY_DIR}/docker-compose.yml" && -f "${DEPLOY_DIR}/.env" ]] ||
    die "部署目录缺少 docker-compose.yml 或 .env：${DEPLOY_DIR}"
}

# env_value 读取 .env 中的键（不 source，避免执行任意内容）。
env_value() {
  local key="$1" default="$2" value
  value="$(grep -E "^${key}=" "${DEPLOY_DIR}/.env" | tail -n1 | cut -d= -f2- || true)"
  printf '%s' "${value:-${default}}"
}

# require_credential_key 在恢复前确认独立密钥存在：恢复后必须用它解密历史凭据。
require_credential_key() {
  [[ -n "$(env_value CREDENTIAL_ENC_KEY "")" ]] ||
    die ".env 未配置 CREDENTIAL_ENC_KEY，恢复后将无法解密历史 SSH/ClickHouse 凭据"
}

# compose 在部署目录内执行，确保读到同一份 .env 与相对路径。
compose() { (cd "${DEPLOY_DIR}" && "${COMPOSE[@]}" "$@"); }

# files_volume 通过 Compose 标签定位 /data/files 对应的命名卷（不存在时输出空串）。
files_volume() {
  docker volume ls -q \
    --filter "label=com.docker.compose.project=${PROJECT}" \
    --filter "label=com.docker.compose.volume=files"
}

# require_files_volume 返回卷名，不存在则报错。
require_files_volume() {
  local volume
  volume="$(files_volume)"
  [[ -n "${volume}" ]] || die "未找到 Compose 项目 ${PROJECT} 的 files 数据卷"
  printf '%s' "${volume}"
}

# ensure_files_volume 在干净环境（down -v 后）先按 Compose 命名约定补建数据卷：
# `up -d postgres` 只创建 postgres 自身依赖的卷，不会为未启动的 backend 建 files 卷。
ensure_files_volume() {
  [[ -z "$(files_volume)" ]] || return 0
  log "files 数据卷不存在，按 Compose 约定创建 ${PROJECT}_files"
  docker volume create \
    --label "com.docker.compose.project=${PROJECT}" \
    --label "com.docker.compose.volume=files" \
    "${PROJECT}_files" >/dev/null
  # 同名卷已存在但缺 Compose 标签时 create 不会补标签，这里明确暴露而不是静默继续。
  [[ -n "$(files_volume)" ]] ||
    die "${PROJECT}_files 已存在但缺少 Compose 标签，请确认该卷为空后手动删除（或改用带标签的同名卷）再重试"
}

# 数据库相关命令一律在 PostgreSQL 容器内执行，直接复用容器实际生效的
# POSTGRES_USER / POSTGRES_DB，避免主机侧重复解析 .env 与默认值不一致（不读取、不输出密码）。
wait_postgres_healthy() {
  local i
  for i in $(seq 1 60); do
    if compose exec -T postgres sh -c 'pg_isready -U "$POSTGRES_USER" -d "$POSTGRES_DB"' >/dev/null 2>&1; then
      return 0
    fi
    sleep 2
  done
  die "PostgreSQL 未能进入健康状态"
}

# backend_state 输出 running / stopped；docker compose ps 执行失败时返回非零（绝不吞错）。
backend_state() {
  local out
  out="$(compose ps --status running -q backend)" || return 1
  if [[ -n "${out}" ]]; then
    printf 'running'
  else
    printf 'stopped'
  fi
}

# resolve_backend_state 明确区分运行 / 未运行 / 查询失败，查询失败立即终止备份。
resolve_backend_state() {
  local state
  if ! state="$(backend_state)"; then
    die "无法查询 backend 运行状态（docker compose ps 执行失败），已中止备份，未执行数据库与文件归档"
  fi
  case "${state}" in
    running) BACKEND_WAS_RUNNING=1 ;;
    stopped) BACKEND_WAS_RUNNING=0 ;;
    *) die "backend 状态未知（${state}），已中止备份" ;;
  esac
  log "backend 当前状态：${state}"
}

# 停写窗口：停止 backend 并确认已退出，PostgreSQL 保持运行。
stop_backend() {
  if [[ "${BACKEND_WAS_RUNNING}" != "1" ]]; then
    log "backend 原本未运行，直接进入一致性快照（结束后不会自动启动）"
    return 0
  fi
  log "停止 backend 以进入短暂停写窗口"
  compose stop backend >/dev/null || die "停止 backend 失败，已中止备份"
  local state
  if ! state="$(backend_state)"; then
    die "停止后无法复核 backend 状态（docker compose ps 执行失败），已中止备份"
  fi
  [[ "${state}" == "stopped" ]] ||
    die "backend 停止后仍在运行，已中止备份（避免不一致快照）"
}

# start_backend 只在备份前确实运行时尝试一次；失败由调用方决定退出码，避免 trap 重复启动。
start_backend() {
  [[ "${BACKEND_WAS_RUNNING}" == "1" && "${BACKEND_STARTED}" != "1" ]] || return 0
  BACKEND_STARTED=1
  log "恢复 backend 运行"
  if ! compose start backend >/dev/null; then
    printf '警告：backend 启动失败，请手动执行 docker compose -p %s start backend\n' "${PROJECT}" >&2
    return 1
  fi
  return 0
}

# dump_database 输出自定义格式备份到标准输出（供重定向落盘与校验）。
dump_database() {
  compose exec -T postgres sh -c 'pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc --no-owner'
}

# 校验 dump 可被 pg_restore 读取，避免把不完整备份当成功。
validate_dump() {
  compose exec -T postgres sh -c 'pg_restore -l' >/dev/null
}

# archive_files 归档整个 files 卷（tar.gz 到标准输出）。
archive_files() {
  docker run --rm -v "$(require_files_volume):/data:ro" alpine:3.20 tar -czf - -C /data .
}

# extract_files 把归档解压进 files 卷（先清空，仅用于空环境恢复）。
extract_files() {
  local archive="$1"
  docker run --rm -i -v "$(require_files_volume):/data" alpine:3.20 \
    sh -c 'rm -rf /data/* && tar -xzf - -C /data' <"${archive}"
}

# volume_entry_count 统计 files 卷内的条目数，用于拒绝覆盖已有数据。
volume_entry_count() {
  docker run --rm -v "$(require_files_volume):/data:ro" alpine:3.20 \
    sh -c 'find /data -mindepth 1 | wc -l'
}

# volume_file_count 统计 files 卷内普通文件数，用于恢复后与备份基线比对。
volume_file_count() {
  docker run --rm -v "$(require_files_volume):/data:ro" alpine:3.20 \
    sh -c 'find /data -type f | wc -l'
}

database_table_count() {
  compose exec -T postgres sh -c \
    "psql -U \"\$POSTGRES_USER\" -d \"\$POSTGRES_DB\" -tAc \"SELECT count(*) FROM information_schema.tables WHERE table_schema='public'\""
}

backup() {
  local stamp target
  # 状态与产物哨兵先就绪，保证中途失败时 trap 能正确清理与复位。
  BACKEND_WAS_RUNNING=0
  BACKEND_STARTED=0
  BACKEND_RESTORE_FAILED=0
  BACKUP_TARGET=""
  BACKUP_OK=0
  trap 'backup_exit' EXIT

  # 任何后续动作之前先确定 backend 状态：查询失败立即终止，不产生快照。
  resolve_backend_state

  stamp="$(date '+%Y%m%d-%H%M%S')"
  target="${BACKUP_ROOT}/${stamp}"
  mkdir -p "${target}"
  chmod 700 "${target}"
  BACKUP_TARGET="${target}"
  log "备份目录：${target}（CREDENTIAL_ENC_KEY 不在备份内，请单独保管）"

  stop_backend
  wait_postgres_healthy

  log "导出 PostgreSQL 逻辑备份"
  dump_database >"${target}/db.dump"
  [[ -s "${target}/db.dump" ]] || die "数据库备份为空"
  validate_dump <"${target}/db.dump" || die "数据库备份无法被 pg_restore 读取"

  log "归档 /data/files 数据卷"
  archive_files >"${target}/files.tar.gz"
  [[ -s "${target}/files.tar.gz" ]] || die "文件卷归档为空"
  # 与恢复端比对口径一致：直接统计卷内普通文件数（仅元数据扫描，不解包归档）。
  volume_file_count >"${target}/files.count"

  (cd "${target}" && sha256sum db.dump files.tar.gz files.count >SHA256SUMS)
  BACKUP_OK=1
  # 先退出停写窗口，再做整包解压校验：避免把 gzip 解包开销（数 GB 卷可达分钟级）留在停写窗口内。
  start_backend || BACKEND_RESTORE_FAILED=1
  log "校验文件卷归档可读性"
  tar -tzf "${target}/files.tar.gz" >/dev/null || { BACKUP_OK=0; die "文件卷归档不可读，备份失败"; }
  log "备份完成：$(cat "${target}/files.count") 个文件，校验和已写入 SHA256SUMS"
}

# backup_exit 区分「备份数据是否有效」与「后端是否恢复」：
# 数据有效则保留备份并仅因 backend 未恢复返回非零；数据无效则清理产物并尽力复位后端。
backup_exit() {
  local status=$?
  if [[ ${BACKUP_OK} -ne 1 ]]; then
    if [[ -n "${BACKUP_TARGET}" ]]; then
      log "备份失败，清理不完整产物"
      rm -rf "${BACKUP_TARGET}"
    fi
    if ! start_backend; then
      printf '警告：备份失败且 backend 恢复失败，请手动执行 docker compose -p %s start backend\n' "${PROJECT}" >&2
    fi
    exit $((status == 0 ? 1 : status))
  fi
  if [[ ${BACKEND_RESTORE_FAILED} -eq 1 ]]; then
    printf '错误：备份数据已完成并通过校验（%s），但 backend 恢复失败。\n' "${BACKUP_TARGET}" >&2
    printf '请手动执行 docker compose -p %s start backend 并检查日志。\n' "${PROJECT}" >&2
    exit 1
  fi
  exit 0
}

restore() {
  [[ -n "${FROM_DIR}" ]] || die "restore 需要 --from <备份目录>"
  FROM_DIR="$(cd "${FROM_DIR}" && pwd)" || die "备份目录不存在：${FROM_DIR}"
  local db_dump="${FROM_DIR}/db.dump" files_tar="${FROM_DIR}/files.tar.gz"
  [[ -f "${db_dump}" && -f "${files_tar}" && -f "${FROM_DIR}/SHA256SUMS" ]] ||
    die "备份目录不完整（需 db.dump、files.tar.gz、SHA256SUMS；files.count 为可选基线）"
  (cd "${FROM_DIR}" && sha256sum -c SHA256SUMS >/dev/null) || die "备份校验失败，拒绝恢复"

  require_credential_key
  log "仅启动 PostgreSQL 并在健康后执行恢复"
  compose up -d postgres >/dev/null
  wait_postgres_healthy
  ensure_files_volume

  local tables volume_entries
  tables="$(database_table_count)"
  volume_entries="$(volume_entry_count)"
  [[ "${tables}" == "0" ]] || die "数据库已有 ${tables} 张表，拒绝覆盖（请使用干净空环境）"
  [[ "${volume_entries}" == "0" ]] || die "files 卷已有 ${volume_entries} 个条目，拒绝覆盖（请使用干净空环境）"

  log "恢复 PostgreSQL"
  if ! compose exec -T postgres sh -c 'pg_restore -U "$POSTGRES_USER" -d "$POSTGRES_DB" --no-owner' <"${db_dump}"; then
    die "数据库恢复失败，应用服务保持停止以便排查"
  fi
  log "恢复 /data/files"
  if ! extract_files "${files_tar}"; then
    die "文件卷恢复失败，应用服务保持停止以便排查"
  fi
  local expected_files restored_files
  expected_files="$(cat "${FROM_DIR}/files.count" 2>/dev/null || echo "")"
  if [[ -n "${expected_files}" ]]; then
    restored_files="$(volume_file_count)"
    [[ "${restored_files}" == "${expected_files}" ]] ||
      die "文件卷恢复条目数不一致（期望 ${expected_files}，实际 ${restored_files}），应用保持停止"
  fi

  log "启动应用服务（backend 迁移与初始化在恢复完成后才执行）"
  if ! compose up -d backend >/dev/null || ! compose up -d nginx >/dev/null; then
    die "数据已恢复，但应用服务启动失败（请检查 healthcheck 与 logs），不要重复执行 restore"
  fi
  log "恢复完成：请按 docs/guides/deployment.md『恢复后验证』核对数据、文件与凭据解密"
}

main() {
  parse_args "$@"
  command -v docker >/dev/null 2>&1 || die "未找到 docker"
  docker compose version >/dev/null 2>&1 || die "未找到 docker compose 插件"
  command -v tar >/dev/null 2>&1 || die "未找到 tar（归档校验需要）"
  case "${COMMAND}" in
    backup) backup ;;
    restore) restore ;;
  esac
}

main "$@"
