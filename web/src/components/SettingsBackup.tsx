import { useState } from 'react';
import type { ChangeEvent } from 'react';
import { Button, Modal, ModalBody, ModalContent, ModalFooter, ModalHeader } from '@nextui-org/react';
import { Download, History, Upload } from 'lucide-react';
import { Link } from 'react-router-dom';
import axios from 'axios';
import { errorMessage } from '../api';
import { backupParts, settingsBackupApi } from '../api/settingsBackup';
import type { BackupPart, BackupPreview } from '../api/settingsBackup';
import { toast } from './Toast';

type Action = 'export' | 'import' | 'restore';
const allParts = backupParts.map(part => part.id);
const title: Record<Action, string> = {
  export: '导出 SBM 备份',
  import: '导入 SBM 备份',
  restore: '恢复上次导入前的内容',
};
const settingLabels: Record<string, string> = {
  log_level: '日志级别', final_outbound: '默认出站', ruleset_base_url: '规则集来源',
  subscription_interval: '订阅更新间隔', github_proxy: 'GitHub 代理',
  proxy_dns: '代理 DNS', direct_dns: '直连 DNS', hosts: 'Hosts', split_dns: 'Split DNS',
  draft: '补丁草案', published: '已发布补丁',
};

function backupError(error: unknown) {
  if (axios.isAxiosError(error) && typeof error.response?.data === 'string') {
    try { return JSON.parse(error.response.data).error || '备份操作失败'; }
    catch { return '备份操作失败'; }
  }
  return errorMessage(error, '备份操作失败');
}

export default function SettingsBackup({ pending, unsaved, applyPath, onSaved }: {
  pending: boolean;
  unsaved: boolean;
  applyPath: string;
  onSaved: () => Promise<void>;
}) {
  const [action, setAction] = useState<Action | null>(null);
  const [file, setFile] = useState<File | null>(null);
  const [available, setAvailable] = useState<BackupPart[]>([]);
  const [parts, setParts] = useState<BackupPart[]>([]);
  const [preview, setPreview] = useState<BackupPreview | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');

  const open = async (next: Action) => {
    setAction(next);
    setFile(null);
    setPreview(null);
    setError('');
    setAvailable(next === 'export' ? allParts : []);
    setParts(next === 'export' ? allParts : []);
    if (next === 'restore') {
      setBusy(true);
      try { setPreview((await settingsBackupApi.recovery()).data.data); }
      catch (reason) { setError(backupError(reason)); }
      finally { setBusy(false); }
    }
  };

  const chooseFile = async (event: ChangeEvent<HTMLInputElement>) => {
    const chosen = event.currentTarget.files?.[0];
    setFile(null);
    setAvailable([]);
    setParts([]);
    setPreview(null);
    setError('');
    if (!chosen) return;
    if (chosen.size > 16 * 1024 * 1024) {
      setError('备份文件超过 16 MiB');
      return;
    }
    setBusy(true);
    try {
      const backup = JSON.parse(await chosen.text());
      if (!backup || backup.format !== 'sbm-settings-backup') {
        setError('请选择 SBM 导出的备份 JSON 文件');
        return;
      }
      if (backup.version !== 1) {
        setError('此 SBM 备份版本暂不支持');
        return;
      }
      const contained = allParts.filter(part => backup.sections && Object.hasOwn(backup.sections, part));
      if (!contained.length) {
        setError('备份文件没有可导入的部分');
        return;
      }
      setFile(chosen);
      setAvailable(contained);
      setParts(contained);
    } catch {
      setError('无法读取备份 JSON 文件');
    } finally {
      setBusy(false);
    }
  };

  const select = (next: BackupPart[]) => {
    setParts(next);
    setError('');
    setPreview(null);
  };

  const run = async () => {
    setBusy(true);
    setError('');
    try {
      if (action === 'export') {
        const result = await settingsBackupApi.export(parts);
        const url = URL.createObjectURL(new Blob([result.data], { type: 'application/json' }));
        const link = document.createElement('a');
        link.href = url;
        link.download = `sbm-backup-${new Date().toISOString().slice(0, 10)}.json`;
        link.click();
        setTimeout(() => URL.revokeObjectURL(url), 1000);
        setAction(null);
      } else if (action === 'import' && file && !preview) {
        setPreview((await settingsBackupApi.preview(file, parts)).data.data);
      } else if (preview) {
        const result = action === 'import' && file
          ? await settingsBackupApi.import(file, parts, preview.revision)
          : await settingsBackupApi.restore(preview.revision);
        await onSaved();
        setAction(null);
        setFile(null);
        toast.success(result.data.message);
      }
    } catch (reason) {
      setError(backupError(reason));
      if (preview && axios.isAxiosError(reason) && reason.response?.status === 409) {
        setPreview(null);
      }
    } finally {
      setBusy(false);
    }
  };

  const hasChanges = preview?.changes.some(change => change.changed);
  const primaryLabel = action === 'export' ? '下载备份'
    : action === 'restore' ? '确认恢复'
      : preview ? '确认导入' : '预览导入';

  return (
    <section className="rounded-[4px] border border-zinc-200 bg-white p-4 dark:border-white/10 dark:bg-[#0b0c10]">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 className="font-semibold text-zinc-900 dark:text-zinc-100">SBM 配置备份</h2>
          <p className="mt-1 text-xs text-zinc-500 dark:text-zinc-400">在不同机器间同步已保存的规则、订阅、节点和设置。</p>
        </div>
        <div className="flex flex-wrap gap-2">
          <Button size="sm" variant="flat" startContent={<Download size={14} />} onPress={() => void open('export')}>导出备份</Button>
          <Button size="sm" variant="flat" startContent={<Upload size={14} />} onPress={() => void open('import')}>导入备份</Button>
          <Button size="sm" variant="light" startContent={<History size={14} />} onPress={() => void open('restore')}>恢复上次导入</Button>
        </div>
      </div>
      {pending && <p className="mt-3 text-xs text-amber-700 dark:text-amber-300">
        导入的草案等待应用，期间暂停自动应用。<Link to={applyPath} className="ml-2 font-medium underline">前往检查与应用</Link>
      </p>}
      <Modal isOpen={action !== null} onClose={() => setAction(null)} scrollBehavior="inside" size="lg"
        isDismissable={!busy} isKeyboardDismissDisabled={busy} hideCloseButton={busy}>
        <ModalContent>
          <ModalHeader>{action ? title[action] : ''}</ModalHeader>
          <ModalBody className="text-sm">
            {action === 'import' && <label className="flex flex-col gap-2 font-medium">
              备份 JSON 文件
              <input type="file" accept=".json,application/json" onChange={event => void chooseFile(event)} disabled={busy}
                className="w-full rounded border border-zinc-300 p-2 text-xs dark:border-white/20" />
            </label>}
            {available.length > 0 && <fieldset disabled={busy} className="space-y-2">
              <legend className="mb-1 font-medium">{action === 'export' ? '要导出的内容' : '要导入的内容'}</legend>
              <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
                {backupParts.filter(part => available.includes(part.id)).map(part => (
                  <label key={part.id} className="flex items-center gap-2 rounded border border-zinc-200 px-3 py-2 dark:border-white/10">
                    <input type="checkbox" checked={parts.includes(part.id)} className="accent-[#ff5722]"
                      onChange={event => select(event.target.checked ? [...parts, part.id] : parts.filter(id => id !== part.id))} />
                    {part.label}
                  </label>
                ))}
              </div>
              <div className="flex gap-3 text-xs text-zinc-600 dark:text-zinc-400">
                <button type="button" className="underline" onClick={() => select(available)}>全选</button>
                <button type="button" className="underline" onClick={() => select([])}>取消全选</button>
              </div>
            </fieldset>}
            {action !== 'restore' && <p className="text-xs leading-relaxed text-zinc-500 dark:text-zinc-400">
              端口、内核路径、TUN、网关拓扑、设备策略、管理凭据和浏览器偏好使用本机设置。
            </p>}
            {action === 'export' && (parts.includes('subscriptions') || parts.includes('manual_nodes') || parts.includes('config_patch')) &&
              <p className="text-xs text-amber-700 dark:text-amber-300">备份会携带所选订阅的链接、所选节点的凭据和补丁里的自定义内容，请妥善保管。</p>}
            {preview && <div className="space-y-2 rounded border border-zinc-200 p-3 dark:border-white/10" aria-live="polite">
              <h3 className="font-medium">变更预览</h3>
              <ul className="space-y-1 text-xs">
                {preview.changes.map(change => <li key={change.section} className="flex justify-between gap-2">
                  <span>{backupParts.find(part => part.id === change.section)?.label}</span>
                  <span className="text-right">{change.fields?.length
                    ? change.fields.map(field => settingLabels[field] ?? field).join('、')
                    : change.changed ? `覆盖 · ${change.before} → ${change.after} 项` : '内容相同'}</span>
                </li>)}
              </ul>
              {!!hasChanges && <p className="text-xs text-zinc-500 dark:text-zinc-400">
                {action === 'restore' ? '恢复会覆盖上次导入涉及的部分。' : '所选部分将覆盖本机对应内容，导入前会保存恢复点。'}保存后请手动应用草案。
              </p>}
              {preview.blocker && <p role="alert" className="text-xs text-red-600 dark:text-red-400">{preview.blocker}</p>}
            </div>}
            {unsaved && <p className="text-xs text-amber-700 dark:text-amber-300">
              {action === 'export' ? '备份取自已保存的设置。' : '确认后会重新载入设置，当前表单中未保存的编辑会丢失。'}
            </p>}
            {error && <p role="alert" className="text-xs text-red-600 dark:text-red-400">{error}</p>}
          </ModalBody>
          <ModalFooter>
            <Button size="sm" variant="flat" isDisabled={busy} onPress={() => setAction(null)}>关闭</Button>
            <Button size="sm" className="bg-[#ff5722] text-white" isLoading={busy}
              isDisabled={preview ? !!preview.blocker || !hasChanges : !parts.length}
              onPress={() => void run()}>{primaryLabel}</Button>
          </ModalFooter>
        </ModalContent>
      </Modal>
    </section>
  );
}
