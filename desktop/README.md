# SingBox Manager 桌面版（sbm-gui）

命令行版 `sbm` 由仓库根目录的 `build.sh` 构建。桌面版 `sbm-gui` 在本目录构建，自带 `sbm` 和管理面板。

打开桌面应用即可进入面板。应用在本机回环端口启动专用管理器并建立临时会话。首次打开时，管理器自动下载 sing-box 稳定版、生成初始配置并启动内核。后续启动使用已应用的配置。退出桌面应用时，专用管理器和内核一起退出。

桌面版使用独立的 `singbox-manager-desktop` 目录。macOS 位于 `~/Library/Application Support/`，Windows 位于 `%APPDATA%`，Linux 位于 `$XDG_CONFIG_HOME`（通常是 `~/.config`）。首次启动默认使用本机混合代理端口 `12080` 和内核控制端口 `19091`，TUN 和预设远程规则组默认关闭。

## 系统托盘

右键单击托盘图标可打开面板、代理和实时日志，也可以启动、停止或重启内核。macOS 和 Windows 上单击图标可恢复窗口，关闭窗口会收起到托盘；选择「退出应用」会停止内核和管理器。Linux 托盘需要支持 StatusNotifierItem 的桌面面板，关闭窗口会退出应用。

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
