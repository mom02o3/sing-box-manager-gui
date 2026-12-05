import { api } from './index';

export interface SubscriptionExclusion {
  id: string;
  name: string;
  keywords: string[];
}

export interface SubscriptionExclusionPreview {
  revision: string;
  subscriptions: {
    id: string;
    name: string;
    enabled: boolean;
    node_count: number;
    old_excluded: number;
    excluded: { tag: string; keyword: string }[];
  }[];
  validation_error?: string;
}

export const subscriptionExclusionApi = {
  list: async (): Promise<SubscriptionExclusion[]> =>
    (await api.get('/subscription-exclusions')).data.data ?? [],
  preview: async (profile: SubscriptionExclusion): Promise<SubscriptionExclusionPreview> =>
    (await api.post('/subscription-exclusions/preview', profile)).data.data,
  save: async (profile: SubscriptionExclusion, revision: string): Promise<SubscriptionExclusion> => {
    const payload = { ...profile, revision };
    const response = profile.id
      ? await api.put('/subscription-exclusions/' + profile.id, payload)
      : await api.post('/subscription-exclusions', payload);
    return response.data.data;
  },
  delete: (id: string) => api.delete('/subscription-exclusions/' + id),
};
