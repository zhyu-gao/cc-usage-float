# CC Usage Float · 用量悬浮窗（Go 版）

从 [cc-switch](https://github.com/farion1231/cc-switch) 的「用量统计」模块里单独摘出来的
Windows 桌面悬浮窗：**默认只显示今日花费金额，点一下展开看趋势和逐条请求明细。**

基于 **Go + 原生 Win32 无边框窗口 + WebView2（`wailsapp/go-webview2` 纯 Go 封装）** 渲染，
只读本地会话日志，除手动同步定价表外不联网，不改任何外部配置。

| 收起（只给金额） | 展开（趋势 + 明细） |
| --- | --- |
| ![收起](docs/preview-collapsed.png) | ![展开](docs/preview-expanded.png) |

| 贴右胶囊 | 贴顶刘海 |
| --- | --- |
| ![胶囊](docs/preview-mini.png) | ![刘海](docs/preview-notch.png) |

---

## 一、和 cc-switch 的关系与计费口径

cc-switch 的用量面板由会话日志采集 + 计费器 + 聚合查询支撑。本项目把这三层用纯 Go 重写，
保留了决定数字准不准的三件事：

1. **优先用 `last_token_usage`**：Codex 自己算好的单次请求用量最准；只有它缺失时才退化成
   `total_token_usage` 的高水位差分。
2. **重复快照去重**：限额刷新时 Codex 会把同一份 `token_count` 再写一次，签名（total|last）相同就不计数。
3. **fork / 子代理历史重放剔除**：子会话会把父会话事件重放一遍，按签名序列匹配前缀剔除，
   不按父会话前缀剔掉就会双算。

计费口径与 cc-switch / 原 Rust 版完全一致：

- Codex / OpenAI 的 `input_tokens` **包含**缓存读写，计费前要扣除 `cached` 和 `cache_write`；
- Claude / Anthropic 的 `input_tokens` **不含**缓存，直接按输入计费；
- Claude 1 小时缓存写入（`ephemeral_1h_input_tokens`）按定价表 `cacheWrite` 的 **1.6 倍**计；
- 模型定价查找：归一化（去 `provider/` 前缀与日期后缀）后按 **精确 -> 去 effort 后缀 -> 去 `:xxx` 后缀 -> 最长前缀** 匹配；
- 查不到价的模型按 0 计，明细成本列显示 `—`（计入 `unpricedModels`），不瞎猜价格。

本项目内置的模型定价、前端 HTML/CSS 交互与原 Rust/Tauri 版保持一致，已在同机 `--probe` 对账中确认
`today / 7d / 30d / all` 的**花费、请求数、Token 量、命中率、模型分布、按天统计、最近明细耗时/首字/速度逐项完全一致**。

---

## 二、构建与运行

### 环境要求

- **Go 1.26+**（依赖 `golang.org/x/sys v0.51.0` 要求 Go ≥ 1.26；本工程在本机使用 `D:\tools\sdks\go\bin\go.exe`（Go 1.27.5）验证）
- **Windows 10/11 + WebView2 Runtime**（Windows 10/11 一般已预装；没有的话安装微软官方 WebView2 Runtime）
- **无需 MSVC、无需 MinGW/gcc、无需 CGO**：全程 `CGO_ENABLED=0` 纯 Go 编译

### 一键构建 / 启动

```bat
build.bat    :: 编译到 out\cc-usage-float.exe
start.bat    :: 产物不存在时先构建，再拉起悬浮窗
```

或直接命令行：

```bash
set CGO_ENABLED=0
go build -trimpath -ldflags "-s -w -H windowsgui" -o out/cc-usage-float.exe .
```

### 产物说明

- **单文件绿色 exe**：`ui/` 前端与 `data/pricing.json` 内置定价表通过 `go:embed` 编译进二进制，
  `WebView2Loader.dll` 由底层库内嵌（支持内存加载），**单独拷走一个 exe 到任何目录/机器即可运行，不需要附带 DLL**。
- **图标与 DPI 清单**：`icons/icon.ico` 与 `app.manifest`（PerMonitorV2 DPI 感知、Common Controls v6）
  通过 `rsrc_windows_amd64.syso` 链接进 exe。如需更换图标或清单，执行 `build.bat --regen-resource` 后构建。

### 命令行自检与开关（均在 GUI / 单实例检查前处理，应用运行中也可用）

| 命令 / 环境变量 | 作用 |
| --- | --- |
| `cc-usage-float.exe --probe` | 不弹窗，打印 today/7d/30d/all 汇总、文件数、按模型、按天和最近 8 条明细 |
| `cc-usage-float.exe --sync-pricing` | 不弹窗同步 models.dev 定价表，退出码 0 = 成功，1 = 失败 |
| `cc-usage-float.exe --autostart=on\|off\|status` | 开启 / 关闭 / 查询开机自启动；退出码 0 = 已生效/已开启，1 = 未生效/未开启，2 = 参数错误 |
| `cc-usage-float.exe --version` | 打印版本号 |
| `CCUF_EXPAND=1` | 启动即展开，便于截图复核 |
| `CCUF_GPU=1` | 开启 WebView2 GPU 合成（默认关闭以省一个 ~80MB 的 GPU 进程） |
| `CCUF_NO_SANDBOX=1` | 手动强制 WebView2 使用 `--no-sandbox`（用于个别受限环境排查） |
| `CCUF_DEVTOOLS=1` | 允许打开 WebView2 DevTools |
| `CCUF_DEBUG=1` | 在 `%TEMP%\cc-usage-float-debug.log` 记录运行与 RPC 调试日志 |

> **关于受限机器上的沙箱自动降级**：在部分开启严格安全策略的公司电脑上，WebView2 的 Chromium
> 渲染沙箱子进程会因权限策略返回 `ERROR_ACCESS_DENIED (0x5)` 而启动失败。程序默认保持沙箱开启，
> 一旦检测到渲染进程以 `0x5` 退出（或 `LAUNCH_FAILED`），会自动拉起一次 `--no-sandbox` 兼容进程并无缝接力退出原进程，
> 无需人工干预（全过程约 1.5 秒）；在正常机器上不会触发此逻辑。

---

## 三、交互

| 操作 | 效果 |
| --- | --- |
| 单击卡片 | 展开 / 收起（胶囊态点一下直接展开明细） |
| 按住拖动 | 移动窗口（位置持久化保存） |
| 拖到屏幕边缘 32px 内松手 | 吸附到该侧边缘（上 / 左 / 右），展开时锚定外侧边、不推出屏幕 |
| 滚轮 | 切时间范围：今天 → 7 天 → 30 天 → 全部（明细表和范围条内滚动不触发） |
| `Esc` | 收起 |
| 双击顶部标题栏 / 点主题按钮 | 切浅色 / 深色 |
| 右键（或点右上角 `…`） | 原生 Win32 菜单：贴边 / 置顶 / 开机自启动 / 刷新间隔 / 透明度 / 立即刷新 / 打开定价文件 / 同步定价 / 打开配置目录 / 退出 |
| `Ctrl+Alt+U` | 显示 / 隐藏窗口（系统级全局热键） |
| 点 `$ USD` | 切人民币显示（汇率读 `pricing.json` 的 `usdToCny`；币种选择持久保存在 `localStorage`） |

窗口特性：无边框、DWM 逐像素透明、圆角由 CSS 精确控制、置顶可配、不进任务栏（`WS_EX_TOOLWINDOW`）、
命名互斥体单实例（重复启动会激活已有窗口）、位置与配置持久化到 `%APPDATA%\io.ccusage.float\config.json`。

### 贴边 / 刘海形态

窗口有四档逻辑尺寸（CSS 像素，各显示器按自身 DPI 独立换算）：

- 展开：`560×660`
- 收起：`272×106`
- 左右胶囊：`216×62`
- 贴顶刘海胶囊：`336×56`（贴顶窗口物理高度减去顶部内嵌 `inset`，卡片真正贴住工作区顶边）

菜单「贴边」支持：磁吸开关、贴边后缩成胶囊开关、贴到顶部（刘海位，水平居中）/ 左 / 右 / 取消贴边。
贴边状态写入 `config.json` 的 `edge`，显示器插拔或 DPI 变化后会重新贴合（50ms 防抖处理跨屏 DPI 事件）。

### 开机自启动

菜单勾选「开机自启动」与 `--autostart=on|off|status` 使用同一个注册表值名 `CC Usage Float`
（路径：`Run` 键，同时按 `StartupApproved\Run` 判定任务管理器启用/禁用状态，与原 `auto-launch` 行为兼容）。

---

## 四、数据来源与性能

| app | 路径 | 解析粒度 |
| --- | --- | --- |
| Codex | `~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl` | 每个 `token_count` 事件 = 一次请求（附 `token_usage_record` 补偿） |
| Claude Code | `~/.claude/projects/*/*.jsonl` | 每条带 `usage` 的 assistant 消息 = 一次请求（按 `message.id` 去重） |

性能设计：

- **逐行流式读取**（`bufio.Reader` + `ReadSlice`，短行零拼接拷贝，长行复用缓冲，不受 64KB 行长度限制）；
- 行分类只读前 512 字节，预过滤做短路判断，避免对超大工具输出/正文行做整行 JSON 解析；
- 按 `mtime + size` 缓存单文件解析结果，只重解析变动过的文件；默认 30 秒自动刷新（可在菜单调成 10s/60s/5min）；
- 查价结果按模型名做快照级缓存，避免未定价模型对 3600+ 模型表重复做最长前缀匹配；
- 扫描与文件 I/O 全部在后台 goroutine 执行，主线程只做 Win32 窗口与 WebView2 操作，扫描再久也不卡 UI。

---

## 五、配置、定价与数据目录

所有配置放在 `%APPDATA%\io.ccusage.float\`（WebView2 用户数据目录为其下的 `GoEBWebView\` 子目录）：

| 文件 | 说明 |
| --- | --- |
| `config.json` | 窗口坐标、范围、主题、透明度、置顶、刷新间隔、`extraRoots`、贴边、自启动相关偏好等（字段与原 Rust 版完全兼容） |
| `pricing.json` | 用户可编辑的定价表（首次启动由内置 `data/pricing.json` 释放） |

扫描 WSL 或其他用户的日志目录，在 `config.json` 中配置 `extraRoots`：

```json
{
  "extraRoots": {
    "codex": ["\\\\wsl$\\Ubuntu\\home\\you\\.codex\\sessions"],
    "claude": ["\\\\wsl$\\Ubuntu\\home\\you\\.claude\\projects"]
  }
}
```

### 定价同步规则（`internal/modelsdev`）

- 右键「重新同步定价…」请求 `https://models.dev/api.json`（支持 `HTTPS_PROXY` / `HTTP_PROXY` 环境变量，60s 超时）；
- 按 provider 优先级（openai / anthropic / google / …）取官方基础档价格，不取大上下文阶梯价；
- 对 `-xhigh` / `-high` / `-medium` / `-low` / `-minimal` 后缀补无后缀别名（若外层没有）；
- 手改的模型写进 `pricing.json` 的 `overrides` 对象里，重跑同步**不会覆盖**；`usdToCny` 汇率也会保留。

---

## 六、已知差异（与原 Rust 版一致）

- **续写页（paginated）跨文件基线**：按文件内高水位处理，极端情况下这类会话单条 token 归因会有几千 token 偏差（总量不受影响）；
- **耗时 / 首字**：Codex 日志没有请求级计时，全靠事件顺序推算（同 cc-switch 思路），带 `≈` 展示；
- 成功率：会话日志里没有 HTTP 状态码，该格展示**缓存命中率**。

---

## 七、CI 打包与发版

配置在 `.github/workflows/build.yml`：

| job | 作用 |
| --- | --- |
| `check-version` | 校验 tag 与 `main.go` 的 `appVersion`、`app.manifest` 的 `version` 三处一致 |
| `go` | `windows-latest` 上 `go vet` + `go test` + `CGO_ENABLED=0` 构建，并把单个 exe 拷到干净目录跑 `--probe` 冒烟测试 |
| `release` | 打 `v*` tag 时自动创建 GitHub Release 并上传 `cc-usage-float.exe` |

发版流程：

1. 同步修改 `main.go` 中的 `appVersion` 与 `app.manifest` 中的 `assemblyIdentity version`（如 `0.3.4.0`）；
2. `build.bat` 本地验证、`go test ./...` 通过后提交并打 tag `v0.3.4` 推送。

---

## 目录结构

```
cc-usage-float/
├── main.go                         # 入口、--probe / --sync-pricing / --autostart / --version、go:embed 资源
├── go.mod / go.sum                 # Go 模块定义（依赖 wailsapp/go-webview2 与 golang.org/x/sys）
├── internal/
│   ├── scanner/                    # 会话日志流式解析、计费、缓存与聚合（含单元测试）
│   │   ├── model.go                # 通用 Usage/Event/Snapshot 结构、时间解析、窗口计算
│   │   ├── pricing.go              # 定价表加载、模型名归一化、查价与成本计算
│   │   ├── codex.go                # Codex rollout 解析、请求计时推算、fork 重放剔除
│   │   ├── claude.go               # Claude Code 会话解析与去重
│   │   └── scanner.go              # 文件发现、mtime/size 缓存、时间窗聚合快照
│   ├── config/                     # config.json 读写与默认配置（兼容 serde(default) 行为）
│   ├── state/                      # AppState（配置、定价表、快照缓存、周期刷新、状态事件推送）
│   ├── modelsdev/                  # 从 models.dev 同步定价表（保留 overrides）
│   └── desktop/                    # Windows 桌面壳层（仅 Windows 编译）
│       ├── app.go                  # 主消息循环、单实例互斥、全局热键、拖动、展开动画、DPI 防抖重排
│       ├── webview.go              # WebView2 初始化、透明背景、沙箱失败自动降级、本地静态服务与 RPC 桥
│       ├── window_geom.go          # 物理像素工作区、DPI、尺寸落位（MonitorFromPoint 按值 POINT）
│       ├── geometry.go             # 纯函数几何计算（跨平台可测：四态尺寸、贴边、拖拽边界、缓动）
│       ├── menu.go                 # 原生 Win32 右键多级菜单（勾选态与 config 同步）
│       ├── autostart.go            # 注册表开机自启动（Run + StartupApproved）
│       └── win32.go                # Win32 API 声明、常量与结构体
├── ui/                             # index.html + style.css + app.js + bridge.js（原生 JS 桥）
├── data/pricing.json               # 内置定价表（go:embed）
├── app.manifest                    # Windows 应用清单（PerMonitorV2 DPI）
├── rsrc_windows_amd64.syso         # rsrc 生成的图标/清单资源（go build 自动链接）
├── icons/icon.ico                  # 应用图标
├── build.bat / start.bat           # 一键构建 / 启动脚本
└── scripts/shot_window.py          # 按窗口标题截图工具
```

## 许可

[MIT](LICENSE) © 2026 zhenyu_gao
