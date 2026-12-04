# AICP R4 v8 性能基准、并发压测与极简构建报告

- **任务分支**：`feat/r4-aicp-v8-perf`
- **基准工具链**：`go version go1.27.4 android/arm64`（Termux aarch64 实机，8 核 CPU，`CGO_ENABLED=0`）
- **基线版本对比**：R3 基线产物 `aicp.exe` (`3.8M`) → R4 并发/池化/进度全功能接入后 `-trimpath -ldflags="-s -w"` 产物 `aicp.exe` (`4,018,176 bytes` / `3.9M`)

---

## 1. 优化总览与关键落地点

| 维度 | 核心改动 | 涉及模块 |
| :--- | :--- | :--- |
| **全链路流式 I/O 与 `sync.Pool`** | 新增无阻塞惰性全局 `BufferPool`（默认 64 KiB，区间夹紧 `[4 KiB, 4 MiB]`，支持 `--config` / `AICP_STREAM_BUFFER_SIZE` 动态配置）；消除生产代码中最后的 `os.ReadFile`（改用 `os.Open` + `io.LimitReader` + `json.NewDecoder`）；PE32+ / CLI 头解析与补丁区段扫描改用栈上定长窗口 + `io.ReaderAt` + `io.CopyBuffer` 复用缓冲 | `internal/perf/pool.go`, `internal/storage/atomic.go`, `internal/compat/compat.go`, `internal/pecli/pecli.go`, `internal/modules/unsafeassem/module.go`, `internal/config/config.go` |
| **受控 Goroutine 并发与原子回滚** | 基于 R3 拓扑分层（`ResolveExecutionOrder`），在 `Verify` 阶段按层并发执行，在 `Apply` 阶段按目标路径分桶（同目标串行、不同目标并发）运行；并发失败通过 `context.WithCancel` 快速取消、优先聚合非取消根因错误，并按精确槽位逆序触发已有原子回滚与临时状态清理；`_sha.txt` 多文件哈希校验/重算同步引入有界并发池 | `internal/patcher/pipeline.go`, `internal/compat/sha_manifest.go`, `internal/modules/shasync/module.go` |
| **`stderr` 进度协议（AICL 就绪）** | 新增 `perf.ProgressReporter`：仅写入 `stderr`（节流、严格单调 `0%`–`100%`），配合 `--progress` / `AICP_PROGRESS=true` 向 AICL UI 提供实时进度，同时由单测保证 `--json` 模式下 `stdout` 保持单行纯净 JSON 零污染 | `internal/perf/progress.go`, `cmd/aicp/main.go`, `cmd/aicp/main_test.go`, `docs/ARCHITECTURE.md` |
| **体积与冷启动零开销优化** | `cmd` 与 `internal` 全面保持 **零 `func init()`**（全局缓冲池采用 `atomic.Pointer` 惰性初始化）；`Makefile` 生产与交叉编译统一添加 `-trimpath -ldflags="-s -w"` 去除本机绝对路径与符号表；评估并预留 `build-windows-upx` 目标 | `Makefile`, `internal/perf/pool.go` |

---

## 2. `-benchmem` 基准测试实测数据

执行命令：

```sh
go test -run='^$' -bench=. -benchmem ./internal/patcher/...
```

实测输出：

| Benchmark | 迭代次数 | 耗时 (`ns/op`) | 吞吐率 | 堆分配 (`B/op`) | 分配次数 (`allocs/op`) | 优化效果 |
| :--- | ---: | ---: | ---: | ---: | ---: | :--- |
| `BenchmarkStreamHashUnpooled-8` (4 MiB 每次新建 64 KiB buffer) | 340 | `4,128,131` | `1016.03 MB/s` | `65,744 B/op` | `4` | 对照基线 |
| `BenchmarkStreamHashPooled-8` (4 MiB `sync.Pool` 复用) | 472 | `2,313,976` | `1812.59 MB/s` | `488 B/op` | `3` | **堆分配下降 99.26%，吞吐提升 78.4%（耗时 -43.9%）** |
| `BenchmarkPE32PlusParseAndUnmosaicScan-8` | 42,163 | `35,652` | `28.72 MB/s` | `3,360 B/op` | `62` | 纯 `io.ReaderAt` + 栈头解析，避免大 DLL 整文件驻留内存 |
| `BenchmarkSHARefreshSerialVsParallel/concurrency=1-8` (24 × 512 KiB = 12 MiB) | 67 | `14,950,811` | — | `62,741 B/op` | `451` | 单协程串行基线 |
| `BenchmarkSHARefreshSerialVsParallel/concurrency=8-8` (24 × 512 KiB = 12 MiB) | 90 | `11,692,550` | — | `74,138 B/op` | `462` | **耗时降低 21.8%** |
| `BenchmarkCorePipelineConcurrentApplyAndRollback/concurrency=1-8` (16 独立 DLL Apply+Rollback) | 32 | `58,457,084` | — | `2,580,491 B/op` | `7,459` | 单协程串行流水线基线 |
| `BenchmarkCorePipelineConcurrentApplyAndRollback/concurrency=8-8` (16 独立 DLL Apply+Rollback) | 33 | `41,885,762` | — | `2,928,780 B/op` | `7,539` | **全流水线并发往返耗时降低 28.3%** |

---

## 3. 大规模并发与极端文件压力测试

全部位于 [internal/patcher/stress_test.go](file:///data/data/com.termux/files/home/aicp/internal/patcher/stress_test.go)，通过 `go test -v -count=1 ./...` 实测全绿：

| 压测用例 | 场景设计 | 实测耗时 | 关键断言 |
| :--- | :--- | ---: | :--- |
| `TestStress200ConcurrentPatchesAndFullRollback` | 单清单包含 200 个独立目标 DLL（交替覆盖 `unsafeAssem` 与 `unmosaic` 规则）与 1 个汇聚后置 `_sha.txt` 同步动作（拓扑 2 层，并发度 8） | `0.76s` | 验证 `Verify` → `Apply`（201 项成功、全部 `_sha.txt` 对齐）→ `Rollback`（201 项完整还原，与初始 SHA-256 逐字节一致，无 `.aicp` 残留） |
| `TestStressLargePE32PlusStreaming` | 构造携带合法 PE32+ / CLI 元数据的 16 MiB (`16 << 20` 字节) 合成 `Assembly-CSharp.dll`，执行零位移流式原地打桩与回滚 | `0.36s` | 打桩后文件大小严格不变（`16,777,216 bytes`），回滚后 SHA-256 精确还原且不触发整文件堆加载 |
| `TestStressHighFrequencyApplyRollbackCycles` | 以并发度 4 连续执行 20 轮高频 `Apply` → `Rollback` 往返压测 | `0.83s` | 20 轮零报错，目标 DLL 与 `_sha.txt` 无内容漂移，扫描目录确认零 `.tmp`/`.orig`/`.prev`/`.aicp` 泄露残留 |

---

## 4. `aicp.exe` 体积、冷启动与 `-race` 跨平台说明

1. **构建体积与 `-trimpath` 优化**：
   - `make build` (`CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o aicp ./cmd/aicp`)：`4,063,526 bytes`（`ls -lh`: `3.9M`）
   - `make build-windows` (`GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o aicp.exe ./cmd/aicp`)：`4,018,176 bytes`（`ls -lh`: `3.9M`，约 `3.83 MiB`）
   - 经全仓库审计（`grep -rn "func init()" cmd internal`），`cmd` 与 `internal` 维持 **0 个 `func init()`**，消除进程启动期无关静态分配，有利于降低 Box64 + Wine 翻译层冷启动开销；`-trimpath` 同步移除构建机宿主机目录前缀泄露，体积与可复现性达到最佳平衡。
2. **UPX 压缩评估**：
   - `Makefile` 已提供可选 `make build-windows-upx` 目标（检测到 `upx` 时执行 `upx --best --lzma aicp.exe`，未安装时优雅保留标准 stripped 产物）。
   - 当前 Termux宿主机环境未安装 `upx`（`upx not installed`）。同时工程评估结论：**不建议对交付 AICL 的默认 `aicp.exe` 强制启用 UPX**——在 Android `Box64 + Wine` 下，UPX 运行时自解压会显著抬高动态页重分配与指令缓存热身耗时，甚至触发 Wine / 安全策略告警，收益低于原生仅保留 `-trimpath -ldflags="-s -w"` 的 `3.83 MiB` 无加壳镜像。
3. **竞态检测 (`go test -race`) 说明**：
   - 当前 Termux 本机为 `android/arm64`，Go 工具链原生不支持 Android Bionic 下的 ThreadSanitizer（`go test -race` 返回 `-race is not supported on android/arm64`；强制使用 `GOOS=linux` 搭配 Android NDK/Termux clang 交叉链接会缺少 GNU `__errno_location` 符号）。
   - 为保证并发核心（`BufferPool` 原子初始化、`ProgressReporter` 互斥状态机、`CorePipeline` 同目标分桶 + 事务锁、`evaluateSHATasksParallel` 槽位独立写入 + `context.WithCancel`）在标准环境中开箱即测，`Makefile` 已固化 `make test-race`（`go test -race -count=1 ./...`），建议在 x86_64/arm64 Linux CI 或桌面开发环境直接执行该目标完成 TSan 全量竞态扫描。

---

## 5. AICL 客户端集成就绪规范 (`--json` + `--progress`)

- 推荐 AICL 调用参数：`aicp.exe apply --json --progress --concurrency <n> --game-dir <dir> --manifest <path>`
- **`stdout`**：保持绝对纯净，命令退出前仅输出单行 `ResponseEnvelope` JSON，无任何进度字符干扰。
- **`stderr`**：以至少 `100ms` 节流或步进 `>= 5%`（强制包含起止阶段边界，上限封顶 `100%`）输出进度行，AICL Kotlin 推荐匹配正则：
  ```regex
  ^\[PROGRESS\]\s+(\d{1,3})%(?:\s+\(([^)]+)\))?$
  ```
- 由 `cmd/aicp/main_test.go` 中的 `TestCLIProgressStderrIsolationWithJSON` 已实测验证：`--json --progress` 组合下 `stdout` 可无误差反序列化为合法 JSON，而 `[PROGRESS]` 单调更新仅出现在 `stderr`。
