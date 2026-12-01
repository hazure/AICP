# FEX-Emu + Wine/Proton + DXVK 运行时依赖与挂载调度指南

本文档面向 **AICP（Go）** 与 **AICL（Android/Termux ARM64 启动器协同）**，定义运行 Windows `amd64` 架构《Alice In Cradle》及 `aicp.exe` 所需的底层兼容栈（**FEX-Emu + Wine/Proton ARM64 + DXVK**）资产清单、可复现拉取流程、环境变量注入契约与故障容错说明。

---

## 1. 架构选型关键澄清：Windows ARM64EC/WoW64 vs FEX Linux RootFS

在 Android ARM64 / Linux AArch64 上依托 FEX 运行 Windows 游戏存在两条技术路线，切忌混淆 **Linux 通用 RootFS（`.sqsh` / `.ero`）** 与 **FEX-Wine 形态**：

1. **路线 A（推荐 — Wine ARM64EC / WoW64 + FEX PE 模块，免重型 Linux RootFS）**：
   - 代表方案：**AndreRH Hangover** 与 **FEX `fex-emu-wine`（`libarm64ecfex.dll` / `libwow64fex.dll`）**。
   - **原理**：Wine 本身以原生 AArch64 运行并承接 Windows SysCall / Win32 API / 图形驱动调用，仅在 CPU 指令层按需加载 `libarm64ecfex.dll`（64 位 `x86_64` / ARM64EC）与 `libwow64fex.dll`（32 位 `i386` / WoW64，亦作 `xtajit.dll`）。
   - **优势**：无需在设备落盘数百 MB 的 x86_64 Linux RootFS，可直接使用宿主 AArch64 Vulkan/驱动与 DXVK。
2. **路线 B（Linux FEX RootFS + x86_64 Wine，即 `FEX_ROOTFS` 传统路线）**：
   - 代表方案：`FEXInterpreter` + `Ubuntu_24_04.sqsh` 等 FEX 官方 RootFS + x86_64 Linux Wine。
   - **说明**：`rootfs.fex-emu.gg` 提供的 `Ubuntu_24_04.sqsh`（约 `501 MiB`）是包含 `x86_64` `glibc` 与基础动态链接库的 **Linux RootFS**；它本身**不直接自带 Windows 兼容层**，必须配合 PRoot/Linux 容器内的 x86_64 Wine/Proton 使用，且受 Android Bionic/Seccomp 限制通常需容器或专用适配层承载。
   - 若采用路线 B，则必须通过 `FEX_ROOTFS` 指向已挂载或解包的 x86_64 RootFS 路径，并在该环境内组合 `WINEDLLOVERRIDES` 与 DXVK DLL。

---

## 2. 依赖资产总览与状态台账

> 注：本表由 `configs/deps_manifest.json` 驱动管理，以下状态与校验摘要随 R5 第 3.4–3.6 步实测拉取结果实时同步（二进制产物均存放在 `.gitignore` 屏蔽的 `deps/` 下，不提交入 Git 仓库）。

| 组件 | 推荐版本 / 标签 | 官方原始来源 | 备用镜像策略 | 目标相对路径 (`deps/`) | 落盘状态（R5 实测） | 校验摘要 (`SHA-256` / `xxHash`) |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| **DXVK** (`x64` 核心 DLL) | `v3.2` (`dxvk-3.2.tar.gz`, 18,662,088 bytes) | [doitsujin/dxvk Releases](https://github.com/doitsujin/dxvk/releases/tag/v3.2) | 支持 `deps_manifest.json` `mirrors[]` 与 `AICP_GITHUB_MIRROR`（如 `ghfast.top` / `gh-proxy.com`） | `deps/dxvk/`（`d3d11.dll`, `dxgi.dll`, `d3d10core.dll`, `d3d9.dll`） | **已落盘并校验通过**（`.gitignore` 屏蔽） | 归档：`17449ed21602377971289eb2984750699825ac1bac3bbfa2426b2bba0f355692`（各 DLL 见下表） |
| **Wine + FEX ARM64 完整运行时 (`wine`)** | `hangover-11.16`（自建 `.tar.gz` Release） | 本仓库 `.github/workflows/build-wine-arm64.yml`（[hazure/AICP Releases](https://github.com/hazure/AICP/releases)） | 同 GitHub 镜像回退链 + `.sha256` Sidecar 自动校验 | `deps/wine/`（`bin/wine`, `lib/...`, `BUILD_METADATA.json`） | **已配置自托管 Release 与容错退路**（待首次手动触发 `workflow_dispatch` 后发布实包；未发布前自动容错跳过） | 见 Release 附带 `.tar.gz.sha256`（首次运行后可回填 `configs/deps_manifest.json` `sha256`） |
| **FEX ARM64EC / WoW64 Wine DLLs (`wine-fex-dlls`)** | `hangover-11.16`（`hangover_11.16_dlls.tar`, 30,126,080 bytes） | [AndreRH/hangover Releases](https://github.com/AndreRH/hangover/releases/tag/hangover-11.16) & [FEX ARM64EC Wiki](https://github.com/FEX-Emu/FEX/wiki/Development:ARM64EC) | 同 GitHub 镜像回退链 | `deps/wine/`（`libarm64ecfex.dll`, `libwow64fex.dll`） | **已落盘并校验通过**（`.gitignore` 屏蔽，立即可用的 PE DLL 基线） | 归档：`645bcdf861db157b9057854c98797cedb477a00723429a1b996450dfb28fc6d2`（各 DLL 见下表） |
| **FEX Linux RootFS Index & Image** | `FEX-2611.1` / `Ubuntu 24.04` (`2026-08-11`, `525,615,104 bytes`) | [FEX-Emu/FEX `FEX-2611.1`](https://github.com/FEX-Emu/FEX/releases/tag/FEX-2611.1) & [`RootFS_links.json`](https://rootfs.fex-emu.gg/RootFS_links.json) | 可由 `AICP_MIRROR_FIRST` 扩展或手动放入 `deps/fex/` | `deps/fex/RootFS_links.json`（及可选 `Ubuntu_24_04.sqsh`） | **索引已落盘**；约 `501 MiB` Linux `.sqsh` 按 `--download-rootfs` 默认跳过（容错）；Termux PATH 无原生 `fex-emu` | 索引 SHA-256：`242f6f42849fd73c659e39370a6eb6191f56eb7880cd5f4384b1221076999793`；RootFS `xxHash`：`3517e0e5ea25a473` |

### 2.1 R5 实测提取文件 SHA-256 明细（均已本地校验且被 `.gitignore` 屏蔽）

| 相对路径 | 大小 (Bytes) | 实测 `SHA-256` | 来源归档 |
| :--- | ---: | :--- | :--- |
| `deps/dxvk/d3d11.dll` | 7,667,712 | `9e521b5bf5d65f1873b3163bca8002cf0c9c50ab44477e9627c5dcb6a36ab2ba` | `dxvk-3.2/x64/d3d11.dll` |
| `deps/dxvk/dxgi.dll` | 5,632,000 | `c9d8198e15ce6415901868fc1a6ba301ffd2ceea328d2367686253895ef9836c` | `dxvk-3.2/x64/dxgi.dll` |
| `deps/dxvk/d3d10core.dll` | 122,880 | `a68e803f820b0df2ca92411eecce65bb3a86a4d0ba8dd3124979a70c8342989f` | `dxvk-3.2/x64/d3d10core.dll` |
| `deps/dxvk/d3d9.dll` | 7,520,256 | `d96bbb820d63b6a6eda58631136f16165776b2d2d6271da3f519825b27130b9d` | `dxvk-3.2/x64/d3d9.dll` |
| `deps/wine/libarm64ecfex.dll` | 4,751,360 | `45522fdea5edaf58066d0f265c0b42a4eac361393718625caf4a3639bf9246bf` | `hangover_11.16_dlls.tar` |
| `deps/wine/libwow64fex.dll` | 4,214,784 | `e1d58bbda509f080518b9910a33209e26a49c7050b97612793c8c2aa18f74ea8` | `hangover_11.16_dlls.tar` |
| `deps/fex/RootFS_links.json` | 5,237 | `242f6f42849fd73c659e39370a6eb6191f56eb7880cd5f4384b1221076999793` | `https://rootfs.fex-emu.gg/RootFS_links.json` |

> **重要事实说明（FEX 与 Wine 上游源码/CI 补充）**：`FEX-Emu/FEX` 最新 Release（`FEX-2611.1`）仅包含源码归档（0 个二进制 Release Asset），Ubuntu/Linux ARM64 用户可通过官方 PPA（`fex-emu-wine`）或按 [FEX ARM64EC 开发文档](https://github.com/FEX-Emu/FEX/wiki/Development:ARM64EC) 用 llvm-mingw 交叉编译；Android / Termux 场景不建议使用纯 glibc 的 Hangover `.tar` 直接解包运行，而应由 **AICL / Termux 容器（PRoot 或 Bionic Wine/Hangover 社区构建）** 提供宿主 `wine` 二进制后再挂载上述 `deps/wine/*.dll` 与 `deps/dxvk/*.dll`。

---

## 3. 可复现拉取与镜像切换步骤

全部元数据、主源/镜像列表、超时与解压规则集中声明于 [configs/deps_manifest.json](file:///data/data/com.termux/files/home/aicp/configs/deps_manifest.json)，执行入口为 [scripts/fetch_deps.sh](file:///data/data/com.termux/files/home/aicp/scripts/fetch_deps.sh)（全流程幂等，已校验通过的文件自动跳过）。

### 常用命令

```sh
# 1) 默认拉取：拉取必选 DXVK 核心 DLL + 轻量上游 Wine FEX DLLs + FEX RootFS 索引（自托管 Wine 包未发布时自动容错跳过）
./scripts/fetch_deps.sh

# 2) 仅拉取/校验指定组件（支持 dxvk | wine | wine-fex-dlls | fex）
./scripts/fetch_deps.sh --only dxvk
./scripts/fetch_deps.sh --only wine
./scripts/fetch_deps.sh --only wine-fex-dlls
./scripts/fetch_deps.sh --only fex

# 3) 可选：在确认存储与容器环境就绪后，额外拉取约 501 MiB 的 FEX Ubuntu 24.04 SquashFS RootFS
./scripts/fetch_deps.sh --only fex --download-rootfs

# 4) 网络波动时指定自定义 GitHub 代理镜像前缀并优先走镜像
AICP_GITHUB_MIRROR="https://ghfast.top/" AICP_MIRROR_FIRST=1 ./scripts/fetch_deps.sh
```

### 3.1 GitHub Actions 手动构建 ARM64 Wine/FEX 与从自有 Release 拉取（R5H1）

仓库在 [.github/workflows/build-wine-arm64.yml](file:///data/data/com.termux/files/home/aicp/.github/workflows/build-wine-arm64.yml) 提供**严格仅限手动触发**（`on: workflow_dispatch:`，严禁任何 `push` / `pull_request` / `schedule` 自动触发）的云端编译工作流：

1. **原生 ARM64 Runner、磁盘清理与防 OOM 并发限流**：
   - 固定调度原生 ARM64 Runner `ubuntu-24.04-arm`（无需 QEMU 用户态模拟或跨架构双份宿主机工具链编译）。
   - `checkout` 后立即清理宿主机无用大型目录（`/usr/share/dotnet`、`/usr/local/lib/android`、`/opt/ghc`、`/usr/local/share/boost`、`/usr/share/swift`、`/opt/hostedtoolcache/CodeQL`、`/usr/local/julia*` 及旧 Docker 缓存），并在构建完成各阶段即时删除中间编译目录。
   - **多层防 OOM 机制**：支持 `enable_swap`（可用磁盘 `>= 18 GiB` 时自动创建临时 4 GiB `/swapfile`，编译后即刻回收）；容器内通过 `/proc/meminfo` 按内存动态计算并发度（`FEX_JOBS = clamp(floor((RAM_GB - 2) / 3), 1, min(NPROC, 3))`、`WINE_JOBS = clamp(floor((RAM_GB - 1) / 2), 1, NPROC)`，亦可通过 `max_jobs` 手动覆盖），默认开启 `CFLAGS/CXXFLAGS="-O2 -g0"` 与 `DEB_BUILD_OPTIONS="parallel=... noddebs"`，并在 FEX/Wine 并行编译触发 OOM 失败时自动回退 `-j1` 增量续编。
   - 默认基础镜像采用 `debian:bookworm-slim`（Dockerfile 启用 `bash` 以支持 `pipefail`，并内置 `apt-cache show` 候选链表 + 别名映射自动适配 Debian 12 vs Ubuntu 24.04 包名差异，如 `libgnutls30-dev -> libgnutls28-dev`、`libncurses6-dev -> libncurses-dev`、`libfreetype6-dev -> libfreetype-dev`、`libfontconfig1-dev -> libfontconfig-dev`、`libgl1-mesa-dev -> libgl-dev`、`libegl1-mesa-dev -> libegl-dev`、`libasound2t64 -> libasound2`、`libjpeg8-dev -> libjpeg-dev`、`libopencl-dev -> ocl-icd-opencl-dev`、`pkg-config -> pkgconf`），仅拉取单一原生 `llvm-mingw-*-ucrt-ubuntu-22.04-aarch64` 工具链（约 `74 MiB`）。
2. **构建模式选择（`target_mode`）**：
   - `proot-bookworm`（默认推荐）：在 `debian:bookworm-slim` 容器内直接原生编译 Hangover ARM64 Wine 与 `libwow64fex.dll`/`libarm64ecfex.dll`，跳过冗余 `.deb` 打包开销，产出最小化便携目录 `aicp-wine-fex-arm64-proot-bookworm-<ver>.tar.gz`（适合 Termux PRoot / `proot-distro` Debian/Ubuntu ARM64 直接解压使用）。
   - `bookworm-deb`：在 `debian:bookworm-slim` 内生成适配原生 ARM64 的 `debian/rules` 并执行 `dpkg-buildpackage -d -b -us -uc -ui`，同步保留 `.deb` 并规整为便携 `.tar.gz`。
3. **手动触发方式**：
   - Web UI：打开 GitHub 仓库 `Actions` → `Build ARM64 Wine & FEX Runtime` → `Run workflow`，按需调整 `hangover_ref`、`target_mode`、`container_image`（默认 `debian:bookworm-slim`）、`release_tag`（默认 `wine-arm64-hangover-11.16`）。
   - GitHub CLI 命令行：
     ```sh
     gh workflow run build-wine-arm64.yml \
       -f hangover_ref=hangover-11.16 \
       -f target_mode=proot-bookworm \
       -f container_image=debian:bookworm-slim \
       -f release_tag=wine-arm64-hangover-11.16
     ```
4. **发布后本地拉取与 SHA-256 固化**：
   - 工作流打包校验 ELF（`aarch64`）与 PE DLL 后，自动上传 `aicp-wine-fex-arm64-*.tar.gz` 及其 `.sha256` 校验文件到目标 Release。
   - **首次发布后即可立即执行**：
     ```sh
     # 将自动下载 .tar.gz 及同名 .sha256 Sidecar 校验文件，校验通过后解压至 deps/wine/{bin,lib,...}
     ./scripts/fetch_deps.sh --only wine --json
     ```
   - 如需将校验摘要永久固化进清单，只需把 `wine` Release 中附带的 `.sha256` 64 位摘要填入 [configs/deps_manifest.json](file:///data/data/com.termux/files/home/aicp/configs/deps_manifest.json) 的 `dependencies[id="wine"].sha256` 字段即可。

### Termux ARM64 存储与网络注意事项

- **Git 仓库洁净保护**：`.gitignore` 已屏蔽 `deps/**` 下的全部压缩包、`.dll`、`.sqsh` 与运行时目录，仅保留 `deps/{fex,wine,dxvk}/.gitkeep` 占位，严禁手动强制 `git add -f deps/...`。
- **幂等与完整性校验**：每次拉取都会执行流式下载并核对清单声明的 SHA-256（或显式记录缺失摘要时的跳过原因）；校验失败自动清理临时文件并触发下一镜像节点回退。
- **体积与无官方 Release 容错**：标记为 `"tolerant": true` 的大体积/社区依赖若因存储受限、无原生 Termux ARM64 二进制包或镜像超时失败，脚本输出结构化 `[WARN]` 到 `stderr` 并记录元数据说明，不会阻塞必须依赖或 Go 工程构建。

---

## 4. 挂载、环境变量注入与 AICL 联动调度策略

### 4.1 软编码配置注入（`internal/config`）

Go 核心通过 [internal/config/runtime_env.go](file:///data/data/com.termux/files/home/aicp/internal/config/runtime_env.go) 中的 `RuntimeEnvConfig` 统一管理 FEX / Wine / DXVK 变量（零硬编码绝对路径）：

- `depsRoot`：默认 `"deps"`（可通过 `AICP_DEPS_ROOT` 覆盖）。
- `dxvkDir`：默认 `"${DEPS_ROOT}/dxvk"`（可通过 `AICP_DXVK_DIR` 覆盖）。
- `fexRootfs`：支持相对路径与 `${DEPS_ROOT}` / `${BASE_DIR}` 模板变量（可通过 `FEX_ROOTFS` / `AICP_FEX_ROOTFS` 覆盖）。
- `fexX87ReducedPrecision`：映射为 `FEX_X87REDUCEDPRECISION=1|0`（游戏 3D/物理引擎与通用性能调优关键项）。
- `winePrefix` / `wineDllOverrides`：分别映射 `WINEPREFIX` 与 `WINEDLLOVERRIDES`。
- `env` 扩展键值表：支持任意 `FEX_TSOENABLED`、`DXVK_HUD`、`HODLL64`、`HODLL`、`WINEESYNC` 等扩展变量与路径模板展开；外部配置文件优先级严格低于显式进程环境变量。

示例 `aicp.json` 片段：

```json
{
  "runtime": {
    "baseDir": ".",
    "depsRoot": "deps",
    "fexRootfs": "${DEPS_ROOT}/fex/Ubuntu_24_04.sqsh",
    "fexX87ReducedPrecision": true,
    "winePrefix": "${DEPS_ROOT}/wine/prefix",
    "wineDllOverrides": "d3d11,dxgi=n,b",
    "dxvkDir": "${DEPS_ROOT}/dxvk",
    "env": {
      "FEX_TSOENABLED": "1",
      "HODLL64": "libarm64ecfex.dll",
      "HODLL": "libwow64fex.dll",
      "DXVK_HUD": "compiler",
      "DXVK_STATE_CACHE_PATH": "${DXVK_DIR}/cache"
    }
  }
}
```

使用 Go 注入方法：

- `envSlice, err := cfg.BuildRuntimeEnv(config.BuildEnvOptions{IncludeBaseEnv: os.Environ()})`
- `report, err := cfg.Runtime.ValidateReadiness(config.BuildEnvOptions{BaseDir: cfg.WineHostRoot})`
- 当启用 `ValidatePaths: true` 时，若 `FEX_ROOTFS` 未配置或指向不存在的路径，将明确返回 `ErrMissingFEXRootFS` 或 `ErrFEXRootFSNotFound`，严禁静默继续或猜测默认系统路径。

### 4.2 Wine/Proton 初始化与 DXVK DLL 投放策略

1. **挂载与目录规范**：
   - 将 `deps/dxvk/{d3d11.dll,dxgi.dll,d3d10core.dll,d3d9.dll}` 通过 AICL 运行时装载或符号/原子拷贝至目标 `WINEPREFIX/drive_c/windows/system32/`（64 位《Alice In Cradle》与 `aicp.exe` 对应 `system32`；若使用 32 位则对应 `syswow64`），同时向启动环境注入：
     ```text
     WINEDLLOVERRIDES="d3d11,dxgi=n,b"
     ```
     以确保 Wine 优先加载原声（native）DXVK 实现，异常时可按需回退（builtin）。
   - 若采用 **Hangover / Wine ARM64EC**：将 `deps/wine/` 提取出的 `libarm64ecfex.dll` 与 `libwow64fex.dll` 放入 Wine `aarch64-windows/`（或安装目录指定系统 DLL 搜索路径），并通过 `HODLL64=libarm64ecfex.dll`、`HODLL=libwow64fex.dll` 激活 FEX 翻译后端（该模式下无需配置 `FEX_ROOTFS`）。
   - 若采用 **FEX Linux RootFS + x86_64 Wine**：通过 `FEX_ROOTFS` 指向已挂载或解包的 x86_64 RootFS（SquashFS 需宿主机 squashfs/fuse 或预先 `unsquashfs` 解包至普通目录，因 Android 无 root 环境常不支持直接 kernel loop 挂载 `.sqsh`）。

### 4.3 后续 AICL 客户端集成对接建议（只读指引，本阶段不改 AICL 代码）

- **`catalog.json` v2（`DRIVER_PACK` / `RUNTIME_PACK`）**：AICL 可直接复用 [configs/deps_manifest.json](file:///data/data/com.termux/files/home/aicp/configs/deps_manifest.json) 中的版本、镜像回退列表、SHA-256 与提取文件映射规则下发图形/翻译组件包。
- **`GameRuntimeBackend`**：由 AICL 负责容器初始化、图形驱动/Turnip 选择及进程生命周期守护；AICL 可从自身应用目录解析 `baseDir` 并经环境变量（如 `AICP_RUNTIME_BASE_DIR`、`FEX_ROOTFS`、`WINEDLLOVERRIDES`）与 CLI 参数协同调用 `aicp.exe`（在 Wine 容器中建议通过 `--game-dir` 与 `AICP_GAME_DIR` 显式传递 `Z:\...` 路径）。
