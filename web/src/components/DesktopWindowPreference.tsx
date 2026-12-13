import { useEffect, useState } from 'react';
import { toast } from './Toast';

type CloseAction = 'release' | 'hide';

declare global {
  interface Window {
    sbmDesktopWindow?: {
      getCloseAction: () => Promise<CloseAction>;
      setCloseAction: (action: CloseAction) => Promise<void>;
    };
  }
}

const field = 'w-full rounded border border-zinc-200 bg-white px-3 py-2 text-sm text-zinc-900 disabled:opacity-60 dark:border-white/10 dark:bg-zinc-950 dark:text-zinc-100';

const hints: Record<CloseAction, string> = {
  release: '关闭面板并释放网页占用的内存，只保留托盘。再次打开时重新加载页面；有未保存的设置时会先询问。',
  hide: '只隐藏窗口，页面和未保存的编辑都留在内存里，再次打开几乎没有等待。适合内存宽裕的系统。',
};

// 桌面应用的窗口关闭方式由桌面外壳保存，修改立即生效，不属于“保存所有设置”的表单。
export default function DesktopWindowPreference() {
  const desktopWindow = window.sbmDesktopWindow;
  const [action, setAction] = useState<CloseAction | null>(null);
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    if (!desktopWindow) return;
    let active = true;
    desktopWindow.getCloseAction()
      .then((value) => { if (active) setAction(value); })
      .catch(() => { if (active) toast.error('读取窗口关闭方式失败'); });
    return () => { active = false; };
  }, [desktopWindow]);

  if (!desktopWindow) return null;

  const change = async (next: CloseAction) => {
    const previous = action;
    setAction(next);
    setSaving(true);
    try {
      await desktopWindow.setCloseAction(next);
      toast.success(next === 'hide' ? '关闭窗口时将只隐藏面板' : '关闭窗口时将释放面板内存');
    } catch {
      setAction(previous);
      toast.error('保存窗口关闭方式失败');
    } finally {
      setSaving(false);
    }
  };

  return <section className="rounded border border-zinc-200 bg-white p-5 dark:border-white/10 dark:bg-zinc-950">
    <div className="mb-4">
      <h2 className="font-semibold text-zinc-900 dark:text-zinc-100">桌面窗口</h2>
      <p className="mt-1 text-xs text-zinc-500">保存在本机桌面应用，立即生效。托盘不可用时，关闭窗口仍会询问是否退出。</p>
    </div>
    <label className="block max-w-md space-y-2 text-xs text-zinc-600 dark:text-zinc-400">
      <span>关闭窗口时</span>
      <select className={field} value={action ?? ''} disabled={action === null || saving}
        onChange={(event) => void change(event.target.value as CloseAction)}>
        {action === null && <option value="">读取中…</option>}
        <option value="release">释放内存（默认）</option>
        <option value="hide">仅隐藏窗口（打开更快）</option>
      </select>
    </label>
    {action && <p className="mt-2 max-w-2xl text-xs text-zinc-500">{hints[action]}</p>}
  </section>;
}
