<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./assets/icon-dark.png" />
    <source media="(prefers-color-scheme: light)" srcset="./assets/icon.png" />
    <img src="./assets/icon.png" alt="TailCarry icon" width="96" />
  </picture>
</p>

# TailCarry

[English](./README.md) | **简体中文**

在**同一个 Tailscale 网络（tailnet）**内的设备（macOS / Windows / Linux）之间互发**文件**和**文字消息**。*（原名 `tsdrop`）*

- **依赖本机已安装并登录的 Tailscale**，不内置、不分发 Tailscale 安装包。
- **支持跨账号与标签设备互传**：同一 tailnet 下不同账号或打了 `tag:*` 标签的服务器都可以直接互发（弥补 Taildrop 仅限同一用户的限制）。
- **原生桌面版（`tailcarry-desktop`）**：基于 [MyGo](https://mygo.run) 的纯 Go 原生 GPU 桌面应用（macOS 走 Metal，Windows 走 Direct3D 11，无 WebView/Electron），支持菜单栏/系统托盘常驻、原生文件拖拽、剪贴板粘贴截图、Tailscale 工具箱（网络体检 / 内网共享 / SSH / 节点详情）与系统通知。
- **命令行 / 本地网页版（`tailcarry`）**：单文件后台服务，适合无桌面 Linux 服务器（文件自动落盘到 `~/tailcarry-inbox/`，消息追加写入 `messages.log`），也支持桌面浏览器界面（`http://127.0.0.1:7798`）。

## 下载

各平台预编译二进制可在 [GitHub Releases](https://github.com/xcuYao/tailcarry/releases/latest) 直接下载：

- **原生桌面版**：`tailcarry-desktop-macos-arm64.dmg`（Apple Silicon / M 芯片）、`tailcarry-desktop-macos-amd64.dmg`（Intel Mac）、`tailcarry-desktop-windows-amd64.exe`
- **CLI / 网页版**：`tailcarry-darwin-*`、`tailcarry-linux-*`、`tailcarry-windows-amd64.exe`

## 快速开始

### 1. 原生桌面版（macOS / Windows 推荐）

下载并直接运行 **TailCarry**（macOS 为 `TailCarry.app`，Windows 为 `tailcarry-desktop-windows-amd64.exe`）：
- 自动监听本机 Tailscale IP 的 `7799` 端口，并在菜单栏/系统托盘常驻。
- 点关闭按钮会隐藏到托盘继续后台接收；右键托盘图标可打开收件箱或退出。
- 选中左侧设备后，直接拖拽文件、粘贴截图（`Ctrl/Cmd+V`）或输入文字即可发送；点击收到的文件气泡可在 Finder / 资源管理器中定位文件。
- 默认收件目录：`~/Downloads/TailCarry/`（原 `tsdrop` 老用户会自动沿用已有的 `~/Downloads/tsdrop/` 收件箱与配置，历史记录不会丢失）。

### 2. 本地网页 / 命令行版（`tailcarry`）

macOS / Windows（自动打开本地网页 `http://127.0.0.1:7798`）：
```bash
./tailcarry serve --open
```

Linux（默认关闭网页界面，后台收件箱模式）：
```bash
./tailcarry serve
```

### 3. 命令行发送与查看（发送端无需先运行 serve）

```bash
# 查看同一 tailnet 里的设备，以及哪些正在运行 TailCarry
tailcarry peers

# 发送文件（支持短名、MagicDNS 名或 100.x IP，支持多文件）
tailcarry send my-nas ./report.pdf ./demo.zip

# 发送文字消息
tailcarry msg win-pc "下班了"
echo "构建完成" | tailcarry msg my-mac -

# 查看或实时跟踪收件箱（适合 Linux 终端）
tailcarry inbox
tailcarry inbox -f
```

## 开机自启（CLI / Linux 服务器）

```bash
# 安装为后台自启服务（macOS LaunchAgent / Linux systemd user / Windows 启动项）
tailcarry service install

# Linux 安装为系统级服务：
sudo tailcarry service install --system

# 卸载
tailcarry service uninstall
```

## 常用参数

| 参数 | 默认值 | 说明 |
|---|---|---|
| `--inbox` | Mac/Win: `~/Downloads/TailCarry`<br>Linux: `~/tailcarry-inbox` | 收件目录 |
| `--port` | `7799` | 节点间通信端口（仅监听本机 Tailscale IP） |
| `--ui` | Mac/Win: `127.0.0.1:7798`<br>Linux: `false` | 本地网页监听地址（仅 `tailcarry` CLI） |
| `--allow` | 空（允许 tailnet 内所有设备） | 白名单，逗号分隔，支持设备名、`tag:server`、登录邮箱或 IP |
| `--max-size` | `20GB` | 单文件大小上限（`0` 不限制） |

## 权限与 Tailscale ACL

- **鉴权**：接收端仅监听本机 Tailscale IP，只接受 Tailscale 网段来源，并通过本机 `tailscale whois` 反查来源 IP 对应的设备身份；可叠加 `--allow` 白名单。
- **完整性与安全**：文件先流式写入 `.part` 临时文件，校验 HTTP Trailer 中的 SHA-256 并清洗文件名防路径穿越，校验通过后原子重命名落盘。
- **ACL**：如果 Tailscale 管理后台配置了自定义 ACL，需放行 `7799` 端口，例如：
  ```json
  {"action": "accept", "src": ["autogroup:member", "tag:home", "tag:server"], "dst": ["*:7799"]}
  ```
- **自定义 Tailscale CLI 路径**：如果程序找不到 `tailscale`，可设置环境变量 `TAILCARRY_TAILSCALE=/path/to/tailscale`（兼容旧变量 `TSDROP_TAILSCALE`）。

## 从源码构建

```bash
# 运行测试
make test

# 编译全平台 CLI / 网页版（输出到 dist/）
make dist

# 编译原生桌面版（CGO_ENABLED=0，支持在 macOS 上直接交叉编译 Windows 无黑框版）
make dist-desktop
```

## License

MIT License. 详见 [LICENSE](./LICENSE)。
