import test from 'node:test';
import assert from 'node:assert/strict';
import { changedSettingKeys, settingsEqual, stableStringify } from './settingsDirty.ts';

const saved = {
  mixed_port: 12080,
  tun_enabled: false,
  hosts: [{ id: 'a', domain: 'example.com', ips: ['1.1.1.1'], enabled: true }],
  gateway: { enabled: false, lan_cidrs: ['192.168.1.0/24'] },
};

test('unchanged form is not dirty regardless of key order', () => {
  const form = { gateway: { lan_cidrs: ['192.168.1.0/24'], enabled: false }, hosts: saved.hosts, tun_enabled: false, mixed_port: 12080 };
  assert.equal(settingsEqual(form, saved), true);
  assert.deepEqual(changedSettingKeys(form, saved), []);
});

test('editing then reverting a field is not dirty', () => {
  const form = { ...saved, mixed_port: 2080 };
  assert.deepEqual(changedSettingKeys(form, saved), ['mixed_port']);
  assert.equal(settingsEqual({ ...form, mixed_port: 12080 }, saved), true);
});

test('nested and array edits are detected with their top-level key', () => {
  const form = {
    ...saved,
    hosts: [...saved.hosts, { id: 'b', domain: 'test.com', ips: ['2.2.2.2'], enabled: false }],
    gateway: { ...saved.gateway, lan_cidrs: ['10.0.0.0/24'] },
  };
  assert.deepEqual(changedSettingKeys(form, saved), ['gateway', 'hosts']);
});

test('missing or undefined fields compare as equal to null', () => {
  assert.equal(stableStringify({ a: undefined, b: 1 }), stableStringify({ b: 1 }));
  assert.equal(settingsEqual({ a: null }, {}), true);
  assert.deepEqual(changedSettingKeys(null, saved), []);
  assert.deepEqual(changedSettingKeys(saved, undefined), []);
});

test('numbers and booleans are not coerced into strings', () => {
  assert.equal(settingsEqual({ mixed_port: '12080' }, { mixed_port: 12080 }), false);
  assert.equal(settingsEqual({ tun_enabled: 0 }, { tun_enabled: false }), false);
});
