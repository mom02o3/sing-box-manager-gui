import { api } from './index';

export interface CustomRuleSetSummary {
  tag: string;
  name: string;
  version: number;
  rule_count: number;
  match_counts: Record<string, number>;
  references: string[];
  revision: string;
}

interface RuleSetDetails {
  data: { tag: string; name: string; source: unknown };
  revision: string;
}

interface SaveResult {
  data: CustomRuleSetSummary[];
  application: 'saved' | 'applied' | 'failed' | 'unchanged';
}

const path = '/custom-rule-sets';

export const customRuleSetsApi = {
  list: async (signal?: AbortSignal): Promise<CustomRuleSetSummary[]> => (await api.get(path, { signal })).data.data,
  get: async (tag: string): Promise<RuleSetDetails> => (await api.get(`${path}/${encodeURIComponent(tag)}`)).data,
  save: async (name: string, source: unknown, tag?: string, revision?: string): Promise<SaveResult> => {
    const data = { name, source, revision };
    return tag
      ? (await api.put(`${path}/${encodeURIComponent(tag)}`, data, { timeout: 120000 })).data
      : (await api.post(path, data)).data;
  },
  delete: async (tag: string, revision: string): Promise<CustomRuleSetSummary[]> =>
    (await api.delete(`${path}/${encodeURIComponent(tag)}`, { params: { revision } })).data.data,
};
