# 全流程测试指南（M1 → M2 → M3）

| 文档属性 | 内容 |
| --- | --- |
| **文档版本** | v1.0 |
| **适用范围** | 开发自测、并发集成测试、性能压测、全栈部署验收与灾备恢复验证 |
| **关联文档** | [需求文档](requirements.md) · [系统设计文档](system-design.md) · [实现方案索引](implementation/README.md) |

---

## 一、测试环境拓扑与职责分工

本项目测试采用**“本机写码与跑测试 + 远程 Docker 测试机托管依赖与全栈部署”**的两机协作模式，并配合实验室真实宿主机完成 M2 真机网络验证：

```text
┌────────────────────────────────────┐        ┌──────────────────────────────────────────┐
│ 本地开发机（编写代码 / 跑 go test）   │        │ 远程测试机（如 njudilabTest, 4C4G / 40G） │
│ - Go 1.23+ (实测 1.27.3)            │        │ - Debian 13 + Docker 26 + Compose v2     │
│ - Node 20+ / npm (实测 24)          │        │ - 阶段开发期：只起依赖容器（PG / CK）     │
│ - 无需本地装 Docker / PostgreSQL    │───LAN──▶│ - 阶段验收期：Compose 一键起 3 个独立容器 │
└────────────────────────────────────┘        │   (postgres + backend + nginx)           │
                                              └──────────────────────────────────────────┘
```

### 关键架构与资源注意事项
1. **多容器编排，非单一大容器**：全栈验收与正式部署均通过同一份 `deploy/docker-compose.yml` 编排拉起 **3 个独立小容器**（`postgres`、`backend`、`nginx`）。本地文件卷 `/data/files` **只挂载给 `backend`**，`nginx` 无权访问磁盘文件目录。
2. **4C 4G（无 Swap）测试机防 OOM 构建规范**：
   - 构建镜像时**不要并行同时编译 Go 后端与 Vite 前端**，按顺序串行构建：
     ```bash
     # 在仓库根目录执行；进入 deploy 目录且不带 -f，Compose 会自动加载 docker-compose.override.yml
     (cd deploy && docker compose -p deploy build backend)
     (cd deploy && docker compose -p deploy build nginx)
     ```
   - `deploy/frontend.Dockerfile` 构建阶段固定设置 `ENV NODE_OPTIONS="--max-old-space-size=2048"`；
   - M3 测试用 ClickHouse 容器显式限制内存上限（`mem_limit: 1536m`），防止抢占宿主机内存触发 OOM；
   - 多次反复构建后可定期执行 `docker builder prune -f` 释放 40 GB 磁盘中的历史缓存层。

---

## 二、测试前置准备与环境变量

### 2.1 环境变量模板（`.env.test`，严禁提交至 Git）

```dotenv
# 数据库连接（开发期指向测试机暴露的 PG 端口；Compose 内部用服务名 postgres:5432）
# 测试机需放开绑定（生产默认 127.0.0.1），详见 docs/guides/deployment.md §四
POSTGRES_BIND_ADDR=0.0.0.0
DB_DSN=postgres://njudilab:test_pass_change_me@<TEST_HOST_IP>:5432/njudilab_test?sslmode=disable

# 认证与首个管理员引导
JWT_SECRET=<至少32字节随机字符串>
JWT_TTL_HOURS=24
INIT_ADMIN_STUDENT_ID=admin001
INIT_ADMIN_NAME=系统管理员
INIT_ADMIN_PASSWORD=AdminPass123!
NJU_SSO_ENABLED=false

# 小组、文件与探活
GROUP_MAX_MEMBERS=4
FILE_STORAGE_DIR=/data/files
MAX_PDF_SIZE_MB=50
MAX_ATTACHMENT_SIZE_MB=200
HIVE_ADDR=127.0.0.1:19000
KAFKA_ADDR=127.0.0.1:19092
DATASOURCE_PROBE_INTERVAL_SEC=30

# M2/M3 启用：Base64 解码后恰好 32 字节（openssl rand -base64 32）
CREDENTIAL_ENC_KEY=<openssl rand -base64 32 生成>
JUDGE_WORKERS=6

# 仅本机 Docker Socket（unix://）托管宿主机需要；远程 Docker 与静态环境留空
LOCAL_DOCKER_HOST_ADDR=host.docker.internal
```

### 2.2 网络包源建议
- Go 模块代理：`GOPROXY=https://goproxy.cn,direct`
- npm 镜像：按需在构建参数中配置 `https://registry.npmmirror.com`
- Docker 镜像：M1 仅需 `postgres:16-alpine`、`nginx:1.27-alpine`、`golang:1.23-alpine`、`node:20-alpine`、`alpine:3.20`

---

## 三、M1（阶段一、二）全流程测试步骤

M1 测试分为 **开发自测期（M1-1 ~ M1-3）** 与 **全栈及浏览器验收期（M1-4）** 两步执行。

### 3.1 第一步：仅启动测试数据库（M1-1 ~ M1-3 开发期）

1. **在测试机启动 PostgreSQL 16 容器**（Compose 对整个文件做变量插值，即使只启动 postgres 也需提供必填变量）：
   ```bash
   export DB_DSN="postgres://njudilab:test_pass_change_me@postgres:5432/njudilab_test?sslmode=disable"
   export JWT_SECRET="$(openssl rand -hex 32)"
   export CREDENTIAL_ENC_KEY="$(openssl rand -base64 32)"
   # 开发机需要直连测试库时必须显式放开绑定（生产默认 127.0.0.1）
   export POSTGRES_BIND_ADDR=0.0.0.0
   # 在 deploy 目录执行且不带 -f，自动加载 docker-compose.override.yml（本机 Socket 挂载等）
   (cd deploy && docker compose -p deploy up -d postgres && docker compose -p deploy ps)   # 确认状态为 healthy
   ```
2. **在本机开发机直连测试库跑自动化集成测试**（变量集中在 `.env.test` 时先 `set -a; source .env.test; set +a`；Compose 只自动读取 `deploy/.env` 与 shell 环境）：
   ```bash
   export DB_DSN="postgres://njudilab:test_pass_change_me@<TEST_HOST_IP>:5432/njudilab_test?sslmode=disable"
   go test -v -race ./...
   ```
3. **分步必验用例清单（对应 [phase-1-2.md](implementation/phase-1-2.md#L458-L497)）**：
   - **M1-1（认证与名册）**：
     - 空库执行 `0001` 迁移并自动创建首个 `ADMIN`；重启幂等不覆盖；缺引导参数且无管理员时 fail-fast 退出；
     - CSV/XLSX 名册导入：同号同名自动去重、同号异名返回 `400` 与行号、原样重导 `updated=0`、更名重导同步更新已注册用户 `real_name`；
     - 并发执行“名册更名 + 学生注册”，断言 `FOR SHARE` 锁保证姓名一致；
     - 错学号/错姓名注册 `400`；中文密码超 72 **字节**被拒；管理员手建 `STUDENT` 自动同步名册；
     - 登出、改密（新令牌可用、旧令牌 `401`）、改角色、重置密码后旧 JWT 均返回 `401`；2 并发降权最后一名 `ADMIN` 至少保留 1 名；`TA` 调用户/名册/自助建组均返 `403`。
   - **M1-2（小组并发安全，全部在 PG 16 上断言最终 DB 成员、人数、组长与组号）**：
     - 10 并发建组获得 `group_no = 1..10`；删除第 3 组后再建组复用到 `3`；
     - 2 并发抢最后 1 个名额仅 1 人成功、另 1 人 `409`；同一用户并发加 2 组仅 1 次成功；
     - “退组 vs 调人作用于同一人”仅一方成功、另一方 `409`；“删空组 vs 入组并发”无级联误删；助教建空组首人入组自动任 `leader_id`；调入满组返 `409`；
     - 校验登录、`/api/user/me`、`/api/groups`、`/api/groups/my`、建组/入组响应均不含 `expected_watermarks`；
     - 用真实 `TA` 会话通过 `GET /api/admin/groups?include_candidates=true` 选取未分组学生完成编组、调人、锁解锁与批量导水印。
   - **M1-3（升级迁移、受控文件流、探活与压测）**：
     - 从**已有用户与小组数据的 `0001` 库**升级至 `0002`，验证实验创建、全量更新（清 `deadline`/`score_cap`/归档与解归档）、删除闭环；归档实验对学生四条读路径均返 `404`；
     - 伪造 `.pdf` 魔数拦截 `400`、超大小 `413`；同实验重复上传相同内容 PDF 或 DB 更新失败后，当前版本仍完整可读；
     - 启动两个本地 mock TCP 监听端口，验证 30s 探活在线/离线切换与 `kafka_group_id` 渲染；
     - **NFR-01 性能压测**：预置 150 学生、50 小组、5 实验，使用 150 个已登录会话 JWT、30 个同时在途并发请求持续 60s 混合请求 `GET /api/experiments`、`GET /api/groups`、`GET /api/datasource/status`，记录请求总数、错误数（须为 `0`）与 P95 延迟（须 ≤ `500ms`）。

### 3.2 第二步：全栈 3 容器拉起与浏览器验收（M1-4）

1. **同步代码至测试机，串行构建并拉起全部 3 个独立容器**：
   ```bash
   export DB_DSN="postgres://njudilab:test_pass_change_me@postgres:5432/njudilab_test?sslmode=disable"
   export JWT_SECRET="$(openssl rand -hex 32)"
   export CREDENTIAL_ENC_KEY="$(openssl rand -base64 32)"
   export DOCKER_TLS_TIMEOUT_SEC=10 MAX_MANAGED_GROUP_NO=70   # 按现场放行端口段调整
   # 测试机需要外部直连 PG 时显式放开绑定（生产默认仅 127.0.0.1，见 docs/guides/deployment.md §四）
   export POSTGRES_BIND_ADDR=0.0.0.0
   # 在仓库根目录执行；以下命令均在 deploy 目录内且不带 -f：
   # 显式 -f 会跳过 docker-compose.override.yml，可能丢失本机 Docker Socket 挂载（见 docs/guides/deployment.md 第九节）
   cd deploy
   docker compose -p deploy build backend
   docker compose -p deploy build nginx
   docker compose -p deploy up -d
   docker compose -p deploy ps
   ```
2. **命令行边界核查（经 Nginx 入口请求）**：
   ```bash
   # 1. 验证 Nginx 无法直出本地文件卷（应返回 404 或 SPA 首页而非文件内容）
   curl -i http://<TEST_HOST_IP>/data/files/experiments/1/test.pdf

   # 2. 验证未鉴权 PDF 请求被拒（401）
   curl -i http://<TEST_HOST_IP>/api/experiments/1/pdf

   # 3. 验证带 Bearer Token 的 PDF Range 分段请求（206 + Content-Range + 精确 1024 字节）
   curl -i -H "Authorization: Bearer <TOKEN>" -H "Range: bytes=0-1023" \
     http://<TEST_HOST_IP>/api/experiments/1/pdf
   ```
3. **浏览器端端到端验收（从开发机浏览器访问 `http://<TEST_HOST_IP>`）**：
   - 管理员登录 → 导入名册 → 2 名学生双字段注册 → 建组/按列表与组号入组；
   - 真实 `TA` 登录 → 仅见小组管理菜单，从候选列表将未分组学生编入小组；强行访问 `/admin/users` 被拒；
   - 管理员发布含 `<script>alert(1)</script>`、`<img src=x onerror=alert(1)>`、代码块、PDF 与中文名 `.zip` 附件的《数据集成作业三》；
   - 学生浏览实验详情页：
     - 打开 DevTools 检查最终 DOM，确认所有 `<script>`、`onerror`、`javascript:` 属性已被 DOMPurify 移除；
     - 点击高亮代码块复制按钮，粘贴核对原文逐字一致（同时验证在非 HTTPS 的 `http://<TEST_HOST_IP>` 上下文下降级复制生效）；
     - 翻页/缩放 PDF 确认 Network 中产生 `206 Partial Content` 分段请求；
     - 下载中文名附件并校验文件名与 SHA-256 完整；确认数据源卡片展示 `group_student_01`；
   - 在 Chrome、Edge、Firefox、Safari 桌面版抽测 PDF 翻页与复制功能。

---

## 四、M2（阶段三）全流程测试步骤

M2 测试拆为 **单台真实宿主机前置验证（M2-0）** 与 **测试机平台机制验证（M2-1 ~ M2-3）**。

### 4.1 M2-0：实验室单台真实宿主机参数确认与真机验证
1. **已落定现场参数**：4 台学生宿主机 `ECS-DI-A~D`（内网 `192.168.0.211~214` / 校园网入口 `10.60.254.{43,39,38,41}`，BigCloud Euler 21.10、16C62G 1TB、Docker 24.0.6、`iptables-legacy`）+ 平台中心机 `10.60.254.44`（16C32G）；外层为 **NAT 模式 A**（安全组放行 `20020~21500` TCP）；容器隔离网段固定为 **`192.168.240.0/22`**（避开校园网 `172.x`、`10.x`）；校内镜像源通过 `ExtraHosts: mirrors.nju.edu.cn:210.28.130.3` 直连；
2. 清理单台真机历史遗留容器后，离线导入 `lab-base:ubuntu2204-v1` 与 `nginx:1.27-alpine`，配置 Docker daemon mTLS `:2376` 并校验服务端证书；
3. 执行 `deploy/host-init/init_host.sh` 初始化 `lab_net`（`192.168.240.0/22`，`enable_icc=false`）、`current -> releases/v0` 软链与 `iptables-legacy` + `lab-firewall.service` 规则（重启后验证防火墙持久化）；
4. 实测网关 `v0 → v1` 首次切换与真实 TCP 转发、从学生网络 SSH 长连接登录、容器内通过 `mirrors.nju.edu.cn` 执行 `apt update`、Spark 读 1 张远程 Hive 表（`192.168.0.216:10000`）及启动后的远程 Kafka 消费（`192.168.0.216:9092`），留存记录供其余 3 台宿主机复用。

### 4.2 M2-1 ~ M2-3：测试机机制与故障恢复验证
*(在 `njudilabTest` 上测试时，将 `lab_hosts` 配额临时调小为 `cpu_limit_cores=1, memory_limit_mb=512`，容器内用轻量 Python/BusyBox HTTP 服务监听 `0.0.0.0:8081` 模拟 Flink UI。)*

1. **升级迁移与镜像安全（M2-1）**：
   - 从带真实数据的 `0002` 库升级至 `0003`；
   - 开通 2 个测试容器：验证两组 SSH 主机指纹不同、同容器重启指纹不变且学生自改密码不被覆盖；执行 `docker inspect <cid>` 确认 `Config.Env` 中无明文密码；
   - 验证 `EnvGroupProtector` 冻结 `PROVISIONING` 期间成员变更，且已开环境组禁止解锁/退组解散/删空组。
2. **并发开通、故障注入与 4 步热发布（M2-2）**：
   - 同组并发重复点击开通仅留 1 个环境；两组并发争抢宿主机最后 1 席仅 1 组成功；模拟容器已起但首次网关发布失败，验证不误置 `RUNNING` 且重试后仅 1 个容器、SSH 可达；
   - **四类崩溃恢复实测**：分别在① `PROVISIONING` 预占后、② `RESETTING` 写入后删旧容器前、③ `RESETTING` 新容器启动后密码初始化/写库前、④ 网关 `reload`/回滚成功但写回 `applied` 前强杀后端进程，重启后逐一核对 **DB 状态、远端 Docker 新旧容器 ID、实际 TCP 转发**三方一致；验证健康宿主机启动对账不误重放，单台宿主机不可达不阻塞平台启动；
   - **热改端口与回滚实测**：保持一条活跃 SSH 连接，同机两组并发保存 `PUT /api/env/ports`，验证 3s 内新端口可访问且 SSH 不断线；故意在宿主机预占某目标端口触发 reload 失败，验证回滚目标先落库再切远端并确认回滚（`50002`）与故意破坏回滚后返回未确认告警（`50003`）及页面展示；尝试改 `base+0~2` 或组外端口返 `400`。
3. **无损静态回退与隔离（M2-3）**：
   - 执行“托管 → 切 `managed=false` 录入 `static_override` → 切回 `managed=true`”，验证静态期间调用启停/重置/改端口全部返 `40302`，切回托管后原容器、初始密码、端口映射与 `/workspace` 完好无损；另验证纯静态组（`STATIC_ONLY`）切回托管后可复用原记录完成托管开通；
   - 验证两学生容器互 ping 与跨组端口（按 `20000 + g*20` 公式）不可达、容器无法访问宿主机 `:2376` 与管理 SSH；执行带二次确认的容器重置，验证系统盘恢复空白且 `/workspace` 数据留存；上线单机验收核对 `MAX_MANAGED_GROUP_NO` 与安全组放行端口段一致，且 4 台 × 13 组 × 4 GiB 完整覆盖 50 组无超卖 OOM。

---

## 五、M3（阶段四、五）全流程测试步骤

### 5.1 启动临时 ClickHouse 测试库（测试机）
在 `njudilabTest` 启动一个限内存的测试 ClickHouse 容器（例如 `mem_limit: 1536m`，暴露 HTTP `8123` 映射到测试组 `base+1` 或静态端点），按课程实际 MergeTree DDL 建表、灌入含刻意重复/全空/脏数据的教学样本，并创建带最小只读权限的测试账号。

### 5.2 M3-1 ~ M3-2：预检、双模评测与 10 组并发压测
1. **迁移与连接预检（M3-1 及 `0005` 升级）**：
   - 从带数据的 `0003` 库升级至 `0004` 再升级至 `0005`（验证 `experiments.test_unit_id`、`submissions` 复合快照外键以及 `base_submission_id` / `changed_fields` / `score_inherited_from_id` 约束成功建立）；
   - 用真实账号实测：账号仅授予所需业务表与系统表 `SELECT`、**不额外固定账号级 `readonly`**（平台请求强制 `readonly=1` 与查询限额）；固定 `readonly=1` 或 `readonly=2` 都会触发 `Code: 164`，预检应给出「请使用仅授予所需 SELECT 权限、且未固定 readonly 的专用评测账号」提示；
   - 验证控制台无 `experiment_id` 预检成功、提交弹窗三阶段预检（连通失败/认证失败/缺失表名/全匹配）、整次耗时 ≤ 3s、`3s` 冷却限流 `42901`、数据库零提交记录。
2. **双模正确性、并发与边界（M3-2）**：
   - **无托管容器小组**完成离线 CSV 提交并自动锁组；两组连续上传同名表不同数据的离线 CSV，验证每任务独立 `:memory:` SQLite 零串数据；
   - 用“同表多分片、空表、缺表、重复汇总行”样本核对在线 ClickHouse 与离线 SQLite 逐项得分完全一致且同满分；确认水印诊断不泄露预期原文；
   - **选版与状态边界**：验证有效 `0` 分优于 `NOT_TESTED`、全未测选最新、规则更新后旧入队任务重启仍按旧快照执行、`SYSTEM_ERROR` 与有效 `0` 分区分、重测中并发写回与人工切版无死锁/无旧 `run_seq` 覆盖、服务优雅停机不误标超时、15s 预算耗尽后独立上下文成功写回终态不卡 `TESTING`；验证超期后学生提交/首次测/重测均返 `40303`、非本组触发 `POST /api/judge/run` 返 `40301`。
   - **10 组并发性能压测**：在线、离线模式分别用 **10 组并发**同时触发典型作业三规则（1 水印 + 10 SQL、离线 CSV ≤ 20MB），统计口径为：排队 = `started_at - queued_at`、纯执行 = `judged_at - started_at`、终态写回 = 评测侧实测写回耗时、端到端 = 写回落库完成时刻 - `queued_at`，验证纯执行 ≤ `5s`、P95 端到端 ≤ `15s`（10 组样本采用最近秩法 `ceil(n*0.95)-1` 取分位，即取最大值）。
     - 实现侧对应 `internal/service/judge_load_test.go`：离线样本为 150000 行 / 约 19MB 的真实内存 SQLite 评测；在线轮次使用本地 `httptest` 模拟 ClickHouse（协议一致、零网络抖动），真实 ClickHouse 的样本一致性仍需按 §5.1 在测试机另行执行。
     - `go test -race ./...` 会按 build tag 把压测样本缩到 1/10（约 1.9MB）以规避竞态插桩的十倍开销；性能指标一律以非 `-race` 全量样本为准。

### 5.3 M3-3 ~ M3-4：批阅导出与灾备恢复验证
1. **批阅与归属冲突（M3-3）**：
   - 验证全宽 PDF 翻页、源码下载与非本组学生访问 `/api/submissions/:id/{report,code}` 返回 `40301`；
   - 模拟打开批阅页后同组重测，提交旧 `expected_run_seq` 被 `40910` 拦截；
   - 覆盖同组先后批两版切正式版、批后调组导致同生跨两组时分别测试 `conflict_resolutions` 选择“保留原组”与“移交本组”；
   - 构造覆盖“未注册、未入组、零提交、未测试、系统异常、未批阅、已批零分、多版本最高分、批后调组裁定、个人系数微调”的全场景测试名册，逐人比对导出 **15 列** CSV、XLSX 与学生端页面，确认三方对同一学号的归属、状态、客观分来源与最终得分 100% 一致；
   - **M3 优化联合回归（`v1.0-m3-opt`）**：验证 `V1 批阅 → V2 仅换 CSV 重测（总评按最高客观分重算，助教进度显示「仅更新评测材料」）→ V3 基于 V2 仅换 PDF（免重测继承客观分且不覆盖已批阅正式版，助教进度显示「有新报告」，批阅页出现「查看新报告」）`，以及前端逻辑校验 `npm --prefix web run verify:m3-ui`。
2. **全栈生产部署与配套灾备恢复（M3-4）**：
   - 从空环境一键拉起中心 `deploy/docker-compose.yml`（项目名 `deploy`，PostgreSQL 默认仅绑定 `127.0.0.1`）配合宿主机清单端到端走通 `UC-01 ~ UC-06`（编号与需求文档一致：建组 / 开通容器 / 预检 / 在线评测 / 离线评测 / 批阅导出；登录注册为前置，灾备恢复为独立验收项）：完整部署、环境变量、升级/停止/日志、宿主机检查清单与用例通过标准见 [生产部署与灾备操作手册](guides/deployment.md)；
   - 执行 `deploy/scripts/backup_restore.sh backup` 在一致停写窗口内完成 PostgreSQL + `deploy_files` 卷备份（脚本自动校验 dump 可读并生成 `SHA256SUMS`；`CREDENTIAL_ENC_KEY` 不进入备份包，须独立保管）；
   - 在干净空环境执行 `backup_restore.sh restore --from <备份目录>`：只启动 PostgreSQL、确认库与卷为空后恢复，最后才启动应用；随后按 [guides/deployment.md §5.4](guides/deployment.md#54-恢复后验证) 核对数据库记录、提交 PDF/源码、成绩快照与凭据解密；
   - 脚本自检（无 Docker 环境也可执行）：`bash -n deploy/scripts/backup_restore.sh`、`deploy/scripts/test_backup_restore.sh`（假 docker 桩覆盖停写顺序与归档校验位置、状态查询失败、停止未生效、数据库参数复用、后端恢复失败退出码、失败清理、损坏备份、库/卷非空、缺卷补建、无标签卷、文件数不一致，以及 compose 调用不带 `-f` 以保留 `docker-compose.override.yml` 自动加载）、`docker compose -p deploy config`（用临时变量，避免输出真实密钥）。

---

## 六、常用测试运维与清理命令参考

```bash
# 说明：在仓库根目录执行；进入 deploy 目录后以下命令均不带 -f，
# 这样 Compose 会自动加载机器专属的 docker-compose.override.yml（不写 -f 是硬性约定）。
cd deploy

# 查看三容器运行状态与实时日志
docker compose -p deploy ps
docker compose -p deploy logs -f backend

# 进入测试数据库快速核对表数据（在容器内用实际生效的库名/用户，避免硬编码）
docker compose -p deploy exec postgres sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB"'

# 彻底清空测试库与测试文件卷（重新跑空库迁移验收前执行；破坏性操作，仅演练/测试机使用）
docker compose -p deploy down -v

# 清理 Docker 构建缓存（40GB 磁盘定期释放空间）
docker builder prune -f
```
