// 桌面应用关闭面板窗口前，通过 window.sbmUnsavedChanges 询问页面是否有未保存的编辑；
// 用户选择保存时再调用各页面自己的保存逻辑。浏览器访问时同样挂载，只是没有调用方。
export interface UnsavedChanges {
  // 展示给用户的说明，例如“系统设置：内核路径、TUN 虚拟网卡”。
  summary: string;
  // 保存成功返回 true；失败时由页面自己提示原因并返回 false。
  save: () => Promise<boolean>;
}

declare global {
  interface Window {
    sbmUnsavedChanges?: {
      pending: () => string[];
      save: () => Promise<boolean>;
    };
  }
}

const registered = new Set<UnsavedChanges>();

// 页面出现未保存编辑时登记，返回的函数用于在编辑已保存、放弃或页面卸载时注销。
export function registerUnsavedChanges(changes: UnsavedChanges): () => void {
  registered.add(changes);
  return () => {
    registered.delete(changes);
  };
}

export function pendingUnsavedChanges(): string[] {
  return Array.from(registered, (changes) => changes.summary);
}

// 依次保存，任一项失败就停止：窗口保持打开，用户可以看到页面给出的错误。
export async function saveUnsavedChanges(): Promise<boolean> {
  for (const changes of Array.from(registered)) {
    if (!(await changes.save())) return false;
  }
  return true;
}

if (typeof window !== 'undefined') {
  window.sbmUnsavedChanges = { pending: pendingUnsavedChanges, save: saveUnsavedChanges };
}
