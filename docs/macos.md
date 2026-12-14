# Mac mini / macOS 部署

使用 Go 1.27.3 构建的管理器需要 macOS 13 Ventura 或更高版本。参见 [Go 1.27 发布说明](https://go.dev/doc/go1.27#darwin)。

Mac mini 的硬件可以承载两种部署：原生 macOS 运行单机代理，或在 Linux 虚拟机中运行家庭网关。程序支持 macOS，并不表示 Linux 的 nftables、策略路由和 TProxy 接管方式也能直接迁移到 macOS。

| 需求 | 原生 macOS | Linux 虚拟机 |
| --- | --- | --- |
| 本机或局域网客户端使用 HTTP / SOCKS5 | 支持，使用 mixed 端口 | 支持 |
| 代理组切换、连接面板、日志、配置应用 | 支持，针对实际进入实例的连接 | 支持 |
| 本机应用通过 TUN 接管 | 支持生成配置，内核运行需要相应权限 | 支持 |
| 终端只指定 DNS，经主路由静态路由接入 | 不支持当前 DNS 旁路模式 | 支持，需 LAN 可达与主路由配合 |
| 家庭完整透明网关、接收主路由转交的真实 IP | 不支持当前 Linux helper 接管方式 | 支持，需正确网卡、权限和路由 |

## 作为局域网 HTTP / SOCKS 代理服务器

适合 Mac mini 继续运行下载、文件服务等应用，其他设备显式设置代理的场景。

1. 从本仓库的 [Releases](https://github.com/mom02o3/sing-box-manager-gui/releases) 下载二进制，Apple Silicon 使用 `sbm-darwin-arm64`，Intel 使用 `sbm-darwin-amd64`。在下载目录执行 `chmod +x sbm-darwin-arm64`，再用 `./sbm-darwin-arm64 -data "$HOME/.singbox-manager"` 启动。Intel Mac 将命令中的文件名换成 `sbm-darwin-amd64`。每个实例使用独立数据目录。首次登录流程见[部署说明](deployment-modes.md#首次登录及监听)。
2. 保持部署角色为单机 `desktop`。TUN 只在管理器以 root 运行、或桌面应用拿到系统授权时可用；以普通用户运行 CLI 时设置页的 TUN 开关会置灰，只提供 mixed 代理。仅需 HTTP/SOCKS 时保持 TUN 关闭，再应用配置或启动内核。开启“允许局域网访问”，设置空闲 mixed 端口（默认 `2080`）。
3. 安装对应架构的 sing-box 内核，添加订阅或节点，检查并应用配置。客户端将 HTTP、HTTPS 或 SOCKS5 代理指向 Mac mini 的 LAN 地址和 mixed 端口。应用是否遵循 macOS 系统代理取决于应用本身；Telegram 等应用可配置自己的 SOCKS5 代理。
4. macOS 防火墙须允许受信 LAN 客户端连接 mixed 端口。该入口监听所有 IPv4 接口，当前不提供代理入口认证；不要通过公网端口转发暴露它。
5. Web 管理接口默认绑定回环地址，内核控制 API 固定绑定回环地址；允许 LAN 代理不会同时开放面板。远程管理使用 SSH 转发，或按[部署说明](deployment-modes.md#首次登录及监听)显式配置监听 IP、HTTPS 和来源范围；可信网络也可显式使用 `-allow-insecure-http` 开启管理面板的 HTTP 访问。

关闭 TUN 后，管理器不会替你修改 macOS 系统代理或默认路由。其他设备只修改 DNS 不会自动使用这个 mixed 入口。

## 本机 TUN 与后台启动

macOS 桌面应用在打开 TUN 开关时请求系统管理员授权，参见[桌面 TUN](../desktop/README.md#tun-是会话内开关)。桌面会话里的 TUN 是运行时开关：每次启动都从关闭开始，不读取也不写入持久设置；关闭时会先把已应用配置改回混合代理，必要时再授权结束遗留的 TUN 内核。下文的 root 启动方式适用于 CLI。

TUN 用于接管这台 Mac 自身的流量，不能代替本项目的 Linux 家庭网关。macOS 创建 TUN 和配置路由需要 root 权限；用户级 LaunchAgent 不会获得该权限，因此 launchd 部署下 TUN 不可用，设置页的开关会置灰并说明原因。CLI 以普通用户运行时同样只提供混合代理；无权限时也应检查启动日志，不能以“launchd 已安装”判断 TUN 已工作。

Tailscale、其他 VPN、已有系统代理和 IPv6 路由可能影响实际路径。共存时需在目标机器上分别验证代理出口、内网访问和连接来源。当前版本的 macOS 验证覆盖真实内核的 mixed 代理、连接控制、配置检查及重启恢复；未将 macOS TUN、Tailscale 共存或家庭透明接管当作已经真机验收的功能。
完整的部署形态与平台能力矩阵（含 TUN 授权方式、系统代理、jail 与网关边界）见[部署形态与平台能力对照](platform-capabilities.md)。

## 从 Linux 家庭网关迁移

希望保留“设备按需指定 DNS”的接入方式，应把 Linux 网关运行在 Mac mini 的 Linux 虚拟机内，并让虚拟机获得 LAN 可达的稳定地址。虚拟机只有宿主 NAT 地址时，不能假设主路由能把 FakeIP 和真实 IP 流量送到它。按 [DNS 旁路文档](dns-bypass.md) 配置与验证后再迁移终端 DNS。

原生 macOS 部署则使用新的数据目录，迁移节点和规则后选择单机模式。不要直接复制仍启用 `gateway` 角色的 Linux 数据目录并启动；macOS 会拒绝应用 Linux 网关配置。最近接入设备列表属于 Linux 家庭接入功能；原生 mixed 客户端应在连接面板按来源地址查看。
