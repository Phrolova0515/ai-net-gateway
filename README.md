<div align="center">

<img src="public/favicon.svg" width="76" height="76" alt="AI Net Logo" />

# AI Net

**跨网络管理开发板、电脑与服务器的轻量级桌面网关**

内置组网 · 一次性配对 · 实时 P2P/DERP 延迟探测 · 安全只读检查 · 内置 SSH 终端 · 签名自动更新

[前往 Releases 下载最新版本](https://github.com/Phrolova0515/ai-net-gateway/releases/latest)

<br />

<img src="docs/console-dark.png" alt="AI Net 管理端控制台（深色模式）" width="960" />

</div>

---

## 下载与启动

从 [GitHub Releases](https://github.com/Phrolova0515/ai-net-gateway/releases/latest) 下载对应系统的程序。**同一平台仅需一个文件**，首次打开选择角色，随时可在右上角「切换模式」。

| 平台 | 文件 | 启动方式 |
| --- | --- | --- |
| **Windows x64** | `ainet.exe` | 直接双击运行（需系统 WebView2 运行时） |
| **macOS (Apple Silicon)** | `AI-Net-macOS-arm64.zip` | 解压后打开 `AI Net.app` |
| **Linux x86-64** | `ainet-linux-amd64` | `chmod +x ainet-linux-amd64 && ./ainet-linux-amd64 -mode device` |
| **Linux ARM64**（开发板） | `ainet-linux-arm64` | `chmod +x ainet-linux-arm64 && ./ainet-linux-arm64 -mode device` |

> 桌面端关闭窗口后会驻留在系统托盘 / 菜单栏后台运行；想离线预览界面，可在首页点击 **「先用模拟设备体验」**。

---

## 快速上手

```mermaid
flowchart LR
    A["1. 选择角色\n控制机选管理端\n被控机选设备端"] --> B["2. 完成组网\n登录同一 Tailscale\n或填写同一 Headscale"]
    B --> C["3. 一次性配对\n管理端生成配对码\n设备端粘贴确认"]
    C --> D["4. 开始使用\n只读状态检查\n或人工接管 SSH"]
```

### ① 选择角色并组网

打开程序选择 **管理端** 或 **设备端**，无需单独安装 Tailscale 客户端。如需使用自建 Headscale，在设置页展开「使用自建 Headscale」填入同一 `https://` 地址即可（Linux 端加参数 `-control https://你的地址`）。

<img src="docs/welcome.png" alt="AI Net 首次角色选择" width="880" />

### ② 配对与管理设备

1. 两端组网在线后，在管理端点击 **「+ 配对设备」** 生成 10 分钟内有效的一次性配对码。
2. 在设备端粘贴配对码完成绑定（仅需组网内 TCP `17810` 互通，无需公网端口映射）。
3. 选中设备点击 **「授权只读检查」**，即可实时查看 P2P 直连 / DERP 中继延迟，并并行执行系统信息、运行时间与磁盘用量检查。支持右上角一键切换浅色 / 深色外观。

<img src="docs/console-light.png" alt="AI Net 管理端控制台（浅色模式）" width="880" />

---

## 常用能力

### 人工接管与内置 SSH 终端
- 在设备端勾选 **允许 SSH**（Linux 加 `-ssh`，需设备已有监听 `127.0.0.1:22` 的 SSH 服务，并允许组网 TCP `17811`）。
- 在管理端点击 **「人工接管」→「打开 SSH 终端」**，核对主机指纹后即可交互登录；接管期间网关暂停自动派单，用完点 **「交还控制」**。

### 一键检查与自动更新
- 点击顶栏版本号入口即可检查 GitHub 最新正式版。
- 正式版发布包均附带 Ed25519 签名与 SHA-256 校验，点击 **「立即下载更新」** 自动验签替换，退出重启即可切换新版。

### 命令行与 Agent 调用

```bash
# 无窗口启动本机控制台，并开启独立的 Agent 访问令牌
ainet -headless -agents

# Agent 工具通过环境变量读取设备列表与执行只读检查（输出 JSON）
export AINET_AGENT_TOKEN="<启动时生成的令牌>"
ainet devices
ainet check <device-id> system   # 支持 system | uptime | disk
```

> Agent 令牌仅具备已授权设备的只读检查权限，不可触发授权、配对、更新或打开交互终端。配置与配对记录保存在用户配置目录的 `AI Net` 文件夹中，授权与最近 100 条任务记录仅留存在当前会话内存。
