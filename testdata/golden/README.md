# Golden Test Fixtures & Baseline (`testdata/golden/`)

本目录保存原 Python 项目（R1 盘点基线）的黄金测试夹具与行为对照样本，用于支撑 R2 阶段 Python → Go 等价移植的回归对比验证。

## 目录规划

| 子目录 | 对应原 Python 模块 | R2 回归验证目标 |
| --- | --- | --- |
| `manifest/` | `mods_pool/*/manifest.json` & AICL `catalog.json` v2 | AICP 独立清单解析、必填字段校验、兼容版本匹配与错误码一致性 |
| `patch_unsafe_assem/` | `patch_unsafeAssem.py` | 合成 PE32/PE32+ `.NET` DLL 中 `#US` Token 解析、25 字节等长替换、熔断器拦截与幂等性 |
| `unmosaic/` | `unmosaic.py` | 合成 Tiny/Fat CIL MethodDef 定位、`#Blob` 返回类型识别、`MoreSects` EH 剥离、`.orig` 原子恢复 |
| `sha_sync/` | `update_sha.py` & `sync_sha_file` | 双行/单行 `StreamingAssets/_sha.txt` 更新、精确文件名匹配（防 `-firstpass.dll` 误伤）、CRLF/LF 保持 |
| `launcher_config/` | `launcher/config.py`, `envbuilder.py`, `signatures.json` | 5 段式 INI 回退默认值、环境变量/预设参数生成、8 条崩溃签名正则匹配 |
| `preflight/` | `launcher/preflight.py`, `docs/baseline/baseline.json` | 哈希校验通过/漂移拒绝/缺失文件与路径规范化对比 |

## R1 阶段已就绪夹具

- `manifest/valid_unmosaic_manifest.json`：合法的 AICP v2 补丁清单样本（可直接用于 `aicp validate-manifest` 自检与单测）。
- `manifest/invalid_missing_id.json`：缺失必填 `id` 与非法 `sha256` 的负向清单样本。
- `launcher_config/sample_launcher.ini`：对照原 `launcher/launcher.ini.example` 的配置基线样本。
