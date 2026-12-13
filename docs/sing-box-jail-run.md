# sing-box 网络命名空间 jail 与 jail-run

状态:已在测试环境验证。

| 项目 | 版本或值 |
|---|---|
| sing-box | 1.14.7(编译标签含 `with_gvisor`) |
| 内核 | 7.0.0-44-generic |
| bubblewrap | 0.9.0 |
| nsenter | util-linux 2.39.3 |
| sbm | `main` 分支（v0.5.1 之后） |
| 内核参数 | `kernel.unprivileged_userns_clone=1`,`kernel.apparmor_restrict_unprivileged_userns=0` |

## 1. 要解决的问题

用 ProxyBridge 的 cgroup 方式启动 `ChatGPT (xray)` 时,应用无法正常使用。原因有两个:

1. ChatGPT 是 Chromium 内核,启动后自己向 systemd 申请了 `app-org.chromium.Chromium-<pid>.scope`,主进程、NodeService 和它的子进程 `codex` 被移出 ProxyBridge 的 slice。这些进程直连外网。
2. 它们的 DNS 经 `127.0.0.53` 由 systemd-resolved 代查,拿到的是被污染的地址。`codex` 的连接停在 `SYN-SENT`,对应日志里的 `Timed out waiting for MCP response to getAuthStatus` 和 `WebSocket was closed before the connection was established`。

目标:分流规则和 DNS 全部由 sing-box 处理,jail 只负责保证应用的所有流量都进入 sing-box。

## 2. 方案

```
                   用户态网络命名空间(只有 lo 和 tun0)
应用(jail-run) ──►  tun0 ──► sing-box 的 tun 入站 "jail-tun" ──► 路由规则 / DNS / fakeip / 出站
```

- sing-box 1.14 的 tun 入站有 `netns` 字段,可以把 tun 设备建在指定的网络命名空间里。`network_namespaces` 里 `type: "unshare"` 会创建一个无需 root 的新命名空间。
- sing-box 进程本身留在宿主网络命名空间,出站连接从宿主发出。只有 tun 设备在 jail 里。实测:sing-box 的 netns 与宿主相同,jail 的 netns 不同。
- 应用进入命名空间后没有别的出口。sing-box 停止时,命名空间里只剩 `lo`,没有路由。
- DNS 由 tun 入站的 `dns_mode: hijack` 接管。发往任意地址的 53 端口查询(UDP 和 TCP)都由 sing-box 应答,返回 fakeip(`198.18.0.0/15`)。

### 组成

| 部分 | 作用 | 位置 |
|---|---|---|
| sbm 高级配置补丁 | 在生成的配置里加 `network_namespaces` 和 `jail-tun` 入站 | sbm 面板,已发布补丁的第 4、5 条 |
| `jail-run` | 进入命名空间,把应用的 uid 映射回自己,覆盖 `/etc/resolv.conf`,然后运行命令 | `~/.local/bin/jail-run`,全文见附录 |
| pid 文件 | 记录持有命名空间的进程 | `/run/user/1000/sbm-jail.pid`,由 sing-box 写入 |

## 3. 前提

- Linux 内核允许非特权用户命名空间。上表的两个内核参数在本机已满足。启用了 AppArmor 限制的系统上需要放开,否则无需 root 的方式不可用。
- sing-box 1.14.0 或更高。`netns`、`network_namespaces` 和 `dns_mode` 都是 1.14.0 新增。
- 已安装 `bwrap` 和 `nsenter`。
- sbm 以普通用户运行(单元文件里没有 `ProtectSystem`),`/run/user/1000` 可写。

## 4. 配置:sbm 补丁

### 4.1 必需的两条

追加到已发布补丁数组的**末尾**,不要替换已有的操作。

```json
[
  {"op":"add","path":"/network_namespaces","value":[{"type":"unshare","tag":"jail","pid_file":"/run/user/1000/sbm-jail.pid"}]},
  {"op":"add","path":"/inbounds/-","value":{"type":"tun","tag":"jail-tun","interface_name":"tun0","netns":"jail","address":["172.20.0.1/30"],"auto_route":true,"stack":"gvisor","dns_mode":"hijack"}}
]
```

| 字段 | 含义 |
|---|---|
| `network_namespaces[].type: "unshare"` | sing-box 创建新的用户命名空间和网络命名空间,无需 root |
| `pid_file` | 持有命名空间的进程的 PID。`jail-run` 通过它进入命名空间 |
| `inbounds[].netns: "jail"` | tun 设备建在这个命名空间里 |
| `address: 172.20.0.1/30` | tun 地址。`jail-run` 把 DNS 设为同网段的 `172.20.0.2` |
| `stack: "gvisor"` | 只测了这一种栈 |
| `dns_mode: "hijack"` | 接管命名空间内的 53 端口流量 |

当前已发布补丁共 5 条:前 3 条是原有操作(`.cn` 直连、`pp-socks` 出站、自定义规则集路由),后 2 条是上面这两条。

### 4.2 发布

1. 面板里「配置审阅与发布」展开「高级配置补丁」。
2. 把上面两个对象追加到数组末尾,点「保存并预览」,确认差异只多了 `network_namespaces` 和 `jail-tun`。
3. 点「校验并发布补丁」,再「确认发布」。

发布会重启 sing-box。sbm 在校验或启动失败时会回滚到发布前的配置。

### 4.3 可选:禁止 jail 访问局域网

没有这条规则时,jail 内的应用能访问局域网和宿主上的私有地址。原因是路由规则 `geosite-private` 和 `geoip-private` 指向可选择 `DIRECT` 的「私有网络」选择器,sing-box 可以从宿主命名空间直连。

要禁止,追加:

```json
[
  {"op":"insert_after","select":"$.route.rules[?@.action == \"hijack-dns\" && @.protocol == \"dns\"]","value":{"inbound":["jail-tun"],"ip_is_private":true,"action":"reject"}}
]
```

规则必须在 `hijack-dns` **之后**。放在它之前会拒绝掉发往私有地址的 DNS 查询。

已验证:

- sbm 自己的补丁引擎(`configpatch.Parse` 和 `ApplyWithChanges`)能应用它,规则落在 `route.rules` 的第 2 位,紧跟 `hijack-dns`。
- 在独立的 sing-box 实例中,加入这条规则后无法访问测试用的局域网地址,公共站点仍可访问,发往私有 DNS 地址的查询仍被劫持并返回 fakeip。

**这条规则未在运行中的 sbm 实例上发布验证。** 也未验证它与改写到私有地址的域名规则能否同时使用。

## 5. jail-run

### 用法

```
jail-run [-n] -- 命令 [参数...]
```

| 选项或变量 | 含义 |
|---|---|
| `-n` | 只打印将要执行的命令,不执行 |
| `JAIL_PIDFILE` | pid 文件路径,默认 `/run/user/<uid>/sbm-jail.pid` |
| `JAIL_DNS` | jail 内使用的 DNS,默认 `172.20.0.2`(tun 地址加 1) |

示例(实测过的形式):

```
jail-run -- /usr/lib/chatgpt/ChatGPT --ozone-platform=wayland
```

`/usr/bin/chatgpt` 只是转调同目录的 `ChatGPT`,换成 `chatgpt` 应当等价,但我只测了完整路径。

### 它做了什么

1. 读 pid 文件,检查持有者进程存在、属于自己、网络命名空间与宿主不同,并且命名空间里已有 `tun0`。任何一项不满足就退出,不会在宿主网络里运行应用。
2. 生成一个只含 `nameserver 172.20.0.2` 的临时 `resolv.conf`。
3. `nsenter -t <pid> -U --preserve-credentials -n` 进入命名空间。
4. `bwrap --unshare-user --uid <uid> --gid <gid> --dev-bind / / --ro-bind <临时文件> /etc/resolv.conf` 运行命令。

为什么需要 bwrap 这一层:

- 进入 sing-box 创建的用户命名空间后,应用看到的自己是 uid 0。`--unshare-user --uid 1000` 把身份映射回 1000,文件属主也正确。
- 宿主的 `/etc/resolv.conf` 指向 `127.0.0.53`,这个地址在 jail 里不存在。用 `--ro-bind` 只在应用的挂载命名空间里替换它,宿主的文件没有改。
- `--dev-bind / /` 让文件系统和设备保持可见。Wayland 和 D-Bus 的 unix socket 实测可连接。

脚本被信号终止时会删除临时文件(已处理 TERM、INT、HUP)。

## 6. 验证清单

下面是我在已发布补丁后的运行实例上做过的检查。

| 检查 | 命令 | 预期 | 实测 |
|---|---|---|---|
| 补丁生效 | `cat /run/user/1000/sbm-jail.pid` | 一个存活的 PID | 通过 |
| 命名空间内的网卡 | `jail-run -- ip -br link` | 只有 `lo` 和 `tun0` | 通过 |
| 回环 | `jail-run -- ip -br addr` | `lo UNKNOWN 127.0.0.1/8 ::1/128`;`bind`/`connect` 127.0.0.1 与 ::1 成功,`localhost` 解析为 127.0.0.1 | 通过 |
| 身份 | `jail-run -- id -u` | `1000` | 通过 |
| resolv.conf | `jail-run -- cat /etc/resolv.conf` | `nameserver 172.20.0.2` | 通过 |
| DNS 劫持(UDP) | `jail-run -- dig @8.8.8.8 chatgpt.com +short` | `198.18.x.x` | 通过 |
| DNS 劫持(TCP) | 同上加 `+tcp` | `198.18.x.x` | 通过 |
| 宿主解析器不可达 | `jail-run -- dig @127.0.0.53 chatgpt.com` | 连接被拒绝 | 通过 |
| 出口 | `jail-run -- curl https://api.ipify.org` | 与宿主 `curl --socks5-hostname 127.0.0.1:10808` 相同 | 通过 |
| 站点 | `jail-run -- curl -o /dev/null -w '%{http_code}' <url>` | chatgpt.com 200,api.openai.com/v1/models 401,ab.chatgpt.com/v1/initialize 403,github.com 200,www.baidu.com 200 | 通过 |
| 宿主服务不可达 | 从 jail 访问 `127.0.0.1:10808`、`127.0.0.1:9090` | 失败 | `http=000` |
| 信号清理 | `timeout 3 jail-run -- sleep 30` 后看 `/run/user/1000/jail-resolv.*` | 无残留 | 通过 |
| ChatGPT | 独立 `--user-data-dir` 启动 12 秒 | `getAuthStatus`、`config/read`、`thread/list` 正常返回 | 日志里 170 条 `response_routed`,没有 `Timed out`、`connection_failed`、`WebSocket was closed` |

## 7. 行为与限制

| 现象 | 说明 |
|---|---|
| sbm 每次应用配置都会重建命名空间 | sing-box 重启后旧持有进程退出,新命名空间是新的。已在 jail 里运行的应用只剩 `lo`,没有路由,会断网,需要重新用 `jail-run` 启动。实测过 SIGTERM 重启,以及 `kill -9` 后持有进程随之退出 |
| jail 里的 `lo` 由 `jail-run` 启用 | 新建的网络命名空间里 `lo` 是 DOWN 且没有地址,sing-box 创建 `tun0` 时也不会启用它。`jail-run` 在进入命名空间后、丢掉 root 身份前把 `lo` 置 UP,内核自动配上 `127.0.0.1/8` 和 `::1`。这是 jail 自己的回环,与宿主的 `127.0.0.1` 互不相通,宿主上的 sing-box 控制接口和 mixed 入站在 jail 内仍不可达。应用不经 `jail-run` 启动时没有这个保证 |
| 不泄漏的代价是断网 | sing-box 停止后命名空间没有路由。在独立实例上实测:停止 sing-box 后 `curl` 返回 `http=000` |
| pid 文件在 sing-box 停止后仍然存在 | 内容是已不存在的 PID。`jail-run` 会检查进程是否存活,报 `holder ... is gone` |
| sing-box 启动较慢 | 独立实例实测约 6.5 秒,期间在下载规则集。`tun0` 未就绪时 `jail-run` 报 `tun0 is not up` |
| 文件系统 unix socket 不受网络命名空间隔离 | 实测 jail 内能连接 `/run/proxybridge/ctl.sock`(ProxyBridge 的控制 socket),Wayland 和 D-Bus 的 socket 也能连。jail 隔离的是 IP 网络,不是文件系统 |
| 局域网可达 | 没有 4.3 的规则时可访问。见 4.3 |
| 网段重叠 | 测试中宿主的 Docker 网桥与 jail 网段重叠。由于命名空间相互隔离,流量仍正常 |

## 8. 不影响运行实例的测试方法

改补丁前建议先这样测:

1. 复制 `~/.singbox-manager/generated/config.json` 到临时目录。
2. 在副本里删掉 `experimental.clash_api` 和 `cache_file`,把 `mixed-in` 的端口改成别的(例如 18808),避免和运行实例冲突。
3. 加入同样的 `network_namespaces` 和 `jail-tun`,`pid_file` 指向临时目录里的文件。
4. `sing-box check -c 副本`,然后 `sing-box run -c 副本`,等待日志出现 `sing-box started`。
5. 用 `nsenter -t $(cat 临时 pid 文件) -U --preserve-credentials -n -- bwrap ...` 做和第 6 节相同的检查。
6. 结束时 `kill` 该 sing-box,持有进程会随之退出。

实际测试里,前后对比了宿主的 `ip route`、`ip -4 rule`、`ip -br link`,三者都没有变化。

## 9. 排障

| 现象 | 原因 | 处理 |
|---|---|---|
| `jail-run: no /run/user/1000/sbm-jail.pid` | sing-box 没有运行,或补丁未发布 | 检查面板里补丁是否已发布、sing-box 是否在运行 |
| `the namespace holder N is gone` | sing-box 已停止,或重启时没带 jail | 重新启动 sing-box,确认已发布的补丁包含第 4、5 条 |
| `tun0 is not up inside the namespace yet` | sing-box 刚启动,还在下载规则集 | 等几秒再试 |
| 应用启动后突然没有网络 | sbm 刚应用了配置,命名空间已重建 | 关掉应用,用 `jail-run` 重新启动 |
| `nsenter: setgroups 失败` 或 `重新关联到名字空间失败` | 没有使用 `-U --preserve-credentials` | 用 `jail-run`,不要直接 `nsenter -n` |
| 发布补丁失败 | sbm 的校验或健康检查未通过 | sbm 会回滚。看 sbm 日志 `~/.singbox-manager/logs/sbm.error.log` |
| jail 里解析到真实 IP 而不是 `198.18.x.x` | 应用没有走 jail 的 `resolv.conf`,或自带解析器 | 用 `jail-run -- cat /etc/resolv.conf` 确认;自带 DoH 的应用不受 53 端口劫持影响 |

已知但未实测:ChatGPT 是 Electron 应用,若已有一个实例在运行,新启动的进程可能把请求转交给旧实例,新进程就不会在 jail 里。测试时我用了独立的 `--user-data-dir` 来避开这一点。日常使用前先关闭已有的 ChatGPT。

## 10. 和其他方案的区别

| | ProxyBridge cgroup | proxy-jail | 本方案 |
|---|---|---|---|
| 隔离单位 | cgroup 子树 | 网络命名空间,root 创建 | 网络命名空间,无需 root |
| 流量如何进代理 | cgroup 里的 BPF 钩子改写 `connect()` | veth、iptables NAT 和 tun2socks 转成 SOCKS5,再进 sing-box 的 mixed 入站 | sing-box 的 tun 入站直接建在命名空间里 |
| 进程能否绕过 | 迁出 cgroup 就脱离管辖,ChatGPT 已出现 | 不能,命名空间里没有别的出口 | 不能 |
| sing-box 能否区分来源 | 看不到来源进程 | 只看到一个 SOCKS 入站 | 入站是 `jail-tun`,规则可以用 `inbound` 匹配 |
| DNS | 经 `127.0.0.53` 由 systemd-resolved 代查,需要 `LocalDnsViaProxy` 补丁 | 命名空间内自带 DNS 中继 | tun 入站的 `dns_mode: hijack` |
| 额外组件 | ProxyBridge 守护进程 | proxy-jail、tun2socks、sudoers 规则 | `jail-run`、bwrap |

## 11. 回滚与卸载

1. 在面板里把补丁数组的第 4、5 条(以及 4.3 的规则,如果加过)删掉,重新发布。已有的前 3 条不要动。
2. `rm ~/.local/bin/jail-run`。
3. 删除 `/run/user/1000/sbm-jail.pid`(sing-box 重启后也会被覆盖)。

## 12. 没有验证的部分

- 补丁是通过 sbm 面板发布的,发布流程本身我没有走过。我验证过的是:补丁引擎能应用、`sing-box check` 通过、独立实例能运行。
- `systemctl --user stop singbox-manager` 之后 `jail-run` 的行为,没有在运行实例上测。
- `stack: "system"` 没有测,只测了 `gvisor`。
- GPU 加速和音频在 jail 里的表现没有测。
- 4.3 的规则没有在运行实例上发布过。

## 附录 A:jail-run 全文

以 `~/.local/bin/jail-run` 为准,下面是撰写文档时的内容。

```bash
#!/bin/bash
# jail-run [-n] -- COMMAND [ARGS...]
# Runs COMMAND inside the sing-box "jail" network namespace (the one the sbm patch created: tun0 only, no other way out).
#   -n   print what would run and exit
#
# The namespace belongs to the sing-box process: when sbm restarts sing-box it is recreated, so programs started
# before that lose their network and must be started again. That is the price of "no leak".
set -euo pipefail

PIDFILE="${JAIL_PIDFILE:-/run/user/$(id -u)/sbm-jail.pid}"
JAIL_DNS="${JAIL_DNS:-172.20.0.2}"       # the tun address + 1; sing-box hijacks DNS sent here (and to any other address)
DRY=0
[ "${1:-}" = "-n" ] && { DRY=1; shift; }
[ "${1:-}" = "--" ] && shift
[ $# -gt 0 ] || { sed -n '2,8p' "$0" | sed 's/^# \{0,1\}//'; exit 2; }

die() { echo "jail-run: $*" >&2; exit 1; }

[ -r "$PIDFILE" ] || die "no $PIDFILE: is sing-box running with the jail patch?"
HOLDER="$(cat "$PIDFILE")"
case "$HOLDER" in ''|*[!0-9]*) die "bad pid in $PIDFILE";; esac
[ -d "/proc/$HOLDER" ] || die "the namespace holder $HOLDER is gone (stale $PIDFILE): sing-box is not running or restarted without the jail"
# The holder must be the namespace process that sing-box created, not a recycled pid.
[ "$(readlink "/proc/$HOLDER/ns/net")" != "$(readlink /proc/self/ns/net)" ] || die "pid $HOLDER is in the host network namespace: refusing (would not be isolated)"
[ "$(stat -c %u "/proc/$HOLDER")" = "$(id -u)" ] || die "pid $HOLDER is not owned by you"
nsenter -t "$HOLDER" -U --preserve-credentials -n -- ip link show tun0 >/dev/null 2>&1 || die "tun0 is not up inside the namespace yet"

# A private resolv.conf: the app's own resolver would be the host's 127.0.0.53, which does not exist in this namespace.
RES="$(mktemp "${XDG_RUNTIME_DIR:-/tmp}/jail-resolv.XXXXXX")"
trap 'rm -f "$RES"' EXIT
trap 'exit 143' TERM
trap 'exit 130' INT
trap 'exit 129' HUP
printf 'nameserver %s\noptions timeout:3 attempts:2\n' "$JAIL_DNS" > "$RES"

CMD=(nsenter -t "$HOLDER" -U --preserve-credentials -n --
     bwrap --unshare-user --uid "$(id -u)" --gid "$(id -g)" --dev-bind / / --ro-bind "$RES" /etc/resolv.conf --
     "$@")
if [ "$DRY" = 1 ]; then printf '%q ' "${CMD[@]}"; echo; exit 0; fi
# bwrap needs the file until it has mounted it; do not exec, so the trap removes the temporary file afterwards.
"${CMD[@]}"
```
