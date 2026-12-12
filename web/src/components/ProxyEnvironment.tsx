import { useState } from 'react';
import { Button } from '@nextui-org/react';
import { Copy } from 'lucide-react';
import { useDesktopMode } from '../store/desktopMode';
import { copyText } from '../utils/clipboard';
import { proxyEnvironment } from '../utils/proxyEnvironment';
import { toast } from './Toast';

export default function ProxyEnvironment({ port, allowLAN }: { port: number; allowLAN: boolean }) {
  const desktop = useDesktopMode();
  const [showCommands, setShowCommands] = useState(false);
  const environment = proxyEnvironment(port, !desktop && allowLAN ? window.location.hostname : undefined);
  if (!environment) return null;

  const copy = async () => {
    const copied = await copyText(environment.commands);
    setShowCommands(!copied);
    if (copied) {
      toast.success('代理环境变量已复制');
    } else {
      toast.error('复制失败，请手动复制命令');
    }
  };

  return (
    <div className="mt-4 space-y-3 rounded-[3px] border border-zinc-200/80 bg-zinc-50 p-3.5 dark:border-white/[0.05] dark:bg-[#08090d]">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="min-w-0 text-xs text-zinc-600 dark:text-zinc-400">
          <span>终端代理</span>
          <code className="ml-2 break-all font-mono text-zinc-900 dark:text-zinc-200">{environment.address}</code>
          {environment.loopback && <p className="mt-1">请在运行 sing-box 的设备上执行</p>}
        </div>
        <Button size="sm" variant="bordered" startContent={<Copy className="size-3.5" />} onPress={copy}>
          复制代理环境变量
        </Button>
      </div>
      {showCommands && (
        <textarea
          aria-label="代理环境变量命令"
          readOnly
          rows={8}
          value={environment.commands}
          onFocus={(event) => event.currentTarget.select()}
          className="w-full rounded-[3px] border border-zinc-200 bg-white p-2 font-mono text-xs text-zinc-900 dark:border-white/10 dark:bg-black dark:text-zinc-200"
        />
      )}
    </div>
  );
}
