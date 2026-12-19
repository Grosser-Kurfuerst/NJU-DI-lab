# 《数据集成》实验教学与自动评测平台 — 系统设计文档

| 文档属性 | 内容 |
| --- | --- |
| **文档版本** | v2.3（开发基线版，现场网络项暂定） |
| **需求依据** | [《数据集成》实验教学与自动评测平台 — 需求文档](./requirements.md) |
| **核心技术栈** | Go 1.23+ (Gin + GORM) / PostgreSQL 16 / Vue 3 + TypeScript + Vite + Element Plus / Docker TLS + Nginx Stream |

---

## 一、总体架构与技术选型

### 1.1 技术选型与设计原则

严格遵循需求约束 `C-01`、`C-02`，以“模块化单体、零多余中间件、宿主机免自定义 Agent、简洁可扩展”为指导原则：

1. **后端栈：Go 1.23+ / Gin / GORM / PostgreSQL 16**
   - **Docker 原生掌控**：官方 `github.com/docker/docker/client` 为 Go 原生 SDK，通过 mTLS 远程调用 5 台宿主机 Docker Engine API（`:2376`）管理容器与热重载转发网关，无需在宿主机额外开发守护进程。
   - **双模 SQL 评测轻量闭环**：在线探针使用官方 `github.com/ClickHouse/clickhouse-go/v2`；离线 CSV 评测使用纯 Go 无 CGO 的内存 SQLite（`modernc.org/sqlite`），将学生导出的 `.csv` 载入单任务专属内存库，由两种引擎分别编写适配各自 SQL 方言的规则并共用统一断言比较器，不引入额外 Python/JVM 判题进程。
   - **数据库持有任务事实 + 进程内 Worker 消费**：课程规模为 150+ 学生、30~50 个小组，任务状态与运行序号由 PostgreSQL 权威持久化，Go 进程内带缓冲 `chan` 仅作为唤醒信号通知固定并发 Worker Pool（初始默认 6 并发，按真实压测微调），服务启动接流量前恢复未终结任务，避免引入 Redis/RabbitMQ 带来的运维负担。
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

        subgraph JudgeMod["预检与异步评测引擎 (JudgeRunner + CheckStrategy)"]
            J_Ping["同步连接预检 (3s 超时 + 限流)"]
            J_Pool["Goroutine Worker Pool (6 Workers)"]
            S_WM["WatermarkStrategy (Kafka 水印核验)"]
            S_CH["ClickHouseProbeStrategy (固定口只读 SQL)"]
            S_CSV["OfflineCsvStrategy (内存 SQLite SQL)"]
        end
    end

    subgraph Infra["存储与实验基础设施"]
        PG[("PostgreSQL 16 (9 张核心表)")]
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

1. **策略模式（`AuthProvider` 认证双轨策略）**：内部会话统一采用平台签发的 JWT；入口层抽象 `LocalAuthProvider` 与 `NjuSsoProvider`（默认关闭，仅保留接入边界），后续接入 NJU 统一身份认证时业务模块零改动。
2. **适配器/策略模式（`EnvProvider` 环境供给抽象）**：统一定义 `Provision`、`Start/Stop/Reset`、`UpdatePortMappings`、`GetConnectionInfo`。单台宿主机以 `lab_hosts.managed` 为权威开关：`managed=true` 时调度 `DockerManagedProvider`，`managed=false` 时回退至 `StaticManualProvider` 只读展示静态资源并拒绝变更请求。
3. **策略模式（`CheckStrategy` 评测检查器插件化）**：将 Kafka 水印核验、在线 ClickHouse 只读 SQL 探针、离线 CSV 内存 SQL 断言封装为独立策略，共用底层 `AssertionEvaluator`（`eq`、`range`、`not_empty`、`set_equals`），新增课程作业题型仅需扩展新策略与规则 JSON。
4. **函数组合流水线（`JudgeRunner` 判题生命周期）**：用普通 Go 函数组合封装任务领取、单条规则超时隔离（`context.WithTimeout`）、异常捕获与结果落库，避免过度抽象。

---

## 二、核心子系统详细设计

### 2.1 双轨认证、角色权限与自助组队设计

- **课程名册校验、双轨登录与 JWT 失效（对应 `FR-01`）**：
  - **首个管理员引导与名册幂等导入**：系统提供空库一次性初始化首个 `ADMIN` 账号的引导入口（环境变量/初始化命令），保证空库部署后可完成首次名册导入。管理员开课前通过 `POST /api/admin/roster/import` 导入全班课程名册（`course_roster`：`学号 + 真实姓名`）；同一学号重复导入保持幂等，管理员更正姓名时以名册为准并同步更新已绑定账号的 `users.real_name`。
  - **双字段注册核验**：学生注册本地账号时校验 **“学号 + 真实姓名”双字段匹配名册**（避免输错学号误占；极个别异常抢注由助教/管理员在后台重置密码），注册成功后自动绑定不可自行篡改的 `users.real_name`（`username` 仅作可自定义显示昵称）。
  - 无论通过本地学号密码还是后续 NJU SSO 登录，后端统一签发含 `uid`、`student_id`、`role`、`auth_version` 及过期时间的 JWT；鉴权中间件核验 `auth_version` 与数据库一致。用户登出、修改密码或被管理员降权时递增 `users.auth_version`，立即使该用户全部旧令牌失效（语义为全端下线，简单可靠）。
  - NJU SSO 阶段一默认关闭，仅保留 `AuthProvider` 接入边界与回调占位；正式启用前须先确认校方协议及既有本地账号的核验绑定策略，禁止未经核验直接按自报学号自动合并既有本地账号。
  - RBAC 中间件按 `STUDENT < TA < ADMIN` 分级鉴权（`TA` 可管小组与批阅但无权授予/变更用户角色），同时对小组文件、PDF 报告与容器操作执行归属组校验，防止跨组越权访问。
- **组队并发一致性与锁定机制（对应 `FR-02`, `C-05`）**：
  - **并发建组**：使用短事务锁（如 PostgreSQL Advisory Lock）串行分配最小可用整数 `group_no`（从 `1` 起递增，对应 Kafka `group_student_{group_no}`），并在同一事务内写入 `lab_groups` 与组长的 `lab_group_members` 记录，避免并发拿到重复组号。
  - **并发入组/退组/调人与锁组**：入组、退组、助教调人、开通容器前冻结与提交锁组统一对目标 `lab_groups` 行加 `FOR UPDATE` 锁，在锁内校验人数上限（默认 3~4 人）与 `locked` 状态（`user_id UNIQUE` 保证一人仅属一组，行锁保证不超人数上限）。
  - **组长交接与安全输出**：未锁定前若组长退出或被助教移出，自动顺位指定最早入组的成员为新组长；若组内已无成员则允许解散空组。开放小组列表接口（`GET /api/groups`）使用专用响应 DTO，严禁序列化 `expected_watermarks` 给学生。
  - **锁定保护**：当小组执行“创建容器环境”或产生首次“实验提交”时，自动置 `lab_groups.locked = true`（已开通环境或已有提交的小组禁止物理删除及随意复用其 `group_no`，避免历史资源与成绩归属混乱），后续人员变动仅允许助教/管理员在后台调整。

### 2.2 纯净容器自动托管与动态热端口映射设计

针对原模式下共享宿主机 `root`、端口冲突与手配 NAT 的核心痛点（对应 `FR-04`, `C-02`, `C-03`, `C-07`, `C-08`, `NFR-02`, `NFR-03`），采用“SSH 容器（固定内网 IP）+ 宿主机单实例 Nginx Stream 四层热转发”方案：

1. **基础镜像与无公网配套**：
   - 基础镜像支持 Ubuntu 22.04 / Debian（固定镜像版本标签并在无公网宿主机提前导入离线镜像包），**仅预装 `openssh-server` 与基础排错工具（`vim`, `curl`, `wget`, `unzip`, `net-tools`, `iproute2`）。**
   - 镜像内预设南大校内软件源（`mirrors.nju.edu.cn`），并支持将宿主机公共原版安装包目录以只读卷挂载至 `/opt/packages:ro` 供学生自行解压配置；启动脚本 `entrypoint.sh` **仅在首次初始化标记文件不存在时**设置 12 位随机 `root` 密码（避免容器重启覆盖学生自改密码），随后前台运行 `sshd`。
   - **持久化双保险与磁盘规划**：平时容器只做 `start/stop/restart` 而不销毁，系统盘（`/usr`, `/etc`, `/var`）环境持久保留；同时挂载 `/data/lab_groups/env_{env_id}:/workspace`（按不可复用的 `env_id` 命名避免组号复用串卷），即便学生主动点击“重置初始系统”（二次确认并绑定原 `host_id`、固定 IP、端口和工作目录），写入 `/workspace` 的代码与流数据仍完好保留（实验指导书需明确数据落盘路径为 `/workspace`）。部署前须按每组 Kafka 流数据、ClickHouse 存储与日志估算宿主机总磁盘空间并预留告警。
2. **两段式环境开通、网络隔离与访问边界**：
   - **两段式开通防并发超卖与崩溃恢复**：先在 PostgreSQL 短事务中同时锁定目标小组与候选 `lab_hosts` 宿主机行，复查宿主机剩余容量并预占 `group_environments`（状态置为 `PROVISIONING`，`enabled=true` 且满足该组端口段承接约束的负载最低宿主机），冻结成员变更；随后在**数据库事务外**调用 Docker API（携带稳定标签 `lab_env_id={env_id}`，请求超时后可幂等识别已建容器）；成功后发布 3 条锁定映射、置 `RUNNING` 并置 `lab_groups.locked = true`，失败则清理容器并释放预占（保留因既有提交或助教设置产生的锁）。若进程在开通中途异常退出导致残留 `PROVISIONING`，后端启动对账或同组再次点击开通时按 `env_id` 核对远端容器与 3 条锁定映射，补完开通或清理释放预占。
   - 每台宿主机建立自定义 Bridge 网络 `lab_net`（`192.168.240.0/22`，规避校内路由与默认 `172.17.0.0/16` 冲突；**关闭容器间互通 `com.docker.network.bridge.enable_icc=false`**）。
   - 第 `g` 组容器创建时不绑定 `-p`、不授予 `--privileged` 与 `--net=host`，直接指定固定内网 IP `192.168.241.{g}`（按宿主机范围限制 `g` 在预放行容量内），并通过 `HostConfig.Resources` 强制限制 CPU 与内存硬上限（现网每组 `4 vCPU / 4096MiB RAM`，每台 13 组）。
   - **宿主机网络访问边界矩阵**（宿主机防火墙与 Docker 网络共同执行）：

| 来源 | 目标 | 策略与说明 |
| --- | --- | --- |
| 平台 Go 后端 | 实验宿主机 `:2376` (Docker API) | 允许；防火墙仅放行平台后端 IP，启用 mTLS 双向证书校验，客户端私钥仅挂载到后端 |
| 平台 Go 后端 | 实验宿主机 `base+1` (ClickHouse HTTP) | 允许；用于连接预检与在线只读 SQL 评测 |
| 宿主机 Nginx 网关 | 同机学生容器 `192.168.241.{g}:*` | 允许；经 `lab_net` 四层转发，仅按已校验配置监听目标端口 |
| 学生容器 | 中心数据源 (`192.168.0.216`) / 校内源 | 允许；须在现场实测 Hive 读表与 Kafka 消费（确认 broker 广告地址可达） |
| 学生容器 | 同机/跨机其他学生容器及宿主机管理面 (`:2376`/SSH) | 禁止；`enable_icc=false` + 宿主机防火墙拦截容器子网访问宿主机管理口与跨组入口 |
| 校园网学生端 | 宿主机对外入口 `base+0~19` | 允许；学生自建 Web UI（如 Flink UI）自身无认证时的访问控制由学生配置与课程规范承担 |

3. **确定性端口池与单实例四层转发安全热发布闭环**：
   - 每台宿主机仅常驻 **1 个** `--network=host` 的固定版本官方 `nginx:alpine` 网关容器（启动前实测目标镜像 `stream` 模块可用性；宿主机绑定挂载专用配置目录 `/data/gateway` 至容器内可写路径，并仅在宿主机 `127.0.0.1:18080` 暴露内部版本探活口）。
   - 第 `g` 组固定分配宿主机连续端口池 **`base = 20000 + g * 20`**（共 20 个端口，便于校园网外层 NAT 一次性按段放行）：
     - **系统锁定区（3 个，服务端固定生成、只读不可删改）**：`base + 0 -> :22`（SSH 防失联）、`base + 1 -> :8123`（ClickHouse HTTP 评测口）、`base + 2 -> :9000`（ClickHouse TCP 评测口）。
     - **学生自配区（`base + 3 ~ base + 19` 共 17 个，初始全空不监听）**：学生在网页端自由增删改 `空闲宿主机端口 -> 容器内端口 (1~65535)` 及用途备注（备注仅存 DB）。
   - **基于 Docker mTLS API 的四步串行发布闭环**（开通环境与 `PUT /api/env/ports` 共用，全程不引入宿主机 Agent）：
     1. **宿主机级串行与目标态先行持久化**：按 `host_id` 加进程内互斥锁串行发布；`PUT /api/env/ports` 携带当前 `port_config_version` 乐观锁防同组多人并发覆盖；服务端校验本组归属、17 槽位合法性、无重复宿主机端口与合法容器端口范围后，**先在数据库短事务中持久化目标端口规则并递增 `lab_hosts.desired_config_version`**；
     2. **生成整机候选配置并 `nginx -t` 校验**：按该宿主机全部托管小组的端口规则生成一份完整候选配置目录（统一检查跨组冲突，并在 `127.0.0.1:18080/version` 路由中直接写入 **Nginx 配置内联版本常量** `return 200 "v{N}";`，避免读取外部文件被老 Worker 误判），通过 Docker `CopyToContainer` 写入网关容器挂载的新版本子目录，再通过 Docker `Exec` 对候选主配置执行 `nginx -t` 并检查退出码为 `0`；
     3. **原子切换、重载与版本常量探活确认**：通过 Docker `Exec` 在同挂载文件系统内原子替换生效软链/目录并发送 `nginx -s reload`，随后在容器内请求 `127.0.0.1:18080/version` 确认新 Worker 返回目标版本常量（若端口被宿主机其他进程占用或重载失败，立即回滚远端上一版配置与数据库目标态并向接口返回明确错误，避免前端误报成功）；
     4. **确认已应用版本与启动对账**：探活通过后更新 `lab_hosts.applied_config_version = desired_config_version`；若后端在 reload 后、写回 `applied` 前异常退出，重启时直接对比远端 `127.0.0.1:18080/version` 与 DB 的 `desired`/`applied`，按 `desired` 自动对齐或确认已生效版本。整个过程 3 秒内热生效，**主容器零重启、已有 SSH 零断连**。
   - 页面与文档醒目提示：**对外暴露或参与在线评测的服务（如 ClickHouse `listen_host`、Flink `rest.bind-address`）须监听 `0.0.0.0`**，且推荐 HDFS RPC 使用 `8020` 避免与容器内 ClickHouse `9000` 冲突。
4. **静态模式权威开关与无缝回退**：
   - `lab_hosts.managed` 为唯一权威控制开关，`lab_hosts.enabled = false` 仅表示停止向该机调度新小组（不影响已有容器运行）。
   - 当宿主机 `managed = false` 时，调度 `StaticManualProvider`：管理员按组录入静态入口地址、端口段、SSH 账号与凭据；前端只读展示静态信息并隐藏操作控件，**后端容器启停、重置与端口修改接口同步返回 `403` 拒绝**。

### 2.3 连接预检（测试模式）与双模异步评测设计

- **ClickHouse 连接测试模式（预检，对应 `FR-05.1`）**：
  - 提供同步接口 `POST /api/judge/ping-clickhouse`（整次请求共享 `3s` 总超时预算 + 同组 `3s` 防刷限流），**不入队、不写提交记录、不执行正式判分 SQL**。
  - 与正式评测共用唯一端点解析函数：仅从当前已授权小组的实际环境绑定得出内网 IP 与锁定 HTTP 评测端口 `base+1`（`base+2` 为 Native TCP）；仅接收学生提交的结构化库名、用户名、密码，HTTP 客户端禁用重定向与环境代理防 SSRF。
  - 依次执行：① HTTP 连通检查（按观察到的失败阶段返回诊断，并将“检查 ClickHouse 启动与 `0.0.0.0` 监听”作为排查建议）；② `SELECT version()` 凭据认证校验；③（提交弹窗场景）使用参数化绑定库名查询 `system.tables` 比对当前实验预期目标表名清单，返回匹配数与缺失/拼错表名列表。
- **双模提交与基于 DB 事实的异步状态机（对应 `FR-05.2`, `FR-06`, `C-04`）**：
  - 组内任一成员提交时上传公共文件（`report.pdf`、`source.zip`、`watermark.txt`），并根据实验允许模式选择 **在线直连**（免填 IP/端口，仅填库名与只读凭据，服务端应用层加密存储）或 **离线 CSV**（无需开通托管容器，按规则槽位上传导出的 `.csv`）。文件先写入临时目录完成后缀与大小校验后再原子移入只读受控存储目录，并与提交记录、锁组事务配合清理异常残留文件。
  - **DB 持有事实 + Channel 唤醒**：提交创建 `submissions` 记录（独立 ID、不可覆盖文件清单、状态 `NOT_TESTED`）；手动点击“开始测试”时，后端通过数据库条件更新将允许的状态转为 `QUEUED`、递增 `run_seq` 并**在入队时即绑定不可变的 `test_unit_version`**（并发重复点击仅一个成功，其余返回 `409 Conflict`），再非阻塞向内存 `chan` 发送唤醒信号。Worker 被唤醒后**持续循环条件领取 `QUEUED` 任务置为 `TESTING` 直至库内无待处理记录**（防止合并唤醒信号漏消费），评测结束按 `run_seq` 一次性写回结果、总分、评测时间与终态（`PASSED / PARTIAL_PASSED / FAILED / SYSTEM_ERROR`）。单活后端启动接流量前将上次进程退出遗留的 `TESTING` 恢复为 `QUEUED` 并触发消费（`NFR-03`）。
  - **按模式编排 `CheckStrategy`**（公共水印核验 + 当前提交模式对应策略，离线模式严禁依赖托管容器；**在线与离线模式享有相同的自动评测满分**，离线模式无法穿透全表核验的环节由 PDF 报告截图与源码包复核承接）：
    1. `WatermarkStrategy`（公共）：比对上传的 `groupNo` 专属验证消息与 `lab_groups.expected_watermarks`；结果诊断仅向学生展示命中条数/状态，**严禁回显完整预期水印答案**；
    2. `ClickHouseProbeStrategy`（在线模式）：复用唯一端点解析函数直连小组固定 `base+1` HTTP 评测口，显式启用 `readonly=1`、单 SQL `3s` 超时与结果行数/体积上限，执行管理员编写的 ClickHouse SQL 探针（查询 `system.parts` 汇总行数时须限定目标库名、表名与 `active = 1`，单独区分缺表与空表，并在阶段四先用课程真实 DDL 与只读账号核对一致后再纳入正式规则）；
    3. `OfflineCsvStrategy`（离线模式）：由管理员规则固定每个槽位的目标表名、列名、类型、必填性及上传上限（典型单次提交离线 CSV 合计 ≤ 20MB / ≤ 20 万行）；Go 流式读取 CSV，**每次评测任务独立 `sql.Open("sqlite", ":memory:")` 创建专属 `sql.DB`（`SetMaxOpenConns(1)`）并在任务结束时 `defer db.Close()`**（避免共用连接池归还 `:memory:` 连接导致跨组串数据），在事务内通过参数绑定建表导入（学生文件名、表头、单元格严禁拼入 SQL），执行管理员编写的 SQLite 适配 SQL 断言。
  - **规则规模、超时硬预算与压测口径**：依据《数据集成作业三说明文档》，单次实验典型客观评测规则为 **1 项 Kafka 水印 + 8~12 条轻量校验 SQL**（元数据表行数汇总 1~2 条 + `pri_cust_contact_info` 聚合去脏专项 3~4 条 + 其余离线表脏数据抽检 2~4 条 + 14 张交易流表分布与时间窗抽检 2 条）。两种引擎为同一计分项共享稳定 `check_id`、分值与 `AssertionEvaluator` 比较语义（明确空串/NULL、精度与集合比较），分别编写各自方言的 SQL。整次评测任务设 **`15s` 硬总预算**（单 SQL `3s` 超时；单条超时或表异常仅记该项 `FAIL` 计 0 分并继续；若 `15s` 硬预算耗尽，进行中与剩余项计 0 分并标 `TIMEOUT`，且**使用独立未取消的短 `context`（如 `2s`）写回终态**，防止拿已取消的 `ctx` 写库导致任务卡死在 `TESTING`；平台规则损坏/基础设施故障明确归为 `SYSTEM_ERROR`）。验收测量点固定为“入队提交 → Worker 领取 → 终态落库”（纯执行含水印与 CSV 导入），在线与离线分别以 **10 组并发压测，单次纯执行 ≤ 5s、P95 端到端 ≤ 15s**。前端通过轮询（`TESTING` 1s / `QUEUED` 3s）实时渲染得分明细与失败项筛选。

### 2.4 在线批阅、最高分计分规则与名册成绩导出设计

- **按最高分选取正式计分版本与截止约束（对应 `FR-05.2`, `FR-07`, `C-06`）**：
  - **默认按最高分计分**：每组每实验通过部分唯一索引 `UNIQUE (experiment_id, group_id) WHERE is_final = true` 保证唯一正式计分版本。未进入人工指定/已批阅状态前，每当小组新提交或自动评测完成，后端在小组行锁短事务内自动比较该组截止前所有提交，**取自动评测得分 `auto_score` 最高者（同分取时间最新；均未评测取最新提交）置为 `is_final = true`**，避免后续未测或低分提交覆盖此前高分记录。
  - **截止时间统一边界**：超过实验 `deadline` 后，**学生侧禁止一切新提交与手动触发评测（含 `NOT_TESTED` 记录的首次测试与重测）**；但截止前已成功入队的评测任务照常执行完成。
  - **助教手动指定、批阅防串分与快照固化**：助教可在批阅页随时查看该组历史提交列表，按需手动切换任意历史版本为正式计分版本（`POST /api/admin/submissions/{id}/set-final`）或由助教发起重测；已被助教批阅或手动指定的版本不会被后续自动评测静默覆盖。页面主区域直接通过 `pdfjs-dist` 流式渲染学生 PDF 报告（支持缩放翻页及一键下载源码包），M3 验收后已调整为桌面端左侧 PDF / 右侧常驻批阅栏，窄屏回退上下堆叠。**保存评分请求须携带页面当前看到的 `run_seq`**（服务端校验与该提交已完成 `run_seq` 一致，防止并发重测串分），保存时同步记录 `reviewed_at`、固化当时采用的客观分（`graded_auto_score`，仅记录被批阅提交自身的客观分，供核对与保底）与逐项明细及小组成员/个人系数快照（`member_snapshot`）。**轻量主客观分离**：主观分部分绑定已批阅正式版；计入最终总评的客观分在每次查询/导出时按截止前该组所有提交的最高有效客观分与 `graded_auto_score` 取较大值（`bestObjectiveScoresTx` / `pickBestObjective` 统一 SQL 与内存选优排序；纯人工实验不参与取最高），重测会覆盖该版本分数，跨版本降分时最终总评会随最高有效客观分回落。
  - **防批后调组重复归属**：保存批阅及成绩导出时按 `(experiment_id, student_id)` 核查归属；若因批后调组导致同一学生在另一组也出现已批阅归属，**直接拦截并提示助教显式指定该生归属哪一组**（不做隐式覆盖）。
  - **成绩公式与个人系数预留**：生效客观分 `effective_auto_score = max(截止前该组各版最高有效客观分, graded_auto_score)`（纯人工实验忽略前者；已批阅正式版缺少 `graded_auto_score` 等损坏数据时显式报错，不静默降级），组总分 `group_total = effective_auto_score + manual_score + bonus_score`（支持实验级 `score_cap` 封顶）。通过 `lab_group_members.default_weight` 与 `submissions.member_adjustments` 预留 `weight`（默认 `1.00`）和 `offset`（默认 `0`）：

$$
\text{个人最终得分} = \max(0,\ \text{round}(\text{group\_total} \times \text{weight} + \text{offset},\ 2))
$$

- **全班名册基准成绩导出**：导出全班成绩单（`.csv` / `.xlsx`）时，以 `course_roster`（全班学号 + 真实姓名）为左表关联学生账号、小组归属及正式计分提交（已批阅优先读取固化的 `member_snapshot`，生效客观分按成绩所属小组取最高有效分与批阅时客观分较大值），确保未注册、未入组、零提交、未测试、未批阅与已批 0 分均清晰区分并准确展示真实姓名；导出为 15 列（新增「客观分来源提交ID」「批阅时客观分」），批阅进度、学生个人成绩与导出对同一学号的生效客观分、来源提交与最终分保持一致。

---

## 三、工程目录、核心表结构与核心接口

### 3.1 项目目录结构

```txt
data-integration-platform/
├── cmd/server/main.go               # 程序入口：配置加载、依赖装配、Worker 恢复与 HTTP 启动
├── internal/
│   ├── api/                         # Gin 路由注册、Handler、JWT/RBAC 中间件、限流中间件
│   ├── model/                       # GORM 实体模型（9 张核心表）
│   ├── service/                     # 认证、组队、实验分发、提交、批阅导出业务逻辑
│   ├── envprovider/                 # EnvProvider 接口、docker_provider.go (含 Stream 网关)、static_provider.go
│   ├── judge/                       # 同步连接预检、Worker Pool、Watermark / ClickHouse / CSV-SQLite 策略
│   └── pkg/                         # 统一响应、bcrypt、文件哈希存储、Hive/Kafka TCP 探活缓存
├── web/                             # Vue 3 + TypeScript + Vite + Element Plus 前端工程
└── deploy/                          # docker-compose.yml、纯净 Ubuntu/Debian+SSH 镜像 Dockerfile、宿主机网关初始化脚本
```

### 3.2 核心数据库表结构（共 9 张）

| 表名 | 核心字段设计 | 职责与关键约束 |
| --- | --- | --- |
| `course_roster` | `id`, `student_id` (UK), `real_name`, `created_at` | 课程学生名册；管理员开课前导入，注册校验学号绑定真名，作为全班成绩导出左连接基准 |
| `users` | `id`, `student_id` (UK), `real_name`, `username`, `email`, `password_hash` (NULLABLE), `auth_source` (`LOCAL`/`NJU_SSO`), `role` (`STUDENT`/`TA`/`ADMIN`), `auth_version` (INT DEFAULT 1), `created_at` | 用户与三角色鉴权；`real_name` 源自名册不可自改；`LOCAL` 账号 `password_hash` 非空；`auth_version` 支持登出/改密/降权立即失效旧 JWT |
| `lab_hosts` | `id`, `name`, `ip`, `public_ip`, `docker_port`, `tls_cert_path`, `gateway_container`, `gateway_conf_dir`, `base_image`, `managed` (BOOL), `max_groups`, `allowed_group_range` (NULLABLE), `enabled` (BOOL), `desired_config_version`, `applied_config_version` | 登记实验宿主机（真实清单与 NAT 拓扑暂定待现场确认）；预留 `allowed_group_range` 兼容固定 NAT 分段或自由最低负载调度；`managed` 为权威开关，`enabled` 控制新调度 |
| `lab_groups` | `id`, `group_no` (UK, 1..N), `name`, `leader_id` (FK), `locked` (BOOL), `expected_watermarks` (JSONB), `created_at` | 小组主体、防乱锁定状态及各组 Kafka 水印预期答案（开放列表 DTO 严禁序列化水印字段） |
| `lab_group_members` | `id`, `group_id` (FK, IDX), `user_id` (FK, UK), `default_weight` (DEFAULT `1.00`), `joined_at` | `user_id` 唯一约束保证一人仅属一组；`group_id` 索引；预留个人默认权重 |
| `group_environments` | `id`, `group_id` (FK, UK), `host_id` (FK, IDX), `container_id`, `container_ip`, `base_port`, `port_mappings` (JSONB), `port_config_version` (INT), `ssh_user`, `ssh_password_enc`, `static_endpoint` (JSONB), `status` (`PROVISIONING`/`RUNNING`/`STOPPED`/`STATIC`), `updated_at` | 托管模式 `(host_id, container_ip)` 唯一约束；`ssh_password_enc` 与静态凭据应用层 AES-GCM 加密（密钥独立于 DB）；`port_config_version` 乐观锁防并发覆盖 |
| `experiments` | `id`, `category`, `title`, `description`, `markdown_content`, `pdf_path`, `attachment_path`, `eval_mode` (`ONLINE`/`OFFLINE`/`BOTH`), `auto_max_score`, `manual_max_score`, `score_cap` (NULLABLE), `deadline`, `test_unit_id` (NULLABLE; 阶段四补 FK), `archived` (BOOL), `created_at` | 实验元数据、双格式文档与附件路径、封顶配置与截止时间；阶段二先建可空列 `test_unit_id`，阶段四创建 `test_units` 后再建外键；已有提交的实验仅归档不硬删 |
| `test_units` | `id`, `version` (INT), `description`, `expected_tables` (JSONB), `watermark_rule` (JSONB), `online_rules` (JSONB), `offline_slots_and_rules` (JSONB), `export_script_hint`, `updated_at` | 声明式评测规则（含版本号与预检目标表名列表），发布时校验在线/离线同构 `check_id`、槽位与满分一致 |
| `submissions` | `id`, `experiment_id` (FK), `group_id` (FK), `submitter_id` (FK), `used_eval_mode`, `is_final` (BOOL), `final_manual_selected` (BOOL), `base_submission_id` (FK, NULLABLE), `changed_fields` (JSONB), `score_inherited_from_id` (FK, NULLABLE), `report_path`, `code_path`, `watermark_path`, `offline_files` (JSONB), `ch_auth_params_enc`, `test_unit_version`, `run_seq` (INT), `valid_run_seq` (INT, NULLABLE), `test_status`, `judged_at`, `auto_score`, `validation_results` (JSONB), `graded_auto_score`, `graded_run_seq`, `manual_score`, `bonus_score`, `review_comment`, `reviewer_id` (FK, NULLABLE), `reviewed_at` (NULLABLE), `member_snapshot` (JSONB), `member_adjustments` (JSONB), `created_at`, `updated_at` | 独立提交与不可覆盖文件清单；支持单表增量更新（`base_submission_id`、`changed_fields`、`score_inherited_from_id`，同卷硬链接复用未改动文件）；部分唯一索引 `(experiment_id, group_id) WHERE is_final = true`（未人工指定/批阅前默认取 `auto_score` 最高版）；`graded_run_seq` 防并发重测串分；`reviewed_at` 区分未批与 0 分；保留 `graded_auto_score` 与 `member_snapshot`；`ch_auth_params_enc` 应用层加密；建 `(experiment_id, group_id, created_at)` 与 `test_status` 索引 |

### 3.3 核心 API 分组概览

- **认证与用户**：`POST /api/auth/{register,login,logout}`、`GET /api/auth/sso/{login,callback}`、`GET/PUT /api/user/{me,profile,password}`、`GET/POST/PUT /api/admin/users/*`、`POST /api/admin/roster/import`
- **小组管理**：`GET /api/groups`、`GET /api/groups/my`、`POST /api/groups/{create,join,leave}`、`GET/POST/PUT /api/admin/groups/*`、`POST /api/admin/groups/watermarks/import`
- **实验与数据源**：`GET /api/experiments/*`、`GET /api/experiments/{id}/{pdf,attachment}`、`GET /api/datasource/status`、`POST/PUT/DELETE /api/admin/experiments/*`
- **容器与端口**：`GET /api/env/my`、`POST /api/env/{provision,start,stop,reset}`、`PUT /api/env/ports`、`GET/POST/PUT /api/admin/hosts/*`
- **预检与评测**：`POST /api/judge/ping-clickhouse`、`POST /api/experiments/{id}/submit`、`GET /api/submissions/group`、`POST /api/judge/run`、`GET /api/judge/result/{submissionId}`、`POST/PUT /api/admin/test-units/*`
- **批阅与导出**：`GET /api/admin/experiments/{id}/submissions`、`GET /api/admin/submissions/{id}/{report,code}`、`POST /api/admin/submissions/{id}/set-final`、`POST /api/admin/submissions/{id}/review`、`GET /api/admin/experiments/{id}/export-grades`

---

## 四、需求实现追踪矩阵（Requirements Traceability Matrix）

下表完整映射需求文档中的全部 **22 项功能需求（`FR`）、5 项非功能需求（`NFR`）与 8 项约束（`C`）** 在本系统中的具体落地点与交付阶段：

| 需求编号 | 需求 / 约束摘要 | 具体实现模块 / 代码路径 | 关联表、接口或机制 | 实现阶段 |
| --- | --- | --- | --- | --- |
| **FR-01.1** | 课程名册校验注册、登录/登出与 NJU 认证边界 | `internal/service/auth_service.go`<br/>`internal/api/auth_handler.go`<br/>`web/src/views/Login.vue` | `course_roster` + `users`（`real_name` 源自名册、`auth_version` 失效控制）；`POST /api/auth/{register,login,logout}`；NJU SSO 预留边界 | 阶段一 |
| **FR-01.2** | 个人资料查看与昵称/邮箱/密码修改 | `internal/service/user_service.go`<br/>`web/src/components/UserProfileDrawer.vue` | `PUT /api/user/{profile,password}`；原密码校验与密码强度检查（`real_name` 不可自改） | 阶段一 |
| **FR-01.3** | 管理员课程名册导入、用户列表与三角色管理 | `internal/api/admin_user_handler.go`<br/>`web/src/views/admin/UserManage.vue` | `POST /api/admin/roster/import`、`GET/POST/PUT /api/admin/users/*`；RBAC 中间件区分 `STUDENT`/`TA`/`ADMIN` | 阶段一 |
| **FR-02.1** | 学生自助建组（有序 `group_no`）与入组 | `internal/service/group_service.go`<br/>`web/src/views/MyGroup.vue` | `lab_groups`, `lab_group_members`；事务内分配最小可用 `group_no`；开放小组列表/按组号加入；`GET /api/groups`、`POST /api/groups/{create,join}` | 阶段一 |
| **FR-02.2** | 人数上限控制、未锁可退与开通/提交后自动锁定 | `internal/service/group_service.go`<br/>`internal/service/env_service.go` | `lab_groups.locked` 标志；开通容器或首次提交自动置 `true`；`POST /api/groups/leave` 校验拦截 | 阶段一（锁定联动在阶段三/四） |
| **FR-02.3** | 助教强制编组/调人/锁定与解锁/导入 Kafka 水印 | `internal/api/admin_group_handler.go`<br/>`web/src/views/admin/GroupManage.vue` | `lab_groups.expected_watermarks`；`POST /api/admin/groups/watermarks/import` 与成员调度接口 | 阶段一 |
| **FR-03.1** | 分阶段实验增删改、评测模式与分值/截止配置 | `internal/service/experiment_service.go`<br/>`web/src/views/admin/ExperimentManage.vue` | `experiments` 表；`POST/PUT/DELETE /api/admin/experiments/*` | 阶段二 |
| **FR-03.2** | Markdown（高亮+复制）+ PDF 文档与附件包分发 | `internal/pkg/filestore.go`<br/>`web/src/views/ExperimentDetail.vue` | `marked + shiki`、`pdfjs-dist`；`/data/files/experiments/` 哈希存储与流式下载接口 | 阶段二 |
| **FR-03.3** | 远程 Hive/Kafka 30s 定时探活与组参数渲染 | `internal/pkg/datasource_probe.go`<br/>`web/src/components/DataSourceCard.vue` | 后台 30s 定时 TCP 拨号探测 `192.168.0.216:{10000,9092}`；`GET /api/datasource/status` | 阶段二 |
| **FR-04.1** | 多宿主机登记启停与 `managed` 托管开关 | `internal/api/admin_host_handler.go`<br/>`web/src/views/admin/HostManage.vue` | `lab_hosts` 表（含 `managed`, `tls_cert_path`, `max_groups`）；`GET/POST/PUT /api/admin/hosts/*` | 阶段三 |
| **FR-04.2** | 一键创建纯净 SSH 容器、启停与保数据重置 | `internal/envprovider/docker_provider.go`<br/>`deploy/images/lab-base/Dockerfile` | 两段式 DB 预占 + 事务外 Docker 建容器；`192.168.241.{g}` 固定 IP；首次随机密码（应用层加密）；按 `env_id` 挂载 `/workspace` 与 `/opt/packages:ro`；`POST /api/env/{provision,start,stop,reset}` | 阶段三 |
| **FR-04.3** | 确定性 20 端口池（3 锁定 + 17 网页端热配置） | `internal/envprovider/stream_gateway.go`<br/>`web/src/components/PortMappingTable.vue` | `group_environments.port_mappings` + 版本乐观锁；`PUT /api/env/ports` 校验锁定与范围 + 宿主机串行 4 步发布（先写 `desired` → `CopyToContainer` + `nginx -t` → 原子切换 `reload` + 版本常量探活 → 写 `applied`）；页面展示 `0.0.0.0` 提示 | 阶段三 |
| **FR-04.4** | `managed=false` 静态信息分发无感回退 | `internal/envprovider/static_provider.go`<br/>`web/src/views/MyEnv.vue` | `lab_hosts.managed` 权威开关路由；前端只读展示静态 IP/端口/密码，后端同步返回 `403` 拒绝启停/重置/改端口 | 阶段三 |
| **FR-05.1** | ClickHouse 评测连接测试模式（预检） | `internal/judge/ch_ping.go`<br/>`web/src/components/ChPingButton.vue` | `POST /api/judge/ping-clickhouse`（整次 3s 超时+限流、禁重定向/代理）；复用唯一端点解析，依次校验连通、`SELECT version()`、参数化 `system.tables` 比对；容器控制台与提交弹窗双入口 | 阶段四 |
| **FR-05.2** | 小组级在线直连 / 离线 CSV 双模实验提交 | `internal/service/submission_service.go`<br/>`web/src/components/SubmitDialog.vue` | `submissions` 表；在线免填 IP/端口并加密凭据；离线支持未开容器组提交，动态渲染 CSV 槽位与导出命令；临时落盘原子发布与进度条 | 阶段四 |
| **FR-06.1** | `TestUnit` 声明式评测规则 JSON 管理 | `internal/api/admin_testunit_handler.go`<br/>`web/src/components/TestUnitEditor.vue` | `test_units` 表（含 `version`、`expected_tables`、`watermark_rule`、`online_rules`、`offline_slots_and_rules`）；发布时校验规则完整性 | 阶段四 |
| **FR-06.2** | 异步状态机、并发防重与重测机制 | `internal/judge/worker_pool.go` | DB 条件更新入队/领取（`run_seq`）+ `chan` 唤醒 Worker Pool；`NOT_TESTED -> QUEUED -> TESTING -> 终态`；`409 Conflict` 防重与启动前状态恢复 | 阶段四 |
| **FR-06.3** | Kafka 水印、ClickHouse SQL、离线 CSV 三策略 | `internal/judge/{watermark,ch_probe,csv_sqlite}.go` | 公共水印（诊断不泄完整答案）+ 按模式择一执行 `ClickHouseProbeStrategy`（`readonly=1`）或 `OfflineCsvStrategy`（每任务独立 `sql.DB` 隔离 `:memory:` SQLite 参数化导入） | 阶段四 |
| **FR-06.4** | 前端状态轮询与逐项诊断明细展示 | `web/src/composables/usePolling.ts`<br/>`web/src/components/JudgeResultModal.vue` | `TESTING` 1s / `QUEUED` 3s 轮询；展示总分、通过/失败数、仅看失败项筛选与诊断原因 | 阶段四 |
| **FR-07.1** | 助教查看全班各组实验进度与筛选 | `internal/api/admin_review_handler.go`<br/>`web/src/views/admin/SubmissionProgress.vue` | `GET /api/admin/experiments/{id}/submissions`；按提交/批阅状态筛选 | 阶段五 |
| **FR-07.2** | 在线预览 PDF 报告、最高分计分、下载源码与打分 | `web/src/views/admin/SubmissionReview.vue`<br/>`internal/api/admin_review_handler.go` | `GET /api/admin/submissions/{id}/{report,code}`、`POST /api/admin/submissions/{id}/{set-final,review}`；默认按最高分选正式版，保存评分校验 `run_seq` 并固化 `graded_auto_score` 与 `member_snapshot`，拦截同生双归属 | 阶段五 |
| **FR-07.3** | 主客观合分、个人系数微调与名册基准成绩导出 | `internal/service/grade_export_service.go` | 以 `course_roster` 为左表关联计分提交与 `member_snapshot`/`member_adjustments`；`GET /api/admin/experiments/{id}/export-grades`（CSV/XLSX 区分未注册/未交/未测/未批/0 分） | 阶段五 |
| **NFR-01** | 性能与响应（150 并发、P95 ≤ 500ms、预检 ≤ 3s、评测 ≤ 15s、建容器 ≤ 30s、热改端口 ≤ 3s） | 全链路数据库连接池 + `context.WithTimeout` + Nginx Stream 热重载 | GORM 连接池；探活 30s 缓存；预检总预算 `3s`；单 SQL `3s`/整次任务 `15s` 硬预算，10 组并发下 P95 ≤ 15s（纯执行 ≤ 5s）；Worker Pool 默认 6 并发；`nginx -s reload` 热生效 | 阶段二~四 |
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
| **总计** | **约 82 个文件** | **约 8,900 ~ 11,300 行** | 单人功能开发初估约 **3 ~ 4 周**（实机网络联调、课程评分样例制作与故障恢复验收需单独核时，按下方 5 个阶段逐段交付验收） |

---

## 六、分阶段实现规划与验收标准

### 阶段一：工程脚手架、双轨认证与实验小组管理

- **本阶段覆盖需求**：`FR-01.1`、`FR-01.2`、`FR-01.3`、`FR-02.1`、`FR-02.2`（建组/入组/上限/未锁退组）、`FR-02.3`；约束与非功能：`C-01`、`C-05`、`NFR-02`（bcrypt 与 JWT/RBAC）、`NFR-05`（基础 Compose 编排）。
- **具体实现步骤与改动点**：
  1. 初始化 Go 后端工程、PostgreSQL 连接与 `course_roster`、`users`、`lab_groups`、`lab_group_members` 表迁移，提供空库一次性引导首个 `ADMIN` 账号的初始化入口；配置 `deploy/docker-compose.yml` 基础环境。
  2. 实现课程名册幂等批量导入（`POST /api/admin/roster/import`，重复导入以名册为准并同步已绑定账号 `real_name`）与 `AuthProvider` 接口：学生注册校验“学号 + 真实姓名”双字段匹配名册并绑定不可自改的 `real_name`，完成登录/登出/修改资料及 `auth_version` 令牌失效机制，预留默认关闭的 NJU SSO 接入边界；实现 JWT 解析与 `STUDENT`/`TA`/`ADMIN` 角色鉴权中间件。
  3. 实现学生自助建组（短事务锁串行分配最小可用 `group_no` 并同步写组长成员）、开放小组列表 DTO（脱敏水印字段）与按组号/列表入组（行锁校验上限与锁定态）、未锁定状态退出/组长顺位交接/解散空组；实现助教后台查看全班小组、强制编组/调人、锁定/解锁及批量导入各组 `expected_watermarks`。
  4. 初始化 Vue 3 + TypeScript + Element Plus 前端工程，完成登录页、顶部导航、个人资料抽屉、“我的小组”页面及管理员“用户与名册管理”、“小组管理”页面。
- **明确验收条件**：
  - 空库可引导创建首个 `ADMIN` 并批量导入全班名册；同一学号重复导入更正姓名能同步至已绑定账号；学号或姓名与名册不匹配时注册被拦截，已注册学生无法自行篡改真实姓名；登出、改密或被管理员降权后旧 JWT 立即被拒；`TA` 可调组但无权授予/修改用户角色；`ADMIN` 可创建用户、重置异常账号密码并调整角色。
  - 并发建组获得互不重复的有序 `group_no`；两人同时抢占小组最后一个名额仅一人成功；超出人数上限、小组已锁定或已入组学生重复加组均被拦截；组长退组后自动顺位交接或空组解散；开放小组列表响应不含水印答案；助教可强制调整成员并批量导入各组 Kafka 水印预期集。

### 阶段二：实验内容分发（MD + PDF 双格式）与数据源探活看板

- **本阶段覆盖需求**：`FR-03.1`、`FR-03.2`、`FR-03.3`；约束与非功能：`C-07`（内网数据源地址）、`NFR-01`（常规查询 P95 ≤ 500ms）、`NFR-05`（主流桌面浏览器兼容）。
- **具体实现步骤与改动点**：
  1. 迁移 `experiments` 表（**阶段二仅建可空整数列 `test_unit_id`、不建外键约束**，避免 GORM AutoMigrate 提前建表；外键延至阶段四创建 `test_units` 后添加）；实现 `/data/files/experiments/` 哈希命名本地文件存储及受鉴权控制的流式/分段下载读取能力（供阶段五批阅复用）。
  2. 实现管理员实验 CRUD（支持 Markdown 正文、PDF 上传、附件包 ZIP 上传、评测模式、封顶分与截止时间配置；阶段二删除实验路径不直接查询尚不存在的 `submissions` 表，阶段四接入提交后再启用“已有提交仅归档不硬删”）及学生端实验列表/详情查询接口。
  3. 实现后台每 30 秒定时 TCP 探活协程，检测 `192.168.0.216:10000`（Hive）与 `192.168.0.216:9092`（Kafka）状态并缓存，暴露 `GET /api/datasource/status`。
  4. 前端集成 `marked + shiki`（安全渲染防 XSS、代码块一键复制）与 `pdfjs-dist`（PDF 分段在线预览），在实验详情页展示数据源实时在线状态卡片，并自动渲染当前学生所属小组的专属 Kafka 参数（如 `group_student_01`）。
- **明确验收条件**：
  - 从空库可独立迁移至阶段二并正常执行实验增删与文档发布；未绑定 `TestUnit` 时管理员即可发布《数据集成作业三》Markdown/PDF 与附件包，学生端代码高亮正确且支持一键复制，PDF 预览清晰，附件 ZIP 下载完整。
  - 详情页准确反映远程 Hive/Kafka 当前在线/离线状态并自动带出当前学生小组的专属 `group_student_{group_no}`；在约定负载下实测常规查询接口 P95 响应 ≤ 500ms。

### 阶段三：SSH 容器自动托管、网页端动态端口映射与静态回退

- **本阶段覆盖需求**：`FR-04.1`、`FR-04.2`、`FR-04.3`、`FR-04.4`、`FR-02.2`（开通容器自动锁定小组）；约束与非功能：`C-02`、`C-03`、`C-07`（校内源与只读包卷）、`C-08`、`NFR-01`（开通 ≤ 30s、热改端口 ≤ 3s）、`NFR-02`（容器隔离/防越权改端口）、`NFR-03`（资源硬限额、持久化、静态降级）、`NFR-04`（`EnvProvider` 抽象）。
- **具体实现步骤与改动点**：
  1. **【编码前置】单台真实宿主机可行性验证**：在 1 台实际实验宿主机上准备离线基础镜像与固定版本 `nginx:alpine` 镜像，实测校园网 NAT 路由、`lab_net` 子网无冲突、Nginx Stream 模块热重载、磁盘容量核算，以及从学生容器内实测读一张远程 Hive 表与消费一条远程 Kafka 记录。
  2. 编写纯净 Ubuntu 22.04/Debian + SSH 基础镜像 `Dockerfile`（预设南大镜像源 `mirrors.nju.edu.cn`、首次初始化写随机密码防重启覆盖）及宿主机 `lab_net`（`enable_icc=false`）+ 单实例 `nginx:alpine` Stream 网关初始化与防火墙规则脚本。
  3. 迁移 `lab_hosts` 与 `group_environments` 表；实现 `EnvProvider` 接口下的 `DockerManagedProvider`（两段式 DB 预占 `PROVISIONING` 且锁 `lab_hosts` 复查容量 + 事务外 Docker 建容器 + 启动/重试收敛残留 `PROVISIONING`、应用层加密存储 `ssh_password_enc`、按 `env_id` 挂载 `/workspace` 与 `/opt/packages:ro`、按宿主机串行的 4 步 `DB 写 desired -> CopyToContainer + nginx -t -> 原子切换 reload + 版本常量探活 -> 写 applied` 热发布闭环）与 `StaticManualProvider` 回退实现。
  4. 开发宿主机管理接口、容器生命周期接口（开通成功后置 `lab_groups.locked = true`）及 `PUT /api/env/ports`（携带版本号乐观锁 + 强校验禁止篡改锁定槽位 `base+0~2` 及越界端口；`managed=false` 时后端同步返回 `403` 拒绝所有变更请求）。
  5. 前端实现“本组容器控制台”（展示 SSH 一键命令、启停/重置按钮、17 个自配槽位的动态端口映射表及 `0.0.0.0` 监听提示；静态模式自动切为只读展示）及管理员“宿主机与容器总览”页。
- **明确验收条件**：
  - 托管模式下，从学生实际网络 30 秒内完成纯净容器开通并通过 `base+0` SSH 登录；两组并发争抢宿主机最后 1 个名额仅一组成功；模拟“容器已建、网关未发布时进程退出”重启后能按 `env_id` 正确收敛；学生容器间及容器到宿主机管理面/跨组入口均不可达；容器重启后系统盘软件与自改密码不丢失，重置系统后恢复初始空白且 `/workspace` 数据保留。
  - 同宿主机两组并发保存端口映射，3 秒内新连接按新规则转发且已有 SSH 会话不断线；故意构造非法配置或目标宿主机端口被占时，网关不中断其他组服务且接口返回明确报错并回滚；模拟“reload 成功后、写回 `applied` 前终止后端”，重启对账后页面展示与实际转发一致；尝试删改 `base+0~2` 锁定端口或填写组外端口被后端拦截。
  - 将宿主机切为 `managed = false` 并录入静态信息后，学生端只读展示静态连接信息，直接调用启停/重置/改端口 API 均被后端拒绝。

### 阶段四：评测连接预检、双模提交与异步自动评测

- **本阶段覆盖需求**：`FR-05.1`、`FR-05.2`、`FR-06.1`、`FR-06.2`、`FR-06.3`、`FR-06.4`、`FR-02.2`（提交自动锁定小组）；约束与非功能：`C-02`（零消息队列）、`C-04`、`NFR-01`（预检 ≤ 3s、单次评测 ≤ 15s、150 并发支撑）、`NFR-02`（固定端口防 SSRF、`READONLY=1`、文件归属校验）、`NFR-03`（启动恢复队列、单 SQL 失败隔离）、`NFR-04`（`CheckStrategy` 策略化）。
- **具体实现步骤与改动点**：
  1. 迁移 `test_units` 与 `submissions` 表（含 `is_final` 部分唯一索引）并为 `experiments.test_unit_id` 添加外键约束；用课程真实 DDL 与只读账号核对 `system.parts` 与离线导出数据口径一致，配置双模评分样例（1 项水印 + 8~12 条 SQL，在线/离线同满分，离线 CSV 总计 ≤ 20MB / ≤ 20 万行），开发测试单元 JSON 规则管理接口（发布校验 `check_id`、槽位与满分一致）。
  2. 实现 `POST /api/judge/ping-clickhouse` 同步连接预检接口（整次请求共享 `3s` 超时 + `3s` 限流，复用唯一端点解析函数、禁重定向与代理），依次校验固定 `base+1` HTTP 连通、`SELECT version()` 与参数化 `system.tables` 表名比对。
  3. 实现小组双模提交接口（截止时间后学生侧禁止新提交及任何手动触发评测含首次测试/重测，截止前已入队任务照常跑完；在线免填 IP/端口并加密存储 `ch_auth_params_enc`，离线模式支持未开通托管容器的小组提交并校验 `.csv` 槽位与临时落盘原子发布；提交即确保 `lab_groups.locked = true`）。
  4. 实现 `internal/judge`：DB 条件更新入队并绑定不可变 `test_unit_version`（`run_seq` 防重与 `409 Conflict`）、`chan` 唤醒后 Worker 循环领取直至队空、启动接流量前恢复遗留 `TESTING`/`QUEUED` 任务、整次任务 `15s` 硬预算（耗尽时用独立短 `context` 写回终态，剩余项计 0 分标 `TIMEOUT`）与单 SQL `3s` 超时、评测完成后未人工指定/批阅前自动按 `auto_score` 最高分更新 `is_final = true`、按模式编排 `WatermarkStrategy`（诊断不泄完整答案）+ `ClickHouseProbeStrategy`（`readonly=1`）或 `OfflineCsvStrategy`（**每任务独立创建并关闭 `sql.DB` 隔离 `:memory:` SQLite**）。
  5. 前端在**容器控制台**与**在线提交弹窗**两个入口均集成“测试评测连接”按钮，实现带进度条的双模提交弹窗、小组提交记录页及 `usePolling` 自动轮询评测明细弹窗（支持“仅看失败项”筛选）。
- **明确验收条件**：
  - **连接预检**：容器控制台与提交弹窗两处入口均可不上传文件直接测试，整次请求 ≤ 3 秒，准确报告失败阶段或“已匹配 X/Y 张目标表及缺失表名”，且数据库零提交记录。
  - **在线/离线双模评测**：完全未开通托管容器的小组可正常完成离线提交并触发锁组；两组连续上传同名表不同数据的离线 CSV 互不串数据；两模式对同一课程样本产出一致的逐项判定与相同满分；多次提交评测后自动选中最高分版本为 `is_final`，超期后学生触发首次测试与重测均被拦截；单条 SQL 超时不中断其余项，总预算 `15s` 耗尽后任务确定落库终态不卡 `TESTING`，平台故障（`SYSTEM_ERROR`）与有效作业 0 分明确区分；模拟“入队后重启”与“执行中途重启”均能确定恢复；并发重复点击返回 `409`；在线、离线分别以 10 组并发压测典型作业三规则，验证单次纯执行 ≤ 5s、P95 端到端 ≤ 15s。

### 阶段五：助教在线批阅、主客观合分与成绩导出

- **本阶段覆盖需求**：`FR-07.1`、`FR-07.2`、`FR-07.3`；约束与非功能：`C-06`（默认统一总分 + 个人系数预留）、`NFR-02`（报告与源码下载鉴权）、`NFR-04`（个人系数零迁表扩展）、`NFR-05`（完整 Docker Compose 一键部署交付）。
- **具体实现步骤与改动点**：
  1. 开发管理端实验进度列表接口（从全量小组出发查询，支持筛出零提交/待批阅小组）、受角色与归属鉴权保护的报告 PDF 分段流式接口与源码 ZIP 下载接口。
  2. 开发计分版本切换接口 `POST /api/admin/submissions/{id}/set-final`、评分保存接口 `POST /api/admin/submissions/{id}/review`（校验页面传入的 `run_seq` 防并发重测串分，记录 `reviewed_at` 区分未批阅与 0 分，固化 `graded_auto_score`、`graded_run_seq` 与 `member_snapshot`，按 `(experiment_id, student_id)` 拦截同生跨组重复归属交由助教显式指定，支持封顶配置与 `member_adjustments` 个人 `weight`/`offset`）与全班成绩单导出接口 `GET /api/admin/experiments/{id}/export-grades`（以 `course_roster` 为左表关联，支持 `.csv` / `.xlsx`，区分未注册、未入组、零提交、未测、未批与 0 分）。
  3. 前端实现“实验提交情况总览”页与全宽 PDF 在线批阅页（主区域由 `pdfjs-dist` 翻页缩放阅读报告，顶部/底部打分栏支持切换正式计分版本、查看自动得分、录入评分与备注并支持下载源码；学生端同步展示最终总分与助教评语）。
  4. 完善中心服务 `deploy/docker-compose.yml` 与 Nginx 生产反向代理配置，并独立整理 5 台宿主机初始化清单，完成端到端集成联调及一次数据库与文件卷配套备份恢复验证。
- **明确验收条件**：
  - 助教在浏览器内即可完成全班 PDF 报告阅读、按需切换计分版本、源码复核与打分，学生端实时看到总评成绩与评语；批阅保存与并发重测同时发生时因 `run_seq` 校验拒绝盲目串分；非本组普通学生越权请求他人报告或源码链接返回 `403`。
  - 使用涵盖“未注册、未入组、零提交、已批零分、多版本最高分选取、批后调组且两组先后批阅冲突拦截”的测试名册逐人核对导出成绩单，确认学号、真实姓名、组号、各项分值与状态准确无误。
  - 中心服务从空环境通过单份 `docker-compose.yml` 一键拉起，配合按清单初始化的实验宿主机走通 UC-01 ~ UC-06 全部主链路，并验证一次数据库与本地文件卷配套恢复成功。

---

## 七、编码前暂定项（待现场确认）

以下 1 项依赖机房现场网络核实，**暂定保留灵活适配能力**（`lab_hosts` 已预留可空 `allowed_group_range` 字段），待现场确认后于阶段三编码前落定：

1. **【已落定】实验宿主机真实 IP 清单与校园网拓扑**：
   - 已核实现网由 4 台实验宿主机（`ECS-DI-A~D`，各 16C/64G，每台 13 组 × 4C/4096MiB，共 52 席）+ 1 台中心机（兼数据源机）组成，采用模式 A（各宿主机独立校园网 IP 并放行 `20020–25019`，自由最低负载调度，保留 `allowed_group_range` 扩展能力）；
   - 已确认改用 `192.168.240.0/22` 容器网桥子网，避开校内网段冲突（详见 [guides/deployment.md](guides/deployment.md)）。
