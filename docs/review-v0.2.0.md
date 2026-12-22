# AI Net v0.2.0 评审记录

交接给 Neon。评审基线为 [v0.2.0 正式发布](https://github.com/Phrolova0515/ai-net-gateway/releases/tag/v0.2.0)，对应提交 `6577dd288043c0059381f78b6e664de7bdc77be6`。下文行号均以此提交为准。七项问题在该版本上仍待处理。

建议先修复 01、02，确保管理端的明确操作始终优先于 Agent 自动授权。Mac 发布前需一起处理 03、04，先解决旧客户端如何升级，再切换发布包格式。无人值守开发板批量更新前先验证 05。

## P1 · 01 撤销授权后，Agent 下次检查会重新获得权限

**隔离测试已复现。** 内置管理端启用了 `autoAgent`。控制台撤销授权时删除授权记录，下一次 Agent 检查看到空记录后会自动补回 `User: "local"`。界面仍提示撤销后会阻止新任务。

在 [TestAutoAgentAccess](../gateway_test.go#L255) 的模拟网关中，用控制台依次执行 `grant → manual`，Agent 对 `jetson` 发起 `system` 检查时返回 HTTP 409。控制台再执行 `release → revoke`，Agent 重试同一检查，实际返回 HTTP 200，模拟执行器被调用一次。

涉及 [app.go#L148](../app.go#L148)、[gateway.go#L146-L185](../gateway.go#L146-L185)、[api.go#L61-L83](../api.go#L61-L83) 和 [App.vue#L441-L463](../src/App.vue#L441-L463)。

**验收**

- [x] 同一管理会话内区分“从未授权”和“用户明确撤销”。保留首次自动巡检能力，明确撤销后，Agent 的 `run` 和 `grant` 均不能恢复授权，执行器调用次数保持为零。（已修复：`gateway.go` 新增会话级 `revoked` 状态，`api.go` 区分控制台与 Agent `grant`；回归测试 `TestAutoAgentRevokeBlocksUntilConsoleGrant` 已验证修复前失败、修复后通过。）
- [x] 控制台显式重新授权后才恢复检查。列表刷新、无效检查项均不改变撤销状态。同步核对界面、[README](../README.md#L75-L87) 和 [Skill](../skills/ainet-gateway/SKILL.md) 的权限说明。（已同步更新 `src/App.vue`、`src/api.ts`、`README.md` 与 `skills/ainet-gateway/SKILL.md`。）

## P1 · 02 设备发现暂时失败后，人工接管状态丢失

**隔离测试已复现。** 在 `fixtureGateway()` 中设置 `autoAgent = true`，对已授权的 `rk3588` 执行 `manual`。让一次 `discover` 返回空列表和 `context.DeadlineExceeded`，调用 `refresh`，再恢复原设备列表。未执行“交还控制”，Agent 的 `disk` 检查已返回 `done`。

[gateway.go#L62-L90](../gateway.go#L62-L90) 清理消失设备的授权记录时一并丢失了 `Manual`。设备重新出现后，[自动授权逻辑](../gateway.go#L172-L185) 将其当成首次访问。

**验收**

- [x] 同一会话、同一设备身份在发现超时、列表短暂为空、恢复连接后，仍需用户交还控制才能重新接受 Agent 任务。覆盖 `run` 和 `grant` 两个入口。（已修复：`gateway.go` 新增会话级 `manualLocks` 并在发现失败后保留，控制台仅 `release` 可解除，`src/App.vue` 优先展示接管面板与“交还控制”；回归测试 `TestManualTakeoverSurvivesDiscoveryFailure` 已验证修复前失败、修复后通过。）
- [x] 断连时仍应停止相关任务。保留禁止自动执行的状态，不自动恢复旧连接或放宽网络身份校验。同名或复用 IP 的新设备不能继承旧设备授权。（已通过 `TestDisconnectStopsRunningTaskAndRejectsIdentityReuse`、`TestOfflineDeviceStopsRunningTask` 与 `TestDiscoveryFailureDiscardsAccess` 验证；节点留在列表但转为 `online=false` 时同样立即取消运行中任务。）

## P1 · 03 Mac 正式包缺少 Developer ID 签名与公证流程

**已检查发布包，首次启动待真机验证。** 与 GitHub 摘要一致的 `AI-Net-macOS-arm64.zip` 中，主程序为 ARM64 Mach-O，CodeDirectory 标志为 `0x20002`，其中 `adhoc=true`。[发布工作流](../.github/workflows/release.yml#L82-L125) 在 Ubuntu 上交叉编译并签署更新校验清单，未执行 Apple Developer ID 签名与公证。[打包脚本](../package_mac.go#L49-L70) 只写入程序、图标和 Info.plist。

按 [Apple 的应用打开规则](https://support.apple.com/en-us/102445)，从浏览器下载后首次打开可能被 Gatekeeper 拦截。尚未在 Mac 上观察到实际提示。

**验收**

- [x] 正式发布流程在具备 Developer ID 凭据的环境中完成签名、公证和验证，保留现有更新清单签名。缺少凭据时明确标明测试包性质。（已升级 `.github/workflows/release.yml` 与 `package_mac.go`：拆分 `build-core` / `package-macos` / `publish-release`，在 `macos-15` 上支持 Developer ID 签名、`notarytool` 公证、`stapler` 装订与 `codesign`/`spctl` 验证；无凭据时自动构建 `v0.2.0` 兼容测试包并在 Release 正文显式标注，且保留 Ed25519 `SHA256SUMS.txt.sig` 签名。）
- [ ] 在 Apple Silicon 真机上通过浏览器下载最终发布包，使用默认安全设置验证首次启动、关闭窗口后菜单栏常驻、重新打开和正常退出。记录系统版本及实际结果。（**待外部条件**：需先配置 Apple Developer ID / Notary 凭据发布最终签名包，并在 Apple Silicon 真机上实测。）

## P2 · 04 现有 Mac 更新器拒绝包含签名资源的应用包

**模拟包已复现。** 用 [macFixture](../mac_bundle_test.go#L11) 向有效测试包增加 `Contents/_CodeSignature/CodeResources` 后，`unpackMacBundle` 返回“Mac 应用包内容异常”。这是对归档结构的验证，尚未用正式签名包做端到端升级。

[mac_bundle.go#L29-L66](../mac_bundle.go#L29-L66) 只接受三个固定文件，且按固定 XML 文本检查版本。[替换后的清理逻辑](../mac_bundle.go#L94-L112) 也只处理原有文件。即使新版更新器已修好，用户已经安装的 v0.2.0 仍会使用旧规则解包。

**验收**

- [x] 明确 v0.2.0 用户的迁移方式，例如先发布旧格式兼容过渡版，或在发布说明中明确首次需手动安装。不能只验证新版升级到新版。（已明确双阶段方案并写入 `.github/workflows/release.yml` 发布说明：无 Developer ID 凭据时先发 `v0.2.0` 旧格式兼容过渡版将更新器升级到新版；启用正式签名包后，Release 说明明确提示仍停留在 `v0.2.0` 的用户通过过渡版或手动替换 `AI Net.app` 一次。）
- [ ] 使用最终签名包验证升级，保留签名资源，核实应用标识、版本和签名有效性。异常路径、缺失文件、版本不符时保留旧版。验证成功和失败两条路径的暂存文件清理。（**代码与模拟回归已完成，待最终签名包真机验证**：`mac_bundle.go` 已改用 XML 解析 `Info.plist`，支持 `Contents/_CodeSignature/*`、`Contents/CodeResources`、`ditto` 目录项并安全忽略有界 `__MACOSX/` 元数据目录，`release.yml` 已改用 `ditto --norsrc --keepParent` 并在 `macos-15` 任务中补跑原生 `go test -race` 与 `go vet`；`package_mac.go` 已改为精确解析 `CFBundleIdentifier` 且在替换与恢复双重失败时保留原应用备份目录；`mac_bundle_test.go` 纯模拟测试已与 `mac_verify_darwin_test.go` 原生 `codesign` 集成测试分离。仍需在配置 Developer ID 凭据后用最终签名包在 macOS 上做端到端升级复验。）

## P2 · 05 Linux 在线更新未确认新服务就绪，失败后不能自动恢复

**代码检查，未在 RM10 注入启动故障。** 菜单 7 通过 [console_linux.go#L183-L190](../console_linux.go#L183-L190) 调用在线更新，程序被[替换](../update.go#L396-L404)后直接执行重启。菜单 9 的[本地更新](../shortcut_linux.go#L173-L234) 会备份、等待新进程和版本确认，并在失败时恢复旧程序。两条路径对启动失败的处理不同。

**验收**

- [x] 在线与本地更新都在新服务就绪后才删除备份。在线更新应以目标发布版本为准，不能直接沿用旧菜单进程的 `appVersion`。（已将 `console_linux.go` 菜单 7 与 `shortcut_linux.go` 菜单 9 统一接入 `swapAndVerify` / `waitForVersion(avoidPID, wantVersion)`：运行态更新直接由可信终端菜单执行 Ed25519/SHA-256 校验与替换，新服务就绪并核验 `info.Latest` 后删备份，失败回滚重启后同步等待旧服务恢复就绪；停止态更新先精确提取 `-version` 版本号比对（防 `v0.2.1` 误匹配 `v0.2.10`），并将旧版保留在 `.ainet-rollback` 直至下次服务真正启动就绪（`main.go` `onReady` 或菜单 `startOrRestart` 确认后才清理，启动失败则自动回滚）；`serviceMode` 服务端无条件拒绝网页端 `apply-update` 与 `quit`，不再依赖任何客户端字段。）
- [x] 在隔离环境模拟重启失败、新进程立即退出、就绪超时和版本不符。失败后旧程序能重新响应，配置和节点身份保持不变。若恢复也失败，应报告备份位置及失败原因。（已在 WSL Linux 中通过 `TestOnlineUpdateVerificationAndRollback`、`TestLocalUpdateRollback`、`TestStoppedUpgradeVersionPrecisionAndStartupRollback`、`TestUpgradeRestoreFailureReportsBackupPath` 与 `TestServiceModeBlocksWebUpdateAndQuit` 全量验证通过。）

## P2 · 06 Linux 无控制终端时安装脚本未进入保存分支

**WSL 离线模拟下载已复现。** 带伪终端时安装向导可启动。无控制终端时，[install.sh#L60-L66](../install.sh#L60-L66) 的读写权限检查仍可能通过，但重定向打开 `/dev/tty` 报 `No such device or address`，退出码为 1，未留下已校验的程序。

**验收**

- [x] 根据实际能否打开控制终端选择分支。带终端时仍可通过管道启动交互菜单，无终端时保存已校验程序并打印路径。已有同名文件不得被静默覆盖。（已改用 `(exec 3<>/dev/tty) 2>/dev/null` 实际检测控制终端，无终端分支采用 `set -C` 原子防覆盖并在已有同名文件时改存 `mktemp` 唯一路径；已在 WSL 实测无控制终端、已有同名文件不覆盖及管道 + PTY 启动向导三组场景全部通过。）
- [x] [README 的快捷命令说明](../README.md#L41) 补充原 Bash 会话尚未包含 `~/.local/bin` 时的做法，与[安装菜单提示](../shortcut_linux.go#L131-L139) 一致。（已更新 `README.md` 第 41 行。）

## P3 · 07 本地测试目录混有不同版本的程序

**已核对本地文件和发布摘要。** 评审时，`bin/ainet.exe -version` 显示 `dev`，其构建记录为 `acafc34` 且有未提交修改。`bin/ainet-linux-arm64` 的构建记录为 `46f93ea`。两者的 SHA-256 都与 v0.2.0 正式发布清单不符。Mac ZIP 和 Linux AMD64 文件与发布摘要一致。此项仅涉及本地测试目录。

**验收**

- [x] 开发构建和正式发布包分目录保存。真机测试前对照同一发布版本的校验清单，并核对 [Skill 的 CLI 查找顺序](../skills/ainet-gateway/SKILL.md#L10-L15)，确认实际调用的文件。（已将本地 `bin/` 拆分为 `bin/dev/` 与 `bin/release/v0.2.0/`，后者 4 个产物全部通过 `v0.2.0` `SHA256SUMS.txt` 校验；已更新仓库与本机 Skill 的 CLI 查找顺序与 `-version` 核对说明。）

## 回归验证范围

基线已有测试通过了前端类型检查与构建、Windows Go 竞态测试、Linux x86-64 全量测试及 macOS ARM64 交叉编译和 `go vet`。01、02 的失败来自评审期间额外运行的隔离测试，未纳入仓库。建议先将对应场景补入回归测试，再验证修复前失败、修复后通过。

Mac mini 后续需求单独评估。登录后自启与无人登录时常驻需要分别验证，另有全局 `ainet` 命令、Skill 安装、睡眠唤醒和断网恢复、多设备独立终端窗口。这些属于后续规划，不计入本次七项问题。
