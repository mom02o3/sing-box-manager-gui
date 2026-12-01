import { api } from './index';

interface RemoteRuleSetSettings {
  url: string;
  interval_minutes: number;
}

interface RemoteRuleSet extends RemoteRuleSetSettings {
  last_attempt_at: string;
  last_success_at: string;
  last_error?: string;
}

export interface CustomRuleSetSummary {
  tag: string;
  name: string;
  version: number;
  rule_count: number;
  match_counts: Record<string, number>;
  references: string[];
  revision: string;
  remote?: RemoteRuleSet;
}

interface RuleSetDetails {
  data: { tag: string; name: string; source: unknown; remote?: RemoteRuleSet };
  revision: string;
}

interface SaveResult {
  data: CustomRuleSetSummary[];
  application: 'saved' | 'applied' | 'failed' | 'unchanged';
  refresh_error?: string;
}

interface SaveRuleSet {
  name: string;
  source?: unknown;
  remote?: RemoteRuleSetSettings;
  revision?: string;
}

const path = '/custom-rule-sets';

export const customRuleSetsApi = {
  list: async (signal?: AbortSignal): Promise<CustomRuleSetSummary[]> => (await api.get(path, { signal })).data.data,
  get: async (tag: string): Promise<RuleSetDetails> => (await api.get(`${path}/${encodeURIComponent(tag)}`)).data,
  save: async (data: SaveRuleSet, tag?: string): Promise<SaveResult> => {
    return tag
      ? (await api.put(`${path}/${encodeURIComponent(tag)}`, data, { timeout: 120000 })).data
      : (await api.post(path, data)).data;
  },
  refresh: async (tag: string): Promise<SaveResult> =>
    (await api.post(`${path}/${encodeURIComponent(tag)}/refresh`, undefined, { timeout: 120000 })).data,
  delete: async (tag: string, revision: string): Promise<CustomRuleSetSummary[]> =>
    (await api.delete(`${path}/${encodeURIComponent(tag)}`, { params: { revision } })).data.data,
};
