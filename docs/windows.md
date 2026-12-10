# Windows CLI 单机部署

需要通过桌面应用使用 TUN 时，请参阅 [Windows 桌面版 TUN](../desktop/README.md#windows-tun)。

Windows 10 / 11 的 x64 和 ARM64 版本提供本机 HTTP / SOCKS5 混合代理，可在浏览器中管理订阅、规则、内核和日志。使用当前用户运行即可。

1. 在 [Releases](https://github.com/mom02o3/sing-box-manager-gui/releases) 下载 `sbm-windows-amd64.exe`（x64）或 `sbm-windows-arm64.exe`（ARM64）。可用 PowerShell 的 `Get-FileHash` 与同一版本的 `SHA256SUMS` 核对。
2. 在 PowerShell 运行以下命令。ARM64 设备使用对应文件名。默认数据目录为 `%LOCALAPPDATA%\singbox-manager`，也可用 `-data` 指定专用目录。目录应位于支持 Windows ACL 的本地文件系统，仅允许当前用户、管理员和 SYSTEM 访问。

```powershell
.\sbm-windows-amd64.exe
```

3. 打开 [本机管理页面](http://127.0.0.1:9090/)。首次启动时用以下命令读取初始化令牌，并在页面上设置管理密码。自定义了 `-data` 时，从对应目录读取。

```powershell
Get-Content "$env:LOCALAPPDATA\singbox-manager\setup-token"
```

4. 进入设置，下载 sing-box 内核。添加订阅或节点，应用配置并启动内核。将浏览器或应用的 HTTP / SOCKS5 代理指向 `127.0.0.1:2080`，或使用设置页显示的混合端口。

Windows 版由 PowerShell 手动启动。需要停止代理时，先在管理页面停止内核。退出管理器会保留正在运行的内核和日志转发，下次启动会恢复管理。升级 sbm 前先停止内核并退出管理器，再替换 exe。内核与数据保存在数据目录，内核路径为 `bin\sing-box.exe`。TUN、家庭网关和 Windows 服务不在本版支持范围内；设置页的 TUN 开关在 Windows 上固定置灰并显示该说明。

在 Windows 从源码构建时，先生成嵌入式前端，再构建管理器。

```powershell
Push-Location web
pnpm install --frozen-lockfile
pnpm run build
Pop-Location
go build -o sbm.exe ./cmd/sbm
```

在 Linux 或 macOS 上可用 `./build.sh windows` 交叉构建两种架构。
