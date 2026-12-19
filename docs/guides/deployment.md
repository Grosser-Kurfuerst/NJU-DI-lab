# 生产部署与灾备操作手册

| 文档属性 | 内容 |
| --- | --- |
| **文档版本** | v1.1（`v1.0-m3-opt` 生产交付） |
| **适用范围** | 中心机单机 Compose 部署、连续停写版本升级、4 台学生宿主机初始化核对、UC-01 ~ UC-06 验收、PostgreSQL + 文件卷配套备份与空环境恢复 |
| **关联文档** | [使用手册索引](README.md) · [助教与管理员指南](staff-guide.md) · [全流程测试指南](../testing-guide.md) · [M3 验收记录](../m3-acceptance.md) · [系统设计](../system-design.md) |

---

## 一、部署拓扑与目录约定

下文的构建命令适用于源码部署机。离线正式中心机采用“构建机预打包导出 → 核对 SHA-256 → 中心机导入并分步替换镜像”的交付方式，内置迁移 `0001`–`0005` 会在后端启动时自动按序执行，且维护时需保留现场 PostgreSQL 端口映射、数据卷、`.env` 与 mTLS 证书，详见 [M3 正式部署记录](../m3-acceptance.md#正式中心机升级与人工验收) 与 [M3 优化升级记录](../m3-acceptance.md#m3-优化升级与验收记录2026-12-18v10-m3-opt)。

```text
中心机（1 台，建议 4C8G+，独立数据盘）
├── /opt/njudilab/                       # 完整仓库源码（源码构建时上下文 = 仓库根目录）
│   ├── cmd/  internal/  migrations/     # Go 后端源码（backend.Dockerfile 构建所需）
│   ├── web/                             # 前端源码（frontend.Dockerfile 构建所需）
│   ├── go.mod  go.sum
│   └── deploy/
│       ├── docker-compose.yml           # postgres + backend + nginx 三服务，项目名固定 deploy
│       ├── docker-compose.override.yml  # 机器专属（仅本机 Socket 部署时创建，权限 600，不入库）
│       ├── backend.Dockerfile           # 构建上下文为上一级目录（仓库根）
│       ├── frontend.Dockerfile
│       ├── nginx.conf
│       ├── host-init/                   # 学生宿主机初始化脚本
│       ├── scripts/                     # backup_restore.sh 与自测脚本
│       ├── docker-certs/                # 宿主机 TLS 证书（按需创建，权限 600）
│       └── .env                         # 生产环境变量（权限 600，严禁提交）
├── /opt/njudilab/backups/               # 备份根目录（默认，权限 700）
├── Docker 卷 deploy_pgdata              # PostgreSQL 数据
└── Docker 卷 deploy_files               # 应用文件卷（挂载到 backend /data/files）

学生宿主机（4 台）执行 deploy/host-init/init_host.sh，托管各组实验容器
```

> **源码构建部署必须保留完整仓库，不能只复制 `deploy/`**：两个 Dockerfile 的构建上下文都是 `deploy/` 的上一级
> 目录（`docker-compose.yml` 中 `context: ..`），缺少 `cmd/`、`internal/`、`migrations/`、`web/`、
> `go.mod`/`go.sum` 会导致 `docker compose build` 直接失败。离线镜像部署只需 `deploy/docker-compose.yml`、`deploy/.env`、`deploy/docker-certs/` 与 `deploy/scripts/backup_restore.sh`。
>
> ```bash
> # 源码构建方式：整仓拉取到 /opt/njudilab 后，所有构建/启动/备份命令都在 deploy 目录内执行
> sudo mkdir -p /opt/njudilab && sudo chown "$USER" /opt/njudilab
> git clone <仓库地址> /opt/njudilab
> cd /opt/njudilab/deploy        # 后续 docker compose 与脚本都在此目录执行
> ls /opt/njudilab               # 应能看到 cmd/ internal/ migrations/ web/ deploy/
> ```

- 只有 `backend` 挂载 `deploy_files`；`nginx` 不持有文件卷。
- `postgres` 端口默认绑定 `127.0.0.1`，仅中心机本机可连；`nginx` 暴露 `80` 对外提供服务。
- 后端单实例运行（评测队列与 Worker 池依赖进程内唤醒，禁止多副本）。

## 二、环境变量与首次启动

1. 复制样例并生成独立强密码/密钥（**不要使用仓库内任何默认密码**）：

   ```bash
   cd /opt/njudilab/deploy
   cp .env.example .env && chmod 600 .env
   # 数据库/管理员密码用十六进制：Base64 含 / + # 会破坏 DB_DSN 的 URL 解析
   echo "POSTGRES_PASSWORD=$(openssl rand -hex 24)"
   echo "JWT_SECRET=$(openssl rand -hex 32)"
   echo "CREDENTIAL_ENC_KEY=$(openssl rand -base64 32)"   # 必须解码为 32 字节
   ```

   `DB_DSN` 中的密码必须与 `POSTGRES_PASSWORD` 逐字一致（URL 中的特殊字符需百分号编码，建议直接用十六进制）；
   `INIT_ADMIN_PASSWORD` 为首个管理员密码，仅空库首次启动生效。

2. 部署前自检（占位符清零、密码一致、密钥可解码）：

   ```bash
   grep -n '^[^#]*<' .env || echo "占位符已全部替换"
   python3 - <<'PY'
   import base64, urllib.parse
   env = dict(
       line.split('=', 1) for line in open('.env').read().splitlines()
       if line and not line.startswith('#')
   )
   pw = env['POSTGRES_PASSWORD']
   dsn = env['DB_DSN']
   assert pw not in ('', 'test_pass_change_me'), '仍是弱密码'
   assert urllib.parse.unquote(urllib.parse.urlparse(dsn).password) == pw, 'DB_DSN 密码与 POSTGRES_PASSWORD 不一致'
   assert len(base64.b64decode(env['CREDENTIAL_ENC_KEY'])) == 32, 'CREDENTIAL_ENC_KEY 不是 32 字节'
   assert len(env['JWT_SECRET']) >= 32, 'JWT_SECRET 少于 32 字节'
   print('环境变量自检通过')
   PY
   ```

3. 必填变量：`JWT_SECRET`（≥32 字节）、`CREDENTIAL_ENC_KEY`（Base64 32 字节）、`DB_DSN`。
   可选变量：`JUDGE_WORKERS`（默认 6，取值 1~32）、`POSTGRES_BIND_ADDR`（默认 `127.0.0.1`）、
   `LOCAL_DOCKER_HOST_ADDR`（仅本机 Docker Socket 托管时使用，见第九节）、
   `DOCKER_CERT_DIR`、`GROUP_MAX_MEMBERS`、`MAX_MANAGED_GROUP_NO`（默认 70，上限 250）、`HIVE_ADDR`/`KAFKA_ADDR`。

4. 构建与启动（4C4G 测试机请串行构建，避免同时编译 Go 与 Vite 触发 OOM；离线中心机需预导入
   `postgres:16-alpine`、`alpine:3.20` 与预构建好的 `backend` / `nginx` 镜像）：

   ```bash
   docker compose -p deploy build backend
   docker compose -p deploy build nginx
   docker compose -p deploy up -d
   docker compose -p deploy ps                 # 三服务均应为 running，postgres 为 healthy
   docker compose -p deploy logs -f backend    # 观察迁移与首个管理员引导
   ```

5. 健康判据：`curl -fsS http://127.0.0.1/` 返回前端页面；`docker compose -p deploy exec postgres sh -c 'pg_isready -U "$POSTGRES_USER" -d "$POSTGRES_DB"'` 返回 accepting connections。

## 三、日常运维与版本升级

| 操作 | 命令 |
| --- | --- |
| 查看状态 | `docker compose -p deploy ps` |
| 查看日志 | `docker compose -p deploy logs -f --tail=200 backend` |
| 重启后端 | `docker compose -p deploy restart backend` |
| 停止全部 | `docker compose -p deploy stop` |
| 启动全部 | `docker compose -p deploy start` |

- 后端优雅停机顺序为「取消评测 Worker → HTTP Shutdown(10s) → Worker Wait → prober.Stop → 关库」，
  Compose 已设置 `stop_grace_period: 30s`；**不要**用 `docker kill` 直接终止 backend。
- 升级时**严禁覆盖已有 `.env`**（尤其是 `POSTGRES_PASSWORD` 与 `CREDENTIAL_ENC_KEY`），且使用 `--no-deps` 避免连带重建 `postgres`。

### 3.1 生产升级标准流程（连续停写）

1. **排空在途任务**：确认无运行中的评测或容器编排任务：

   ```bash
   cd /opt/njudilab/deploy
   docker compose -p deploy exec -T postgres sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c "
     SELECT count(*) AS inflight_judge FROM submissions WHERE test_status IN (\x27QUEUED\x27,\x27TESTING\x27);
     SELECT count(*) AS inflight_env   FROM group_environments WHERE status IN (\x27PROVISIONING\x27,\x27RESETTING\x27);
   "'
   ```

   两项均应为 `0`（若仅升级前端 `nginx` 静态资源，可跳过停写后端，仅替换 `nginx`）。

2. **准备新镜像**：
   - **源码部署机**：`git pull` 后串行执行 `docker compose -p deploy build backend` 与 `docker compose -p deploy build nginx`。
   - **离线中心机**：在构建机串行构建并记录完整 Image ID，打包 `.tar.gz` 并计算 `SHA-256`，`scp` 至中心机后校验 `sha256sum` 并执行 `gunzip -c <包>.tar.gz | docker load`，再核对 Image ID。

3. **连续停写备份并分步拉起**：先手动停止 `backend`，再运行备份脚本（因为 `backend` 原已停止，脚本备份后不会自动拉起，从而杜绝备份与升级之间的写入缝隙）：

   ```bash
   cd /opt/njudilab/deploy
   docker compose -p deploy stop backend
   /opt/njudilab/deploy/scripts/backup_restore.sh backup

   # 离线镜像部署：此时更新 docker-compose.yml 中的镜像标签（保留 postgres、卷与端口）
   docker compose -p deploy up -d --no-build --no-deps backend
   docker compose -p deploy logs --tail=50 backend   # 确认新迁移（如 0005）成功且状态 healthy
   docker compose -p deploy up -d --no-build --no-deps nginx
   docker compose -p deploy ps
   ```

   *(源码部署机如已提前 `build`，同样可带 `--no-build --no-deps` 精确只重建目标容器。)*

## 四、开发机直连测试库的端口差异

- 生产/测试默认 `POSTGRES_BIND_ADDR=127.0.0.1`：外部开发机**无法**直连，必须通过中心机 SSH 隧道：

  ```bash
  ssh -N -L 15432:127.0.0.1:5432 <user>@<中心机IP>
  export DB_DSN="postgres://njudilab:<密码>@127.0.0.1:15432/njudilab?sslmode=disable"
  ```

- 需要开发机直连或供测试机远程跑 `go test` 时，显式放开绑定（仅限内网可信环境）：

  ```bash
  # /opt/njudilab/deploy/.env
  POSTGRES_BIND_ADDR=0.0.0.0
  docker compose -p deploy up -d postgres
  ```

- `docs/testing-guide.md` §2.1/§3.1 中「测试机 PG 端口对外暴露」的写法，等价于本节 `POSTGRES_BIND_ADDR=0.0.0.0`。

## 五、备份与恢复

前置：`deploy/scripts/backup_restore.sh` 依赖中心机已安装 Docker + Compose v2，默认读取
`/opt/njudilab/deploy/.env`，备份写入 `/opt/njudilab/backups/<时间戳>/`。脚本使用 `alpine:3.20`
镜像归档文件卷，离线中心机需预先导入 `alpine:3.20`。备份目录包含
`db.dump`、`files.tar.gz`、`files.count`（文件数基线）与 `SHA256SUMS`。

### 5.1 备份（短暂停写）

```bash
/opt/njudilab/deploy/scripts/backup_restore.sh backup
```

脚本行为：

1. 停止 backend 并确认退出（PostgreSQL 保持运行），进入停写窗口；
2. 同一窗口内 `pg_dump -Fc` 导出数据库 + 归档 `deploy_files` 卷为 `files.tar.gz`（保留增量提交在卷内的硬链接）；
3. 用 `pg_restore -l` 校验 dump 可读，再写 `SHA256SUMS`（两份文件同时成功才算成功）；
   退出停写窗口后还会对 `files.tar.gz` 做一次整包可读性校验（`tar -tzf`），失败则判为备份失败并清理本次目录；
4. 无论成功或失败，恢复 backend 原运行状态（原本未运行则保持停止）。
5. 退出码语义：备份数据不完整 → 清理本次目录并返回非零；备份数据完整但 backend 恢复失败 →
   **保留有效备份**并返回非零，按提示手动执行 `docker compose -p deploy start backend`。

**独立密钥保管**：`CREDENTIAL_ENC_KEY` 不在备份包内，也不打印到日志。请离线保存（例如密码管理器 +
纸质封存），恢复时必须使用同一密钥，否则历史 SSH/ClickHouse 凭据无法解密。

### 5.2 空环境恢复

本机 Docker Socket 模式换机恢复时，备份包不含机器专属的 `deploy/docker-compose.override.yml`。执行 `restore` 前，按第九节在目标机重新创建该文件，配置 `.env` 中的 `LOCAL_DOCKER_HOST_ADDR`，并按 9.5 核对 Socket 挂载、宿主机映射和地址。

```bash
# 1) 在干净环境准备同版本 .env（同一 CREDENTIAL_ENC_KEY 与数据库密码）
# 2) 直接恢复（脚本会自行只启动 PostgreSQL、校验空环境、恢复数据，最后启动应用）
/opt/njudilab/deploy/scripts/backup_restore.sh restore --from /opt/njudilab/backups/<时间戳>
```

> **重复演练才需要的破坏性清理**：`docker compose -p deploy down -v` 会**删除数据库与文件卷**，
> 只能在确认目标机器无任何真实数据、或已完整备份并明确要重演时执行；**严禁在正式中心机直接执行 `down -v`**，
> 正式故障回退应恢复到独立的干净环境并保留原始数据卷。

```bash
# 仅演练环境、且确认可以丢弃本机数据时使用（破坏性，逐条确认后再执行）
cd /opt/njudilab/deploy
docker compose -p deploy ps                        # 确认没有在途业务
docker compose -p deploy down -v                   # 删除容器 + deploy_pgdata + deploy_files
docker compose -p deploy up -d postgres            # 可选：提前拉起空库
```

脚本行为：校验 `SHA256SUMS` → 仅启动 PostgreSQL 并等待健康 → 确认数据库表数与 files 卷条目均为 0
（否则拒绝覆盖并退出）→ 恢复数据库与文件卷 → 最后启动 backend/nginx。
任何一步失败都会明确报错，并保持应用停止，避免处于「半恢复」状态对外服务。

### 5.3 脚本自检（无 Docker 亦可执行）

```bash
bash -n deploy/scripts/backup_restore.sh
deploy/scripts/test_backup_restore.sh   # 假 docker 桩：停写顺序、失败清理、损坏备份、
                                        # 库/卷非空拒绝、缺卷补建、无标签卷、归档不可读、文件数不一致、compose 不带 -f 等 59 项断言
```

### 5.4 恢复后验证

```bash
# 数据库记录与成绩快照
docker compose -p deploy exec postgres sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" \
  -c "SELECT count(*) FROM users" -c "SELECT count(*) FROM submissions" \
  -c "SELECT count(*) FROM submissions WHERE is_final AND reviewed_at IS NOT NULL"'

# 文件数量（备份目录内 files.count 记录了基线，恢复脚本已自动校验一致）与抽样校验和
docker run --rm -v deploy_files:/data:ro alpine:3.20 sh -c 'find /data -type f | wc -l'
docker run --rm -v deploy_files:/data:ro alpine:3.20 sh -c 'find /data -type f | sort | head -5 | xargs sha256sum'

# 凭据解密验证（必须用对应角色）：
#   · 学生账号 GET /api/env/my 返回解密后的 SSH 密码与端口，确认历史环境凭据可解密；
#   · 管理员账号 GET /api/admin/hosts/:id/environments 查看托管环境；
#   · 历史 ClickHouse 凭据（关键）：不能靠“重新提交/重新填密码”，那只会验证新凭据。
#     正确做法：找到恢复前已存在的在线提交 → 不修改任何 ClickHouse 凭据 →
#     由助教对这条历史提交触发“重新测试”→ 评测正常完成（说明历史密文可用原密钥解密）→
#     同时确认该提交原有的批阅时客观分（graded_auto_score）与批阅明细快照未被重测覆盖；
#     若重测得到更高客观分，最终总评按截止前最高有效客观分自动重算。
TOKEN=$(curl -fsS -X POST http://127.0.0.1/api/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"student_id":"<组内学生学号>","password":"<该学生密码>"}' | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')
curl -fsS -H "Authorization: Bearer ${TOKEN}" http://127.0.0.1/api/env/my

# 页面可用性
curl -fsS -o /dev/null -w '%{http_code}\n' http://127.0.0.1/
```

浏览器侧核对：历史提交（含增量提交）PDF/源码可下载、批阅页历史评分与明细可读、15 列成绩导出与学生端一致。

### 5.5 备份范围边界

- 备份范围：中心机 PostgreSQL 数据库 + `deploy_files` 文件卷（报告、源码、离线 CSV、水印）。
- **不包含**：远端学生宿主机的实验容器数据（`/data/lab_groups/env_{id}/workspace`）、宿主机网关配置
  （`/data/gateway`）、`docker-certs/` 与 `CREDENTIAL_ENC_KEY`。这些需按宿主机清单单独快照与保管。

## 六、学生宿主机部署检查清单（4 台）

每台宿主机执行 `deploy/host-init/init_host.sh` 前确认：

| 检查项 | 要求 |
| --- | --- |
| 系统 | 现场既定发行版（BigCloud Euler 21.10）+ Docker ≥24.0.6 + Compose v2，`iptables-legacy` 可用 |
| 参数 | `CENTER_IP`（中心机内网 IP）、`DATA_SOURCE_IP`（默认 `192.168.0.216`）、`MIRROR_IP`（默认 `210.28.130.3`） |
| 网络 | `lab_net` 网段 `192.168.240.0/22` 且 `enable_icc=false`（容器互 ping 不通） |
| 端口 | 每组 `base = 20000 + group_no*20`，对外放行 `base+0~19`（锁定槽位 `base+0` SSH、`base+1` ClickHouse HTTP、`base+2` ClickHouse TCP，学生自定义槽位 `base+3~19`），现场总放行段 `20020~25019`（支持最高 250 组，默认 `MAX_MANAGED_GROUP_NO=70`）；外层安全组负责放行，`init_host.sh` 只做 `2376` 白名单与容器子网阻断 |
| 目录 | `/data/lab_groups`（700）、`/data/public_pkgs`（只读挂载到容器 `/opt/packages`）、`/data/gateway`（网关容器挂载） |
| 网关 | 单实例 `lab-stream-gateway`（host 网络），`/data/gateway/current` 指向 v0 起始版本，版本探活口仅绑定 `127.0.0.1:18080` |
| 凭据 | 中心机 `DOCKER_CERT_DIR` 下对应宿主机 TLS 证书，宿主机 `2376` 仅白名单中心机 |
| 容量 | 现网 4 台 × 13 组 × 4C / 4096MiB（共 52 席覆盖 50 组）；每组建议预留 ≥40GB 可用磁盘 |
| 冒烟 | 中心机后台「宿主机管理」探活与对账通过；开通测试组后校园网 SSH（`base+0`）可达，安装并启动 ClickHouse 后 HTTP 评测口 `base+1`（及 TCP `base+2`）可达 |

## 七、UC-01 ~ UC-06 端到端验收

编号与 [需求文档](../requirements.md) 用例严格对齐；**登录注册属前置准备**（不再占用 UC 编号），
**灾备恢复属独立验收项**（见第五节）。

| 用例 | 步骤 | 通过标准 |
| --- | --- | --- |
| 前置：登录与名册 | 管理员登录 → 导入课程名册 → 学生用学号+姓名注册 | 首个管理员可登录；名册幂等；错学号/姓名被拒 |
| UC-01 自助建组与加入小组 | 学生建组 / 加入小组 → 查看组内成员、组号与 Kafka 消费组 | 成员与组号唯一，容量与并发限制生效 |
| UC-02 开通纯净容器与动态端口映射 | 开通托管环境 → 修改自定义端口 → 访问环境 | 环境进入 `RUNNING`；端口映射热生效且 SSH 不断线 |
| UC-03 ClickHouse 评测连接预检 | 在提交弹窗/我的环境执行预检 | 三阶段（连通/认证/表名）通过，整次 ≤3s，同组 3s 冷却 |
| UC-04 在线直连模式提交与自动评测 | 在线提交（PDF+源码+水印+凭据）→ 触发评测 → 仅换报告增量更新 | 落盘不可覆盖、组自动锁定、状态机流转正确；仅换报告免重测继承客观分且不替换已批阅正式版 |
| UC-05 离线 CSV 模式提交与自动评测 | 离线提交（PDF+源码+水印+CSV）→ 仅换 CSV 增量更新并触发评测 | 双模判定一致；换 CSV 后触发重测；系统异常保分；有效 0 分与未测区分 |
| UC-06 在线批阅与全班成绩导出 | 实验管理/大厅进进度页 → 核对更新徽章 → 左右分栏批阅 → 保存评分 → 切版冲突裁定 → 导出 CSV/XLSX | `40910`/`40911` 按契约；批阅时客观分快照保留，最终总评按截止前最高有效客观分自动重算；15 列 CSV/XLSX 与学生端逐人一致 |
| 独立验收：灾备恢复 | 第五节备份 → 空环境恢复 → 恢复后验证 | 校验和通过；数据/文件（含硬链接）/SSH 与历史 ClickHouse 凭据可解；成绩快照完整 |

## 八、故障处置要点

- backend 反复重启：`docker compose -p deploy logs --tail=200 backend` 优先排查 `.env` 必填项与迁移失败。
- PostgreSQL 起不来：确认 `deploy_pgdata` 卷未被手工删除；必要时从最近备份在空环境恢复。
- 恢复中断：脚本会保持应用停止；排查后重新执行 `restore`（空环境）或先清理演练环境再重试。
- 凭据全部解密失败：核对 `CREDENTIAL_ENC_KEY` 是否与备份时一致（大小写、换行、多余空格）。

## 九、本机 Docker Socket 托管（可选）

默认部署面向**远程 Docker 宿主机**：宿主机在 `lab_hosts.ip` 登记可达 IP，平台直接用它构造 ClickHouse 端点，
**默认部署不挂载 Docker Socket**，也不需要任何 override 文件。

当托管宿主机改用**本机 Docker Socket** 管理（`lab_hosts.ip = unix:///var/run/docker.sock`）时：

- 需要把宿主机 Docker Socket 挂进 backend，平台才能管理学生容器；
- `unix://` 不是合法的 HTTP 主机名，还要通过 `LOCAL_DOCKER_HOST_ADDR` 告知后端容器内可达的 ClickHouse 地址。

### 9.1 统一使用 `docker-compose.override.yml`

`docker compose` 在部署目录下会**自动加载** `docker-compose.yml` 同目录的 `docker-compose.override.yml`。
本机托管配置请写在 `deploy/docker-compose.override.yml`（机器专属，**不要提交到仓库**；该文件当前未加入 `.gitignore`，
在部署机上不要执行 `git add -A`，否则会把 Socket 挂载带进默认远程部署）：

```yaml
services:
  backend:
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock   # 保留本机 Docker 管理挂载
    extra_hosts:
      - "host.docker.internal:host-gateway"
```

- `LOCAL_DOCKER_HOST_ADDR` 统一只在 `deploy/.env` 中配置（主 Compose 已注入），**override 里不要再写 `environment`**，避免两处取值不一致。
- 不要在 `docker compose` 命令里显式写 `-f docker-compose.yml`（或 `-f docker-compose.yml -f docker-compose.local.yml`）：
  一旦显式指定 `-f`，Compose 就**不再自动加载** `docker-compose.override.yml`，会丢掉 Socket 挂载，平台将无法管理学生容器。
- 若此前沿用旧说明创建过 `docker-compose.local.yml`，请删除并统一到 `docker-compose.override.yml`。

### 9.2 `.env` 配置

```dotenv
# deploy/.env
LOCAL_DOCKER_HOST_ADDR=host.docker.internal
```

（其余强密码、密钥与 `DB_DSN` 仍按本文第二节要求配置。）

### 9.3 首次部署（本机 Socket 模式）

```bash
cd /opt/njudilab/deploy
cp .env.example .env && chmod 600 .env        # 按第二节填强密码/密钥，并加 LOCAL_DOCKER_HOST_ADDR
# 写入 docker-compose.override.yml（权限 600），内容见 9.1；仅本机 Socket 部署才创建
docker compose -p deploy config >/dev/null    # 语法与变量检查（不打印内容，避免暴露密钥）
docker compose -p deploy build backend
docker compose -p deploy build nginx
docker compose -p deploy up -d
```

### 9.4 已有部署升级（如测试机已有 override）

```bash
cd /opt/njudilab/deploy
# 1) 保留原有 docker-compose.override.yml 里的 docker.sock 挂载，仅补 extra_hosts（若尚未有）
# 2) 在 .env 中设置 LOCAL_DOCKER_HOST_ADDR=host.docker.internal
# 3) 按 3.1 确认在途归零并完成连续停写备份后，依次构建并分步启动 backend 与 nginx
git pull
docker compose -p deploy build backend
docker compose -p deploy build nginx
docker compose -p deploy up -d --no-build --no-deps backend
docker compose -p deploy up -d --no-build --no-deps nginx
```

### 9.5 配置检查（不输出密钥）

```bash
cd /opt/njudilab/deploy
docker compose -p deploy config | grep -E 'docker\.sock|host\.docker\.internal|LOCAL_DOCKER_HOST_ADDR'
```

预期三项各命中至少一次：Socket 挂载（来自 override）、`host.docker.internal:host-gateway`（来自 override）、
`LOCAL_DOCKER_HOST_ADDR`（来自 `.env` 注入）。默认远程部署不应出现前两项。

### 9.6 行为说明

- 仅当托管宿主机 `ip` 以 `unix://` 开头时才使用 `LOCAL_DOCKER_HOST_ADDR`；远程宿主机仍用 `host.IP`，静态环境仍用静态端点。
- HTTP/TCP 端口仍是 `base+1`、`base+2`，与远程模式一致。
- 未配置该变量时**不影响服务启动**，只在解析这类宿主机端点（预检 / 在线提交校验 / 评测）时返回明确错误并提示联系管理员。
- 该地址由服务端配置决定，学生无法指定目标地址；Docker 管理连接方式不变。
- 灾备脚本已不带 `-f`，备份与恢复均自动加载同一份 `docker-compose.override.yml`，恢复后仍保持本机 Socket 托管配置。
