# Golden Test Fixtures & Baseline (`testdata/golden/`)

本目录保存精简后纯补丁集（R1 盘点基线）的黄金测试夹具与行为对照样本，用于支撑 R2 阶段 Python → Go 等价移植的回归对比验证。

## 目录规划

| 子目录 | 对应原核心资产 | R2 回归验证目标 |
| --- | --- | --- |
| `manifest/` | AICL `catalog.json` v2（`category: "AICP"`） | AICP 独立清单解析、必填字段校验、兼容版本匹配与错误码一致性 |
| `patch_unsafe_assem/` | `patch_unsafeAssem.py` | 合成 PE32 `.NET` DLL 中 `#US` Token 解析、25 字节等长替换、熔断器拦截与幂等性 |
| `unmosaic/` | `unmosaic.py` | 合成 Tiny/Fat CIL MethodDef 定位、`#Blob` 返回类型识别、`MoreSects` EH 剥离、`.orig` 原子恢复 |
| `sha_sync/` | `update_sha.py` & `sync_sha_file` | 双行/单行 `StreamingAssets/_sha.txt` 更新、精确文件名匹配（防 `-firstpass.dll` 误伤）、CRLF/LF 保持与原子替换 |

## 已就绪夹具清单

- `manifest/valid_unmosaic_manifest.json`：合法的 AICP v2 补丁清单样本（用于 `aicp validate-manifest`、`verify`、`apply`、`rollback` 测试）。
- `manifest/invalid_missing_id.json`：缺失必填 `id` 与非法 `sha256` 的负向清单样本。
- `patch_unsafe_assem/unsafeAssem_input.bin` 与 `unsafeAssem_expected.bin`：由只读基线 `patch_unsafeAssem.py` 生成的输入与期望产物。
- `unmosaic/Assembly-CSharp_input.bin` 与 `Assembly-CSharp_expected.bin`：含 Delegate/Abstract 诱饵方法、Fat（`MoreSects` + `InitLocals` + `MaxStack=0`）与 Tiny `FnDrawMosaic`、邻居方法的合成 PE32+ 输入及 `unmosaic.py` 期望产物。
- `sha_sync/firstpass_input.bin`、`_sha_input.txt` 与 `_sha_expected.txt`：覆盖 CRLF 双行、`Assembly-CSharp-firstpass.dll` 防冲突与单行条目的原 Python 同步基线产物。
- `baseline_sha256.json`：上述全部黄金样本的输入/输出 SHA-256 基线摘要，由 `internal/patcher/golden_test.go` 自动化比对校验。
