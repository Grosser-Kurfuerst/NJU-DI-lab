# 阶段一、二详细实现方案（M1：认证名册、小组管理与实验内容分发）

| 文档属性 | 内容 |
| --- | --- |
| **文档版本** | v1.2（补齐跨阶段接口对齐） |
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

采用显式 SQL 迁移文件（内嵌于 Go 二进制）：
- 启动时先 `CREATE TABLE IF NOT EXISTS schema_migrations (version VARCHAR(64) PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW())`，随后按文件名顺序（`0001_...`、`0002_...`）在**单事务内执行每个未应用脚本并写入版本号**；任一脚本失败立即回滚并中止进程启动，防止半迁移状态。
- **GORM 表名显式绑定**：为避免 GORM 默认复数化把 `CourseRoster` 映射为 `course_rosters`，所有模型均显式实现 `TableName() string` 方法（`course_roster`、`users`、`lab_groups`、`lab_group_members`、`experiments`）。
- M1 阶段所有实验写入 DTO 忽略外部传入的 `test_unit_id`，始终保持为 `NULL`，待阶段四建好 `test_units` 后再补外键与绑定。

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
| `INIT_ADMIN_NAME` | `系统管理员` | 首个管理员真实姓名及初始显示昵称（`real_name` 与 `username` 均取此值） |
| `INIT_ADMIN_PASSWORD` | 可选（与学号同时配，8~72 **字节**） | 首个管理员初始密码 |
| `GROUP_MAX_MEMBERS` | `4` | 每组最大成员数（允许 1~10） |
| `FILE_STORAGE_DIR` | `/data/files` | 本地文件存储根目录（仅后端容器挂载） |
| `MAX_PDF_SIZE_MB` | `50` | 实验 PDF 文档上传上限 |
| `MAX_ATTACHMENT_SIZE_MB` | `200` | 实验附件包上传上限（Nginx `client_max_body_size` 须设为 `210m` 留出 multipart 开销） |
| `HIVE_ADDR` | `<DATA_SOURCE_IP>:10000` | 远程 Hive 探活地址 |
| `KAFKA_ADDR` | `<DATA_SOURCE_IP>:9092` | 远程 Kafka 探活地址 |
| `DATASOURCE_PROBE_INTERVAL_SEC` | `30` | 数据源 TCP 探活周期 |
| `NJU_SSO_ENABLED` | `false` | NJU SSO 开关（M1 暂未实现，若误配为 `true` 启动时直接 fail-fast 报错退出） |

- **首个 `ADMIN` 一次性引导逻辑**（`internal/service/bootstrap_service.go`）：
  1. 启动完成 SQL 迁移后调用 `EnsureInitialAdmin(ctx)`，在短事务内使用 `pg_advisory_xact_lock(hashtext('bootstrap_admin'))` 串行检查：
  2. 查询 `SELECT COUNT(1) FROM users WHERE role = 'ADMIN'`；若 `count > 0` 直接返回（重启幂等，绝不覆盖现有管理员）；
  3. 若 `count == 0`：
     - 当配置了合法的 `INIT_ADMIN_STUDENT_ID` 与 `INIT_ADMIN_PASSWORD`（8~72 **字节**）时，用 `bcrypt` 哈希写入 `users`（`real_name = INIT_ADMIN_NAME`、`username = INIT_ADMIN_NAME`、`role = 'ADMIN'`、`auth_source = 'LOCAL'`，不依赖 `course_roster`）；若表内已存在其他非管理员用户且学号与 `INIT_ADMIN_STUDENT_ID` 冲突则直接报错中止启动；
     - 若未成对配置引导参数且系统无任何管理员，直接返回可执行的启动错误并退出（避免无人能导入名册的空跑状态）。
- **部署与 HTTPS 终止边界**：正式校内生产部署由校园网入口网关或部署在宿主机前端的 TLS 反向代理终止 HTTPS，确保登录密码与 `Authorization: Bearer` 令牌不裸奔；仅在本地开发或内网无证书测试环境使用 HTTP 降级剪贴板。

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
- **统一密码校验规则**：注册、引导管理员、管理员建号、用户改密、管理员重置密码共用同一函数 `ValidatePassword(pw string)` —— 要求 `len(pw) >= 8` 且 **`len([]byte(pw)) <= 72`**（按 UTF-8 字节数而非字符数校验，严防中文密码被 `bcrypt` 静默截断或报错）。
- **注册校验流程**（`POST /api/auth/register`）：
  1. 对 `student_id`、`real_name`、`username`、`email` 去首尾空格并校验密码规则；
  2. 在单个数据库事务内执行 `SELECT * FROM course_roster WHERE student_id = ? FOR SHARE`（加行共享锁，与名册并发更名严格串行，杜绝“先读旧名、导入改名、后写旧名”竞态）；若不存在或 `roster.RealName != req.RealName`，统一返回 `400`（`学号与真实姓名不匹配课程名册，请核对后重试`）；
  3. 同一事务内写入 `users`（`real_name` 强制取 `roster.RealName`，`role = 'STUDENT'`，`auth_source = 'LOCAL'`，`auth_version = 1`）；捕获 `student_id` 唯一冲突返回 `409`（`该学号已注册，如有异常请联系管理员重置密码`）。
- **管理员手动建号与最后一个管理员保护**：
  - `POST /api/admin/users`：若创建 `role = 'STUDENT'`，在同一事务内同步 `INSERT INTO course_roster (student_id, real_name) ... ON CONFLICT (student_id) DO UPDATE SET real_name = EXCLUDED.real_name`，保证阶段五以名册为基准导出成绩单时不漏掉手建学生；创建 `TA`/`ADMIN` 不写入 `course_roster`。
  - `PUT /api/admin/users/:id/role`：在短事务内使用 `pg_advisory_xact_lock(hashtext('admin_role_mutation'))` 串行检查，若将 `ADMIN` 降权且剩余管理员数为 `1` 则返回 `409`（`系统至少需保留一名管理员`），否则与 `auth_version = auth_version + 1` 同事务提交。
- **JWT 鉴权与即时失效**（`internal/api/middleware/auth.go`）：
  - Claims 结构体：`{ uid, student_id, role, auth_version, exp, iat }`；解析时**强制仅接受 `HS256` 算法**并要求存在有效 `exp`；
  - 按 `uid` 查 `users` 核对 **`user.AuthVersion == claims.AuthVersion`**，后续 RBAC 鉴权与业务处理统一以**查库所得最新 `user.Role`** 为准；
  - 触发 `auth_version = auth_version + 1` 的 4 个动作（同事务提交）：**用户登出**、**用户修改密码**（改密后以新 `auth_version` 签发新 `token` 返回）、**管理员变更用户角色**、**管理员重置用户密码**，立即令旧 JWT 返回 `401`。
- **RBAC 权限边界（按端点精确装配，不按粗粒度路径前缀一刀切）**：
  - M1 路由按下方矩阵装配；后续 M2 新增 `PUT /api/admin/groups/:id/static-env` 仅限 `ADMIN`、M3 新增 `/api/admin/experiments/:id/{submissions,export-grades}` 放行 `TA`/`ADMIN`，均在路由注册处显式按端点指定角色中间件。

| 路由分组 | `STUDENT` | `TA` | `ADMIN` |
| --- | :---: | :---: | :---: |
| `/api/user/*`, `/api/groups` (读), `/api/groups/my`, `/api/experiments/*` (读), `/api/datasource/status` | ✅ | ✅ | ✅ |
| `/api/groups/{create,join,leave}`（学生自助组队写操作） | ✅ | ❌ | ❌ |
| `/api/admin/groups/*`（全班小组、未分组学生候选、强制建组/调人/锁解锁/导水印） | ❌ | ✅ | ✅ |
| `/api/admin/roster/*`, `/api/admin/users/*`（名册导入、用户/角色/重置密码） | ❌ | ❌ | ✅ |
| `/api/admin/experiments/*`（实验增删改、PDF/附件上传） | ❌ | ❌ | ✅ |

### 4.3 课程名册幂等导入（`internal/service/admin_user_service.go`）
- 先用 `http.MaxBytesReader` 限制请求体 ≤ `6MB`（覆盖 5MB 文件 + multipart 头），解析 `.csv`（剥离 UTF-8 BOM `\xEF\xBB\xBF`）或 `.xlsx`（第一工作表）；
- 表头识别（大小写与空格不敏感）：第一列匹配 `student_id` / `学号`，第二列匹配 `real_name` / `姓名`；
- 校验与去重：跳过全空行；对 `student_id` / `real_name` 做 trim，任意有效行缺字段直接返回 `400`（附带行号列表）；同文件内按 `student_id` 去重——若同号异名返回 `400` 指出冲突行号，**若同号同名先在内存中合并为单条**（防止 PostgreSQL 单条批量 `ON CONFLICT DO UPDATE` 二次命中同行报错）；
- 单事务执行幂等 `UPSERT`：
  1. 批量 `INSERT INTO course_roster (student_id, real_name) VALUES ... ON CONFLICT (student_id) DO UPDATE SET real_name = EXCLUDED.real_name, updated_at = NOW() WHERE course_roster.real_name IS DISTINCT FROM EXCLUDED.real_name`（相同姓名跳过更新，并精确统计：`inserted` = 新插行数、`updated` = 姓名变更行数、`unchanged` = 原样跳过行数）；
  2. 同步更正已注册用户真名：`UPDATE users u SET real_name = r.real_name, updated_at = NOW() FROM course_roster r WHERE u.student_id = r.student_id AND u.real_name <> r.real_name`；
  3. 返回 `{ total, inserted, updated, unchanged, synced_users }`。

### 4.4 实验小组并发一致性设计（`internal/service/group_service.go`）

所有涉及组成员变更的写操作均在短事务内执行，**统一维护不变量：非空组的 `leader_id` 必为本组成员，空组的 `leader_id` 为 `NULL`**；严格遵循以下锁顺序与复核机制：

1. **统一组号分配事务（学生建组 `CreateGroup` 与助教强制建组 `AdminCreateGroup` 共用）**：
   - 事务内先执行 `SELECT pg_advisory_xact_lock(hashtext('lab_groups_alloc_no'))` 串行分配最小可用正整数 `group_no`：
     ```sql
     SELECT COALESCE(MIN(s.n), 1)
     FROM generate_series(1, (SELECT COALESCE(MAX(group_no), 0) + 1 FROM lab_groups)) AS s(n)
     WHERE NOT EXISTS (SELECT 1 FROM lab_groups g WHERE g.group_no = s.n);
     ```
   - **学生建组**：校验当前用户未在 `lab_group_members` 中（否则 `409`），插入 `lab_groups(group_no, name, leader_id=uid)` 与 `lab_group_members(group_id, user_id=uid)`；
   - **助教强制建组（`POST /api/admin/groups`）**：可选传入 `member_user_ids`（先去重，校验全部用户存在且为 `STUDENT`、且人数 ≤ `GROUP_MAX_MEMBERS`、且均未归属任何小组；若任一不满足则**整批回滚返回 `400`/`409` 并列出冲突 `user_id`**）；传入成员时设第一位为 `leader_id`，不传成员时建空组（`leader_id = NULL`）。
2. **学生入组（`JoinGroup`）**：
   - 请求体 `group_id` 与 `group_no` 必须**恰传一个**（否则 `400`）；
   - 事务内 `SELECT * FROM lab_groups WHERE ... FOR UPDATE`；不存在返回 `404`，`locked = true` 返回 `409`；
   - 在行锁内统计 `SELECT COUNT(1) FROM lab_group_members WHERE group_id = ?`，若 `>= GROUP_MAX_MEMBERS` 返回 `409`；
   - 插入 `lab_group_members(group_id, user_id)`（捕获 `user_id` 唯一冲突返回 `409`）；**若该组此前为空组（`leader_id IS NULL`），同事务内将该首名入组学生设为 `leader_id`**。
3. **学生退组（`LeaveGroup`）**：
   - 先查用户当前 `group_id`（不存在返回 `404`），随后在事务内对 `lab_groups WHERE id = ?` 加 `FOR UPDATE` 锁；
   - **加锁后复核**：若 `locked = true` 返回 `409`；执行 `DELETE FROM lab_group_members WHERE user_id = ? AND group_id = ?`，**校验 `RowsAffected == 1`**（若为 `0` 说明等锁期间成员已被助教调走，直接返回 `409` `成员归属已变更，请刷新重试`，绝不误删组或误交接组长）；
   - 查询剩余成员（`ORDER BY joined_at ASC, id ASC`）：若为空组直接 `DELETE FROM lab_groups WHERE id = ?`；若原组长退出则更新 `lab_groups.leader_id = remaining[0].UserID`。
4. **公共锁组与跨阶段保护契约（供 M2/M3 复用）**：
   - 提供 `LockGroupTx(tx *gorm.DB, groupID int64) error`；
   - 定义可组合保护接口 `type GroupProtector interface { IsGroupProtectedTx(tx *gorm.DB, groupID int64) (bool, error) }`：M1 默认注入空实现，M2 注入 `EnvGroupProtector`（含 `PROVISIONING` 临时冻结与历史环境记录），M3 组合 `SubmissionGroupProtector`，**二者取并集并在调用方已持组锁的事务 `tx` 内判定**，统一保护手动解锁、末人退组解散空组与后台删空组三条路径。
5. **助教后台干预**：
   - **全局 DTO 脱敏**：学生侧所有涉及小组的响应（`GET /api/groups`、`GET /api/groups/my`、`POST /api/groups/{create,join}`、`GET /api/user/me.group`、`POST /api/auth/login`）统一只序列化专用 `PublicGroupDTO` / `MyGroupDTO`，**结构体内严禁包含 `expected_watermarks`**，杜绝直接序列化 GORM 实体。
   - **未分组学生候选（解决 TA 无权查 `/api/admin/users`）**：`GET /api/admin/groups` 扩展支持或新增查询参数 `include_candidates=true`（或同模块内提供最小候选字段），返回全班学生最小编组视图 `[{ user_id, student_id, real_name, group_id, group_no }]`（仅限 `STUDENT` 角色，不含邮箱/密码/管理员信息），让 `TA` 在小组管理页直接选取未入组学生完成强制建组与调人。
   - **调人（`MoveMember`）**：先查 `user_id` 当前 `source_group_id`（可为空，表示从未入组编入目标组），校验目标用户为 `STUDENT`；事务内将非空的 `source_group_id` 与 `target_group_id` **按 ID 升序加 `FOR UPDATE` 行锁**防死锁；
     - **加锁后复核**：确认 `user_id` 当前归属仍等于预期 `source_group_id`（否则返回 `409`）；
     - 移入目标组时**可越过 `locked` 态，但仍在目标组行锁内校验人数 `< GROUP_MAX_MEMBERS`**（满员返回 `409`）；
     - 执行 `DELETE`/`UPDATE` 时限定 `WHERE user_id = ? AND group_id = ?` 并确认影响 1 行；若迁出者为原组组长，顺位指定原组剩余最早成员为新组长（原组变空置 `leader_id = NULL` 且不自动删除小组）；若目标组原为空则顺带将该成员设为 `leader_id`。
   - **删除小组（`DELETE /api/admin/groups/:id`）**：事务内**先对 `lab_groups WHERE id = ?` 加 `FOR UPDATE` 行锁**，再复核 `locked = false` 且 `COUNT(lab_group_members) == 0` 后方可执行 `DELETE`（防止 `ON DELETE CASCADE` 误删并发刚入组的成员），否则返回 `409`。
   - **批量导入 Kafka 水印（`POST /api/admin/groups/watermarks/import`）**：支持 JSON 数组 `[{ "group_no": 1, "watermarks": ["msg1", "msg2"] }]` 或 CSV（`group_no,watermark` 按 `group_no` 聚合去重）；事务内先按 `group_no IN (...)` **升序加 `FOR UPDATE` 锁**并校验全部 `group_no` 存在（缺失返回 `400` 附 `missing_group_nos`），再按已锁定的 `lab_groups.id` 逐条更新 `expected_watermarks`。

### 4.5 实验内容管理与受控本地文件存储（`internal/pkg/filestore` & `internal/service/experiment_service.go`）

1. **受控文件存储与并发边界（`internal/pkg/filestore/filestore.go`）**：
   - 存储布局：临时目录 `${FILE_STORAGE_DIR}/.tmp/`，正式目录 `${FILE_STORAGE_DIR}/experiments/{exp_id}/{sha256}{ext}`；存储树仅由后端独占写入、路径全部由服务端生成，绝不解压上传压缩包到该目录。
   - **请求层体上限 + 魔数校验**：
     - Nginx 配置 `client_max_body_size 210m;`（覆盖 200MB 附件 + multipart 边界开销）；
     - Go Handler 在解析 multipart **之前**先用 `http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes+4*1024*1024)` 截断超限请求体返回 `413`；
     - 在**实验行锁外**流式写入 `.tmp/` 并同步计算 SHA-256、核验扩展名白名单与前 512 字节文件头魔数（PDF: `%PDF-`；ZIP: `PK\x03\x04`/`PK\x05\x06`；`.tar.gz`/`.tgz`: `\x1f\x8b`）。
   - **按实验串行发布与安全替换**：
     - 临时文件校验通过后，在短事务内对 `experiments WHERE id = ?` 加 `FOR UPDATE` 行锁（串行化同实验的文件替换与删除）；
     - 若 `newRelPath != oldRelPath`，原子 `os.Rename` 至正式目录；若 `newRelPath == oldRelPath`（重复上传相同内容），保留已有目标文件并删除临时文件，仅更新展示文件名；
     - 提交数据库元数据更新：若数据库更新失败，旧 DB 指针与旧文件均完好可读；旧哈希文件保留至删除实验时按 `experiments/{exp_id}/` 整目录清理（避免同路径/并发读误删正在服务的文件，简洁零竞态）。
   - **受控读取（`ServeFile`）**（阶段五 PDF 报告与源码下载直接复用）：
     - 将相对路径拼接 `${FILE_STORAGE_DIR}` 后做 `filepath.Clean` 并校验 `strings.HasPrefix(absPath, rootDir+string(os.PathSeparator))` 防路径穿越；
     - PDF 预览调用标准库 `http.ServeContent`（原生支持 `Accept-Ranges: bytes`、`206 Partial Content` 与越界 `416 Range Not Satisfiable`），设置 `Content-Type: application/pdf`、`Content-Disposition: inline`、`X-Content-Type-Options: nosniff`；
     - 附件下载设置 `Content-Disposition: attachment; filename*=UTF-8''<escaped>`；**二进制文件成功响应不包裹 JSON 信封，仅错误时返回统一 JSON 错误体**。
2. **归档实验访问控制与删除扩展点**：
   - **归档实验一致权限**：`archived = true` 的实验对 `STUDENT` 在列表、详情（`GET /api/experiments/:id`）、PDF（`GET /api/experiments/:id/pdf`）与附件（`GET /api/experiments/:id/attachment`）四条路径**一律不可见（返回 `404`）**；`TA` / `ADMIN` 可继续读取归档实验（供历史批阅复核）。
   - **删除扩展点**：定义 `type SubmissionChecker interface { HasSubmissionsTx(tx *gorm.DB, experimentID int64) (bool, error) }`；M1 默认注入 `NoopSubmissionChecker`（恒返回 `false`），事务锁住实验行（`FOR UPDATE`）删除记录后清理 `experiments/{exp_id}/` 目录；M3（阶段四）接入 `submissions` 后替换为真实实现，并与提交事务共用先锁实验行的顺序，保证“先有提交就归档、先删除就拒交”。

### 4.6 远程数据源 30s 定时探活（`internal/pkg/probe/datasource.go`）
- 结构体：`ProbeItem { Name, Addr string; Online bool; LatencyMs int64; CheckedAt time.Time; Error string }`；
- 启动时执行首轮探活，随后后台 Goroutine 按 `DATASOURCE_PROBE_INTERVAL_SEC`（默认 `30s`）并发对 `HIVE_ADDR` 与 `KAFKA_ADDR` 执行 `net.DialTimeout("tcp", addr, 2*time.Second)` 并立即关闭连接，更新 `sync.RWMutex` 保护的内存快照；
- `GET /api/datasource/status` 读取内存快照并结合当前登录用户所属小组计算 `kafka_group_id`（统一命名，与 `/api/groups/my` 保持一致；未入组返回 `null`）。前端实验详情页每 `30s` 轻量刷新一次该卡片状态。

---

## 五、REST API 接口契约

### 5.1 统一响应格式、共用 DTO 与错误码表

```json
// JSON 接口成功响应（HTTP 200 / 201；二进制文件接口成功时直接返回文件流及 200/206）
{ "code": 0, "message": "ok", "data": { ... } }

// 统一错误响应（HTTP 400 / 401 / 403 / 404 / 409 / 413 / 416 / 429 / 500 / 501）
// details 仅在批量校验或冲突裁定时非空，如 row_errors / missing_group_nos / conflicts
{ "code": 40901, "message": "该小组人数已达上限", "data": null, "details": null }
```

- **核心业务错误码约定**：`40001` 参数校验失败、`40002` 学号与姓名不匹配名册、`40003` 文件格式/魔数不合法、`40004` 批量导入行校验失败（`details.row_errors` / `details.missing_group_nos`）、`40101` 未登录或令牌失效、`40301` 角色权限不足、`40401` 资源不存在、`40901` 组人数已满、`40902` 小组已锁定、`40903` 用户已有归属或归属已变更、`40904` 学号已注册、`40905` 禁止降权最后一名管理员、`40906` 非空组/锁定组不可删除、`41301` 文件体积超限、`50101` 功能未启用（NJU SSO）。
- **共用响应结构**：
  - **分页信封**：`{ items: T[], total: number, page: number, page_size: number }`
  - **`UserSummaryDTO`**：`{ id, student_id, real_name, username, email, role, auth_source, created_at }`
  - **`PublicGroupDTO`**（脱敏）：`{ id, group_no, name, leader_id, leader_name, member_count, max_members, locked }`
  - **`MyGroupDTO`**（脱敏）：`{ id, group_no, name, leader_id, locked, kafka_group_id, max_members, members: [{ user_id, student_id, real_name, username, is_leader, joined_at }] }`
  - **`DataSourceStatusDTO`**：`{ hive: { name, addr, online, latency_ms, checked_at, error }, kafka: { name, addr, online, latency_ms, checked_at, error }, group_no: number | null, kafka_group_id: string | null }`

### 5.2 接口清单（共 37 个接口）

#### A. 认证与个人资料（8 个）

| Method & Path | 角色 | 请求参数 | 核心响应 / 说明 |
| --- | --- | --- | --- |
| `POST /api/auth/register` | 公开 | `{ student_id, real_name, username, email, password }` | 事务内对名册 `FOR SHARE` 校验双字段；`201` 返回 `UserSummaryDTO` |
| `POST /api/auth/login` | 公开 | `{ student_id, password }` | 返回 `{ token, expires_at, user: UserSummaryDTO }` |
| `POST /api/auth/logout` | 已登录 | 无 | 递增 `users.auth_version`，立即失效全部旧 JWT |
| `GET /api/auth/sso/login` | 公开 | 无 | `NJU_SSO_ENABLED=false` 返回 `501`（`50101`） |
| `GET /api/auth/sso/callback` | 公开 | Query | `NJU_SSO_ENABLED=false` 返回 `501`（`50101`） |
| `GET /api/user/me` | 已登录 | 无 | 返回 `{ ...UserSummaryDTO, group: MyGroupDTO \| null }` |
| `PUT /api/user/profile` | 已登录 | `{ username, email }` | 仅允许改显示昵称与邮箱，严禁修改 `real_name`/`student_id`/`role` |
| `PUT /api/user/password` | 已登录 | `{ old_password, new_password }` | 校验原密码与 8~72 字节规则，同事务递增 `auth_version` 并以新版本签发 `{ token, expires_at }` 返回 |

#### B. 课程名册与用户管理（6 个，仅 `ADMIN`）

| Method & Path | 角色 | 请求参数 | 核心响应 / 说明 |
| --- | --- | --- | --- |
| `POST /api/admin/roster/import` | `ADMIN` | `multipart/form-data` (`file`: `.csv`/`.xlsx`) | 幂等去重导入并同步已绑定用户 `real_name`，返回 `{ total, inserted, updated, unchanged, synced_users }` |
| `GET /api/admin/roster` | `ADMIN` | Query: `keyword`, `registered` (`all`/`yes`/`no`), `page`, `page_size` | 分页信封返回 `{ student_id, real_name, registered, user_id, created_at }` |
| `GET /api/admin/users` | `ADMIN` | Query: `keyword`, `role`, `page`, `page_size` | 分页信封返回 `UserSummaryDTO[]` |
| `POST /api/admin/users` | `ADMIN` | `{ student_id, real_name, username, email, password, role }` | 手建 `STUDENT` 同事务 `UPSERT` 名册；`TA`/`ADMIN` 不入名册；`201` 返回 `UserSummaryDTO` |
| `PUT /api/admin/users/:id/role` | `ADMIN` | `{ role }` | 事务锁防并发降权最后一名 `ADMIN`，同事务递增 `auth_version` |
| `POST /api/admin/users/:id/reset-password` | `ADMIN` | `{ new_password }` | 校验 8~72 字节规则，同事务更新哈希并递增 `auth_version` |

#### C. 实验小组管理（11 个）

| Method & Path | 角色 | 请求参数 | 核心响应 / 说明 |
| --- | --- | --- | --- |
| `GET /api/groups` | 已登录 | Query: `only_open=true/false`（`true` 筛选 `locked=false` 且 `member_count < max_members`） | 返回 `PublicGroupDTO[]`（严格不含水印） |
| `GET /api/groups/my` | 已登录 | 无 | 返回 `MyGroupDTO \| null`（严格不含水印） |
| `POST /api/groups/create` | `STUDENT` | `{ name }` | 串行分配最小可用 `group_no`，返回 `MyGroupDTO` |
| `POST /api/groups/join` | `STUDENT` | `{ group_id }` 或 `{ group_no }`（二选一，恰传其一） | 行锁校验上限/未锁，空组首人自动任组长，返回 `MyGroupDTO` |
| `POST /api/groups/leave` | `STUDENT` | 无 | 加锁复核归属，未锁定可退；自动顺位交接组长或解散空组 |
| `GET /api/admin/groups` | `TA`/`ADMIN` | Query: `keyword`, `locked`, `include_candidates=true/false` | 返回 `{ groups: AdminGroupDTO[], candidates?: StudentCandidateDTO[] }`（含成员明细、水印列表及可选的全班学生最小编组候选） |
| `POST /api/admin/groups` | `TA`/`ADMIN` | `{ name, member_user_ids? }` | 共用组号分配事务；支持建空组或带初始成员（上限/冲突整批校验） |
| `POST /api/admin/groups/move-member` | `TA`/`ADMIN` | `{ user_id, target_group_id }` | `target_group_id=null` 移出小组；升序加行锁 + 复核原归属，可越过 `locked` 但校验目标容量 |
| `PUT /api/admin/groups/:id/lock` | `TA`/`ADMIN` | `{ locked: bool }` | 手动锁定或解锁小组（M2/M3 接入后尊重历史资源保护） |
| `DELETE /api/admin/groups/:id` | `TA`/`ADMIN` | 无 | 先锁组行再复核 `locked=false` 且 0 成员后删除，否则 `409` |
| `POST /api/admin/groups/watermarks/import` | `TA`/`ADMIN` | JSON 数组或 `multipart/form-data` CSV | 按 `group_no` 升序加锁核验存在性后按 ID 覆盖 `expected_watermarks` |

#### D. 实验内容、受控文件与数据源探活（12 个）

| Method & Path | 角色 | 请求参数 | 核心响应 / 说明 |
| --- | --- | --- | --- |
| `GET /api/experiments` | 已登录 | Query: `category`, `include_archived`（仅 `TA`/`ADMIN` 生效） | 返回实验摘要数组（`STUDENT` 恒过滤 `archived=true`） |
| `GET /api/experiments/:id` | 已登录 | 无 | 返回实验详情（含 `markdown_content`、PDF/附件元信息及可选 `submission_spec` 脱敏提交规格，M1 为 `null`、M3 填充；`STUDENT` 读归档实验返回 `404`） |
| `GET /api/experiments/:id/pdf` | 已登录 | 无（支持 `Range` 请求头） | **二进制流**：`200`/`206` PDF 流或 `416`；`STUDENT` 读归档返回 `404` |
| `GET /api/experiments/:id/attachment` | 已登录 | 无 | **二进制流**：`200` 附件下载流；`STUDENT` 读归档返回 `404` |
| `GET /api/datasource/status` | 已登录 | 无 | 返回 `DataSourceStatusDTO` |
| `POST /api/admin/experiments` | `ADMIN` | `{ category, title, description, markdown_content, eval_mode, auto_max_score, manual_max_score, score_cap, deadline }` | `deadline` 使用 RFC3339（如 `2026-06-01T23:59:59+08:00`）或 `null`；`test_unit_id` 恒为空；`201` |
| `PUT /api/admin/experiments/:id` | `ADMIN` | 全量更新体（同上 + `archived: bool`） | **采用全量替换语义**：显式传 `deadline: null` 清除截止时间、`score_cap: null` 取消封顶、`archived: false` 解除归档 |
| `DELETE /api/admin/experiments/:id` | `ADMIN` | 无 | 锁实验行删除（M1 无提交物理删并清目录；预留 `SubmissionChecker`） |
| `POST /api/admin/experiments/:id/pdf` | `ADMIN` | `multipart/form-data` (`file`: `.pdf`) | `MaxBytesReader` + `%PDF-` 魔数校验 + 锁实验行原子发布 |
| `DELETE /api/admin/experiments/:id/pdf` | `ADMIN` | 无 | 锁实验行清空 `pdf_path` 与 `pdf_filename`（保留磁盘旧哈希文件至删实验统一清理，零并发读竞态） |
| `POST /api/admin/experiments/:id/attachment` | `ADMIN` | `multipart/form-data` (`file`: `.zip`/`.tar.gz`) | `MaxBytesReader` + 魔数校验 + 锁实验行原子发布 |
| `DELETE /api/admin/experiments/:id/attachment` | `ADMIN` | 无 | 锁实验行清空 `attachment_path` 与 `attachment_filename`（保留磁盘旧哈希文件至删实验统一清理） |

---

## 六、前端路由、状态与安全渲染设计

### 6.1 路由表与权限守卫（`web/src/router/index.ts`）

| 路径 | 页面组件 | 访问权限 | 说明 |
| --- | --- | --- | --- |
| `/login` | `Login.vue` | 公开 | 登录 / 双字段注册切换；已登录自动跳转 `/experiments` |
| `/experiments` | `ExperimentList.vue` | 已登录 | 按分类展示实验卡片、截止时间、分值与评测模式标签 |
| `/experiments/:id` | `ExperimentDetail.vue` | 已登录 | 数据源状态卡片（30s 自动刷新）+ MD/PDF 切换阅读 + 附件下载 |
| `/my-group` | `MyGroup.vue` | 已登录 | 学生可建组/按开放列表或组号加入/未锁退组；`TA`/`ADMIN` 展示引导前往后台小组管理 |
| `/admin/groups` | `admin/GroupManage.vue` | `TA` / `ADMIN` | 全班小组、通过 `include_candidates=true` 选取未分组学生建组/调人、锁/解锁、导入水印 |
| `/admin/users` | `admin/UserManage.vue` | 仅 `ADMIN` | Tab1 课程名册导入与状态检索；Tab2 用户列表、手动建号、改角色、重置密码 |
| `/admin/experiments` | `admin/ExperimentManage.vue` | 仅 `ADMIN` | 实验 CRUD、Markdown 编辑预览、PDF/附件独立上传替换与移除 |

- **Axios 拦截器**（`web/src/api/http.ts`）：自动附加 `Authorization: Bearer <token>`；收到 `401` 时清空 Pinia/localStorage 令牌并跳转 `/login`；收到 `403` 弹出无权限提示；展示后端 `message`。

### 6.2 关键前端组件实现要点
1. **`MarkdownViewer.vue`（防 XSS + 事件委托一键复制）**：
   - 渲染顺序固定为：`marked` 渲染 → 代码块用 `shiki` 高亮并包一层含 `data-copy-btn` 属性的按钮容器 → 全部 HTML 经 **`DOMPurify.sanitize`** 清洗后挂载 `v-html`；
   - 因 `v-html` 内容不绑定 Vue `@click`，在最外层容器上绑定**原生点击事件委托**，点击 `[data-copy-btn]` 时向上查找代码块并读取对应 `<code>` 节点的 `textContent`（确保复制的是原始纯文本而非高亮 `<span>` 标签）；
   - 复制工具函数同时覆盖 `navigator.clipboard` 缺失或 `writeText` 抛错拒绝（HTTP 非安全上下文），自动降级为隐藏 `<textarea>` + `document.execCommand('copy')` 并根据实际返回值弹出成功/失败提示。
2. **`PdfViewer.vue`（通用分段流式预览，供阶段五批阅直接复用）**：
   - 组件接收通用受控 `pdfUrl: string` prop（M1 传 `/api/experiments/${id}/pdf`，M3 批阅页传 `/api/submissions/${id}/report`），使用 `pdfjs-dist` 配置 `httpHeaders: { Authorization: 'Bearer ' + token }` 与 `disableAutoFetch: true` 请求流式分片（配合后端 `Range` 返回 `206`，大 PDF 首屏秒开）；支持**单页翻页与竖向连续滚动切换**（连续模式按视口懒渲染，避免大文档爆内存）、跳页、缩放与适应宽度。
3. **带鉴权的附件下载**：
   - 浏览器原生 `<a href>` 无法携带 `Authorization: Bearer`，前端点击下载附件时通过 Axios 发起 `GET /api/experiments/:id/attachment`（`responseType: 'blob'` + `onDownloadProgress` 显示下载进度），解析响应头 `Content-Disposition` 中的 `filename*` 还原中文文件名，触发临时 `URL.createObjectURL(blob)` 下载并在完成后立即调用 `URL.revokeObjectURL` 释放内存。
4. **`UserProfileDrawer.vue`**：
   - `student_id` 与 `real_name` 渲染为只读；改密成功后用后端返回的新 `token` 替换本地存储，当前端无缝续期而其他端立即下线。

---

## 七、更改规模预估与内部子步实施规划

### 7.1 更改规模预估

| 模块 | 预估新增文件数 | 预估代码行数 (LOC) |
| --- | --- | --- |
| Go 后端（`cmd/` + `migrations/` + `internal/`） | ~28 个文件 | 2,500 ~ 3,100 行 |
| Vue 3 + TS 前端（`web/src/` + 配置文件） | ~23 个文件 | 2,100 ~ 2,700 行 |
| 部署与容器编排（`deploy/`） | 4 个文件 | 200 ~ 260 行 |
| **M1 总计** | **约 55 个文件** | **约 4,800 ~ 6,000 行** |

### 7.2 内部 4 个增量实施子步与验收标准

按“每完成一个子步即可独立编译、测试与 Git 提交”的原则拆分：

#### 子步 M1-1：工程脚手架、SQL 迁移与认证/名册底座
- **改动点**：`deploy/docker-compose.yml`（Postgres）、`cmd/server/main.go`、`migrations/embed.go`、`migrations/0001_phase1_auth_and_groups.sql`、`internal/config/`、`internal/model/user.go`、`internal/pkg/{response,auth}/`、`internal/service/{bootstrap,auth,admin_user}_service.go`、`internal/api/{router,middleware/auth,auth_handler,admin_user_handler}.go`。
- **覆盖需求**：`FR-01.1`、`FR-01.2`、`FR-01.3`、`NFR-02`（`bcrypt`/JWT 失效/RBAC）。
- **明确验收条件**：
  1. 空库配置 `INIT_ADMIN_*` 启动完成 `0001` 迁移并创建首个 `ADMIN`（可实际登录与导入名册）；已有管理员重启后幂等不覆盖；缺引导参数且无管理员时明确报错退出；
  2. `ADMIN` 导入含同号同名重复行的 CSV/XLSX 成功去重，同号异名返回 `400` 及行号；原样重导 `updated=0`；更名重导同步更新已注册用户 `real_name`；并发“名册更名 + 学生注册”结果一致；
  3. 错学号/错姓名注册被 `400` 拦截；中文密码超 72 字节被拒绝；匹配名册注册成功且无法修改 `real_name`；管理员手建 `STUDENT` 自动入名册；
  4. 登出、改密（返回新 `token` 可用、旧 `token` 返回 `401`）、改角色、重置密码后旧 JWT 立即失效；2 个并发降权最后一名 `ADMIN` 的请求后系统至少保留 1 名管理员；
  5. `TA` 请求 `/api/admin/users`、`/api/admin/roster/import` 及 `POST /api/groups/create` 均返回 `403`。

#### 子步 M1-2：实验小组管理与并发安全（含助教干预与水印导入）
- **改动点**：`internal/model/group.go`、`internal/service/group_service.go`、`internal/api/{group_handler,admin_group_handler}.go` 及针对真实 PostgreSQL 16 的并发集成测试 `group_service_test.go`。
- **覆盖需求**：`FR-02.1`、`FR-02.2`、`FR-02.3`、`C-05`。
- **明确验收条件**（全部在真实 PostgreSQL 16 上断言最终 DB 成员、人数、组长与组号，不只看 HTTP 状态码）：
  1. 10 个 goroutine 并发建组获得互不重复且连续的 `group_no`（`1..10`），删除第 3 组后再建组复用到 `group_no = 3`；
  2. 2 个 goroutine 并发抢占小组最后 1 个名额仅 1 人成功、另 1 人 `409`；同一用户并发加入两个不同小组仅 1 次成功；
  3. “学生退组与助教调人作用于同一人”仅一方成功、另一方返回 `409` 且组长不异常；“删空组与学生入组并发”不发生级联误删；助教建空组后首个学生加入自动成为 `leader_id`；调入已满组被 `409` 拦截；
  4. 登录、`/api/user/me`、`/api/groups`、`/api/groups/my`、建组/入组响应均不含 `expected_watermarks`；
  5. 真实 `TA` 会话通过 `GET /api/admin/groups?include_candidates=true` 找到未分组学生并完成编组、跨锁定组调人、锁/解锁及批量导入 Kafka 水印。

#### 子步 M1-3：实验内容分发、受控文件流与数据源探活
- **改动点**：`migrations/0002_phase2_experiments.sql`、`internal/model/experiment.go`、`internal/pkg/{filestore,probe}/`、`internal/service/experiment_service.go`、`internal/api/{experiment_handler,admin_experiment_handler}.go`。
- **覆盖需求**：`FR-03.1`、`FR-03.2`、`FR-03.3`、`NFR-01`（查询 P95 ≤ 500ms）。
- **明确验收条件**：
  1. 从**已有用户与小组数据的 `0001` 库**平滑升级至 `0002`（以及从空库连续升级），完成实验创建、全量更新（含清除 `deadline` / `score_cap` / 归档与解除归档）、删除闭环；归档实验对学生四条读路径均返回 `404`；
  2. 伪造 `.pdf` 魔数拦截 `400`，超上限返回 `413`；同实验重复上传相同内容 PDF 或 DB 更新失败时，当前可读版本不损坏丢失；合法 PDF 经 Nginx 带 Bearer Token 请求 `Range: bytes=0-1023` 返回 `206` + 正确 `Content-Range` 与字节内容，无令牌请求返回 `401`；
  3. 30s 定时探活准确反映本地 mock TCP 端口开/关状态，`GET /api/datasource/status` 返回统一 `kafka_group_id`；
  4. 性能压测记录明确口径：库内预置 150 名学生、50 个小组、5 个实验，模拟 150 个已认证会话、30 个同时在途并发请求持续 60s 混合请求 `GET /api/experiments`、`GET /api/groups`、`GET /api/datasource/status`，错误率 `0%` 且 P95 响应 ≤ `500ms`。

#### 子步 M1-4：Vue 3 前端全套视图、全栈 Compose 编排与端到端联调
- **改动点**：`web/` 全部页面与组件、`deploy/{backend.Dockerfile,frontend.Dockerfile,nginx.conf,docker-compose.yml}`。
- **覆盖需求**：M1 全部前后端闭环、`NFR-05`。
- **明确验收条件**：
  1. 在仓库根目录配置必填环境变量（`DB_DSN`/`JWT_SECRET`/`INIT_ADMIN_*`）后执行 `docker compose -f deploy/docker-compose.yml up --build` 一键拉起（含 Postgres healthcheck 等待与命名数据卷挂载），经 Nginx 请求 `/data/files/...` 不可访问任何本地文件；
  2. 浏览器完整走通：管理员导入名册 → 双字段注册 → 建组/入组 → 真实 `TA` 登录后从小组管理页将未分组学生编入小组 → 管理员发布含代码块、PDF 和附件包的《数据集成作业三》→ 学生浏览实验页，检查最终 DOM 已移除 `<script>` / `onerror` / `javascript:` 节点与属性、高亮代码块点击复制所得纯文本与原文逐字一致、PDF 分页缩放流畅、带鉴权下载中文名附件并校验字节完整、数据源卡片展示 `group_student_01`；
  3. 在 Chrome / Edge / Firefox / Safari 桌面版抽测 PDF 翻页与复制，并在非 HTTPS 校内 HTTP 上下文下实测剪贴板降级复制成功。
