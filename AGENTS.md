# AGENTS.md

> 面向接手本项目的 AI。项目由非程序员做黑盒验收，只认运行结果；不要假设用户会读代码。
> 本文件优先级高于 README.md。

## 1. 项目速览与验证

一句话：Wails v2 桌面工具，对 Minecraft mods 目录做快照、二分排查崩溃 mod、依赖管理与悬挂库检测。

技术栈：Go 1.27.2 + Wails v2.17.0；前端为手写静态 HTML/CSS/JS，无 npm、无前端构建链。

核心入口：

- `main.go`：Wails 启动、`go:embed all:frontend/dist`、绑定 App。
- `app.go`：App 状态与全部可绑定方法、项目读写、Modrinth 同步入口。
- `debug.go`：二分调试与依赖分组。
- `modrinth.go`：Modrinth API（sha1 反查）。
- `types.go`：ProjectData 等 JSON 类型、日志级别常量。
- `internal/modmeta/modmeta.go`：离线 jar 元数据扫描。
- `frontend/dist/index.html` + `frontend/dist/src/main.js`：全部 UI 与事件绑定。

改完代码立刻验证（按顺序）：

```bash
go vet ./...
go test ./...
go build ./...
```

交付桌面程序：`wails build`；Linux 使用 `wails build -tags webkit2_41` 或 `make build`。
前端无编译步骤：改 `frontend/dist` 后直接重新 `wails build`。
`go mod tidy` 必须联网执行，之后用 `git diff --stat go.mod go.sum` 确认只有预期新增；离线 tidy 会误删间接依赖。

## 2. 核心架构契约

- 单一事实源是 `App.ProjectData`（`types.go`）。所有读写必须在 `a.mu` 锁内，禁止绕过 App 改全局状态。
- `ProjectData.Dependencies map[string][]string` 的 key 与 value **都必须是本地 jar 文件名**（不是 modId）。`debug.go` 的 `collectDependencies` 依赖该语义；任何新同步/扫描模块必须产出同构数据。
- ProjectData 的 JSON 字段名（snake_case）是存档格式：只允许新增字段，禁止重命名或删除。
- 后端→前端事件名是硬契约：`log`、`test-group-prompt`、`debug-complete`、`debug-failed`、`test-fallback`、`sync-progress`、`sync-complete`、`hanging-libs-alert`、`update-available`、`close-confirm`。改名必须同步改 `main.js`。
- 前端只通过 `window.go.main.App.<Method>()` 调后端；后端只通过 `wailsRuntime.EventsEmit` 推事件；`main.go` 的 `Bind` 决定可调用方法。
- `modrinthSync` 与 `StartLocalDepScan` 共用同一把 `a.mu`、同一组 sync 事件，并按 key 合并，不能整体覆盖既有依赖。
- `internal/modmeta` 只允许标准库 + `BurntSushi/toml`；不得引入网络调用，不得用 regexp 解析 TOML/JSON。
- 扫描/同步中单个坏 jar 或单次 API 失败只能产生 Warning，不得中断整批；只有 mods 目录不可读等全局错误才返回 error。

## 3. 绝对雷区（DO NOT）

- 禁止改变 `ProjectData.Dependencies` 的 key/value 语义或存档字段名。
- 禁止重命名/删除事件名而不改前端。
- 禁止在锁外读写 `ProjectData`、`HangingLibraries`、`SyncCancelled`、`ActiveScan` 等共享状态。
- 禁止在扫描/同步路径使用 `panic`、`log.Fatal`、`os.Exit`。
- 禁止硬编码本机绝对路径；mods 目录只能来自 `ProjectData.ModsDir`。
- 禁止用 shell/命令行移动、删除、复制 mod 文件；沿用 `os.Rename` / `copyFile`。
- 禁止未经确认升级 Go、Wails、BurntSushi/toml 或随意增删依赖；CI 固定 Go 1.27.2、Wails v2.17.0。
- 禁止随手修改根目录 `version`：该文件变更会触发 GitHub Actions 全平台发布。
- 禁止执行 Git 写操作（`git add/commit/push/tag`）；只允许 `git diff/status` 等只读查询，版本提交由用户手动完成。
- 禁止把 `frontend/dist` 当生成物删除；它是唯一前端源码，且被 `go:embed` 引用。

## 4. 排障与场景导航

- UI 不更新/按钮无响应：先查 `frontend/dist/src/main.js` 的 `updateUI()` 与事件监听（约 127–182 行），再查 `index.html` 元素 id。
- 后端方法调用不到：查 `main.go` 的 `Bind`、`app.go` 方法是否导出（首字母大写）。
- 二分调试/分组异常：`debug.go`（`collectDependencies`、`getPrimaryModsAndGroupMap`、`binarySearch`）。
- 依赖数据来源问题：远程查 `modrinth.go`；离线查 `internal/modmeta/modmeta.go`；合并逻辑在 `app.go:modrinthSync` 与 `localdeps.go`。
- 项目保存/加载/主题：`app.go` + `types.go`；存档兼容问题优先查 `LoadProject`。
- Prism 自动启动失败：`prism_launcher.go` 与平台文件 `prism_launcher_windows.go` / `prism_launcher_unix.go`。
- 构建/发布失败：`.github/workflows/build-and-release.yml`、`Makefile`、`wails.json`。
- 已知过时文档：`README.md` 不可信（写的是 Wails v2.12.0 / Go 1.23+ / `temp_mods`；实际是 v2.17.0 / Go 1.27.2 / `.modpack-debugger-temp-mods`）。

## 5. 外部依赖限制

- 运行时固定：Go 1.27.2、Wails v2.17.0（CLI 必须同版本）、`golang.org/x/sys` v0.46.0。
- 离线元数据：`github.com/BurntSushi/toml` v1.6.0，只允许 `internal/modmeta` 使用。
- jar 解析使用标准库 `archive/zip` + `encoding/json`；不要引入第三方 zip/json 库。
- Modrinth 接口：`https://api.modrinth.com/v2`，用 sha1 查 `version_file`，再查 `project/{id}/version`；不要换接口或改 hash 算法。
- 前端没有 Node/npm、没有框架；不要引入 React/Vue/Tailwind 或新增构建步骤。
- 新增依赖必须同时更新 `go.mod`、`go.sum`，并确保联网 `go mod tidy` 后 `git diff` 只有预期行。

## 6. 当前技术债（防误导）

- `StartLocalDepScan` 已实现但**未接入 UI**：`main.js` 没有按钮或调用，目前只能通过绑定层触发。
- 离线扫描进度只有 0 与 total 两次事件，无逐 jar 进度，也不支持扫描中途取消（`SyncCancelled` 仅在扫描结束后检查）。
- 统计 `N` 是 `Result.Mods` 条数，含内嵌模组与未知元数据 jar，不等于磁盘 jar 数。
- `README.md` 严重滞后，功能列表没有离线本地依赖扫描。
- 前端为手写静态文件，无源码/构建分离；不存在 `npm run build`。
- 自动化测试仅覆盖 Go 纯逻辑（`*_test.go`、`internal/modmeta`），没有 Wails GUI 端到端测试；UI 改动必须人工验收。
- `TempDir`、`prevHangingCount` 等少量 App 字段未完全纳入 `a.mu` 保护；新增并发逻辑时不要扩大该问题。
