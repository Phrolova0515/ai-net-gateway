<div align="center">

<img src="public/favicon.svg" width="76" height="76" alt="AI Net Logo" />

# AI Net

**面向多设备与 AI Agent 的安全跨网桌面网关**

把分散在不同网络的电脑、开发板与服务器安全串起来：让 AI 只能在授权边界内做只读巡检，异常时由你一键接管 SSH 排障。

<br />

<img src="docs/console-light.png" alt="AI Net 管理端控制台" width="960" />

</div>

---

## 解决什么问题？

当你手头同时有家里的电脑 / Mac mini、实验室的 RK3588 / Jetson / 树莓派开发板、以及机房服务器时，通常会遇到三个痛点：

| 痛点 | AI Net 的解决方式 |
| --- | --- |
| **设备分散在不同内网，没有公网 IP，配置内网穿透麻烦** | 内置加密组网（支持 Tailscale 与自建 Headscale），无需另装 VPN 客户端或映射公网端口，优先 P2P 直连并实时显示链路与延迟。 |
| **想让 AI Agent 协助巡检设备，但不敢把 SSH 密钥和执行权限交给 AI** | 充当安全网关：设备默认锁定，必须由你配对并按会话授权；Agent 仅持有受限的只读令牌，只能查询白名单状态，拿不到 SSH 凭证也不能执行任意命令。 |
| **发现异常需要人工排查时，担心自动任务继续并发干扰** | 一键 **「人工接管」** 立即暂停网关派单，直接在内置 SSH 终端核对主机指纹后登录排查；处理完点 **「交还控制」** 即可恢复。 |

---

## 下载与启动

前往 [GitHub Releases](https://github.com/Phrolova0515/ai-net-gateway/releases/latest) 下载对应系统的程序。**同一平台只需一个文件**，首次打开选择角色，随时可在右上角「切换模式」。

| 平台 | 文件 | 启动方式 |
| --- | --- | --- |
| **Windows x64** | `ainet.exe` | 直接双击运行（需系统 WebView2 运行时） |
| **macOS (Apple Silicon)** | `AI-Net-macOS-arm64.zip` | 解压后打开 `AI Net.app` |
| **Linux x86-64** | `ainet-linux-amd64` | `chmod +x ainet-linux-amd64 && ./ainet-linux-amd64 -mode device` |
| **Linux ARM64**（开发板） | `ainet-linux-arm64` | `chmod +x ainet-linux-arm64 && ./ainet-linux-arm64 -mode device` |

> 桌面端关闭窗口后会常驻系统托盘 / 菜单栏后台运行；想先离线体验界面，可在首页点击 **「先用模拟设备体验」**。

---

## 使用流程

<img src="docs/workflow.svg" alt="AI Net 四步上手流程" width="960" />

### ① 选择角色与组网

在控制电脑上选 **管理端**，在被控机器或开发板上选 **设备端**，按提示登录同一 Tailscale 网络。如需使用自建 Headscale，展开「使用自建 Headscale」填入同一 `https://` 地址即可（Linux 启动参数加 `-control https://你的地址`）。

<img src="docs/welcome.png" alt="AI Net 首次角色选择" width="880" />

### ② 配对、授权与日常使用

- **一次性配对**：两端在线后，管理端点 **「+ 配对设备」** 生成 10 分钟有效的配对码，在设备端粘贴即可绑定（仅需组网内 TCP `17810` 互通）。
- **只读巡检**：在管理端选中设备点 **「授权只读检查」**，即可实时查看 P2P / DERP 路径与延迟，并并行检查系统信息、运行时间与磁盘用量。
- **人工接管 SSH**：设备端勾选允许 SSH（Linux 加 `-ssh`，需本机已有监听 `127.0.0.1:22` 的 SSH 服务并放行组网 TCP `17811`）；管理端点 **「人工接管」→「打开 SSH 终端」**，核对主机指纹后登录。
- **一键更新**：点击顶栏版本号即可检查 GitHub 最新正式版，自动校验 Ed25519 签名与 SHA-256 后安全替换，重启生效。

---

## 接入 AI Agent（可选）

使用 `-agents` 启动本机控制台会生成独立的只读 Agent 令牌，供本地脚本或 AI 工具调用（返回 JSON）：

```bash
# 无窗口运行控制台并生成 Agent 令牌
ainet -headless -agents

# 在可信工具中通过环境变量调用
export AINET_AGENT_TOKEN="<启动时输出的令牌>"
ainet devices                    # 列出当前已授权且未被人工接管的设备
ainet check <device-id> system   # 支持 system | uptime | disk
```

> Agent 令牌无权授权设备、修改配对、触发更新或打开 SSH 终端。所有配对记录保存在用户配置目录的 `AI Net` 文件夹中，授权状态与最近 100 条任务记录仅存于当前会话内存。

---

## 许可证

本项目采用 **MIT-NC（MIT No-Claude 许可）**，详见 [LICENSE](LICENSE)。遵循 MIT 条款自由使用，但明确排除 Anthropic 与 Claude 相关模型及工具使用本项目代码。
