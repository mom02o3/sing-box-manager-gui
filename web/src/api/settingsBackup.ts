import { api } from './index';

export const backupParts = [
  { id: 'rules', label: '自定义分流规则' },
  { id: 'rule_groups', label: '预设规则组' },
  { id: 'custom_rule_sets', label: '自定义规则集' },
  { id: 'subscriptions', label: '订阅与排除配置' },
  { id: 'manual_nodes', label: '手动节点' },
  { id: 'filters', label: '筛选组' },
  { id: 'dns', label: 'DNS 与 Hosts' },
  { id: 'general', label: '通用设置' },
  { id: 'config_patch', label: '高级配置补丁' },
] as const;

export type BackupPart = typeof backupParts[number]['id'];

export interface BackupPreview {
  revision: string;
  changes: { section: BackupPart; before: number; after: number; changed: boolean; fields?: string[] }[];
  blocker?: string;
}

const base = '/settings/backup';

export const settingsBackupApi = {
  export: (parts: BackupPart[]) => api.get<string>(`${base}/export`, {
    params: { sections: parts.join(',') }, responseType: 'text',
  }),
  preview: (file: File, parts: BackupPart[]) => api.post<{ data: BackupPreview }>(`${base}/preview`, file, {
    headers: { 'Content-Type': 'application/json' }, params: { sections: parts.join(',') },
  }),
  import: (file: File, parts: BackupPart[], revision: string) => api.post<{ message: string }>(`${base}/import`, file, {
    headers: { 'Content-Type': 'application/json' }, params: { sections: parts.join(','), revision }, timeout: 120000,
  }),
  recovery: () => api.get<{ data: BackupPreview }>(`${base}/recovery`),
  restore: (revision: string) => api.post<{ message: string }>(`${base}/recovery`, undefined, {
    params: { revision }, timeout: 120000,
  }),
};
