# 《数据集成》实验教学与自动评测平台 — 系统设计文档

| 文档属性 | 内容 |
| --- | --- |
| **文档版本** | v2.0（依据需求规格说明书定稿） |
| **需求依据** | [《数据集成》实验教学与自动评测平台 — 需求文档](./requirements.md) |
| **核心技术栈** | Go 1.23+ (Gin + GORM) / PostgreSQL 16 / Vue 3 + TypeScript + Vite + Element Plus / Docker TLS + Nginx Stream |

---

## 一、总体架构与技术选型

### 1.1 技术选型与设计原则

严格遵循需求约束 `C-01`、`C-02`，以“模块化单体、零多余中间件、宿主机免自定义 Agent、简洁可扩展”为指导原则：

1. **后端栈：Go 1.23+ / Gin / GORM / PostgreSQL 16**
   - **Docker 原生掌控**：官方 `github.com/docker/docker/client` 为 Go 原生 SDK，通过 mTLS 远程调用 5 台宿主机 Docker Engine API（`:2376`）管理容器与热重载转发网关，无需在宿主机额外开发守护进程。
   - **双模 SQL 评测轻量闭环**：在线探针使用官方 `github.com/ClickHouse/clickhouse-go/v2`；离线 CSV 评测使用纯 Go 无 CGO 的内存 SQLite（`modernc.org/sqlite`），将学生导出的 `.csv` 载入临时内存库后复用同构 SQL 断言逻辑，不引入额外 Python/JVM 判题进程。
   - **内置异步任务队列**：课程规模为 150+ 学生、30~50 个小组，采用 Go 原生带缓冲 `chan` + 固定并发 Worker Pool（默认 6 并发）+ 启动时数据库未终结任务恢复机制，避免引入 Redis/RabbitMQ 带来的运维负担。
   - **PostgreSQL 16**：原生 `JSONB` 类型天然适合存储动态端口映射表、评测规则与校验结果明细以及个人调分扩展字段。
2. **前端栈：Vue 3 + TypeScript + Vite + Pinia + Element Plus**
   - 常规管理表格、抽屉与表单使用 Element Plus 保障研发效率与一致性；
   - 实验文档支持双格式渲染：**`marked + shiki`**（Markdown 高亮且代码块支持一键复制）与 **`pdfjs-dist`**（PDF 实验文档预览及助教在线批阅学生报告）。

### 1.2 系统逻辑架构图

```mermaid
flowchart TB
    subgraph Frontend["前端 SPA (Vue 3 + TypeScript + Element Plus)"]
        F_Auth["登录入口<br/>本地学号登录 / NJU SSO 回调"]
        F_Student["学生端视图<br/>自助组队 | MD/PDF 文档与数据源状态<br/>容器控制台与动态端口映射 | 连接预检与双模提交"]
        F_Admin["助教与管理员视图<br/>用户/小组与水印管理 | 宿主机托管配置<br/>实验与规则 JSON 管理 | PDF 在线批阅与成绩导出"]
    end

    subgraph GoBackend["Go 模块化单体后端 (Gin + Worker Pool)"]
        API["REST API 路由与 JWT / RBAC 鉴权中间件"]
        
        subgraph AuthMod["双轨认证模块 (AuthProvider)"]
            A_Local["LocalAuthProvider (学号/bcrypt)"]
            A_NJU["NjuSsoProvider (CAS/OAuth2 回调预留)"]
        end

        CoreSvc["核心业务服务<br/>组队锁定 | 实验与附件分发 | 数据源 30s 探活<br/>主客观合分与成绩单导出"]

        subgraph EnvMod["实验环境供给层 (EnvProvider)"]
            E_Docker["DockerManagedProvider<br/>(mTLS 容器管理 + Stream 网关热重载)"]
            E_Static["StaticManualProvider<br/>(managed=false 静态信息无感回退)"]
        end

        subgraph JudgeMod["预检与异步评测引擎 (JudgePipeline + CheckStrategy)"]
            J_Ping["同步连接预检 (3s 超时 + 限流)"]
            J_Pool["Goroutine Worker Pool (6 Workers)"]
            S_WM["WatermarkStrategy (Kafka 水印核验)"]
            S_CH["ClickHouseProbeStrategy (固定口只读 SQL)"]
            S_CSV["OfflineCsvStrategy (内存 SQLite SQL)"]
        end
    end

    subgraph Infra["存储与实验基础设施"]
        PG[("PostgreSQL 16 (8 张核心表)")]
        LocalFS["本地文件卷 (/data/files/)"]
        DataSrc["校内中心数据源 (192.168.0.216)<br/>远程 Hive :10000 | 远程 Kafka :9092"]
        Hosts["5 台实验宿主机 (10.60.254.38~43)<br/>单实例 Nginx Stream 四层网关 (--network=host)<br/>+ 隔离网桥 lab_net 纯净 Ubuntu/Debian SSH 容器"]
    end

    Frontend -->|"HTTPS /api/*"| API
    API --> AuthMod & CoreSvc & EnvMod & JudgeMod
    AuthMod & CoreSvc & EnvMod & JudgeMod <--> PG
    CoreSvc & JudgeMod <--> LocalFS
    E_Docker -->|"mTLS :2376 启停容器 & nginx -s reload"| Hosts
    J_Ping & S_CH -->|"内网直连 宿主机IP:(base+1)"| Hosts
    CoreSvc -.->|"每 30s TCP 探活"| DataSrc
```

### 1.3 软件工程设计模式应用

1. **策略模式（`AuthProvider` 认证双轨策略）**：内部会话统一采用平台签发的 JWT；入口层抽象 `LocalAuthProvider` 与 `NjuSsoProvider`（标准 CAS / OAuth2 回调，通过配置开关启停），接入 NJU 统一身份认证时业务模块零改动。
2. **适配器/策略模式（`EnvProvider` 环境供给抽象）**：统一定义 `Provision`、`Start/Stop/Reset`、`UpdatePortMappings`、`GetConnectionInfo`。单台宿主机 `managed=true` 时调度 `DockerManagedProvider`，切换为 `managed=false` 时自动回退至 `StaticManualProvider` 只读展示静态资源。
3. **策略模式（`CheckStrategy` 评测检查器插件化）**：将 Kafka 水印核验、在线 ClickHouse 只读 SQL 探针、离线 CSV 内存 SQL 断言封装为独立策略，共用底层 `AssertionEvaluator`（`eq`、`range`、`not_empty`、`set_equals`），新增课程作业题型仅需扩展新策略与规则 JSON。
4. **模板方法模式（`JudgePipeline` 判题生命周期骨架）**：统一封装状态流转（`QUEUED -> TESTING -> 终态`）、单条规则超时隔离（`context.WithTimeout`）、异常捕获与得分汇总，避免重复状态机代码。

---

## 二、核心子系统详细设计

### 2.1 双轨认证、角色权限与自助组队设计

- **双轨登录与 NJU 统一认证兼容（暂定）（对应 `FR-01`）**：
  - 无论通过本地学号密码还是 NJU CAS/OAuth2 回调登录，后端统一签发含 `uid`、`student_id`、`role` 的 JWT。
  - 接入 NJU SSO 时：前端跳转学校统一认证 → 认证通过回调 `GET /api/auth/sso/callback` → 后端向校方接口换取真实学号与姓名 → 在 `users` 表执行 `FindOrCreate`（`auth_source = 'NJU_SSO'`、`password_hash` 置空）→ 签发平台 JWT 跳转首页。
  - RBAC 中间件按 `STUDENT < TA < ADMIN` 分级鉴权，同时对小组文件、PDF 报告与容器操作执行归属组校验，防止跨组越权访问。
- **组队分配与锁定机制（对应 `FR-02`, `C-05`）**：
  - 未入组学生创建小组时，后端在数据库事务内分配最小可用整数 `group_no`（从 `1` 起有序递增，对应 Kafka `group_student_{group_no}`）。
  - 其他未入组学生可通过开放小组列表选择或输入目标组号加入未满员且未锁定的小组；系统配置默认最大人数（3~4 人）。
  - **锁定保护**：当小组执行“创建容器环境”或产生首次“实验提交”时，自动置 `lab_groups.locked = true`，学生侧禁止退组/解散，后续人员变动仅允许助教/管理员在后台调整。

### 2.2 纯净容器自动托管与动态热端口映射设计

针对原模式下共享宿主机 `root`、端口冲突与手配 NAT 的核心痛点（对应 `FR-04`, `C-02`, `C-03`, `C-07`, `C-08`, `NFR-02`, `NFR-03`），采用“SSH 容器（固定内网 IP）+ 宿主机单实例 Nginx Stream 四层热转发”方案：

1. **基础镜像与无公网配套**：
   - 基础镜像支持 Ubuntu 22.04 / Debian（可配置镜像名），**仅预装 `openssh-server` 与基础排错工具（`vim`, `curl`, `wget`, `unzip`, `net-tools`, `iproute2`）。**
   - 镜像内预设南大校内软件源（`mirrors.nju.edu.cn`），并支持将宿主机公共原版安装包目录以只读卷挂载至 `/opt/packages:ro` 供学生自行解压配置；启动脚本 `entrypoint.sh` 自动读取环境变量设置 12 位随机 `root` 密码并前台运行 `sshd`。
   - **持久化双保险**：平时容器只做 `start/stop/restart` 而不销毁，系统盘（`/usr`, `/etc`, `/var`）环境天然持久保留；同时挂载 `/data/lab_groups/group_{g}:/workspace`，即便学生把系统配崩主动点击“重置初始系统”，`/workspace` 下的代码与已消费的 400 万条流数据仍完好保留。
2. **网络隔离与资源配额**：
   - 每台宿主机建立自定义 Bridge 网络 `lab_net`（`172.28.0.0/16`，**关闭容器间互通 `com.docker.network.bridge.enable_icc=false`**）。
   - 第 `g` 组容器创建时不绑定 `-p`、不授予 `--privileged` 与 `--net=host`，直接指定固定内网 IP `172.28.1.{g}`，并通过 `HostConfig.Resources` 强制限制 CPU 与内存硬上限（如 `8 vCPU / 16GB RAM`）。
3. **确定性端口池与单实例四层转发热重载**：
   - 每台宿主机仅常驻 **1 个** `--network=host` 的官方 `nginx:alpine` 网关容器（启用 `stream {}` 四层 TCP 透传，按组加载 `/data/gateway/stream.d/group_{g}.conf`）。
   - 第 `g` 组固定分配宿主机连续端口池 **`base = 20000 + g * 20`**（共 20 个端口，便于校园网外层 NAT 一次性按段放行）：
     - **系统锁定区（3 个，只读不可删改）**：`base + 0 -> :22`（SSH 防失联）、`base + 1 -> :8123`（ClickHouse HTTP 评测口）、`base + 2 -> :9000`（ClickHouse TCP 评测口）。
     - **学生自配区（`base + 3 ~ base + 19` 共 17 个，初始全空不监听）**：学生在网页端自由增删改 `空闲宿主机端口 -> 容器内端口 (1~65535)` 及备注（如 Flink `8081`、HDFS `9870`、可视化 `3000`/`8000`）。保存后后端校验端口归属合法性，重写 `group_{g}.conf` 并通过 Docker Exec API 执行 `nginx -s reload`（3 秒内热生效，**主容器零重启、已有 SSH 零断连**）。
   - 页面与文档醒目提示：**对外暴露或参与在线评测的服务（如 ClickHouse `listen_host`、Flink `rest.bind-address`）须监听 `0.0.0.0`**，且推荐 HDFS RPC 使用 `8020` 避免与容器内 ClickHouse `9000` 冲突。
4. **静态模式无缝回退**：
   - 当宿主机 `lab_hosts.managed = false` 时，调度 `StaticManualProvider`，前端仅只读展示后台录入的静态服务器 IP、端口段与初始凭据，隐藏启停与动态改端口控件，交由助教/管理员线下操作。

### 2.3 连接预检（测试模式）与双模异步评测设计

- **ClickHouse 连接测试模式（预检，对应 `FR-05.1`）**：
  - 提供同步接口 `POST /api/judge/ping-clickhouse`（严格 `3s` 超时 + 同组 `3s` 防刷限流），**不入队、不写提交记录、不执行正式判分 SQL**。
  - 自动读取该组锁定的 `宿主机IP:(base+1)` 与学生所填库名/只读凭据，依次执行：① TCP/HTTP 握手（失败直接提示检查进程启动与 `0.0.0.0` 监听）；② `SELECT version()` 认证校验；③（提交弹窗场景）查询 `system.tables` 比对当前实验预期目标表名清单，返回匹配数与缺失/拼错表名列表。
- **双模提交与异步状态机（对应 `FR-05.2`, `FR-06`, `C-04`）**：
  - 组内任一成员提交时上传公共文件（`report.pdf`、`source.zip`、`watermark.txt`），并根据实验允许模式选择 **在线直连**（免填 IP/端口，仅填库名与只读凭据）或 **离线 CSV**（按规则槽位上传由标准脚本导出的 `.csv`）。
  - 提交创建 `submissions` 记录（状态 `NOT_TESTED`）；手动点击“开始测试”后进入状态机 `QUEUED -> TESTING -> PASSED / PARTIAL_PASSED / FAILED / SYSTEM_ERROR`，同一提交排队或评测中返回 `409 Conflict` 防重；进程重启时自动扫描数据库中 `QUEUED`/`TESTING` 记录重新入队（`NFR-03`）。
  - 三类 `CheckStrategy` 顺序执行：
    1. `WatermarkStrategy`：比对上传的 `groupNo` 专属验证消息与 `lab_groups.expected_watermarks`；
    2. `ClickHouseProbeStrategy`：强制连接小组固定评测端口、启用 `READONLY=1` 与单 SQL `5s` 超时，执行离线表去空去重、`pri_cust_contact_info` 抽样聚合与 14 张 `*_mx` 交易表完整性 SQL 检查；
    3. `OfflineCsvStrategy`：将上传 `.csv` 导入临时内存 SQLite 执行同构 SQL 断言并即时销毁内存库。
  - 单条 SQL 异常仅标记该检查项 `FAIL` 并附带诊断信息，不中断后续规则；前端通过轮询（`TESTING` 1s / `QUEUED` 3s）实时渲染得分明细与失败项筛选。

### 2.4 在线批阅与主客观分数合并设计

- **批阅闭环（对应 `FR-07`, `C-06`）**：
  - 助教在后台按实验查看全部小组进度，点击小组进入批阅页面：页面主区域直接全宽通过 `pdfjs-dist` 流式渲染学生 PDF 报告（支持缩放翻页及一键下载源码包），无需分屏；页面顶部或底部常驻批阅打分栏，可查看自动评测得分并展开明细、直接录入主观分、加分项及备注评语。
  - **成绩公式与个人系数预留**：组总分 `group_total = auto_score + manual_score + bonus_score`（支持实验级配置是否按满分封顶）。通过 `lab_group_members.default_weight` 与 `submissions.member_adjustments` 预留 `weight`（默认 `1.00`）和 `offset`（默认 `0`）：

$$
\text{个人最终得分} = \text{round}(\text{group\_total} \times \text{weight} + \text{offset},\ 2)
$$

- 导出全班成绩单（`.csv` / `.xlsx`）时自动按学生学号展开，未建组或未提交学生显式标记为缺交。

---

## 三、工程目录、核心表结构与核心接口

### 3.1 项目目录结构

```txt
data-integration-platform/
├── cmd/server/main.go               # 程序入口：配置加载、依赖装配、Worker 恢复与 HTTP 启动
├── internal/
│   ├── api/                         # Gin 路由注册、Handler、JWT/RBAC 中间件、限流中间件
│   ├── model/                       # GORM 实体模型（8 张核心表）
│   ├── service/                     # 认证、组队、实验分发、提交、批阅导出业务逻辑
│   ├── envprovider/                 # EnvProvider 接口、docker_provider.go (含 Stream 网关)、static_provider.go
│   ├── judge/                       # 同步连接预检、Worker Pool、Watermark / ClickHouse / CSV-SQLite 策略
│   └── pkg/                         # 统一响应、bcrypt、文件哈希存储、Hive/Kafka TCP 探活缓存
├── web/                             # Vue 3 + TypeScript + Vite + Element Plus 前端工程
└── deploy/                          # docker-compose.yml、纯净 Ubuntu/Debian+SSH 镜像 Dockerfile、宿主机网关初始化脚本
```

### 3.2 核心数据库表结构（共 8 张）

| 表名 | 核心字段设计 | 职责与关键约束 |
| --- | --- | --- |
| `users` | `id`, `student_id` (UK), `username`, `email`, `password_hash` (NULLABLE), `auth_source` (`LOCAL`/`NJU_SSO`), `role` (`STUDENT`/`TA`/`ADMIN`), `created_at` | 用户与三角色鉴权；`password_hash` 可空兼容 NJU SSO |
| `lab_hosts` | `id`, `name`, `ip`, `public_ip`, `docker_port`, `tls_cert_path`, `gateway_container`, `gateway_conf_dir`, `base_image`, `managed` (BOOL), `max_groups`, `enabled` | 登记 5 台宿主机；`managed` 控制自动托管或静态回退 |
| `lab_groups` | `id`, `group_no` (UK, 1..N), `name`, `leader_id`, `locked` (BOOL), `expected_watermarks` (JSONB), `created_at` | 小组主体、防乱锁定状态及各组 Kafka 水印预期答案 |
| `lab_group_members` | `id`, `group_id`, `user_id` (UK), `default_weight` (DEFAULT `1.00`), `joined_at` | `user_id` 唯一约束保证一人仅属一组；预留个人默认权重 |
| `group_environments` | `id`, `group_id` (UK), `host_id`, `mode` (`DOCKER`/`STATIC`), `container_id`, `container_ip`, `base_port`, `port_mappings` (JSONB), `ssh_password`, `status`, `updated_at` | 小组容器绑定、固定内网 IP、端口池映射列表与静态回退信息 |
| `experiments` | `id`, `category`, `title`, `description`, `markdown_content`, `pdf_path`, `attachment_path`, `eval_mode` (`ONLINE`/`OFFLINE`/`BOTH`), `auto_max_score`, `manual_max_score`, `deadline`, `test_unit_id`, `created_at` | 实验元数据、双格式文档与附件路径、评分与截止配置 |
| `test_units` | `id`, `description`, `expected_tables` (JSONB), `watermark_rule` (JSONB), `online_rules` (JSONB), `offline_slots_and_rules` (JSONB), `export_script_hint`, `updated_at` | 声明式评测规则与预检目标表名列表 |
| `submissions` | `id`, `experiment_id`, `group_id`, `submitter_id`, `used_eval_mode`, `report_path`, `code_path`, `watermark_path`, `offline_files` (JSONB), `ch_auth_params` (JSONB), `test_status`, `auto_score`, `validation_results` (JSONB), `manual_score`, `bonus_score`, `review_comment`, `reviewer_id`, `member_adjustments` (JSONB), `created_at`, `updated_at` | 小组提交、异步评测结果、助教批阅分与个人调分覆盖 JSON |

### 3.3 核心 API 分组概览

- **认证与用户**：`POST /api/auth/{register,login,logout}`、`GET /api/auth/sso/{login,callback}`、`GET/PUT /api/user/{me,profile,password}`、`GET/POST/PUT /api/admin/users/*`
- **小组管理**：`GET /api/groups`、`GET /api/groups/my`、`POST /api/groups/{create,join,leave}`、`GET/POST/PUT /api/admin/groups/*`、`POST /api/admin/groups/watermarks/import`
- **实验与数据源**：`GET /api/experiments/*`、`GET /api/experiments/{id}/{pdf,attachment}`、`GET /api/datasource/status`、`POST/PUT/DELETE /api/admin/experiments/*`
- **容器与端口**：`GET /api/env/my`、`POST /api/env/{provision,start,stop,reset}`、`PUT /api/env/ports`、`GET/POST/PUT /api/admin/hosts/*`
- **预检与评测**：`POST /api/judge/ping-clickhouse`、`POST /api/experiments/{id}/submit`、`GET /api/submissions/group`、`POST /api/judge/run`、`GET /api/judge/result/{submissionId}`、`POST/PUT /api/admin/test-units/*`
- **批阅与导出**：`GET /api/admin/experiments/{id}/submissions`、`GET /api/admin/submissions/{id}/{report,code}`、`POST /api/admin/submissions/{id}/review`、`GET /api/admin/experiments/{id}/export-grades`

---

## 四、需求实现追踪矩阵（Requirements Traceability Matrix）

下表完整映射需求文档中的全部 **22 项功能需求（`FR`）、5 项非功能需求（`NFR`）与 8 项约束（`C`）** 在本系统中的具体落地点与交付阶段：

| 需求编号 | 需求 / 约束摘要 | 具体实现模块 / 代码路径 | 关联表、接口或机制 | 实现阶段 |
| --- | --- | --- | --- | --- |
| **FR-01.1** | 学号注册/登录/登出与 NJU 认证支持 | `internal/service/auth_service.go`<br/>`internal/api/auth_handler.go`<br/>`web/src/views/Login.vue` | `users` 表（`auth_source`, `password_hash` 可空）；`POST /api/auth/{register,login}`；`GET /api/auth/sso/{login,callback}` | 阶段一 |
| **FR-01.2** | 个人资料查看与用户名/邮箱/密码修改 | `internal/service/user_service.go`<br/>`web/src/components/UserProfileDrawer.vue` | `PUT /api/user/{profile,password}`；原密码校验与密码强度检查 | 阶段一 |
| **FR-01.3** | 管理员用户列表、新增账号与三角色管理 | `internal/api/admin_user_handler.go`<br/>`web/src/views/admin/UserManage.vue` | `GET/POST/PUT /api/admin/users/*`；RBAC 中间件区分 `STUDENT`/`TA`/`ADMIN` | 阶段一 |
| **FR-02.1** | 学生自助建组（有序 `group_no`）与入组 | `internal/service/group_service.go`<br/>`web/src/views/MyGroup.vue` | `lab_groups`, `lab_group_members`；事务内分配最小可用 `group_no`；开放小组列表/按组号加入；`GET /api/groups`、`POST /api/groups/{create,join}` | 阶段一 |
| **FR-02.2** | 人数上限控制、未锁可退与开通/提交后自动锁定 | `internal/service/group_service.go`<br/>`internal/service/env_service.go` | `lab_groups.locked` 标志；开通容器或首次提交自动置 `true`；`POST /api/groups/leave` 校验拦截 | 阶段一（锁定联动在阶段三/四） |
| **FR-02.3** | 助教强制编组/调人/锁定与解锁/导入 Kafka 水印 | `internal/api/admin_group_handler.go`<br/>`web/src/views/admin/GroupManage.vue` | `lab_groups.expected_watermarks`；`POST /api/admin/groups/watermarks/import` 与成员调度接口 | 阶段一 |
| **FR-03.1** | 分阶段实验增删改、评测模式与分值/截止配置 | `internal/service/experiment_service.go`<br/>`web/src/views/admin/ExperimentManage.vue` | `experiments` 表；`POST/PUT/DELETE /api/admin/experiments/*` | 阶段二 |
| **FR-03.2** | Markdown（高亮+复制）+ PDF 文档与附件包分发 | `internal/pkg/filestore.go`<br/>`web/src/views/ExperimentDetail.vue` | `marked + shiki`、`pdfjs-dist`；`/data/files/experiments/` 哈希存储与流式下载接口 | 阶段二 |
| **FR-03.3** | 远程 Hive/Kafka 30s 定时探活与组参数渲染 | `internal/pkg/datasource_probe.go`<br/>`web/src/components/DataSourceCard.vue` | 后台 30s 定时 TCP 拨号探测 `192.168.0.216:{10000,9092}`；`GET /api/datasource/status` | 阶段二 |
| **FR-04.1** | 多宿主机登记启停与 `managed` 托管开关 | `internal/api/admin_host_handler.go`<br/>`web/src/views/admin/HostManage.vue` | `lab_hosts` 表（含 `managed`, `tls_cert_path`, `max_groups`）；`GET/POST/PUT /api/admin/hosts/*` | 阶段三 |
| **FR-04.2** | 一键创建纯净 SSH 容器、启停与保数据重置 | `internal/envprovider/docker_provider.go`<br/>`deploy/images/lab-base/Dockerfile` | 最少负载调度；`172.28.1.{g}` 固定 IP；12 位随机密码；`/workspace` 与 `/opt/packages:ro` 挂载；`POST /api/env/{provision,start,stop,reset}` | 阶段三 |
| **FR-04.3** | 确定性 20 端口池（3 锁定 + 17 网页端热配置） | `internal/envprovider/stream_gateway.go`<br/>`web/src/components/PortMappingTable.vue` | `group_environments.port_mappings`；`PUT /api/env/ports` 校验锁定与范围 + 重写 `group_{g}.conf` + `nginx -s reload`；页面展示 `0.0.0.0` 提示 | 阶段三 |
| **FR-04.4** | `managed=false` 静态信息分发无感回退 | `internal/envprovider/static_provider.go`<br/>`web/src/views/MyEnv.vue` | `EnvProvider` 工厂按 `lab_hosts.managed` 路由；前端只读展示静态 IP/端口/密码，隐藏操作按钮 | 阶段三 |
| **FR-05.1** | ClickHouse 评测连接测试模式（预检） | `internal/judge/ch_ping.go`<br/>`web/src/components/ChPingButton.vue` | `POST /api/judge/ping-clickhouse`（3s 超时+限流）；依次校验网络握手、`SELECT version()`、`system.tables` 表名比对；不写库 | 阶段四 |
| **FR-05.2** | 小组级在线直连 / 离线 CSV 双模实验提交 | `internal/service/submission_service.go`<br/>`web/src/components/SubmitDialog.vue` | `submissions` 表；在线免填 IP/端口；离线动态渲染 CSV 槽位与导出命令；双端后缀/大小校验与进度条 | 阶段四 |
| **FR-06.1** | `TestUnit` 声明式评测规则 JSON 管理 | `internal/api/admin_testunit_handler.go`<br/>`web/src/components/TestUnitEditor.vue` | `test_units` 表（`expected_tables`, `watermark_rule`, `online_rules`, `offline_slots_and_rules`） | 阶段四 |
| **FR-06.2** | 异步状态机、并发防重与重测机制 | `internal/judge/worker_pool.go` | 内存 Channel Worker Pool；`NOT_TESTED -> QUEUED -> TESTING -> 终态`；`409 Conflict` 防重触发 | 阶段四 |
| **FR-06.3** | Kafka 水印、ClickHouse SQL、离线 CSV 三策略 | `internal/judge/{watermark,ch_probe,csv_sqlite}.go` | `CheckStrategy` 策略接口 + `AssertionEvaluator`；`clickhouse-go/v2` 与 `modernc.org/sqlite` 临时内存库 | 阶段四 |
| **FR-06.4** | 前端状态轮询与逐项诊断明细展示 | `web/src/composables/usePolling.ts`<br/>`web/src/components/JudgeResultModal.vue` | `TESTING` 1s / `QUEUED` 3s 轮询；展示总分、通过/失败数、仅看失败项筛选与诊断原因 | 阶段四 |
| **FR-07.1** | 助教查看全班各组实验进度与筛选 | `internal/api/admin_review_handler.go`<br/>`web/src/views/admin/SubmissionProgress.vue` | `GET /api/admin/experiments/{id}/submissions`；按提交/批阅状态筛选 | 阶段五 |
| **FR-07.2** | 在线预览 PDF 报告、下载源码与打分备注 | `web/src/views/admin/SubmissionReview.vue`<br/>`internal/api/admin_review_handler.go` | `GET /api/admin/submissions/{id}/{report,code}`；主区域全宽 `pdfjs-dist` 阅读，顶部/底部栏展示自动得分并录入评分与备注 | 阶段五 |
| **FR-07.3** | 主客观合分、个人系数预留微调与成绩导出 | `internal/service/grade_export_service.go` | `submissions.member_adjustments` + `lab_group_members.default_weight`；`GET /api/admin/experiments/{id}/export-grades`（CSV/XLSX 含缺交标记） | 阶段五 |
| **NFR-01** | 性能与响应（150 并发、P95 ≤ 500ms、预检 ≤ 3s、评测 ≤ 15s、建容器 ≤ 30s、热改端口 ≤ 3s） | 全链路数据库连接池 + `context.WithTimeout` + Nginx Stream 热重载 | GORM 连接池；探活 30s 缓存；预检 `3s`/单 SQL `5s` 超时；Worker Pool 6 并发；`nginx -s reload` 毫秒级生效 | 阶段二~四 |
| **NFR-02** | 安全与隔离（无宿主机 root、非特权、`enable_icc=false`、防 SSRF、只读探针、防越权、bcrypt） | `internal/api/middleware/`、`internal/envprovider/`、`internal/judge/ch_probe.go` | Docker mTLS `:2376`；`lab_net` 关闭 ICC；锁定槽位与端口池边界强校验；固定评测口 + `READONLY=1`；JWT 归属校验 + `bcrypt` | 阶段一、三、四、五 |
| **NFR-03** | 可靠与容错（资源硬限额、数据防丢、重启恢复队列、单 SQL 隔离、静态降级） | `internal/envprovider/`、`internal/judge/worker_pool.go` | 容器 CPU/RAM 硬限制；热改端口不删容器 + `/workspace` 挂载；启动扫描恢复 `QUEUED/TESTING` 任务；`StaticManualProvider` 降级 | 阶段三、四 |
| **NFR-04** | 可扩展与可维护（接口抽象与零迁表预留） | `EnvProvider` / `CheckStrategy` / `AuthProvider` 接口、`submissions` 表 | 策略/适配器模式解耦；`JSONB` 规则与 `member_adjustments` 零结构迁移扩展 | 贯穿全阶段 |
| **NFR-05** | 浏览器兼容与单份 Compose 一键部署 | `web/vite.config.ts`、`deploy/docker-compose.yml` | 标准 ES2020/CSS 构建兼容现代桌面浏览器；Go 后端 + PostgreSQL + Nginx 前端单 Compose 编排 | 阶段一、五 |
| **C-01 ~ C-08** | 技术栈、零中间件、纯净镜像、双模兼容、一人一组/锁定、统一总分预留系数、无公网内网源、连续端口段 | 架构与全模块底层设计 | Go+Vue3+PG+本地卷（`C-01/02`）；纯净 Ubuntu/Debian+SSH 镜像（`C-03`）；在线+离线评测（`C-04`）；`user_id` UK 与 `locked`（`C-05`）；`weight/offset`（`C-06`）；校内源+只读包卷（`C-07`）；`20000+g*20` 端口池（`C-08`） | 贯穿全阶段 |

---

## 五、开发规模预估

从零构建完整平台（含双轨认证预留、纯净容器托管与动态热端口转发、连接预检、双模评测及在线批阅），整体工程规模清晰可控：

| 模块 | 预估文件数 | 预估代码行数 (LOC) | 职责范围 |
| --- | --- | --- | --- |
| **Go 后端基础与核心业务** (`api` / `service` / `model` / `pkg`) | ~30 个 `.go` | 2,600 ~ 3,200 行 | 双轨认证与 RBAC、自助组队与助教干预、实验与文件分发、数据源探活、在线批阅与成绩导出 |
| **Go 容器托管与四层转发网关层** (`envprovider`) | ~7 个 `.go` | 800 ~ 1,100 行 | Docker mTLS 客户端、纯净容器生命周期、Nginx Stream 配置渲染与热重载、`StaticManualProvider` 回退 |
| **Go 预检与异步双模判题引擎** (`judge`) | ~10 个 `.go` | 1,300 ~ 1,750 行 | ClickHouse 同步预检、Goroutine Worker Pool（含启动恢复）、水印/CK SQL/离线 CSV 三大策略 |
| **Vue 3 + TS 前端工程** (`web/src`) | ~28 个 `.vue/.ts` | 3,900 ~ 4,800 行 | 登录与个人设置、我的小组、容器控制台与端口映射表、MD/PDF 实验详情、双模提交与预检、管理与在线批阅后台 |
| **部署与宿主机初始化脚本** (`deploy/`) | ~7 个配置文件 | 300 ~ 450 行 | 平台 `docker-compose.yml`、纯净 Ubuntu/Debian+SSH 基础镜像 `Dockerfile`、宿主机 `lab_net` 与 Nginx Stream 初始化脚本 |
| **总计** | **约 82 个文件** | **约 8,900 ~ 11,300 行** | 单人全栈开发约 **3 ~ 4 周**（按下方 5 个阶段逐段交付验收） |

---

## 六、分阶段实现规划与验收标准

### 阶段一：工程脚手架、双轨认证与实验小组管理

- **本阶段覆盖需求**：`FR-01.1`、`FR-01.2`、`FR-01.3`、`FR-02.1`、`FR-02.2`（建组/入组/上限/未锁退组）、`FR-02.3`；约束与非功能：`C-01`、`C-05`、`NFR-02`（bcrypt 与 JWT/RBAC）、`NFR-05`（基础 Compose 编排）。
- **具体实现步骤与改动点**：
  1. 初始化 Go 后端工程、PostgreSQL 连接与 `users`、`lab_groups`、`lab_group_members` 表自动迁移；配置 `deploy/docker-compose.yml` 基础环境。
  2. 实现 `AuthProvider` 接口：完成本地学号密码注册/登录/登出/修改资料，并预留 NJU SSO（CAS/OAuth2）配置开关与回调路由骨架；实现 JWT 解析与 `STUDENT`/`TA`/`ADMIN` 角色鉴权中间件。
  3. 实现学生自助建组（事务分配有序 `group_no`）、开放小组列表展示与按组号/列表入组、入组人数上限校验、未锁定状态退出/解散空组；实现助教后台查看全班小组、强制编组/调人、锁定/解锁及批量导入各组 `expected_watermarks`。
  4. 初始化 Vue 3 + TypeScript + Element Plus 前端工程，完成登录页、顶部导航、个人资料抽屉、“我的小组”页面及管理员“用户管理”与“小组管理”页面。
- **明确验收条件**：
  - 学生能正常注册登录并修改邮箱/密码；未配置 NJU SSO 开关时平滑使用本地认证，打开开关时可进入标准 SSO 重定向流程；管理员可创建用户并调整角色。
  - 学生 A 建组自动获得 `Group 01`，队友可通过小组列表选择或输入组号 `01` 加入；目标组不存在、超出人数上限、小组已锁定或已入组学生重复加组均被准确拦截；助教可在后台强制调整任意成员并成功批量导入各组 Kafka 水印预期集。

### 阶段二：实验内容分发（MD + PDF 双格式）与数据源探活看板

- **本阶段覆盖需求**：`FR-03.1`、`FR-03.2`、`FR-03.3`；约束与非功能：`C-07`（内网数据源地址）、`NFR-01`（常规查询 P95 ≤ 500ms）、`NFR-05`（主流桌面浏览器兼容）。
- **具体实现步骤与改动点**：
  1. 迁移 `experiments` 表；实现 `/data/files/experiments/` 哈希命名本地文件存储与流式下载接口。
  2. 实现管理员实验 CRUD（支持 Markdown 正文、PDF 上传、附件包 ZIP 上传、评测模式与分值/截止时间配置）及学生端实验列表/详情查询接口。
  3. 实现后台每 30 秒定时 TCP 探活协程，检测 `192.168.0.216:10000`（Hive）与 `192.168.0.216:9092`（Kafka）状态并缓存，暴露 `GET /api/datasource/status`。
  4. 前端集成 `marked + shiki`（代码块一键复制）与 `pdfjs-dist`（PDF 在线预览），在实验详情页展示数据源实时在线状态卡片，并自动渲染当前学生所属小组的专属 Kafka 参数（如 `group_student_01`）。
- **明确验收条件**：
  - 管理员可将《数据集成作业三》以 Markdown/PDF 发布并上传建表附件包；学生端代码高亮正确且支持一键复制，PDF 预览清晰，附件 ZIP 下载完整。
  - 详情页准确反映远程 Hive/Kafka 当前在线/离线状态并自动带出当前学生小组的专属 `group_student_{group_no}`；常规页面接口 P95 响应 ≤ 500ms。

### 阶段三：SSH 容器自动托管、网页端动态端口映射与静态回退

- **本阶段覆盖需求**：`FR-04.1`、`FR-04.2`、`FR-04.3`、`FR-04.4`、`FR-02.2`（开通容器自动锁定小组）；约束与非功能：`C-02`、`C-03`、`C-07`（校内源与只读包卷）、`C-08`、`NFR-01`（开通 ≤ 30s、热改端口 ≤ 3s）、`NFR-02`（容器隔离/防越权改端口）、`NFR-03`（资源硬限额、持久化、静态降级）、`NFR-04`（`EnvProvider` 抽象）。
- **具体实现步骤与改动点**：
  1. 编写纯净 Ubuntu 22.04/Debian + SSH 基础镜像 `Dockerfile`（预设南大镜像源 `mirrors.nju.edu.cn` 与随机密码启动脚本，不预装大数据组件）及宿主机 `lab_net`（`enable_icc=false`）+ 单实例 `nginx:alpine` Stream 网关初始化脚本。
  2. 迁移 `lab_hosts` 与 `group_environments` 表；实现 `EnvProvider` 接口下的 `DockerManagedProvider`（最少负载宿主机挑选、固定 IP `172.28.1.{g}` 创建、CPU/内存硬配额、`/workspace` 与 `/opt/packages:ro` 挂载、生成 `group_{g}.conf` 并执行 `nginx -s reload`）与 `StaticManualProvider` 回退实现。
  3. 开发宿主机管理接口、容器生命周期接口（开通时同步置 `lab_groups.locked = true`）及 `PUT /api/env/ports`（强校验禁止篡改锁定槽位 `base+0~2` 及越界端口）。
  4. 前端实现“本组容器控制台”（展示 SSH 一键命令、启停/重置按钮、17 个自配槽位的动态端口映射表及 `0.0.0.0` 监听提示；静态模式自动切为只读展示）及管理员“宿主机与容器总览”页。
- **明确验收条件**：
  - 托管模式下，小组 30 秒内完成纯净容器开通并通过 `base+0` SSH 登录；同宿主机不同小组容器间互 ping/端口探测不通；容器重启后系统盘软件不丢失，重置系统后恢复初始空白且 `/workspace` 数据保留。
  - 在容器内启动监听 `0.0.0.0:8081` 的测试服务后，网页端新增 `base+3 -> 8081` 保存，3 秒内外部可访问且已有 SSH 会话不断线；尝试删改 `base+0~2` 锁定端口或填写组外端口被后端拦截。
  - 将宿主机切为 `managed = false` 并录入静态信息后，学生端无报错平滑回退展示静态连接信息。

### 阶段四：评测连接预检、双模提交与异步自动评测

- **本阶段覆盖需求**：`FR-05.1`、`FR-05.2`、`FR-06.1`、`FR-06.2`、`FR-06.3`、`FR-06.4`、`FR-02.2`（提交自动锁定小组）；约束与非功能：`C-02`（零消息队列）、`C-04`、`NFR-01`（预检 ≤ 3s、单次评测 ≤ 15s、150 并发支撑）、`NFR-02`（固定端口防 SSRF、`READONLY=1`、文件归属校验）、`NFR-03`（启动恢复队列、单 SQL 失败隔离）、`NFR-04`（`CheckStrategy` 策略化）。
- **具体实现步骤与改动点**：
  1. 迁移 `test_units` 与 `submissions` 表；开发测试单元 JSON 规则管理接口（含预期目标表名列表与在线/离线规则）。
  2. 实现 `POST /api/judge/ping-clickhouse` 同步连接预检接口（`3s` 超时 + `3s` 限流），依次校验固定端口握手、`SELECT version()` 与 `system.tables` 表名比对。
  3. 实现小组双模提交接口（在线免填 IP/端口，离线按槽位校验 `.csv`，提交即确保 `lab_groups.locked = true`）。
  4. 实现 `internal/judge`：6 并发 Worker Pool、启动时扫描恢复未终结任务、`409 Conflict` 防重保护、`WatermarkStrategy`、`ClickHouseProbeStrategy`（单 SQL `5s` 超时 + `READONLY=1`）与 `OfflineCsvStrategy`（内存 SQLite）。
  5. 前端实现带“测试评测连接”按钮与进度条的双模提交弹窗、小组提交记录页及 `usePolling` 自动轮询评测明细弹窗（支持“仅看失败项”筛选）。
- **明确验收条件**：
  - **连接预检**：不上传任何文件即可点击测试，3 秒内准确区分“未启动/未监听 `0.0.0.0`”、“认证失败”及“已匹配 X/Y 张目标表并列出缺失表名”，且数据库不产生提交记录。
  - **在线/离线双模评测**：在线直连与离线上传 CSV 均在 15 秒内完成全套校验并返回一致格式的逐项得分与诊断；单条 SQL 超时不中断其余项；模拟重启后端进程后排队中任务自动恢复执行；重复点击测试返回冲突提示。

### 阶段五：助教在线批阅、主客观合分与成绩导出

- **本阶段覆盖需求**：`FR-07.1`、`FR-07.2`、`FR-07.3`；约束与非功能：`C-06`（默认统一总分 + 个人系数预留）、`NFR-02`（报告与源码下载鉴权）、`NFR-04`（个人系数零迁表扩展）、`NFR-05`（完整 Docker Compose 一键部署交付）。
- **具体实现步骤与改动点**：
  1. 开发管理端实验进度列表接口（按提交/批阅状态筛选）、受权限保护的报告 PDF 流式接口与源码 ZIP 下载接口。
  2. 开发评分保存接口 `POST /api/admin/submissions/{id}/review`（录入主观分、加分、评语及可选的 `member_adjustments` 个人 `weight`/`offset`）与全班成绩单导出接口 `GET /api/admin/experiments/{id}/export-grades`（支持 `.csv` / `.xlsx`）。
  3. 前端实现“实验提交情况总览”页与全宽 PDF 在线批阅页（主区域由 `pdfjs-dist` 翻页缩放阅读报告，顶部/底部打分栏查看自动得分、录入评分与备注并支持下载源码；学生端同步展示最终总分与助教评语）。
  4. 完善 `deploy/docker-compose.yml` 全栈编排与 Nginx 生产反向代理配置，完成端到端集成联调。
- **明确验收条件**：
  - 助教在浏览器内即可完成全班 PDF 报告阅读、源码复核与打分，学生端实时看到总评成绩与评语；非本组普通学生越权请求他人报告或源码链接返回 `403`。
  - 导出的成绩单完整包含全班所有学号、组号、自动分、主观分、加分与最终得分（默认组内一致，微调某成员权重后按公式精确折算），未建组或未提交学生准确标示缺交。
  - 通过单份 `docker-compose.yml` 可在干净测试环境一键拉起完整服务并走通 UC-01 ~ UC-06 全部主链路。
