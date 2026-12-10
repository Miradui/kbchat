# 早期验收摘要

[证据导航](README.md) · [现行验收规则](../14-verification.md)

以下为原验证文档中的摘要表，保留原时间、证据与适用限制。它包含早期测量及 2026-11 的零散检查，不能代替按任务记录或当前版本复验。

以下按当时版本与环境保存验证结果；历史记录不替代当前版本检查。路径用代码表示，避免把被忽略且可能不存在的产物当成仓库必备文件。

| 时间与范围 | 证据及结论 | 适用限制 |
| --- | --- | --- |
| 2026-09，交互修复与前端工程化 | `output/playwright/continue-audit-*`；批量操作、头像、异步状态、焦点与 CI 本地检查 | 旧布局；不替代当前导航复验 |
| 2026-09-28，混合检索、管理员、用量与重建 | `output/continue-p1-samples.json`、`output/continue-p7-real.log`、`output/continue-*`；独立 PG、真实模型与浏览器 | 12 题小样本；不证明总体召回提升 |
| 2026-09-28，真实 Rerank 与 citations | `output/rerank-acceptance.json`、`output/rerank-wire.jsonl`、`output/rerank-sse.json`；严格精排、JSON/SSE、Prompt 与引用映射 | 合成问题和当时模型/语料 |
| 2026-09，Redis 与 40 题参数校准 | `output/redis-wait-before.json`、`output/redis-wait-after.json`、`output/redis-recovery-real.json`；`output/rerank-business-cases.json`、`output/rerank-business-calibration.json` | 候选 TopK=3/阈值0.95 未应用；复核仍有 2 道无答案题过阈值，不据此修改全局默认 |
| 2026-09-29，严格依据、MinIO、PDF、协作 | `output/grounding-model-final.log`、`output/grounding-acceptance.json`；18/18 依据场景、6/6 原拒答合同、真实私有 MinIO 和多角色浏览器 | 有限模型/语言/样本；当时无 OCR，后续高亮另测 |
| 2026-09-29，手动多库与自动范围 | `output/multi-acceptance.json`、`output/multi-wire.jsonl`；`output/auto-scope-*`、`output/scope-db-upgrade-*.json` | 手动多库含真实服务；自动范围当轮主要是 fixture，后续真实自动问答见下一行 |
| 2026-09-30，阅读与窄屏布局 | `output/ui-resume-full-tests.log`、`output/playwright/ui-refine-*`、`output/playwright/ui-resume-reader-*` | 旧蓝色布局和 API 夹具，不代表当前最终布局 |
| 2026-10-08，PDF、高亮、自动问答与长历史 | `output/ui-sequence-acceptance.json`、`output/followup-20261008/`、`output/doc-followup-acceptance.json`、`output/history-20261008/` | 真实 PDF/模型与隔离 PG；本机 1000 条夹具首屏中位 910.7→290.8ms，不泛化到远端容量 |
| 2026-10-13，会话内容搜索 | `output/chat-search-20261013/api-checks.json`、`output/chat-search-20261013/browser-flow.log` | 局部历史与权限已测；无大规模数据库性能结论 |
| 2026-10-13，收藏/分支/模板/版本对比/文件夹/表格 | `output/features-20261013/api-results.json`、`output/features-20261013/cleanup.json` | 独立 PostgreSQL 与真实 worker，模型固定响应；不代表业务已发布 |
| 2026-10-15，上传恢复、表格设置、版本策略、OCR | `output/workflow-20261015/`、`output/playwright/workflow-*`、`output/ocr-tools/` | 本地 OCR 工具和隔离环境；不证明任意扫描件准确率 |
| 2026-10-19，草稿/指定文档/编辑/校对/质量闭环 | `output/knowledge-workflow-20261019/api-results.json`、`output/knowledge-workflow-20261019/cleanup.json` | PG 与固定模型；校对页面使用合成快照，不是完整 OCR 识别重验 |
| 2026-10-19，统一导航布局 | `output/perplexity-frontend-20261019/`；最终回归 108 文件/900 项 | 最终导航浏览器脚本提前结束，旧布局图证不代表最终布局通过 |
| 2026-10-20，全仓审查 | Git 中的该轮审查与修复历史；`output/release-review-20261028/coverage.json` 为后续发布复核覆盖记录 | 未关闭事项保留在待办；不把已修复结论继续列为缺陷 |
| 2026-10-28，发布边界修复 | `output/release-fix-20261028/verification-summary.json`；27 包/1568 pass 事件（含一次性 PG）、前端108文件/914项及构建 | 只证明当轮工作区；5 项真实服务测试跳过，恢复演练/固定发布版本仍待完成 |
| 2026-11-05，知识库提示词交互 | `frontend/src/test/fixtures/answer-prompt/runs/latest/`、`output/answer-prompt-followup-20261105/` | 生产页面与 HTTP 夹具；16 文件/191 项，不代表模型效果验证 |
| 2026-11-10，Trace 与日志关联 | `backend/internal/router/testdata/observability/runs/latest/`、`output/observability-20261110/` | 真实 Jaeger，业务数据库/模型/存储为夹具 |
| 2026-11-11，Metrics 与告警 | `output/observability-phase2-20261110/live/`、同一 router 稳定结果；27 包/1534 pass 事件、6包race、18查询、10组告警通过 | 真实 Collector/Prometheus/Grafana/Jaeger；历史样本重启保留，业务库/真实模型/MinIO/容器运行未联调 |
| 2026-11-19，提交前本地回归 | `output/git-push-20261119/verification-summary.json`；后端 `go test -count=1 ./...` 27个有测试包通过，vet/build通过；前端110文件/922项中921项通过，lint、测试类型检查、构建及11路由分包检查通过 | `viewport-units.test.ts` 发现 `library.css` 的既有 `40vh`，1项失败；测试与样式均与原HEAD一致。构建改用工作区临时目录后通过；真实服务测试开关关闭，未运行真实服务、迁移或部署验收 |
