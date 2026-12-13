import { useDraftCloseGuard } from '../hooks/useUnsavedChanges';
import { useState } from 'react';
import { Button, Input, Modal, ModalBody, ModalContent, ModalFooter, ModalHeader } from '@nextui-org/react';
import { errorMessage } from '../api';
import { subscriptionExclusionApi, type SubscriptionExclusion, type SubscriptionExclusionPreview } from '../api/subscriptionExclusions';
import type { Subscription } from '../store';
import ConfirmModal from './ConfirmModal';
import { toast } from './Toast';

type ProfileDraft = { id: string; name: string; keywords: string };

export default function SubscriptionExclusions({ profiles, subscriptions, onSave, onDelete }: {
  profiles: SubscriptionExclusion[];
  subscriptions: Subscription[];
  onSave: (profile: SubscriptionExclusion) => void;
  onDelete: (id: string) => void;
}) {
  const [draft, setDraft] = useState<ProfileDraft | null>(null);
  const [preview, setPreview] = useState<SubscriptionExclusionPreview | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<SubscriptionExclusion | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  useDraftCloseGuard(draft !== null, draft, busy);

  function edit(profile?: SubscriptionExclusion) {
    setPreview(null);
    setError('');
    setDraft(profile
      ? { id: profile.id, name: profile.name, keywords: profile.keywords.join('|') }
      : { id: '', name: '', keywords: '' });
  }

  function changeDraft(patch: Partial<ProfileDraft>) {
    setDraft(current => current && { ...current, ...patch });
    setPreview(null);
    setError('');
  }

  async function previewOrSave() {
    if (!draft || busy) return;
    const profile = { ...draft, keywords: draft.keywords.split('|').map(word => word.trim()).filter(Boolean) };
    setBusy(true);
    setError('');
    try {
      if (preview) {
        onSave(await subscriptionExclusionApi.save(profile, preview.revision));
        setDraft(null);
        toast.success('排除配置已保存');
      } else {
        setPreview(await subscriptionExclusionApi.preview(profile));
      }
    } catch (cause) {
      setPreview(null);
      setError(errorMessage(cause, '排除配置操作失败'));
    } finally {
      setBusy(false);
    }
  }

  async function remove() {
    if (!deleteTarget || busy) return;
    setBusy(true);
    try {
      await subscriptionExclusionApi.delete(deleteTarget.id);
      onDelete(deleteTarget.id);
      toast.success('排除配置已删除');
    } catch (cause) {
      toast.error(errorMessage(cause, '删除排除配置失败'));
    } finally {
      setDeleteTarget(null);
      setBusy(false);
    }
  }

  return (
    <section className="space-y-3 pt-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="text-sm text-default-600">各订阅可引用同一份排除配置。代理分组统一使用筛选后的节点。</p>
        <Button size="sm" color="primary" onPress={() => edit()}>添加排除配置</Button>
      </div>
      {profiles.length === 0 && <p className="rounded border border-default-200 p-4 text-sm text-default-500">暂无排除配置</p>}
      {profiles.map(profile => {
        const references = subscriptions.filter(sub => sub.exclusion_id === profile.id);
        return (
          <div key={profile.id} className="flex flex-wrap items-start justify-between gap-3 rounded border border-default-200 p-3">
            <div className="min-w-0 space-y-1">
              <h3 className="break-words text-sm font-semibold">{profile.name}</h3>
              <p className="break-words text-sm text-default-600">{profile.keywords.join(' | ')}</p>
              <p className="break-words text-xs text-default-500">
                {references.length ? '引用订阅：' + references.map(sub => sub.name).join('、') : '暂无订阅引用'}
              </p>
            </div>
            <div className="flex gap-2">
              <Button size="sm" variant="flat" aria-label={'编辑 ' + profile.name} onPress={() => edit(profile)}>编辑</Button>
              <Button size="sm" variant="light" color="danger" aria-label={'删除 ' + profile.name}
                isDisabled={references.length > 0} onPress={() => setDeleteTarget(profile)}>删除</Button>
            </div>
          </div>
        );
      })}
      <Modal isOpen={draft !== null} onClose={() => setDraft(null)} isDismissable={!busy}
        isKeyboardDismissDisabled={busy} hideCloseButton={busy} scrollBehavior="inside">
        <ModalContent>
          <ModalHeader>{draft?.id ? '编辑排除配置' : '添加排除配置'}</ModalHeader>
          <ModalBody>
            <Input label="配置名称" value={draft?.name ?? ''} isDisabled={busy}
              onValueChange={name => changeDraft({ name })} />
            <Input label="排除关键字" value={draft?.keywords ?? ''} isDisabled={busy}
              description="用半角竖线 | 分隔，节点名命中任意一个词即排除。"
              onValueChange={keywords => changeDraft({ keywords })} />
            {preview && (
              <section className="space-y-2" aria-label="引用影响">
                <h3 className="text-sm font-medium">引用影响</h3>
                {preview.subscriptions.length === 0 && <p className="text-sm text-default-500">暂无订阅引用</p>}
                <div className="max-h-64 space-y-2 overflow-y-auto">
                  {preview.subscriptions.map(sub => (
                    <details key={sub.id} className="rounded border border-default-200 px-3 py-2 text-sm">
                      <summary className="cursor-pointer break-words">
                        {sub.name}{sub.enabled ? '' : '（已停用）'} · 排除 {sub.old_excluded} → {sub.excluded.length} 个 · 可用 {sub.node_count - sub.excluded.length} 个
                      </summary>
                      <ul className="mt-2 space-y-1 text-xs text-default-600">
                        {sub.excluded.map((node, index) => (
                          <li className="break-words" key={index}>{node.tag} · 命中 {node.keyword}</li>
                        ))}
                      </ul>
                    </details>
                  ))}
                </div>
              </section>
            )}
            {(error || preview?.validation_error) && (
              <p className="break-words text-sm text-danger" role="alert">{error || preview?.validation_error}</p>
            )}
          </ModalBody>
          <ModalFooter>
            <Button variant="flat" isDisabled={busy} onPress={() => setDraft(null)}>取消</Button>
            <Button color="primary" isLoading={busy}
              isDisabled={!draft?.name.trim() || !draft.keywords.split('|').some(word => word.trim()) || !!preview?.validation_error}
              onPress={() => void previewOrSave()}>{preview ? '保存配置' : '预览影响'}</Button>
          </ModalFooter>
        </ModalContent>
      </Modal>
      <ConfirmModal title="删除排除配置" isOpen={deleteTarget !== null} busy={busy}
        onClose={() => setDeleteTarget(null)} onConfirm={() => void remove()} confirmLabel="删除">
        <p>删除「{deleteTarget?.name}」？</p>
      </ConfirmModal>
    </section>
  );
}
