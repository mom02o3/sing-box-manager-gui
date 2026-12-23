// macOS 的 WKWebView 会在文本输入框上显示拼写/语法检查波浪线，并自动更正、自动大写。
// spellcheck 可以从祖先继承，根元素由 index.html 静态设置为 false，这里再设一次兜底；
// autocorrect 和 autocapitalize 不继承，只能逐个可编辑元素设置，因此监听新增节点和聚焦事件补齐。
export const EDITABLE_SELECTOR = 'input, textarea, [contenteditable]';

export const TEXT_ASSIST_ATTRIBUTES = {
  spellcheck: 'false',
  autocorrect: 'off',
  autocapitalize: 'off',
} as const;

// 不接收自由文本的 input 类型，不需要关闭自动更正。
const NON_TEXT_INPUT_TYPES = new Set([
  'button', 'checkbox', 'color', 'date', 'datetime-local', 'file', 'hidden',
  'image', 'month', 'radio', 'range', 'reset', 'submit', 'time', 'week',
]);

function asElement(node: unknown): Element | null {
  if (node && typeof node === 'object') {
    const candidate = node as Partial<Element>;
    if (typeof candidate.localName === 'string' && typeof candidate.getAttribute === 'function' && typeof candidate.setAttribute === 'function') {
      return candidate as Element;
    }
  }
  return null;
}

export function isTextEditable(element: Element): boolean {
  if (element.localName === 'textarea') return true;
  if (element.localName === 'input') {
    const type = (element.getAttribute('type') ?? 'text').trim().toLowerCase();
    return !NON_TEXT_INPUT_TYPES.has(type);
  }
  const editable = element.getAttribute('contenteditable');
  return editable !== null && editable.trim().toLowerCase() !== 'false';
}

export function disableTextAssistOn(element: Element): boolean {
  if (!isTextEditable(element)) return false;
  for (const [name, value] of Object.entries(TEXT_ASSIST_ATTRIBUTES)) {
    if (element.getAttribute(name) !== value) element.setAttribute(name, value);
  }
  return true;
}

export function disableTextAssistIn(root: ParentNode): void {
  for (const element of Array.from(root.querySelectorAll(EDITABLE_SELECTOR))) {
    disableTextAssistOn(element);
  }
}

export function installTextAssist(
  doc: Document = document,
  createObserver: (callback: MutationCallback) => Pick<MutationObserver, 'observe' | 'disconnect'> = (callback) => new MutationObserver(callback),
): () => void {
  doc.documentElement?.setAttribute('spellcheck', TEXT_ASSIST_ATTRIBUTES.spellcheck);
  disableTextAssistIn(doc);

  const markAdded = (node: Node) => {
    const element = asElement(node);
    if (element) {
      disableTextAssistOn(element);
      disableTextAssistIn(element);
      return;
    }
    // DocumentFragment 等新增子树。
    const container = node as Partial<ParentNode>;
    if (typeof container.querySelectorAll === 'function') disableTextAssistIn(container as ParentNode);
  };

  const observer = createObserver((records) => {
    for (const record of records) {
      for (const node of Array.from(record.addedNodes)) markAdded(node);
    }
  });
  observer.observe(doc.documentElement ?? doc, { childList: true, subtree: true });

  const onFocusIn: EventListener = (event) => {
    const element = asElement(event.target);
    if (element) disableTextAssistOn(element);
  };
  doc.addEventListener('focusin', onFocusIn, true);

  return () => {
    observer.disconnect();
    doc.removeEventListener('focusin', onFocusIn, true);
  };
}
