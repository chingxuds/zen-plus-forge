# zen-forge

一个基于 [zen-plus](https://github.com/wlfzsd/zen-plus)（`upstream-chain` 分支，v3.2.3）的本地改造分支。上游归属 [irbis-sh/zen-desktop](https://github.com/irbis-sh/zen-desktop)（MIT）。

本分支 **100% 保留 zen-plus 的全部改造**（过滤引擎性能、TLS+h2 指纹镜像、上游代理链、AdGuard 语法兼容等），并在此之上新增 4 项改造。

---

## 一、基线选择与原因

- 上游最新版：**v0.31.2**（2026-12-15）。
- zen-plus 的增强建立在 **v0.25.1** 基线，两者相隔 99 个上游提交、271 个产品文件、约 9 万行改造。
- 实测把 v0.31.2 与 `upstream-chain` 直接合并会产生 **51 个核心文件冲突**（proxy / networkrules / ruletree / config / sysproxy）。
- 因此采用用户确认的方案：**以 zen-plus 为基线**，zen-plus 未改动的部分尽量与上游保持一致。

仓库配置了两个远程，便于后续同步：

| remote | 指向 | 用途 |
|---|---|---|
| `zenplus` | wlfzsd/zen-plus | 拉取 zen-plus 的新增强 |
| `upstream` | irbis-sh/zen-desktop | 拉取官方上游更新 |

---

## 二、新增改造点

### 1. 系统代理自动改写改为开关项

- 原逻辑：`StartProxy()` 无条件调用 `sysproxy.Manager.Set()` 改写系统代理；每次启动都改。
- 改造：`internal/config/config.go` 新增 `proxy.setSystemProxy`（默认 `false`，即启动 Zen 不改动系统代理；用户可在设置里显式开启。bool 零值即 `false`，老配置缺键也保持不改动）。
- `internal/app/app.go`：仅当开关打开时才写系统代理；关闭时本地代理照常监听，但不动系统设置、不启动 PAC server。`StopProxy` 无需额外处理——`Manager.Clear()` 在未启动 PAC server 时是 no-op。
- 前端：设置 → 高级新增 `SystemProxySwitch`（代理运行时禁用切换）。
- 相关后端方法 `GetSetSystemProxy` / `SetSetSystemProxy` 已手动加入 `frontend/wailsjs/go/config/Config.{js,d.ts}`（可用 `wails generate module` 重新生成）。

### 2. macOS 菜单栏图标 + 关闭窗口隐藏 Dock

- 原状：zen-plus 的 `internal/systray/manager_darwin.go` 是空实现（"To be implemented"）。
- 改造：
  - 新增 `internal/systray/systray_darwin.go` + `systray_darwin.m`：一个精简的 AppKit 后端。**不替换 Wails 的 NSApplication delegate、不调用 `[NSApp run]`**（Wails 已拥有事件循环，替换会破坏主窗口），只安装一个 NSStatusItem + NSMenu。
  - 后端监听 `NSApplicationDidHideNotification`。Wails 在 `HideWindowOnClose` 时调用 `[NSApp hide:nil]`，触发该通知后切换 `NSApplicationActivationPolicyAccessory`，Dock 图标消失，仅保留菜单栏图标。
  - 菜单栏菜单：**Open**（切回 Regular 策略 + 激活 + 显示窗口）、**Start/Stop proxy**、**Quit**。
  - 图标用 template 模式，自动适配浅色/深色菜单栏。
- `main.go` 原有的 `HideWindowOnClose: true`（macOS）保持不变，与新后端配合。
- 启动稳定性修复：`registerSystrayOnMainThread()` 通过 `dispatch_async(dispatch_get_main_queue(), ...)` 创建 NSStatusItem，避免 Go goroutine 直接触发 `NSWindow should only be instantiated on the main thread` 崩溃；菜单更新与 `setActivationPolicyAccessory` 也统一派发到主线程，UI 选择器目标改为 `ZFSystrayDelegate`（而非 NSApp）。
- 主窗口恢复修复：macOS 上 `runtime.Show` 只对应 `[NSApp unhide]`（`ShowApplication`），不会执行 `makeKeyAndOrderFront`；菜单栏 Open 与二次实例拉起均补上 `runtime.WindowShow`，保证隐藏启动（`-hidden`）或关窗隐藏后能重新显示可交互主窗口。

### 3. 本地 SOCKS5 + HTTP 单端口混合代理（Clash mixed-port 风格）

- 新增 `internal/proxy/socks5.go` + `udp.go`：
  - `mixedListener` 预读每个连接首字节：`0x05` 走 SOCKS5，其余交给原 `http.Server`（用 `sniffConn` 回放预读字节）。
  - SOCKS5 支持 **CONNECT**（IPv4 / 域名 / IPv6）与 **UDP ASSOCIATE**，支持无认证与用户名/密码协商。
  - SOCKS5 CONNECT 通过 `socks5ReplyConn` 把 HTTP 200 CONNECT 响应替换为 SOCKS5 成功响应，然后复用 zen-plus 的 `serveConnected` —— 因此 **过滤、MITM、TLS/h2 指纹镜像、上游链全部原样生效**。
  - `proxyConnect` 的 hijack 之后逻辑被提取为 `serveConnected`，HTTP 与 SOCKS5 共用，行为不变。
  - `internal/process/net.go` 新增 `FindByConn`，让 SOCKS5 连接（无 HTTP Request）也能按进程应用路由规则。
- **连接上游 Clash mixed-port**：zen-plus 的上游链已原生支持 `http://` / `https://` / `socks5://` 上游（含 socks5h 语义、认证）。Clash 的 mixed-port 同时接受 HTTP CONNECT 与 SOCKS5，因此在设置 → 高级把上游填成 `http://127.0.0.1:<clash-mixed-port>` 或 `socks5://127.0.0.1:<clash-mixed-port>` 均可。端到端测试 `TestSOCKS5EntryThroughUpstream` 已验证“本地 SOCKS5 入口 → SOCKS5 上游 → 目标”全链路。

### 4. 跟随上游 rebase 的协作方式

见下方“同步 / rebase 策略”。

---

## 三、验证

- `go build ./...`：通过（含 macOS CGO AppKit 后端）。
- `go test ./internal/...`：全部 29 个包通过。
- 前端 `npm run build`：通过（tsc + vite）。
- 新增测试：
  - `TestMixedPortAcceptsSOCKS5AndHTTP`：同一端口同时服务 SOCKS5 与 HTTP 代理。
  - `TestSOCKS5EntryThroughUpstream`：SOCKS5 入口经 SOCKS5 上游转发到目标。

---

## 四、跳过 / 未做的部分（因上游变动或风险）

把 v0.31.2 与 zen-plus 直接合并会冲突的 51 个文件中，大部分属于以下类别，按用户“先跳过、最后总结”的要求未移植：

1. **上游新增的成体系功能**：DNS over HTTPS 模块（`internal/dns/**`）、硬件密钥存储（`internal/hwkey/**`、`internal/certstore/keybackend.go`）、CA Key Storage 设置、netmon 网络监控、`internal/config/dns.go`、`frontend/src/SettingsManager/DNSSettings.tsx` 等。这些需要联动修改 `config.go`/`app.go`/前端，而这几处正是 zen-plus 深度改造区，强行同步会破坏编译与现有改造。
2. **上游对 zen-plus 已重写模块的引擎改动**：`internal/networkrules/**`、`internal/ruletree/**`、`internal/asset/**`、`internal/filter/**` 的后续上游改动。zen-plus 已把这些模块重写为自有实现（性能/语义均不同），上游版本无法直接套用。
3. **上游自带的上游代理/指纹实现**：上游 v0.27+ 补了 ClientHello 层 TLS 指纹；zen-plus 的 `uptls.go`/`reoriginate.go` 覆盖 TLS+h2 全层，功能更强，保留 zen-plus 版本。
4. **CI / 打包 / 文档**：`.github/workflows/**`、`nix/**`、`flake.*`、docs、VM 脚本等。 zen-plus 已按自身分支调整过构建流程，未强行同步上游版本。
5. **v0.26.1 CA keyStorage 迁移**：migrations.go 中已有注释说明本分支 config 无 `KeyStorage` 字段，该项对本分支无意义。

> 说明：以上跳过项不影响 zen-forge 的核心功能与本次 4 项改造；它们属于“上游新功能”而非“bug 修复”。

---

## 五、同步 / rebase 策略

目标是让本地 4 项改造持续可跟随 `zenplus`/`upstream` 的更新。

### 拉取 zen-plus 新增强

```bash
git fetch zenplus
git merge zenplus/upstream-chain      # 或 git rebase zenplus/upstream-chain
```

本地改造集中在少量文件（`internal/systray/systray_darwin.*`、`internal/proxy/socks5.go`、`internal/proxy/udp.go`、`internal/app/app.go` 的开关段落、`internal/config/config.go` 的 `setSystemProxy` 段落、`frontend/src/SettingsManager/SystemProxySwitch.tsx`），与 zen-plus 常用改动区重叠有限。

### 跟随官方上游（谨慎）

由于基线是 v0.25.1，直接 rebase 到 v0.31.2 会产生大量冲突。推荐做法：

1. 优先跟随 `zenplus`（它自己会消化上游）；只有 zen-plus 停滞时才考虑直接跟上游。
2. 若必须直接跟上游：使用 `git merge upstream/v0.x` 而非 rebase（保留双方历史，冲突可逐个解决），并按“第四节”的分类逐项评估，只合入不冲突、非重写的修复。
3. 每次同步后务必运行 `go test ./internal/...` 与 `npm run build`。

### 重新生成 Wails 前端绑定

修改后端绑定方法后：

```bash
go install github.com/wailsapp/wails/v2/cmd/wails@v2.14.0
wails generate module
```

（本分支已手写所需绑定，前端构建已验证通过。）

---

## 六、使用提示

- **系统代理开关**：设置 → 高级 → “Set as system proxy”。关闭后请手动把应用/浏览器指向本地混合端口（`Settings → Port` 中配置的端口），协议填 HTTP 或 SOCKS5 均可。
- **上游 Clash mixed-port**：设置 → 高级 → Upstream proxy，类型选 HTTP 或 SOCKS5，主机 `127.0.0.1`，端口填 Clash 的 mixed-port（默认 7890）。
- **macOS 菜单栏**：关闭窗口后 Dock 图标消失，点击菜单栏图标 → Open 恢复窗口与 Dock 图标。

---

## 七、上传到 GitHub 并用 Actions 自动编译

### 1. 建仓并推送

在 GitHub 网页新建一个**空仓库**（不要勾选 README/license，避免首次 push 冲突），然后：

```bash
cd zen-forge
git remote add origin https://github.com/<你的用户名>/<仓库名>.git
git branch -M main                 # 或保留 zen-forge-main，不影响 Actions
git push -u origin main
```

> 说明：本仓库已带 `upstream`、`zenplus` 两个远程用于同步；`origin` 指向你自己的 GitHub。若要连历史一起保留（便于日后 rebase），直接 push 即可，无需 squash。

### 2. 自动构建

推送后，新加的 `.github/workflows/build-zen-forge.yml` 会自动跑：

- **触发**：任意分支 push、`v*` tag、手动（Actions 页 → Run workflow）。
- **产物**（在每次运行的 Summary / Artifacts 下载）：
  - `macos-amd64` / `macos-arm64`：未签名的 `zen-plus-forge.app`（tar.gz；Actions 中改名并更新 Info.plist 显示名后重新 ad-hoc 签名）
  - `windows-amd64` / `windows-arm64`：未签名的 `Zen.exe`（zip）
- **草稿 Release**：推送 `v*` tag 时自动创建草稿并附上四个产物，你在网页上确认后再发布。

### 3. 为什么不用原 `build.yml`

上游自带的 `.github/workflows/build.yml` 面向正式发布：macOS 需要 Apple 签名证书 + 公证 secrets，Windows tag 时需要 SignPath。个人 fork 没有这些 secrets 会构建失败。因此另加 `build-zen-forge.yml` 走**无签名**路径（`task build:app-noupdate` / `task build:prod-noupdate`），零 secrets 开箱即用；原文件保留不动，方便日后 rebase。

### 4. 签名（可选）

若要分发给他人、避免 macOS“无法验证开发者”/ Windows SmartScreen 警告，需自备：
- **macOS**：Apple Developer 账号 + Developer ID 证书，把 `PROD_MACOS_*` 相关 secrets 配到仓库后改用原 `build.yml`。
- **Windows**：代码签名证书（OV/EVH）或 SignPath，配置 `SIGNPATH_API_TOKEN` 等 secrets。

### 5. 注意事项

- **不要修改 `go.mod` 的 module 行**（`github.com/irbis-sh/zen-desktop`），构建任务的 `-ldflags -X` 注入依赖此路径。
- 前端要求 Node ≥ 24.14.1，workflow 已显式指定 Node 24。
- GitHub HTTPS 若在本机超时，不影响 Actions——构建在 GitHub 云端 runner 上完成。
