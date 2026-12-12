import { useState } from 'react';
import { Button, Switch } from '@nextui-org/react';
import { desktopSystemProxyApi, errorMessage } from '../api';
import useRuntimePolling from './runtime/useRuntimePolling';
import { toast } from './Toast';

export default function DesktopSystemProxy() {
  const [busy, setBusy] = useState(false);
  const status = useRuntimePolling(desktopSystemProxyApi.status, 3000, busy);
  const proxy = status.data;

  const toggle = async (enabled: boolean) => {
    status.cancel();
    setBusy(true);
    try {
      status.accept(await desktopSystemProxyApi.setEnabled(enabled));
      toast.success(enabled ? '已设置系统代理' : '已恢复原系统代理设置');
    } catch (error) {
      toast.error(errorMessage(error, '无法修改系统代理'));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="mt-4 flex flex-wrap items-center justify-between gap-3 rounded-[3px] border border-zinc-200/80 bg-zinc-50 p-3.5 dark:border-white/[0.05] dark:bg-[#08090d]">
      <div className="min-w-0 text-xs text-zinc-600 dark:text-zinc-400">
        <span id="desktop-system-proxy-label">系统代理</span>
        {proxy?.address && <code className="ml-2 break-all font-mono text-zinc-900 dark:text-zinc-200">{proxy.address}</code>}
        {proxy?.reason && <p className="mt-1">{proxy.reason}</p>}
        {!proxy && <p className="mt-1">{status.error || '正在读取系统代理状态'}</p>}
      </div>
      {proxy?.restore_pending ? (
        <Button size="sm" variant="bordered" isLoading={busy} onPress={() => toggle(false)}>恢复系统代理</Button>
      ) : (
        <Switch
          size="sm"
          aria-labelledby="desktop-system-proxy-label"
          isSelected={proxy?.enabled ?? false}
          isDisabled={busy || !proxy?.available || (!proxy.enabled && !proxy.address)}
          onValueChange={toggle}
          classNames={{ wrapper: 'group-data-[selected=true]:bg-[#ff5722]' }}
        />
      )}
    </div>
  );
}
