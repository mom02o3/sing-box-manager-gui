export interface ProxyHostCandidate {
  interface?: string;
  address: string;
}

export interface ProxyHostOption {
  host: string;
  detail: string;
  loopback: boolean;
}

const HOST_PATTERN = /^[a-z0-9._-]+$/i;
const UNUSABLE_HOSTS = new Set(['localhost', 'localhost.', '0.0.0.0']);
const LOOPBACK_HOST = '127.0.0.1';

function usableHost(host: string | undefined): string | undefined {
  const trimmed = host?.trim();
  if (!trimmed || !HOST_PATTERN.test(trimmed) || UNUSABLE_HOSTS.has(trimmed.toLowerCase())) return undefined;
  return trimmed;
}

// mixed 入站只监听 IPv4；候选地址来自运行 sing-box 的主机网卡，回环地址始终可用。
export function proxyHostOptions(
  allowLAN: boolean,
  accessHost: string | undefined,
  candidates: ProxyHostCandidate[],
): ProxyHostOption[] {
  const options: ProxyHostOption[] = [{ host: LOOPBACK_HOST, detail: '本机终端', loopback: true }];
  if (!allowLAN) return options;

  const seen = new Set(options.map((option) => option.host));
  const add = (address: string | undefined, detail: string) => {
    const host = usableHost(address);
    if (!host || seen.has(host)) return;
    seen.add(host);
    options.push({ host, detail, loopback: false });
  };
  for (const candidate of candidates) add(candidate.address, candidate.interface || '局域网地址');
  add(accessHost, '当前访问地址');
  return options;
}

// 通过局域网地址打开面板时沿用访问地址；桌面端等拿不到访问地址时用首选网卡候选，否则回退回环。
export function defaultProxyHost(options: ProxyHostOption[], accessHost: string | undefined): string {
  const access = usableHost(accessHost);
  if (access && options.some((option) => option.host === access)) return access;
  return options.find((option) => !option.loopback)?.host ?? LOOPBACK_HOST;
}

export function proxyEnvironment(port: number, host?: string) {
  if (!Number.isInteger(port) || port < 1 || port > 65535) return null;

  // The generated mixed listener binds to an IPv4 address.
  const resolved = usableHost(host) ?? LOOPBACK_HOST;
  const address = `${resolved}:${port}`;
  const variables = [
    ['HTTP_PROXY', `http://${address}`],
    ['HTTPS_PROXY', `http://${address}`],
    ['ALL_PROXY', `socks5h://${address}`],
    ['NO_PROXY', 'localhost,127.0.0.1,::1'],
  ];
  return {
    address,
    host: resolved,
    loopback: resolved === LOOPBACK_HOST,
    commands: variables.flatMap(([name, value]) => [
      `export ${name}='${value}'`,
      `export ${name.toLowerCase()}='${value}'`,
    ]).join('\n'),
  };
}
