<div align="center">

<img src="public/favicon.svg" width="76" height="76" alt="AI Net Logo" />

# AI Net

**面向多设备与 AI Agent 的安全跨网桌面网关**

把分散在不同网络的电脑、开发板与服务器安全串起来：让 AI 只能在授权边界内做只读巡检，异常时由你接管 SSH 或远程桌面排障。

<br />

<img src="docs/console-light.png" alt="AI Net 管理端控制台（示例设备）" width="960" />

</div>

---

## 解决什么问题？

当你手头同时有家里的电脑 / Mac mini、实验室的 RK3588 / Jetson / 树莓派开发板、以及机房服务器时，通常会遇到三个痛点：

| 痛点 | AI Net 的解决方式 |
| --- | --- |
| **设备分散在不同内网，没有公网 IP，配置内网穿透麻烦** | 内置加密组网（支持 Tailscale 与自建 Headscale），无需另装 VPN 客户端或映射公网端口，优先 P2P 直连并实时显示链路与延迟。 |
| **想让 AI Agent 协助操作远端设备，但不敢直接暴露 SSH 密钥或失控执行** | 充当受控安全网关：设备端默认就绪，由管理端统一按设备分配 **「只读」**（巡检/读文件）或 **「完整执行」**（远端命令、文件读写与端口透传），Agent 无法自行提权，所有操作全程记入审计日志。 |
| **发现异常需要人工排查时，担心自动任务继续并发干扰** | 一键 **「人工接管」** 立即暂停网关派单，直接在内置 SSH 终端核对主机指纹后登录排查；处理完点 **「交还控制」** 即可恢复。 |

---

## 下载与启动

### Linux（开发板 / 服务器一键安装）

使用日常普通用户直接运行（无需 `sudo`），脚本会自动识别 `x86-64` / `ARM64` 架构、校验 SHA-256 并直接进入交互安装向导，一路引导完成组网配置、开机自启服务与 `ainet` 快捷命令：

```bash
curl -fsSL https://raw.githubusercontent.com/Phrolova0515/ai-net-gateway/main/install.sh | bash
```

> 安装完成后在任意目录输入 `ainet` 即可打开管理菜单（查看登录状态、网络诊断、日志、更新或卸载）。若原 Bash 会话的 `PATH` 尚未包含 `~/.local/bin`，重新登录后生效，当前终端也可先执行一次 `export PATH="$PATH:$HOME/.local/bin"`（或直接运行 `~/.local/share/ai-net/ainet`）。无 systemd 的环境也可直接下载二进制前台运行，例如 `./ainet-linux-arm64 -mode device -control https://你的地址 -ssh`。

请等任务和 SSH 会话结束后再更新。在线更新选 7，本地升级请运行下载的新版程序并选 9。若提示旧服务不支持更新互斥，请在本机或独立管理通道中确认空闲后选 6 停止服务，再用新版程序选 9，最后选 5 启动。新程序首次启动未通过检查时，systemd 会恢复旧版。

### Windows / macOS 桌面端

前往 [GitHub Releases](https://github.com/Phrolova0515/ai-net-gateway/releases/latest) 下载对应安装包，**同一平台只需一个文件**，关闭窗口后自动常驻系统托盘 / 菜单栏：

| 平台 | 文件 | 启动方式 |
| --- | --- | --- |
| **Windows x64** | `ainet.exe` | 直接双击运行（需系统 WebView2 运行时） |
| **macOS (Apple Silicon)** | `AI-Net-macOS-arm64.zip` | 解压后打开 `AI Net.app`，可在顶栏「Mac 集成」一键开启登录自启、全局 `ainet` 命令与 Skill |
| **Linux x86-64 / ARM64** | `ainet-linux-amd64` / `ainet-linux-arm64` | 推荐使用上方一键脚本，或 `chmod +x` 后直接运行进入菜单 |

---

## 使用流程

<img src="docs/workflow.svg" alt="AI Net 四步上手流程" width="960" />

### ① 选择角色与组网

在控制电脑上选 **管理端**，在被控机器或开发板上选 **设备端**。两端加入同一网络。自建组网时，在桌面端展开「使用自建 Headscale」并填写完整的 `https://` 地址。

<img src="docs/welcome.png" alt="AI Net 首次角色选择" width="880" />

#### 批量部署时自动加入网络

新设备第一次运行前，可以让部署工具把注册信息通过标准输入交给 `ainet -enroll`。该命令只初始化设备端，成功后退出。用同一系统用户和配置目录正常启动 AI Net 即可上线。部署脚本可连续执行以下两步（Linux / macOS）。

```sh
ainet -enroll < /run/secrets/ainet-device.json && ainet -headless
```

Windows PowerShell 可用 `Get-Content -Raw .\device.json | .\ainet.exe -enroll`，成功后运行 `.\ainet.exe`。示例中的文件应由部署工具临时挂载，仅设备运行账户可读，用完移除。也可以直接从密钥管理工具通过管道传入 JSON。

**自建 Headscale** 可用以下格式，省略 `name` 时使用本机名。由管理员或部署系统为每台新设备签发短期、一次性的普通设备预授权密钥。已有 `tag:ainet-manager` 的管理端会按网络可见性发现它，无需额外配对。

```json
{"control":"https://headscale.example.org","name":"workstation-01","authKey":"<设备预授权密钥>"}
```

**官方 Tailscale** 请省略 `control`，同时提供管理端生成的十分钟一次性配对码。管理端需在线。若注册成功但配对失败，程序会保留设备身份并返回非零退出码，正常启动后可用新配对码补配。

```json
{"authKey":"<设备认证密钥>","pairCode":"<管理端组网IP/配对码>"}
```

自动入网不会覆盖既有配置，不保存注册密钥和配对码，不给设备分配管理标签，不开启 SSH、桌面或 Agent 完整执行。请勿把管理 API 密钥、管理端标签或可重复使用的长期凭证装进安装包。若控制服务器要求审批，仍需按其策略批准设备。注册和等待配对总计限时两分钟。

### ② 管理端授权与日常使用

- **自建 Headscale**：设备注册一次即可。管理员用 `headscale nodes list` 核对管理端 ID 后为其分配 `tag:ainet-manager`（如 `headscale nodes tag -i <管理端ID> -t tag:ainet-manager`，并在策略中放行所需端口）。管理端会自动列出可见的非管理节点，只读检查使用组网 TCP `17810`。
- **官方 Tailscale**：两端在线后，管理端点 **「+ 配对设备」** 生成 10 分钟有效的配对码，在设备端粘贴即可绑定（仅需组网内 TCP `17810` 互通）。
- **只读巡检**：在管理端选中设备点 **「授权只读检查」**，即可实时查看 P2P / DERP 路径与延迟，并并行检查系统信息、运行时间与磁盘用量。
- **人工接管 SSH**：设备端选择允许 SSH，需本机已有监听 `127.0.0.1:22` 的 SSH 服务并放行组网 TCP `17811`。管理端点 **「人工接管」→「打开 SSH 终端」**，核对主机指纹后登录；支持同时打开多台设备的独立终端窗口（拖动、缩放、最小化或一键并排平铺），切换选中设备不会中断已有会话。
- **一键更新**：点击顶栏版本号即可检查 GitHub 最新正式版，自动校验 Ed25519 签名与 SHA-256 后安全替换，重启生效。旧桌面预览版 `v0.4.0-desktop.1` 和 `v0.4.0-desktop.2` 缺少更新公钥，需从 [正式发布页](https://github.com/Phrolova0515/ai-net-gateway/releases/latest) 手动替换一次程序，保留原配置目录。若发布页缺少 `SHA256SUMS.txt.sig`，请等待签名补齐。

---

## 远程桌面（预览）

AI Net 负责组网、授权和转发，独立运行的 Sunshine 和 Moonlight 负责桌面画面及键鼠。两端都要使用带远程桌面功能的 AI Net。当前仅支持内置组网、单路会话和 Sunshine 默认端口。

1. **被控电脑**安装并启动 [Sunshine](https://github.com/SunshineStream/Sunshine/releases)，完成初始化，保留名为 `Desktop` 的桌面应用，允许键鼠输入。AI Net 选择「设备端」，勾选「允许已授权的管理端通过 Sunshine 查看桌面和控制键鼠」。已配置的设备可从「切换模式」重新选择设备端。命令行启动可在 `-mode device` 后加 `-desktop`。
2. **控制电脑**安装 [Moonlight Qt](https://github.com/moonlight-stream/moonlight-qt/releases)（参数按 v6.2.0 核对）。默认从标准安装位置和 PATH 查找，非标准安装可在启动 AI Net 前设置环境变量 `AINET_MOONLIGHT` 为可执行文件的绝对路径。
3. **连接**时，在 AI Net 选中设备，如尚未授权，先选择「授权只读」或「授权完整执行」，再点「首次配对」。到被控电脑本机的 [Sunshine 管理页](https://localhost:47990/) 输入 Moonlight 窗口显示的 PIN。配对完成后关闭配对窗口，点击「连接桌面」。若已配对，直接连接。
4. **结束**时关闭 Moonlight 或从任一端断开桌面通道。Agent 命令、文件操作和端口转发可与桌面并行，断开桌面不影响任务。仅在需要暂停 Agent 时点击「人工接管」，点击「交还控制」恢复 Agent，桌面保持连接。撤销设备授权会同时断开桌面和任务。若想长期关闭此功能，请在被控端取消勾选。解除 AI Net 配对不会清除 Sunshine 自己保存的客户端，请按需在 Sunshine 中移除。Agent 令牌不能启动、配对或结束桌面。

**从设备端连接管理端**　双方升级后，在管理端「切换模式」里重新选择管理端，勾选「允许指定设备控制本机桌面」，启动 Sunshine，再在设备详情里允许指定设备连接。一次只允许一台，撤回授权或重启管理端后失效。在设备端勾选「允许从本机连接管理端桌面」（命令行 `-desktop-control`），从设备面板选择目标管理端，按上述步骤用 Moonlight 配对、连接。两个方向各自配对，同一时间只能有一个桌面会话，设备端无法通过该功能发起 Agent 任务。

**排查连接**　被控端须同时开启 AI Net 桌面开关（命令行 `-desktop`）并运行 Sunshine。Windows 便携版 Sunshine 关闭控制台会停止服务，建议用托盘方式运行。双方都开启被控时，Sunshine 请使用 IPv4 回环地址 `127.0.0.1`，AI Net 为本机 Moonlight 使用 IPv6 回环地址 `::1`，避免占用相同端口。

组网策略需允许控制端到被控端的 **TCP 和 UDP 17812**，无需映射公网端口。控制端仅在会话期间监听本机回环地址 的 GameStream 端口（TCP 47984、47989、48010，UDP 47998、47999、48000、48002、48010）。桥接不转发 Sunshine 管理页。Sunshine 自身的局域网访问由其配置和本机防火墙控制。

### 画质调节

- **原生 1:1**　两端升级至 `v0.5.1` 或以上后，在分辨率中选「原生 1:1 · 主屏」。连接时，AI Net 在已授权的桌面通道内核对两端主屏的像素尺寸。尺寸相同时，按该分辨率请求 60 FPS 串流，Moonlight 使用无边框全屏。AI Net 不更改系统显示设置。请让 Sunshine 捕获主屏，并在本机主屏上显示 Moonlight。切换屏幕、更改分辨率或使用系统缩放都可能影响像素映射，调整后请重新连接。
- **固定分辨率**　主屏尺寸不同、对端较旧或系统无法检测屏幕时，可以选择 1080p 或 1440p，画面可能缩放。Linux 自动检测依赖 X11 和 `xrandr`，Wayland 请使用固定分辨率。
- **4:4:4 文字增强**　默认请求 4:4:4。在旧版中已保存的设备首次升级时也会开启，原分辨率、码率和编码选择会保留。若解码负载过高，可以取消勾选后连接，后续将记住该选择。实际色度格式取决于两端支持和协商结果。
- **自动码率**　默认开启，连接时按 5 次 UDP 往返探测、分辨率和已知的中继路径选档。1080p 最高 60 Mbps，更高分辨率最高 90 Mbps，已知中继最高 20 Mbps，始终受滑块限制。探测不能测出可用带宽。出现持续波动后，应用会在内存中为最近出现问题的设备保留 10 分钟的降档建议，下次自动连接时使用。串流中不自动断开或重连，避免打断拖拽或组合键。关闭自动后可固定 10–500 Mbps。
- **实时统计**　双方使用 v0.5.2 后，连接端每秒采样一次桥接 UDP 往返延迟、视频接收速率和累计视频丢包。丢包仅统计桥接中缺失的视频数据报，允许 64 个包的乱序窗口，不能直接换算为画面丢帧。旧端无法提供的指标显示为横线。勾选「显示 Moonlight 性能统计」可查看解码和渲染表现。
- **低延迟显示**　默认关闭垂直同步和帧节奏控制，若出现画面撕裂可取消勾选后重连。原有分辨率、4:4:4 和编码选项保留。

### 键鼠准确性

- 保留 Moonlight 绝对坐标模式，AI Net 不解码或重放键鼠事件。请让 Sunshine 捕获主屏。串流中按 `Ctrl + Alt + Shift + C` 切换 Moonlight 本地光标，若画面内同时有远端光标，可再按一次关闭。Mac 上 Alt 对应 Option。
- 系统快捷键默认沿用 Moonlight 设置，可选择仅在全屏捕获或保留在本机。按 `Ctrl + Alt + Shift + K` 切换捕获。部分系统快捷键受操作系统限制。两端键盘布局、输入法和按键映射会影响最终输入。
- 串流中，在**被控端** AI Net 的远程桌面区域点「键鼠自检」。点击四角、拖放到中心，试滚轮和 Ctrl、Shift、方向键按下及释放。测试区仅在本地显示指定按键状态，无需输入文字。建议先松开按键和鼠标，再用 Moonlight 正常退出。异常断网时无法保证最后一条抬键事件送达。

**如何核对 60 FPS**　Moonlight 的 60 FPS 是请求值。Sunshine v2026.914.233613 默认把最低帧率设为请求值的一半，桌面变化较少时可能只发送约 30 帧。需要测持续输出时，可在 Sunshine 的配置中临时设置 `minimum_fps_target = 60`，重启 Sunshine 后用 Moonlight 的性能统计查看接收和渲染帧率。提高最低帧率会增加资源消耗，也不会让静态桌面产生新的画面细节。

## 接入 AI Agent（可选）

AI Net 启动时默认会在当前用户的私有配置中生成独立的 Agent 会话令牌，本地 Agent 或终端直接执行 `ainet` CLI 即可通过内置加密通道操作远端设备（无需系统级 Tailscale 或 SSH 密钥）：

```bash
ainet token                                      # 输出当前会话的 Agent 令牌
ainet devices                                    # 列出当前可见设备及在线/延迟/权限状态（JSON）
ainet check <id> system|uptime|disk              # 执行内置只读状态检查
ainet ls <id> [路径]                             # 浏览远端目录（只读权限可用）
ainet read <id> <路径>                           # 读取远端文件（只读权限可用）
ainet exec <id> [--cwd 目录] -- <命令...>        # 跨 Windows/Linux 执行远端命令（需管理端开启「完整执行」）
ainet write <id> <路径> [--mkdir]                # 原子写入远端文件（需「完整执行」）
ainet cp <源> <目标>                             # 双向文件传输，如 ainet cp local.txt 7:E:\work\a.txt
ainet proxy <id> <远端端口>                      # 端口透传（可配合 ssh -o ProxyCommand="ainet proxy 7 22"）
ainet forward <id> <本地端口>:<远端端口>         # 本机回环端口转发（127.0.0.1）
```

仓库内置了配套 Agent Skill：[skills/ainet-gateway/SKILL.md](skills/ainet-gateway/SKILL.md)，可通过 `ainet install-skill`（或在 macOS 顶栏「Mac 集成」面板）一键安装到 `~/.agents/skills/ainet-gateway/`，之后可直接用自然语言让 Agent 巡检、执行命令、读写文件或建立端口转发。

> 权限由管理端统一控制：Agent 默认仅能使用只读能力，无法自行升级为 **「完整执行」**、修改配对或触发更新；一旦管理端点击 **「人工接管」**、**「撤销授权」** 或降级为 **「只读」**，该设备上所有运行中的远端命令与端口隧道会立即中止，直到控制台显式恢复。所有配对记录保存在用户配置目录的 `AI Net` 文件夹中，授权状态与最近 100 条任务记录仅存于当前会话内存。

---

## 许可证

本项目采用 **MIT-NC（MIT No-Claude 许可）**，详见 [LICENSE](LICENSE)。遵循 MIT 条款自由使用，但明确排除 Anthropic 与 Claude 相关模型及工具使用本项目代码。
