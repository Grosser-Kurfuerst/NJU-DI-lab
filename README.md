# NJU-DI Lab — 《数据集成》实验教学与自动评测平台

面向南京大学软件学院《数据集成》课程的一体化实验教学与自动评测平台，支持课程名册认证、自助分组、隔离 SSH 实验容器托管、网页端动态端口热映射、在线 ClickHouse / 离线 CSV 双模自动评测、增量材料更新、在线 PDF 批阅与全班成绩导出。

## 核心能力

- **账号名册与小组管理**：课程名册（CSV/XLSX）幂等导入校验注册；`STUDENT` / `TA` / `ADMIN` 三角色权限；自助建组/入组、有序组号、自动锁组与助教跨组调整、Kafka 专属消费组与预期水印管理。
- **实验发布与数据源探活**：Markdown（语法高亮 + 代码一键复制）与 PDF 双格式实验指导、实验附件流式鉴权下载、远程 Hive / Kafka 实时在线状态探测。
- **纯净容器托管与热端口映射**：多宿主机 mTLS Docker 调度，每组分配隔离网桥（`enable_icc=false`）独立容器、`/workspace` 持久化目录及确定性 20 连续端口段（3 锁定入口 + 17 自定义端口）；Nginx Stream 四层网关 3 秒内热重载不中断现有 SSH；支持单机无损切换静态模式。
- **双模自动评测与增量更新**：支持 ClickHouse 只读预检与在线直连评测、离线 CSV 独立内存 SQLite 评测以及 Kafka 水印校验；声明式 `TestUnit` 版本化规则快照；支持基于历史版本增量替换部分材料（仅更新报告/源码可免重测沿用客观分）。
- **在线批阅与主客观分离计分**：桌面端左侧 PDF / 右侧常驻评分面板独立滚动，支持批阅后新材料提示徽章、并发重测拦截（`40910`）、跨组调人成绩归属裁定（`40911`）、轻量主客观分离计分以及按课程名册展开的 15 列 CSV/XLSX 成绩导出。

## 技术栈与目录结构

- **后端**：Go 1.23（Gin、GORM、PostgreSQL 16、Docker Engine SDK、内存 SQLite）
- **前端**：Vue 3 + TypeScript + Vite + Element Plus + `pdfjs-dist` + `marked/shiki`
- **部署**：单份 Docker Compose（`postgres` + `backend` + `nginx`）+ 实验宿主机初始化脚本

```text
.
├── cmd/server/          # Go 服务启动入口
├── internal/            # 业务逻辑、API、Docker/网关托管、评测引擎与数据模型
├── migrations/          # 内置 SQL 迁移（0001–0005，后端启动自动执行）
├── web/                 # Vue 3 前端源码与界面校验脚本
├── deploy/              # Compose 编排、Dockerfile、Nginx 配置、宿主机初始化与灾备脚本
└── docs/                # 文档总索引、使用/部署手册、需求、设计与验收文档
```

## 快速开始

### 本地检查与构建

```bash
# 后端测试（需准备 PostgreSQL 16 并设置 DB_DSN）
go test -count=1 ./...

# 前端逻辑校验与生产构建（需 Node 24）
npm --prefix web run verify:m3-ui
npm --prefix web run build

# 备份恢复脚本自检（无需 Docker）
bash -n deploy/scripts/backup_restore.sh && deploy/scripts/test_backup_restore.sh
```

### 生产部署

```bash
cd deploy
cp .env.example .env && chmod 600 .env   # 填入强密码、JWT_SECRET、CREDENTIAL_ENC_KEY 与 DB_DSN
docker compose -p deploy build backend
docker compose -p deploy build nginx
docker compose -p deploy up -d
```

离线镜像部署、连续停写升级、宿主机初始化及空环境灾备恢复步骤见 [生产部署与灾备操作手册](docs/guides/deployment.md)。

## 文档导航

- **文档总索引**：[docs/README.md](docs/README.md)
- **面向使用与运维**：
  - [学生使用指南](docs/guides/student-guide.md) — 注册建组、开通容器与 SSH、ClickHouse 评测账号与预检、提交/增量更新、评测与成绩查看
  - [助教与管理员使用指南](docs/guides/staff-guide.md) — 开课准备、评测规则（`TestUnit`）编写、小组与水印、在线批阅与导出、宿主机应急
  - [生产部署与灾备操作手册](docs/guides/deployment.md) — Compose 部署、连续停写升级、宿主机检查清单与备份恢复
- **设计与验收**：[需求文档](docs/requirements.md) · [系统设计](docs/system-design.md) · [全流程测试指南](docs/testing-guide.md) · [M3 验收记录](docs/m3-acceptance.md)
