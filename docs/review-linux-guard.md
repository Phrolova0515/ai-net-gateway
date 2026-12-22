# AI Net Linux 更新守护与互斥机制评审记录

交接给 Astra。评审对象为基于 `dc50da9` 之上的未提交工作区改动（`guard_linux.go`、`rollback_linux.go`、`work_gate.go`、`systemd_linux_test.go` 及配套改动）。

## 2026-12-22 · v0.2.1-rc.2 修复日志

本轮修复基于 `dc50da9` 的本地工作区。下方保留 Neon 的原始评审描述与建议，验收状态已按本轮测试更新。

| 项目 | 改动与验证 |
| --- | --- |
| 01 守护程序 | [启动确认](../guard_linux.go#L103)后清理回滚记录，再用硬链接原子替换守护程序。[回归测试](../guard_linux_test.go#L156)验证成功后共享 inode，失败时保留原守护程序。 |
| 02 更新前检查 | [菜单预检](../console_linux.go#L191)覆盖旧服务、管理任务和设备端 SSH 转发。[测试](../guard_linux_test.go#L311)中菜单 7、9 均在确认前返回，发布服务器收到 0 次请求。下载完成后再次持锁检查，下载期间新增的任务也能阻止替换。 |
| 03 SSH 互斥 | [转发流程](../terminal.go#L68)先确认对端身份和授权。[模拟连接](../terminal_test.go#L22)验证未授权连接不创建锁文件，已授权连接从拨号前到断开期间阻止更新。 |
| 04 启动与恢复 | [启动前检查](../guard_linux.go#L163)和[恢复前检查](../rollback_linux.go#L114)均核对程序摘要。[测试](../guard_linux_test.go#L261)确认手工替换的程序和原备份都保留。替换前、恢复途中中断的残留记录可直接清理。 |

就绪等待上限从 12 秒延长到 30 秒。[WSL 临时 systemd 服务](../systemd_linux_test.go#L45)延迟 13 秒响应后正常启动，重启次数为 0。异常退出、提前正常退出、版本不符时均恢复旧程序并自动重启 1 次，运行中升级失败后也确认了旧服务重新响应。

前端类型检查和构建、Windows 竞态测试、WSL Linux 全量测试、三平台 `go vet` 及 macOS ARM64 交叉编译均通过。QEMU 下通过 10 项 Linux ARM64 专项测试。RM10 的断电重启、联网和 SSH 重连仍待[实机验收](review-v0.2.0.md#L63)。

本地测试包为 `bin/dev/v0.2.1-rc.2/ainet-linux-arm64`，未发布。SHA-256 为 `dea62406218c478f61cd6087f90b2362334c3b7a7e900da30ecd8f6cf44b630e`。

## 初审结论

整体架构方向成立且质量较高：通过 `ai-net.service.d/ainet-guard.conf`（`ExecStartPre` / `ExecStartPost` / `ExecStopPost` + 独立 `ainet.guard`）补齐了无人值守重启的自动恢复闭环，并通过 `update.lock` 解决了下载期间新建任务/SSH 会话与服务重启之间的跨进程竞态。初审时 Windows `go test -race`、WSL Linux 48 项全量测试及 `darwin/arm64` `go vet` 均已通过。

以下四项为修复前的评审记录，原行号对应初审工作区。

---

## P1 · 01 `ainet.guard` 在后续升级中永不更新

- **涉及位置**：[guard_linux.go#L23-L99](../guard_linux.go#L23-L99)、[guard_linux.go#L167](../guard_linux.go#L167)、[shortcut_linux.go#L245-L248](../shortcut_linux.go#L245-L248)
- **问题描述**：
  1. 首次安装通过 `os.Link(s.exe, guard)` 创建 `ainet.guard`，后续每次升级用新文件替换 `s.exe` 后，`guardInstalled()` 仅检查 `ainet.guard` 存在且具备可执行权限，从未同步刷新 `ainet.guard`。
  2. 导致两个后果：
     - **永久版本漂移**：所有从 `v0.2.1` 升级至未来 `v0.3.x` / `v0.4.x` 的节点，其 `systemd` 钩子将永远停留在初始 `v0.2.1` 的 `ainet.guard` 二进制上，后续对 `guard` 协议、`instance.json` 或恢复逻辑的任何修复都不会生效。
     - **永久双份磁盘占用**：首次升级后硬链接断开，嵌入式开发板上长期多占用一份完整 Go 二进制（约 24 MB）。
- **修改建议**：
  - 在新版本通过就绪验证、清理 `.ainet-rollback` 之后（确认无待回滚记录时），通过同目录临时硬链接 + 原子 `os.Rename(tmpGuard, s.exe+".guard")` 将 `ainet.guard` 同步到已确认正常的 `s.exe`（仅在 `!os.SameFile(exe, guard)` 时刷新）。
  - 注意不要在待回滚状态未清理前覆盖 `ainet.guard`，以免尚未确认的新程序反过来影响正在负责恢复的守护程序。
- **验收**：
  - [x] 新版本启动校验通过并清理回滚记录后，`ainet.guard` 与已确认的 `ainet` 同步为同一版本（且硬链接共享 inode）。
  - [x] 更新失败触发回滚期间，`ainet.guard` 不会被未验证的新二进制覆盖。
  - [x] 补充单元测试覆盖“升级成功刷新 `ainet.guard`”与“升级失败保持原 `ainet.guard`”。

---

## P2 · 02 菜单 7 / 菜单 9 未前置检查 `UpdateGuard`，下载或复制完成后才报错

- **涉及位置**：[console_linux.go#L188-L197](../console_linux.go#L188-L197)、[shortcut_linux.go#L154-L160](../shortcut_linux.go#L154-L160)、[shortcut_linux.go#L317-L319](../shortcut_linux.go#L317-L319)
- **问题描述**：
  - `console_linux.go` 在提示 `[1]` 前已经获取了 `d` 并前置检查了 `d.Busy`，但未前置检查 `!d.UpdateGuard`。
  - 面对正在运行的旧版 `v0.2.0` 服务，菜单 7 会先让用户确认并完整下载 24 MB 安装包（耗时数分钟），落地后才在 `swapAndVerify` 中因 `!d.UpdateGuard` 失败拒绝；菜单 9 同样会先复制一份完整程序到 `.stage-*/next` 才报错。
- **修改建议**：
  - 在 `console_linux.go` 的 `if d.Busy` 旁同步前置校验 `if !d.UpdateGuard`，直接提示用户停服后本地升级，避免无效下载。
  - 菜单 9（`localUpdate`）在运行态提示确认前同样前置校验 `d.Busy` 与 `d.UpdateGuard`。
- **验收**：
  - [x] 运行旧版服务（`UpdateGuard == false`）时，菜单 7 在发起安装包下载前即报错退出，不触发网络下载。
  - [x] 补充单元测试确认 `UpdateGuard == false` 时不请求下载安装包。

---

## P2 · 03 `forwardSSH` 在对端鉴权之前占用 `update.lock`

- **涉及位置**：[terminal.go#L61-L74](../terminal.go#L61-L74)（对比 [network.go#L484-L494](../network.go#L484-L494)）
- **问题描述**：
  - `network.go` 的 `peerRequest` 在 `identify` 与 `l.allowed` 通过之后才调用 `l.gate.enter()`；而 `terminal.go` 的 `forwardSSH` 把 `l.gate.enter()` 放在了 `identify`（最长 5 秒超时）与 `l.allowed` 之前。
  - 同一组网内未授权对端持续连接 `17811` 端口即可在鉴权阶段占用 `update.lock` 共享锁，阻塞正常更新。
- **修改建议**：
  - 将 `l.gate.enter()` 移至 `if err != nil || !l.allowed(l.ctx, d) { return }` 之后、`net.DialTimeout("tcp", "127.0.0.1:22", ...)` 之前，与 `peerRequest` 保持一致。
- **验收**：
  - [x] 未授权连接访问 `17811` 端口时不会获取 `update.lock`。
  - [x] 已授权 SSH 转发连接在建立前获取并在退出时释放 `update.lock`，期间独占更新锁被正确拒绝。

---

## P2 · 04 `-guard-arm` 异常路径会覆盖手工替换的二进制，且 `-guard-check` 12 秒超时对冷启动偏紧

- **涉及位置**：[guard_linux.go#L122-L155](../guard_linux.go#L122-L155)、[shortcut_linux.go#L178](../shortcut_linux.go#L178)
- **问题描述**：
  1. `-guard-arm` 在调用 `hasPendingRollback(s.exe)` 之前先将 `rec.Invocation = id` 写入 `update.json`。若管理员在存在待确认回滚目录时手工替换了 `s.exe`（哈希既非 `rec.After` 也非 `rec.Before`），`-guard-arm` 返回错误后，`systemd` 会紧接着执行 `-guard-recover`，因 `rec.Invocation == id` 成立而用 `previous` 静默覆盖掉管理员刚放置的文件。
  2. 对于 `before-swap` 中断场景（`s.exe` 仍是 `rec.Before` 且 `previous` 仍在），`-guard-arm` 无需失败绕经 `-guard-recover` 和 10 秒 `RestartSec`，可直接安全清理残留 `.ainet-rollback` 并放行本次启动。
  3. `-guard-check` 复用 `upgradeWaitTimeout = 12s`。在冷启动或慢速闪存的 ARM 开发板上，`tsnet` 启动在写 `instance.json` 之前，12 秒可能偏紧并造成健康新版本误回滚；调宽启动就绪上限（例如 25–30 秒）不影响进程异常退出或版本不符时的立即失败检测。
- **修改建议**：
  - `-guard-arm` 先校验状态：
    - 若 `s.exe` 匹配 `rec.Before`（无论 `previous` 是已被删除还是仍是同 inode 残留），直接安全清理 `.ainet-rollback` 后返回 `nil` 放行启动；
    - 若 `s.exe` 既不匹配 `rec.After` 也不匹配 `rec.Before`（外部篡改或手工覆盖），不写入 `rec.Invocation`，直接返回错误并保留现状，避免 `-guard-recover` 误覆盖；
    - 仅当 `hasPendingRollback(s.exe)` 成立时才写入 `rec.Invocation = id` 武装本次启动监控。
  - 将 `-guard-check` 的就绪等待上限适当放宽（如 25–30 秒，仍保持短轮询间隔以便崩溃或版本不符时秒级失败）。
- **验收**：
  - [x] 模拟手工替换 `s.exe`（哈希既非 `Before` 也非 `After`）时，`-guard-arm` 报错且 `-guard-recover` 不会用 `previous` 覆盖手工文件。
  - [x] `before-swap` 与 `during-restore` 场景下 `-guard-arm` 直接清理残留目录并放行启动，不浪费一次 10 秒失败重启。
  - [x] 补充对应单元测试至 `guard_linux_test.go`。
