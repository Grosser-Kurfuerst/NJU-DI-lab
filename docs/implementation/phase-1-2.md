# 阶段一、二详细实现方案（M1：认证名册、小组管理与实验内容分发）

| 文档属性 | 内容 |
| --- | --- |
| **文档版本** | v1.0 |
| **所属里程碑** | M1（合并实施系统设计中的阶段一 + 阶段二，按方案 B 推进） |
| **设计依据** | [需求文档（v1.2）](../requirements.md) · [系统设计文档（v2.3）](../system-design.md) |
| **适用范围** | 编码前可直接据以开发的详细工程规格（数据库迁移、Go 后端、Vue 3 前端、基础部署与验收） |

---

## 一、实施范围与边界

### 1.1 本里程碑覆盖需求
- **阶段一**：`FR-01.1`、`FR-01.2`、`FR-01.3`、`FR-02.1`、`FR-02.2`（人数上限、未锁退出/解散，同时封装公共 `LockGroup` 方法供后续阶段复用）、`FR-02.3`；约束与非功能：`C-01`、`C-05`、`NFR-02`（`bcrypt`、JWT 失效、RBAC、DTO 脱敏）、`NFR-05`（基础 Compose 编排）。
- **阶段二**：`FR-03.1`、`FR-03.2`、`FR-03.3`；约束与非功能：`C-07`（内网数据源地址）、`NFR-01`（常规查询 P95 ≤ 500ms）、`NFR-05`（现代桌面浏览器兼容）。

### 1.2 明确排除项（不在 M1 实现）
- 不创建 `lab_hosts`、`group_environments`（留待 M2 / 阶段三）；
- 不创建 `test_units`、`submissions` 及评测/批阅模块（留待 M3 / 阶段四+五）；
- NJU SSO 仅保留 `AuthProvider` 接口边界与默认关闭开关（`NJU_SSO_ENABLED=false`），不实现真实校方协议对接；
- 不改动 [docs/system-design.md](../system-design.md)。

---

## 二、技术栈、依赖选型与目录结构

### 2.1 核心依赖清单

| 端 | 依赖 / 版本 | 用途与选型说明 |
| --- | --- | --- |
| **后端（Go 1.23+）** | `github.com/gin-gonic/gin` | HTTP 路由与中间件 |
| | `gorm.io/gorm` + `gorm.io/driver/postgres` | ORM 数据访问（**严禁使用 `AutoMigrate` 自动建表**，统一走显式 SQL 迁移） |
| | `github.com/golang-jwt/jwt/v5` | HS256 JWT 签发与校验 |
| | `golang.org/x/crypto/bcrypt` | 密码加盐哈希（`DefaultCost`） |
| | `github.com/xuri/excelize/v2` | 解析 `.xlsx` 课程名册（阶段五导出成绩单复用） |
| | 标准库 `embed` / `log/slog` / `encoding/csv` / `net` | 内嵌 SQL 迁移、结构化日志、CSV 解析、TCP 探活 |
| **前端（Node 20+）** | `vue` 3 + `typescript` + `vite` | SPA 框架与构建 |
| | `vue-router` 4 + `pinia` + `axios` | 路由守卫、状态管理、HTTP 客户端 |
| | `element-plus` + `@element-plus/icons-vue` | 管理后台与通用表单/表格 UI |
| | `marked` + `shiki` + `dompurify` | Markdown 代码高亮渲染与严格 XSS 清洗 |
| | `pdfjs-dist` | PDF 实验文档分页缩放预览（阶段五批阅复用） |
| **基础运行环境** | `postgres:16-alpine`、`nginx:1.27-alpine` | PostgreSQL 16 数据库与前端静态托管 + `/api/` 反向代理 |

### 2.2 工程目录与新增文件清单

```txt
njudilab/
├── cmd/server/
│   └── main.go                              # 配置加载、SQL 迁移、首个 ADMIN 引导、探活启动与 HTTP 优雅退出
├── migrations/
│   ├── embed.go                             # //go:embed *.sql + 顺序迁移执行器（schema_migrations 表）
│   ├── 0001_phase1_auth_and_groups.sql      # course_roster, users, lab_groups, lab_group_members
│   └── 0002_phase2_experiments.sql          # experiments（test_unit_id 可空无 FK）
├── internal/
│   ├── config/config.go                     # 环境变量加载与启动校验
│   ├── model/
│   │   ├── user.go                          # CourseRoster, User 实体
│   │   ├── group.go                         # LabGroup, LabGroupMember 实体
│   │   └── experiment.go                    # Experiment 实体
│   ├── pkg/
│   │   ├── response/response.go             # 统一 JSON 信封与业务错误映射
│   │   ├── auth/jwt.go                      # JWT Claims、签发与解析
│   │   ├── auth/provider.go                 # AuthProvider 接口、LocalAuthProvider、NjuSsoStubProvider
│   │   ├── filestore/filestore.go           # 临时落盘校验、SHA-256 原子发布、Range/流式受控读取
│   │   └── probe/datasource.go              # 30s 定时 TCP 探活（Hive + Kafka）与内存快照
│   ├── service/
│   │   ├── bootstrap_service.go             # 空库一次性首个 ADMIN 初始化
│   │   ├── auth_service.go                  # 注册（双字段名册核验）、登录、登出、资料/密码维护
│   │   ├── admin_user_service.go            # 名册幂等导入、用户管理、角色变更、重置密码
│   │   ├── group_service.go                 # 并发建组/入组/退组交接、LockGroup 公共方法、助教干预与水印导入
│   │   └── experiment_service.go            # 实验 CRUD、SubmissionChecker 扩展点、PDF/附件上传替换
│   └── api/
│       ├── router.go                        # Gin 路由装配、CORS、统一异常恢复
│       ├── middleware/auth.go               # JWT 校验（含 DB auth_version 核验）与 RBAC 角色守卫
│       ├── auth_handler.go                  # /api/auth/* 与 /api/user/*
│       ├── admin_user_handler.go            # /api/admin/roster/* 与 /api/admin/users/*
│       ├── group_handler.go                 # /api/groups/*
│       ├── admin_group_handler.go           # /api/admin/groups/*
│       ├── experiment_handler.go            # /api/experiments/* 与 /api/datasource/status
│       └── admin_experiment_handler.go      # /api/admin/experiments/*
├── web/
│   ├── package.json / vite.config.ts / tsconfig.json
│   └── src/
│       ├── main.ts / App.vue
│       ├── api/{http.ts,auth.ts,group.ts,experiment.ts,admin.ts}
│       ├── stores/{auth.ts,group.ts}
│       ├── router/index.ts                  # 路由表与认证/角色守卫
│       ├── layouts/MainLayout.vue           # 顶部导航栏 + 个人资料抽屉挂载
│       ├── components/
│       │   ├── UserProfileDrawer.vue        # 资料查看（real_name 只读）、改昵称/邮箱/密码
│       │   ├── DataSourceCard.vue           # Hive/Kafka 探活状态 + 本组 Kafka 参数一键复制
│       │   ├── MarkdownViewer.vue           # marked + shiki + DOMPurify + 代码块一键复制
│       │   └── PdfViewer.vue                # pdfjs-dist 分段加载、翻页、缩放（阶段五复用）
│       └── views/
│           ├── Login.vue                    # 登录 / 注册（学号 + 真实姓名 + 昵称 + 邮箱 + 密码）
│           ├── ExperimentList.vue           # 分阶段实验卡片列表
│           ├── ExperimentDetail.vue         # 数据源卡片 + MD/PDF 切换阅读 + 附件下载
│           ├── MyGroup.vue                  # 建组、开放小组列表/按组号加入、队友展示与未锁退组
│           └── admin/
│               ├── UserManage.vue           # Tab1 课程名册导入检索 / Tab2 用户管理、改角色、重置密码
│               ├── GroupManage.vue          # 全班小组总览、强制建组、调人、锁/解锁、导入水印
│               └── ExperimentManage.vue     # 实验 CRUD、Markdown 编辑、PDF 与附件独立上传
└── deploy/
    ├── docker-compose.yml                   # postgres + backend + nginx（文件卷仅挂载给 backend）
    ├── backend.Dockerfile                   # Go 多阶段构建
    ├── frontend.Dockerfile                  # Node 构建 + nginx:1.27-alpine 托管
    └── nginx.conf                           # SPA fallback + /api/ 反代 + 上传体上限配置
```

---

## 三、数据库迁移与 Schema 详细设计

采用显式 SQL 迁移文件（内嵌于 Go 二进制），启动时在事务中按文件名顺序执行未应用脚本并记录至 `schema_migrations(version VARCHAR(64) PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW())`。

### 3.1 `migrations/0001_phase1_auth_and_groups.sql`

```sql
CREATE TABLE course_roster (
    id          BIGSERIAL PRIMARY KEY,
    student_id  VARCHAR(32) NOT NULL UNIQUE,
    real_name   VARCHAR(64) NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE users (
    id            BIGSERIAL PRIMARY KEY,
    student_id    VARCHAR(32) NOT NULL UNIQUE,
    real_name     VARCHAR(64) NOT NULL,
    username      VARCHAR(64) NOT NULL,
    email         VARCHAR(128) NOT NULL DEFAULT '',
    password_hash TEXT,
    auth_source   VARCHAR(16) NOT NULL DEFAULT 'LOCAL'
                  CHECK (auth_source IN ('LOCAL', 'NJU_SSO')),
    role          VARCHAR(16) NOT NULL DEFAULT 'STUDENT'
                  CHECK (role IN ('STUDENT', 'TA', 'ADMIN')),
    auth_version  INT NOT NULL DEFAULT 1 CHECK (auth_version >= 1),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_users_local_password
        CHECK (auth_source <> 'LOCAL' OR (password_hash IS NOT NULL AND length(password_hash) > 0))
);

CREATE TABLE lab_groups (
    id                  BIGSERIAL PRIMARY KEY,
    group_no            INT NOT NULL UNIQUE CHECK (group_no > 0),
    name                VARCHAR(64) NOT NULL,
    leader_id           BIGINT REFERENCES users(id) ON DELETE SET NULL,
    locked              BOOLEAN NOT NULL DEFAULT FALSE,
    expected_watermarks JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE lab_group_members (
    id             BIGSERIAL PRIMARY KEY,
    group_id       BIGINT NOT NULL REFERENCES lab_groups(id) ON DELETE CASCADE,
    user_id        BIGINT NOT NULL UNIQUE REFERENCES users(id) ON DELETE CASCADE,
    default_weight NUMERIC(5,2) NOT NULL DEFAULT 1.00,
    joined_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_lab_group_members_group_id ON lab_group_members(group_id);
```

### 3.2 `migrations/0002_phase2_experiments.sql`

```sql
CREATE TABLE experiments (
    id                  BIGSERIAL PRIMARY KEY,
    category            VARCHAR(64) NOT NULL,
    title               VARCHAR(128) NOT NULL,
    description         TEXT NOT NULL DEFAULT '',
    markdown_content    TEXT NOT NULL DEFAULT '',
    pdf_path            VARCHAR(255) NOT NULL DEFAULT '',
    pdf_filename        VARCHAR(255) NOT NULL DEFAULT '',
    attachment_path     VARCHAR(255) NOT NULL DEFAULT '',
    attachment_filename VARCHAR(255) NOT NULL DEFAULT '',
    eval_mode           VARCHAR(16) NOT NULL DEFAULT 'BOTH'
                        CHECK (eval_mode IN ('ONLINE', 'OFFLINE', 'BOTH')),
    auto_max_score      NUMERIC(6,2) NOT NULL DEFAULT 60.00 CHECK (auto_max_score >= 0),
    manual_max_score    NUMERIC(6,2) NOT NULL DEFAULT 40.00 CHECK (manual_max_score >= 0),
    score_cap           NUMERIC(6,2) CHECK (score_cap IS NULL OR score_cap > 0),
    deadline            TIMESTAMPTZ,
    -- 仅建可空列；阶段四迁移 test_units 后再通过 ALTER TABLE 添加外键约束
    test_unit_id        BIGINT NULL,
    archived            BOOLEAN NOT NULL DEFAULT FALSE,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_experiments_category_archived ON experiments(archived, category, id);
```

---

## 四、后端核心模块详细设计

### 4.1 环境变量配置与首个 `ADMIN` 引导

| 环境变量 | 默认值 / 必填 | 说明 |
| --- | --- | --- |
| `HTTP_ADDR` | `:8080` | 后端监听地址 |
| `DB_DSN` | **必填** | PostgreSQL DSN（如 `postgres://...`） |
| `JWT_SECRET` | **必填（≥ 32 字节）** | JWT HS256 签名密钥 |
| `JWT_TTL_HOURS` | `24` | JWT 有效期（小时） |
| `INIT_ADMIN_STUDENT_ID` | 可选（首次启动建议配） | 空库引导首个管理员账号的登录工号/学号 |
| `INIT_ADMIN_NAME` | `系统管理员` | 首个管理员姓名 |
| `INIT_ADMIN_PASSWORD` | 可选（与学号同时配，≥ 8 位） | 首个管理员初始密码 |
| `GROUP_MAX_MEMBERS` | `4` | 每组最大成员数（允许 1~10） |
| `FILE_STORAGE_DIR` | `/data/files` | 本地文件存储根目录（仅后端容器挂载） |
| `MAX_PDF_SIZE_MB` | `50` | 实验 PDF 文档上传上限 |
| `MAX_ATTACHMENT_SIZE_MB` | `200` | 实验附件包上传上限 |
| `HIVE_ADDR` | `192.168.0.216:10000` | 远程 Hive 探活地址 |
| `KAFKA_ADDR` | `192.168.0.216:9092` | 远程 Kafka 探活地址 |
| `DATASOURCE_PROBE_INTERVAL_SEC` | `30` | 数据源 TCP 探活周期 |
| `NJU_SSO_ENABLED` | `false` | NJU SSO 开关（M1 固定默认关闭） |

- **首个 `ADMIN` 一次性引导逻辑**（`internal/service/bootstrap_service.go`）：
  1. 启动完成 SQL 迁移后调用 `EnsureInitialAdmin(ctx)`；
  2. 查询 `SELECT COUNT(1) FROM users WHERE role = 'ADMIN'`；若 `count > 0` 直接返回（绝不覆盖现有管理员）；
  3. 若 `count == 0` 且同时配置了非空的 `INIT_ADMIN_STUDENT_ID` 与 `INIT_ADMIN_PASSWORD`（≥ 8 位），则用 `bcrypt` 哈希密码直接写入 `users`（`role='ADMIN'`, `auth_source='LOCAL'`, 不依赖 `course_roster`）并打印 `slog.Info` 日志；若未配置则打印 `slog.Warn` 提示需配置环境变量引导管理员。

### 4.2 双轨认证、JWT 失效与 RBAC 中间件

- **接口抽象**（`internal/pkg/auth/provider.go`）：
  ```go
  type AuthProvider interface {
      Name() string
      Authenticate(ctx context.Context, req LoginRequest) (*model.User, error)
  }
  ```
  - `LocalAuthProvider`：按 `student_id` 查询 `users`（要求 `auth_source = 'LOCAL'`）并调用 `bcrypt.CompareHashAndPassword`。
  - `NjuSsoStubProvider`：`NJU_SSO_ENABLED=false` 时 `/api/auth/sso/{login,callback}` 统一返回 `501 Not Implemented`（`NJU SSO 暂未启用`）。
- **注册校验流程**（`POST /api/auth/register`）：
  1. 对 `student_id`、`real_name`、`username`、`email` 去首尾空格；校验密码长度 `8 ~ 72` 位（符合 `bcrypt` 上限）；
  2. 查询 `course_roster WHERE student_id = ?`，若不存在或 `roster.RealName != req.RealName`，统一返回 `400`（`学号与真实姓名不匹配课程名册，请核对后重试`）；
  3. 写入 `users`（`real_name` 强制取 `roster.RealName`，`role = 'STUDENT'`，`auth_source = 'LOCAL'`，`auth_version = 1`）；捕获 `student_id` 唯一冲突返回 `409`（`该学号已注册，如有异常请联系助教或管理员重置密码`）。
- **JWT 鉴权与即时失效**（`internal/api/middleware/auth.go`）：
  - Claims 结构体：`{ uid, student_id, role, auth_version, exp, iat }`；
  - 鉴权中间件从 `Authorization: Bearer <token>` 解析并验证签名与过期时间后，按 `uid` 查 `users`（主键查询，PG 耗时 < 1ms）核对 **`user.AuthVersion == claims.AuthVersion`**，并将数据库中最新的 `user` 对象注入 `gin.Context`；
  - 触发 `auth_version = auth_version + 1` 的 4 个动作：**用户登出**、**用户修改密码**、**管理员变更用户角色**、**管理员重置用户密码**，立即令该用户所有端旧 JWT 失效返回 `401`。
- **RBAC 权限边界**：

| 路由分组 | `STUDENT` | `TA` | `ADMIN` |
| --- | :---: | :---: | :---: |
| `/api/user/*`, `/api/groups/*`, `/api/experiments/*` (读), `/api/datasource/status` | ✅ | ✅ | ✅ |
| `/api/admin/groups/*`（全班小组、强制建组/调人/锁解锁/导水印） | ❌ | ✅ | ✅ |
| `/api/admin/roster/*`, `/api/admin/users/*`（名册导入、用户/角色/重置密码） | ❌ | ❌ | ✅ |
| `/api/admin/experiments/*`（实验增删改、PDF/附件上传） | ❌ | ❌ | ✅ |

### 4.3 课程名册幂等导入（`internal/service/admin_user_service.go`）
- 接收 `.csv`（≤ 5MB，自动剥离 UTF-8 BOM `\xEF\xBB\xBF`）或 `.xlsx`（≤ 5MB，读取第一个工作表）；
- 表头识别（大小写与空格不敏感）：第一列匹配 `student_id` / `学号`，第二列匹配 `real_name` / `姓名`；
- 校验：跳过全空行；任意有效行缺学号或姓名为空、或单文件内同一学号对应不同姓名时直接返回 `400` 并给出行号（整批回滚，不写入脏数据）；
- 单事务执行幂等 `UPSERT`：
  1. 批量 `INSERT INTO course_roster (student_id, real_name) VALUES ... ON CONFLICT (student_id) DO UPDATE SET real_name = EXCLUDED.real_name, updated_at = NOW()`；
  2. 同步更正已注册用户真名：`UPDATE users u SET real_name = r.real_name, updated_at = NOW() FROM course_roster r WHERE u.student_id = r.student_id AND u.real_name <> r.real_name`；
  3. 返回 `{ total, inserted, updated, synced_users }`。

### 4.4 实验小组并发一致性设计（`internal/service/group_service.go`）

所有涉及组成员变更的写操作均在短事务内执行，严格遵循以下锁顺序避免死锁：

1. **学生建组（`CreateGroup`）**：
   - 事务内先执行 `SELECT pg_advisory_xact_lock(hashtext('lab_groups_alloc_no'))` 串行分配组号；
   - 校验当前用户不在 `lab_group_members` 中（否则 `409`）；
   - 计算最小可用正整数 `group_no`：
     ```sql
     SELECT COALESCE(MIN(s.n), 1)
     FROM generate_series(1, (SELECT COALESCE(MAX(group_no), 0) + 1 FROM lab_groups)) AS s(n)
     WHERE NOT EXISTS (SELECT 1 FROM lab_groups g WHERE g.group_no = s.n);
     ```
   - 插入 `lab_groups(group_no, name, leader_id)` 与 `lab_group_members(group_id, user_id)`；提交事务。
2. **学生入组（`JoinGroup`）**：
   - 支持传 `group_id` 或 `group_no`；
   - 事务内 `SELECT * FROM lab_groups WHERE ... FOR UPDATE`；不存在返回 `404`，`locked = true` 返回 `409`（`该小组已锁定，请联系助教调整`）；
   - 在行锁内统计 `SELECT COUNT(1) FROM lab_group_members WHERE group_id = ?`，若 `>= GROUP_MAX_MEMBERS` 返回 `409`（`该小组人数已达上限`）；
   - 插入 `lab_group_members(group_id, user_id)`；若触发 `user_id` 唯一索引冲突则返回 `409`（`您已加入其他小组`）。
3. **学生退组（`LeaveGroup`）**：
   - 先查用户所属 `group_id`，再对 `lab_groups` 执行 `FOR UPDATE`；
   - 若 `locked = true` 返回 `409`；删除该成员记录后查剩余成员（`ORDER BY joined_at ASC, id ASC`）；
   - 若剩余成员数为 `0`：直接 `DELETE FROM lab_groups WHERE id = ?`（解散空组）；
   - 若原组长退出且组内仍有成员：更新 `lab_groups.leader_id = remaining[0].UserID`。
4. **公共锁组方法（供 M2/M3 复用）**：
   - 提供 `LockGroupTx(tx *gorm.DB, groupID int64) error`：在调用方事务内对小组加 `FOR UPDATE` 并执行 `UPDATE lab_groups SET locked = true, updated_at = NOW() WHERE id = ?`。
5. **助教后台干预**：
   - **开放列表脱敏**：学生侧 `GET /api/groups` 仅序列化 `PublicGroupDTO`（`id, group_no, name, member_count, max_members, locked, leader_name`），**结构体内不包含 `expected_watermarks` 字段**；
   - **调人（`MoveMember`）**：支持 `target_group_id = null`（移出小组）或指定目标组；单事务内将涉及的 `source_group_id` 与 `target_group_id` **按 ID 升序加 `FOR UPDATE` 行锁**防死锁；无视 `locked` 状态完成成员迁移；若迁出者为原组组长，顺位指定原组剩余最早成员为新组长（原组变空则置 `leader_id = NULL`，**不自动删除小组**，避免误删已绑定资源的历史组；目标组原为空则顺带将该成员设为组长）；
   - **删除小组（`DELETE /api/admin/groups/:id`）**：仅允许删除 `locked = false` 且当前成员数为 `0` 的空组（其余返回 `409`），保护未来已开通容器/已有提交的组号不被误删复用；
   - **批量导入 Kafka 水印（`POST /api/admin/groups/watermarks/import`）**：支持 JSON 数组 `[{ "group_no": 1, "watermarks": ["msg1", "msg2"] }]` 或 CSV（`group_no,watermark` 多行自动按 `group_no` 聚合去重）；事务内先校验全部 `group_no` 存在（缺失直接 `400` 返回缺失组号列表），再批量覆盖更新 `lab_groups.expected_watermarks`。

### 4.5 实验内容管理与受控本地文件存储（`internal/pkg/filestore` & `internal/service/experiment_service.go`）

1. **受控文件存储（`internal/pkg/filestore/filestore.go`）**：
   - 存储布局：
     - 临时上传目录：`${FILE_STORAGE_DIR}/.tmp/`
     - 正式文件目录：`${FILE_STORAGE_DIR}/experiments/{exp_id}/{sha256}{ext}`
   - **安全写入（`Save`）**：
     - 使用 `io.LimitReader(src, maxBytes+1)` 流式写入临时文件并同步计算 SHA-256；超限立即删除临时文件返回 `413`；
     - 校验扩展名白名单 + 读取前 512 字节核验文件头魔数：
       - PDF：`.pdf` 且头部为 `%PDF-`；
       - 附件包：`.zip`（`PK\x03\x04` / `PK\x05\x06`）或 `.tar.gz` / `.tgz`（`\x1f\x8b`）；
     - 校验通过后 `os.MkdirAll` + `os.Rename` 原子移入正式目录，返回相对存储路径（如 `experiments/1/ab12...ef.pdf`，不存绝对路径便于卷迁移）。
   - **受控读取（`ServeFile`）**（阶段五 PDF 报告与源码下载直接复用）：
     - 将相对路径拼接 `${FILE_STORAGE_DIR}` 后做 `filepath.Clean` 并校验 `strings.HasPrefix(absPath, rootDir+string(os.PathSeparator))` 防路径穿越；
     - PDF 预览调用标准库 `http.ServeContent`（自动支持 `Accept-Ranges: bytes` 与 `206 Partial Content`，保障 `pdfjs-dist` 分段流式翻页），设置 `Content-Type: application/pdf`、`Content-Disposition: inline`、`X-Content-Type-Options: nosniff`；
     - 附件下载使用 `Content-Disposition: attachment; filename*=UTF-8''<escaped>` 正确处理中文文件名。
   - **隔离要求**：`deploy/docker-compose.yml` 中 `${FILE_STORAGE_DIR}` **只挂载给 `backend` 容器，严禁挂载给 `nginx` 或暴露静态目录**。
2. **实验删除扩展点（解耦阶段四 `submissions` 表）**：
   - 定义轻量接口 `type SubmissionChecker interface { HasSubmissions(ctx context.Context, experimentID int64) (bool, error) }`；
   - M1 默认注入 `NoopSubmissionChecker`（恒返回 `false`），允许管理员直接物理删除无提交实验并清理对应本地文件；M3（阶段四）建好 `submissions` 表后替换为真实实现，有提交的实验自动转为 `archived = true` 归档，零返工。

### 4.6 远程数据源 30s 定时探活（`internal/pkg/probe/datasource.go`）
- 结构体：`ProbeResult { Name, Addr string; Online bool; LatencyMs int64; CheckedAt time.Time; Error string }`；
- 启动时执行首轮探活，随后后台 Goroutine 按 `DATASOURCE_PROBE_INTERVAL_SEC`（默认 `30s`）并发对 `HIVE_ADDR` 与 `KAFKA_ADDR` 执行 `net.DialTimeout("tcp", addr, 2*time.Second)` 并立即关闭连接，更新 `sync.RWMutex` 保护的快照；
- `GET /api/datasource/status` 直接读取内存快照，结合当前登录用户所属小组 `group_no` 计算并返回 `group_kafka_consumer_group: fmt.Sprintf("group_student_%02d", groupNo)`（未入组返回 `""`）。

---

## 五、REST API 接口契约

### 5.1 统一响应格式与错误码

```json
// 成功响应（HTTP 200 / 201）
{ "code": 0, "message": "ok", "data": { ... } }

// 错误响应（HTTP 400 / 401 / 403 / 404 / 409 / 413 / 500 / 501）
{ "code": 40901, "message": "该小组人数已达上限", "data": null }
```

### 5.2 接口清单（共 35 个接口）

#### A. 认证与个人资料

| Method & Path | 角色 | 请求参数 | 核心响应 / 说明 |
| --- | --- | --- | --- |
| `POST /api/auth/register` | 公开 | `{ student_id, real_name, username, email, password }` | 校验 `student_id + real_name` 匹配名册；`201` 返回用户摘要（不含密码哈希） |
| `POST /api/auth/login` | 公开 | `{ student_id, password }` | 返回 `{ token, expires_at, user }` |
| `POST /api/auth/logout` | 已登录 | 无 | 递增 `users.auth_version`，立即失效全部旧 JWT |
| `GET /api/auth/sso/login` | 公开 | 无 | `NJU_SSO_ENABLED=false` 返回 `501` |
| `GET /api/auth/sso/callback` | 公开 | Query | `NJU_SSO_ENABLED=false` 返回 `501` |
| `GET /api/user/me` | 已登录 | 无 | 返回 `{ id, student_id, real_name, username, email, role, auth_source, group }` |
| `PUT /api/user/profile` | 已登录 | `{ username, email }` | 仅允许改显示昵称与邮箱，严禁修改 `real_name`/`student_id`/`role` |
| `PUT /api/user/password` | 已登录 | `{ old_password, new_password }` | 校验原密码、新密码 ≥ 8 位，递增 `auth_version` 并签发新 `token` 返回 |

#### B. 课程名册与用户管理（仅 `ADMIN`）

| Method & Path | 角色 | 请求参数 | 核心响应 / 说明 |
| --- | --- | --- | --- |
| `POST /api/admin/roster/import` | `ADMIN` | `multipart/form-data` (`file`: `.csv`/`.xlsx`) | 幂等导入名册并同步已绑定用户 `real_name`，返回 `{ total, inserted, updated, synced_users }` |
| `GET /api/admin/roster` | `ADMIN` | Query: `keyword`, `registered` (`all`/`yes`/`no`), `page`, `page_size` | 分页返回名册列表及是否已注册状态 |
| `GET /api/admin/users` | `ADMIN` | Query: `keyword`, `role`, `page`, `page_size` | 分页返回全量用户列表（不含 `password_hash`） |
| `POST /api/admin/users` | `ADMIN` | `{ student_id, real_name, username, email, password, role }` | 管理员手动创建账号（可创建 `STUDENT`/`TA`/`ADMIN`） |
| `PUT /api/admin/users/:id/role` | `ADMIN` | `{ role }` | 变更角色并递增 `auth_version`；禁止降权系统最后一个 `ADMIN` |
| `POST /api/admin/users/:id/reset-password` | `ADMIN` | `{ new_password }` | 重置指定用户密码并递增 `auth_version`（处理异常抢注/忘密） |

#### C. 实验小组管理

| Method & Path | 角色 | 请求参数 | 核心响应 / 说明 |
| --- | --- | --- | --- |
| `GET /api/groups` | 已登录 | Query: `only_open=true/false` | 返回 `PublicGroupDTO[]`（**严格不含 `expected_watermarks`**） |
| `GET /api/groups/my` | 已登录 | 无 | 未入组返回 `null`；已入组返回组信息、成员列表、`kafka_group_id`（不含水印答案） |
| `POST /api/groups/create` | 已登录 | `{ name }` | 事务分配最小可用 `group_no`，返回新小组详情 |
| `POST /api/groups/join` | 已登录 | `{ group_id }` 或 `{ group_no }` | 行锁校验上限与未锁定，返回加入后的小组详情 |
| `POST /api/groups/leave` | 已登录 | 无 | 未锁定可退组；自动处理组长顺位交接或空组解散 |
| `GET /api/admin/groups` | `TA`/`ADMIN` | Query: `keyword`, `locked` | 返回全班小组列表（含成员明细与水印条数/内容） |
| `POST /api/admin/groups` | `TA`/`ADMIN` | `{ name, member_user_ids? }` | 助教强制建组（可建空组或同时编入成员） |
| `POST /api/admin/groups/move-member` | `TA`/`ADMIN` | `{ user_id, target_group_id }` | `target_group_id=null` 移出小组；升序加行锁防死锁，支持锁定组调人 |
| `PUT /api/admin/groups/:id/lock` | `TA`/`ADMIN` | `{ locked: bool }` | 手动锁定或解锁小组 |
| `DELETE /api/admin/groups/:id` | `TA`/`ADMIN` | 无 | 仅允许删除 `locked=false` 且 0 成员的空组，否则 `409` |
| `POST /api/admin/groups/watermarks/import` | `TA`/`ADMIN` | JSON 数组或 `multipart/form-data` CSV | 按 `group_no` 批量导入/覆盖 `expected_watermarks` |

#### D. 实验内容、受控文件与数据源探活

| Method & Path | 角色 | 请求参数 | 核心响应 / 说明 |
| --- | --- | --- | --- |
| `GET /api/experiments` | 已登录 | Query: `category`, `include_archived` (仅管理端) | 返回实验列表（默认过滤 `archived=true`，按 `category, id` 排序） |
| `GET /api/experiments/:id` | 已登录 | 无 | 返回实验详情（含 `markdown_content`、是否有 PDF/附件标志及文件名） |
| `GET /api/experiments/:id/pdf` | 已登录 | 无（支持 `Range` 头） | `http.ServeContent` 分段返回 PDF 流 |
| `GET /api/experiments/:id/attachment` | 已登录 | 无 | 流式下载附件包（`Content-Disposition: attachment`） |
| `GET /api/datasource/status` | 已登录 | 无 | 返回 Hive/Kafka 探活快照 + 当前学生所属组 `kafka_group_id` |
| `POST /api/admin/experiments` | `ADMIN` | `{ category, title, description, markdown_content, eval_mode, auto_max_score, manual_max_score, score_cap, deadline }` | 创建实验元数据（`201`） |
| `PUT /api/admin/experiments/:id` | `ADMIN` | 同上（支持修改 `archived`） | 更新实验元数据 |
| `DELETE /api/admin/experiments/:id` | `ADMIN` | 无 | M1 物理删除并清理本地文件（预留 `SubmissionChecker` 扩展点） |
| `POST /api/admin/experiments/:id/pdf` | `ADMIN` | `multipart/form-data` (`file`: `.pdf`) | 校验 `%PDF-` 魔数与体积后原子保存并替换旧文件 |
| `POST /api/admin/experiments/:id/attachment` | `ADMIN` | `multipart/form-data` (`file`: `.zip`/`.tar.gz`) | 校验魔数与体积后原子保存并替换旧文件 |

*(注：以上共 35 个精细端点，将 `reset-password`、独立 PDF/附件上传与名册查询拆分清楚，前后端联调职责更单一明确。)*

---

## 六、前端路由、状态与安全渲染设计

### 6.1 路由表与权限守卫（`web/src/router/index.ts`）

| 路径 | 页面组件 | 访问权限 | 说明 |
| --- | --- | --- | --- |
| `/login` | `Login.vue` | 公开 | 登录 / 双字段注册切换；已登录自动跳转 `/experiments` |
| `/experiments` | `ExperimentList.vue` | 已登录 | 按分类展示实验卡片、截止时间、分值与评测模式标签 |
| `/experiments/:id` | `ExperimentDetail.vue` | 已登录 | 数据源状态卡片 + MD/PDF 切换阅读 + 附件下载 |
| `/my-group` | `MyGroup.vue` | 已登录 | 未入组：建组 + 开放小组列表/按组号加入；已入组：展示组号、Kafka 参数、成员与退组 |
| `/admin/groups` | `admin/GroupManage.vue` | `TA` / `ADMIN` | 全班小组、强制建组、调人、锁/解锁、批量导入 Kafka 水印 |
| `/admin/users` | `admin/UserManage.vue` | 仅 `ADMIN` | Tab1 课程名册导入与状态检索；Tab2 用户列表、手动建号、改角色、重置密码 |
| `/admin/experiments` | `admin/ExperimentManage.vue` | 仅 `ADMIN` | 实验 CRUD、Markdown 编辑预览、PDF/附件独立上传替换与进度条 |

- **Axios 拦截器**（`web/src/api/http.ts`）：自动附加 `Authorization: Bearer <token>`；收到 `401` 时清空 Pinia/localStorage 令牌并跳转 `/login`；收到 `403` 弹出无权限提示；展示后端 `message`。

### 6.2 关键前端组件实现要点
1. **`MarkdownViewer.vue`（防 XSS + 一键复制）**：
   - `marked` 渲染 HTML → 代码块使用 `shiki` 高亮并包裹带“复制”按钮的容器 → **所有 HTML 经 `DOMPurify.sanitize` 严格过滤**（禁用 `<script>`、`on*` 事件、`javascript:` 链接）后再挂载 `v-html`；
   - 复制按钮优先使用 `navigator.clipboard.writeText`，在非 HTTPS 校内 IP 环境下自动降级到 `document.execCommand('copy')`（**关键实用细节**：校内无证书 HTTP 环境 `navigator.clipboard` 不可用）。
2. **`PdfViewer.vue`（分段流式预览，供阶段五批阅直接复用）**：
   - 使用 `pdfjs-dist` 配置 `httpHeaders: { Authorization: 'Bearer ' + token }` 携带 JWT 请求 `/api/experiments/:id/pdf`（配合后端 `Range` 分段返回，大 PDF 首屏秒开）；支持上一页/下一页、跳页、缩放与适应宽度。
3. **`UserProfileDrawer.vue`**：
   - `student_id` 与 `real_name` 明确渲染为只读字段；改密成功后用后端返回的新 `token` 替换本地存储，保证当前端无缝续期而其他端立即下线。

---

## 七、更改规模预估与内部子步实施规划

### 7.1 更改规模预估

| 模块 | 预估新增文件数 | 预估代码行数 (LOC) |
| --- | --- | --- |
| Go 后端（`cmd/` + `migrations/` + `internal/`） | ~28 个文件 | 2,300 ~ 2,900 行 |
| Vue 3 + TS 前端（`web/src/` + 配置文件） | ~23 个文件 | 2,000 ~ 2,600 行 |
| 部署与容器编排（`deploy/`） | 4 个文件 | 180 ~ 240 行 |
| **M1 总计** | **约 55 个文件** | **约 4,500 ~ 5,700 行** |

### 7.2 内部 4 个增量实施子步与验收标准

按“每完成一个子步即可独立编译、测试与 Git 提交”的原则拆分：

#### 子步 M1-1：工程脚手架、SQL 迁移与认证/名册底座
- **改动点**：`deploy/docker-compose.yml`（Postgres）、`cmd/server/main.go`、`migrations/embed.go`、`migrations/0001_phase1_auth_and_groups.sql`、`internal/config/`、`internal/model/user.go`、`internal/pkg/{response,auth}/`、`internal/service/{bootstrap,auth,admin_user}_service.go`、`internal/api/{router,middleware/auth,auth_handler,admin_user_handler}.go`。
- **覆盖需求**：`FR-01.1`、`FR-01.2`、`FR-01.3`、`NFR-02`（`bcrypt`/JWT 失效/RBAC）。
- **明确验收条件**：
  1. 空库启动自动完成 `0001` 迁移并依据环境变量创建首个 `ADMIN`；重启后幂等跳过不覆盖；
  2. `ADMIN` 导入 CSV/XLSX 名册成功，重复导入更正姓名能同步更新已注册用户 `real_name`；
  3. 错学号或错姓名注册被 `400` 拦截，匹配名册注册成功且无法修改 `real_name`；
  4. 登出、改密、管理员改角色、管理员重置密码后，旧 JWT 立即被拒返回 `401`；
  5. `TA` 请求 `/api/admin/users`、`/api/admin/roster/import` 均返回 `403`。

#### 子步 M1-2：实验小组管理与并发安全（含助教干预与水印导入）
- **改动点**：`internal/model/group.go`、`internal/service/group_service.go`、`internal/api/{group_handler,admin_group_handler}.go` 及对应并发集成测试 `group_service_test.go`。
- **覆盖需求**：`FR-02.1`、`FR-02.2`、`FR-02.3`、`C-05`。
- **明确验收条件**：
  1. 编写 Go 并发集成测试：10 个 goroutine 并发建组获得互不重复且连续的 `group_no`（`1..10`）；
  2. 2 个 goroutine 并发抢占小组最后 1 个名额，严格仅 1 人成功、另 1 人返回 `409`；同一用户并发加入两个不同小组仅 1 次成功；
  3. 未锁定组长退组后自动顺位交接给最早入组成员，最后一人退组自动解散空组；已锁定小组退组返回 `409`；
  4. 学生请求 `GET /api/groups` 与 `GET /api/groups/my` 的 JSON 响应完全不包含 `expected_watermarks`；
  5. `TA` 可强制建组、跨锁定组调人（无死锁）、锁/解锁小组及批量导入 Kafka 水印预期集。

#### 子步 M1-3：实验内容分发、受控文件流与数据源探活
- **改动点**：`migrations/0002_phase2_experiments.sql`、`internal/model/experiment.go`、`internal/pkg/{filestore,probe}/`、`internal/service/experiment_service.go`、`internal/api/{experiment_handler,admin_experiment_handler}.go`。
- **覆盖需求**：`FR-03.1`、`FR-03.2`、`FR-03.3`、`NFR-01`（查询 P95 ≤ 500ms）。
- **明确验收条件**：
  1. 从空库连续执行 `0001` → `0002` 迁移成功（不依赖 `test_units` 或 `submissions` 表），管理员完成实验创建、编辑、删除闭环；
  2. 伪造 `.pdf` 后缀的文本文件上传被魔数校验 `400` 拦截，超体积上传返回 `413`；合法 PDF 上传后接口响应支持 `Range: bytes=0-1023` 返回 `206 Partial Content`；中文名附件下载头编码正确；
  3. 30s 定时探活准确反映本地 mock TCP 端口开/关状态，`GET /api/datasource/status` 带出已入组学生的 `group_student_XX`；
  4. 本地压测常规查询接口（`GET /api/experiments`、`GET /api/groups`、`GET /api/datasource/status`）50 并发下 P95 响应 ≤ 500ms。

#### 子步 M1-4：Vue 3 前端全套视图、全栈 Compose 编排与端到端联调
- **改动点**：`web/` 全部页面与组件、`deploy/{backend.Dockerfile,frontend.Dockerfile,nginx.conf,docker-compose.yml}`。
- **覆盖需求**：M1 全部前后端闭环、`NFR-05`。
- **明确验收条件**：
  1. 单份 `docker compose up --build` 在干净环境一键拉起 `postgres + backend + nginx`，且通过 Nginx 直接访问 `/data/files/...` 无法获取任何本地文件；
  2. 在浏览器端完整走通：管理员导入名册 → 两名学生双字段注册 → 建组与按列表/组号入组 → 管理员发布含代码块、PDF 和附件包的《数据集成作业三》→ 学生浏览实验页（验证 `<script>alert(1)</script>` 被 XSS 清洗、代码块高亮与一键复制、PDF 分页预览、附件下载、数据源卡片展示 `group_student_01`）；
  3. `TA` 登录后仅见小组管理菜单，无法访问用户/名册与实验管理页；强行访问路由或 API 均被拦截。
