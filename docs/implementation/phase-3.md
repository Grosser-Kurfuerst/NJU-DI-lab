# 阶段三详细实现方案（M2：纯净 SSH 容器托管、四层热端口映射与静态回退）

| 文档属性 | 内容 |
| --- | --- |
| **文档版本** | v1.3（依据编码前评审补齐故障恢复状态机、静态切换契约、接线清单与容量口径） |
| **所属里程碑** | M2（独立实施系统设计中的阶段三，按方案 B 推进） |
| **设计依据** | [需求文档（v1.2）](../requirements.md) · [系统设计文档（v2.3）](../system-design.md) · [阶段一、二实现方案（v1.2）](phase-1-2.md) |
| **适用范围** | 编码前可直接据以开发宿主机初始化、基础镜像、Docker mTLS 托管、Nginx Stream 热发布闭环、静态回退与容器控制台 |

---

## 一、实施范围、前置门槛与边界

### 1.1 本里程碑覆盖需求
- **功能需求**：`FR-04.1`、`FR-04.2`、`FR-04.3`、`FR-04.4`、`FR-02.2`（开通容器自动锁组，并接入历史组防解锁/防删空组保护）。
- **约束与非功能**：`C-02`（宿主机免自定义 Agent）、`C-03`（纯净基础镜像）、`C-07`（无公网校内源 + `/opt/packages:ro` + `sshd` 允许 `ssh -R`）、`C-08`（每组 20 连续端口段）、`NFR-01`（开通 ≤ 30s、热改端口 ≤ 3s）、`NFR-02`（非特权、`enable_icc=false`、Docker mTLS、防越权改端口、敏感凭据加密）、`NFR-03`（CPU/RAM 硬限额、持久化、崩溃对账、静态降级）、`NFR-04`（`EnvProvider` 抽象）。

### 1.2 编码前置门槛与 M2-0 现场落定参数
1. **已落定的机房现场拓扑与系统参数**（2026-12-03 实测确认，替代原 [系统设计文档第七节](../system-design.md#L332-L341) 暂定项）：
   - **宿主机与中心机清单（4 台实验宿主机 + 1 台平台中心机，全部拥有 `root` 权限，位于同一 `192.168.0.0/24` VPC 内网）**：
     | 角色 | 主机名 | VPC 内网 IP (`ip`) | 校园网入口 IP (`public_ip`) | 硬件与系统规格 |
     | --- | --- | --- | --- | --- |
     | 学生宿主机 | `ECS-DI-A` | `192.168.0.211` | `10.60.254.43` | BigCloud Euler 21.10 LTS · 16C / 62GiB（Swap 0B）/ 1TB 单盘 `/` · Docker 24.0.6 |
     | 学生宿主机 | `ECS-DI-B` | `192.168.0.212` | `10.60.254.39` | 同上 |
     | 学生宿主机 | `ECS-DI-C` | `192.168.0.213` | `10.60.254.38` | 同上 |
     | 学生宿主机 | `ECS-DI-D` | `192.168.0.214` | `10.60.254.41` | 同上 |
     | 平台中心机 | 中心平台 | `192.168.0.x`（部署时核对） | `10.60.254.44` | 16C / 32GiB（与 4 台宿主机走 `192.168.0.0/24` 内网直连 `:2376` 与 ClickHouse） |
   - **外层 NAT 模式与端口放行**：确认为 **模式 A**（每台宿主机拥有独立校园网入口 IP，安全组放行 `20020~21500` TCP；后端按最低负载自由跨机调度，`lab_hosts.allowed_group_range` 保留可空扩展）；为保证可调度组号严格落在已放行端口段内，后端通过环境变量 `MAX_MANAGED_GROUP_NO`（默认 `70`，对应 `20020~21419`，完整落在 `20020~21500` 内；上限允许调至 `250` 配合安全组放行至 `25019`）统一约束；
   - **容器隔离网段**：为彻底避开校园网常用 `172.16.0.0/12`、`10.0.0.0/8` 与 VPC `192.168.0.0/24`，统一采用 **`192.168.240.0/22`**（网桥网关 `192.168.240.1`，第 `g` 组容器静态 IP 为 `192.168.241.{g}`，`enable_icc=false`）；
   - **防火墙后端与持久化**：实测为 `iptables v1.8.5 (legacy)`（`firewalld`/`ufw`/`nftables` 均 `inactive`），采用 `iptables` 规则 + `systemd` oneshot 服务 `lab-firewall.service`（`After=docker.service`）实现重启持久化；上线部署时必须填入平台中心机 `10.60.254.44` 实测 `192.168.0.x` 内网 IP 作为 `:2376` 白名单真值；
   - **软件源、离线包与联网兜底**：宿主机无公网且默认 DNS 不可达，但实测按 IP 直通南大镜像站（`http://210.28.130.3/ubuntu/` + `Host: mirrors.nju.edu.cn` 返回 `200 OK`）。容器创建时默认注入 `ExtraHosts: ["mirrors.nju.edu.cn:210.28.130.3"]`，同时保留宿主机 `/data/public_pkgs:/opt/packages:ro` 只读挂载（预置 JDK/Spark/Flink/ClickHouse 等离线包）以及 `sshd` 的 `AllowTcpForwarding yes`（`ssh -R` 兜底）；
   - **50 组容量与无 Swap 防 OOM 口径**：清理 4 台宿主机上学期遗留容器与 Java 进程后满血可用；单机默认 `max_groups = 13`（4 台合计 **52 个托管名额**，完整覆盖 `NFR-01` 要求的 50 组并保留 2 组冗余）、单组默认 `cpu_limit_cores = 4` / `memory_limit_mb = 4096`（单机满载 13 × 4 GiB = `52 GiB < 62 GiB`，为宿主机内核与网关留出 ~10 GiB 余量，零超卖 OOM 风险；若教学实测需提高单组内存至 `5~6 GiB`，则通过后台调整配额并配合宿主机开启 Swap 或由部分小组走静态/本地模式分流）。
2. **单台真实宿主机上线前可行性验证（M2 代码测试通过后执行，留存可复现记录以复制到其余 3 台）**：
   - 清理宿主机历史遗留容器与进程；配置 Docker daemon mTLS 监听（`:2376`、`tlsverify=true`），验证后端客户端证书私钥挂载与服务端证书校验；
   - 在有网机预构建并用 `docker save`/`docker load` 离线导入 `lab-base:ubuntu2204-v1` 与 `nginx:1.27-alpine`（确认内置 `ngx_stream_module`、软链原子替换 `ln -sfn && mv -Tf`、Docker Exec 退出码、首次 `v0 → v1` 切换与真实新连接转发）；
   - 验证 `init_host.sh` 生成的 `iptables-legacy` 规则（`INPUT`/`DOCKER-USER`）及 `lab-firewall.service` 重启持久化；
   - 验证从学生网络 SSH 长连接登录、同机与跨机容器隔离、容器内通过 `mirrors.nju.edu.cn`（`210.28.130.3`）正常 `apt update`、Spark 读 1 张远程 Hive 表（`192.168.0.216:10000`）及开课前启动后的远程 Kafka 消费（`192.168.0.216:9092`，确认 broker 广告地址可达）。

---

## 二、新增依赖与工程目录增量清单

### 2.1 新增 Go 依赖
- `github.com/docker/docker/client`、`github.com/docker/docker/api/types`、`github.com/docker/docker/api/types/container`、`github.com/docker/docker/api/types/network`（Docker Engine mTLS SDK）
- Go 标准库 `crypto/aes`、`crypto/cipher`、`crypto/rand`、`archive/tar`（应用层 AES-256-GCM 凭据加密与 `CopyToContainer` 打包）

### 2.2 新增/改动文件清单

```txt
njudilab/
├── cmd/server/
│   └── main.go                              # 注入 EnvGroupProtector、执行启动崩溃收敛与非阻塞网关对账、装配 M2 路由
├── migrations/
│   └── 0003_phase3_environments.sql         # lab_hosts, group_environments 及唯一/部分唯一索引
├── internal/
│   ├── config/config.go                     # 新增 CREDENTIAL_ENC_KEY、DOCKER_TLS_TIMEOUT、MAX_MANAGED_GROUP_NO 等配置
│   ├── model/environment.go                 # LabHost, GroupEnvironment 实体（显式 TableName()）
│   ├── pkg/crypto/aesgcm.go                 # AES-256-GCM 加解密（供阶段三 SSH 密码与阶段四 CK 凭据复用）
│   ├── envprovider/
│   │   ├── provider.go                      # EnvProvider 接口、PortMapping DTO、Endpoint 解析器接口
│   │   ├── docker_client.go                 # 按宿主机缓存/构建 mTLS Docker Client（强校验服务端证书）
│   │   ├── stream_gateway.go                # 宿主机串行互斥锁 + 4 步 Nginx Stream 热发布、先落库回滚与非阻塞对账
│   │   ├── docker_provider.go               # 按组互斥两段式开通、启停、RESETTING 保数据重置、启动收敛
│   │   ├── static_provider.go               # managed=false 静态信息只读返回（独立 static_override）与 403 写拦截
│   │   └── factory.go                       # 按 lab_hosts.managed 路由 Provider + 唯一 ClickHouse 端点解析函数
│   ├── service/
│   │   ├── env_service.go                   # 学生端环境查询/开通/启停/重置/改端口与权限校验
│   │   ├── admin_host_service.go            # 宿主机 CRUD、健康检查、静态组覆盖录入与容器总览
│   │   └── group_service.go                 # 接入 EnvGroupProtector：PROVISIONING 冻结与历史组防解锁/防删
│   └── api/
│       ├── router.go                        # 按端点精确注册 /api/env/* 与 /api/admin/hosts/* RBAC
│       ├── env_handler.go                   # 学生端容器与动态端口接口
│       └── admin_host_handler.go            # 管理员宿主机与静态环境配置接口
├── web/src/
│   ├── router/index.ts                      # 注册 /my-env 与 /admin/hosts 路由与角色守卫
│   ├── layouts/MainLayout.vue               # 导航栏挂载「我的环境」与仅 ADMIN 可见的「宿主机管理」入口
│   ├── api/env.ts                           # 环境与宿主机 API 客户端
│   ├── components/PortMappingTable.vue      # 3 锁定只读槽位 + 17 自配槽位热配置表（含 0.0.0.0 提示）
│   └── views/
│       ├── MyEnv.vue                        # 本组容器控制台（区分未分配/托管/静态只读及未确认回滚告警）
│       └── admin/HostManage.vue             # 宿主机托管开关、容量/版本状态、静态覆盖录入与手动对账
└── deploy/
    ├── docker-compose.yml                   # 后端注入 CREDENTIAL_ENC_KEY/DOCKER_TLS_TIMEOUT/MAX_MANAGED_GROUP_NO 并只读挂载 mTLS 证书卷
    ├── images/lab-base/
    │   ├── Dockerfile                       # 纯净 Ubuntu 22.04 + 校内源 + openssh-server + 清理构建期 host key
    │   └── entrypoint.sh                    # 按需生成唯一 SSH host key + 前台运行 sshd（不读明文密码 env）
    └── host-init/
        ├── init_host.sh                     # 初始化 lab_net、current->releases/v0 软链、iptables-legacy + systemd 服务与 nginx:1.27-alpine
        └── base_nginx.conf                  # 网关主配置（与候选校验共用相同 stream/http 上下文与模块加载）
```

---

## 三、数据库迁移（`migrations/0003_phase3_environments.sql`）

```sql
CREATE TABLE lab_hosts (
    id                     BIGSERIAL PRIMARY KEY,
    name                   VARCHAR(64) NOT NULL UNIQUE,
    ip                     VARCHAR(64) NOT NULL,                  -- 后端内网通信 IP（连 Docker :2376 与 CK 评测口）
    public_ip              VARCHAR(64) NOT NULL,                  -- 学生端实际访问入口 IP（校园网/NAT 入口）
    docker_port            INT NOT NULL DEFAULT 2376 CHECK (docker_port BETWEEN 1 AND 65535),
    tls_cert_dir           VARCHAR(255) NOT NULL DEFAULT '',      -- 后端容器内挂载的 ca.pem/cert.pem/key.pem 目录
    gateway_container      VARCHAR(64) NOT NULL DEFAULT 'lab-stream-gateway',
    gateway_conf_dir       VARCHAR(255) NOT NULL DEFAULT '/etc/nginx/gateway',
    base_image             VARCHAR(128) NOT NULL DEFAULT 'lab-base:ubuntu2204-v1',
    managed                BOOLEAN NOT NULL DEFAULT TRUE,         -- 唯一权威开关：TRUE=Docker 自动托管，FALSE=静态回退
    max_groups             INT NOT NULL DEFAULT 13 CHECK (max_groups > 0),
    allowed_group_range    VARCHAR(64),                           -- 可空；如 '1-10' 或 '1-5,11-15'，用于 NAT 模式 B 约束（现场为模式 A，默认留空）
    cpu_limit_cores        INT NOT NULL DEFAULT 4 CHECK (cpu_limit_cores > 0),
    memory_limit_mb        INT NOT NULL DEFAULT 4096 CHECK (memory_limit_mb >= 512),
    enabled                BOOLEAN NOT NULL DEFAULT TRUE,         -- FALSE 仅停止新调度，不影响已有容器
    desired_config_version INT NOT NULL DEFAULT 0 CHECK (desired_config_version >= 0), -- 严格单调递增，永不回退复用
    applied_config_version INT NOT NULL DEFAULT 0 CHECK (applied_config_version >= 0),
    last_applied_snapshot  JSONB NOT NULL DEFAULT '{}'::jsonb,    -- 上次已确认生效的整机映射快照（供故障回滚与对账）
    created_at             TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    -- 规范化管理端点唯一约束，防同一物理 Docker 节点被重复登记导致两把互斥锁互踩
    UNIQUE (ip, docker_port)
);

CREATE TABLE group_environments (
    id                  BIGSERIAL PRIMARY KEY,
    group_id            BIGINT NOT NULL UNIQUE REFERENCES lab_groups(id) ON DELETE RESTRICT,
    host_id             BIGINT NOT NULL REFERENCES lab_hosts(id) ON DELETE RESTRICT,
    container_id        VARCHAR(128) NOT NULL DEFAULT '',
    container_name      VARCHAR(128) NOT NULL DEFAULT '',
    container_ip        VARCHAR(32) NOT NULL DEFAULT '',          -- 托管模式为 192.168.241.{group_no}
    base_port           INT NOT NULL CHECK (base_port BETWEEN 1024 AND 65000),
    port_mappings       JSONB NOT NULL DEFAULT '[]'::jsonb,       -- 仅存学生自配的 17 槽位；3 条锁定规则由服务端固定生成
    port_config_version INT NOT NULL DEFAULT 1 CHECK (port_config_version >= 1),
    ssh_user            VARCHAR(32) NOT NULL DEFAULT 'root',
    ssh_password_enc    TEXT NOT NULL DEFAULT '',                 -- 托管模式初始 root 密码 AES-256-GCM 密文（绝不被静态覆盖）
    -- 静态模式独立覆盖字段（与托管字段彻底隔离，切回 managed=true 无损恢复托管数据）：
    -- { ssh_host, ssh_port, ssh_user, ssh_password_enc, ch_http_host, ch_http_port, ch_tcp_port, port_range_hint, note }
    static_override     JSONB,
    status              VARCHAR(16) NOT NULL
                        CHECK (status IN ('PROVISIONING', 'RUNNING', 'STOPPED', 'RESETTING', 'STATIC_ONLY', 'ERROR')),
    last_error          TEXT NOT NULL DEFAULT '',
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_group_environments_host_status ON group_environments(host_id, status);

-- 托管模式下同宿主机内网 IP 必须唯一（排除纯静态记录的空字符串）
CREATE UNIQUE INDEX uq_group_environments_host_ip
    ON group_environments(host_id, container_ip)
    WHERE container_ip <> '' AND status <> 'STATIC_ONLY';
```

- **模型约束**：`LabHost` 与 `GroupEnvironment` 显式实现 `TableName()`；`lab_groups` 与 `lab_hosts` 外键使用 `ON DELETE RESTRICT`；`ERROR` 状态仍计入宿主机已占容量（因其可能持有宿主机容器或 `/workspace` 卷），直至管理员排障后重置或显式清理释放。

---

## 四、核心基础设施与后端详细设计

### 4.1 环境变量与凭据加密（`internal/pkg/crypto/aesgcm.go`）
- 新增必填环境变量 `CREDENTIAL_ENC_KEY`：要求 **Base64 解码后恰好 32 字节（256 bit）**，独立于数据库并通过受控密钥文件/环境注入，纳入运维独立备份；解码失败或长度不符时启动直接 fail-fast 退出。
- 新增可选环境变量：`DOCKER_TLS_TIMEOUT_SEC`（默认 `10`，控制宿主机 mTLS 连接与启动对账超时）、`MAX_MANAGED_GROUP_NO`（默认 `70`，允许范围 `1..250`，须与宿主机外层放行端口段 `20000 + group_no*20 + 19` 匹配）。
- 加密实现：每次加密均通过 `crypto/rand` 生成全新 12 字节随机 nonce，输出 `v1:<base64(nonce || ciphertext || tag)>`；解密强校验 `v1:` 前缀与 GCM 认证标签。
- **脱敏铁律**：明文密码仅在 `GET /api/env/my` 面向当前小组成员（或管理员单条排查）时按需解密返回；列表接口、日志、报错信息与 Docker inspect 输出严禁出现任何明文密码。

### 4.2 纯净基础镜像与宿主机初始化脚本

1. **`deploy/images/lab-base/Dockerfile`**：
   - 基于固定版本 `ubuntu:22.04`，替换 `/etc/apt/sources.list` 为南大校内源 `mirrors.nju.edu.cn`；
   - 仅安装 `openssh-server`, `vim`, `curl`, `wget`, `unzip`, `net-tools`, `iproute2`, `ca-certificates`；**严禁预装大数据组件**；
   - **构建期清除默认 SSH 主机密钥**：`RUN rm -f /etc/ssh/ssh_host_*`，确保每个小组容器首次启动时生成各自独一无二的主机指纹，且容器重启后指纹保持不变；
   - 写入 `/etc/ssh/sshd_config.d/99-lab.conf`：`PermitRootLogin yes`、`PasswordAuthentication yes`、`AllowTcpForwarding yes`、`GatewayPorts no`（支持 `C-07` 中学生 `ssh -R` 仅绑定容器内 `127.0.0.1` 临时借道本机连外网）。
2. **`deploy/images/lab-base/entrypoint.sh`（严禁通过容器 Env 传明文密码）**：
   - 容器创建时**不传入** `LAB_INIT_ROOT_PASSWORD` 环境变量（彻底杜绝 `docker inspect` 暴露明文）；
   - `entrypoint.sh` 仅负责 `mkdir -p /run/sshd /var/lib/lab-init`、`ssh-keygen -A`（仅补全缺失主机密钥，重启不变）并 `exec /usr/sbin/sshd -D -e`；
   - 容器启动后，由平台后端通过 Docker `Exec`（带 stdin 管道，不走命令行参数、不落 `Config.Env`）向容器内执行一次性初始化命令：`sh -c 'if [ ! -f /var/lib/lab-init/.initialized ]; then chpasswd && touch /var/lib/lab-init/.initialized && chmod 600 /var/lib/lab-init/.initialized; fi'` 并通过 stdin 写入 `root:<random_pw>\n`；后续容器 `start/stop/restart` 不会再触发密码重置，保护学生自改密码。
3. **`deploy/host-init/init_host.sh` 与防火墙策略**：
   - 创建隔离网桥 `lab_net`（`192.168.240.0/22`，`--gateway 192.168.240.1`，`enable_icc=false`，彻底避开校园网 `172.x` 与 `10.x` 网段）；
   - 初始化目录与**符号链接**（避免首次切换因 `current` 为普通目录而失败）：
     ```bash
     mkdir -p /data/lab_groups /data/public_pkgs /data/gateway/releases/v0
     chmod 700 /data/lab_groups
     # 写入初始空 stream.conf 与返回 "v0" 的 version.conf，并创建 current 软链
     ln -sfn /etc/nginx/gateway/releases/v0 /data/gateway/current
     ```
   - `base_nginx.conf`（正式主配置与候选校验 `test_nginx.conf` 共用相同 `stream`、`http` 上下文与模块加载方式）：
     - `stream { include /etc/nginx/gateway/current/stream.conf; }`
     - `http { include /etc/nginx/gateway/current/version.conf; }`
   - 启动单实例固定版本网关容器：`docker run -d --name lab-stream-gateway --network=host --restart=unless-stopped -v /data/gateway:/etc/nginx/gateway -v /data/gateway/base_nginx.conf:/etc/nginx/nginx.conf:ro nginx:1.27-alpine`；
   - **宿主机防火墙规则（适配 BigCloud Euler 21.10 `iptables-legacy` + `systemd` 持久化服务 `lab-firewall.service`）**：
     - 端口公式统一边界：`group_no ∈ [1, 250]` 对应端口段 `20020..25019`（规则与测试统一由公式 `20000 + g*20 .. 20000 + g*20 + 19` 生成，不硬编码截断在 `25000`）；
     - `INPUT` 链：放行 `lo` 与 `ESTABLISHED,RELATED` 回包；Docker TLS `:2376` 仅放行平台中心机内网 IP，其余 `DROP`；拦截来自 `192.168.240.0/22` 访问宿主机本机 SSH `:22`、`:2376` 与组端口段 `20000:25019`；
     - `FORWARD` / `DOCKER-USER` 链：放行 `ESTABLISHED,RELATED` 回包、放行 `192.168.240.0/22` 访问中心数据源 `192.168.0.216`（Hive/Kafka）与校内源 `210.28.130.3`（`mirrors.nju.edu.cn`）；拦截 `192.168.240.0/22` 访问其他实验宿主机管理口（`:22`, `:2376`）及其他组端口段 `20000:25019`（含跨机 SNAT 出向约束）；
     - 持久化：脚本写入 `/usr/local/sbin/lab-firewall-apply.sh` 并安装启用 `lab-firewall.service`（`Type=oneshot`，`After=docker.service`），保证宿主机重启后自动恢复规则。

### 4.3 `EnvProvider` 抽象、两段式开通、`RESETTING` 重置与崩溃收敛

- **进程内按组生命周期互斥**：维护 `groupEnvLocks sync.Map`（`groupID -> *sync.Mutex`），同一小组的开通、启停、重置、恢复与改端口共用组互斥边界，确保单活后端内“正在开通”与“崩溃恢复”绝不会互相踩踏。
- **跨阶段历史组保护接入**（对接 `phase-1-2.md`）：`EnvGroupProtector.IsGroupProtectedTx(tx, groupID)` 在调用方已持组锁的事务内查询 `EXISTS(SELECT 1 FROM group_environments WHERE group_id = ?)`：
  - `PROVISIONING` 期间天然阻止学生侧入组/退组/删组（无需内存标记 `lockedByThisProvision`）；
  - 任何已存在环境记录的小组，其手动解锁、末人退组解散空组、后台删空组均被拦截保护。

#### A. 两段式开通（`DockerManagedProvider.Provision`）
1. **获取本组 `groupEnvLock`**（若本组已有在途开通请求，直接返回当前 `PROVISIONING` 状态，**绝不触发崩溃清理**）；
2. **阶段 1 — 事务外筛选候选 + 逐台独立短事务预占（避免 PostgreSQL 同事务持多台宿主机行锁）**：
   - 先在事务外查询当前小组信息并校验 `1 <= group_no <= MAX_MANAGED_GROUP_NO`；查满足 `enabled = true AND managed = true` 且 `allowed_group_range` 匹配 `group_no` 的候选宿主机列表，按估算负载由低到高排序；
   - **逐台开启独立短事务**尝试预占（每次事务内严格按 **`lab_groups` → 单台 `lab_hosts`** 顺序加 `FOR UPDATE` 行锁，若该台宿主机复核满载或不可调度则立即回滚结束本次短事务、彻底释放行锁后再尝试下一台，绝不同时持有多台宿主机锁）：
     - 锁 `lab_groups WHERE id = ? FOR UPDATE`；查 `group_environments WHERE group_id = ?`：
       - 若已存在 `RUNNING`/`STOPPED` → 直接返回 `409`；
       - 若已存在 `PROVISIONING`/`ERROR` → 结束预占，转入恢复逻辑（复用既有预占记录与远端已建容器，不新建第二个容器）；
       - 若已存在 `STATIC_ONLY` → **允许转托管开通**：复用同一条 `group_environments` 记录（保留 `static_override` 不删），校验通过后原地将其更新为 `status = 'PROVISIONING'`、写入本次选定的 `host_id`、`container_ip = 192.168.241.{group_no}`、`base_port = 20000 + group_no*20`、`container_name = lab-group-{group_no}-env-{id}` 与新生成的加密 `ssh_password_enc`；
     - 锁当前候选 `lab_hosts WHERE id = ? FOR UPDATE`，复核 `managed=true`、`enabled=true`、`allowed_group_range` 与真实已占容量（`status IN ('PROVISIONING','RUNNING','STOPPED','RESETTING','ERROR')` `< max_groups`）；不满足则回滚退出本轮循环；全部候选满载返回 `40907`；
     - 无记录时插入新 `group_environments`（`status = 'PROVISIONING'`，`container_ip = 192.168.241.{group_no}`，`base_port = 20000 + group_no*20`，`container_name = lab-group-{group_no}-env-{id}`）并提交短事务（此时 `PROVISIONING` 行已冻结成员变更，尚未提前写 `lab_groups.locked = true`）。
3. **阶段 2 — 事务外 Docker 建容器、密码初始化、先发布网关再落定 `RUNNING`**：
   - 创建并启动容器（Labels：`lab_managed=true, lab_env_id={env.ID}, lab_group_no={group.GroupNo}`；`Binds: ["/data/lab_groups/env_{env.ID}:/workspace", "/data/public_pkgs:/opt/packages:ro"]`；`ExtraHosts: ["mirrors.nju.edu.cn:210.28.130.3"]`；`NanoCPUs`/`Memory`/`MemorySwap=Memory`/`PidsLimit=1024`/`Privileged=false`；加入 `lab_net` 固定 IPv4，零 `-p` 绑定）；
   - 通过 Docker `Exec` stdin 喂入 `chpasswd` 完成首次 root 密码初始化，随后短事务先持久化 `container_id = cid`（**仍保持 `status = 'PROVISIONING'`**）；
   - 调用 `StreamGateway.PublishHost(ctx, host.ID, &env.ID)`，将本次已就绪容器（`id = env.ID AND container_id <> ''`）与该机全部 `status IN ('RUNNING','STOPPED','RESETTING')` 记录一起渲染发布并经 `/version` 探活确认生效（绝不纳入尚未创建容器的半成品 `PROVISIONING` 行）；
   - **仅当网关发布探活确认成功后**，短事务将 `status = 'RUNNING'`、清空 `last_error` 并调用 `LockGroupTx(tx, group.ID)` 固化小组锁定；
   - **失败处理**：
     - 若建容器阶段明确确认远端容器不存在（或已成功删除），且原记录不是由 `STATIC_ONLY` 转化而来，则删除 `PROVISIONING` 预占行释放容量（若原含 `static_override` 则退回 `STATIC_ONLY`）；
     - 若容器已建好但**首次网关发布失败（或网络超时无法确认远端状态）**，保留 `status = 'PROVISIONING'`（或标记 `ERROR` + `last_error`）且**不置 `RUNNING`**，防止学生看到“运行中”却连不上 SSH；再次点击开通或服务重启对账时将复用该唯一容器重新执行幂等初始化与网关发布，直至 SSH 可达后置 `RUNNING`。
4. **启动崩溃收敛（`ReconcileIncompleteEnvironments`）**：
   - 服务启动接流量前，扫描全部 `status IN ('PROVISIONING', 'RESETTING')` 记录并按 `lab_env_id={env.ID}` 调 Docker `ContainerList(all=true)`（单机超时仅记日志并置 `ERROR`，不阻塞其他宿主机与平台启动）：
     - **`PROVISIONING`**：远端容器已存在（若未运行先 `Start`）→ 补 `Exec chpasswd`（`.initialized` 保证幂等）+ 记录 `container_id` + `PublishHost(hostID, &env.ID)` 确认生效 → 再置 `RUNNING` + `LockGroupTx`；远端确认不存在 → 释放预占行（含 `static_override` 则退回 `STATIC_ONLY`）；宿主机不可达 → 置 `ERROR` 保留容量待排障。
     - **`RESETTING`（以 DB 中保留的旧 `container_id` 精确区分两代容器）**：
       - 远端存在与 DB **旧 `container_id` 相同**的容器（说明在删旧容器前崩溃）→ 强制删除旧容器，再按原 `host_id`、原 `/workspace` 卷、原 IP/端口与解密密码建新容器 + `Exec chpasswd` + 写入新 `container_id` 置 `RUNNING`；
       - 远端存在与 DB **旧 `container_id` 不同**的新容器（说明新容器已建好，但在初始化密码或写库前崩溃）→ 若未运行先 `Start`，补执行幂等 `Exec chpasswd`（`.initialized` 保护），更新 DB `container_id` 并置 `RUNNING`；
       - 远端不存在任何容器（说明删旧后、建新前崩溃）→ 按原 `host_id`、原 `/workspace` 卷、原 IP/端口与解密密码补建新容器 + `Exec chpasswd` + 写入新 `container_id` 置 `RUNNING`。

#### B. 保数据重置（`Reset`）
- 获取本组 `groupEnvLock`；校验 `confirm_group_name == group.Name` 与 `lab_hosts.managed == true`（否则 `40302`）；
- **删除旧容器前先持久化 `status = 'RESETTING'` 且保留原 `container_id` 不清空**（作为旧代容器指纹，防止删旧前或建新后崩溃误判）；
- 停止并强制删除旧容器（保留 `/data/lab_groups/env_{env.ID}` 卷），以原 `host_id`、原 `env_{env.ID}` 挂载卷、原 `container_ip`、原 `base_port` 重建纯净容器并通过 `Exec chpasswd` 写入原加密初始密码；成功后短事务更新新 `container_id` 与 `status = 'RUNNING'`（原有效端口映射继续生效）。

### 4.4 宿主机单实例 Nginx Stream 4 步串行热发布闭环（`internal/envprovider/stream_gateway.go`）

- 维护 `hostLocks sync.Map`（`hostID -> *sync.Mutex`），确保同宿主机所有改变整机渲染集合的操作（开通、端口修改、管理员切换 `managed`、手动对账）**全部串行且严格单调递增 `lab_hosts.desired_config_version`（永不回退复用版本号）**。
- **端口校验规则**（`PUT /api/env/ports`）：在宿主机互斥锁内读取当前 `port_config_version` 并用条件更新校验一致（否则 `40908`）；数组长度 ≤ `17`；每条 `host_port ∈ [base+3, base+19]` 且互不重复（禁 `base+0~2` 及组外端口，违者 `400`）；`container_port ∈ [1, 65535]`；`remark` ≤ 64 字符（仅存 DB，绝不写入 Nginx 配置）。
- **四步原子发布与可验证回滚**：
  1. **Step 1（DB 先推进目标态，保留上次已应用快照）**：短事务条件更新本组 `port_mappings`（递增 `port_config_version`）并单调递增 `lab_hosts.desired_config_version = vN`（`last_applied_snapshot` 保持为上次确认生效的整机配置不动）；
  2. **Step 2（预建目录 + 生成整机候选配置 + `nginx -t`）**：
     - 读取该宿主机下全部 `status IN ('RUNNING', 'STOPPED', 'RESETTING')`（以及首次开通传入的已就绪 `includeEnvID`）的托管组，构造完整可重建的整机快照 `candidateSnapshot` 与 `stream.conf`（每组固定 3 条锁定 + 自配槽位）、内联版本常量 `version.conf`（`return 200 "v{N}";`）以及与 `base_nginx.conf` 同构的 `test_nginx.conf`；
     - Docker `Exec` 先执行 `mkdir -p /etc/nginx/gateway/releases/v{N}`，再用 `CopyToContainer` 写入 3 个文件；
     - Docker `Exec` 执行 `nginx -t -c /etc/nginx/gateway/releases/v{N}/test_nginx.conf` 并校验退出码 == `0`；非 `0` 则删除候选目录，在短事务内将本组 DB `port_mappings` 恢复为 `last_applied_snapshot` 中的旧值并写回 `desired = applied`（若仅本地语法失败未触及远端），返回 `500`；
  3. **Step 3（同盘原子切软链 + `reload` + `/version` 探活确认）**：
     - Docker `Exec` 执行 `ln -sfn /etc/nginx/gateway/releases/v{N} /etc/nginx/gateway/current.tmp && mv -Tf /etc/nginx/gateway/current.tmp /etc/nginx/gateway/current && nginx -s reload`；
     - 每 `100ms`（上限 `2s`）执行 `wget -qO- http://127.0.0.1:18080/version` 校验精确返回 `"v{N}"`；
     - **先落库目标态再远端回滚 + 真实状态回报**：若未确认为 `"v{N}"`：
       1. 先在短事务内**单调递增 `desired_config_version = v(N+1)` 并同步把本组 DB `port_mappings` 恢复为 `last_applied_snapshot` 中的旧值**（确保回滚版本号与数据库映射在远端执行前已原子绑定，崩溃重启后绝不出现版本与映射错位）；
       2. 用 `last_applied_snapshot` 渲染 `v(N+1)` 执行切换 + `reload` + 探活验证 `"v{N+1}"`：
          - 若回滚探活确认成功：短事务更新 `applied_config_version = v(N+1)`，返回 `50002`（`宿主机网关重载失败，已确认回滚至原配置`）；
          - 若回滚探活仍未确认：保留 `applied < desired` 的可对账状态，向调用方明确返回 **`50003`（`宿主机网关重载失败且回滚尚未确认，请联系管理员执行网关对账`）**，严禁虚报回滚成功；
  4. **Step 4（写回 `applied` 与非阻塞启动对账）**：
     - 探活确认 `"v{N}"` 后，短事务更新 `lab_hosts.applied_config_version = vN` 与 `last_applied_snapshot = candidateSnapshot`（并清理早于最近 5 版的旧 `releases/v*` 目录）；
     - **启动对账（单机超时非阻塞）**：服务启动时对每台 `managed=true` 宿主机在 `DOCKER_TLS_TIMEOUT_SEC` 内探活远端 `/version`：
       - 若宿主机不可达或超时：记录错误日志并保留 `applied < desired` 告警（若原本不一致），**立即结束该机对账、绝不阻塞平台启动**，确保管理员仍可正常登录后台将该机切换为静态模式或稍后手动对账；
       - 若 `远端版本 == desired && applied == desired`：**健康宿主机直接跳过**，不触发无谓重放；
       - 若 `远端版本 == desired && applied < desired`：补平 `applied = desired` 与 `last_applied_snapshot`；
       - 若远端版本落后于 `desired` 或不一致：按当前 DB 托管组状态推进新版本重放发布直至收敛。

### 4.5 静态模式无损回退与唯一 ClickHouse 端点解析器
- **托管 ↔ 静态无损切换**：
  - 管理员切换 `lab_hosts.managed = false` 时，须先获取该 `hostID` 互斥锁（与在途发布串行）；已有托管环境的 `status`、`container_id`、`ssh_password_enc`、`port_mappings` 均**原封不动保留**，静态连接信息单独写入 `static_override`；
  - 切回 `managed = true` 时，检查已有托管容器信息完整后自动恢复托管操作并触发一次 `PublishHost` 对齐网关；对于**纯静态组（`status = 'STATIC_ONLY'`）**，切回 `managed = true` 后明确允许学生点击“开通本组实验环境”——复用同一条 `group_environments` 记录，经宿主机容量与端口校验后由 `STATIC_ONLY` 转为 `PROVISIONING` 完成两段式托管开通（并保留 `static_override` 原样）；
  - `managed = false` 时，后端 `POST /api/env/{provision,start,stop,reset}` 与 `PUT /api/env/ports` 统一返回 `40302`。
- **唯一端点解析函数**（`internal/envprovider/factory.go`）：
  ```go
  type ClickHouseEndpoint struct {
      Host     string // 托管模式=lab_hosts.ip（内网直连；本机 Docker Socket 即 `unix://` 时的 ClickHouse 地址改用 `LOCAL_DOCKER_HOST_ADDR`，见 phase-4-5.md §4.2 与 deployment.md 第九节）；静态模式=static_override.ch_http_host
      HTTPPort int    // 托管模式=base_port + 1；静态模式=static_override.ch_http_port
      TCPPort  int    // 托管模式=base_port + 2；静态模式=static_override.ch_tcp_port
  }
  func ResolveClickHouseEndpoint(ctx context.Context, groupID int64) (*ClickHouseEndpoint, error)
  ```
  - 明确区分 3 种状态：① `managed=true` 且 `status == 'RUNNING'` → 返回托管内网端点；② `managed=false` 且 `static_override` 包含有效 `ch_http_host/port` → 返回静态端点；③ 未开通、已停止、重置中或静态未配置 → 返回明确领域错误（`40402` 环境未就绪）。

---

## 五、REST API 接口契约（新增 13 个端点，按端点精确装配 RBAC）

| Method & Path | 角色 | 请求参数 | 核心响应 / 说明 |
| --- | --- | --- | --- |
| `GET /api/env/my` | `STUDENT` | 无 | 未分配返回 `{ state: "UNPROVISIONED" }`；已分配返回 `{ state, mode: "MANAGED"\|"STATIC", status, gateway_sync_warning, ssh_command, ssh_user, ssh_password, port_config_version, locked_ports, custom_ports, static_note }` |
| `POST /api/env/provision` | `STUDENT` | 无 | 按组互斥两段式开通；在途重复点击返回当前 `PROVISIONING` 状态；静态 `40302`；满容 `40907` |
| `POST /api/env/start` | `STUDENT` | 无 | 启动已停止容器；静态 `40302` |
| `POST /api/env/stop` | `STUDENT` | 无 | 停止运行中容器；静态 `40302` |
| `POST /api/env/reset` | `STUDENT` | `{ confirm_group_name }` | 持久化 `RESETTING` 后重建空白容器（保留 `/workspace`、IP、端口）；静态 `40302` |
| `PUT /api/env/ports` | `STUDENT` | `{ port_config_version, mappings: [{ host_port, container_port, remark }] }` | 宿主机互斥 + 乐观锁（`40908`）+ 4 步热发布；失败分 `50002`（已确认回滚）与 `50003`（未确认回滚） |
| `GET /api/admin/hosts` | `ADMIN` | 无 | 返回全部宿主机配置、已占组数、`desired`/`applied` 版本与在线探活状态 |
| `POST /api/admin/hosts` | `ADMIN` | `{ name, ip, public_ip, docker_port, tls_cert_dir, base_image, managed, max_groups, allowed_group_range, cpu_limit_cores, memory_limit_mb, enabled }` | 校验 `(ip, docker_port)` 唯一与 `allowed_group_range` 格式 |
| `PUT /api/admin/hosts/:id` | `ADMIN` | 同上（支持切换 `managed` 与 `enabled`） | 切换 `managed` 获取宿主机互斥锁并校验目标模式信息完整 |
| `POST /api/admin/hosts/:id/ping` | `ADMIN` | 无 | 实测 Docker mTLS `:2376` 连通性与网关 `/version` 状态 |
| `GET /api/admin/hosts/:id/environments` | `TA`/`ADMIN` | 无 | 查看该宿主机下所有小组容器状态、内网 IP 与端口段（**不含明文密码**） |
| `PUT /api/admin/groups/:id/static-env` | `ADMIN` | `{ host_id, base_port, ssh_host?, ssh_port?, ssh_user, ssh_password, ch_http_host, ch_http_port, ch_tcp_port, port_range_hint, note }` | 仅写入 `static_override`（独立加密静态密码），不破坏已有托管数据；`ssh_host`/`ssh_port` 缺省分别自动推导为 `lab_hosts.public_ip` 与 `base_port`；未托管组置 `STATIC_ONLY` |
| `POST /api/admin/hosts/:id/reconcile-gateway` | `ADMIN` | 无 | 手动触发单机网关对账与推进版本重放发布 |

---

## 六、前端控制台与管理页设计

1. **`MyEnv.vue`（路由 `/my-env`）**：
   - `state == "UNPROVISIONED"`（含原 `STATIC_ONLY` 小组在宿主机切回托管后的待开通态）：展示“一键开通本组实验环境”按钮（点击后防重，若遇 `PROVISIONING` 轮询直至 `RUNNING`）；
   - **托管模式**：展示状态徽章、SSH 一键复制命令、显隐初始密码框、启停与二次确认重置按钮；若宿主机存在未确认网关回滚告警（`gateway_sync_warning`），顶部醒目提示联系管理员对账；下方嵌入 `PortMappingTable.vue`（M3 完成后同页挂载 `ChPingButton.vue`）；
   - **静态模式**：只读展示静态入口、端口段、账号密码与说明，隐藏启停/重置/改端口控件。
2. **`PortMappingTable.vue`**：顶部醒目提示 `0.0.0.0` 监听要求与 HDFS `8020` 建议；前 3 行只读锁定，下方 17 自由槽位下拉选择空闲宿主机端口并附带 `port_config_version` 提交。
3. **`admin/HostManage.vue`（路由 `/admin/hosts`，仅 `ADMIN`）**：宿主机列表、托管/启用开关、`desired/applied` 对齐徽章、连通测试与手动网关对账按钮、静态覆盖录入弹窗（含可选 `ssh_host`/`ssh_port` 覆写）。

---

## 七、更改规模预估与子步验收规划

### 7.1 更改规模预估
- Go 后端（`cmd/server/main.go` 接线 + 迁移 + `crypto` + `envprovider` + `service` + `api`）：~15 个文件，1,650 ~ 2,150 行；
- 前端（`router` + `MainLayout` 接线 + `MyEnv.vue` + `PortMappingTable.vue` + `HostManage.vue` + `api/env.ts`）：~6 个文件，780 ~ 1,050 行；
- 部署、镜像与宿主机初始化脚本（`deploy/docker-compose.yml` + `deploy/images/lab-base/` + `deploy/host-init/`）：5 个文件，240 ~ 320 行；
- **M2 总计**：约 **26 个文件，2,670 ~ 3,520 行**。

### 7.2 内部子步与验收标准

- **子步 M2-0（现场参数落定与单台真机验证）**：已完成 4 台宿主机（`ECS-DI-A~D`）与平台中心机清单、NAT 模式 A、`192.168.240.0/22` 子网、`iptables-legacy` 防火墙及 `mirrors.nju.edu.cn (210.28.130.3)` 连通确认；待 M2 代码测试通过后在单台清理完毕的真机完成基础镜像离线导入、Docker mTLS 监听与服务端证书校验、`lab-firewall.service` 重启持久化、校内源 `apt update`、Hive 读表与启动后的 Kafka 消费、`current -> releases/v0` 到 `v1` 首次切换与真实连接转发验证，并复制到其余 3 台宿主机。
- **子步 M2-1（迁移、加密、镜像与宿主机脚本）**：从带真实形态用户/小组/实验数据的 `0002` 库平滑升级至 `0003`；验证 AES-256-GCM 每次随机 nonce 且密钥按 Base64 解码 32 字节校验；验证两组容器 SSH 主机指纹不同、同容器重启指纹稳定且自改密码保留、`docker inspect` 不含明文密码；验证 `EnvGroupProtector` 冻结 `PROVISIONING` 且保护历史组。
- **子步 M2-2（两段式开通、`RESETTING` 重置与 4 步网关热发布）**：
  - 同组并发重复开通只留下 1 个环境；两组并发争抢宿主机最后 1 席仅 1 组成功（且逐台独立短事务预占不跨宿主机持锁）；
  - **首次开通网关发布失败重试**：模拟容器已启动但首次网关发布失败，确认环境不误置 `RUNNING`，学生重试开通后最终仅保留 1 个容器且 SSH 入口可达；
  - **四类崩溃恢复实测**：分别模拟① 预占 `PROVISIONING` 后中断、② 写入 `RESETTING` 后在**删旧容器前**中断、③ `RESETTING` 删旧建新后在**密码初始化/写库前**中断、④ 网关 `reload`（或回滚 `v(N+1)`）成功但写 `applied` 前中断，重启后逐一核对 **DB 状态、远端 Docker 容器（含新旧 `container_id` 替换确认）、实际 TCP 转发**三方一致；
  - **对账精准性与非阻塞启动**：验证健康宿主机（`远端 == desired == applied`）启动对账直接跳过不重放；模拟单台宿主机 `:2376` 不可达时平台仍正常启动，管理员可照常登录后台将其切为静态模式；
  - 同机两组并发改端口 3s 内新连接生效且已有 SSH 不断线；构造非法配置或端口被占时验证回滚目标先落库再切远端 `/version` 探活，且回滚无法确认时接口返回 `50003`、页面如实提示；尝试改锁定端口或组外端口被 `400` 拦截。
- **子步 M2-3（无损静态回退、前端控制台与隔离验收）**：
  - 验证“托管 → 静态 → 托管”切换后，原容器、初始密码、端口映射与 `/workspace` 完好保留，静态期间调启停/重置/改端口 API 均返回 `40302`；验证纯静态组（`STATIC_ONLY`）在宿主机切回 `managed=true` 后可复用同条环境记录转为 `PROVISIONING` 完成托管开通，且 `static_override` 的 `ssh_host`/`ssh_port` 录入与缺省推导均生效；
  - 验证全栈接线完整（`cmd/server/main.go`、`deploy/docker-compose.yml`、`/my-env`、`/admin/hosts` 与顶栏菜单）及同机与跨机容器间隔离（按 `20000 + g*20` 端口段拦截）、容器无法访问宿主机 `:2376` 与管理 SSH；重置后系统盘恢复空白且 `/workspace` 数据完整保留；验证单机 `max_groups=13`（4 台共 52 托管名额覆盖 50 组）与 `4 GiB` 限额无超卖 OOM。
