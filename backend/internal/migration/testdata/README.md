# 旧库接管结构基线

`legacy-047.json` 保存 PostgreSQL 16 的完整047业务结构，以及048–053的7份独立结构差分，绑定001–053共55份历史SQL的SHA-256。它由全新专用数据库执行真实SQL生成；两份010和两份049按完整文件名保留。运行时只读嵌入该文件，不在业务数据库临时生成参考结构。

指纹包含列类型/默认值/空值、约束及外键内部触发器状态、索引定义/有效状态、业务触发器、RLS等。只在SQL标识符位置归一化目标schema名称，保留字符串常量。向量列维度显式规范为 `vector(*)`，接管不会重跑002或改变已有向量维度。表OID、物理存储及所有者不作为版本身份。

维护时，在 `backend` 工作目录设置指向可丢弃 PostgreSQL 16/ParadeDB 实例的 `RAG_TEST_POSTGRES_DSN`（需要CREATEDB权限），再执行：

```bash
RAG_TEST_GENERATE_LEGACY=1 go test ./internal/migration -run '^TestGenerateLegacyManifest$' -count=1
go test ./internal/migration -count=1
```

生成器只执行到053，后续新增迁移不需要重生成此历史基线。新增支持的旧库版本、调整catalog格式或修复归一化时，核对生成差异和全部接管/拒绝用例。不要为容忍未知结构或已被修改的历史SQL而更新基线。接管仅说明当前结构符合已知合同，不能还原数据回填的历史或真实执行日期。
