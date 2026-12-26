<div align="center">

<img src="public/favicon.svg" width="76" height="76" alt="AI Net Logo" />

# AI Net

**面向多设备与 AI Agent 的安全跨网桌面网关**

把分散在不同网络的电脑、开发板与服务器安全串起来：让 AI 只能在授权边界内做只读巡检，异常时由你一键接管 SSH 排障。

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

### ② 管理端授权与日常使用

- **自建 Headscale**：设备注册一次即可。管理员用 `headscale nodes list` 核对管理端 ID 后为其分配 `tag:ainet-manager`（如 `headscale nodes tag -i <管理端ID> -t tag:ainet-manager`，并在策略中放行所需端口）。管理端会自动列出可见的非管理节点，只读检查使用组网 TCP `17810`。
- **官方 Tailscale**：两端在线后，管理端点 **「+ 配对设备」** 生成 10 分钟有效的配对码，在设备端粘贴即可绑定（仅需组网内 TCP `17810` 互通）。
- **只读巡检**：在管理端选中设备点 **「授权只读检查」**，即可实时查看 P2P / DERP 路径与延迟，并并行检查系统信息、运行时间与磁盘用量。
- **人工接管 SSH**：设备端选择允许 SSH，需本机已有监听 `127.0.0.1:22` 的 SSH 服务并放行组网 TCP `17811`。管理端点 **「人工接管」→「打开 SSH 终端」**，核对主机指纹后登录；支持同时打开多台设备的独立终端窗口（拖动、缩放、最小化或一键并排平铺），切换选中设备不会中断已有会话。
- **一键更新**：点击顶栏版本号即可检查 GitHub 最新正式版，自动校验 Ed25519 签名与 SHA-256 后安全替换，重启生效。

---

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
