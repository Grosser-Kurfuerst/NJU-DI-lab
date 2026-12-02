# 阶段三详细实现方案（M2：纯净 SSH 容器托管、四层热端口映射与静态回退）

| 文档属性 | 内容 |
| --- | --- |
| **文档版本** | v1.0 |
| **所属里程碑** | M2（独立实施系统设计中的阶段三，按方案 B 推进） |
| **设计依据** | [需求文档（v1.2）](../requirements.md) · [系统设计文档（v2.3）](../system-design.md) · [阶段一、二实现方案（v1.1）](phase-1-2.md) |
| **适用范围** | 编码前可直接据以开发宿主机初始化、基础镜像、Docker mTLS 托管、Nginx Stream 热发布闭环、静态回退与容器控制台 |

---

## 一、实施范围、前置门槛与边界

### 1.1 本里程碑覆盖需求
- **功能需求**：`FR-04.1`、`FR-04.2`、`FR-04.3`、`FR-04.4`、`FR-02.2`（开通容器自动锁组，并接入历史组防解锁/防删空组保护）。
- **约束与非功能**：`C-02`（宿主机免自定义 Agent）、`C-03`（纯净基础镜像）、`C-07`（无公网校内源 + `/opt/packages:ro` + `sshd` 允许 `ssh -R`）、`C-08`（每组 20 连续端口段）、`NFR-01`（开通 ≤ 30s、热改端口 ≤ 3s）、`NFR-02`（非特权、`enable_icc=false`、Docker mTLS、防越权改端口、敏感凭据加密）、`NFR-03`（CPU/RAM 硬限额、持久化、崩溃对账、静态降级）、`NFR-04`（`EnvProvider` 抽象）。

### 1.2 编码前置门槛（M2-0，必须先于正式编码完成）
1. **核实机房现场暂定项**（对应 [系统设计文档第七节](../system-design.md#L332-L341)）：
   - 运维提供实际 5 台实验宿主机的逐台清单：管理内网 IP、学生访问入口 IP、已放行外层 NAT 端口段、最大承载组数与磁盘可用容量；
   - 确认校园网外层 NAT 属于 **模式 A（各机独立入口且均放行端口段，自由按最低负载调度）** 还是 **模式 B（固定按组号/端口段映射至特定宿主机，通过 `lab_hosts.allowed_group_range` 约束调度）**；
   - 核实 `172.28.0.0/16` 容器子网与校内路由无重叠。
2. **单台真实宿主机可行性验证**：
   - 离线导入纯净基础镜像与固定版本 `nginx:1.27-alpine`（确认内置 `ngx_stream_module`）；
   - 实测学生网络通过 `base+0` 登录容器 SSH、Go 后端通过内网 `:2376` mTLS 调 Docker API 并经 `base+1` 访问容器测试服务；
   - 在容器内实测 Spark 读取 1 张远程 Hive 表（`192.168.0.216:10000`）与消费 1 条远程 Kafka 记录（`192.168.0.216:9092`，确认 broker 广告地址可达）；
   - 核算单台宿主机磁盘规划（每组 Kafka 400 万条流数据 + ClickHouse 存储 + 日志，确保单机承载组数留有 ≥ 30% 磁盘余量）。

---

## 二、新增依赖与工程目录增量清单

### 2.1 新增 Go 依赖
- `github.com/docker/docker/client`、`github.com/docker/docker/api/types`、`github.com/docker/docker/api/types/container`、`github.com/docker/docker/api/types/network`（Docker Engine mTLS SDK）
- Go 标准库 `crypto/aes`、`crypto/cipher`、`crypto/rand`、`archive/tar`（应用层 AES-256-GCM 凭据加密与 `CopyToContainer` 打包）

### 2.2 新增/改动文件清单

```txt
njudilab/
├── migrations/
│   └── 0003_phase3_environments.sql         # lab_hosts, group_environments 及部分唯一索引
├── internal/
│   ├── config/config.go                     # 新增 CREDENTIAL_ENC_KEY、DOCKER_TLS_TIMEOUT 等配置
│   ├── model/environment.go                 # LabHost, GroupEnvironment 实体（显式 TableName()）
│   ├── pkg/crypto/aesgcm.go                 # AES-256-GCM 加解密（供阶段三 SSH 密码与阶段四 CK 凭据复用）
│   ├── envprovider/
│   │   ├── provider.go                      # EnvProvider 接口、PortMapping DTO、Endpoint 解析器接口
│   │   ├── docker_client.go                 # 按宿主机缓存/构建 mTLS Docker Client
│   │   ├── stream_gateway.go                # 宿主机串行互斥锁 + 4 步 Nginx Stream 热发布与启动对账
│   │   ├── docker_provider.go               # 两段式开通、启停、保数据重置、PROVISIONING 崩溃收敛
│   │   ├── static_provider.go               # managed=false 静态信息只读返回与 403 写拦截
│   │   └── factory.go                       # 按 lab_hosts.managed 路由 Provider + 唯一 ClickHouse 端点解析函数
│   ├── service/
│   │   ├── env_service.go                   # 学生端环境查询/开通/启停/重置/改端口与权限校验
│   │   ├── admin_host_service.go            # 宿主机 CRUD、健康检查、静态组环境录入与容器总览
│   │   └── group_service.go                 # 接入 EnvGroupProtector：已开环境组禁止解锁/退组解散/删空组
│   └── api/
│       ├── router.go                        # 注册 /api/env/* 与 /api/admin/hosts/*
│       ├── env_handler.go                   # 学生端容器与动态端口接口
│       └── admin_host_handler.go            # 管理员宿主机与静态环境配置接口
├── web/src/
│   ├── api/env.ts                           # 环境与宿主机 API 客户端
│   ├── components/PortMappingTable.vue      # 3 锁定只读槽位 + 17 自配槽位热配置表（含 0.0.0.0 提示）
│   └── views/
│       ├── MyEnv.vue                        # 本组容器控制台（自动区分托管模式与静态只读模式）
│       └── admin/HostManage.vue             # 宿主机托管开关、容量/版本状态、静态组配置录入
└── deploy/
    ├── images/lab-base/
    │   ├── Dockerfile                       # 纯净 Ubuntu 22.04 + 校内源 + openssh-server + 排错工具
    │   └── entrypoint.sh                    # 仅首次初始化写随机 root 密码 + 前台运行 sshd
    └── host-init/
        ├── init_host.sh                     # 初始化 lab_net(enable_icc=false)、目录、防火墙与 nginx:1.27-alpine
        └── base_nginx.conf                  # 网关主配置（include stream.conf 与仅 127.0.0.1:18080 version.conf）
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
    max_groups             INT NOT NULL DEFAULT 10 CHECK (max_groups > 0),
    allowed_group_range    VARCHAR(64),                           -- 可空；如 '1-10' 或 '1-5,11-15'，用于 NAT 模式 B 约束
    cpu_limit_cores        INT NOT NULL DEFAULT 8 CHECK (cpu_limit_cores > 0),
    memory_limit_mb        INT NOT NULL DEFAULT 16384 CHECK (memory_limit_mb >= 512),
    enabled                BOOLEAN NOT NULL DEFAULT TRUE,         -- FALSE 仅停止新调度，不影响已有容器
    desired_config_version INT NOT NULL DEFAULT 0 CHECK (desired_config_version >= 0),
    applied_config_version INT NOT NULL DEFAULT 0 CHECK (applied_config_version >= 0),
    created_at             TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE group_environments (
    id                  BIGSERIAL PRIMARY KEY,
    group_id            BIGINT NOT NULL UNIQUE REFERENCES lab_groups(id) ON DELETE RESTRICT,
    host_id             BIGINT NOT NULL REFERENCES lab_hosts(id) ON DELETE RESTRICT,
    container_id        VARCHAR(128) NOT NULL DEFAULT '',
    container_name      VARCHAR(128) NOT NULL DEFAULT '',
    container_ip        VARCHAR(32) NOT NULL DEFAULT '',          -- 托管模式为 172.28.1.{group_no}
    base_port           INT NOT NULL CHECK (base_port BETWEEN 1024 AND 65000),
    port_mappings       JSONB NOT NULL DEFAULT '[]'::jsonb,       -- 仅存学生自配的 17 槽位；3 条锁定规则由服务端固定生成
    port_config_version INT NOT NULL DEFAULT 1 CHECK (port_config_version >= 1),
    ssh_user            VARCHAR(32) NOT NULL DEFAULT 'root',
    ssh_password_enc    TEXT NOT NULL DEFAULT '',                 -- AES-256-GCM 密文
    static_endpoint     JSONB,                                    -- 静态模式可选覆盖：{ ssh_host, ssh_port, ch_http_host, ch_http_port, ch_tcp_port, port_range_hint, note }
    status              VARCHAR(16) NOT NULL
                        CHECK (status IN ('PROVISIONING', 'RUNNING', 'STOPPED', 'STATIC', 'ERROR')),
    last_error          TEXT NOT NULL DEFAULT '',
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_group_environments_host_status ON group_environments(host_id, status);

-- 托管模式下同宿主机内网 IP 必须唯一（排除静态记录的空字符串）
CREATE UNIQUE INDEX uq_group_environments_host_ip
    ON group_environments(host_id, container_ip)
    WHERE container_ip <> '' AND status <> 'STATIC';
```

- **模型约束**：`LabHost` 与 `GroupEnvironment` 显式实现 `TableName()`；`lab_groups` 与 `lab_hosts` 外键使用 `ON DELETE RESTRICT`，彻底从数据库层杜绝误删已绑定环境的宿主机或小组。

---

## 四、核心基础设施与后端详细设计

### 4.1 环境变量与凭据加密（`internal/pkg/crypto/aesgcm.go`）
- 新增必填环境变量 `CREDENTIAL_ENC_KEY`（32 字节 Base64 编码密钥，独立于数据库并通过受控挂载/环境注入，纳入运维独立备份；长度不对启动直接 fail-fast 退出）。
- 加密格式：`v1:<base64(12-byte-nonce || ciphertext || 16-byte-tag)>`；解密自动剥离 `v1:` 前缀校验完整性。
- **脱敏铁律**：`ssh_password_enc` 仅在学生请求本人所属组 `GET /api/env/my` 时解密返回给当前小组成员（以及管理员单条详情核查）；管理列表、日志、错误消息与 Docker inspect 输出严禁出现明文密码。

### 4.2 纯净基础镜像与宿主机初始化脚本

1. **`deploy/images/lab-base/Dockerfile`**：
   - 基于固定版本 `ubuntu:22.04`，将 `/etc/apt/sources.list` 替换为南大校内镜像源 `https://mirrors.nju.edu.cn/ubuntu/`（或 HTTP 校内源，按机房实测调整）；
   - 仅安装 `openssh-server`, `vim`, `curl`, `wget`, `unzip`, `net-tools`, `iproute2`, `ca-certificates`；**严禁预装 JDK/Hadoop/Spark/ClickHouse/Kafka/Flink**；
   - 显式写入 `/etc/ssh/sshd_config.d/99-lab.conf`：
     ```conf
     PermitRootLogin yes
     PasswordAuthentication yes
     AllowTcpForwarding yes
     GatewayPorts no
     ```
     （保留 `AllowTcpForwarding yes` 且 `GatewayPorts no` 以支持需求 `C-07` 中学生通过 `ssh -R` 借道本机临时访问外网，且转发端口仅绑定容器内 `127.0.0.1`）。
2. **`deploy/images/lab-base/entrypoint.sh`**：
   ```sh
   #!/bin/sh
   set -eu
   mkdir -p /run/sshd /var/lib/lab-init
   if [ ! -f /var/lib/lab-init/.initialized ]; then
       if [ -z "${LAB_INIT_ROOT_PASSWORD:-}" ]; then
           echo "missing LAB_INIT_ROOT_PASSWORD" >&2
           exit 1
       fi
       printf 'root:%s\n' "$LAB_INIT_ROOT_PASSWORD" | chpasswd
       touch /var/lib/lab-init/.initialized
       chmod 600 /var/lib/lab-init/.initialized
   fi
   unset LAB_INIT_ROOT_PASSWORD
   ssh-keygen -A
   exec /usr/sbin/sshd -D -e
   ```
   - 仅首次容器启动初始化密码；后续 `start/stop/restart` 因标记文件存在而跳过，绝不覆盖学生自己修改过的密码。
   - **安全清理**：创建容器后 `LAB_INIT_ROOT_PASSWORD` 虽会留在容器初始 Env 元数据中，但 Docker API `:2376` 仅平台后端可连、学生无法执行 `docker inspect`；容器内启动后立即 `unset` 使 `/proc/1/environ` 之外的新 shell 会话不可见。
3. **`deploy/host-init/init_host.sh` 与网络隔离防火墙**：
   - 创建自定义隔离网桥：
     ```bash
     docker network create \
       --driver bridge \
       --subnet 172.28.0.0/16 \
       --gateway 172.28.0.1 \
       -o com.docker.network.bridge.name=br-lab \
       -o com.docker.network.bridge.enable_icc=false \
       lab_net
     ```
   - 准备宿主机目录：`/data/lab_groups`（权限 `700`）、`/data/public_pkgs`（只读安装包目录）、`/data/gateway/{releases/v0,current}`（写入初始空 `stream.conf` 与 `version.conf` 返回 `"v0"`）；
   - 启动单实例固定版本网关容器：`docker run -d --name lab-stream-gateway --network=host --restart=unless-stopped -v /data/gateway:/etc/nginx/gateway -v /data/gateway/base_nginx.conf:/etc/nginx/nginx.conf:ro nginx:1.27-alpine`；
   - **宿主机防火墙规则（`iptables` / `nftables` 持久化）**：
     - Docker TLS `:2376` 仅放行平台后端 IP，其余全部 `DROP`；
     - 拦截源网段 `172.28.0.0/16` 访问宿主机管理端口（宿主机 SSH `:22`、`:2376`、以及本机与其他实验宿主机的 `20000:25000` 组端口段），仅放行容器访问中心数据源 `192.168.0.216`（Hive/Kafka）及校内软件镜像源 `mirrors.nju.edu.cn`；
     - 网关回环探活端口 `127.0.0.1:18080` 仅绑定 loopback，外部与容器子网均不可达。

### 4.3 `EnvProvider` 抽象、两段式开通与崩溃收敛

```go
type EnvProvider interface {
    GetConnectionInfo(ctx context.Context, env *model.GroupEnvironment, host *model.LabHost) (*EnvConnectionDTO, error)
    Provision(ctx context.Context, group *model.LabGroup) (*model.GroupEnvironment, error)
    Start(ctx context.Context, env *model.GroupEnvironment, host *model.LabHost) error
    Stop(ctx context.Context, env *model.GroupEnvironment, host *model.LabHost) error
    Reset(ctx context.Context, env *model.GroupEnvironment, host *model.LabHost) error
    UpdatePortMappings(ctx context.Context, env *model.GroupEnvironment, host *model.LabHost, expectedVer int, mappings []PortMappingItem) error
}
```

#### A. 两段式开通（`DockerManagedProvider.Provision`）
1. **阶段 1 — PostgreSQL 短事务预占（严禁在事务内调 Docker API）**：
   - 先锁目标 `lab_groups WHERE id = ? FOR UPDATE`；校验不存在 `group_environments`（若已存在且 `status == 'PROVISIONING'`，转入下方崩溃收敛流程；若已存在其他状态返回 `409`）；
   - 按 `group_no` 过滤 `lab_hosts WHERE enabled = true AND managed = true` 且满足 `allowed_group_range` 的候选宿主机（`group_no` 上限校验 `1 <= group_no <= 250`，保证 `172.28.1.{group_no}` 与端口池合法）；
   - 按当前已占槽位数由低到高依次尝试锁定候选 `lab_hosts WHERE id = ? FOR UPDATE` 复查真实已占数（`status IN ('PROVISIONING','RUNNING','STOPPED')`）`< max_groups`（解决两组并发争抢最后 1 个名额）；全部满载则返回 `409`（`40907` `暂无可用宿主机容量，请联系管理员`）；
   - 生成 12 位加密随机密码（大小写字母 + 数字），AES-256-GCM 加密为 `ssh_password_enc`；插入 `group_environments`（`status = 'PROVISIONING'`、`container_ip = 172.28.1.{group_no}`、`base_port = 20000 + group_no*20`、`container_name = lab-group-{group_no}-env-{id}`），并临时置 `lab_groups.locked = true`（若此前未锁，在内存中记住 `lockedByThisProvision = true`）；提交短事务。
2. **阶段 2 — 事务外 Docker 建容器与 4 步网关发布**：
   - 通过宿主机 mTLS Docker Client 创建并启动容器：
     - Labels：`lab_managed=true`, `lab_env_id={env.ID}`, `lab_group_no={group.GroupNo}`；
     - HostConfig：`Binds: ["/data/lab_groups/env_{env.ID}:/workspace", "/data/public_pkgs:/opt/packages:ro"]`、`NanoCPUs: host.CPULimitCores * 1e9`、`Memory: host.MemoryLimitMB * 1024 * 1024`、`MemorySwap: Memory`、`Privileged: false`、`PidsLimit: 1024`；
     - NetworkingConfig：加入 `lab_net` 并固定 `IPv4Address: 172.28.1.{group_no}`；不绑定任何 `PortBindings`（`-p`）。
   - 调用 `StreamGateway.PublishHost(ctx, host.ID)` 写入包含该组 3 条锁定端口的新整机网关配置并完成热重载确认；
   - 短事务更新 `group_environments`：`container_id = cid`, `status = 'RUNNING'`, `last_error = ''`；确保 `lab_groups.locked = true`。
3. **失败回滚与 `PROVISIONING` 崩溃收敛**：
   - 若阶段 2 任一步失败：尽力删除已建容器、回滚网关配置、删除 `PROVISIONING` 预占行；**仅当 `lockedByThisProvision == true` 且该组无其他历史提交/环境时才恢复 `lab_groups.locked = false`**，并向前端返回清晰错误；
   - **崩溃收敛（后端启动自动扫描 + 同组重试开通触发）**：查出 `status = 'PROVISIONING'` 的记录，按标签 `lab_env_id={env.ID}` 调用 Docker `ContainerList(all=true)`：
     - 若远端容器已存在且运行正常：补执行 `PublishHost` 确认 3 条锁定映射生效后置 `status = 'RUNNING'`；
     - 若远端容器不存在或异常退出：清理远端残留容器，删除预占记录并按上述规则恢复锁状态，让小组可干净重新开通。

#### B. 保数据重置（`Reset`）
- 请求体要求传入 `{ confirm_group_name }` 且精确匹配当前组名；
- 先检查 `lab_hosts.managed == true`（否则 `403`）；
- 停止并强制删除旧 `container_id`（保留 `/data/lab_groups/env_{env.ID}` 宿主机目录不动）；
- 以**原 `host_id`、原 `env_{env.ID}` 挂载卷、原 `container_ip`、原 `base_port` 与数据库解密出的初始 `root` 密码**重新创建并启动纯净容器；
- 容器固定内网 IP 未变，现有已应用的 `port_mappings` 与 3 条锁定规则天然继续有效，无需重配；更新新 `container_id` 与 `status = 'RUNNING'`。

### 4.4 宿主机单实例 Nginx Stream 4 步串行热发布闭环（`internal/envprovider/stream_gateway.go`）

- 维护 `hostLocks sync.Map`（`hostID -> *sync.Mutex`），确保同宿主机所有开通、重置清理与 `PUT /api/env/ports` **严格串行发布**。
- **端口校验规则**（`PUT /api/env/ports`）：
  - 校验请求携带的 `port_config_version` 与 DB 当前版本一致（否则 `409` `40908` `端口配置已被同组成员更新，请刷新后重试`）；
  - 数组长度 ≤ `17`；每条 `host_port` 必须在 `[base_port + 3, base_port + 19]` 内且彼此不重复（强校验禁止传入 `base+0~2` 锁定端口或跨组端口，违者 `400`）；`container_port` 必须在 `[1, 65535]` 内；`remark` 长度 ≤ `64` 字符（备注仅存 DB，**绝不写入 Nginx 配置文件**防配置注入）。
- **四步原子发布流程**：
  1. **Step 1（DB 先写目标态）**：短事务更新 `group_environments.port_mappings`、`port_config_version = port_config_version + 1` 并原子递增 `lab_hosts.desired_config_version = vN`（记下修改前旧 `port_mappings` 以便失败回滚）；
  2. **Step 2（整机候选配置生成 + `CopyToContainer` + `nginx -t`）**：
     - 读取该宿主机下所有 `status IN ('PROVISIONING', 'RUNNING', 'STOPPED')` 的小组，生成整机 `stream.conf`（每组固定输出 3 条锁定映射 `base+0 -> ip:22`、`base+1 -> ip:8123`、`base+2 -> ip:9000` + 已校验自配槽位，纯数字插值零注入风险）；
     - 生成 `version.conf`（配置内硬编码当前版本常量，严禁读磁盘文件）：
       ```nginx
       server {
           listen 127.0.0.1:18080;
           location = /version {
               default_type text/plain;
               return 200 "v{N}";
           }
       }
       ```
     - 生成专用于预校验的 `test_nginx.conf`（直接 `include /etc/nginx/gateway/releases/v{N}/stream.conf` 与 `version.conf`）；
     - 将上述 3 个文件打成内存 tar，通过 Docker `CopyToContainer` 写入网关容器 `/etc/nginx/gateway/releases/v{N}/`；
     - 调用 Docker `Exec` 执行 `nginx -t -c /etc/nginx/gateway/releases/v{N}/test_nginx.conf`，读取 `ExecInspect.ExitCode`，非 `0` 则删除该候选目录、回滚 DB 目标态并直接返回 `500`（附带 stderr 摘要）。
  3. **Step 3（同盘原子切换 + `reload` + 回环版本常量探活）**：
     - Docker `Exec` 执行 `ln -sfn /etc/nginx/gateway/releases/v{N} /etc/nginx/gateway/current.tmp && mv -Tf /etc/nginx/gateway/current.tmp /etc/nginx/gateway/current && nginx -s reload`；
     - 随后每 `100ms`（总上限 `2s`）通过 Docker `Exec` 执行 `wget -qO- http://127.0.0.1:18080/version` 验证输出精确等于 `"v{N}"`；
     - 若超时或版本未切换（典型原因：某端口被宿主机其他进程占用导致新 Worker 绑定失败、老 Worker 继续留守），立即将 `current` 软链原子回滚至上一个已应用版本 `v{prev}` 并执行 `nginx -s reload`，同时回滚 DB 中本组 `port_mappings` 与 `desired_config_version`，向前端返回明确错误（`50002` `宿主机网关重载失败，已自动回滚至原配置`）。
  4. **Step 4（写回 `applied` 与启动对账）**：
     - 探活确认后更新 `lab_hosts.applied_config_version = vN`（并清理早于最近 5 个历史版本的 `releases/v*` 目录）；
     - **后端重启对账**：服务启动初始化阶段，对每台 `managed = true` 的宿主机执行探活读取远端 `current` 版本：若远端版本 `== desired_config_version` 但 DB `applied < desired`，直接补平 `applied = desired`；若远端版本 `!= desired`，按当前 DB 目标态重放 Step 2~4 收敛一致。

### 4.5 静态权威开关与唯一 ClickHouse 端点解析器（供阶段四直接复用）
- **静态权威开关**：`lab_hosts.managed == false` 时，`EnvProvider` 工厂路由至 `StaticManualProvider`；学生调用 `POST /api/env/{provision,start,stop,reset}` 或 `PUT /api/env/ports` 一律返回 `403`（`40302` `当前宿主机为静态分发模式，不支持自助变更容器或端口`）。
- **唯一端点解析函数**（`internal/envprovider/factory.go`）：
  ```go
  type ClickHouseEndpoint struct {
      Host     string // 托管模式=lab_hosts.ip（后端内网直连）；静态模式=static_endpoint.ch_http_host
      HTTPPort int    // 托管模式=base_port + 1；静态模式=static_endpoint.ch_http_port
      TCPPort  int    // 托管模式=base_port + 2；静态模式=static_endpoint.ch_tcp_port
  }
  func ResolveClickHouseEndpoint(ctx context.Context, groupID int64) (*ClickHouseEndpoint, error)
  ```
  - 阶段四的同步预检与在线 SQL 探针全部唯一调用此函数，彻底杜绝学生传入任意 IP/端口导致的 SSRF。

---

## 五、REST API 接口契约（新增 13 个端点）

| Method & Path | 角色 | 请求参数 | 核心响应 / 说明 |
| --- | --- | --- | --- |
| `GET /api/env/my` | `STUDENT` | 无 | 未开通返回 `{ provisioned: false, host_managed: bool }`；已开通返回模式（`MANAGED`/`STATIC`）、状态、SSH 命令、解密后的初始密码、`port_config_version`、3 条锁定映射（`locked: true`）与 17 条自配槽位 |
| `POST /api/env/provision` | `STUDENT` | 无 | 两段式开通本组纯净容器；静态模式 `40302`，容量满 `40907` |
| `POST /api/env/start` | `STUDENT` | 无 | 启动已停止容器；静态模式 `40302` |
| `POST /api/env/stop` | `STUDENT` | 无 | 停止运行中容器；静态模式 `40302` |
| `POST /api/env/reset` | `STUDENT` | `{ confirm_group_name }` | 二次确认后重建空白容器（保留 `/workspace` 与原 IP/端口）；静态模式 `40302` |
| `PUT /api/env/ports` | `STUDENT` | `{ port_config_version, mappings: [{ host_port, container_port, remark }] }` | 乐观锁 + 4 步串行热发布；返回新 `port_config_version` 与生效映射列表；静态模式 `40302` |
| `GET /api/admin/hosts` | `ADMIN` | 无 | 返回全部宿主机配置、已承载组数、`desired`/`applied` 版本与在线探活状态 |
| `POST /api/admin/hosts` | `ADMIN` | `{ name, ip, public_ip, docker_port, tls_cert_dir, base_image, managed, max_groups, allowed_group_range, cpu_limit_cores, memory_limit_mb, enabled }` | 登记宿主机（校验 `allowed_group_range` 格式） |
| `PUT /api/admin/hosts/:id` | `ADMIN` | 同上（支持切换 `managed` 与 `enabled`） | 更新宿主机配置 |
| `POST /api/admin/hosts/:id/ping` | `ADMIN` | 无 | 实测该宿主机 Docker mTLS `:2376` 连通性与网关 `/version` 状态 |
| `GET /api/admin/hosts/:id/environments` | `TA`/`ADMIN` | 无 | 查看该宿主机下所有小组容器状态、内网 IP 与端口段（**不含明文密码**） |
| `PUT /api/admin/groups/:id/static-env` | `ADMIN` | `{ host_id, base_port, ssh_user, ssh_password, static_endpoint }` | 为非托管模式小组录入/更新静态连接信息（加密存储 `ssh_password_enc`，置 `status='STATIC'`） |
| `POST /api/admin/hosts/:id/reconcile-gateway` | `ADMIN` | 无 | 手动触发单机网关配置对账与重放发布（运维排障入口） |

---

## 六、前端控制台与管理页设计

1. **`MyEnv.vue`（路由 `/my-env`，顶部导航新增入口）**：
   - 未入组时引导前往 `/my-group`；已入组未开通时展示“一键开通本组实验环境”按钮（点击后按钮防重并展示进度提示）；
   - **托管模式**：顶部展示容器状态徽章、宿主机入口、一键复制 SSH 命令（`ssh root@<public_ip> -p <base+0>`）、可显隐的初始密码复制框、启停按钮及带输入组名确认弹窗的“保留 `/workspace` 重置初始系统”按钮；下方嵌入 `PortMappingTable.vue`；
   - **静态回退模式（`managed = false`）**：只读展示管理员录入的静态入口、端口段、账号密码与说明，隐藏启停、重置与端口编辑控件。
2. **`PortMappingTable.vue`**：
   - 顶部醒目 Alert 提示：**对外暴露或参与在线评测的服务（如 ClickHouse `listen_host`、Flink `rest.bind-address`）必须监听 `0.0.0.0`，建议 HDFS RPC 使用 `8020` 避开 ClickHouse `9000`**；
   - 前 3 行固定灰色只读锁定标签（`SSH :22`、`ClickHouse HTTP :8123`、`ClickHouse TCP :9000`）；
   - 下方展示已配自由槽位与“新增映射”行（下拉仅可选当前组 `[base+3, base+19]` 中未占用的空闲宿主机端口），提交时自动附带 `port_config_version`，遇 `40908` 提示刷新最新配置。
3. **`admin/HostManage.vue`（路由 `/admin/hosts`，仅 `ADMIN`）**：
   - 宿主机表格（切换 `managed` / `enabled`、查看 `desired/applied` 版本对齐状态、点击“连通测试”或“网关对账”）、新建/编辑弹窗、静态小组凭据录入弹窗。

---

## 七、更改规模预估与子步验收规划

### 7.1 更改规模预估
- Go 后端（迁移 + `crypto` + `envprovider` + `service` + `api`）：~14 个文件，1,400 ~ 1,850 行；
- 前端（`MyEnv.vue` + `PortMappingTable.vue` + `HostManage.vue` + `api/env.ts`）：~5 个文件，700 ~ 950 行；
- 镜像与宿主机初始化脚本（`deploy/images/lab-base/` + `deploy/host-init/`）：4 个文件，200 ~ 280 行；
- **M2 总计**：约 **23 个文件，2,300 ~ 3,080 行**。

### 7.2 内部子步与验收标准

- **子步 M2-0（编码前置真机验证）**：完成 5 台宿主机清单/NAT 拓扑确认，并在 1 台真机走通基础镜像离线导入、`lab_net` 隔离、防火墙、Nginx Stream 热重载及容器内读远程 Hive + 消费远程 Kafka。
- **子步 M2-1（迁移、加密、基础镜像与宿主机脚本）**：完成 `0003` 迁移、`aesgcm.go`、`Dockerfile`、`entrypoint.sh`、`init_host.sh` 与 `EnvGroupProtector` 接入；验证密文落库、重启容器不覆盖自改密码、历史组受保护不可解锁/删组。
- **子步 M2-2（两段式开通、容量锁、重置与 4 步网关热发布）**：
  - 验收：学生网络 30s 内完成开通并 SSH 登录；两组并发争抢宿主机最后一个容量名额仅一组成功；模拟“容器已建、网关未发布时进程退出”重启后自动收敛；
  - 同机两组并发保存端口映射，3s 内新连接按新规则转发且已有 SSH 不断线；构造非法配置或目标端口已被宿主机占用时，网关不中断其他组且自动回滚报错；模拟“reload 成功、写回 `applied` 前终止后端”，重启对账后页面与实际转发一致；尝试删改 `base+0~2` 或组外端口返回 `400`。
- **子步 M2-3（静态回退、前端控制台与全链路验证）**：
  - 验收：切为 `managed = false` 后前端只读展示静态信息，直接调用启停/重置/改端口 API 均返回 `40302`；同机两学生容器互 ping 与跨组端口探测不通，容器访问宿主机 `:2376` 不通；重置容器后系统盘恢复空白且 `/workspace` 数据完整保留。
