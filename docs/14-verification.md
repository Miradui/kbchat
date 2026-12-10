# 验证与发布验收

本页维护现行检查与发布要求；历次任务结果见 [验证记录](verification/README.md)。按任务阅读本地检查、真实服务或发布章节，无需通读历史记录。

## 执行边界

历史通过只证明当时的版本和环境；本轮验收必须对应最终候选内容。纯文档检查结构、引用、命令与规则语义，代码先验证受影响范围，再按实际跨模块影响扩大。

默认测试使用 SQLite、临时文件、HTTP 替身和 jsdom，前提是进程没有启用真实服务入口。检查继承的 `RAG_TEST_*` 开关是否启用，不输出凭据；只授权夹具时在测试子进程移除真实入口开关，保留用户持久配置。真实测试必须核实本次已授权的目标与影响；一次性库或历史验收不能证明业务环境已升级。完整执行方式见 [开发约定](00-ai-development-guide.md#执行边界)。

## 任务风险与验收

### 流程分级与独立审查

全局 S/M/L 决定协作流程及是否需要完整编排；本项目 L1–L3 决定验证强度，两者分别判断，不按名称或数字机械对应。

- 小型低风险 S 任务由主代理自检，可跳过独立审查；M 按影响与风险判断，L 执行完整流程和独立审查。
- 权限/安全、并发/异步、事务/数据一致性、不可逆迁移或发布等高风险变化仍须必要独立审查和适用验证，不能因为修改少而按 S 豁免；审查角色与修复规则沿用全局约定。
- 任务类型不决定验证风险；混合任务按最高风险部分安排验证，独立文档部分可按 L1 验收。纯文档、检索与分析不机械要求构建、行为 Red/Break 或实现阶段。

### 风险选择

按实际影响选择等级，不能为规避验收而降级。任务类型和文件后缀不直接决定风险；普通 CRUD 不因有写入自动成为 L3，涉及鉴权、事务、一致性或发布的配置/重构仍须升级。

| 等级 | 影响与例子 | 必需验证 |
| --- | --- | --- |
| L1 | 文档、注释、格式；可证明不影响行为的轻量整理 | 范围/diff、适用结构/格式/引用、规则语义和最终内容身份；不机械构建或做行为 Red/Break |
| L2 | 普通业务逻辑、API、查询、一般功能或会改变行为的重构 | 受影响自动化用例或等价检查、必要集成、关键边界及受影响目标构建 |
| L3 | 并发/异步、事务/一致性、权限/安全、可靠性、迁移、部署/发布与关键基础设施 | 适用 Red、关键规则 Break、分层回归、完成条件所需真实环境与最终版本/产物身份 |

已有有效覆盖先复用，缺覆盖才补有独立预期的用例，不写复述实现的测试。缺工具、权限或环境的必需检查标为 **未运行（Not run）** 并保持待验证；**不适用（N/A）** 必须说明任务为何不触发该检查，二者不能替换。失败、部分完成、取消和未知分别记录，不把未结束的检查当成通过。

### C01–C06

每次考虑下列维度，按风险执行适用检查。小型 L1 可以合并记录及共用不适用原因，无需复制一整套验收表。

| ID | 维度 | 证据要求 |
| --- | --- | --- |
| C01 | 行为与范围 | 用户原例/文档目标、相关入口、前后契约、已确认决定；事实与候选解释分开 |
| C02 | 构建与产物 | 本次实际所需静态检查/构建及目标身份；纯文档不机械构建 |
| C03 | 测试有效性 | 独立预期、覆盖边界及适用 Red/Break 的目标失败；人工阅读不冒充必需自动化 |
| C04 | 分层回归 | 受影响单元、集成和流程及关键边界；纯文档核对结构、引用与旧约束去向 |
| C05 | 真实使用 | 完成条件需要的实际配置、响应/状态、服务/语料身份；模拟不能冒充实测 |
| C06 | 最终版本与披露 | 被测提交和未提交输入快照、命令/退出码/结果、CI、未运行原因与剩余边界 |

### Red 与 Break

- **Red**：L2/L3 可复现行为缺陷用回归测试证明修复时必需；L3 关键行为回退验证也适用。在修复前或隔离撤回相关修复后执行，旧版须能编译/运行且目标断言明确失败。编译失败、跳过、无关错误或网络不可用不能充数。
- **Break**：L3 新增/修改关键规则时必需；L2 关键规则或测试有效性存疑时也执行。用最小语义破坏证明用例抓住目标错误，不能靠破坏构建冒充；同语义旧失败证据可复用并说明覆盖关系。
- 实验在隔离副本、夹具或模拟执行器上进行，保留用户工作区；真实破坏实验只在明确授权的隔离目标执行。纯新功能无可回退旧行为时可说明 Red 不适用，关键规则 Break 仍按触发条件执行；L1 纯文档的行为 Red/Break 不适用。

### 最终版本与 CI

验收身份包含 HEAD 及相关未提交/未跟踪输入的内容快照或 SHA-256；相关输入均已提交且未变化时可用 SHA 标识，无 HEAD 时记录分支和相关内容快照。路径清单和空 diff 不能代替内容身份。身份覆盖实际被检查的代码、配置、语料、规则和必要产物；派生报告可排除循环哈希并说明原因。后续改变输入须补验受影响部分；旧结果不能直接转为当前通过。

当前 [CI](../.github/workflows/ci.yml) 仅执行后端 vet/test/build，以及前端 npm ci、lint、测试类型检查、test、build（含 12 路由分包）。后端提供一次性ParadeDB测试库（含pgvector/pg_search）。Compose发布冒烟、benchmark工具/fixture冒烟、Collector/Prometheus配置与告警检查改为按需手动运行；模型/MinIO/OCR及真实观测部署不在CI范围。

当任务涉及提交、合并或发布且该 CI 是必需门禁时，必须确认最终目标提交的适用 CI **实际结束且通过**。运行中、取消、跳过、未启动均不能当通过；本地与 CI 不替代缺失的必需检查。未查询远端时如实写未查询，不推断分支保护。纯本地文档交付不要求为获得 CI 回执而自行提交或推送。

## 本地检查

从仓库根目录确定下表工作目录，每次命令/工具调用显式设置该目录，使用当前可用 shell。PowerShell 可用 `Set-Location`，POSIX shell 可用 `cd`；目录切换不跨工具调用隐式延续。Go SQLite 测试需要 CGO 和 C 编译器，工具版本以 `backend/go.mod`、`frontend/package.json` 和 CI 为准。

| 检查 | 工作目录 | 命令 |
| --- | --- | --- |
| 后端受影响包（示例） | `backend` | `go test ./internal/retrieval` |
| 后端全量 | `backend` | `go test ./...` |
| 后端静态检查 | `backend` | `go vet ./...` |
| 后端构建 | `backend` | `go build ./...` |
| 前端受影响文件（示例） | `frontend` | `npm test -- src/pages/Chat/ChatPage.test.tsx` |
| 前端全量 | `frontend` | `npm test` |
| 前端 lint | `frontend` | `npm run lint` |
| 测试 TypeScript | `frontend` | `npm run typecheck:test` |
| 前端构建与路由分包 | `frontend` | `npm run build` |
| 手动 RAG evals 工具回归 | 仓库根目录 | `python3 -m unittest discover -s benchmarks/tests -v` |

示例目标替换为受影响包/文件；先定向检查，只有范围、失败或新疑点需要时才扩大。`typecheck:test` 按 `tsconfig.test.json` 的 include 检查测试，不等同于所有测试文件的类型检查；`verify:route-chunks` 依赖 `dist/assets`，已由 build 调用，不重复当作独立构建。

本机默认 Vitest 并发曾出现内存耗尽；需要限制并发时，在 `frontend` 运行 `node node_modules/vitest/vitest.mjs run --maxWorkers 2`。构建工具若无法使用系统临时目录，可将当前进程的 `TEMP` / `TMP` 指向工作区内可写临时目录；不要因此修改产品配置或覆盖正在使用的构建。

## 运行与初始化入口

下列命令按 [开发约定](00-ai-development-guide.md#执行边界) 核实目标后执行，读取入口不代表本次必须运行。安装、依赖准备和完整操作见 [README](../README.md)，已有库升级与生产账号见 [部署运维](13-deployment.md)。

| 目的 | 工作目录 | 命令 | 影响 |
| --- | --- | --- | --- |
| 依赖诊断 | `backend` | `go run ./cmd/doctor` | 访问实际配置的数据库/Redis等依赖，不等同于模型质量验收 |
| 数据库初始化/升级 | `backend` | `go run ./cmd/migrate` | 自动补齐台账缺失SQL；无台账旧库先核对已知结构；已有业务目标须停写备份 |
| 迁移状态 | `backend` | `go run ./cmd/migrate -status` | 只读显示已完成/待执行/可接管项，不创建台账 |
| 本地开发账号 | `backend` | `go run ./cmd/seed` | 创建账号，不覆盖已存在账号；生产不用默认开发口令 |
| 首位系统管理员 | `backend` | `go run ./cmd/bootstrap-admin -username admin` | 提升明确选定的已有账号；新建与密码要求见部署指南 |
| 后端开发服务 | `backend` | `go run ./cmd/server` | 启动 API 与文档/清理/评测 worker，可能写真实数据或调用模型 |
| 前端开发服务 | `frontend` | `npm run dev -- --host 127.0.0.1 --port 5173` | 连接配置的后端；浏览器操作的目标仍须核实 |

## 真实服务入口

### PostgreSQL 与 MinIO

| 开关 | 测试范围 | 数据边界 |
| --- | --- | --- |
| `RAG_TEST_POSTGRES_DSN` | repository 的 pgvector、关键词、权限/锁/并发、完整迁移，以及 database 的时间迁移 | 未设置 DSN 时跳过；使用专用测试库与随机 schema/事务，完整迁移可能创建库级 vector 扩展；不启动业务 worker |
| `RAG_TEST_MINIO_*` | 私有 bucket 的上传、读取、字节一致性、物化及删除 | 三项连接变量齐备即运行；必须另显式指定本次授权的 `RAG_TEST_MINIO_BUCKET`，不清空业务 bucket |

入口及变量见 [PostgreSQL 并发测试](../backend/internal/repository/postgres_concurrency_integration_test.go)、[完整迁移测试](../backend/internal/repository/knowledge_workflow_postgres_integration_test.go)、[时间迁移测试](../backend/internal/database/timestamp_migration_integration_test.go)、[MinIO 测试](../backend/internal/storage/minio_integration_test.go)。当前CI显式提供一次性PostgreSQL测试DSN；本地运行也须使用已授权的专用测试库，不能替换为部署数据库。完整迁移入口为 `TestPostgresKnowledgeWorkflowMigrationsAndDocumentScope`；现有 schema 单元测试使用 SQLite，不能据此宣称 PostgreSQL 生产启动约束已实测。

MinIO 测试若省略 `RAG_TEST_MINIO_BUCKET` 会回落到 `rag-documents`，不是强制隔离保护；`EnsureReady` 可能创建 bucket。操作者须显式指定已授权测试 bucket，并核对对象上传与删除范围，不因 UUID 对象路径自动取得业务 bucket 授权。

repository 的测试 schema 使用 `rag_it_<UTC 时间戳>_<随机>`，连接带 `lock_timeout=5s`、`statement_timeout=60s`。正常结束自动清理；测试进程被强制中止时 cleanup 可能不执行，后续测试只回收超过 24 小时的同格式 schema。其他 schema 不受影响。

`internal/migration` 的旧库接管测试使用同一显式DSN，但会在该专用测试服务器创建并删除随机 `rag_migration_*` 数据库，因此测试账号需要CREATEDB权限。独立数据库避免历史004的跨schema同名约束探针污染基线；只向可丢弃测试实例提供此DSN。普通测试不改指纹文件；`RAG_TEST_GENERATE_LEGACY=1` 专用于显式重新生成维护用指纹，运行方式见 `backend/internal/migration/testdata/README.md`。

### 模型合同

密钥只从环境读取，不写入命令、文档或提交。下列测试产生真实调用及可能的费用，默认跳过；运行前核实端点、模型与授权范围。

| 场景 | 环境变量 | 在 backend 目录运行 |
| --- | --- | --- |
| 有依据、资料不足、隐私拒答；JSON/SSE | `RAG_TEST_CHAT_PROVIDER=1`、`RAG_TEST_CHAT_BASE_URL`、`RAG_TEST_CHAT_API_KEY`、逗号分隔的 `RAG_TEST_CHAT_MODELS` | `go test ./internal/service -run '^TestRealChatProviderRefusalContract$' -count=1 -v` |
| 严格依据、冲突、历史误导、提示注入、常识标注；9 类 × JSON/SSE | `RAG_TEST_CHAT_GROUNDING=1` 和同一组 BASE_URL/API_KEY/MODELS；不依赖 `RAG_TEST_CHAT_PROVIDER` 开关 | `go test ./internal/service -run '^TestRealChatGroundingContract$' -count=1 -v` |
| 精排目标文档首位、ID 完整/不重复、有限分数与降序 | `RAG_TEST_RERANK_PROVIDER=1`、`RAG_TEST_RERANK_BASE_URL`、`RAG_TEST_RERANK_API_KEY`、`RAG_TEST_RERANK_MODEL` | `go test ./internal/provider/rerank -run '^TestRealRerankProviderContract$' -count=1 -v` |

这些测试不打开业务数据库。合同通过不代表总体回答准确率、任意语言或业务语料质量；完整召回、Prompt 与 citations 仍须独立检查。真实回答需人工审读，不能把词面断言或相关性分数当成事实证明。

### OCR、浏览器与可观测性

- OCR 真实入口需显式 `RAG_TEST_PDF_OCR=1`，在授权的测试 PDF 上运行受信任的 Poppler/Tesseract；验证工具、语言、取消与资源上限，不能用合成校对快照证明真实识别准确率。配置见 [环境配置](08-env-config.md#文档工作流pdf-ocr-配置)。
- 本地集成浏览器使用 **1920×1080**，运行真实生产路由；明确哪些 HTTP 服务是替身。触屏、读屏器与其他浏览器的历史覆盖有限，不能据桌面检查宣称全部通过。
- 当前dev包含Recorder、OTel工作流与指标测试及Collector/Prometheus配置/规则，入口见 [当前实现](38-observability.md#当前实现与验证)。真实OTLP转发开关为 `RAG_TEST_OTLP_ENDPOINT` / `RAG_TEST_OTLP_METRICS_ENDPOINT`，仅使用明确授权的专用Collector；真实模型、业务库和MinIO不因观测任务自动获得测试授权。

## 候选版本发布清单

1. 固定提交、依赖锁与构建产物；对同一版本执行后端/前端门禁。先区分已有工作区改动的归属，再决定提交范围。
2. 在授权的隔离 PostgreSQL 执行全部 SQL 迁移与生产启动检查；核对业务环境自己的迁移记录。迁移要求以 [数据库设计](03-database-design.md) 和当前 SQL/启动检查为准，不能凭历史交接判断目标库已经升级。
3. 按 [部署运维](13-deployment.md) 备份同一停写窗口的数据库、MinIO、历史本地文件与配置，验证恢复；随后只执行尚未应用的迁移，运行单个 backend。
4. 1920×1080 验证登录、上传/失败/重试、问答与引用、历史定位/编辑确认、双标签重生成、归档和撤权；检查最终统一导航布局，等待目标页标志后再断言。
5. 对实际发布的Embedding、Rerank、Chat、所用存储（local/MinIO）及启用的OCR完成真实链路；核对citations只来自本轮进入Prompt的候选，严格/降级状态不混淆。
6. 验证SIGTERM、正在生成的SSE、文档任务恢复、代理超时/请求体上限，以及实际日志/指标。Trace/告警在候选包含或用户要求该能力时按对应方案验收；已列为目标但缺载体时保持待验证，不能改写成N/A。
7. 记录未覆盖项与剩余风险，按 [有效待办](15-backlog.md) 判断其是否影响本次发布；不得把未知状态标为通过。

## 已有证据索引

完整结果按月份保存在 [验证记录](verification/README.md)，另有 [早期摘要](verification/legacy-summary.md)。下表保留旧任务锚点，已有链接仍可定位；点击任务 ID 阅读原始版本、结果和限制。历史通过不替代当前版本验收。

| 任务 | 内容与记录日期 |
| --- | --- |
| <a id="docs-opt-001文档导航与现行合同整理2026-12-09"></a>[DOCS-OPT-001](verification/2026-12.md#docs-opt-001文档导航与现行合同整理2026-12-09) | 文档导航与现行合同整理（2026-12-09） |
| <a id="doc-agent-002工程约定去重与全局对齐2026-12-09"></a>[DOC-AGENT-002](verification/2026-12.md#doc-agent-002工程约定去重与全局对齐2026-12-09) | 工程约定去重与全局对齐（2026-12-09） |
| <a id="auto-migrate-001迁移台账与自动升级2026-12-07"></a>[AUTO-MIGRATE-001](verification/2026-12.md#auto-migrate-001迁移台账与自动升级2026-12-07) | 迁移台账与自动升级（2026-12-07） |
| <a id="bug-subquery-001多子查询按局部排名合并2026-12-07"></a>[BUG-SUBQUERY-001](verification/2026-12.md#bug-subquery-001多子查询按局部排名合并2026-12-07) | 多子查询按局部排名合并（2026-12-07） |
| <a id="bug-summary-001异步摘要历史修订保护2026-12-07"></a>[BUG-SUMMARY-001](verification/2026-12.md#bug-summary-001异步摘要历史修订保护2026-12-07) | 异步摘要历史修订保护（2026-12-07） |
| <a id="opt-batch1-001第一批可靠性修复与工程整理2026-12-01"></a>[OPT-BATCH1-001](verification/2026-12.md#opt-batch1-001第一批可靠性修复与工程整理2026-12-01) | 第一批可靠性修复与工程整理（2026-12-01） |
| <a id="ci-fix-002ci失败修复与任务精简2026-11-30"></a>[CI-FIX-002](verification/2026-11.md#ci-fix-002ci失败修复与任务精简2026-11-30) | CI失败修复与任务精简（2026-11-30） |
| <a id="evals-bm25-004bm25版本固定题集回归对比2026-11-27"></a>[EVALS-BM25-004](verification/2026-11.md#evals-bm25-004bm25版本固定题集回归对比2026-11-27) | BM25版本固定题集回归对比（2026-11-27） |
| <a id="evals-scale-003官方200文档与200题基线2026-11-2526"></a>[EVALS-SCALE-003](verification/2026-11.md#evals-scale-003官方200文档与200题基线2026-11-2526) | 官方200文档与200题基线（2026-11-25–26） |
| <a id="evals-run-002当前版本48题与性能实测2026-11-25"></a>[EVALS-RUN-002](verification/2026-11.md#evals-run-002当前版本48题与性能实测2026-11-25) | 当前版本48题与性能实测（2026-11-25） |
| <a id="evals-001手动-rag-离线评测2026-11-25"></a>[EVALS-001](verification/2026-11.md#evals-001手动-rag-离线评测2026-11-25) | 手动 RAG 离线评测（2026-11-25） |
| <a id="doc-agent-001agent-工程文档整理2026-11-18"></a>[DOC-AGENT-001](verification/2026-11.md#doc-agent-001agent-工程文档整理2026-11-18) | Agent 工程文档整理（2026-11-18） |
| <a id="doc-cleanup-001文档清理2026-11-18"></a>[DOC-CLEANUP-001](verification/2026-11.md#doc-cleanup-001文档清理2026-11-18) | 文档清理（2026-11-18） |
| <a id="ci-fe-001前端视口样式-ci-失败核验2026-11-18"></a>[CI-FE-001](verification/2026-11.md#ci-fe-001前端视口样式-ci-失败核验2026-11-18) | 前端视口样式 CI 失败核验（2026-11-18） |
| <a id="feat-slim-001已确认功能收敛2026-11-19"></a>[FEAT-SLIM-001](verification/2026-11.md#feat-slim-001已确认功能收敛2026-11-19) | 已确认功能收敛（2026-11-19） |
| <a id="env-local-001orbstack与ollama本地部署2026-11-19"></a>[ENV-LOCAL-001](verification/2026-11.md#env-local-001orbstack与ollama本地部署2026-11-19) | OrbStack与Ollama本地部署（2026-11-19） |
| <a id="merge-obs-001合并远端监控与本地功能收敛2026-11-19"></a>[MERGE-OBS-001](verification/2026-11.md#merge-obs-001合并远端监控与本地功能收敛2026-11-19) | 合并远端监控与本地功能收敛（2026-11-19） |
| <a id="env-obs-002本机环境更新与监控部署2026-11-19"></a>[ENV-OBS-002](verification/2026-11.md#env-obs-002本机环境更新与监控部署2026-11-19) | 本机环境更新与监控部署（2026-11-19） |
| <a id="bug-ime-001中文输入法确认回车误发送2026-11-19"></a>[BUG-IME-001](verification/2026-11.md#bug-ime-001中文输入法确认回车误发送2026-11-19) | 中文输入法确认回车误发送（2026-11-19） |
| <a id="data-demo-001本机演示资料2026-11-19"></a>[DATA-DEMO-001](verification/2026-11.md#data-demo-001本机演示资料2026-11-19) | 本机演示资料（2026-11-19） |
| <a id="bug-md-001聊天原文预览markdown排版2026-11-20"></a>[BUG-MD-001](verification/2026-11.md#bug-md-001聊天原文预览markdown排版2026-11-20) | 聊天原文预览Markdown排版（2026-11-20） |
| <a id="bug-preview-001来源预览掉到页面下方2026-11-20"></a>[BUG-PREVIEW-001](verification/2026-11.md#bug-preview-001来源预览掉到页面下方2026-11-20) | 来源预览掉到页面下方（2026-11-20） |
| <a id="rel-compose-001dockercompose发布候选2026-11-20"></a>[REL-COMPOSE-001](verification/2026-11.md#rel-compose-001dockercompose发布候选2026-11-20) | Docker/Compose发布候选（2026-11-20） |
| <a id="bench-rag-001性能与回答质量基线2026-11-21"></a>[BENCH-RAG-001](verification/2026-11.md#bench-rag-001性能与回答质量基线2026-11-21) | 性能与回答质量基线（2026-11-21） |
| <a id="bench-suite-001仓库内可复用基准工具2026-11-21"></a>[BENCH-SUITE-001](verification/2026-11.md#bench-suite-001仓库内可复用基准工具2026-11-21) | 仓库内可复用基准工具（2026-11-21） |
| <a id="bug-palette-001命令面板焦点轮廓裁切2026-11-22"></a>[BUG-PALETTE-001](verification/2026-11.md#bug-palette-001命令面板焦点轮廓裁切2026-11-22) | 命令面板焦点轮廓裁切（2026-11-22） |
| <a id="feat-home-001首页提问直接进入对话2026-11-22"></a>[FEAT-HOME-001](verification/2026-11.md#feat-home-001首页提问直接进入对话2026-11-22) | 首页提问直接进入对话（2026-11-22） |
| <a id="doc-ux-001用户体验评审文档整理2026-11-23"></a>[DOC-UX-001](verification/2026-11.md#doc-ux-001用户体验评审文档整理2026-11-23) | 用户体验评审文档整理（2026-11-23） |
| <a id="ux-flow-001体验评审第一批任务衔接2026-11-23"></a>[UX-FLOW-001](verification/2026-11.md#ux-flow-001体验评审第一批任务衔接2026-11-23) | 体验评审第一批任务衔接（2026-11-23） |
| <a id="perf-fe-001前端性能优化与大文件拆分2026-11-24"></a>[PERF-FE-001](verification/2026-11.md#perf-fe-001前端性能优化与大文件拆分2026-11-24) | 前端性能优化与大文件拆分（2026-11-24） |
| <a id="feat-bm25-001paradedb-bm25-关键词检索升级2026-11-27"></a>[FEAT-BM25-001](verification/2026-11.md#feat-bm25-001paradedb-bm25-关键词检索升级2026-11-27) | ParadeDB BM25 关键词检索升级（2026-11-27） |

## 记录格式

新增验证结果写入 `docs/verification/YYYY-MM.md`，注明任务 ID、日期、被测版本/改动范围、命令、真实/替身边界、结果、证据位置和未满足项，并在上表登记入口；新月份同步 [记录导航](verification/README.md)。保持原 ID 和历史结果，后续复验追加记录，不把旧失败或未知覆盖为通过。临时端口、PID、曾经使用的账号和重复清理日志留在本地运行产物，不写入现行部署说明。
