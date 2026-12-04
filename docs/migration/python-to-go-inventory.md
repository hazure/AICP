# 原 Python 项目全量盘点与 Go 移植基线 (`python-to-go-inventory`)

> 基线来源：`~/aicp`（`https://github.com/hazure/AICP.git`，基线分支 `feat/r1-aicp-go-foundation`）
> 盘点状态：**已归档（迁移完成）** — 原根目录 Python 脚本（`patch_unsafeAssem.py`、`unmosaic.py`、`update_sha.py`）已完成 Go 等价移植并通过 `testdata/golden/` 回归验证后正式下线移除；现保留 `testdata/golden/` 黄金样本与 `src/stub_perfect.c`。
> 目标模块：`github.com/hazure/aicp`（Go `1.22`+，`CGO_ENABLED=0`，纯标准库）

---

## 1. 保留资产清单（R2 纯补丁集移植基线）

经过精简清理后，原项目仅保留与底层二进制修补、哈希同步及原生无 CRT 启动桩直接相关的核心资产，**无任何第三方 Python 运行时依赖**：

| 原文件路径 | 核心职责 | 输入格式 | 输出格式 | 第三方依赖 | 目标 Go 包归属 | 移植优先级 | 潜在移植风险 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `patch_unsafeAssem.py` (704 行) | 解析 PE32/PE32+ 与 CLI `#US` UserString Token，动态定位 `XX.IN::Awake()` 反虚拟机校验块，原子原地替换 25 字节 IL（`br.s` + NOP）并同步 `StreamingAssets/_sha.txt`；支持 `--force-skip-sha` 与 `--test` | `unsafeAssem.dll` / 游戏目录 / `AIC_GAME_DIR` / `_sha.txt` | 原地修改的 DLL、`.orig` 备份、更新后的 `_sha.txt`、结构化输出 | 无（纯标准库） | `internal/patcher` + `internal/compat` + `internal/storage` | **P0** | 需严格保持 25 字节等长与 RVA 零漂移；须处理 Wine 文件占用锁与大小写路径差异 `[WINE-PATH-RISK]` |
| `unmosaic.py` (1465 行) | 完整 PE32/PE32+ 与 ECMA-335 元数据（`#~`/`#-`, `#Strings`, `#Blob`）解析；动态定位 `FnDrawMosaic` 并按 `MethodDefSig` 返回类型生成 Tiny/Fat IL 桩（含 `MoreSects` EH 剥离）；支持 `--restore` 与合成 DLL 自测 | `Assembly-CSharp.dll` / 游戏目录 / `--method` / `--type` / `--mode` | 原地修改的 DLL、`.orig` 备份、同步 `_sha.txt`、结构化输出 | 无（纯标准库；测试可选外部 `mcs`/`mono`） | `internal/patcher` + `internal/compat` | **P0** | Fat Header `MoreSects` 剥离、压缩整数边界与 64 位表索引兼容性；路径与原子替换风险 `[WINE-PATH-RISK]` |
| `update_sha.py` (92 行) | 读取 `StreamingAssets/_sha.txt` 条目，逐文件重算 SHA-256 并更新（生成 `.prev` 备份） | 游戏目录 / `AIC_GAME_DIR` / `_sha.txt` | 更新后的 `_sha.txt` 与 `_sha.txt.prev` | 无（纯标准库） | `internal/compat` + `internal/patcher` | **P0** | 原实现非原子写入（`open(..., "w")`），且仅处理双行格式（Go 版须统一兼容单行/双行格式与原子替换）；路径大小写风险 `[WINE-PATH-RISK]` |
| `src/stub_perfect.c` (73 行) | 极简 Win64 Zero-CRT 启动桩（锚定进程目录、加载 `UnityPlayer.dll` 并调用 `UnityMain2`，异常弹窗提示） | Win32 CLI -> `UnityMain2` 退出码 | `stub.exe`（供 AICL 运行时后端拉起） | Win32 API / MinGW | 保留为独立 Win64 C 源码（不移植为 Go，保持 ~2.5 KB 极小体积） | 保留不移植 | 需保持与 AICL `stub.exe` 启动契约及交叉编译说明一致 |
| `docs/principles/*`、`docs/bypass/*`、`docs/guide/compiler.md`、`docs/disclaimer.md`、`docs/README.md` | Themida/Unity 检测机理、IL 字节码重定向、SHA 同步与 `stub_perfect.c` 编译技术规范 | Markdown 技术文档 | — | 无 | 只读技术规范参考 | 保留不移植 | 与后续 Go 文档保持引用清晰 |

---

## 2. 已移除的冗余历史资产清单（清理归档说明）

为保证 AICP 仓库职责严格收敛为“适配 AICL 的纯 Go 补丁集”，以下与核心补丁逻辑无关或已被 AICL 宿主接管的冗余文件已在清理提交中从工作树移除（历史记录仍可按需通过 Git 早期提交追溯）：

| 已移除路径 | 原用途 | 移除原因 |
| --- | --- | --- |
| `launcher/`、`launcher.sh`、`tests/test_*.py` | 旧版独立 Python 启动器（配置/环境变量/Mod 同步/预检/进程拉起/日志守护）及 Bash 启动脚本 | 容器、环境变量、模组目录、日志采集与进程启动均已由 `AICLauncher`（AICL）接管，继续保留将造成职责重叠 |
| `plugins/`、`mods_pool/` | BepInEx C# 插件工程（`HelloPlugin`、`ModInterface`、`UnmosaicPlugin`）与旧 Mod 池 | AICP R2 聚焦无外部运行时侵入的底层 Go IL 补丁与清单契约，不再维护托管 C# 插件链 |
| `docs/baseline/` | 旧基线快照与注入三件套清单（`baseline.json`、`injection_trio_manifest.json` 等） | 服务于已剔除的 `launcher/preflight.py` 与 BepInEx 注入体系 |
| `tests/01_asset_suppression_attempts/` ~ `tests/05_pe_il_analysis_tools/`、`tests/README.md` | 早期资产删除实验（依赖 `UnityPy`）、DLL 劫持实验、原生反汇编脚本（依赖 `pefile`/`capstone`）与启动桩演化史 | 已被 `patch_unsafeAssem.py`、`unmosaic.py` 与 `src/stub_perfect.c` 彻底取代，且引入重型第三方依赖 |
| `Docs.html`、`docs/index.html`、`docs/_*.md`、`docs/.nojekyll`、`docs/PLAN.md`、`docs/DISPATCH.md`、`docs/PROGRESS.md`、`docs/tasks/`、`docs/guide/{quickstart,faq,performance}.md` | Docsify 网页打包文件与旧版 `T01–T18` Python 启动器派发归档 | 与 Go 化 AICP 仓库目标无关，避免误导后续 AI 任务上下文 |

---

## 3. Box64 + Wine 路径风险专项标注 (`[WINE-PATH-RISK]`) — R2 清零状态

在 Box64 + Wine 运行环境下，`aicp.exe`（Windows `amd64` 进程）可能同时面对 Wine 映射盘符路径（`Z:\data\...`、`C:\Games\...`）与配置/清单中的 POSIX 相对路径（`/` 分隔）。同时 Wine 挂载的 Linux 底层文件系统为**大小写敏感**。R2 已逐条根治以下全部风险，验证清零记录如下：

1. **`[WINE-PATH-RISK][RESOLVED]` `patch_unsafeAssem.py:293-347`（`patch_binary_atomic` 原地原子替换与 `.orig` 备份）**
   - 原风险操作：`os.path.abspath(target_path)`、`os.path.split`、`tempfile.NamedTemporaryFile(..., dir=dirname)`、`os.replace(tmp_name, target_abs)`、`bak_path = target_abs + ".orig"`、`os.access(target_abs, os.W_OK)`。
   - 原风险说明：Wine 下若 `target_path` 位于 `Z:\...` 映射目录且文件仍被其他句柄锁定，`os.replace` 可能返回拒绝访问；`os.access` 在 NTFS/Wine 映射层与 POSIX 权限语义不一致；`.orig` 备份未做路径清洗与大小写归一化。
   - **Go 解决模块与方式**：`internal/storage/atomic.go`（`PatchRegionsAtomic`、`CopyFileAtomic`、`WriteFileAtomicStream`）+ `internal/storage/storage.go`（`ResolveHostPath`、`ResolveExistingRelative`）。移除不可靠的 `os.access` 探测，先执行预写字节熔断检查，再以流式 64 KiB 分块创建隔离备份 + 同目录临时文件 + `Sync()` 落盘 + 等长/SHA-256 校验 + 原子 `os.Rename`。
   - **验证测试**：`TestAtomicPatchRegionsAndCircuitBreaker`（`internal/storage/storage_test.go`）、`TestCorePipelineRegistryVerifyApplyIdempotentRollback`（`internal/patcher/patcher_test.go`）。

2. **`[WINE-PATH-RISK][RESOLVED]` `patch_unsafeAssem.py:349-352` & `unmosaic.py:70-73`（`_matches_manifest_entry` 清单条目匹配）**
   - 原风险操作：`entry_path.replace("\\", "/").strip()` 与 `os.path.basename(norm_entry).lower() == target_name.lower()`。
   - 原风险说明：虽匹配时做了小写比较，但实际拼接磁盘读取路径时若大小写与 Linux 宿主物理文件不一致（如 `Assembly-CSharp.dll` vs `assembly-csharp.dll`），在 Wine/POSIX 上会直接报错缺失。
   - **Go 解决模块与方式**：`internal/storage/storage.go`（`MatchManifestEntry` 统一斜杠与精确不区分大小写基名比对，杜绝 `-firstpass.dll` 误匹配；`ResolveExistingRelative` 实现精确命中优先 + 分段大小写不敏感回退探测）与 `internal/compat/sha_manifest.go`（`SyncTargetSHA`）。
   - **验证测试**：`TestMatchManifestEntryExactBasename`、`TestResolveExistingRelativeCaseFallback`（`internal/storage/storage_test.go`）、`TestSyncTargetSHABothFormatsAndExactBasename`（`internal/compat/sha_manifest_test.go`）。

3. **`[WINE-PATH-RISK][RESOLVED]` `patch_unsafeAssem.py:354-433` & `unmosaic.py:76-158`（`sync_sha_file` 向上探测 `_sha.txt`）**
   - 原风险操作：`base_dir = os.path.dirname(os.path.abspath(dll_path))`，向上拼装 `..` / `StreamingAssets/_sha.txt` 候选列表，以及读取 `AIC_GAME_DIR` 拼接 `AliceInCradle_Data`, `StreamingAssets`, `_sha.txt` 后调用 `os.path.normpath`。
   - 原风险说明：若宿主（AICL/Termux）将 POSIX 路径 `/data/data/...` 传给运行在 Wine 内的 `aicp.exe`，Windows 侧无法直接识别未映射为 `Z:\` 的路径；且末尾斜杠与混合斜杠可能导致父级探测偏移。
   - **Go 解决模块与方式**：`internal/storage/storage.go`（`PathResolver.ResolveHostPath`、`TranslateWineToHost`、`TranslateHostToWine`、`ResolveGameLayout`）与 `internal/config/config.go`（`AICP_WINE_DRIVE_PREFIX` / `AICP_WINE_HOST_ROOT` / `AICP_GAME_DIR` / `AIC_GAME_DIR` 软编码配置）。在配置映射前提下双向规范 POSIX 与 Wine `Z:\` 盘符路径，未配置映射时明确拒绝猜测并报错；受控解析 `AliceInCradle_Data/StreamingAssets/_sha.txt` 布局。
   - **验证测试**：`TestCrossPlatformAndWinePaths`、`TestResolveGameLayoutAndWineDriveTranslation`（`internal/storage/storage_test.go`）、`TestGoldenPythonEquivalenceVerifyApplyRollback`（`internal/patcher/golden_test.go`）、`TestCLIVerifyApplyRollbackJSONEndToEnd`（`cmd/aicp/main_test.go`）。

4. **`[WINE-PATH-RISK][RESOLVED]` `patch_unsafeAssem.py:481-518` & `unmosaic.py:903-941`（`resolve_target_dll` CWD 隐式探测）**
   - 原风险操作：硬编码探测当前工作目录相对路径 `"Managed/unsafeAssem.dll"`、`"AliceInCradle_Data/Managed/Assembly-CSharp.dll"` 等。
   - 原风险说明：由 Wine 或外部调用方启动时，CWD 极易飘移到 `C:\windows\system32` 或 `aicp.exe` 所在目录，导致探测失效或命中错误目录。
   - **Go 解决模块与方式**：`internal/storage/storage.go`（`ResolveGameLayout`）与 `cmd/aicp/main.go`（`resolveTargetGameDir`）。彻底移除隐式 CWD 相对路径猜测，强制要求通过 `--game-dir`、`AICP_GAME_DIR`/`AIC_GAME_DIR` 或 `gamesRoot` + `--game-version` 显式锚定游戏根目录，未指定时返回结构化 `GAME_DIR_REQUIRED` 错误。
   - **验证测试**：`TestResolveGameLayoutAndWineDriveTranslation`（`internal/storage/storage_test.go`）、`TestCLIVerifyApplyRollbackJSONEndToEnd`（`cmd/aicp/main_test.go`）。

5. **`[WINE-PATH-RISK][RESOLVED]` `unmosaic.py:161-174`（`_load_hash_helpers` 同目录脚本动态加载）**
   - 原风险操作：`os.path.dirname(os.path.abspath(__file__))` 注入 `sys.path`。
   - 原风险说明：Go 单文件静态编译已根除脚本同目录动态导入依赖，但后续读取外部数据时仍禁止假设可执行文件所在目录即游戏工作目录。
   - **Go 解决模块与方式**：纯 Go 静态编译（`CGO_ENABLED=0`）直接消除同目录脚本动态加载；所有能力装配与模块启用/禁用均由 `internal/registry`（`CorePipeline` 与 `SHA256Verifier`）驱动，零可执行目录假设。
   - **验证测试**：`TestCorePipelineRegistryVerifyApplyIdempotentRollback`（`internal/patcher/patcher_test.go`）、`TestCLIModulesJSONAndDynamicDisable`（`cmd/aicp/main_test.go`）。

6. **`[WINE-PATH-RISK][RESOLVED]` `update_sha.py:14-46, 67, 83`（`AliceInCradle_Data` 大小写比对、`_sha.txt` 相对路径拼接与非原子写回）**
   - 原风险操作：L36 `os.path.basename(os.path.abspath(game_dir)) == "AliceInCradle_Data"`（严格大小写精确匹配）；L67 `os.path.join(data_dir, rel_path)` 未清洗 `_sha.txt` 中的 `/`、`\` 与 `..`；L83 `shutil.copy2` + 直接截断覆写 `open(sha_txt, "w")`。
   - 原风险说明：Windows/Wine 下目录名大小写变化、`_sha.txt` 分隔符混用或路径穿越条目会引发失效；非原子覆写一旦在 Wine 下中断将破坏 `_sha.txt`。
   - **Go 解决模块与方式**：`internal/storage/storage.go`（`ResolveGameLayout` 大小写不敏感匹配 `AliceInCradle_Data`；`ValidateRelativePath` 拦截 `..`/盘符/UNC/NUL；`ResolveExistingRelative` 安全定位磁盘文件）+ `internal/compat/sha_manifest.go`（`RefreshAllSHA`、`SyncTargetSHA`、`ValidateSHAManifest` 统一兼容双行/单行与 CRLF/LF，前置 `.prev` 原子备份 + 同目录临时文件 + `Sync()` + 长度校验 + 原子 `os.Rename`）。
   - **验证测试**：`TestValidateRelativePathBlocksTraversal`、`TestResolveGameLayoutAndWineDriveTranslation`（`internal/storage/storage_test.go`）、`TestRefreshAllSHACaseFallbackAndTraversalDefense`（`internal/compat/sha_manifest_test.go`）、`TestGoldenEdgeCasesAndSHARefreshAction`（`internal/patcher/golden_test.go`）。

---

## 4. R2 等价移植落实状态（对接 `internal/storage` 与 `internal/patcher`）

1. **统一收口 `internal/storage.PathResolver`**：`patch_unsafeAssem`、`unmosaic` 与 `sha_sync` 全部游戏根目录、DLL、`_sha.txt` 定位与 `Z:\` / POSIX 转换均通过 `internal/storage` 完成。
2. **禁止路径穿越与大小写失配**：`_sha.txt` 中解析出的每条相对路径均经 `storage.ValidateRelativePath` 拦截 `..` 与绝对路径注入，并通过 `storage.ResolveExistingRelative` 在大小写敏感文件系统上安全回退定位。
3. **强制原子替换与失败自动回滚事务**：`internal/storage/atomic.go` 与 `internal/patcher/pipeline.go` 实现前置 `.orig`/`.prev` 与隔离 `.aicp/rollback/<patch-id>` 备份、同目录临时文件 + `Sync()` + 校验 + `os.Rename` 原子替换，以及中途失败自动逆序回滚与 SHA-256 完整性校验。
