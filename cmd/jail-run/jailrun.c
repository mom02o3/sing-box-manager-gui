// jail-run —— 在 sbm 托管的 jail 网络命名空间里运行命令。
//
// 用法:jail-run [--wait[=DURATION]] [-n] [--] COMMAND [ARGS...]
//
// 单线程 C 实现,零外部依赖:自己完成 setns / unshare / mount / 写 uid_map。
// Go 多线程无法 setns 进用户命名空间,util-linux 组合又要跨多次 exec 保持能力,
// 所以这里用一个进程走完"进入 → 挂载 → 映射 → exec"。
//
// 退出码:用法错误 2;jail-run 自身失败 125(未启用、持有者不可用、校验失败、等待超时);
// 命令不可执行 126、找不到 127;进入后 exec 应用,退出码与信号由应用决定。
// 任何校验失败都绝不降级到宿主命名空间执行命令。
#define _GNU_SOURCE

#include <ctype.h>
#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <net/if.h>
#include <sched.h>
#include <stdarg.h>
#include <stdbool.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/ioctl.h>
#include <sys/mount.h>
#include <sys/socket.h>
#include <sys/stat.h>
#include <sys/types.h>
#include <time.h>
#include <unistd.h>

#define EXIT_USAGE 2
#define EXIT_FAIL 125
#define EXIT_CANNOT_EXEC 126
#define EXIT_NOT_FOUND 127

#define DEFAULT_DNS "172.20.0.2"
#define POLL_INTERVAL_MS 500
#define PID_FILE_VERSION 1

static const char *program = "jail-run";

static void die(const char *fmt, ...) {
    va_list ap;
    fprintf(stderr, "%s: ", program);
    va_start(ap, fmt);
    vfprintf(stderr, fmt, ap);
    va_end(ap);
    fputc('\n', stderr);
    exit(EXIT_FAIL);
}

static void die_errno(const char *what) { die("%s: %s", what, strerror(errno)); }

static void usage(FILE *out) {
    fprintf(out,
            "用法: %s [--wait[=DURATION]] [-n] [--] COMMAND [ARGS...]\n"
            "\n"
            "在 sbm 托管的 jail 网络命名空间里运行 COMMAND(里面只有 lo 和 tun0)。\n"
            "\n"
            "  -n                只打印将要执行的动作,不进入命名空间\n"
            "  --wait[=DURATION] 等 jail 就绪后再进入;不带时长则一直等,\n"
            "                    DURATION 形如 30、30s、500ms、2m、1h\n"
            "  -h, --help        显示本帮助\n"
            "\n"
            "环境变量:\n"
            "  JAIL_PIDFILE  pid 文件路径(默认 $XDG_RUNTIME_DIR/sbm-jail.pid,\n"
            "                未设置时回退 /run/user/<uid>/sbm-jail.pid)\n"
            "  JAIL_DNS      jail 内使用的 DNS(默认 %s)\n"
            "\n"
            "退出码:2 用法错误;125 jail-run 自身失败;126 命令不可执行;127 找不到命令;\n"
            "进入后 exec 应用,退出码与信号由应用决定。\n",
            program, DEFAULT_DNS);
}

// ---------- 小工具 ----------

static ssize_t read_file(const char *path, char *buf, size_t size) {
    int fd = open(path, O_RDONLY | O_CLOEXEC);
    if (fd < 0) return -1;
    size_t used = 0;
    while (used + 1 < size) {
        ssize_t n = read(fd, buf + used, size - 1 - used);
        if (n < 0) {
            int saved = errno;
            close(fd);
            errno = saved;
            return -1;
        }
        if (n == 0) break;
        used += (size_t)n;
    }
    close(fd);
    buf[used] = '\0';
    return (ssize_t)used;
}

// procfs 的 uid_map/gid_map/setgroups 不接受 O_CREAT,只能 O_WRONLY 打开已存在的文件。
static void write_proc(const char *path, const char *data) {
    int fd = open(path, O_WRONLY | O_CLOEXEC);
    if (fd < 0) die_errno(path);
    size_t len = strlen(data);
    if (write(fd, data, len) != (ssize_t)len) {
        int saved = errno;
        close(fd);
        errno = saved;
        die_errno(path);
    }
    close(fd);
}

static void pidfile_path(char *out, size_t size) {
    const char *env = getenv("JAIL_PIDFILE");
    if (env && *env) {
        snprintf(out, size, "%s", env);
        return;
    }
    const char *runtime = getenv("XDG_RUNTIME_DIR");
    if (runtime && *runtime) {
        snprintf(out, size, "%s/sbm-jail.pid", runtime);
        return;
    }
    snprintf(out, size, "/run/user/%u/sbm-jail.pid", (unsigned)getuid());
}

static void disabled_marker_path(char *out, size_t size) {
    char pidfile[PATH_MAX];
    pidfile_path(pidfile, sizeof pidfile);
    const char *slash = strrchr(pidfile, '/');
    size_t dir = slash ? (size_t)(slash - pidfile) : 0;
    if (dir == 0) {
        snprintf(out, size, "sbm-jail.disabled");
        return;
    }
    snprintf(out, size, "%.*s/sbm-jail.disabled", (int)dir, pidfile);
}

static bool disabled_marker_exists(void) {
    char path[PATH_MAX];
    // 与 sbm 写入的位置对齐：优先 $XDG_RUNTIME_DIR，其次 /run/user/<uid>，再看 pid 文件所在目录
    // （JAIL_PIDFILE 被覆盖时 sbm 仍写前两处）。
    const char *runtime = getenv("XDG_RUNTIME_DIR");
    if (runtime && *runtime) {
        snprintf(path, sizeof path, "%s/sbm-jail.disabled", runtime);
        if (access(path, F_OK) == 0) return true;
    }
    snprintf(path, sizeof path, "/run/user/%u/sbm-jail.disabled", (unsigned)getuid());
    if (access(path, F_OK) == 0) return true;
    disabled_marker_path(path, sizeof path);
    return access(path, F_OK) == 0;
}

static bool read_ns_link(pid_t pid, const char *name, char *out, size_t size) {
    char path[64];
    if (pid == 0)
        snprintf(path, sizeof path, "/proc/self/ns/%s", name);
    else
        snprintf(path, sizeof path, "/proc/%d/ns/%s", (int)pid, name);
    ssize_t n = readlink(path, out, size - 1);
    if (n < 0) return false;
    out[n] = '\0';
    return true;
}

// ---------- pid 文件解析 ----------

struct pidinfo {
    long version;      // 0 表示旧格式(纯整数),未知版本
    long holder_pid;   // 持有者 pid
    char netns[64];    // 记录的网络命名空间,旧格式为空
    bool have_netns;
};

static const char *skip_ws(const char *p) {
    while (*p == ' ' || *p == '\t' || *p == '\n' || *p == '\r') p++;
    return p;
}

// 解析 JSON 字符串(只支持基本转义),p 指向开头的引号。
static const char *parse_string(const char *p, char *out, size_t size) {
    if (*p != '"') return NULL;
    p++;
    size_t used = 0;
    while (*p && *p != '"') {
        char c = *p++;
        if (c == '\\' && *p) {
            c = *p++;
            switch (c) {
            case 'n': c = '\n'; break;
            case 't': c = '\t'; break;
            case 'r': c = '\r'; break;
            default: break; // 其他转义按原字符处理,足够本文件使用
            }
        }
        if (out && used + 1 < size) out[used++] = c;
    }
    if (*p != '"') return NULL;
    if (out && size > 0) out[used] = '\0';
    return p + 1;
}

static const char *parse_long(const char *p, long *out) {
    char *end = NULL;
    errno = 0;
    long value = strtol(p, &end, 10);
    if (end == p || errno != 0) return NULL;
    *out = value;
    return end;
}

static const char *skip_value(const char *p) {
    p = skip_ws(p);
    if (*p == '"') return parse_string(p, NULL, 0);
    if (*p == '{' || *p == '[') {
        char open = *p, close = (open == '{') ? '}' : ']';
        int depth = 0;
        while (*p) {
            if (*p == '"') {
                p = parse_string(p, NULL, 0);
                if (!p) return NULL;
                continue;
            }
            if (*p == open) depth++;
            else if (*p == close) {
                depth--;
                if (depth == 0) return p + 1;
            }
            p++;
        }
        return NULL;
    }
    while (*p && *p != ',' && *p != '}' && *p != ']' && !isspace((unsigned char)*p)) p++;
    return p;
}

// 解析 pid 文件:JSON 优先,纯整数按旧格式处理。
static bool parse_pid_file(const char *text, struct pidinfo *info, char *err, size_t errsize) {
    const char *p = skip_ws(text);
    memset(info, 0, sizeof *info);

    if (*p != '{') {
        // 旧格式:整个文件就是一个 pid。
        const char *q = p;
        while (*q && isspace((unsigned char)*q)) q++;
        if (*q == '\0') {
            snprintf(err, errsize, "pid 文件为空");
            return false;
        }
        const char *start = q;
        while (isdigit((unsigned char)*q)) q++;
        const char *tail = skip_ws(q);
        if (q == start || *tail != '\0') {
            snprintf(err, errsize, "pid 文件格式无效");
            return false;
        }
        info->holder_pid = strtol(start, NULL, 10);
        info->version = 0;
        info->have_netns = false;
        return true;
    }

    p++;
    bool have_holder = false;
    for (;;) {
        p = skip_ws(p);
        if (*p == '}') break;
        if (*p != '"') {
            snprintf(err, errsize, "pid 文件格式无效");
            return false;
        }
        char key[32];
        p = parse_string(p, key, sizeof key);
        if (!p) {
            snprintf(err, errsize, "pid 文件格式无效");
            return false;
        }
        p = skip_ws(p);
        if (*p != ':') {
            snprintf(err, errsize, "pid 文件格式无效");
            return false;
        }
        p = skip_ws(p + 1);
        if (strcmp(key, "version") == 0) {
            p = parse_long(p, &info->version);
            if (!p) {
                snprintf(err, errsize, "pid 文件的 version 无效");
                return false;
            }
        } else if (strcmp(key, "holder_pid") == 0) {
            p = parse_long(p, &info->holder_pid);
            if (!p) {
                snprintf(err, errsize, "pid 文件的 holder_pid 无效");
                return false;
            }
            have_holder = true;
        } else if (strcmp(key, "netns") == 0) {
            p = parse_string(p, info->netns, sizeof info->netns);
            if (!p) {
                snprintf(err, errsize, "pid 文件的 netns 无效");
                return false;
            }
            info->have_netns = info->netns[0] != '\0';
        } else {
            p = skip_value(p);
            if (!p) {
                snprintf(err, errsize, "pid 文件格式无效");
                return false;
            }
        }
        p = skip_ws(p);
        if (*p == ',') {
            p++;
            continue;
        }
        if (*p == '}') break;
        snprintf(err, errsize, "pid 文件格式无效");
        return false;
    }

    if (!have_holder || info->holder_pid <= 0) {
        snprintf(err, errsize, "pid 文件缺少有效的 holder_pid");
        return false;
    }
    if (info->version != PID_FILE_VERSION) {
        snprintf(err, errsize, "pid 文件版本 %ld 不受支持,请升级 jail-run", info->version);
        return false;
    }
    return true;
}

// ---------- 校验 ----------

enum probe_result { PROBE_READY, PROBE_RETRY, PROBE_FATAL };

static bool uid_mapped_to_root(pid_t holder) {
    char path[64];
    snprintf(path, sizeof path, "/proc/%d/uid_map", (int)holder);
    char buf[4096];
    if (read_file(path, buf, sizeof buf) < 0) return false;
    uid_t self = getuid();
    char *line = buf;
    while (*line) {
        char *next = strchr(line, '\n');
        if (next) *next++ = '\0';
        unsigned long inner = 0, outer = 0, count = 0;
        if (sscanf(line, "%lu %lu %lu", &inner, &outer, &count) == 3) {
            if (inner == 0 && outer == (unsigned long)self && count >= 1) return true;
        }
        if (!next) break;
        line = next;
    }
    return false;
}

static bool has_tun0(pid_t holder) {
    char path[64];
    snprintf(path, sizeof path, "/proc/%d/net/dev", (int)holder);
    char buf[8192];
    if (read_file(path, buf, sizeof buf) < 0) return false;
    char *line = buf;
    while (*line) {
        char *next = strchr(line, '\n');
        if (next) *next++ = '\0';
        char *p = line;
        while (*p == ' ' || *p == '\t') p++;
        if (strncmp(p, "tun0:", 5) == 0) return true;
        if (!next) break;
        line = next;
    }
    return false;
}

// 校验顺序与 plan 6.1 一致;RETRY 表示"暂时不可用",--wait 会继续等。
static enum probe_result probe(struct pidinfo *info, char *msg, size_t size) {
    char path[PATH_MAX];
    pidfile_path(path, sizeof path);

    char raw[8192];
    if (read_file(path, raw, sizeof raw) < 0) {
        if (errno == ENOENT) {
            if (disabled_marker_exists()) {
                snprintf(msg, size, "jail 已在桌面应用中关闭");
                return PROBE_FATAL;
            }
            snprintf(msg, size, "jail 未启用或 sbm 未运行(找不到 %s)", path);
            return PROBE_RETRY;
        }
        snprintf(msg, size, "无法读取 pid 文件 %s: %s", path, strerror(errno));
        return PROBE_FATAL;
    }

    char err[256];
    if (!parse_pid_file(raw, info, err, sizeof err)) {
        snprintf(msg, size, "%s(%s)", err, path);
        return PROBE_FATAL;
    }

    char proc[64];
    snprintf(proc, sizeof proc, "/proc/%ld", info->holder_pid);
    if (access(proc, F_OK) != 0) {
        snprintf(msg, size, "持有者已消失,pid 文件陈旧(%s)", path);
        return PROBE_RETRY;
    }

    struct stat st;
    if (stat(proc, &st) != 0) {
        snprintf(msg, size, "无法检查持有者 %ld: %s", info->holder_pid, strerror(errno));
        return PROBE_FATAL;
    }
    if (st.st_uid != getuid()) {
        snprintf(msg, size, "持有者属于其他用户,这是别人的 jail");
        return PROBE_FATAL;
    }

    char holder_ns[64], self_ns[64];
    if (!read_ns_link((pid_t)info->holder_pid, "net", holder_ns, sizeof holder_ns)) {
        if (errno == EACCES)
            snprintf(msg, size, "无权读取持有者的网络命名空间");
        else
            snprintf(msg, size, "无法读取持有者的网络命名空间: %s", strerror(errno));
        return PROBE_FATAL;
    }
    if (!read_ns_link(0, "net", self_ns, sizeof self_ns)) {
        snprintf(msg, size, "无法读取自身的网络命名空间: %s", strerror(errno));
        return PROBE_FATAL;
    }
    if (strcmp(holder_ns, self_ns) == 0) {
        snprintf(msg, size, "持有者与当前进程在同一网络命名空间(宿主),拒绝进入");
        return PROBE_FATAL;
    }
    if (info->have_netns && strcmp(info->netns, holder_ns) != 0) {
        snprintf(msg, size, "pid 文件记录的命名空间与当前不一致(pid 可能被复用)");
        return PROBE_FATAL;
    }

    if (!uid_mapped_to_root((pid_t)info->holder_pid)) {
        snprintf(msg, size, "该命名空间不是 sbm 托管的 jail(uid_map 未把当前 uid 映射为 0)");
        return PROBE_FATAL;
    }

    if (!has_tun0((pid_t)info->holder_pid)) {
        snprintf(msg, size, "jail 尚未就绪(tun0 未出现)");
        return PROBE_RETRY;
    }

    snprintf(info->netns, sizeof info->netns, "%s", holder_ns);
    info->have_netns = true;
    return PROBE_READY;
}

// ---------- 参数 ----------

struct options {
    bool dry_run;
    bool wait;
    bool wait_forever;
    long long wait_ms;
    char *const *command;
};

static bool parse_duration(const char *text, long long *ms) {
    if (!text || !*text) return false;
    char *end = NULL;
    errno = 0;
    long long value = strtoll(text, &end, 10);
    if (end == text || errno != 0 || value < 0) return false;
    long long unit = 1000; // 默认秒
    if (*end != '\0') {
        if (strcmp(end, "ms") == 0) unit = 1;
        else if (strcmp(end, "s") == 0) unit = 1000;
        else if (strcmp(end, "m") == 0) unit = 60 * 1000;
        else if (strcmp(end, "h") == 0) unit = 60 * 60 * 1000;
        else return false;
    }
    *ms = value * unit;
    return true;
}

static void usage_error(const char *fmt, ...) {
    va_list ap;
    fprintf(stderr, "%s: ", program);
    va_start(ap, fmt);
    vfprintf(stderr, fmt, ap);
    va_end(ap);
    fputc('\n', stderr);
    usage(stderr);
    exit(EXIT_USAGE);
}

static void parse_args(int argc, char **argv, struct options *opt) {
    memset(opt, 0, sizeof *opt);
    int i = 1;
    for (; i < argc; i++) {
        const char *arg = argv[i];
        if (strcmp(arg, "--") == 0) {
            i++;
            break;
        }
        if (strcmp(arg, "-n") == 0) {
            opt->dry_run = true;
            continue;
        }
        if (strcmp(arg, "-h") == 0 || strcmp(arg, "--help") == 0) {
            usage(stdout);
            exit(0);
        }
        if (strcmp(arg, "--wait") == 0) {
            opt->wait = true;
            opt->wait_forever = true;
            continue;
        }
        if (strncmp(arg, "--wait=", 7) == 0) {
            if (!parse_duration(arg + 7, &opt->wait_ms)) usage_error("--wait 的时长无效: %s", arg + 7);
            opt->wait = true;
            opt->wait_forever = false;
            continue;
        }
        if (arg[0] == '-' && arg[1] != '\0') usage_error("未知选项: %s", arg);
        break;
    }
    if (i >= argc) {
        usage(stderr);
        exit(EXIT_USAGE);
    }
    opt->command = &argv[i];
}

static const char *resolve_dns(void) {
    const char *dns = getenv("JAIL_DNS");
    if (!dns || !*dns) return DEFAULT_DNS;
    for (const char *p = dns; *p; p++) {
        if (!(isalnum((unsigned char)*p) || *p == '.' || *p == ':')) die("JAIL_DNS 含非法字符: %s", dns);
    }
    return dns;
}

static long long now_ms(void) {
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (long long)ts.tv_sec * 1000 + ts.tv_nsec / 1000000;
}

// ---------- 执行 ----------

static void print_plan(const struct pidinfo *info, const char *dns, char *const *command) {
    printf("%s: 持有者 pid=%ld netns=%s\n", program, info->holder_pid, info->netns);
    printf("%s: 解析器 nameserver %s(options timeout:3 attempts:2),只在本次挂载命名空间里替换 /etc/resolv.conf\n",
           program, dns);
    printf("%s: 1) setns(/proc/%ld/ns/user) 后 setresgid(0)/setresuid(0)\n", program, info->holder_pid);
    printf("%s: 2) setns(/proc/%ld/ns/net) 进入 jail 网络命名空间,并启用 lo(127.0.0.1、::1)\n", program,
           info->holder_pid);
    printf("%s: 3) unshare(CLONE_NEWNS) + MS_REC|MS_PRIVATE + bind mount /etc/resolv.conf\n", program);
    printf("%s: 4) unshare(CLONE_NEWUSER),写 setgroups=deny、uid_map/gid_map 映射回真实 uid/gid\n", program);
    printf("%s: 5) exec:", program);
    for (char *const *p = command; *p; p++) printf(" %s", *p);
    printf("\n");
}

static void make_resolv(char *path, size_t size, const char *dns) {
    const char *dir = getenv("XDG_RUNTIME_DIR");
    if (!dir || !*dir) dir = "/tmp";
    snprintf(path, size, "%s/jail-resolv-%u-XXXXXX", dir, (unsigned)getuid());
    int fd = mkstemp(path);
    if (fd < 0) die_errno("无法创建临时 resolv.conf");
    char content[512];
    int len = snprintf(content, sizeof content, "nameserver %s\noptions timeout:3 attempts:2\n", dns);
    if (len < 0 || write(fd, content, (size_t)len) != (ssize_t)len) {
        int saved = errno ? errno : EIO;
        close(fd);
        unlink(path);
        errno = saved;
        die_errno("无法写入临时 resolv.conf");
    }
    close(fd);
}

// 新建的网络命名空间里 lo 是 DOWN 且没有地址;置 UP 后内核自动配上 127.0.0.1/8 和 ::1。
// 依赖本机回环的应用(Electron/Chromium IPC、本地 WebSocket、localhost)否则会 bind/connect 失败。
// 幂等:已经是 UP 时不重复设置;并发的多个 jail-run 同时设置也没有副作用。
// 必须在 setns 进入网络命名空间之后(socket 属于创建时所在的命名空间),
// 且在丢掉 root 身份之前(需要 CAP_NET_ADMIN)调用。
static void bring_up_loopback(void) {
    int fd = socket(AF_INET, SOCK_DGRAM | SOCK_CLOEXEC, 0);
    if (fd < 0) die_errno("创建 socket 以启用 lo");
    struct ifreq ifr;
    memset(&ifr, 0, sizeof ifr);
    snprintf(ifr.ifr_name, sizeof ifr.ifr_name, "lo");
    if (ioctl(fd, SIOCGIFFLAGS, &ifr) < 0) die_errno("读取 lo 标志");
    if (!(ifr.ifr_flags & IFF_UP)) {
        ifr.ifr_flags |= IFF_UP;
        if (ioctl(fd, SIOCSIFFLAGS, &ifr) < 0) die_errno("启用 lo");
    }
    close(fd);
}

static void enter_and_exec(const struct pidinfo *info, const char *resolv, char *const *command) {
    char path[64];
    int fd;

    // 进入持有者的用户命名空间之前先记下真实 uid/gid:进入并 setresuid(0) 之后
    // getuid() 会返回 0,那时再取就拿不到真实身份了。
    uid_t uid = getuid();
    gid_t gid = getgid();

    // 1) 进入持有者的用户命名空间,并成为其中的 root(持有者用 --map-root-user)。
    //    该命名空间的 setgroups 是 deny,所以不能调用 setgroups。
    snprintf(path, sizeof path, "/proc/%ld/ns/user", info->holder_pid);
    fd = open(path, O_RDONLY | O_CLOEXEC);
    if (fd < 0) die_errno(path);
    if (setns(fd, CLONE_NEWUSER) < 0) die_errno("setns 用户命名空间");
    close(fd);
    if (setresgid(0, 0, 0) < 0) die_errno("setresgid(0)");
    if (setresuid(0, 0, 0) < 0) die_errno("setresuid(0)");

    // 2) 进入 jail 网络命名空间。
    snprintf(path, sizeof path, "/proc/%ld/ns/net", info->holder_pid);
    fd = open(path, O_RDONLY | O_CLOEXEC);
    if (fd < 0) die_errno(path);
    if (setns(fd, CLONE_NEWNET) < 0) die_errno("setns 网络命名空间");
    close(fd);

    // 2.5) 启用 jail 内的 lo(只在 jail 自己的命名空间里,不影响宿主回环)。
    bring_up_loopback();

    // 3) 私有挂载命名空间里替换 /etc/resolv.conf,宿主文件不受影响。
    if (unshare(CLONE_NEWNS) < 0) die_errno("unshare 挂载命名空间");
    if (mount(NULL, "/", NULL, MS_REC | MS_PRIVATE, NULL) < 0) die_errno("把挂载传播设为私有");
    if (mount(resolv, "/etc/resolv.conf", NULL, MS_BIND, NULL) < 0) die_errno("绑定 /etc/resolv.conf");
    // 挂载已经持有 inode,临时文件可以立刻删掉,不需要退出时清理。
    unlink(resolv);

    // 4) 再套一层用户命名空间,把应用映射回真实 uid/gid。
    if (unshare(CLONE_NEWUSER) < 0) die_errno("unshare 用户命名空间");
    write_proc("/proc/self/setgroups", "deny");
    char line[64];
    snprintf(line, sizeof line, "%u 0 1\n", (unsigned)uid);
    write_proc("/proc/self/uid_map", line);
    snprintf(line, sizeof line, "%u 0 1\n", (unsigned)gid);
    write_proc("/proc/self/gid_map", line);

    // 5) 丢掉 root 身份后 exec;此后 jail-run 不再存在。
    if (setresgid(gid, gid, gid) < 0) die_errno("setresgid");
    if (setresuid(uid, uid, uid) < 0) die_errno("setresuid");

    execvp(command[0], command);
    int saved = errno;
    fprintf(stderr, "%s: 无法执行 %s: %s\n", program, command[0], strerror(saved));
    exit(saved == ENOENT ? EXIT_NOT_FOUND : EXIT_CANNOT_EXEC);
}

int main(int argc, char **argv) {
    struct options opt;
    parse_args(argc, argv, &opt);
    const char *dns = resolve_dns();

    struct pidinfo info;
    char msg[8192];
    enum probe_result result = probe(&info, msg, sizeof msg);

    if (result != PROBE_READY) {
        if (!opt.wait || result == PROBE_FATAL) die("%s", msg);
        long long deadline = opt.wait_forever ? 0 : now_ms() + opt.wait_ms;
        fprintf(stderr, "%s: 等待 jail 就绪…\n", program);
        for (;;) {
            struct timespec ts = {.tv_sec = POLL_INTERVAL_MS / 1000,
                                  .tv_nsec = (long)(POLL_INTERVAL_MS % 1000) * 1000000L};
            nanosleep(&ts, NULL);
            result = probe(&info, msg, sizeof msg);
            if (result == PROBE_READY) break;
            if (result == PROBE_FATAL) die("%s", msg);
            if (!opt.wait_forever && now_ms() >= deadline) die("等待 jail 就绪超时:%s", msg);
        }
    }

    if (opt.dry_run) {
        print_plan(&info, dns, opt.command);
        return 0;
    }

    char resolv[PATH_MAX];
    make_resolv(resolv, sizeof resolv, dns);
    enter_and_exec(&info, resolv, opt.command);
    return EXIT_FAIL; // 不可达
}
