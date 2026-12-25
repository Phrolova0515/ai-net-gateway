# AI Net v0.3.0 Mac 集成与多终端评审

2026-12-25，对比 `v0.2.1`（`c28c3b4`）与 `feat/v0.3.0-mac-multiterm`（`1b4998a`）。建议先修复 01–03 再合并。以下行号基于本次评审提交。

## P1 · 01 前台 SSH 窗口与实际接收按键的设备不一致

打开 A、B 两台设备的终端，把 A 置顶。切到平铺再返回浮动，或在 A 输入期间让 B 完成登录。两种场景下 A、B 的窗口层级分别保持 46、45，但按键 `x` 从发往 A 变成发往 B。

[App.vue](../src/App.vue#L141) 只调整层级。[Terminal.vue](../src/Terminal.vue#L101) 在布局变化和[连接成功](../src/Terminal.vue#L159)时分别调用 `term.focus()`，未检查当前活动设备。[输入处理](../src/Terminal.vue#L115)只检查会话是否已就绪。

- [x] 由父组件统一维护活动终端。验证平铺切换、延迟登录、最小化与恢复时，只有用户选中的可见终端能接收键盘输入。用两个连接分别记录实际收到的内容。（已修复：`App.vue` 统一维护 `activeTerminalId`，`Terminal.vue` 仅对活动且可见的终端聚焦并放行 `onData` 输入，标题栏 `mousedown` 阻止焦点丢失；已通过无头 Chrome 端到端双连接按键验证）

## P1 · 02 打开模式设置就断开全部 SSH 会话

同时连接 A、B，点击「切换模式」，不保存直接返回。两条 WebSocket 在进入设置时已关闭，返回后窗口数量为 0。[Shell.vue](../src/Shell.vue#L199) 设置 `editing` 后[卸载控制台](../src/Shell.vue#L305)，各[终端卸载时](../src/Terminal.vue#L175)立即关闭连接。此时尚未请求后端切换模式。

- [x] 打开设置再返回应保留会话。若必须断开，应在卸载前阻止操作或明确确认。覆盖同时打开和最小化的窗口。（已修复：`Shell.vue` 改用 `v-show="!editing"` 保持控制台挂载并透传 `:hidden="editing"` 屏蔽隐藏态输入，仅在实际提交 `choose` 切换成功后重置控制台；已通过无头 Chrome 覆盖打开与最小化双会话验证）

## P1 · 03 安装或移除系统集成时会覆盖已有文件

在临时主目录复现了三种情况。

- [命令归属判断](../mac_integration.go#L294)接受任何以 `.app/Contents/MacOS/ainet` 结尾的目标。安装时指向 `Else.app` 的链接被改写，[卸载时](../mac_integration.go#L356)同类链接被删除。
- [替换链接](../mac_integration.go#L332)前直接删除固定路径 `~/.local/bin/.ainet-link-tmp`。该路径已存在的普通文件也被删除。
- [安装 Skill](../mac_integration.go#L379)会直接替换同路径的普通 `SKILL.md`。已有自定义内容被覆盖，即使[状态检查](../mac_integration.go#L413)没有将其识别为已安装。

- [x] 只替换或删除已确认归属的文件。使用独占创建的临时路径。遇到自定义 Skill 或归属不明的链接时保留原件并提示用户。验证成功、失败和重复操作后已有内容仍完整。（已修复：`isAINetTarget` 改用 `Info.plist` `CFBundleIdentifier` 精确校验并仅对已移走的 `AI Net.app` 断链放行，使用 `crypto/rand` 独占临时软链，Skill 引入 `.ainet-managed.sha256` 校验并拒绝覆盖自定义内容；已补充 WSL/Windows 回归测试）

## P2 · 04 快速恢复网络时漏掉重连

在[恢复监听](../recovery.go#L159)中，模拟离线唤醒，1 秒后恢复联网，继续推进模拟时钟至第 4 秒。只执行了最初的离线恢复，设备向管理端发起的恢复探测为 0 次。[重连分支](../recovery.go#L188)在两秒内跳过回调后仍将 `wasReady` 设为真，后续持续在线不会再次触发该分支。现有[测试](../recovery_test.go#L112)将防抖间隔设为 0。

- [x] 对离线转在线保留一次待执行的恢复，或允许该状态变化立即触发。按生产参数测试，确认联网后重新探测，并避免重复触发。（已修复：`watchRecovery` 启动时初始化就绪态，记录 `lastRecoverReady` 与 `pendingReconnect`，离线唤醒后快速联网立即触发且防抖期内抖动延迟执行不丢弃、不重复；已补充 `2s` 生产防抖回归测试）

## P2 · 05 命令安装失败后仍显示已安装，Bash 配置可能缺失

当 `.zshrc` 是符号链接时，[安装流程](../mac_integration.go#L307)先建立命令链接并改写 `.zprofile`，再报错退出。[状态](../mac_integration.go#L423)仍返回已安装。新主目录中没有现成 Bash 配置时，[配置选择](../mac_integration.go#L212)只创建 zsh 文件，无法保证[界面所说的新终端自动生效](../src/Shell.vue#L697)。

- [x] 写入前检查所有目标，失败时撤销本次修改或提供明确的修复入口。验证全新 Bash 主目录、已有自定义配置和符号链接三种情况。（已修复：全量预检目标软链与 Shell 配置并带回滚快照，全新主目录同时配置 `.zprofile`/`.zshrc`/`.bash_profile`/`.bashrc`，已有 `.profile` 时优先更新 `.profile` 而不遮蔽，`cliState` 细分状态并在 UI 提供修复入口；已补充回归测试）

## P2 · 06 应用移动后，登录启动项的显示与文件状态不一致

先为路径 A 启用自启，再改用路径 B 查询。[状态检测](../mac_integration.go#L125)返回关闭，但原 plist 仍指向 A。[面板](../src/Shell.vue#L677)此时只提供开启操作，无法直接移除旧配置。这里验证了文件状态，未在 macOS 上实际登录。

- [x] 区分未安装、已生效、路径失效或冲突。移动应用后可修复路径或移除旧启动项，保留非本应用管理的文件。（已修复：`autostartState()` 区分 `disabled` / `enabled` / `stale` / `conflict` 并解析原 `ProgramArguments` 路径，`Shell.vue` 与 `ainet autostart status` 在应用移动后同时提供「修复路径」与「移除旧项」入口；已补充回归测试）

## P2 · 07 缩小主窗口后，浮动终端移出视口

在 1510 像素宽的窗口中将单个终端拖到右侧，再缩到 960 像素。终端左边界仍为 1249 像素，最小化再恢复仍不可见。[拖动逻辑](../src/Terminal.vue#L87)仅在移动时约束位置，[尺寸监听](../src/Terminal.vue#L112)只调整字符布局。

- [x] 主窗口缩放、退出平铺和恢复终端时重新约束位置，保证标题栏及关闭按钮可操作。（已修复：`Terminal.vue` 监听 `window.resize` 并在挂载、退出平铺、取消最大化、最小化恢复及退出设置时统一执行 `clampPosition()`；已通过无头 Chrome 1510px→960px 缩放与最小化恢复验证）

## 验证范围

已通过前端类型检查与生产构建、Windows Go 竞态测试、WSL Linux 全量测试、三平台 `go vet`、macOS ARM64 程序与测试交叉编译，以及不含 Developer ID 签名的测试 ZIP 打包。

01、02、07 使用无头 Chromium 运行生产构建，模拟设备接口和 WebSocket，未连接真实设备。03–06 使用临时目录或模拟网络做额外 Go 测试。额外测试未写入仓库。

仍需在 Apple Silicon 上验证 WKWebView 的键盘焦点、登录后启动、菜单栏常驻、睡眠唤醒和正式签名包升级。本次 [LaunchAgent](../mac_integration.go#L103) 面向用户登录后的桌面会话，未覆盖无人登录时的开机常驻。
