import { useRef, useState } from 'react';
import { Button, Input, Modal, ModalBody, ModalContent, ModalFooter, ModalHeader, Radio, RadioGroup, Spinner, Textarea } from '@nextui-org/react';
import { Pencil, Plus, RefreshCw, Trash2, Upload } from 'lucide-react';
import { errorMessage } from '../api';
import { customRuleSetsApi, type CustomRuleSetSummary } from '../api/customRuleSets';
import { formatJSON } from '../utils/formatJSON';
import { toast } from './Toast';

const matchLabels: Record<string, string> = {
  domain: '完整域名',
  domain_suffix: '域名后缀',
  domain_keyword: '域名关键字',
  domain_regex: '域名正则',
};

const ruleSetTemplate = JSON.stringify({
  version: 1,
  rules: [{ domain_suffix: ['example.com'] }],
}, null, 2);

interface RuleSetEditor {
  tag?: string;
  revision?: string;
  name: string;
  json: string;
  remote: boolean;
  url: string;
  interval: string;
}

const newEditor: RuleSetEditor = { name: '', json: '', remote: false, url: '', interval: '1440' };

interface Props {
  sets: CustomRuleSetSummary[] | null;
  loadError: string;
  onReload: () => void;
  onUpdated: (sets: CustomRuleSetSummary[]) => void;
  onClose: () => void;
}

export default function CustomRuleSetManager({ sets, loadError, onReload, onUpdated, onClose }: Props) {
  const [editor, setEditor] = useState<RuleSetEditor | null>(null);
  const [deleting, setDeleting] = useState<CustomRuleSetSummary | null>(null);
  const [busy, setBusy] = useState(false);
  const [refreshing, setRefreshing] = useState<string | null>(null);
  const [error, setError] = useState('');
  const fileInput = useRef<HTMLInputElement>(null);

  const openEditor = async (set: CustomRuleSetSummary) => {
    setError('');
    setBusy(true);
    try {
      const { data, revision } = await customRuleSetsApi.get(set.tag);
      setEditor({
        ...newEditor, tag: data.tag, revision, name: data.name, json: JSON.stringify(data.source, null, 2),
        remote: !!data.remote, url: data.remote?.url ?? '',
        interval: data.remote ? String(data.remote.interval_minutes) : newEditor.interval,
      });
    } catch (cause) {
      setError(errorMessage(cause, '读取规则集失败'));
    } finally {
      setBusy(false);
    }
  };

  const loadFile = async (file?: File) => {
    if (!file) return;
    setError('');
    if (file.size > 1024 * 1024) {
      setError('规则集 JSON 最大为 1 MiB');
      return;
    }
    setBusy(true);
    try {
      const json = await file.text();
      setEditor(current => current && { ...current, name: current.name || file.name.replace(/\.json$/i, ''), json });
    } catch (cause) {
      setError(errorMessage(cause, '读取 JSON 文件失败'));
    } finally {
      setBusy(false);
    }
  };

  const formatRuleSet = () => {
    if (!editor) return;
    try {
      setEditor({ ...editor, json: formatJSON(editor.json) });
      setError('');
    } catch {
      setError('JSON 语法有误，请修正后再格式化。');
    }
  };

  const save = async () => {
    if (!editor || busy) return;
    setError('');
    let source: unknown = undefined;
    const interval = Number(editor.interval);
    if (editor.remote) {
      if (!editor.interval.trim() || !Number.isSafeInteger(interval) || interval < 0) {
        setError('更新间隔须为非负整数分钟');
        return;
      }
    } else {
      try {
        source = JSON.parse(editor.json);
      } catch {
        setError('JSON 格式有误，请检查后再保存');
        return;
      }
    }
    setBusy(true);
    try {
      const result = await customRuleSetsApi.save({
        name: editor.name, revision: editor.revision, source,
        remote: editor.remote ? { url: editor.url, interval_minutes: interval } : undefined,
      }, editor.tag);
      onUpdated(result.data);
      setEditor(null);
      if (result.application !== 'failed') {
        toast.success(result.application === 'applied' ? '规则集已保存并应用' :
          result.application === 'unchanged' ? '规则集内容没有变化' : '规则集已保存');
      }
    } catch (cause) {
      setError(errorMessage(cause, '保存规则集失败'));
    } finally {
      setBusy(false);
    }
  };

  const refresh = async (set: CustomRuleSetSummary) => {
    if (busy) return;
    setBusy(true);
    setRefreshing(set.tag);
    setError('');
    try {
      const result = await customRuleSetsApi.refresh(set.tag);
      onUpdated(result.data);
      if (!result.refresh_error && result.application !== 'failed') {
        toast.success(result.application === 'unchanged' ? '规则集已刷新，内容没有变化' :
          result.application === 'applied' ? '规则集已刷新并应用' : '规则集已刷新');
      }
    } catch (cause) {
      setError(errorMessage(cause, '刷新规则集失败'));
    } finally {
      setRefreshing(null);
      setBusy(false);
    }
  };

  const remove = async () => {
    if (!deleting || busy) return;
    setBusy(true);
    setError('');
    try {
      onUpdated(await customRuleSetsApi.delete(deleting.tag, deleting.revision));
      setDeleting(null);
      toast.success('规则集已删除');
    } catch (cause) {
      setError(errorMessage(cause, '删除规则集失败'));
      onReload();
    } finally {
      setBusy(false);
    }
  };

  const back = () => {
    setEditor(null);
    setDeleting(null);
    setError('');
  };

  return (
    <Modal isOpen onClose={onClose} size="2xl" scrollBehavior="inside" isDismissable={!busy} isKeyboardDismissDisabled={busy} hideCloseButton={busy}>
      <ModalContent>
        <ModalHeader className="border-b border-default-200">
          {editor ? (editor.tag ? '编辑自定义规则集' : '导入自定义规则集') : deleting ? '删除自定义规则集' : '自定义规则集'}
        </ModalHeader>
        <ModalBody className="gap-4 py-5">
          {editor ? (
            <>
              <Input label="规则集名称" variant="bordered" value={editor.name} isDisabled={busy} onValueChange={name => setEditor({ ...editor, name })} />
              <RadioGroup label="规则集来源" orientation="horizontal" isDisabled={busy}
                value={editor.remote ? 'remote' : 'local'} onValueChange={value => setEditor({ ...editor, remote: value === 'remote' })}>
                <Radio value="local">本地 JSON</Radio>
                <Radio value="remote">远程 URL</Radio>
              </RadioGroup>
              {editor.remote ? (
                <>
                  <Input label="远程规则集 URL" type="url" placeholder="https://example.com/rules.json"
                    description="填写 sing-box 域名规则集 JSON 的下载地址。"
                    variant="bordered" isDisabled={busy} value={editor.url} onValueChange={url => setEditor({ ...editor, url })} />
                  <Input label="更新间隔（分钟）" type="number" min={0} step={1}
                    description="默认 1440 分钟（每天一次），填 0 时仅手动刷新。"
                    variant="bordered" isDisabled={busy} value={editor.interval} onValueChange={interval => setEditor({ ...editor, interval })} />
                </>
              ) : (
                <>
                  <div className="flex flex-wrap gap-2">
                    <input ref={fileInput} type="file" accept=".json,application/json" aria-label="规则集 JSON 文件" className="hidden" onChange={event => {
                      void loadFile(event.currentTarget.files?.[0]);
                      event.currentTarget.value = '';
                    }} />
                    <Button size="sm" variant="flat" startContent={<Upload size={15} />} isDisabled={busy} onPress={() => fileInput.current?.click()}>上传 JSON</Button>
                    <Button size="sm" variant="flat" isDisabled={busy || !!editor.json.trim()} onPress={() => {
                      setEditor({ ...editor, json: ruleSetTemplate });
                      setError('');
                    }}>填充模板</Button>
                    <Button size="sm" variant="flat" isDisabled={busy || !editor.json.trim()} onPress={formatRuleSet}>格式化</Button>
                  </div>
                  <Textarea
                    label="规则集 JSON"
                    description="支持版本 1–5，识别完整域名、域名后缀、域名关键字和域名正则。"
                    placeholder="粘贴 sing-box 规则集 JSON"
                    variant="bordered" minRows={7} maxRows={14} isDisabled={busy}
                    classNames={{ input: 'font-mono text-xs' }}
                    value={editor.json} onValueChange={json => setEditor({ ...editor, json })}
                  />
                </>
              )}
              {editor.tag && <p className="break-all text-xs text-default-500">规则集标签 <code>{editor.tag}</code></p>}
            </>
          ) : deleting ? (
            <p className="text-sm">确定删除「{deleting.name}」？</p>
          ) : (
            <>
              <p className="text-sm text-default-600">导入后，在「添加分流规则」中选择自定义规则集和出站。</p>
              {loadError ? (
                <div className="flex items-center gap-2">
                  <p role="alert" className="text-sm text-danger">{loadError}</p>
                  <Button size="sm" variant="light" onPress={onReload}>重试</Button>
                </div>
              ) : !sets ? (
                <Spinner size="sm" aria-label="正在读取自定义规则集" />
              ) : !sets.length ? (
                <p className="rounded border border-default-200 p-4 text-sm text-default-500">还没有自定义规则集</p>
              ) : (
                <ul className="divide-y divide-default-200 rounded border border-default-200 px-3">
                  {sets.map(set => (
                    <li key={set.tag} className="flex flex-wrap items-start justify-between gap-2 py-3">
                      <div className="min-w-0 flex-1 basis-52 space-y-1">
                        <p className="break-words text-sm font-semibold">{set.name}</p>
                        <p className="text-xs text-default-600">
                          {[`版本 ${set.version}`, `${set.rule_count} 条规则`, ...Object.entries(set.match_counts).map(([field, count]) => `${count} 个${matchLabels[field] ?? field}`)].join(' · ')}
                        </p>
                        <p className="break-words text-xs text-default-600">
                          {set.references.length ? `引用自 ${set.references.join('、')}` : '尚未引用'}
                        </p>
                        {set.remote && (
                          <>
                            <p className="break-words text-xs text-default-600">
                              {`远程 JSON · ${set.remote.interval_minutes ? `每 ${set.remote.interval_minutes} 分钟` : '仅手动刷新'} · 上次成功 ${new Date(set.remote.last_success_at).toLocaleString()}`}
                            </p>
                            {set.remote.last_error && <p className="break-words text-xs text-danger" role="status">刷新失败，仍使用上次成功内容。{set.remote.last_error}</p>}
                          </>
                        )}
                      </div>
                      <div className="flex gap-1">
                        {set.remote && <Button size="sm" variant="light" startContent={<RefreshCw size={13} />} isDisabled={busy} isLoading={refreshing === set.tag}
                          aria-label={`刷新规则集 ${set.name}`} onPress={() => void refresh(set)}>刷新</Button>}
                        <Button size="sm" variant="light" startContent={<Pencil size={13} />} isDisabled={busy} aria-label={`编辑规则集 ${set.name}`} onPress={() => void openEditor(set)}>编辑</Button>
                        <Button size="sm" variant="light" color="danger" startContent={<Trash2 size={13} />} isDisabled={busy || !!set.references.length} aria-label={`删除规则集 ${set.name}`} onPress={() => { setError(''); setDeleting(set); }}>删除</Button>
                      </div>
                    </li>
                  ))}
                </ul>
              )}
            </>
          )}
          {error && <p role="alert" className="break-words rounded bg-danger-50 p-2 text-sm text-danger">{error}</p>}
        </ModalBody>
        <ModalFooter className="border-t border-default-200">
          <Button size="sm" variant="flat" isDisabled={busy} onPress={editor || deleting ? back : onClose}>{editor || deleting ? '返回' : '关闭'}</Button>
          {editor ? (
            <Button size="sm" color="primary" isLoading={busy} isDisabled={!editor.name.trim() || !(editor.remote ? editor.url : editor.json).trim()} onPress={() => void save()}>保存规则集</Button>
          ) : deleting ? (
            <Button size="sm" color="danger" isLoading={busy} onPress={() => void remove()}>确认删除</Button>
          ) : (
            <Button size="sm" color="primary" startContent={<Plus size={15} />} isDisabled={busy} onPress={() => { setError(''); setEditor({ ...newEditor }); }}>导入规则集</Button>
          )}
        </ModalFooter>
      </ModalContent>
    </Modal>
  );
}
