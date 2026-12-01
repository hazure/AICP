# 原 Python 项目全量盘点与 Go 移植基线 (`python-to-go-inventory`)

> 基线来源：`~/aicp`（`https://github.com/hazure/AICP.git`，基线提交 `9c64f40`）
> 盘点阶段：R1（只读盘点，严禁修改或删除原 Python 资产）
> 目标模块：`github.com/hazure/aicp`（Go `1.22`+，`CGO_ENABLED=0`）

---

## 1. 全量模块与文件盘点总表

### 1.1 核心独立脚本与启动封装

| 原文件路径 | 核心职责 | 输入格式 | 输出格式 | 第三方依赖 | 目标 Go 包归属 | 移植优先级 | 潜在移植风险 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `patch_unsafeAssem.py` (704 行) | 解析 PE/CLI `#US` UserString Token，定位 `XX.IN::Awake()` 反虚拟机校验块，原地原子替换 25 字节 IL（`br.s` + NOP）并同步 `StreamingAssets/_sha.txt`；含 `--force-skip-sha` 与 `--test` | `unsafeAssem.dll` / 游戏目录 / `AIC_GAME_DIR` / `_sha.txt` | 原地修改的 DLL、`.orig` 备份、更新后的 `_sha.txt`、终端日志 | 无（纯 Python 标准库：`struct`, `hashlib`, `tempfile`, `shutil`） | `internal/patcher` + `internal/compat` + `internal/storage` | **P0** | 需严格保持 25 字节等长与 RVA 零漂移；须处理 Wine 下文件占用锁与大小写路径差异 `[WINE-PATH-RISK]` |
| `unmosaic.py` (1465 行) | 完整 PE32/PE32+ 与 ECMA-335 元数据（`#~`/`#-`, `#Strings`, `#Blob`）解析；动态定位 `FnDrawMosaic` 并按 `MethodDefSig` 返回类型生成 Tiny/Fat IL 桩；支持 `--restore` 与自建合成 DLL 测试 | `Assembly-CSharp.dll` / 游戏目录 / `--method` / `--type` / `--mode` | 原地修改的 DLL、`.orig` 备份、同步 `_sha.txt`、终端诊断 | 无（可选复用同目录 `patch_unsafeAssem.py`；测试可选 `mcs`/`mono`） | `internal/patcher` + `internal/compat` | **P0** | Fat Header `MoreSects` EH 剥离、压缩整数解码边界、64 位表索引兼容性；路径与原子替换风险 `[WINE-PATH-RISK]` |
| `update_sha.py` (92 行) | 读取 `StreamingAssets/_sha.txt` 中的双行条目，逐文件重算 SHA-256 并更新（生成 `.prev` 备份） | 游戏目录 / `AIC_GAME_DIR` / `_sha.txt` | 更新后的 `_sha.txt` 与 `_sha.txt.prev` | 无（纯 Python 标准库） | `internal/compat` + `internal/patcher` | **P0** | 原实现非原子写入（`open(..., "w")`），且仅处理双行格式（`patch_unsafeAssem.py` 额外支持单行格式）；路径大小写风险 `[WINE-PATH-RISK]` |
| `launcher.sh` (68 行) | 解析游戏目录，注入 Box64 / DXVK / Mesa 环境变量，探测 `xrandr` 分辨率并以 `wine AliceInCradle.exe` 拉起 | `AIC_GAME_DIR` / `$1` / 环境变量 / `xrandr` | 创建 `shader_cache`、启动 `wine` 进程 | Bash / `xrandr` / `wine`（外部系统工具） | `internal/config` + `internal/storage`（宿主环境部分归 AICL `GameRuntimeBackend`） | **P2** | Windows/Wine 下 `aicp.exe` 无法执行 POSIX Shell；环境变量准备需与 AICL Android 运行时职责清晰拆界 `[WINE-PATH-RISK]` |

### 1.2 `launcher/` 启动器与运行辅助包

| 原文件路径 | 核心职责 | 输入格式 | 输出格式 | 第三方依赖 | 目标 Go 包归属 | 移植优先级 | 潜在移植风险 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `launcher/__init__.py` (1 行) | Python 包标识 | 无 | 无 | 无 | 无需移植（Go 包结构替代） | — | 无 |
| `launcher/cli.py` (38 行) | 串联 `preflight -> modmanager -> envbuilder -> spawner` 无头启动主入口 | `--config` (`launcher.ini`)、`--baseline` (`baseline.json`) | 子进程退出码、`stderr` 错误文本 | 无（纯标准库） | `cmd/aicp` + `internal/contract` | **P0** | 原 CLI 无 `--json` 契约，且默认路径假设 CWD 为游戏目录 `[WINE-PATH-RISK]` |
| `launcher/config.py` (54 行) | 5 段式 INI（`paths`, `graphics`, `mods`, `plugin`, `watchdog`）配置加载与缺省回退及日志告警 | `launcher.ini` | 嵌套字典配置 + `logging` 告警 | 无（`configparser`） | `internal/config` | **P1** | R2 需决定保留 INI 兼容或与 JSON/env 合并；相对路径默认值为 Unix `/` `[WINE-PATH-RISK]` |
| `launcher/envbuilder.py` (23 行) | 根据画质预设与 `strongmem`/`hud_debug` 生成 Box64/DXVK/Wine 环境变量及 Unity 引擎参数 | 配置字典 | `(envMap, cliArgs)` | 无 | `internal/config` / `internal/patcher` | **P1** | 预设映射硬编码在字典中，Go 版应由外部配置或注册表驱动 |
| `launcher/modmanager.py` (40 行) | 基于 `mods_pool/<id>/manifest.json` 幂等复制/删除 `.dll` 至 `BepInEx/plugins` | `mods_pool`、`plugins_dir`、`mods` 开关字典 | 动作状态映射 (`enabled`, `disabled_removed` 等) + DLL 文件同步 | 无（`json`, `shutil`） | `internal/manifest` + `internal/patcher` + `internal/storage` | **P1** | 未对 `mod_id`/`dll` 做路径穿越（Zip-Slip）防御；Wine 文件锁定与大小写冲突 `[WINE-PATH-RISK]` |
| `launcher/preflight.py` (43 行) | 启动前校验 `baseline.json` 与可选 `known_assemblies` SHA-256，不自动改写游戏文件 | `game_dir`、`baseline.json`、`known_assemblies` | `(ok, errors[])` | 无（`hashlib`, `json`） | `internal/compat` | **P0** | 清单相对路径分隔符与大小写未归一化，且缺少路径逃逸校验 `[WINE-PATH-RISK]` |
| `launcher/reporter.py` (34 行) | 崩溃日志归档（`crash_<ts>.log`）并输出含签名匹配与回滚元数据的诊断 JSON | `log_path`、匹配签名列表、`rollback_info` | 归档日志文件 + `diag.json` | 无（`json`, `shutil`, `datetime`） | `internal/contract` + `internal/storage` | **P1** | 报告内 `archived_log` 路径在 Wine（`Z:\...`）与宿主（POSIX）视图间可能不兼容 `[WINE-PATH-RISK]` |
| `launcher/spawner.py` (19 行) | 强制 `cwd=game_dir` 启动目标 `stub` 进程，解析 `Player.log` 路径 | 配置字典、`extra_env`、`args`、`executable` | `subprocess.Popen` 进程句柄 | 无（`subprocess`） | `internal/storage` + 进程执行器（配合 AICL） | **P2** | 在 Termux ARM64 宿主上无法直接原生运行 `.exe`，须按运行环境抽象 `[WINE-PATH-RISK]` |
| `launcher/watchdog.py` (38 行) | 后台线程按 `tail_ms` 增量读取 `Player.log` 新行并回调 | `log_path`、`on_line`、`tail_ms` | 逐行日志回调 | 无（`threading`） | `internal/patcher` / 诊断观测器 | **P2** | 轮转或重新启动截断日志时 `_offset` 未重置；Windows 写锁与换行符兼容 `[WINE-PATH-RISK]` |
| `launcher/launcher.ini.example` (23 行) | 默认 5 段式 INI 示例模板 | 静态配置模板 | — | — | `internal/config` / `testdata/golden/` | **P1** | 包含相对路径约定 |
| `launcher/signatures.json` (58 行) | 8 条错误日志正则匹配签名与自动/确认动作表（`SIG-01` ~ `SIG-08`） | 静态 JSON 规则库 | — | — | `internal/config` / 诊断签名注册表 | **P1** | Go `regexp`（RE2）语法与 Python `re` 基本兼容，需在 R2 跑回归对照 |

### 1.3 C / C# 原生与插件资产、基线清单及研究/测试脚本

| 原文件路径 | 核心职责 | 输入/输出 | 第三方依赖 | 目标 Go 包/处理策略 | 移植优先级 | 潜在移植风险 |
| --- | --- | --- | --- | --- | --- | --- |
| `mods_pool/unmosaic/manifest.json` (8 行) | 旧版单 Mod 清单（`id`, `dll`, `min_game_version`, `requires_restart`, `conflicts`, `rollback`） | JSON 配置 | 无 | `internal/manifest`（需在 R2/R3 兼容旧结构并映射至 AICP v2 契约） | **P1** | 字段命名（`min_game_version`）与 AICL v2（`compatibleGameVersions`）需适配器统一 |
| `src/stub_perfect.c` (73 行) | 极简 Windows C 启动桩（锚定当前目录、加载 `UnityPlayer.dll` 调用 `UnityMain2`） | Win32 CLI -> `UnityMain2` 退出码 | Win32 API / MinGW | 保留为独立 Win32 C 启动桩源码（AICL 启动目标 `stub.exe`，不重写为 Go 以保持体积极小） | 保留不移植 | 需通过交叉编译/工具链文档说明其与 `aicp.exe` 的职责分工 |
| `plugins/ModInterface/*`、`HelloPlugin/*`、`UnmosaicPlugin/*` | BepInEx C# 运行时插件接口与示例实现 | C#/.NET -> BepInEx `.dll` | `BepInEx` / `.NET SDK` | 保留为托管插件资产（Go 负责部署/开关/清单校验） | 保留不移植 | Go 侧仅作元数据与 SHA/路径管理 |
| `docs/baseline/*.json` (4 个文件) | `baseline.json`（80 文件基线）、`injection_trio_manifest.json`、`patch_points.json`、`zero_pollution_report.json` | JSON 基准 | 无 | `internal/compat` & `testdata/golden/` | **P0** | `baseline.json` 中路径键采用 `/` 分隔，需归一化 |
| `tests/test_*.py` (9 个单测文件) | `launcher/*` 与 `signatures.json` 的 Python `unittest` 用例 | 临时目录样本 | 无（标准库 `unittest`） | 转化为 `testdata/golden/` 与 Go `*_test.go` | **P0/P1** | 需对照迁移断言，确保 R2 等价回归 |
| `tests/01_asset_suppression_attempts/*.py` (6 个脚本) | 历史实验：修改 Unity `level3` 资产中 `PathID 12/7` 抑制反虚拟机界面 | `level3` -> 改写 `level3` | **`UnityPy`** | 历史实验脚本（已被 `patch_unsafeAssem.py` 取代），暂列只读归档参考 | **P2（归档）** | 引入重型 C++/Python `UnityPy` 依赖，不建议 R2 移植 `[WINE-PATH-RISK]` |
| `tests/03_native_engine_analysis/find_vmware.py` (65 行) | 反汇编 `UnityPlayer.dll` 查找 `VirtualBox` 字符串引用指令 | `UnityPlayer.dll` -> 指令 VA | **`pefile`**, **`capstone`** | 离线逆向分析辅助脚本，不进运行主链路 | **P2（归档）** | 依赖原生反汇编库，Go 主程序无需引入 `[WINE-PATH-RISK]` |
| `tests/05_pe_il_analysis_tools/pe_section_rva_tool.py` (86 行) | PE 节表解析与 RVA ↔ FileOffset 转换诊断工具 | PE 文件 + 十六进制 RVA | 无（标准库 `struct`） | `internal/patcher`（PE 解析子模块直接吸收其能力） | **P1** | 无第三方依赖，易等价移植 |
| `tests/02_dll_hijacking_attempts/*`、`tests/04_launcher_stub_evolution/*`、`docs/*`、`Docs.html`、`README.md` | 历史 DLL 劫持实验 C/DEF 代码、启动桩演化史、Docsify 文档与旧任务归档 | C/DEF/MD/HTML | Win32 工具链（可选） | 只读历史文档与参考资料 | 保留不移植 | R1/R2 严禁改动原历史文件 |

---

## 2. FEX + Wine 路径风险专项标注 (`[WINE-PATH-RISK]`)

在 FEX + Wine 运行环境下，`aicp.exe`（Windows `amd64` 进程）既可能接收来自 Wine 内部的 Windows 驱动器路径（`C:\Games\...`、`Z:\data\data\com.termux\files\home\...`），也可能从配置、环境变量（`AIC_GAME_DIR`）或清单（`_sha.txt`、`baseline.json`）读取 POSIX 风格相对/绝对路径（`/` 分隔）。此外，Wine 底层挂载的 Linux ext4/f2fs 文件系统是**大小写敏感**的，而 Windows 代码常假设大小写不敏感。

以下逐一标注原 Python 代码中的所有路径操作风险点：

1. **`[WINE-PATH-RISK]` `patch_unsafeAssem.py:293-347`（`patch_binary_atomic` 原地原子替换与 `.orig` 备份）**
   - 风险代码：`os.path.abspath(target_path)`、`os.path.split`、`tempfile.NamedTemporaryFile(..., dir=dirname)`、`os.replace(tmp_name, target_abs)`、`bak_path = target_abs + ".orig"`、`os.access(target_abs, os.W_OK)`。
   - 风险说明：Wine 下若 `target_path` 为 `Z:\...` 映射路径，当文件句柄仍被游戏/杀软/Wine 服务占用时，`os.replace` 可能触发共享违例；`os.access` 在 Windows/Wine NTFS 映射上权限语义与 POSIX 不一致；同目录 `.orig` 备份若目录大小写异常会重复创建或误判。
2. **`[WINE-PATH-RISK]` `patch_unsafeAssem.py:349-352` & `unmosaic.py:70-73`（`_matches_manifest_entry` 清单条目匹配）**
   - 风险代码：`norm_entry = entry_path.replace("\\", "/").strip()` 与 `os.path.basename(norm_entry).lower() == target_name.lower()`。
   - 风险说明：虽然匹配时做了 `replace("\\", "/")` 与 `.lower()`，但将结果或原始条目回写/拼接磁盘路径时，Linux 大小写敏感文件系统对 `Assembly-CSharp.dll` 与 `assembly-csharp.dll` 视为不同文件。
3. **`[WINE-PATH-RISK]` `patch_unsafeAssem.py:354-433` & `unmosaic.py:76-158`（`sync_sha_file` 向上探测 `_sha.txt`）**
   - 风险代码：`base_dir = os.path.dirname(os.path.abspath(dll_path))`，随后构造 `os.path.join(base_dir, "..", "StreamingAssets", "_sha.txt")` 等 5 个候选及 `os.environ.get("AIC_GAME_DIR")` 拼接 `"AliceInCradle_Data", "StreamingAssets", "_sha.txt"`，并调用 `os.path.normpath`。
   - 风险说明：若 `AIC_GAME_DIR` 由外部 Android/Termux 传入 Linux 路径（`/data/data/...`）而 `aicp.exe` 运行在 Wine 内，Windows 侧直接 `os.path.isfile("/data/...")` 会失败（Wine 需 `Z:\data\...`）；且 `os.path.dirname` 在末尾带 `\` 或混合 `/` `\` 的 Windows 路径上容易行为偏差。
4. **`[WINE-PATH-RISK]` `patch_unsafeAssem.py:481-518` & `unmosaic.py:903-941`（`resolve_target_dll` CWD 隐式探测）**
   - 风险代码：硬编码探测当前工作目录相对路径 `"Managed/unsafeAssem.dll"`、`"AliceInCradle_Data/Managed/unsafeAssem.dll"` 等。
   - 风险说明：通过 Wine 或 AICL 启动时，若未显式固定工作目录，CWD 可能落在 `C:\windows\system32` 或启动器二进制目录而非游戏目录，导致误判缺失或命中错误副本。
5. **`[WINE-PATH-RISK]` `unmosaic.py:161-174`（`_load_hash_helpers` 脚本同目录动态路径加载）**
   - 风险代码：`os.path.dirname(os.path.abspath(__file__))` 注入 `sys.path`。
   - 风险说明：若可执行目录位于 `Z:\` 且含非 ASCII 或路径重定向，动态查找同目录模块易受工作环境干扰（Go 单二进制静态编译可根除）。
6. **`[WINE-PATH-RISK]` `update_sha.py:14-46, 67, 83`（`_sha.txt` 拼接与大小写/非原子写入）**
   - 风险代码：L36 `os.path.basename(os.path.abspath(game_dir)) == "AliceInCradle_Data"`（严格大小写相等，末尾斜杠在部分场景下会导致 `basename` 为空）；L67 `os.path.join(data_dir, rel_path)` 直接使用 `_sha.txt` 内原始相对路径字符串；L83 `shutil.copy2` + 直接截断写回。
   - 风险说明：Windows/Wine 下传入 `aliceincradle_data` 或带尾随反斜杠、或 `_sha.txt` 条目斜杠混用时触发定位失败或半写入损坏。
7. **`[WINE-PATH-RISK]` `launcher.sh:10-21, 33-36, 61-68`（POSIX 路径与 `wine` 拉起）**
   - 风险代码：`CACHE_DIR="$GAME_DIR/shader_cache"`、`$GAME_DIR/AliceInCradle.exe`、依赖 `$PWD` 与 `xrandr`。
   - 风险说明：Unix 路径直接透传给 Wine 内部组件时必须经 Wine 路径转换或由外部宿主层统一设置；`aicp.exe` 自身运行在 Windows 子系统内，不能依赖 bash。
8. **`[WINE-PATH-RISK]` `launcher/config.py:10-44`（INI 默认相对路径与 `/` 分隔符）**
   - 风险代码：`"plugins": "BepInEx/plugins"`、`"mods_pool": "mods_pool"`、`"log_output": "BepInEx/LogOutput.log"` 与 `os.path.exists("launcher.ini")`。
   - 风险说明：在 Wine 环境下未锚定基准目录时相对路径易逃逸至系统目录；不同配置片段混合 `\` 与 `/` 时须由 `PathResolver` 统一清理。
9. **`[WINE-PATH-RISK]` `launcher/preflight.py:20-41`（`baseline.json` 键路径拼接）**
   - 风险代码：`os.path.join(game_dir, rel_path)` 未清洗 `rel_path` 中的 `/`、`\` 与 `..` 穿越风险。
   - 风险说明：若基线或清单包含 `./`、`\` 或大小写不一致条目，在 Linux 宿主验证与 Wine 内部验证可能出现一边通过、一边报 `missing file`。
10. **`[WINE-PATH-RISK]` `launcher/modmanager.py:8-40`（`mods_pool` 与 `BepInEx/plugins` 同步）**
    - 风险代码：`os.path.join(mods_pool, mod_id, dll_name)` 与 `shutil.copy2` / `os.remove`。
    - 风险说明：未拦截 `mod_id` / `dll` 含 `..` 或绝对驱动器路径（`C:\...`）；且 Wine 下若插件 DLL 已被加载，`os.remove` / 覆盖写入会失败。
11. **`[WINE-PATH-RISK]` `launcher/spawner.py:7-19` & `launcher/reporter.py:17-33` & `launcher/watchdog.py:32-37`**
    - 风险代码：`os.path.abspath` 强制 `cwd=game_dir` 启动 `stub`；诊断报告写入宿主绝对路径 `archived_log`；`LogWatchdog` 依赖 `seek(self._offset)` 轮询 `Player.log`。
    - 风险说明：AICL（Android/Termux）路径、Wine（`Z:\`）路径与游戏根相对路径三者混用会导致报告路径不可移植；`Player.log` 被重置覆盖时字节偏移不会归零。
12. **`[WINE-PATH-RISK]` `launcher/cli.py:16-34` & `tests/01_asset_suppression_attempts/*.py` & `tests/03_native_engine_analysis/find_vmware.py`**
    - 风险代码：默认 `--config launcher.ini` / `--baseline docs/baseline/baseline.json` 与 `AIC_GAME_DIR` 硬拼接 `AliceInCradle_Data/level3`、`UnityPlayer.dll`。
    - 风险说明：同上，存在 CWD 漂移与跨 `Z:\` / POSIX 边界混用风险。

---

## 3. R2 移植路径归一化策略建议（对应 `internal/storage`）

1. **显式识别路径家族**：`internal/storage.PathResolver` 需显式区分并规范化 POSIX 路径（`/data/...`）、Windows 盘符路径（`C:\...`、`Z:\...`）、UNC 路径（`\\server\share\...`）与相对子路径，严禁通过 `strings.Join(..., "/")` 拼接路径。
2. **驱动器与宿主前缀软编码映射**：支持通过配置/环境变量提供可选的 Wine 根映射规则（例如将 Wine `Z:\` 与宿主的物理根路径按配置规则互相映射，不硬编码特定目录）。
3. **相对清单条目防御与大小写容错**：对 `_sha.txt`、`baseline.json`、`manifest.json` 内的相对路径统一先做分隔符归一化与安全边界检查（拦截 `..` 与盘符注入），在大小写敏感文件系统上支持受控的精确匹配优先 + 大小写不敏感探测回退策略。
4. **原生进程与子进程隔离**：所有二进制替换与配置写盘统一采用“同目录临时文件 -> `Sync` -> 长度/哈希断言 -> `os.Rename` -> `.orig` 安全备份”事务原语。
