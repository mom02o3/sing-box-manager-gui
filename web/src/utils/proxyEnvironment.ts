export function proxyEnvironment(port: number, lanHost?: string) {
  if (!Number.isInteger(port) || port < 1 || port > 65535) return null;

  // The generated mixed listener binds to an IPv4 address.
  const host = lanHost && /^[a-z0-9._-]+$/i.test(lanHost) && !['localhost', 'localhost.', '0.0.0.0'].includes(lanHost)
    ? lanHost
    : '127.0.0.1';
  const address = `${host}:${port}`;
  const variables = [
    ['HTTP_PROXY', `http://${address}`],
    ['HTTPS_PROXY', `http://${address}`],
    ['ALL_PROXY', `socks5h://${address}`],
    ['NO_PROXY', 'localhost,127.0.0.1,::1'],
  ];
  return {
    address,
    loopback: host === '127.0.0.1',
    commands: variables.flatMap(([name, value]) => [
      `export ${name}='${value}'`,
      `export ${name.toLowerCase()}='${value}'`,
    ]).join('\n'),
  };
}
