import { api } from './index';

export const domainPolicies = [
  { id: 'custom-domain-proxy', label: '自定义代理域名', outboundLabel: '代理' },
  { id: 'custom-domain-direct', label: '自定义直连域名', outboundLabel: '直连' },
] as const;

export type DomainPolicyID = typeof domainPolicies[number]['id'];

export function isDomainPolicy(id: string): id is DomainPolicyID {
  return domainPolicies.some(policy => policy.id === id);
}

interface DomainPolicyResult {
  changed: boolean;
  moved: boolean;
  application: 'saved' | 'applied' | 'failed' | 'unchanged';
  warning?: string;
}

export const domainPolicyApi = {
  add: async (id: DomainPolicyID, domain: string): Promise<DomainPolicyResult> =>
    (await api.post(`/rules/domain-policies/${id}/domains`, { domain }, { timeout: 120000 })).data,
  save: async (id: DomainPolicyID, domains: string[], previousDomains: string[]): Promise<DomainPolicyResult> =>
    (await api.put(`/rules/domain-policies/${id}`, { domains, previous_domains: previousDomains }, { timeout: 120000 })).data,
  setEnabled: async (id: DomainPolicyID, enabled: boolean): Promise<DomainPolicyResult> =>
    (await api.put(`/rules/domain-policies/${id}`, { enabled }, { timeout: 120000 })).data,
};

export function domainPolicySaveMessage(result: DomainPolicyResult): string {
  if (result.warning) return '';
  if (!result.changed) return '域名策略没有变化';
  if (result.application === 'unchanged') return '域名策略设置已保存';
  const status = result.application === 'applied' ? '域名策略已应用' : '域名策略已保存，请在配置审阅中应用';
  return result.moved ? `已从另一策略移入，${status}` : status;
}
