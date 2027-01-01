# 部署形态与平台能力对照

本文汇总每种部署形态、每个平台上实际可用的能力与限制，判断依据是运行时探测结果而非版本号：界面按 `GET /api/kernel/info`（`tun`、`tun_degraded`）与 `GET /api/desktop/tun`（`enabled`、`available`、`can_authorize`、`orphan`）显示和置灰。

## 1. 部署形态总览

| 形态 | 平台 | 内核由谁运行 | TUN 语义 | 开机恢复方式 |
| --- | --- | --- | --- | --- |
| 桌面应用 | macOS / Windows / Linux | 管理器（当前用户）；需要 TUN 时由系统授权助手启动 | **会话内开关**，不写入设置，每次启动从关闭开始 | 启动应用即启动内核 |
| CLI 单机（root 或已授权能力） | Linux / macOS | 管理器自身身份 | 持久设置 `tun_enabled` | `auto_start_singbox` |
| CLI 单机（普通用户、无能力） | Linux / macOS | 管理器自身身份 | 保留意图，按 mixed 降级运行 | 同上 |
| 内置「安装后台守护」 | Linux（`systemctl --user`）/ macOS（LaunchAgent） | 服务进程（用户身份） | 同 CLI；Linux 需管理器自身持有能力，macOS 不可用 | 服务单元 + `auto_start_singbox` |
| 手工系统级 systemd | Linux | root（可配 `AmbientCapabilities`） | 同 CLI，可 TUN | 服务单元 + `auto_start_singbox` |
| Linux 家庭网关 `full` | Linux | 网关 helper（root） | 由网关启用流程创建，TUN 常开 | 网关服务；须显式开启完整网关开机恢复 |
| Linux 家庭网关 `dns` | Linux | 网关 helper（root） | 不使用 TUN（FakeIP + TProxy） | 网关服务；已启用的旁路在重启后自动恢复 |
| Windows CLI | Windows | 管理器自身身份 | **不支持 TUN**，固定置灰 | `auto_start_singbox` |

数据目录：桌面应用使用 `os.UserConfigDir()/singbox-manager-desktop`（macOS `~/Library/Application Support/`、Windows `%APPDATA%`、Linux `~/.config/`）；CLI 默认 `~/.singbox-manager`（Windows `%LOCALAPPDATA%\singbox-manager`）。一个数据目录只允许一个实例，不要把 root 与用户级服务混用同一目录（属主不一致会直接报错并给出 `chown` 命令）。

## 2. TUN：谁能创建、怎么授权、谁来停

| 平台 / 身份 | 是否可用 | 授权方式 | TUN 内核身份 | 关闭方式 |
| --- | --- | --- | --- | --- |
| macOS 桌面（普通用户） | 可用 | `osascript` 管理员凭据对话框 | root，运行在私有 `/tmp/sbm-tun-core-*` 副本上 | 活会话 → 重新授权结束遗留内核 |
| macOS 桌面（应用以 root 运行） | 可用 | 不需要 | root | 普通信号 |
| Linux 桌面（无 `CAP_NET_ADMIN`） | 可用 | `pkexec` / PolicyKit（需认证代理）；首次授权顺带安装 DNS polkit 规则 | **请求用户** + `AmbientCaps(CAP_NET_ADMIN, CAP_NET_RAW)` | 活会话 → 直接信号 |
| Linux 桌面（以 root 运行） | 可用 | 不需要 | 管理器自身身份 | 普通信号 |
| Windows 桌面（未提权） | 可用 | UAC（`ShellExecuteEx` + `runas`） | 管理员进程 + Job Object（`KILL_ON_JOB_CLOSE`） | 活会话 → 重新 UAC 结束遗留内核 |
| Windows 桌面（已提权） | 可用 | 不需要 | 管理员进程 | 普通信号 |
| macOS CLI | 可用（仅 root） | 无内置提权路径，需以 root 启动 | root | 普通信号 |
| macOS LaunchAgent | 不可用 | 用户级 agent 无法获得 root | — | — |
| Linux CLI / 用户级 systemd | 可用（需能力） | root 或系统级单元的 `AmbientCapabilities` | 管理器自身身份 | 普通信号 |
| Windows CLI | 不可用 | — | — | — |

要点：

- 桌面 TUN 关闭顺序是「先写无 TUN 配置 → 再停内核」，停止失败不会把带 tun 的配置写回去；授权会话失效时会重新请求授权，并由提权助手校验目标进程命令行/镜像路径后结束遗留内核（`--internal-desktop-tun-stop`）。PID 复用不会误杀无关进程。
- Linux 的 TUN 内核以请求用户身份运行，因此普通信号即可停止；macOS 是 root 进程，必须重新授权。
- 内核升级会替换 `bin/sing-box`：管理器尝试复制 `security.capability`；没有 `CAP_SETFCAP` 时**放弃更新并提示重新 setcap**，而不是让 TUN 静默失效。桌面应用在已授权的 TUN 内核运行期间拒绝更新内核。
- Linux 桌面首次授权时，助手顺带把随 `sbm` 二进制分发的 polkit 规则装到 `/usr/share/polkit-1/rules.d/49-sbm-tun-dns.rules`：只对**本次授权的账号**、在本地会话里放行 `org.freedesktop.resolve1.set-*` 与 `revert`（即 sing-box 调用 `resolvectl` 设置 TUN DNS 所需的动作），其它账号与动作不受影响。此后 `resolvectl` 不再逐项弹窗，但开启 TUN 仍会按会话请求一次 `pkexec`。拿不到账号或安装失败只告警、不阻断 TUN；已有内容的规则文件视为管理员配置而不被覆盖。助手不写内核文件能力。
- 不建议给 sing-box 二进制 `setcap`：带文件能力（AT_SECURE）的进程不可 dump，同一用户的管理器读不到它的 `/proc/<pid>/{cwd,exe}`，无法核实自己启动的内核，于是任何内核启动都会失败并提示 `sudo setcap -r`。免 `pkexec` 的正确做法是让**管理器自身**持有能力（root 或系统级单元的 `AmbientCapabilities`）。

## 3. 功能矩阵

| 能力 | 桌面 macOS | 桌面 Windows | 桌面 Linux | CLI / 服务（Linux） | CLI（macOS） | CLI（Windows） |
| --- | --- | --- | --- | --- | --- | --- |
| mixed（HTTP/SOCKS5） | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| TUN 接管本机流量 | ✓ 授权 | ✓ UAC | ✓ pkexec 或能力 | ✓ 视权限 | ✓ 仅 root | ✗ |
| 系统代理开关 | ✓ `networksetup` | ✓ 注册表 | ✓ KDE（`kreadconfig*`/`kwriteconfig*`）或 GNOME/Cinnamon（`gsettings`），需图形会话 | ✗ | ✗ | ✗ |
| jail 网络命名空间 | ✗ | ✗ | ✓ 仅桌面，需 `unshare` | ✗ | ✗ | ✗ |
| 家庭网关 `full` / `dns` | ✗ 仅离线预览 | ✗ | ✗ 桌面角色固定单机 | ✓ | ✗ | ✗ |
| 托盘菜单 | ✓ | ✓ | ✓ 需 StatusNotifierItem | ✗ | ✗ | ✗ |
| 内置面板 / 日志 / 连接 | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| Agent（`sbm ctl`、变更集） | ✗ | ✗ | ✗ | ✓ | ✓ | ✓ |
| 开机恢复内核 | 应用启动即启动 | 同 | 同 | `auto_start_singbox` + 服务单元 | 同 | 同 |

桌面应用只提供单机角色：数据目录里若是 `gateway` 角色或已启用网关接管，桌面应用会拒绝启动，避免与宿主服务冲突。

## 4. 状态语义：桌面 vs 服务

| | 桌面应用 | CLI / 服务 |
| --- | --- | --- |
| TUN 状态存放 | 进程内运行时开关（不落盘） | `Settings.tun_enabled`（持久意图） |
| 启动行为 | 先剥离已应用配置里的 tun，再启动内核；不请求授权 | 按意图渲染；有能力才带 tun |
| 能力不足 | 开关置灰 + 原因；能申请授权时可点击 | 保留意图、降级 mixed，`/api/kernel/info` 返回 `tun_degraded` |
| 保存 TUN | 与设置表单无关，不产生「未保存」状态 | 同时开启 `auto_start_singbox`，重启后按意图恢复（网关角色由启用流程处理） |
| 关闭 TUN | 直接调用 `/api/desktop/tun`，必要时重新授权 | 关闭设置并应用配置 |

`/api/desktop/tun` 只在桌面应用里注册；CLI / 服务模式没有这个接口，TUN 状态只看 `/api/kernel/info` 的 `tun`（能力）与 `tun_degraded`（意图未生效原因）。

`Settings.TunEnabled` 在桌面模式下既不读取也不写入，因此同一数据目录在两种形态之间切换不会互相清掉状态。

## 5. 常见选择

| 目标 | 选择 |
| --- | --- |
| 只想让本机应用走代理 | 任意平台的登录页 / mixed 端口，或桌面应用 + 系统代理 |
| 本机全局接管（含 TUN） | 桌面应用打开 TUN；或 Linux/macOS 以 root 运行 CLI |
| 长期在后台跑、要 TUN | Linux：系统级 systemd 单元（root 或 `AmbientCapabilities`），或直接以 root 运行内置守护 |
| 长期在后台跑、只要 mixed | 内置「安装后台守护」即可（用户级单元） |
| 家庭网关接管 | Linux 家庭网关 `full`；只要 DNS 分流用 `dns` |
| Windows 全局接管 | 仅桌面应用（UAC 授权）；CLI 不提供 TUN |

## 6. 已知限制

- Linux 家庭网关需要 sing-box 1.14 或更新的受支持 1.x 版本、`sbm-gateway` 辅助服务与 root 权限，详见[网关文档](linux-gateway.md)。
- macOS 用户级 LaunchAgent 无法创建 utun；需要 TUN 时用桌面应用或 root 启动 CLI。
- 用户级 systemd 单元不能申请 capability，只有系统级单元（root 或 `AmbientCapabilities`）才能 TUN。
- Windows CLI 不支持 TUN，仅提供 mixed 代理。
- Linux 的 KDE/GNOME 系统代理依赖各自的配置工具与图形会话；以 root 运行时不可用。

相关文档：[部署、登录与配置管理](deployment-modes.md)、[桌面应用](../desktop/README.md)、[macOS 部署](macos.md)、[Windows 单机部署](windows.md)、[Linux 网关](linux-gateway.md)。
