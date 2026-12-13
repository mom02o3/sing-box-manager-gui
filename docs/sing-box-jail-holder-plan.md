# 方案:jail 网络命名空间由独立持有者托管(仅 sbm Linux 桌面应用)

日期 2026-12-12。目标:解决"每次应用 sing-box 配置都要重启 jail 内应用"的问题。

范围更新:本方案**只在 sbm 的 Linux 桌面应用**(`sbm --internal-desktop <数据目录>` 且 `runtime.GOOS == "linux"`)里实现;macOS / Windows 桌面应用不提供该功能,Web UI / 服务模式(`sbm -data ... -port 9090`,含 systemd 用户服务)完全不改。详见第 0 节。

本文的结论来自本机实测,原始记录见 [sing-box-jail-run.md](sing-box-jail-run.md);本方案新增的验证见第 7 节。未验证的部分单独标注。

## 0. 适用范围

jail 依赖 Linux 的网络命名空间、用户命名空间、`/proc/<pid>/ns/net` 与 `/run/user/<uid>`,因此**只在 Linux 桌面应用里可用**。

| 能力 | Linux 桌面应用 | macOS / Windows 桌面应用 | Web UI / 服务模式 |
|---|---|---|---|
| jail 命名空间持有者 | 开关开启时创建 | 不创建 | 不创建 |
| 配置注入 `network_namespaces` / `jail-tun` | 开关开启时注入 | 永不注入 | 永不注入 |
| nsenter 包装启动 sing-box | 开关开启时使用 | 永不 | 永不 |
| pid 文件 `/run/user/<uid>/sbm-jail.pid` | 开关开启时写、退出时删 | 不读不写 | 不读不写不删 |
| 设置项与界面 | 设置页显示开关 | 不显示 | 不显示;字段恒为 `false`,写入不报错 |
| `jail-run` 二进制 | 随包分发,启用时安装到 `~/.local/bin` | 不分发、不安装 | 不分发、不安装 |
| 4.1 的 sing-box 生命周期绑定 | 生效 | 生效 | 不生效:仍是"退出保留、启动接管" |

**统一判定:** 所有 jail 相关分支只用 `jailAvailable = s.desktop && s.platform == "linux"`(`Server.platform` 就是 `runtime.GOOS`;进程侧是 `pm.desktop` 加平台判断),不要再散落第二套判断:

- `cmd/sbm/main.go` 的 `desktop`(`os.Args[1] == "--internal-desktop"`),桌面模式用 `daemon.NewDesktopProcessManager` 与 `api.NewDesktopServer`;
- `api.Server.desktop` 与 `api.Server.platform`;
- `daemon.ProcessManager.desktop`;
- 前端 `web/src/store/desktopMode.ts` 的 `useDesktopMode()`,再叠加平台能力(见第 8 节的 `GET /api/desktop/jail`)。

`internal/daemon/jailnetns_other.go` 与 `jailrun_other.go` 只是兜底,不是判定入口。

**对 Web UI / 服务模式的零改动约束(实现时逐条守住):**

- 服务模式与非 Linux 桌面**不读、不写、不删** `/run/user/<uid>/sbm-jail.pid`;该路径是 per-uid 而非 per-data-dir,同机另一个数据目录的服务模式实例绝不能碰它。
- 设置字段在服务模式恒为 `false`:读取时忽略,写入时覆盖为 `false`,**不返回 400**(设置备份可以在 CLI 与桌面之间互导,见 `TestSettingsBackupAcrossCLIAndDesktop`;报错会破坏既有备份恢复)。备份导入与恢复路径同样覆盖。
- `storage.NormalizeSettings` / `ValidateSettings` 不为该字段新增校验,避免影响服务模式既有的设置流程。
- builder 注入、补丁拒绝规则、`start()` 的 nsenter 包装与 TUN helper 判定、jail-run 安装,全部以 `jailAvailable` 为前提;服务模式不加任何新规则,用户现有的 `unshare` 补丁继续可用。
- CLI 产物(`build.sh`、release 工作流)不构建、不分发 `jail-run`。

另外桌面模式要求数据目录是单机配置(`DeploymentRole == "desktop"` 且网关未启用,见 `run()` 的校验),jail 功能只在这个前提下提供。

## 1. 现状

当前用 sbm 的高级配置补丁实现了 jail:

```json
{"op":"add","path":"/network_namespaces","value":[{"type":"unshare","tag":"jail","pid_file":"/run/user/1000/sbm-jail.pid"}]}
{"op":"add","path":"/inbounds/-","value":{"type":"tun","tag":"jail-tun","netns":"jail", ...}}
```

`unshare` 类型由 sing-box 自己创建并持有命名空间。实测:持有进程是 `/proc/self/exe netns-holder`,父进程是 sing-box;sing-box 一退出,持有进程退出,命名空间销毁,里面的应用失去出口。

因此 sbm 每次应用配置(sing-box 重启),jail 里的应用都要重新启动。这是用户反馈的主要不便。

## 2. 选型

| 方案 | 应用要重启 | 改动量 | 结论 |
|---|---|---|---|
| A 保持 `unshare` | 每次 sing-box 重启都要 | 无 | 现状(非 Linux 桌面与服务模式继续用) |
| B 独立持有者 + `default` 路径 | sing-box 重启不用;桌面应用重启仍要 | 中(只改 sbm Linux 桌面应用) | **选定** |
| C 让 sing-box 热重载配置 | 不用 | 大,内核侧不支持 | 排除 |

方案 B 的依据:sing-box 1.14 的 `network_namespaces` 有 `type: "default"`,用 `path` 附加到已存在的命名空间。命名空间的生命周期就与 sing-box 解耦了。

方案 B 只在 Linux 桌面应用里落地(第 0 节);macOS / Windows 桌面与服务模式继续用现有的补丁 + `unshare` 方式,不受本方案影响。

## 3. 选定方案

```
        ┌───── sbm Linux 桌面应用 ─────┐
        │  JailNetns 持有者(子进程)   │  网络命名空间 + uid 映射,生命周期 = 桌面应用进程
        │  /proc/<pid>/ns/net          │
        └───────────┬──────────────────┘
                    │ nsenter -U --preserve-credentials
                    ▼
    sing-box(宿主网络命名空间)──创建 tun0 到 jail 命名空间──► jail
                    │
                    ▼
          路由规则 / DNS / fakeip / 出站(不变)

    jail 内的应用(由 jail-run 启动),只看到 lo + tun0
```

三个关键点:

1. **持有者是 Linux 桌面应用进程的子进程**,不进入 sbm 自身。sbm 是多线程 Go 程序,`unshare(CLONE_NEWUSER)` 会返回 `EINVAL`;而且 sbm 若离开宿主网络,它自己的 9090 接口和外发请求会断。
2. **sing-box 必须在持有者的用户命名空间里启动**,否则报 `set netns ... operation not permitted`(实测)。所以启动命令要加 `nsenter -t <持有者> -U --preserve-credentials --`。
3. **配置里的 `path` 在每次桌面应用启动时重新生成**,不做持久化。这样 path 永远由当前进程生成,不会陈旧,也不会指向被复用的 pid。

## 4. 生命周期(仅 Linux 桌面应用)

| 事件 | 持有者 | sing-box | jail 内的应用 |
|---|---|---|---|
| 应用配置(高频) | 存活 | 重启(6 到 10 秒) | 断网片刻后自动恢复,**不重启** |
| 桌面应用重启或升级 | 重建 | 重启 | 落在旧命名空间,需要重启 |
| 桌面应用被 `kill -9` | 看门狗在约 0.3 秒内退出 | 随桌面应用一起结束(见 4.1) | 需要重启 |
| 关闭该功能 | 停止 | 重启(配置里不再有 tun/netns) | 需要重启 |
| 关机 | 结束 | 结束 | 需要重启 |

**桌面应用重启后应用仍需重启**,原因见第 7 节的引用计数实测:旧命名空间只要还有进程在,就会继续存在,而新持有者创建的是新命名空间,旧应用被留在其中,没有 tun。

macOS / Windows 桌面应用与服务模式都没有持有者,本节表格不适用。

### 4.1 sing-box 的生命周期等于桌面应用进程(仅桌面应用)

这一条同样只在桌面应用里生效,**且与 jail 的 Linux 限定无关:macOS / Windows 桌面应用同样适用**。Web UI / 服务模式保持现状:退出时保留受管 sing-box(`管理器退出,保留受管 sing-box 运行状态`),下次启动由 `recoverProcess` 按 pid 文件接管旧实例。

绑定的对象是 **桌面应用进程**,不是窗口。关闭或最小化窗口不影响 sing-box;只有该进程结束才带走它。

| 场景 | 现状 | 调整后(仅桌面应用) |
|---|---|---|
| 桌面应用正常退出(SIGTERM、stdin 管道关闭) | 退出路径已调 `StopDesktopCore` | 保持;仅 Linux 桌面且开关开启时再停持有者、删 pid 文件 |
| 桌面应用崩溃或被 `kill -9` | sing-box 被 init 收养,继续运行 | 随桌面应用结束(Linux、Windows);macOS 见下 |
| 桌面应用重启或升级 | `recoverProcess` 按 pid 文件**接管**旧实例 | 不接管:停掉旧实例,按当前状态重新启动 |
| 关闭窗口、退出托盘 | 无影响 | 无影响 |
| 服务模式的上述场景 | — | 不变 |

各平台的实现方式(只在 `pm.desktop` 为真时启用):

| 平台 | 机制 | 能覆盖 `kill -9` 吗 |
|---|---|---|
| Linux | `SysProcAttr{Pdeathsig: SIGKILL}` | 能 |
| Windows | 全局 Job Object 加 `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`,复用 `startWindowsTunJob` 的既有做法 | 能 |
| macOS | 没有等价的内核机制 | 不能:只能靠正常退出时主动停,以及下次启动时对账 |

`recoverProcess` 的语义因此只在桌面模式下从"接管上一实例"改为"发现上一实例仍在运行就停掉它";服务模式继续接管,不影响"管理器重启不中断代理"的既有行为,也不会出现两个管理器管同一个内核。

**代价:** 桌面应用重启或升级等于 sing-box 重启,jail 里的应用需要重启(见本节表格)。这是让命名空间持有者与桌面应用同生命周期所必须付出的代价,也是本方案选定 B 的前提。

## 5. 配置生成

不再依赖静态补丁,由 builder 在 **Linux 桌面应用且开关开启**(`jailAvailable && 开关`)时注入;macOS / Windows 桌面与服务模式永不注入:

```json
"network_namespaces": [{"type": "default", "tag": "jail", "path": "/proc/<持有者pid>/ns/net"}],
"inbounds": [ ..., {
  "type": "tun", "tag": "jail-tun", "interface_name": "tun0", "netns": "jail",
  "address": ["172.20.0.1/30"], "auto_route": true, "stack": "gvisor", "dns_mode": "hijack"
}]
```

字段含义与实测结论:

| 字段 | 说明 |
|---|---|
| `type: default` + `path` | 附加已存在的命名空间,路径用 `/proc/<pid>/ns/net` |
| `address: 172.20.0.1/30` | tun 地址;`jail-run` 使用同网段的 `172.20.0.2` 作为 DNS |
| `stack: gvisor` | 只测了这一种;`system` 未测 |
| `dns_mode: hijack` | 接管 jail 内的 53 端口流量,返回 fakeip |

启用该功能时,如果用户的补丁里仍含 `network_namespaces` 或 `netns: "jail"` 的 tun 入站,应在保存或发布时拒绝并提示删除,避免重复条目。这条拒绝规则只在 Linux 桌面应用里新增;macOS / Windows 桌面与服务模式保持现有补丁策略,用户继续用补丁 + `unshare` 的老办法不受影响。

## 6. 启动与停止(仅 Linux 桌面应用)

**启动(桌面应用 `start()`)**:该命令已实测——进入 root 映射持有者后是 `uid=0`、`CapEff=000001ffffffffff`,宿主 netns 不变,这是 sing-box 能在 jail 命名空间里建 tun 的前提。

```
nsenter -t <持有者pid> -U --preserve-credentials -- <singbox> run -c <config>
```

**桌面应用启动时的对账顺序:**

1. 若功能关闭、不是桌面模式,或不是 Linux(`jailAvailable` 为假),按原逻辑启动:不读不写 pid 文件、不建持有者、不加 nsenter 前缀。
2. 若功能开启:读 pid 文件;若记录的持有者存在**且能确认由本应用创建**(记录里的 sbm pid 与启动时间匹配本进程或上一任 sbm),先杀掉、删文件;若无法确认归属(纯整数旧格式、sing-box 自带的 `unshare` 持有者等),**不要杀**,只删文件并记日志,避免误杀别人的命名空间持有者。
3. 创建新持有者,写 pid 文件(格式见 6.1:持有者 pid、桌面应用 pid、启动时间、netns 标识)。
4. 重新渲染配置(path 用新 pid)。
5. 启动 sing-box(带 nsenter 前缀)。

**桌面应用退出时:** 停 sing-box → 停持有者 → 删 pid 文件(仅 Linux 桌面且开关开启时;其他模式不碰 pid 文件)。

**持有者看门狗:** 轮询桌面应用 pid,消失即退出。实测父进程被 `kill -9` 后约 0.3 秒生效。这样即使桌面应用崩溃,也不会留下孤儿持有者。

**与桌面 TUN helper 的关系:** `start()` 现在在 `pm.desktop && desktopTunAuthorizationAvailable() && configHasTun(raw) && 内核无 TUN 能力` 时会改走 `--internal-desktop-tun` 提权 helper。`jail-tun` 是 tun 入站,会让 `configHasTun` 为真;但 jail 场景下 sing-box 在持有者的用户命名空间里本就能建 tun(第 7 节已验证),不需要也不应走 helper——helper 用 `Credential` + `AmbientCaps` 在另一棵进程树里启动内核,与 nsenter 前缀和持有者冲突。实现时:启用 jail 时 `jail-tun` 不计入 `configHasTun` 的判断;若配置里同时还有宿主 tun 入站,两者共存未验证,建议在 UI 上互斥或明确报错。

### 6.1 `jail-run` 二进制:实现、分发与安装

`jail-run` 由本仓库实现(`cmd/jail-run/jailrun.c`,单线程 C,零外部依赖),随桌面应用分发,并在启用该功能时安装到用户 PATH;不依赖任何手工脚本(本机现有的 `~/.local/bin/jail-run` 只是验证用的 demo,不作为参考)。选 C 而不是 Go 的原因:Go 多线程无法 `setns` 进用户命名空间;util-linux 组合要跨多次 exec 保持能力,还要自己写 `uid_map`(实测 shell 重定向会被 procfs 拒绝),链路长且易错。单线程 C 可以在一个进程里完成"进入 → 挂载 → 映射 → exec",已用原型实测通过。

**命令行:**

```
jail-run [--wait[=DURATION]] [-n] [--] COMMAND [ARGS...]
```

- `-n`:打印将要执行的动作后退出 0。
- `--wait[=DURATION]`:等 jail 就绪后再进入(见下文"jail 未启用或尚未就绪时");默认不等待。
- 无 `COMMAND`:打印用法,退出 2。
- 退出码:jail-run 自身失败用 125(未启用、持有者不可用、校验失败、等待超时);命令不可执行 126、找不到 127;进入后 `exec` 应用,退出码与信号由应用决定(信号终止由调用方按 128+n 观察)。这样调用方能把"jail 没开"和"应用自己失败"区分开。

**pid 文件:** 默认 `$XDG_RUNTIME_DIR/sbm-jail.pid`(即 `/run/user/<uid>/sbm-jail.pid`;`XDG_RUNTIME_DIR` 未设置时回退到 `/run/user/<uid>`),按 `getuid()` 解析,不写死 uid;`JAIL_PIDFILE` 可覆盖。桌面应用写入 JSON:

```json
{"version":1,"holder_pid":1234,"sbm_pid":5678,"created":1734000000000000000,"netns":"net:[4026531992]"}
```

`jail-run` 解析时 JSON 优先并校验 `version`:遇到不认识的版本提示"请升级 jail-run"并以 125 退出;内容是纯整数则按旧格式处理(兼容迁移期的手工文件),此时跳过 `version` 与 netns 一致性校验,但**仍要做上面的 uid_map 校验**:identity 映射的旧持有者会被明确拒绝,不会误入。

**校验顺序**(任一失败即以 125 退出,并给出可执行的下一步;绝不降级到宿主命名空间执行命令):

1. pid 文件可读且格式有效,`version` 受支持;
2. `/proc/<holder_pid>` 存在;不存在时报"持有者已消失,pid 文件陈旧";
3. `/proc/<holder_pid>` 属主是当前 uid;不是时报"持有者属于其他用户,这是别人的 jail"并拒绝;
4. `readlink /proc/<holder_pid>/ns/net` 与自身 netns 不同(拒绝宿主命名空间);
5. pid 文件记录的 `netns` 与当前一致(防 pid 复用);
6. 读 `/proc/<holder_pid>/uid_map`,确认当前 uid 被映射为 0(本应用的持有者用 `--map-root-user`);不满足时报"该命名空间不是 sbm 托管的 jail"并以 125 退出,不进入(sing-box 自带 `unshare` 类型的持有者是 identity 映射,不适用);
7. 读 `/proc/<holder_pid>/net/dev`,确认 `tun0` 已存在(实测能直接看到 jail 内的 `lo` + `tun0`,不需要 `ip`,也不需要进入命名空间);
8. 无外部依赖需要预检:实现是单线程 C 二进制,只用 libc。

**jail 未启用或尚未就绪时:** 一律**不执行命令**,默认**立即失败退出**,不等待、不降级到宿主命名空间(降级等于静默漏出,比报错更糟)。三类状态分开报:

| 状态 | 判定 | 提示 |
|---|---|---|
| 未启用 / sbm 未运行 | pid 文件不存在 | "jail 未启用或 sbm 未运行" |
| 启用但持有者没了 | pid 文件在、`/proc/<holder>` 不在 | "持有者已消失,pid 文件陈旧" |
| 启用但尚未就绪 | 持有者在、netns 匹配、`tun0` 未 up(sing-box 重启的数秒窗口) | "jail 尚未就绪" |

需要"等 jail 起来再启动"(登录自启的应用等)时用显式的 `--wait`:

- 轮询 pid 文件 + 持有者 + `tun0`,间隔 500ms;首次向 stderr 打印一行提示,之后静默,就绪后进入。
- `--wait` 不带时长则一直等;`--wait=<时长>` 到点以 125 退出。
- 等待期间不进入命名空间、不持有资源;它只解决"启动时刻还没就绪",不解决 sbm 重启后命名空间更替(旧应用被困是已知限制)。
- `sbm-jail.disabled` 标记(已实现):Linux 桌面在开关关闭时写 `$XDG_RUNTIME_DIR/sbm-jail.disabled`(内容为时间戳),开关打开时删除;只有 Linux 桌面读写它,服务模式不碰。jail-run 在 pid 文件缺失时据此区分"jail 已在桌面应用中关闭"(立即 125,带 `--wait` 也不等待)和"jail 未启用或 sbm 未运行"。桌面退出路径不改这个标记——它反映的是开关设置,不是进程是否在跑。

**执行(单进程 C,已用原型实测):** 写私有 resolv.conf(`nameserver 172.20.0.2` + `options timeout:3 attempts:2`,`JAIL_DNS` 可覆盖),临时文件优先放 `$XDG_RUNTIME_DIR`(每用户独立),不可用时才回退 `/tmp` 且文件名带 uid;然后在同一进程里依次:

1. `setns(/proc/<holder>/ns/user, CLONE_NEWUSER)`(只有单线程进程能成功)→ `setresgid(0)` / `setresuid(0)`:持有者用 `--map-root-user`,外部 uid 在其中映射为 0,于是成为该命名空间的 root;
2. `setns(/proc/<holder>/ns/net, CLONE_NEWNET)` 进入 jail 网络命名空间;
3. `unshare(CLONE_NEWNS)` + `mount(NULL, "/", NULL, MS_REC|MS_PRIVATE, NULL)` + `mount(resolv, "/etc/resolv.conf", NULL, MS_BIND, NULL)`:只在本次挂载命名空间里替换解析器;
4. `unshare(CLONE_NEWUSER)`,写 `/proc/self/setgroups` = `deny`、`/proc/self/uid_map` = `<uid> 0 1`、`/proc/self/gid_map` = `<gid> 0 1`,把应用映射回真实 uid/gid(文件属主随之正确);
5. `setresgid(<gid>)` / `setresuid(<uid>)` 后 `execvp(COMMAND, ARGS...)`。

`exec` 之后 jail-run 不再存在:退出码与信号自然透传,不需要信号转发;bind mount 之后可以立刻 `unlink` 临时 resolv.conf(挂载仍持有 inode),因此也不需要退出时清理。`/etc/resolv.conf` 在多数系统上是符号链接(本机指向 `/run/systemd/resolve/stub-resolv.conf`),`mount(MS_BIND)` 会挂在链接目标上,原型已实测可用;目标不存在或不可写时报错退出。

**分发:** `desktop/cmd/stage` 在 linux/amd64 与 linux/arm64 目标用 C 工具链编译 `cmd/jail-run/jailrun.c`,输出到 `desktop/resources/<os>-<arch>/jail-run`;非 Linux 目标不构建,`build.sh` 不改(Web UI / CLI 不分发)。MyGo 打包已实测:`jail-run` 随 `sbm` 一起被复制到可执行文件旁边,进入 tar.gz、deb(`/opt/sbm-gui/jail-run`)、rpm(同路径),`install.sh` 装到 `~/.local/sbm-gui.app/jail-run`。

**安装**(桌面应用、Linux、开关开启时,在启动对账里执行):

- **每个用户各自一份**:由该用户自己的 sbm 桌面应用安装到该用户的 `~/.local/bin/jail-run`。多用户系统上每个用户运行自己的桌面应用、各自安装一份即可全部覆盖,不需要 root。
- **不做系统级安装**:不往 `/usr/bin`、`/usr/local/bin` 写。jail 命名空间、pid 文件(`/run/user/<uid>/`)与持有者都是 per-uid 的,系统级二进制不带来额外能力;MyGo 的 `linux.command` 也只为应用本身建链接,没有给任意资源建系统链接的入口。要一份系统级供所有用户共用时,作为可选增强单独打包(见第 11 节)。
- **跨用户不可用**:其他用户即使拿到 `jail-run` 也进不去别人的 jail,属主校验会先报"持有者属于其他用户"。
- 源文件定位:优先环境变量 `SBM_JAIL_RUN_SOURCE`(由 `desktop/manager.go` 启动内置 sbm 时传入),否则取 `os.Executable()` 同目录的 `jail-run`;两者都没有时,启用开关报错"未找到 jail-run 组件"。
- 目标:`~/.local/bin/jail-run`,目录不存在则创建;写入用同目录临时文件 + `rename`,权限 0755。
- 标记文件 `~/.local/bin/.sbm-jail-run.json`(version=安装它的 sbm 版本、sha256、installed_at、source):sha256 一致则跳过,不一致(升级)则覆盖;version 只用于排查,是否重装以 sha256 为准。
- 目标已存在但没有标记文件(用户自己的脚本):先备份为 `~/.local/bin/jail-run.pre-sbm`(备份已存在则不覆盖),再安装,并在日志与设置页提示。
- 不擅自修改 PATH;`~/.local/bin` 不在 PATH 时提示用户自行加入,设置页同时显示绝对路径。
- 关闭功能或卸载应用时不删除已安装的 `jail-run`,避免破坏用户脚本和桌面项;设置页显示安装路径与版本。

**不做:** 不解析 sbm 配置、不创建命名空间、不写 pid 文件;不依赖 `nsenter`、`unshare`、`bwrap`、`ip`、`mount`;未启用或校验失败时**绝不降级到宿主命名空间执行命令**,也不默认等待。

## 7. 已验证的兼容性

| 检查 | 结果 |
|---|---|
| `default` + `path` + `nsenter -t <holder> -U --preserve-credentials` 能建 tun | 通过,`tun0` 出现在 jail 命名空间 |
| sing-box 重启后同一应用进程自动恢复 | 通过:停止期间 `http=000`,新实例起来后恢复 `http=200`,netns 编号不变 |
| 不加 nsenter 前缀 | 失败:`set netns ... operation not permitted` |
| sbm 的进程识别能否接受 nsenter 包装的 sing-box | 可接受:`exe` 是真实 sing-box 路径,`cwd` 是工作目录,`cmdline` 是真实参数,属主是用户,能收到 SIGTERM |
| 宿主与局域网应用不受影响 | sing-box 的 netns 仍是宿主;mixed 入站在宿主网络监听,宿主应用经它访问正常;宿主无 tun0、无 2022/900x 策略规则;宿主 `172.20` 路由是 docker 网桥,与 jail 的 `/30` 无关 |
| 命名空间引用计数 | 杀掉持有者后,里面的应用仍在同一 netns,说明命名空间不会立即销毁(此项原记录写着"`lo` 仍 UP",后在运行实例上复测发现 `lo` 实际是 DOWN 且无地址,已改由 `jail-run` 启用) |
| 看门狗 | 父进程被 `kill -9` 后约 0.3 秒退出 |
| `nsenter -t <holder> -U --preserve-credentials` 进入 root 映射持有者 | 通过:进入后 `uid=0`、`CapEff=000001ffffffffff`,宿主 netns 不变(sing-box 启动路径的依据) |
| `nsenter -t <holder> -U`(默认) | 失败:`setgroups 失败: 不允许的操作`(非特权 userns 的 setgroups=deny) |
| 只进 netns(`nsenter -t <holder> -n`) | 失败:`重新关联到名字空间 ns/net 失败: 不允许的操作` |
| identity 映射持有者(`--map-user`) | 进入后 `uid=1000`、`CapEff=0`,无法 `unshare --mount` / `mount`,不能覆盖 `/etc/resolv.conf` |
| `/proc/<holder>/net/dev` 查 `tun0` | 通过:直接看到 jail 内的 `lo` + `tun0`,不需要 `ip`,也不需要进入命名空间 |
| jail-run 原型(C,单进程) | 通过:真实 uid/gid、`CapEff=0`、jail netns、`/etc/resolv.conf` 被覆盖、退出码透传(42)、宿主无残留挂载 |

以上实测中,前几行来自本机 sbm 的原实验;后几行(进入持有者的能力、`/proc/<holder>/net/dev`、jail-run 原型)是本轮用独立持有者与原型验证的。桌面应用路径(`--internal-desktop`、`NewDesktopProcessManager`、TUN helper 分支)仍需在第 9 节验收时复测。

**未验证:** 局域网客户端经 `0.0.0.0:10808` 的访问(只测了宿主上的 `127.0.0.1`)。
**已知限制:** sing-box 在持有者的用户命名空间里是 uid 0,但对宿主的初始用户命名空间没有能力,因此绑定 1024 以下端口会失败。当前 10808/9091 不受影响;若以后启用网关模式并让 DNS 监听 53,需要另行处理。

## 8. 代码改动清单

| 文件 | 改动 |
|---|---|
| `internal/daemon/jailnetns_linux.go`(新增) | `Start()`(起 `unshare --user --map-root-user --net --` 加看门狗脚本,成功后删除 disabled 标记)、`Pid()`、`Path()`、`Stop()`、`Disable()`(停持有者、清理 pid 文件并写 disabled 标记)、`SetDisabled()`、`CleanupStale()`、`JailSupported()` |
| `internal/daemon/jailnetns_other.go`(新增) | 非 Linux 返回"不支持" |
| `internal/daemon/process.go` | `start()` 在 `jailAvailable && 开关开启` 时用 nsenter 包装;`stop()` 与退出路径保证先停 sing-box 再停持有者;仅 Linux 桌面启动时调用对账;`jail-tun` 不触发 TUN helper;`recoverProcess` 在桌面模式(所有平台,属 4.1)改为"发现上一实例仍在运行就停掉",服务模式保持接管 |
| `cmd/sbm/main.go` | 桌面退出路径已有 `StopDesktopCore`,补上"再停持有者、删 pid 文件";服务模式不动 |
| `internal/daemon/process_unix.go` | `detachProcess` 在 `pm.desktop` 时增加 `Pdeathsig: syscall.SIGKILL`(4.1) |
| `internal/daemon/process_windows.go` | 桌面模式下为内核建 Job Object 并设 `KILL_ON_JOB_CLOSE`,复用 `startWindowsTunJob` 的做法;注意不要与 TUN runner 的 job 重叠 |
| `internal/storage/models.go` | Settings 增加开关字段(例如 `JailNetns bool`);`NormalizeSettings` / `ValidateSettings` 不为它新增校验 |
| `internal/api/router.go` | `updateSettings` 仅在 `jailAvailable` 时保存该字段;否则覆盖为 `false` 且**不返回 400**;设置备份导入与恢复路径同样覆盖;启用时校验用户命名空间可用与 jail-run 组件存在(无外部依赖需要预检) |
| `internal/builder/singbox.go` | `jailAvailable` 且开关开启时注入 `network_namespaces` 与 `jail-tun` 入站;其他情况不注入 |
| `internal/api/config_patch_policy.go` | 仅 `jailAvailable` 且开关开启时,补丁里出现 `network_namespaces` 或同名 tun 入站就拒绝,提示改用开关;其他模式不加新规则 |
| `internal/api/desktop_jail.go`(新增) | `GET /api/desktop/jail`(仅桌面注册,与 `/api/desktop/tun` 同类):返回 `{available, enabled, reason}`;前端不依赖共享 settings 接口里的字段 |
| `web/src/pages/Settings.tsx` | 用 `useDesktopMode()` 叠加 `GET /api/desktop/jail` 的 `available` 渲染开关与说明;服务模式不请求该接口 |
| `cmd/jail-run/jailrun.c`(新增) | 单线程 C:参数解析、pid 文件解析与 `version` 校验、持有者校验(属主不符与"已消失"分开报)、读 `/proc/<holder>/net/dev` 查 `tun0`、`--wait` 轮询、`setns`(userns→netns)→`setresuid(0)`→启用 jail 内 `lo`(`SIOCSIFFLAGS` 加 `IFF_UP`)→`unshare(CLONE_NEWNS)` + `MS_REC|MS_PRIVATE` + bind mount `/etc/resolv.conf`→`unshare(CLONE_NEWUSER)` 写 `setgroups=deny`/`uid_map`/`gid_map` 映射回真实 uid→`setresuid`/`setresgid`→`execvp`;任何失败都以 125 退出,绝不降级到宿主命名空间执行 |
| `internal/daemon/jailrun_linux.go`(新增) | `InstallJailRun(version)`(源定位、安装到当前用户的 `~/.local/bin`、原子写入、标记文件含 version/sha256、备份)、`JailRunTarget()`、`ValidateJailRun()`(校验源文件存在且可执行;实现无外部依赖) |
| `internal/daemon/jailrun_other.go`(新增) | 非 Linux 返回"不支持" |
| `desktop/cmd/stage/main.go` | linux 目标额外用 C 工具链编译 `cmd/jail-run/jailrun.c` 到 `desktop/resources/<os>-<arch>/jail-run`(amd64/arm64 交叉编译,建议静态链接);非 Linux 目标不构建 |
| `desktop/manager.go` | 启动内置 sbm 时用环境变量 `SBM_JAIL_RUN_SOURCE` 传入 `jail-run` 路径 |

`jail-run` 的实现、分发与安装见 6.1:它读 `/run/user/<uid>/sbm-jail.pid`,新方案继续写这个文件(格式改为 JSON,兼容纯整数);**只有 Linux 桌面且开关开启时才写**,其他模式不碰该文件。

## 9. 验收测试

以下除第 9 条外都在 **Linux 桌面应用**里做(`sbm --internal-desktop <数据目录>`);第 9 条在 macOS 上验证 4.1;22–24 条验证"其他模式零改动"。

1. 开启功能 → 应用配置 → `ls /run/user/<uid>/sbm-jail.pid` 有内容,`/proc/<pid>/ns/net` 存在。
2. `jail-run -- ip -br link` 只有 `lo` 和 `tun0`;`jail-run -- cat /etc/resolv.conf` 为 `nameserver 172.20.0.2`。
3. `jail-run -- dig @8.8.8.8 chatgpt.com +short` 返回 `198.18.x.x`;`dig @127.0.0.53` 连接被拒绝。
4. 在 jail 里跑一个持续请求的循环,应用配置三次:每次断网数秒后恢复,**进程不重启**。
5. 宿主上 `curl --socks5-hostname 127.0.0.1:10808` 正常;宿主 `ip route`、`ip -4 rule`、`ip -br link` 前后不变。
6. 重启桌面应用后:持有者重建、配置里的 path 更新、sing-box 起来、`jail-run` 可用。
7. `kill -9` 桌面应用后(Linux):sing-box 与命名空间持有者都应消失;再次启动能恢复。
8. 关闭窗口、正常退出桌面应用后:sing-box 消失,不再有残留实例(4.1)。
9. macOS 上 `kill -9` 桌面应用:预期 sing-box 仍存活,下次启动时被停掉并重启。这一条没有实测。
10. 关闭功能 → 配置里不再有 `network_namespaces` 和 `jail-tun`,持有者停止、pid 文件删除、`sbm-jail.disabled` 写入,`jail-run` 报"jail 已在桌面应用中关闭"。
11. 同一数据目录改用服务模式启动:设置页没有该开关;`PUT /api/settings` 带 `jail_netns: true` **不报错**、字段被覆盖为 `false`;生成的配置里没有 `network_namespaces` / `jail-tun`;sing-box 不带 nsenter 前缀;`/run/user/<uid>/sbm-jail.pid` 不被读写;管理器退出后 sing-box 仍在运行且下次启动能接管。

12. Linux 桌面包里存在 `jail-run`;macOS / Windows 包里没有,且不影响启动。
13. 启用开关后 `~/.local/bin/jail-run` 被安装(0755),`~/.local/bin/.sbm-jail-run.json` 记录版本与 sha256;升级 sbm 后二进制被刷新。
14. 已有的手工 `jail-run` 脚本被备份为 `jail-run.pre-sbm`,内容未被破坏。
15. `jail-run -n -- ip -br link` 打印将要执行的动作;无 pid 文件、持有者消失、pid 复用、属主不符、`tun0` 未起时各自给出明确错误并以 125 退出;命令不存在或不可执行时分别以 127 / 126 退出;在卸载了 `bubblewrap`、`iproute2` 且没有 `nsenter` / `unshare` 的机器上仍可用(零外部依赖)。
16. 关闭功能后 `jail-run` 仍在;此时执行它立即以 125 退出并提示"jail 已在桌面应用中关闭"(有 disabled 标记),不执行命令;删掉标记后应提示"jail 未启用或 sbm 未运行"。

17. 多用户:用户 A、B 各自启用功能,各自的 pid 文件、持有者、命名空间互不干扰,各自的 `~/.local/bin/jail-run` 都能用。
18. 用户 B 对用户 A 的 pid 文件或持有者执行 `jail-run`:明确报"持有者属于其他用户",不进入命名空间。
19. 用户 A 升级应用后,A 的 `~/.local/bin/jail-run` 被刷新,B 的不受影响。
20. jail 未启用(pid 文件不存在)时:`jail-run -- true` 立即以 125 退出,不执行命令、不等待、不降级到宿主命名空间。
21. `--wait`:在 sing-box 重启、`tun0` 暂未起的窗口内,`jail-run --wait -- <命令>` 等到就绪后进入并运行;`--wait=1s` 超时以 125 退出;等待期间只打印一行提示。
22. macOS / Windows 桌面应用:设置页没有该开关,`GET /api/desktop/jail` 返回 `available: false`;生成的配置没有 `network_namespaces` / `jail-tun`;没有 pid 文件;不安装 `jail-run`;4.1 的生命周期绑定仍然生效。
23. 设置备份跨模式互导:桌面导出(开关开启)→ 服务模式导入,不报错且字段为 `false`;反向亦然;既有备份恢复流程不受影响。
24. 同机两个实例(Linux 桌面 jail 开启 + 另一数据目录的服务模式):服务模式不读、不写、不删 `/run/user/<uid>/sbm-jail.pid`,桌面 jail 不受影响。

## 10. 回滚

1. 在桌面应用的设置里关闭开关,sbm 重新渲染并重启 sing-box(不带 netns)。
2. 删除 `/run/user/<uid>/sbm-jail.pid`(按当前用户)。
3. 删除已安装的 `~/.local/bin/jail-run` 与 `~/.local/bin/.sbm-jail-run.json`;若存在 `jail-run.pre-sbm` 且想回到手工脚本,把它改回 `jail-run`。

从补丁方案迁移时:先删除补丁里 `network_namespaces` 和 `jail-tun` 两条(保留原有的 3 条),再开启开关。

## 11. 风险与未决项

| 项 | 说明 |
|---|---|
| Web UI / 服务模式 | 零改动是硬约束:不读不写 pid 文件、设置字段恒 `false` 且不报错、备份互导不受影响、builder 与补丁策略不加新规则、CLI 产物不含 `jail-run`;验收见第 9 节 11、23、24 条 |
| 桌面 TUN helper 与 `jail-tun` | helper 用 `Credential` + `AmbientCaps` 在另一棵进程树启动内核,与 nsenter 前缀冲突;启用 jail 时必须绕开 helper。宿主 tun 与 `jail-tun` 同时存在未验证 |
| 桌面数据目录限制 | 桌面模式要求单机配置(`DeploymentRole == "desktop"` 且网关未启用),jail 只在这个前提下提供 |
| 桌面应用重启后旧应用被困 | 引用计数导致旧命名空间存活但无 tun;需要重启应用。这是不泄漏的代价,与现状一致 |
| 配置渲染与 pid 的时序 | 必须在渲染前创建持有者,否则 path 为空;失败时要回滚到不启用状态并报错 |
| 端口 53 | 开启网关模式并让 DNS 监听 53 会因用户命名空间缺能力而失败 |
| `stack: "system"` | 未测 |
| 局域网客户端 | 未直接测;判断不受影响 |
| 持有者脚本 | 用外部 `unshare` 命令而不是 Go 的 `SysProcAttr` 加 `Cloneflags`,以避开 Go 在 fork 与用户命名空间上的边界情况;看门狗用轮询而非 `PR_SET_PDEATHSIG` |
| macOS 上 `kill -9` 桌面应用 | 没有等价的内核机制,sing-box 会成为孤儿,直到下次启动时被对账停掉。这段时间里它仍在代理,但无人管理 |
| Windows Job Object 与 TUN runner 的 job | TUN runner 已经用 Job Object 管它启动的内核;新的全局 job 不能与它同时作用于同一个进程,否则关闭顺序会互相干扰。实现时要按"是否走 TUN runner"分支,且只在桌面模式启用 |
| `Pdeathsig` 的触发条件 | Linux 的 `Pdeathsig` 在创建子进程的那个**线程**退出时触发。Go 的运行时可能回收该线程,存在误杀风险。若观察到 sing-box 无故退出,改用"持有者看门狗 + 对账"替代 |
| `jail-run` 无外部依赖 | 单线程 C 二进制,自己完成 setns / unshare / mount / 写 uid_map,不需要 `nsenter`、`unshare`、`bwrap`、`ip`、`mount`,只需 libc。sing-box 侧仍用 `nsenter -U --preserve-credentials`(已实测 root + 全能力) |
| MyGo 打包(已实测) | 用占位二进制跑 `go tool mygo build -skip-build-command -platform linux/amd64`:"Copied 3 resources next to the executable";`jail-run` 进入 tar.gz(0755)、deb(`/opt/sbm-gui/jail-run`,0755)、rpm(同路径);`install.sh` 装到 `~/.local/sbm-gui.app/jail-run`,`~/.local/bin` 只为 `linux.command` 建链接。结论:sbm 用 `os.Executable()` 同目录定位即可,不需要 `go:embed` |
| 覆盖用户已有的 `jail-run` | 目标已存在且无标记文件时先备份 `jail-run.pre-sbm` 再安装;不删除、不改 PATH |
| pid 文件格式变更 | 新格式是 JSON;`jail-run` 必须兼容纯整数旧格式,否则迁移期的手工脚本会失效 |
| 系统级安装(可选增强) | 默认不往 `/usr/bin`、`/usr/local/bin` 写;MyGo 的 `linux.command` 只为应用本身建链接,没有给任意资源建系统链接的入口。若要一份系统级供所有用户共用,需在 release 里单独打一个小包安装 `/usr/bin/jail-run` 并声明依赖,代价是额外的打包与升级路径、跨用户版本漂移、与用户自己的 `jail-run` 撞名 |
| 多用户 | jail 命名空间、pid 文件(`/run/user/<uid>/`)、持有者都是 per-uid 的,`jail-run` 由各用户自己的桌面应用安装到各自的 `~/.local/bin`;跨用户进入会被内核拒绝(setns 要求 euid 等于该用户命名空间的 owner),这一点按内核规则推断,未用第二个用户实测 |
| `jail-run` 的 uid 映射(已定) | 保持持有者 `--map-root-user`;jail-run 自己 `setns` 进持有者 userns 后 `setresuid(0)`(持有者把外部 uid 映射成内部 0),建 mount ns + bind mount,再 `unshare(CLONE_NEWUSER)` 写 `setgroups=deny`/`uid_map`/`gid_map` 把应用映射回真实 uid 后 exec。identity 映射持有者已实测不可行:进入后非 root,exec 清空能力,无法建 mount ns。备选:Go + `nsenter`/`unshare` 多阶段 re-exec 可行但链路更长,且要自己写 map(shell 重定向会被 procfs 拒绝,必须 `open(O_WRONLY)` 不带 `O_CREAT`) |
| C 工具链与交叉编译 | `jail-run` 用 C 写,`desktop/cmd/stage` 需要为 linux/amd64 与 linux/arm64 交叉编译(本机有 gcc/clang/zig;CI 需装交叉工具链或用 `zig cc`)。建议静态链接,避免目标系统 glibc 版本差异 |
| 设置备份跨模式互导 | 设置备份可在 CLI 与桌面之间互导(`TestSettingsBackupAcrossCLIAndDesktop`);该字段在非 `jailAvailable` 模式必须静默覆盖为 `false`,不能返回 400,否则会破坏既有备份恢复 |
| pid 文件是 per-uid 而非 per-data-dir | `/run/user/<uid>/sbm-jail.pid` 不区分数据目录;同机另一数据目录的服务模式实例绝不能读写或删除它,否则会踩掉桌面 jail |
| 4.1 与 jail 的平台范围不同 | 4.1 是桌面通用(所有平台),jail 只在 Linux 桌面;实现时不要把 4.1 收窄到 Linux,也不要把 jail 的门控漏到非 Linux 桌面 |
| 对账误杀持有者 | 启动对账只在能确认持有者由本应用创建(记录里的 sbm pid 与启动时间匹配)时才杀;无法确认归属(纯整数旧格式、sing-box 自带 `unshare` 持有者)时只删 pid 文件、不杀进程 |
| 旧格式 pid 文件与 uid 映射 | jail-run 兼容读取纯整数 pid 文件,但进入前要求持有者 `uid_map` 把当前 uid 映射为 0;identity 映射的旧持有者会被明确拒绝,不会误入 |
