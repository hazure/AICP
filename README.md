# AICP (Alice In Cradle Patches & Mods Engine)

`AICP` 是面向独立游戏《Alice In Cradle》的补丁脚本、原生启动桩、Mod/插件加载引擎与底层技术文档仓库（从 `AICLauncher` 独立分馏）。

## 目录结构

- `src/stub_perfect.c`：Zero-CRT 原生 Win64 启动桩源码
- `patch_unsafeAssem.py`、`unmosaic.py`、`update_sha.py`、`launcher.sh`：CIL 字节码修补、资源处理、SHA 同步与容器启动脚本
- `launcher/`、`plugins/`、`mods_pool/`：Python 引导层、Mod 接口与插件池
- `tests/`：逆向分析记录与 Python 单元测试
- `docs/`、`Docs.html`：技术文档库
