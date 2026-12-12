import { useEffect, useId, useState } from 'react';
import { errorMessage, settingsApi, type FinalOutboundInfo } from '../api';

const label = '未命中分流默认出站';

function optionLabel(tag: string) {
  if (tag === 'Proxy') return '未匹配时走代理（Proxy）';
  if (tag === 'DIRECT') return '未匹配时直连（DIRECT）';
  return tag;
}

export default function FinalOutboundSelect({ value, onChange }: { value: string; onChange: (tag: string) => void }) {
  const [info, setInfo] = useState<FinalOutboundInfo | null>(null);
  const id = useId();
  const [error, setError] = useState('');
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    void settingsApi.finalOutbound(controller.signal).then(({ data }) => {
      if (!controller.signal.aborted) setInfo(data.data);
    }).catch((cause) => {
      if (!controller.signal.aborted) setError(errorMessage(cause, '读取默认出站候选失败'));
    });
    return () => controller.abort();
  }, [attempt]);

  if (!info || info.managed_by) {
    return (
      <div className="space-y-2 text-xs text-zinc-600 dark:text-zinc-400">
        <div>{label}</div>
        {info?.managed_by ? (
          <p className="leading-relaxed">
            由{info.managed_by === 'proxy_plan' ? '代理方案' : '导入配置'}决定：<strong className="break-all text-foreground">{info.target || '未指定'}</strong>。此处不可修改。
          </p>
        ) : error ? (
          <p role="status">
            {error}。<button type="button" className="font-medium underline" onClick={() => { setError(''); setAttempt((n) => n + 1); }}>重试</button>
          </p>
        ) : <p role="status">正在读取出站候选…</p>}
      </div>
    );
  }

  const options = info.options ?? [];
  const unavailable = !options.includes(value);
  return (
    <div className="space-y-2 text-xs text-zinc-600 dark:text-zinc-400">
      <label htmlFor={id} className="block">{label}</label>
      <select
        id={id}
        aria-describedby={`${id}-hint`}
        value={value}
        onChange={(event) => onChange(event.target.value)}
        className="w-full rounded border border-zinc-200 bg-white px-3 py-2 text-zinc-900 dark:border-white/10 dark:bg-zinc-950 dark:text-zinc-100"
      >
        {unavailable && <option value={value} disabled>{value ? `${value}（已不可用）` : '未显式指定（原设置）'}</option>}
        {options.map((tag) => <option key={tag} value={tag}>{optionLabel(tag)}</option>)}
      </select>
      <div id={`${id}-hint`} className="space-y-1 leading-relaxed">
        <p>只改变未命中规则的流量，不会新增或改动已有的分流规则。</p>
        {unavailable && value && <p className="text-amber-700 dark:text-amber-300">原出站已不在候选列表中，可选择新的兜底出站。</p>}
      </div>
    </div>
  );
}
