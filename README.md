# AI Net

AI Net 是一个跨网络管理开发板、电脑和服务器的桌面网关。

同一平台使用同一个程序。首次打开选择管理端或设备端，以后可用“切换模式”重新选择。想离线看看界面，可以先选“先用模拟设备体验”。

| 系统 | 打开方式 |
| --- | --- |
| Windows x64 | 双击 `bin\ainet.exe`。需要系统 WebView2 运行时 |
| Apple Silicon | 解压 `bin/AI-Net-macOS-arm64.zip`，打开 AI Net.app。构建包未经 Apple 公证，尚未实机验证 |
| Linux ARM64 | 开发板运行 `chmod +x ainet-linux-arm64`，然后运行 `./ainet-linux-arm64 -mode device` |
| Linux x86-64 | 主机运行 `chmod +x ainet-linux-amd64`，然后运行 `./ainet-linux-amd64 -mode device` |

桌面窗口关闭后可从 Windows 托盘或 macOS 菜单栏重新打开或退出。再次启动会唤起当前实例。Linux 使用终端模式，进程需要保持运行。本版没有改动系统开机启动项。

## 首次连接

1. 在控制电脑上选“管理端”，在获准接入的机器上选“设备端”。各端使用内置的 Tailscale 组网，按提示登录同一个网络，无需安装单独的 Tailscale 客户端。公司主机需符合公司的接入规定。
2. 如使用自建 Headscale，两端都填同一 HTTPS 协调地址。Linux 启动时加 `-control https://你的服务器地址`。无图形界面的主机会在终端打印组网认证网址，可以在另一台电脑的浏览器完成认证。
3. 在管理端点“配对设备”，把十分钟内有效的一次性配对码输入设备端。双方应允许组网内的 TCP 17810 通信。无需在公网映射端口。
4. 管理端选择设备，授权本次会话后即可检查系统信息、运行时间和磁盘用量。不同设备可以并行。解除配对时两端分别移除记录。设备身份或虚拟 IP 变化时需要重新配对。

设备列表显示最近一次组网探测的路径和往返延迟，包括 P2P 直连、DERP 中继和节点中继。控制台可见时约每 30 秒测量一次，也可以点击“刷新”。探测使用 Tailscale DISCO，耗时与 SSH 命令执行时间无关。探测超时的设备仍可能在线。演示模式使用模拟数据。

设备端也会测量到已配对管理端的路径和往返延迟，单独显示管理端的在线状态。允许 SSH 后，可点击“检测本机 SSH”检查 `127.0.0.1:22` 是否返回 SSH 服务标识。检测不提交登录凭据，结果仅代表检测时的本机服务状态。

## SSH 与人工接管

需要交互终端时，在设备端勾选允许 SSH，Linux 在启动参数中加 `-ssh`。设备需已有监听 `127.0.0.1:22` 的 SSH 服务，网络策略需允许管理端访问设备的组网 TCP 17811。AI Net 不会开启系统 SSH 服务或修改防火墙。

管理端点击“人工接管”后打开终端，输入远端 SSH 账号，通过可信渠道核对显示的主机指纹后再输入密码。额外的 SSH 交互认证请求需逐轮确认。仅接受密钥的主机应保持既有认证策略。设备离线或身份变化时终端会关闭，重连将重新验证主机。退出终端后点“交还控制”。接管会阻止网关继续派单，已发出的远端检查可能仍会完成。

## 命令行

`-headless` 启动本机控制台，管理链接含会话令牌，请妥善保管。监听地址为本机回环地址，7810 被占用时会自动选择空闲端口。`-live` 供已经部署外部 Tailscale 客户端且已核验 SSH 主机密钥的环境使用，走系统 OpenSSH。

`-agents` 启用独立的 Agent 访问令牌。只把该令牌通过 `AINET_AGENT_TOKEN` 环境变量交给可信工具。`ainet devices` 列出可操作的设备（控制台完成探测后可能附带可选的 `quality` 字段），`ainet check <id> system` 运行检查，其他检查项为 `uptime` 和 `disk`。结果为 JSON。Agent 接口不提供交互终端或授权权限。尚未内置自动模型调度。

组网身份、模式和配对记录位于当前用户配置目录中的 AI Net 文件夹。授权与最近 100 条任务记录仅保存在进程内。请将设备返回的文本视为不可信输入。

## 检查与自动更新

控制台启动时检查 GitHub 的最新正式版。安装前会重新核对用户看到的版本和发布文件，验证 Ed25519 发布签名及安装包的 SHA-256，然后替换本机程序。退出后重新启动即可使用新版。Windows 会在程序旁创建专用备份目录。下次启动时，桌面端在界面确认启动后、无窗口模式在服务启动后核对新旧文件，再清理备份。

推送 `v主版本.次版本.修订号` 格式的标签（如 `v0.2.0`）或在 GitHub Actions 选择已有标签，会先运行测试和静态检查，再构建并发布。仓库密钥 `AI_NET_SIGNING_KEY` 接受 PEM 格式的 Ed25519 私钥。工作流将对应公钥写入程序，用私钥对仓库名、版本标签和 `SHA256SUMS.txt` 签名，生成 `SHA256SUMS.txt.sig`。私钥应单独保管，切勿提交到代码仓库。

未配置签名的版本和默认本地构建只支持手动下载。首次启用签名或更换密钥时，需要手动安装经过核实、内置新公钥的版本。

macOS 正式版统一分发 `AI-Net-macOS-arm64.zip`。从只支持单文件更新的旧版迁移时，先退出程序并手动替换整个 `AI Net.app`。后续签名更新会一起更换程序、图标和版本信息。独立运行命令行程序时，仅替换该可执行文件。

## 构建

使用 Go 1.27.5、Node.js 24 和 pnpm 11。以下为 Windows PowerShell 示例。构建标签关闭 Tailscale 日志上传、网络流量日志和未使用的 Windows 桌面会话监听。

```powershell
pnpm install --frozen-lockfile
pnpm run build
$tags = 'ts_omit_logtail,ts_omit_netlog,ts_omit_desktop_sessions'
go test -race -tags $tags ./...
go vet -tags $tags ./...
$env:CGO_ENABLED = '0'
go build -trimpath -tags $tags -ldflags '-H=windowsgui -s -w' -o bin/ainet.exe .
$env:GOOS = 'darwin'
$env:GOARCH = 'arm64'
go build -trimpath -tags $tags -ldflags '-s -w' -o bin/ainet-macos-arm64 .
$env:GOOS = 'linux'
foreach ($arch in 'amd64','arm64') {
    $env:GOARCH = $arch
    go build -trimpath -tags $tags -ldflags '-s -w' -o "bin/ainet-linux-$arch" .
}
Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED
go run package_mac.go
```
