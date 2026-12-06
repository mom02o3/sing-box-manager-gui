import { useEffect, useMemo, useState } from 'react';
import { RefreshCw, Search } from 'lucide-react';
import { errorMessage } from '../api';
import { domainPolicies, domainPolicyApi, domainPolicySaveMessage, type DomainPolicyID } from '../api/domainPolicies';
import { runtimeApi, type ConnectionSnapshot, type DomainLogSnapshot } from '../api/runtime';
import { useStore } from '../store';
import useRuntimePolling from './runtime/useRuntimePolling';
import { toast } from './Toast';

const retentionMinutes = 30;
const retentionMs = retentionMinutes * 60 * 1000;
const maxDomains = 300;
const logInterval = 1000;
const domainPattern = /^(?:[a-z0-9_](?:[a-z0-9_-]{0,61}[a-z0-9_])?\.)*[a-z0-9_](?:[a-z0-9_-]{0,61}[a-z0-9_])?$/;
const buttonClass = 'inline-flex h-8 items-center justify-center gap-1.5 whitespace-nowrap rounded-[3px] border border-white/10 bg-[#12141d] px-2.5 text-xs text-zinc-300 hover:bg-white/10 disabled:cursor-not-allowed disabled:opacity-40';
const connectionResults = {
  success: { label: '成功', color: 'text-emerald-300' },
  failed: { label: '失败', color: 'text-rose-300' },
  unknown: { label: '未确认', color: 'text-zinc-400' },
};
type ConnectionResult = keyof typeof connectionResults;

interface RecentDomain {
  domain: string;
  baseDomain: string;
  selectedSuffix?: string;
  at: number;
  observedAt: number;
  rule: string;
  outbound: string;
  result: ConnectionResult;
  dns?: boolean;
  connection?: { id: string; instance: string };
}

interface DomainHistory {
  connections: ConnectionSnapshot | null;
  log: DomainLogSnapshot | null;
  domains: RecentDomain[];
}

function supersedes(at: number, result: ConnectionResult, existing?: RecentDomain): boolean {
  if (!existing || existing.dns) return true;
  // 失败日志时间精确到秒。同一秒内，以明确的日志结果优先于无下行流量的快照。
  if (Math.floor(at / 1000) === Math.floor(existing.at / 1000)) {
    if (result === 'failed' && existing.result === 'unknown') return true;
    if (result === 'unknown' && existing.result === 'failed') return false;
  }
  return at > existing.at || at === existing.at && (result === 'success' || existing.result !== 'success');
}

function collectRecentDomains(history: DomainHistory, connections: ConnectionSnapshot | null, log: DomainLogSnapshot | null): RecentDomain[] {
  const cutoff = Math.max(connections?.sampled_at ?? 0, log?.sampled_at ?? 0) - retentionMs;
  const entries = new Map(history.domains
    .filter(entry => entry.observedAt >= cutoff)
    .map(entry => [entry.domain, entry]));
  if (connections && connections !== history.connections && connections.sampled_at >= cutoff) {
    const previous = history.connections?.instance === connections.instance ? history.connections.connections : [];
    const awaitingData = new Set(previous.filter(connection => connection.download === 0).map(connection => connection.id));
    for (const connection of connections.connections) {
      const domain = connection.host.trim().toLowerCase().replace(/\.$/, '');
      if (domain.length > 253 || !domainPattern.test(domain) || /^\d+(?:\.\d+){3}$/.test(domain)) continue;

      const result = connection.download > 0 ? 'success' : 'unknown';
      const existing = entries.get(domain);
      const sameConnection = existing?.connection && existing.connection.id === connection.id && existing.connection.instance === connections.instance;
      const startedAt = Date.parse(connection.started_at);
      let at = Number.isFinite(startedAt) ? startedAt : connections.sampled_at;
      if (sameConnection && existing.result === result) {
        at = existing.at;
      } else if (result === 'success' && awaitingData.has(connection.id)) {
        // 只有看到同一连接从零下行变为有下行时，才能用当前采样时间标记新结果。
        at = connections.sampled_at;
      }
      if (!supersedes(at, result, existing)) continue;
      entries.set(domain, {
        domain,
        baseDomain: connections.domain_bases?.[domain] ?? domain,
        selectedSuffix: existing?.selectedSuffix,
        at,
        observedAt: connections.sampled_at,
        rule: connection.rule,
        outbound: connection.chains.at(-1) ?? '',
        result,
        connection: { id: connection.id, instance: connections.instance },
      });
    }
  }
  for (const observation of log?.observations ?? []) {
    const { domain, at, rule, outbound, dns } = observation;
    const existing = entries.get(domain);
    if (at < cutoff || (dns && existing && (!existing.dns || existing.at > at))) continue;
    if (!supersedes(at, 'unknown', existing)) continue;
    // 日志时间只有秒精度，保留同一秒内包含内核命中规则或下行数据的连接快照。
    if (existing?.connection && Math.floor(at / 1000) === Math.floor(existing.at / 1000)) continue;
    entries.set(domain, {
      domain,
      baseDomain: log?.domain_bases?.[domain] ?? domain,
      selectedSuffix: existing?.selectedSuffix,
      at,
      observedAt: at,
      rule,
      outbound,
      result: 'unknown',
      dns,
    });
  }
  for (const failure of log?.failures ?? []) {
    const { domain, failed_at: at, rule, outbound } = failure;
    const existing = entries.get(domain);
    if (at < cutoff || !supersedes(at, 'failed', existing)) continue;
    entries.set(domain, {
      domain,
      baseDomain: log?.domain_bases?.[domain] ?? domain,
      selectedSuffix: existing?.selectedSuffix,
      at,
      observedAt: at,
      rule,
      outbound,
      result: 'failed',
    });
  }
  const recent = [...entries.values()].sort((a, b) => b.at - a.at || a.domain.localeCompare(b.domain));
  if (recent.length <= maxDomains) return recent;
  const connected = recent.filter(entry => !entry.dns);
  let remainingDNS = Math.max(0, maxDomains - connected.length);
  return recent.filter(entry => !entry.dns || remainingDNS-- > 0).slice(0, maxDomains);
}

function suffixOptions(domain: string, baseDomain: string): string[] {
  if (!baseDomain) return [];
  if (domain === baseDomain || !domain.endsWith(`.${baseDomain}`)) return [domain];

  const subdomains = domain.slice(0, -(baseDomain.length + 1)).split('.').reverse();
  const options = [baseDomain];
  for (const label of subdomains) options.push(`${label}.${options.at(-1)}`);
  return options;
}

type SavedPolicies = Map<DomainPolicyID, { enabled: boolean; domains: Set<string> }>;

function DomainRuleActions({ entry, saved, saving, onSelect, onAdd }: {
  entry: RecentDomain;
  saved: SavedPolicies;
  saving: boolean;
  onSelect: (domain: string, suffix: string) => void;
  onAdd: (suffix: string, id: DomainPolicyID) => Promise<void>;
}) {
  const { domain, baseDomain, selectedSuffix } = entry;
  const options = suffixOptions(domain, baseDomain);
  if (!options.length) return <span className="text-zinc-500">公共后缀</span>;
  const suffix = selectedSuffix && options.includes(selectedSuffix) ? selectedSuffix : options[0];

  return (
    <div className="flex flex-nowrap items-center gap-1.5">
      <select aria-label={`${domain} 的规则后缀`} title={suffix} value={suffix} disabled={saving} onChange={event => onSelect(domain, event.target.value)} className="h-8 w-40 shrink-0 rounded-[3px] border border-white/10 bg-[#12141d] px-2 font-mono text-xs text-zinc-300 disabled:opacity-40">
        {options.map(option => <option key={option} value={option}>{option}</option>)}
      </select>
      {domainPolicies.map(policy => {
        const state = saved.get(policy.id);
        const included = state?.domains.has(suffix) ?? false;
        const action = state?.enabled === false ? `${policy.outboundLabel}已停用` : included ? `已加入${policy.outboundLabel}` : `加入${policy.outboundLabel}`;
        return <button key={policy.id} type="button" title={policy.label} aria-label={`${suffix} ${action}`} className={`${buttonClass} shrink-0`} disabled={saving || included || state?.enabled === false} onClick={() => void onAdd(suffix, policy.id)}>{action}</button>;
      })}
    </div>
  );
}

export default function RecentDomains({ active, interval }: { active: boolean; interval: number }) {
  const runtime = useRuntimePolling(runtimeApi.domainConnections, interval, !active);
  const log = useRuntimePolling(runtimeApi.domainLog, logInterval, !active);
  const fetchRules = useStore(state => state.fetchRules);
  const rules = useStore(state => state.rules);
  const [history, setHistory] = useState<DomainHistory>({ connections: null, log: null, domains: [] });
  const [search, setSearch] = useState('');
  const [resultFilter, setResultFilter] = useState<ConnectionResult | 'all'>('all');
  const [saving, setSaving] = useState(false);

  if (history.connections !== runtime.data || history.log !== log.data) {
    setHistory({
      connections: runtime.data,
      log: log.data,
      domains: collectRecentDomains(history, runtime.data, log.data),
    });
  }

  useEffect(() => { if (active) void fetchRules(); }, [active, fetchRules]);

  const saved = useMemo(() => new Map(domainPolicies.map(policy => {
    const rule = rules.find(rule => rule.id === policy.id);
    return [policy.id, { enabled: rule?.enabled ?? true, domains: new Set(rule?.values) }];
  })), [rules]);
  const term = search.trim().toLowerCase();
  const visible = history.domains.filter(({ domain, rule, outbound, result }) =>
    (resultFilter === 'all' || result === resultFilter) &&
    [domain, rule, outbound].some(value => value.toLowerCase().includes(term)));
  const filtering = Boolean(term) || resultFilter !== 'all';
  const loading = runtime.loading || log.loading;

  const selectSuffix = (domain: string, suffix: string) => {
    setHistory(previous => ({
      ...previous,
      domains: previous.domains.map(entry => entry.domain === domain ? { ...entry, selectedSuffix: suffix } : entry),
    }));
  };

  const addDomain = async (domain: string, id: DomainPolicyID) => {
    setSaving(true);
    try {
      const result = await domainPolicyApi.add(id, domain);
      const message = domainPolicySaveMessage(result);
      if (message) toast.success(message);
      await fetchRules();
    } catch (cause) {
      toast.error(errorMessage(cause, '添加域名失败'));
    } finally {
      setSaving(false);
    }
  };

  if (!active) return null;

  return (
    <div className="flex min-h-0 flex-1 flex-col text-xs" id="recent-domains-panel" role="tabpanel" aria-labelledby="recent-domains-tab">
      <div className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-white/[0.08] px-3 py-2">
        <label className="flex min-w-48 flex-1 items-center gap-2 text-zinc-400 sm:max-w-xs">
          <Search className="size-3.5 shrink-0" />
          <input aria-label="搜索最近连接的域名或策略" placeholder="搜索域名或策略" value={search} onChange={event => setSearch(event.target.value)} className="h-8 w-full rounded-[3px] border border-white/10 bg-[#12141d] px-2 text-zinc-300 outline-none focus:border-[#ff5722]" />
        </label>
        <select aria-label="筛选连接状态" value={resultFilter} onChange={event => setResultFilter(event.target.value as ConnectionResult | 'all')} className="h-8 rounded-[3px] border border-white/10 bg-[#12141d] px-2 text-zinc-300">
          <option value="all">全部状态</option>
          {Object.entries(connectionResults).map(([value, { label }]) => <option key={value} value={value}>{label}</option>)}
        </select>
        <button type="button" className={buttonClass} onClick={() => void Promise.all([runtime.refresh(), log.refresh(), fetchRules()])}><RefreshCw className={`size-3.5 ${loading ? 'animate-spin' : ''}`} />刷新</button>
      </div>
      {runtime.error && <p role="status" className="shrink-0 border-b border-amber-500/20 bg-amber-500/10 px-3 py-2 text-amber-300">{runtime.error}</p>}
      {log.error && <p role="status" className="shrink-0 border-b border-amber-500/20 bg-amber-500/10 px-3 py-2 text-amber-300">{log.error}</p>}
      <div className="min-h-0 flex-1 overflow-auto">
        <table className="w-full min-w-[43rem] text-left">
          <thead className="sticky top-0 bg-[#0e1017] text-zinc-400">
            <tr>
              <th scope="col" className="w-[32%] px-3 py-2.5 font-medium">域名</th>
              <th scope="col" className="w-[38%] px-3 py-2.5 font-medium">最近命中的策略</th>
              <th scope="col" className="whitespace-nowrap px-3 py-2.5 font-medium">连接状态</th>
              <th scope="col" className="whitespace-nowrap px-3 py-2.5 font-medium">记录时间</th>
              <th scope="col" className="whitespace-nowrap px-3 py-2.5 font-medium">添加到规则</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-white/[0.06]">
            {visible.map(entry => <tr key={entry.domain} className="text-zinc-300 hover:bg-white/[0.03]">
              <td className="break-all px-3 py-2.5 font-mono">{entry.domain}</td>
              <td className="px-3 py-2.5">
                {entry.dns ? <span className="text-zinc-400">仅 DNS 查询</span> : <>
                  <div className="break-all">{entry.outbound || '出站未知'}</div>
                  <div className="break-all pt-0.5 text-[11px] text-zinc-400">{entry.rule === 'final' ? '默认出站' : entry.rule || '规则未知'}</div>
                </>}
              </td>
              <td className={`whitespace-nowrap px-3 py-2.5 font-medium ${connectionResults[entry.result].color}`}>{connectionResults[entry.result].label}</td>
              <td className="whitespace-nowrap px-3 py-2.5 font-mono tabular-nums text-zinc-400">{new Date(entry.at).toLocaleTimeString('zh-CN', { hour12: false })}</td>
              <td className="px-3 py-2.5">
                <DomainRuleActions entry={entry} saved={saved} saving={saving} onSelect={selectSuffix} onAdd={addDomain} />
              </td>
            </tr>)}
          </tbody>
        </table>
        {!visible.length && <p className="p-8 text-center text-zinc-400">{filtering ? '没有符合条件的域名' : !runtime.data && !log.data && loading ? '正在读取连接…' : '暂无观察到的域名'}</p>}
      </div>
      <div className="shrink-0 space-y-0.5 border-t border-white/[0.08] px-3 py-2 text-[11px] leading-relaxed text-zinc-400">
        <p>显示 {visible.length} / {history.domains.length} 个域名 · 每秒读取内核日志，每 {interval / 1000} 秒采样活动连接 · 保留最近 {retentionMinutes} 分钟，最多 {maxDomains} 个</p>
        <p>成功表示内核已收到下行数据，失败来自内核的建连错误或拒绝日志，其余显示为未确认。</p>
      </div>
    </div>
  );
}
