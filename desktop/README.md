# SingBox Manager 桌面版（sbm-gui）

命令行版 `sbm` 由仓库根目录的 `build.sh` 构建。桌面版 `sbm-gui` 在本目录构建，自带 `sbm` 和管理面板。

打开桌面应用即可进入面板。应用在本机回环端口启动专用管理器并建立临时会话。首次打开时，管理器自动下载 sing-box 稳定版、生成初始配置并启动内核。后续启动使用已应用的配置。退出桌面应用时，专用管理器和内核一起退出。

桌面版使用独立的 `singbox-manager-desktop` 目录。macOS 位于 `~/Library/Application Support/`，Windows 位于 `%APPDATA%`，Linux 位于 `$XDG_CONFIG_HOME`（通常是 `~/.config`）。首次启动默认使用本机混合代理端口 `12080` 和内核控制端口 `19091`，TUN 和预设远程规则组默认关闭。

## Windows TUN

1. 在「设置 → TUN 虚拟网卡模式」选择「请求 Windows 授权」。Windows 用户帐户控制（UAC）会要求确认或输入管理员凭据，具体取决于系统策略。也可以从托盘直接打开 TUN 并授权。
2. 从设置授权后，开启 TUN 并保存设置。若已关闭自动应用，请在「配置管理」应用配置；内核处于停止状态时，还需要启动内核。
3. 要停止接管，可从系统托盘停止内核，或关闭 TUN 后保存并应用配置。下次普通启动时，如果已保存或已应用的配置包含 TUN，应用会再次提供授权入口。取消授权会保留原配置，使用 TUN 的内核会等待授权或配置更新。

桌面窗口、内置管理器和日常混合代理使用当前登录用户的权限。UAC 启动的助手仅管理 TUN 内核，授权持续到桌面会话结束。即使使用另一管理员账户的凭据，订阅、规则和日志仍保存在当前用户的桌面数据目录。

Windows 和 macOS 的管理员 TUN 助手使用私有工作目录、默认缓存文件和现有日志转发。通过配置补丁指定的宿主文件、外部程序及额外管理服务无法在此模式下启用。

Windows 命令行版的用法见 [Windows CLI 部署](../docs/windows.md)。

## Linux 和 macOS TUN

在「设置 → TUN 虚拟网卡模式」选择「请求系统授权」。Linux 使用 PolicyKit，需要桌面会话运行认证代理。macOS 使用系统管理员凭据对话框。授权成功后开启 TUN 并保存，已应用的 TUN 配置会在授权后尝试启动。

授权适用于当前桌面会话。Linux 内核使用当前用户和所需的网络能力。macOS 的 TUN 内核以管理员身份运行，使用本次会话的私有工作目录。退出应用会停止内核并结束授权。更新通过此入口授权的内核时，先停止内核，更新后再授权。

Linux 如果已通过内核文件能力获得权限，可直接开启 TUN。参见[单机部署模式](../docs/deployment-modes.md)。

## 系统代理

启动内核后，在仪表盘或托盘开启「系统代理」。遵循系统代理的应用会使用本机已应用的 mixed 代理。关闭开关、停止内核或退出桌面应用时，管理器会恢复此前的代理设置。mixed 地址变动后，重新开启开关可使用新地址。

支持 Windows、macOS 和 Linux 的 KDE、GNOME 桌面代理设置。macOS 使用当前默认网络服务，系统账户需要有权修改该服务的代理。

## 系统托盘

右键单击托盘图标可打开面板、代理和实时日志，也可以切换「TUN 模式」或启动、停止和重启内核。「TUN 模式」勾选表示内核正在以 TUN 模式运行。开启时会按需请求系统授权，并启动或重启内核。关闭时会将正在运行的内核切回混合代理。

托盘可用时，关闭窗口会结束面板进程并释放 WebView，管理器和代理内核继续运行。单击托盘图标或选择「打开面板」会重新加载面板。若有未保存的编辑，可以选择「返回保存」继续编辑，或选择「丢弃并关闭」。选择「退出应用」才会停止内核和管理器。

Linux 需要桌面面板支持 StatusNotifierItem。托盘不可用时，关闭窗口会询问是否退出：选择「取消」会保留窗口并继续运行。

## 构建与调试

需要 Go 1.27.3 或更高版本。先在仓库根目录安装现有前端依赖，再构建桌面应用。

```sh
pnpm --dir web install --frozen-lockfile
cd desktop
go tool mygo build
```

MyGo 会先将现有前端嵌入各平台的 `sbm`，再把相应的二进制放进桌面包。产物位于 `desktop/dist/`。本地调试可用 `-data` 指定临时目录。

```sh
go run ./cmd/stage
go run . -data /path/to/test-data
```

## MyGo 模板

桌面模块在 `go.mod` 中固定 MyGo CLI 版本。`.agents/skills/` 包含 CLI 自带的 MyGo Maintenance 和 MyGo Native Modules 技能。升级 MyGo 后，在本目录运行 `go tool mygo install-skills` 即可同步。该命令会覆盖官方 skill 同名文件。 [MyGo CLI 文档](https://mygo.run/zh/docs/cli)

`resources/icon.png` 供 MyGo 打包使用，由项目现有的 [Logo](../web/public/assets/icon.svg) 生成。
