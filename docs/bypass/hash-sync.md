# 动态哈希散列表同步原理

## 1. 概述

在对 `unsafeAssem.dll` 执行字节码重定向后，其文件哈希发生变化。由于官方校验器 `XX.SHAChecker` 会在标题画面读取 `StreamingAssets/_sha.txt` 进行全文件哈希核对，若不更新该表，游戏将判定文件被非法篡改。

## 2. 同步方案原理

本方案选择**不篡改校验器逻辑代码，而是动态重构校验数据源**。

### 为什么不直接修改 `SHAChecker` 代码？
1. **方法头易损性**：CLR 托管代码的方法包含 Fat / Tiny Header。直接修改容易破坏 JIT 栈结构或导致运行时异常；
2. **状态机强耦合**：`SceneTitleTemp` 会轮询等待 `progress` 返回 `false`。若篡改不当恒返回 `true`，会造成死锁挂起；
3. **架构正交性**：修改数据文件（`_sha.txt`）比修改代码文件（DLL）具备更高的工程稳定性与可维护性。

## 3. Go 并行原子同步实现（`internal/compat` & `internal/modules/shasync`）

仓库通过 Go 引擎内置的 `sha_sync` 模块（`internal/modules/shasync` 与 `internal/compat/sha_manifest.go`）完成哈希清单校验与同步，执行流程如下：
1. 经由 `internal/storage.PathResolver` 与沙盒路径防御定位 `AliceInCradle_Data/StreamingAssets/_sha.txt`（兼容 POSIX 与 Wine `Z:\` 路径及大小写回退）；
2. 兼容单行与双行 `_sha.txt` 格式，采用有界 Goroutine 并发池与 `sync.Pool` 流式重算各条目 SHA-256；
3. 比较实际哈希与记录哈希，仅对变化条目更新并保留原始换行风格（LF/CRLF）；
4. 先保留 `.prev` / 回滚备份，经同目录临时文件 `Sync()` 与原子 `os.Rename` 写回 `_sha.txt`。

```bash
# 仅跳过二进制修补并重算同步 _sha.txt
./aicp apply --json --force-skip-sha --game-dir <游戏目录> --manifest <清单路径>
```
