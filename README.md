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
| **想让 AI Agent 协助巡检设备，但不敢把 SSH 密钥和执行权限交给 AI** | 充当安全网关：设备默认锁定，需通过管理端身份验证并按会话授权；Agent 仅持有受限的只读令牌，只能查询白名单状态，拿不到 SSH 凭证也不能执行任意命令。 |
| **发现异常需要人工排查时，担心自动任务继续并发干扰** | 一键 **「人工接管」** 立即暂停网关派单，直接在内置 SSH 终端核对主机指纹后登录排查；处理完点 **「交还控制」** 即可恢复。 |

---

## 下载与启动

前往 [GitHub Releases](https://github.com/Phrolova0515/ai-net-gateway/releases/latest) 下载对应平台的程序。Linux 交互菜单和常驻服务从 v0.1.2 候选版开始提供，v0.1.1 仍需前台运行。

| 平台 | 文件 | 启动方式 |
| --- | --- | --- |
| **Windows x64** | `ainet.exe` | 直接双击运行（需系统 WebView2 运行时） |
| **macOS (Apple Silicon)** | `AI-Net-macOS-arm64.zip` | 解压后打开 `AI Net.app` |
| **Linux x86-64** | `ainet-linux-amd64` | `chmod +x ainet-linux-amd64 && ./ainet-linux-amd64` |
| **Linux ARM64**（开发板） | `ainet-linux-arm64` | `chmod +x ainet-linux-arm64 && ./ainet-linux-arm64` |

桌面端关闭窗口后仍在系统托盘或菜单栏运行。Linux 使用 SSH 或本地交互终端，无参数启动进入数字菜单。

### Linux 上电自动运行

1. 使用原来运行 AI Net 的普通账号登录。若旧版仍在前台运行，先按 `Ctrl+C` 停止它。不要用 `sudo` 运行整个程序，以免切换到另一个账号的身份和配对记录。
2. 选 `1` 安装设备端，再选 `1` 使用自建 Headscale，输入与管理端相同的地址，例如 `192.0.2.1:8443`。省略协议会补上 `https://`。使用官方网络时选 `2`。
3. 确认设备名和 SSH 开关，选 `1` 保存并启动。安装需要 systemd 用户服务和 `loginctl`，会为当前账号启用 [Linger](https://man7.org/linux/man-pages/man1/loginctl.1.html)，使服务在开机时启动并在注销后继续运行。
4. 按提示扫码或打开登录链接，完成注册后按回车刷新。自建 Headscale 到这里就已完成设备端设置，官方 Tailscale 还需输入管理端配对码。选 `0` 退出菜单，关闭终端后服务继续运行。断网启动时可先退出，联网后通过 `1` 继续未完成的注册或配对。

从 v0.1.2-rc.2 起，用原账号在任意目录输入 `ainet` 即可打开菜单，不会重启服务。安装会创建 `~/.local/bin/ainet`，必要时给 `~/.bashrc` 和 Bash 登录配置添加 PATH。若当前终端找不到命令，重新登录或执行一次 `export PATH="$PATH:$HOME/.local/bin"`。若已有同名命令，仍可用 `~/.local/share/ai-net/ainet`。

已安装 rc.1 的用户请运行可信的新版文件，选 `9` 再选 `1`。这会保留原配置和组网身份，更新程序并重启正在运行的服务。程序相同时只安装快捷命令。自建网络升级后使用下方的管理端标签，原配对记录不再授予访问权限。

`2` 修改配置，`3` 检查控制服务器证书和本机 SSH，`4` 查看日志，`5` 启动或重启，`6` 停止到下次启动，`7` 检查更新，`8` 卸载。卸载会移除快捷命令和未修改的 PATH 配置块，保留配置、配对和账号级 Linger，避免影响其他用户服务。

使用脚本或没有 systemd 的系统仍可前台运行，例如 `./ainet-linux-arm64 -mode device -name rm10 -control https://192.0.2.1:8443 -ssh`。这种方式不会安装服务。

---

## 使用流程

<img src="docs/workflow.svg" alt="AI Net 四步上手流程" width="960" />

### ① 选择角色与组网

在控制电脑上选 **管理端**，在被控机器或开发板上选 **设备端**。两端加入同一网络。自建组网时，在桌面端展开「使用自建 Headscale」并填写完整的 `https://` 地址。

<img src="docs/welcome.png" alt="AI Net 首次角色选择" width="880" />

### ② 管理端授权与日常使用

- **自建 Headscale**：两端都使用 rc.2 或更新版本。设备注册一次即可。管理员用 `headscale nodes list` 核对每台管理端的 ID，再按 [Headscale 标签说明](https://headscale.net/stable/ref/tags/) 为管理端分配 `tag:ainet-manager`。例如为原先无标签的管理端执行 `headscale nodes tag -i <管理端ID> -t tag:ainet-manager`。这会改变节点归属，已有标签需一并列出。仅允许可信管理员分配此标签，并在网络策略中放行所需的组网端口。管理端列出可见的非管理节点，组网在线不代表已运行 AI Net。只读检查使用 TCP `17810`。
- **官方 Tailscale**：两端在线后，管理端点 **「+ 配对设备」** 生成 10 分钟有效的配对码，在设备端粘贴即可绑定（仅需组网内 TCP `17810` 互通）。
- **只读巡检**：在管理端选中设备点 **「授权只读检查」**，即可实时查看 P2P / DERP 路径与延迟，并并行检查系统信息、运行时间与磁盘用量。
- **人工接管 SSH**：设备端选择允许 SSH，需本机已有监听 `127.0.0.1:22` 的 SSH 服务并放行组网 TCP `17811`。管理端点 **「人工接管」→「打开 SSH 终端」**，核对主机指纹后登录。
- **一键更新**：点击顶栏版本号即可检查 GitHub 最新正式版，自动校验 Ed25519 签名与 SHA-256 后安全替换，重启生效。

---

## 接入 AI Agent（可选）

AI Net 启动时默认会在当前用户的私有配置中生成独立的只读 Agent 会话令牌，本地 Agent 或终端直接执行 CLI 即可自动读取并访问（也可传 `-agents` 在终端打印令牌）：

```bash
ainet token                      # 输出当前会话的 Agent 令牌
ainet devices                    # 列出当前可见设备及在线/延迟状态（JSON）
ainet check <device-id> system   # 执行只读检查，支持 system | uptime | disk
```

仓库内置了配套 Agent Skill：[skills/ainet-gateway/SKILL.md](skills/ainet-gateway/SKILL.md)。安装后可直接用自然语言让 Agent 列出设备并检查指定机器状态。

> Agent 令牌仅支持白名单只读检查，无法修改配对、触发更新或打开 SSH 终端；管理端点击 **「人工接管」** 后会立即禁止 Agent 访问该设备。所有配对记录保存在用户配置目录的 `AI Net` 文件夹中，授权状态与最近 100 条任务记录仅存于当前会话内存。

---

## 许可证

本项目采用 **MIT-NC（MIT No-Claude 许可）**，详见 [LICENSE](LICENSE)。遵循 MIT 条款自由使用，但明确排除 Anthropic 与 Claude 相关模型及工具使用本项目代码。
