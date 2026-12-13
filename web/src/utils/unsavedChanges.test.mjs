import test from 'node:test';
import assert from 'node:assert/strict';
import { pendingUnsavedChanges, registerUnsavedChanges, saveUnsavedChanges } from './unsavedChanges.ts';

test('registered changes are pending until unregistered', () => {
  const unregister = registerUnsavedChanges({ summary: '系统设置：内核路径', save: async () => true });
  assert.deepEqual(pendingUnsavedChanges(), ['系统设置：内核路径']);
  unregister();
  assert.deepEqual(pendingUnsavedChanges(), []);
});

test('saving with nothing pending succeeds', async () => {
  assert.equal(await saveUnsavedChanges(), true);
});

test('saving stops at the first failure', async () => {
  const calls = [];
  const offs = [
    registerUnsavedChanges({ summary: 'a', save: async () => { calls.push('a'); return false; } }),
    registerUnsavedChanges({ summary: 'b', save: async () => { calls.push('b'); return true; } }),
  ];
  try {
    assert.equal(await saveUnsavedChanges(), false);
    assert.deepEqual(calls, ['a']);
  } finally {
    offs.forEach((off) => off());
  }
});

test('saving succeeds when every page saves', async () => {
  const calls = [];
  const offs = [
    registerUnsavedChanges({ summary: 'a', save: async () => { calls.push('a'); return true; } }),
    registerUnsavedChanges({ summary: 'b', save: async () => { calls.push('b'); return true; } }),
  ];
  try {
    assert.equal(await saveUnsavedChanges(), true);
    assert.deepEqual(calls, ['a', 'b']);
  } finally {
    offs.forEach((off) => off());
  }
});
