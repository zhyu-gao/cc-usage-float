# CC Usage Float · 用量悬浮窗

从 [cc-switch](https://github.com/farion1231/cc-switch) 的「用量统计」模块里单独摘出来的
Windows 桌面悬浮窗：**默认只显示今日花费金额，点一下展开看趋势和逐条请求明细。**

基于 **Rust + Tauri 2（WebView2 渲染）**，只读本地会话日志，不联网（除手动同步定价表）、不改任何外部配置。

| 收起（只给金额） | 展开（趋势 + 明细） |
| --- | --- |
| ![收起](docs/preview-collapsed.png) | ![展开](docs/preview-expanded.png) |

| 贴右胶囊 | 贴顶刘海 |
| --- | --- |
| ![胶囊](docs/preview-mini.png) | ![刘海](docs/preview-notch.png) |

---

## 一、和 cc-switch 的关系

cc-switch 是 Tauri 2 + React + Rust 的 All-in-One 助手，它的用量面板靠两段代码支撑：

| 层 | cc-switch 里的位置 | 这个工程里 |
| --- | --- | --- |
| 日志采集 | `src-tauri/src/services/session_usage_codex.rs`（6328 行）<br>`session_usage_claude*` / `session_usage_gemini.rs` … | `src/scanner/codex.rs`、`claude.rs` |
| 计费 | `src-tauri/src/proxy/usage/calculator.rs`<br>`src-tauri/src/services/model_pricing.rs` | `src/scanner/pricing.rs` |
| 聚合查询 | `src-tauri/src/services/usage_stats.rs` + SQLite `proxy_request_logs` | `src/scanner/mod.rs`（纯内存聚合） |
| 界面 | `src/components/usage/*.tsx`（React + Tailwind + recharts） | `ui/*`（原生 HTML/CSS/JS，无框架） |

摘除时砍掉的部分：SQLite 落库、增量游标、代理侧实时记账、多 app 兼容层（gemini/grok/pi…）、
国际化、models.dev 之外的远端定价同步 UI。**保留并逐条移植的，是决定数字准不准的三件事**：

1. **优先用 `last_token_usage`**：Codex 自己算好的单次请求用量，比拿累计值差分准；
   只有它缺失时才退化成 `total_token_usage` 的高水位差分。
2. **重复快照去重**：限额刷新时 Codex 会把同一份 `token_count` 再写一次，签名相同就不计数。
3. **fork / 子代理的历史重放剔除**：子会话会把父会话的事件重放一遍，不按签名前缀剔掉就会双算。
   本机 49 个 rollout 里有 14 个带 `forked_from_id` / `parent_thread_id`，这条不能省。

计费口径同样照搬：

- Codex / OpenAI 的 `input_tokens` **包含**缓存读写，计费前要扣掉；
- Claude / Anthropic 的 `input_tokens` **不含**缓存，直接用；
- Claude 1 小时缓存写入按定价表 `cacheWrite` 的 1.6 倍计。

---

## 二、构建与运行

```bash
cargo build --release          # 或在本机双击 build.bat（已配好 gnu 链接器与 binutils）
./target/release/cc-usage-float.exe   # 或双击 start.bat（缺产物时自动先构建）
```

日常使用双击 `start.bat` 即可：产物不存在时它会先构建，再以独立窗口的方式拉起。

> **单独拷走 exe 时记得带上 `WebView2Loader.dll`。** 本机 gnu 工具链是动态加载它的，
> 只拷 exe 会因缺 DLL 直接启动失败（进程秒退、无任何提示）。CI 的 MSVC 产物是单文件，
> 没有这个约束。

本机没有 MSVC，用 `x86_64-pc-windows-gnu` + `rust-lld`：`.cargo/config.toml`
指定链接器，`dlltool/as/windres` 来自便携 binutils（见 `build.bat` 里的 PATH）。
有 MSVC 的机器把 `.cargo/config.toml` 删掉直接 `cargo build --release` 即可。

命令行自检与调试开关：

| 命令 / 环境变量 | 作用 |
| --- | --- |
| `cc-usage-float.exe --probe` | 不启动界面，打印 today/7d/30d/all 的汇总、按模型、按天、最近明细 |
| `cc-usage-float.exe --sync-pricing` | 不弹窗同步定价表，退出码 0 = 成功（写 `%APPDATA%\io.ccusage.float\pricing.json`） |
| `CCUF_EXPAND=1` | 启动即展开，便于截图复核 |
| `CCUF_GPU=1` | 打开 WebView2 硬件加速（默认关，省一个 ~80 MB 的 GPU 进程） |
| `--autostart=on\|off\|status` | 开启 / 关闭开机自启动，或查询状态；处理完直接退出。退出码 0 = 已生效 / 已开启、1 = 未生效 / 未开启。在 Tauri 启动前处理，应用运行时也能用 |

### 资源占用（实测）

- 任务管理器私有工作集约 **82 MB**（其中 Rust 主进程约 11.7 MB 私有内存 / 33.5 MB 工作集，其余为 WebView2 子进程）。
- 解析器逐行流式读取（`BufReader::read_until`），75 MB 的单个 rollout 文件内存峰值近似常量。
- 单文件 exe 约 **5 MB**（内置定价表 `data/pricing.json` 通过 `include_str!` 编译期嵌入）。

---

## 三、交互

| 操作 | 效果 |
| --- | --- |
| 单击卡片 | 展开 / 收起（胶囊态点一下直接展开明细） |
| 按住拖动 | 移动窗口（位置记住） |
| 拖到屏幕边缘 32px 内松手 | 吸附到该侧边缘（上 / 左 / 右），展开时锚定外侧边、不推出屏幕 |
| 鼠标移入 / 移出窗口 | 保持当前形态，点击卡片才展开 / 收起 |
| 滚轮 | 切时间范围：今天 → 7 天 → 30 天 → 全部（明细表内滚动不触发） |
| `Esc` | 收起 |
| 双击顶部「今日」 | 切浅色 / 深色 |
| 右键 | 菜单：贴边 / 置顶 / 开机自启动 / 刷新间隔 / 透明度 / 立即刷新 / 打开定价文件 / 同步定价 / 打开配置目录 / 退出 |
| `Ctrl+Alt+U` | 显示 / 隐藏窗口 |
| 点 `$ USD` | 切人民币显示（汇率读 `pricing.json` 的 `usdToCny`） |

窗口特性：无边框、透明、置顶、不进任务栏、单实例、位置与范围持久化到
`%APPDATA%\io.ccusage.float\config.json`。

### 贴边 / 刘海形态

窗口有四档逻辑尺寸：展开 `560×660`、收起 `272×106`、左右胶囊 `216×62`、贴顶刘海 `336×56`。

- **磁吸**（默认开）：拖到上 / 左 / 右边缘 32px 内松手自动贴合。
- **贴顶就是刘海位**：卡片上方贴住工作区顶边、两侧带内凹弧形肩线，展开 / 收起都锚定这条边，不会被屏幕边界裁掉。
- **胶囊收起**（默认开）：贴边后保持胶囊形态，显示金额、次数、用量和命中率。
  鼠标移入 / 移出不改变形态；点击展开明细，再次点击或按 `Esc` 收回胶囊。
- 菜单「贴边」可开关这两项，也能直接选「贴到顶部（刘海位）」（水平居中）/ 左 / 右 / 取消贴边。
- 贴边状态写进 `config.json` 的 `edge`，换分辨率或插拔显示器后按新的工作区重新贴合；
  各屏按 DPI 独立计算，副屏（竖屏）同样适用。

### 开机自启动

右键菜单勾选「开机自启动」即可，状态直接读系统登录项（
`HKCU\Software\Microsoft\Windows\CurrentVersion\Run`），不在 `config.json` 里另存一份，
所以在任务管理器里手动禁用后，菜单勾选也会跟着变。写入失败时会弹窗提示。

---

## 四、数据来源

| app | 路径 | 解析粒度 |
| --- | --- | --- |
| Codex | `~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl` | 每个 `token_count` 事件 = 一次请求 |
| Claude Code | `~/.claude/projects/*/*.jsonl` | 每条带 `usage` 的 assistant 消息 = 一次请求（按 `message.id` 去重） |

文件按 `mtime + size` 缓存解析结果，只重新解析改动过的文件；30 秒自动刷新（可调）。

要在 WSL / 其他用户目录里扫日志，往 `%APPDATA%\io.ccusage.float\config.json` 的 `extraRoots` 里加绝对路径：

```json
{
  "extraRoots": {
    "codex": ["\\\\wsl$\\Ubuntu\\home\\you\\.codex\\sessions"],
    "claude": ["\\\\wsl$\\Ubuntu\\home\\you\\.claude\\projects"]
  }
}
```

---

## 五、定价

默认定价表内置在二进制里（源自 `data/pricing.json`，单位 USD / 100 万 tokens），首次启动会复制到 `%APPDATA%\io.ccusage.float\pricing.json` 供读写：

```json
{
  "usdToCny": 7.2,
  "models": {
    "gpt-6.1-sol": { "name": "GPT-6.1 Sol", "input": 2, "output": 10, "cacheRead": 0.1, "cacheWrite": 2.5 }
  }
}
```

- 右键「重新同步定价…」直接由 Rust 请求 models.dev 拉全量（3600+ 模型），只取基础档，不取大上下文阶梯价；
- 手改的模型写进 `overrides` 就不会被下次同步覆盖；
- 查不到价的模型按 0 计费，明细里成本列显示 `—`，不会静默塞一个瞎猜的价。

---

## 六、已知差异

- **续写页（paginated）跨文件基线**：cc-switch 会回读前序分段取高水位基线，这里按文件内高水位处理，
  极端情况下这类会话的单条 token 归因会有几千 token 的偏差（总量不受影响）；
- **耗时 / 首字**：Codex 日志没有请求级计时，全靠事件顺序推算（同 cc-switch 的思路），
  所以带 `≈`，与真实耗时可能差几秒；
- 成功率：会话日志里没有 HTTP 状态码，这一格换成了**缓存命中率**（更有信息量）。

---

## 七、打包与发布

### CI 自动打包（GitHub Actions）

配置在 `.github/workflows/build.yml`，三个 job：

| job | 作用 |
| --- | --- |
| `check-version` | 校验 tag 与 `tauri.conf.json` / `Cargo.toml` 三处版本一致 |
| `rust` | 在 `windows-latest` 上跑 `cargo test` + `cargo build --release` + `--probe` 冒烟测试，出 `cc-usage-float-<ver>-x64.exe` |
| `release` | 构建成功后创建 GitHub Release 并上传 exe |

| 触发 | 结果 |
| --- | --- |
| 打 tag `v*`（如 `v0.3.0`） | 构建并创建 GitHub Release，上传 exe |
| push 到任何分支（含 `main`） | **不触发**，不构建、不产生 artifact |
| 手动 `workflow_dispatch` | 只做构建 + artifact，不发布 |

发版流程（两处清单文件的版本必须同步）：

```bash
# 1) 改两个文件的 version：Cargo.toml、tauri.conf.json
cargo build                # 让 Cargo.lock 跟上
# 2) 提交并打 tag
git add -A && git commit -m "release: v0.3.1"
git tag v0.3.1
git push --follow-tags
```

---

## 目录

```
cc-usage-float/
├── .cargo/config.toml              # rust-lld 链接器配置（gnu 工具链）
├── .github/workflows/build.yml     # CI 自动测试与发版
├── capabilities/default.json       # Tauri 窗口权限清单
├── data/pricing.json               # 内置定价表模板（编译期嵌入）
├── docs/                           # 预览截图
├── icons/icon.ico                  # 应用图标
├── scripts/
│   └── shot_window.py              # 按窗口标题截图，用于界面改动后的视觉复核
├── src/
│   ├── main.rs                     # 命令注册、单实例、自启动、全局快捷键、--probe
│   ├── window.rs                   # 四态尺寸 / 贴边吸附 / 动画 / 拖动 / Win32 工作区
│   ├── menu.rs                     # 右键菜单
│   ├── state.rs                    # 配置、快照缓存、周期刷新
│   ├── sync.rs                     # models.dev 定价同步
│   ├── config.rs                   # 持久化配置读写
│   └── scanner/
│       ├── codex.rs                # 流式解析 + fork 重放剔除
│       ├── claude.rs               # Claude Code 会话解析
│       ├── pricing.rs              # 定价查找 + 成本计算
│       └── mod.rs                  # 文件发现 / mtime 缓存 / 时间窗聚合
├── ui/                             # index.html + style.css + app.js + tauri-api.js
├── Cargo.toml
├── build.rs
├── build.bat                       # 本机一键构建（gnu 工具链）
├── start.bat                       # 构建（必要时）+ 启动
└── tauri.conf.json                 # 无边框透明窗口、资源与打包配置
```

---

## 许可

[MIT](LICENSE) © 2026 zhenyu_gao
