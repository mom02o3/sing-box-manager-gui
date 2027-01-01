import { useEffect, useMemo, useState } from 'react';
import { Button } from '@nextui-org/react';
import { Copy } from 'lucide-react';
import { AppSelect, SelectItem } from './AppSelect';
import { useDesktopMode } from '../store/desktopMode';
import { systemApi } from '../api';
import { copyText } from '../utils/clipboard';
import { defaultProxyHost, proxyEnvironment, proxyHostOptions, type ProxyHostCandidate } from '../utils/proxyEnvironment';
import { toast } from './Toast';

export default function ProxyEnvironment({ port, allowLAN }: { port: number; allowLAN: boolean }) {
  const desktop = useDesktopMode();
  const accessHost = desktop ? undefined : window.location.hostname;
  const [candidates, setCandidates] = useState<ProxyHostCandidate[]>([]);
  const [selected, setSelected] = useState('');
  const [showCommands, setShowCommands] = useState(false);

  useEffect(() => {
    if (!allowLAN) return;
    const controller = new AbortController();
    systemApi
      .addresses(controller.signal)
      .then((response) => {
        if (!controller.signal.aborted) setCandidates(response.data.data ?? []);
      })
      .catch(() => {
        // 读取失败时仍保留回环地址与当前访问地址，不影响复制本机命令。
        if (!controller.signal.aborted) setCandidates([]);
      });
    return () => controller.abort();
  }, [allowLAN]);

  const options = useMemo(() => proxyHostOptions(allowLAN, accessHost, candidates), [allowLAN, accessHost, candidates]);
  const host = options.some((option) => option.host === selected) ? selected : defaultProxyHost(options, accessHost);
  const environment = proxyEnvironment(port, host);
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
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0 text-xs text-zinc-600 dark:text-zinc-400">
          <div className="flex flex-wrap items-center gap-2">
            <span className="shrink-0">终端代理</span>
            {options.length > 1 ? (
              <div className="w-64 max-w-full">
                <AppSelect
                  aria-label="代理地址"
                  selectedKeys={[host]}
                  disallowEmptySelection
                  items={options}
                  onSelectionChange={(keys) => {
                    if (keys === 'all') return;
                    const next = Array.from(keys)[0];
                    if (typeof next === 'string') setSelected(next);
                  }}
                >
                  {(option) => (
                    <SelectItem key={option.host} textValue={`${option.host}:${port}`} description={option.detail}>
                      <span className="font-mono">
                        {option.host}:{port}
                      </span>
                    </SelectItem>
                  )}
                </AppSelect>
              </div>
            ) : (
              <code className="break-all font-mono text-zinc-900 dark:text-zinc-200">{environment.address}</code>
            )}
          </div>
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
