import test from 'node:test';
import assert from 'node:assert/strict';
import { defaultProxyHost, proxyEnvironment, proxyHostOptions } from './proxyEnvironment.ts';

test('allow_lan 关闭时只提供回环地址，忽略候选与访问地址', () => {
  const options = proxyHostOptions(false, '192.168.31.31', [{ interface: 'en0', address: '192.168.31.50' }]);
  assert.deepEqual(options.map((option) => option.host), ['127.0.0.1']);
  assert.equal(options[0].loopback, true);
  assert.equal(defaultProxyHost(options, '192.168.31.31'), '127.0.0.1');
});

test('allow_lan 开启时列出网卡候选、去重并跳过不可用地址', () => {
  const options = proxyHostOptions(true, 'localhost', [
    { interface: 'en0', address: '192.168.31.31' },
    { interface: 'en1', address: '192.168.31.31' },
    { interface: 'bad', address: '0.0.0.0' },
    { interface: 'bad6', address: 'fe80::1' },
    { interface: 'v6', address: '::1' },
    { interface: 'loop', address: '127.0.0.1' },
    { interface: 'blank', address: ' ' },
  ]);
  assert.deepEqual(options.map((option) => option.host), ['127.0.0.1', '192.168.31.31']);
  assert.equal(options[1].detail, 'en0');
  assert.equal(options[1].loopback, false);
  // 用 localhost 打开面板时默认落到首选局域网候选，而不是描述不了其他设备的回环地址。
  assert.equal(defaultProxyHost(options, 'localhost'), '192.168.31.31');
});

test('通过局域网地址打开面板时沿用访问地址，且不重复列出候选', () => {
  const options = proxyHostOptions(true, '192.168.31.50', [{ interface: 'en0', address: '192.168.31.31' }]);
  assert.deepEqual(options.map((option) => option.host), ['127.0.0.1', '192.168.31.31', '192.168.31.50']);
  assert.equal(options[2].detail, '当前访问地址');
  assert.equal(defaultProxyHost(options, '192.168.31.50'), '192.168.31.50');
});

test('拿不到网卡候选或访问地址时回退回环地址', () => {
  const options = proxyHostOptions(true, undefined, []);
  assert.deepEqual(options.map((option) => option.host), ['127.0.0.1']);
  assert.equal(defaultProxyHost(options, undefined), '127.0.0.1');
  assert.equal(defaultProxyHost(proxyHostOptions(true, '0.0.0.0', []), '0.0.0.0'), '127.0.0.1');
});

test('选中的局域网地址写入导出的代理环境变量', () => {
  const environment = proxyEnvironment(10808, '192.168.31.31');
  assert.equal(environment.address, '192.168.31.31:10808');
  assert.equal(environment.host, '192.168.31.31');
  assert.equal(environment.loopback, false);
  assert.match(environment.commands, /export HTTP_PROXY='http:\/\/192\.168\.31\.31:10808'/);
  assert.match(environment.commands, /export all_proxy='socks5h:\/\/192\.168\.31\.31:10808'/);
  assert.match(environment.commands, /export NO_PROXY='localhost,127\.0\.0\.1,::1'/);
});

test('无效主机名回退回环地址，无效端口不生成命令', () => {
  const fallback = proxyEnvironment(10808, '0.0.0.0');
  assert.equal(fallback.address, '127.0.0.1:10808');
  assert.equal(fallback.loopback, true);
  assert.equal(proxyEnvironment(10808, 'fe80::1').address, '127.0.0.1:10808');
  assert.equal(proxyEnvironment(0, '192.168.31.31'), null);
  assert.equal(proxyEnvironment(70000, '192.168.31.31'), null);
});
