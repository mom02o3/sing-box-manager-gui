# SingBox Manager 桌面版（sbm-gui）

管理器 `sbm` 和桌面客户端 `sbm-gui` 是两个独立构建产物。`sbm` 仍通过仓库根目录的 `build.sh` 构建，`sbm-gui` 在本目录构建。

先按项目的部署说明启动本机 `sbm`。桌面窗口直接打开 `http://127.0.0.1:9090`，使用已有面板的登录、设置和实时日志。首次使用按面板提示从 `sbm` 数据目录读取初始化令牌。关闭桌面窗口后，`sbm` 和 sing-box 继续运行。

在仓库根目录运行以下命令。需要 Go 1.27.3 或更高版本。

```sh
cd desktop
go run .
```

如果 `sbm` 使用其他本机 HTTP 端口，传入 `-port`，例如 `go run . -port 19090`。

在 macOS 上可以构建可双击打开的应用包。输出位于 `desktop/dist/`。

```sh
go tool mygo build -skip-dmg
```

## MyGo 模板

桌面模块在 `go.mod` 中固定 MyGo CLI 版本。`.agents/skills/` 包含 CLI 自带的 MyGo Maintenance 和 MyGo Native Modules 技能。升级 MyGo 后，在本目录运行 `go tool mygo install-skills` 即可同步。该命令会覆盖官方 skill 同名文件。 [MyGo CLI 文档](https://mygo.run/zh/docs/cli)

`resources/icon.png` 供 MyGo 打包使用，由项目现有的 [Logo](../web/public/assets/icon.svg) 生成。
