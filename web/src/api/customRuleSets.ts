import { api } from './index';

export type RemoteRuleSetFormat = 'source' | 'binary';

interface RemoteRuleSetSettings {
  url: string;
  interval_minutes: number;
  format?: RemoteRuleSetFormat;
  use_github_proxy?: boolean;
}

interface RemoteRuleSet extends RemoteRuleSetSettings {
  format: RemoteRuleSetFormat;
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
  delete: async (tag: string, revision: string): Promise<CustomRuleSetSummary[]> =>
    (await api.delete(`${path}/${encodeURIComponent(tag)}`, { params: { revision } })).data.data,
};
