# AICP (Go) 架构设计规范 (`ARCHITECTURE`)

## 1. 技术基线与交付定位

- **Go 工具链基线**：`go 1.22`+（模块路径 `github.com/hazure/aicp`），强制纯 Go 无 CGO 编译（`CGO_ENABLED=0`）。
- **依赖政策**：R1 阶段仅使用 Go 标准库；后续阶段如需引入第三方库，须先列明清单并获得显式授权。
- **二进制交付边界**：AICP 以独立可执行二进制（Termux ARM64 原生 `aicp` 与 Box64 + Wine 下的 Windows `amd64` `aicp.exe`）交付给 AICLauncher（AICL）调用。AICL 不直接 `import` Go 包，仓库禁止提供对外导出的 `pkg/` 目录，唯一外部契约为 CLI `--json` 协议与 `internal/contract` 定义的 JSON Schema。

---

## 2. 分层目录结构

| 目录 | 职责与边界 |
| --- | --- |
| `cmd/aicp/` | CLI 主入口与子命令路由（`version`、`modules`、`validate-manifest`、`verify`、`apply`、`rollback`），仅负责参数解析、流分离与装配 |
| `internal/contract/` | 对外稳定的 JSON 响应信封、`VerifyResult`/`ApplyResult`/`RollbackResult` 与 `PatchManifest` 结构体定义，封装 `Emitter` 强制分离 `stdout`/`stderr` |
| `internal/registry/` | 线程安全动态能力注册表（`Register`/`Unregister`/`SetEnabled`/`Resolve`/`ResolveAll`），支持版本/依赖/来源元数据与模块动态热插拔 |
| `internal/config/` | 软编码配置与外部模块配置加载器（`aicp.json`、`aicp_modules.json`、`AICP_*` 与 `AIC_GAME_DIR`） |
| `internal/manifest/` | AICP 独立补丁清单解析、schema 校验与 Kahn 拓扑依赖排序（支持 `dependsOn`/`before`/`after`、分层与环检测） |
| `internal/storage/` | 跨平台路径解析 `PathResolver`、流式原子写盘与安全沙盒 `Sandbox`（防目录穿越、符号链接逃逸与系统关键路径覆写） |
| `internal/compat/` | 游戏版本兼容规则匹配（精确、`*` 通配与比较符）、流式 SHA-256 校验器与 `_sha.txt` 双向格式同步 |
| `internal/pecli/` | 通用流式 PE32/PE32+ 与 ECMA-335 CLI 元数据解析工具包 |
| `internal/patcher/` | 零业务硬编码的插件化编排引擎（`CorePipeline`、`ActionHandler`、`ModuleFactory`、`StageHook`/`LifecycleHook` 链） |
| `internal/modules/` | 独立解耦的业务补丁模块（`unsafeassem`、`unmosaic`、`shasync`）与工厂装配器（`builtin`） |
| `internal/version/` | 构建期 `-ldflags` 注入的版本与目标平台元数据 |
| `docs/migration/` | 原 Python 项目全量盘点与 `[WINE-PATH-RISK]` 迁移基线报告 |
| `testdata/golden/` | 原 Python 行为黄金夹具样本目录 |

---

## 3. 与 AICL 的 CLI JSON 通信契约

### 3.1 `stdout` / `stderr` 严格流分离与进度流协议

在 `--json` 模式下：
- **`os.Stdout`**：仅输出一条合法的单行 JSON `ResponseEnvelope`（`schemaVersion`、`command`、`success`、`data`、`error`、`timestamp`），严禁混入任何调试打印、进度条或普通日志，确保 AICL（Kotlin / Gson）可直接零错误反序列化。
- **`os.Stderr`**：所有 `[INFO]`、`[WARN]`、`[ERROR]`、`[HOOK]` 与 `[PROGRESS]` 进度输出统一写入 `stderr`。
- **AICL `stderr` 进度条协议（R4）**：开启 `--progress` 或 `AICP_PROGRESS=true` 时，向 `stderr` 输出节流、单调递增的 `[PROGRESS]` 行（从 `0%` 至 `100%`），推荐 AICL Kotlin 端正则解析规则：
  - 正则：`^\[PROGRESS\]\s+(\d{1,3})%(?:\s+\(([^)]+)\))?$`
  - 分组 1：整数百分比（`0`–`100`）；分组 2（可选）：当前阶段与计数（如 `apply 1/2`、`sha-check 4/4`）。
- **错误响应**：业务或校验失败时，同时返回非零退出码并在 `stdout` 输出包含 `error.code` 与 `error.message` 的合法 JSON 信封。

### 3.2 与 AICL `catalog.json` v2 及目录路由衔接

- **Catalog 通道**：AICP 清单对应 AICL `catalog.json` v2 中的 `category: "AICP"`，共享 `id`、`version`、`sha256`、`compatibleGameVersions` 核心语义，并补充补丁动作声明（`actions`）与回滚元数据（`rollback`）。
- **安装目录约定**：对接 AICL `StoragePathProvider` 下的 `Games/<Version>-AliceInCradle`（游戏启动目标 `stub.exe`）及 `Mods/aicp/<id>`，由 `internal/storage.PathResolver` 软编码解析，零硬编码路径。

---

## 4. Box64 + Wine 跨平台路径与 Windows 交叉编译规范

### 4.1 跨平台路径规则

- 严禁在代码中硬编码 `/data/data/...`、`/home/...`、`C:\...` 或 `Z:\...`。
- `internal/storage` 显式区分 POSIX 路径、Windows 盘符路径与 UNC 路径，禁止通过字符串拼 `"/"` 构造路径；对来自清单的相对路径强制执行穿越检查（拦截 `..`、NUL 字节与盘符注入）。
- 针对 Wine 映射底层 Linux 大小写敏感文件系统造成的路径偏差，`ResolveExistingRelative` 在精确命中失败后按分段进行受控大小写不敏感回退探测。

### 4.2 Windows（Box64 + Wine）交叉编译标准命令

通过 `-trimpath -ldflags="-s -w"` 剥离本地构建路径、符号表与 DWARF 调试信息，减小 `.exe` 体积并缩短 Box64 + Wine 冷启动加载耗时（无 `init()` 重型初始化）：

```bash
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o aicp.exe ./cmd/aicp
```

本地交叉编译、可选 UPX 打包与标准验证可通过仓库根目录 `Makefile` 执行（`make check`、`make build-windows`、`make build-windows-upx`、`make bench`、`make test-race`）。

---

## 5. R1 → R2 → R3 → R4 演进边界

| 阶段 | 核心边界 |
| --- | --- |
| **R1** | 建基与规范对齐：规则重构、Go 分层骨架、动态注册表、`--json` CLI 最小入口、Python 全量盘点与黄金夹具建档（**不移植业务代码、不修改原 Python 文件**） |
| **R2** | 等价移植：`patch_unsafeAssem.py`、`unmosaic.py`、`update_sha.py` 逐模块等价移植至 Go（`CorePipeline` + `verify`/`apply`/`rollback` CLI），消解全部 `[WINE-PATH-RISK]` 并通过 `testdata/golden/` 回归对比 |
| **R3** | 架构深化：业务模块（`unsafeassem`/`unmosaic`/`shasync`）彻底剥离出 `CorePipeline`，引入 `aicp_modules.json` 热插拔、`StageHook` 链、Kahn 拓扑依赖排序与 `Sandbox` 深度防御 |
| **R4（当前）** | v8 性能优化：全链路流式 I/O、`sync.Pool` 缓冲复用（`internal/perf`）、同层受控 Goroutine 并发与并行 `_sha.txt` 校验、`stderr` `[PROGRESS]` 协议、`-trimpath` 极简构建与基准/压力报告（`docs/perf/r4-v8-benchmark.md`） |
