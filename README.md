# 知汇 (KBChat)

[![CI](https://github.com/Miradui/kbchat/actions/workflows/ci.yml/badge.svg)](https://github.com/Miradui/kbchat/actions/workflows/ci.yml)
[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](LICENSE)
[![Go](https://img.shields.io/badge/Go-1.25+-00ADD8.svg)](backend/go.mod)
[![React](https://img.shields.io/badge/React-19-61DAFB.svg)](frontend/package.json)

**可自行部署的中文知识库与 AI 问答工作台**，面向团队文档、制度流程、技术资料与常见问题的整理、检索和可溯源问答。

[核心功能](#核心功能) · [技术架构](#技术栈与链路) · [Docker 快速部署](#docker-compose-快速部署) · [本地开发](#本地开发与运行) · [基准评测](#性能与回答质量基准) · [文档导航](#项目结构与文档)

---

知汇采用标准 **RAG（检索增强生成）** 链路：上传资料后自动完成解析、切片、向量化与索引构建；用户通过自然语言提问时，系统结合向量召回、关键词召回与 Rerank 精排筛选出最相关片段，交给大语言模型流式生成回答，并在正文中附带可回溯原文的引用标记。对话、Embedding 和 Rerank 均通过独立 Provider 接口接入模型服务。

## 核心功能

- **知识库管理**：知识库分类、标签、收藏、回收站，以及所有者 / 管理员 / 编辑 / 只读成员的细粒度协作权限。
- **多格式文档入库**：支持 TXT、Markdown、PDF、DOCX、XLSX、CSV，以及粘贴文本、文件夹和 ZIP 批量导入；支持处理进度追踪、版本替换、文本对比与原文预览。
- **混合检索与流式问答**：向量与关键词混合召回、Rerank 精排、多轮流式对话与原文引用高亮；默认自动跨库检索，也可限定单个或多个知识库、甚至指定文档范围。
- **回答提示词定制**：支持按知识库定制回答提示词，内置通用问答、制度流程、技术支持、客服答复、资料总结 5 套模板，支持保存后直接试问。
- **质量闭环与评测**：回答反馈、知识缺口跟进、测试问题集、批量回归评测与历史结果对比。
- **可观测性与账号管理**：支持登录鉴权、个人设置与用户管理；内置可选的 OpenTelemetry Trace / Metrics 与 Prometheus / Grafana / Jaeger 监控栈。

> **格式边界**：DOCX 支持正文、标题、列表和表格文本，不支持图片、公式、文本框及旧式 `.doc`；表格支持 XLSX 和 UTF-8 CSV，不支持 `.xls`。扫描版 PDF 的 OCR 默认关闭，启用需另行安装 Poppler、Tesseract 及语言包，详见[部署运维指南](docs/13-deployment.md#ocr工具与历史文档)。

## 技术栈与链路

| 层次 | 技术选型 |
| --- | --- |
| 前端 | React 19、TypeScript 5.9、Vite 7、React Query |
| 后端 | Go 1.25+、Gin、GORM、JWT、Zap |
| 数据与检索 | PostgreSQL 16、pgvector、ParadeDB pg_search（BM25）、Rerank |
| 缓存与限流 | Redis 7 |
| 文件存储 | 本地文件系统或 MinIO |
| 可观测性（可选） | OpenTelemetry、Prometheus、Grafana、Jaeger |

```text
资料入库：上传资料 → 解析与切片 → Embedding 向量化 → 持久化与索引构建
智能问答：用户提问 → 向量 + 关键词混合召回 → Rerank 精排 → LLM 流式生成与原文引用
```

详细设计见 [系统架构](docs/02-architecture.md)、[RAG 链路](docs/05-rag-pipeline.md) 与 [可观测性](docs/38-observability.md)。

## Docker Compose 快速部署

单实例生产/试用部署推荐使用仓库内置的 Compose 发布入口（当前版本见 [VERSION](VERSION)），包含前后端镜像、PostgreSQL / Redis、显式迁移、管理员初始化、备份恢复及可选监控栈，详见 [Docker 发布说明](deploy/RELEASE.md)。

```bash
cp deploy/.env.production.example deploy/.env.production
chmod 600 deploy/.env.production
# 编辑 deploy/.env.production，填写模型服务、JWT、数据库/Redis 及首次管理员配置

./deploy/release.sh build
./deploy/release.sh init
./deploy/release.sh admin admin
./deploy/release.sh start
```

- 默认仅监听本机 `http://127.0.0.1:8088`，公网部署请接入目标环境的 HTTPS 反向代理。
- **已有数据库升级**停写备份后运行 `./deploy/release.sh migrate`，自动识别并补齐缺失迁移，无需指定SQL；可先用 `migration-status` 只读查看。首次接管旧库的支持边界见 [升级步骤](deploy/RELEASE.md#升级)。

## 本地开发与运行

### 环境要求

| 依赖 | 要求 |
| --- | --- |
| Go | 1.25.0 或更新版本（以 [go.mod](backend/go.mod) 为准） |
| Node.js / npm | Node.js 22.13+（22 LTS）或 24 LTS |
| PostgreSQL | 16，启用 `vector` 与 `pg_search` 扩展（下方 Compose 已内置 ParadeDB 镜像） |
| Redis | 7（下方 Compose 已内置） |
| Docker / Compose | 启动本地数据库与 Redis；使用已有服务时可跳过 |
| 模型服务 | 可用的 Chat、Embedding 与 Rerank 服务地址、密钥及模型名称 |

> 后端运行 SQLite 单元测试需启用 CGO 并安装 C 编译器（Windows 可使用 MinGW-w64 GCC）。

### 1. 克隆仓库并准备环境变量

```bash
git clone https://github.com/Miradui/kbchat.git
cd kbchat

# macOS / Linux
cp .env.example .env

# Windows (PowerShell)
Copy-Item .env.example .env
```

仅首次配置时复制；已有 `.env` 请直接编辑以免覆盖。根目录 `.env` 由后端读取，已加入 `.gitignore`，切勿提交到 Git。

### 2. 启动 PostgreSQL 和 Redis

在仓库根目录执行：

```bash
docker compose -f deploy/docker-compose.yml up -d
docker compose -f deploy/docker-compose.yml ps
```

等待两个容器状态变为 `healthy` 后继续。Compose 中的默认连接参数与 `.env.example` 对应，仅用于本地开发。

### 3. 配置模型与存储

编辑根目录 `.env`，核对关键配置（完整参数见 [环境配置](docs/08-env-config.md)）：

| 配置项 | 说明 |
| --- | --- |
| `DATABASE_URL`、`REDIS_ADDR` | 数据库与 Redis 连接地址 |
| `JWT_SECRET` | 使用密码学安全随机源生成至少 32 字节密钥，替换示例值 |
| `CHAT_BASE_URL`、`CHAT_API_KEY`、`CHAT_MODEL` | 对话模型服务 |
| `EMBEDDING_BASE_URL`、`EMBEDDING_API_KEY`、`EMBEDDING_MODEL` | 文档与问题向量化服务 |
| `EMBEDDING_DIMENSION` | 默认 `1536`，必须与模型输出维度及数据库向量列维度一致 |
| `RERANK_ENABLED`、`RERANK_BASE_URL`、`RERANK_API_KEY`、`RERANK_MODEL` | 标准问答链路的精排服务，须支持 `POST {RERANK_BASE_URL}/rerank` |
| `STORAGE_PROVIDER`、`UPLOAD_DIR` | 默认本地存储；切换 MinIO 时另配 `MINIO_*` |

首次部署建议使用输出维度为 `1536` 的 Embedding 模型；使用其他维度需同步调整向量列与索引，详见 [Embedding 模型切换与重建](docs/13-deployment.md#embedding-模型切换与重建)。

### 4. 初始化数据库与开发账号

> `go run ./cmd/migrate` 对新库初始化、对已有台账库自动升级；重复运行跳过已完成SQL。无台账旧库先验证完整结构，支持047及之后的已知SQL结构，详见 [已有数据库升级](docs/13-deployment.md#73-已有数据库)。已有数据升级前先停写备份；下面的seed仅用于本地开发。

```bash
cd backend
go mod download
go run ./cmd/migrate
go run ./cmd/seed
go run ./cmd/bootstrap-admin -username admin
go run ./cmd/doctor
```

- `seed` 创建本地开发账号 `admin` / `123456`（可通过 `SEED_USERNAME`、`SEED_PASSWORD`、`SEED_DISPLAY_NAME` 自定义，同名账号会跳过），`bootstrap-admin` 将其设为系统管理员；首次登录后请修改密码。
- `doctor` 检查数据库、扩展、向量维度与 Redis 等基础依赖；模型服务可用性需通过文档入库与问答验证。生产环境请按 [初始化系统管理员](docs/13-deployment.md#74-初始化系统管理员) 执行。

### 5. 启动后端与前端

**终端 1 — 启动后端**（默认监听 `http://127.0.0.1:8080`）：

```bash
cd backend
go run ./cmd/server
```

可访问 `http://127.0.0.1:8080/healthz` 查看数据库、Redis 与存储健康状态（依赖异常时接口仍返回 HTTP 200，请核对响应体状态）。文档处理、评测等后台任务随单个后端进程运行。

**终端 2 — 启动前端**（默认监听 `http://127.0.0.1:5173`）：

```bash
cd frontend
npm ci
npm run dev -- --host 127.0.0.1 --port 5173
```

浏览器访问 `http://127.0.0.1:5173` 登录即可体验。开发服务器默认将 `/api` 代理到 `http://localhost:8080`；跨域部署请设置 `VITE_API_BASE_URL` 并在后端配置 `CORS_ALLOWED_ORIGINS`。模型密钥仅配置在后端，切勿写入 `VITE_*` 变量。

### 6. 完成第一次问答

1. 新建一个知识库并上传 TXT、Markdown 或其他受支持的文档。
2. 等待文档状态变为处理完成，进入问答页面。
3. 直接提问（自动跨库检索）或选择目标知识库 / 文档提问。
4. 查看流式回答并点击引用编号，核对高亮的原文片段。

更多交互说明见 [前端功能规范](docs/10-frontend-spec.md)。

## 开发与测试验证

**后端检查**：

```bash
cd backend
go vet ./...
go test ./...
go build ./...
```

**前端检查**：

```bash
cd frontend
npm run lint
npm run typecheck:test
npm test
npm run build
```

前端构建产物位于 `frontend/dist`。[GitHub Actions](.github/workflows/ci.yml) 会自动执行前后端静态检查、单元测试与构建，无需生产模型密钥。

## 性能与回答质量基准

仓库内置了可复用的 RAG 评测与性能基准工具（含演示语料与 200 篇固定语料集、逐请求指标测量、离线评分与基线对比），详见 [基准工具说明](benchmarks/README.md)。默认冒烟测试使用本地模型替身，真实模型评测通过独立配置显式启用：

```bash
python3 -m unittest discover -s benchmarks/tests -v
python3 -m benchmarks smoke --run output/benchmarks/smoke-001
```

## 部署与升级要点

- 生产环境建议通过 Nginx 托管前端静态文件并反向代理后端 API；当前文档处理 worker 按**单实例**运行。
- 数据库与上传目录需做好持久化与定期备份；使用 MinIO 时 bucket 应保持私有。
- 数据库变更使用显式 SQL 迁移，缺少必需结构时后端会拒绝启动；详见 [数据库设计](docs/03-database-design.md) 与 [部署运维指南](docs/13-deployment.md)。

## 项目结构与文档

```text
backend/      Go API 服务、业务逻辑、数据访问、模型 Provider、后台任务与 SQL 迁移
frontend/     React 19 页面、组件、API 客户端与前端测试
deploy/       开发与生产 Docker Compose、发布/备份恢复脚本与监控栈配置
benchmarks/   RAG 质量评测、性能基准工具、固定语料集与对比报告
docs/         产品说明、系统架构、接口合同、配置与部署运维文档
.github/      GitHub Actions CI 工作流
```

- **产品与技术规范**：统一从 [文档导航](docs/README.md) 查阅。
- **协作与验收记录**：开发入口见 [AGENTS.md](AGENTS.md) 与 [开发约定](docs/00-ai-development-guide.md)；当前状态见 [当前交接](docs/12-handoff.md)，未关闭事项见 [有效待办](docs/15-backlog.md)，验证与历史证据见 [验证与发布验收](docs/14-verification.md)，经验沉淀见 [LESSONS](docs/17-lessons.md)。

## 许可证

本项目采用 [Apache License 2.0](LICENSE) 开源协议。
