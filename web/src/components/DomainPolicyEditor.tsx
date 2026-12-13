import useUnsavedChanges from '../hooks/useUnsavedChanges';
import { useState } from 'react';
import { Button, Modal, ModalBody, ModalContent, ModalFooter, ModalHeader, Textarea } from '@nextui-org/react';
import { errorMessage } from '../api';
import { domainPolicyApi, domainPolicySaveMessage, type DomainPolicyID } from '../api/domainPolicies';
import { toast } from './Toast';

interface Props {
  id: DomainPolicyID;
  name: string;
  values: string[];
  autoApply: boolean;
  onClose: () => void;
  onReload: () => Promise<void>;
  onSaved: () => void;
}

export default function DomainPolicyEditor({ id, name, values, autoApply, onClose, onReload, onSaved }: Props) {
  const [previous, setPrevious] = useState(values);
  const [text, setText] = useState(values.join('\n'));
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');
  useUnsavedChanges(text !== previous.join('\n'), saving);

  const save = async () => {
    setSaving(true);
    setError('');
    try {
      const domains = text.split('\n').map(value => value.trim()).filter(Boolean);
      const result = await domainPolicyApi.save(id, domains, previous);
      const message = domainPolicySaveMessage(result);
      if (message) toast.success(message);
      onSaved();
      onClose();
    } catch (cause) {
      setError(errorMessage(cause, '保存域名策略失败'));
      await onReload();
    } finally {
      setSaving(false);
    }
  };

  return (
    <Modal isOpen onClose={onClose} isDismissable={!saving} isKeyboardDismissDisabled={saving} hideCloseButton={saving} size="2xl" scrollBehavior="inside" classNames={{ base: 'rounded bg-white text-zinc-800 dark:bg-[#12141d] dark:text-zinc-200' }}>
      <ModalContent>
        <ModalHeader>编辑{name}</ModalHeader>
        <ModalBody className="gap-4">
          <p className="text-xs leading-relaxed text-zinc-500 dark:text-zinc-400">每行一个后缀，例如 example.com，匹配该域名及其子域名。两条策略都启用时，相同后缀会移至当前策略，范围重叠时直连先匹配。</p>
          <Textarea
            label="域名后缀"
            placeholder="example.com"
            value={text}
            onValueChange={setText}
            minRows={6}
            maxRows={16}
            isDisabled={saving}
            classNames={{ input: 'font-mono text-xs' }}
          />
          <p className="text-xs text-zinc-500">{autoApply ? '保存后自动应用配置，运行中的内核可能短暂重启。' : '保存后可在配置审阅中应用。'}</p>
          {error && <div role="alert" className="rounded bg-rose-500/10 p-3 text-xs text-rose-700 dark:text-rose-300">
            <p>{error}</p>
            {values.join('\n') !== previous.join('\n') && <Button size="sm" variant="light" isDisabled={saving} onPress={() => {
              setPrevious(values);
              setText(values.join('\n'));
              setError('');
            }}>载入最新列表（替换当前输入）</Button>}
          </div>}
        </ModalBody>
        <ModalFooter>
          <Button variant="light" isDisabled={saving} onPress={onClose}>取消</Button>
          <Button className="rounded bg-[#ff5722] text-white" isLoading={saving} onPress={() => void save()}>保存</Button>
        </ModalFooter>
      </ModalContent>
    </Modal>
  );
}
