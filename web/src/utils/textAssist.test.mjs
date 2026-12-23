import test from 'node:test';
import assert from 'node:assert/strict';
import {
  EDITABLE_SELECTOR,
  TEXT_ASSIST_ATTRIBUTES,
  disableTextAssistOn,
  installTextAssist,
} from './textAssist.ts';

function fakeElement(localName, attributes = {}, descendants = []) {
  const attrs = new Map(Object.entries(attributes));
  let writes = 0;
  return {
    localName,
    attrs,
    get writes() { return writes; },
    getAttribute: (name) => (attrs.has(name) ? attrs.get(name) : null),
    setAttribute: (name, value) => { attrs.set(name, String(value)); writes++; },
    querySelectorAll: () => descendants,
  };
}

function assistAttributes(element) {
  return Object.fromEntries(Object.keys(TEXT_ASSIST_ATTRIBUTES).map((name) => [name, element.getAttribute(name)]));
}

test('文本输入框、文本域和可编辑元素关闭拼写检查、自动更正与自动大写', () => {
  const elements = [
    fakeElement('input'),
    fakeElement('input', { type: 'email' }),
    fakeElement('input', { type: 'URL' }),
    fakeElement('textarea'),
    fakeElement('div', { contenteditable: 'true' }),
    fakeElement('div', { contenteditable: '' }),
  ];
  for (const element of elements) {
    assert.equal(disableTextAssistOn(element), true);
    assert.deepEqual(assistAttributes(element), TEXT_ASSIST_ATTRIBUTES);
    const writes = element.writes;
    assert.equal(disableTextAssistOn(element), true);
    assert.equal(element.writes, writes, '重复处理不再写属性');
  }
});

test('不接收自由文本的输入框和不可编辑元素保持原样', () => {
  for (const element of [
    fakeElement('input', { type: 'checkbox' }),
    fakeElement('input', { type: 'hidden' }),
    fakeElement('input', { type: 'file' }),
    fakeElement('div', { contenteditable: 'false' }),
    fakeElement('div'),
    fakeElement('button'),
  ]) {
    const before = Object.fromEntries(element.attrs);
    assert.equal(disableTextAssistOn(element), false);
    assert.deepEqual(Object.fromEntries(element.attrs), before);
    assert.equal(element.writes, 0);
  }
});

test('安装后处理已有元素、后续新增子树和重新获得焦点的元素，卸载后停止监听', () => {
  const existing = fakeElement('input');
  const addedChild = fakeElement('textarea');
  const addedContainer = fakeElement('div', {}, [addedChild]);
  const fragmentChild = fakeElement('input', { type: 'search' });
  const focused = fakeElement('input');
  const root = fakeElement('html');
  let notify = null;
  let disconnected = false;
  const observed = [];
  const listeners = new Map();
  const queries = [];
  const doc = {
    documentElement: root,
    querySelectorAll: (selector) => { queries.push(selector); return [existing]; },
    addEventListener: (type, listener, options) => { listeners.set(type, { listener, options }); },
    removeEventListener: (type, listener) => {
      if (listeners.get(type)?.listener === listener) listeners.delete(type);
    },
  };

  const cleanup = installTextAssist(doc, (callback) => {
    notify = callback;
    return {
      observe: (target, options) => observed.push({ target, options }),
      disconnect: () => { disconnected = true; },
    };
  });

  assert.equal(root.getAttribute('spellcheck'), 'false');
  assert.deepEqual(queries, [EDITABLE_SELECTOR]);
  assert.deepEqual(assistAttributes(existing), TEXT_ASSIST_ATTRIBUTES);
  assert.equal(observed.length, 1);
  assert.equal(observed[0].target, root);
  assert.deepEqual(observed[0].options, { childList: true, subtree: true });

  notify([
    { addedNodes: [addedContainer] },
    { addedNodes: [{ querySelectorAll: () => [fragmentChild] }] },
  ]);
  assert.deepEqual(assistAttributes(addedChild), TEXT_ASSIST_ATTRIBUTES);
  assert.deepEqual(assistAttributes(fragmentChild), TEXT_ASSIST_ATTRIBUTES);

  const focus = listeners.get('focusin');
  assert.ok(focus);
  assert.equal(focus.options, true);
  focused.setAttribute('autocorrect', 'on');
  focus.listener({ target: focused });
  assert.deepEqual(assistAttributes(focused), TEXT_ASSIST_ATTRIBUTES);
  assert.doesNotThrow(() => focus.listener({ target: {} }));

  cleanup();
  assert.equal(disconnected, true);
  assert.equal(listeners.has('focusin'), false);
});
