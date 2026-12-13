import { useDraftCloseGuard } from '../hooks/useUnsavedChanges';
import { useRef, useState } from 'react';
import { Button, Checkbox, Input, Modal, ModalBody, ModalContent, ModalFooter, ModalHeader, Radio, RadioGroup, Spinner, Textarea } from '@nextui-org/react';
import { Pencil, Plus, Trash2, Upload } from 'lucide-react';
import { errorMessage } from '../api';
import { customRuleSetsApi, type CustomRuleSetSummary, type RemoteRuleSetFormat } from '../api/customRuleSets';
import { formatJSON } from '../utils/formatJSON';
import { toast } from './Toast';
import { AppSelect, SelectItem } from './AppSelect';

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
  format: RemoteRuleSetFormat | 'auto';
  interval: string;
  useGitHubProxy: boolean;
}

const newEditor: RuleSetEditor = { name: '', json: '', remote: true, url: '', format: 'auto', interval: '1440', useGitHubProxy: false };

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
  const [error, setError] = useState('');
  useDraftCloseGuard(editor !== null, editor, busy);
  const fileInput = useRef<HTMLInputElement>(null);

  const openEditor = async (set: CustomRuleSetSummary) => {
    setError('');
    setBusy(true);
    try {
      const { data, revision } = await customRuleSetsApi.get(set.tag);
      setEditor({
        ...newEditor, tag: data.tag, revision, name: data.name, json: data.remote ? '' : JSON.stringify(data.source, null, 2),
        remote: !!data.remote, url: data.remote?.url ?? '',
        format: data.remote?.format ?? 'auto',
        interval: data.remote ? String(data.remote.interval_minutes) : newEditor.interval,
        useGitHubProxy: !!data.remote?.use_github_proxy,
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
      if (!Number.isSafeInteger(interval) || interval < 1) {
        setError('更新间隔须为正整数分钟');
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
        remote: editor.remote ? {
          url: editor.url,
          format: editor.format === 'auto' ? undefined : editor.format,
          interval_minutes: interval,
          use_github_proxy: editor.useGitHubProxy,
        } : undefined,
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
                <Radio value="remote">远程 URL（由 sing-box 下载）</Radio>
                <Radio value="local">本地 JSON</Radio>
              </RadioGroup>
              {editor.remote ? (
                <>
                  <Input label="远程规则集 URL" type="url" placeholder="https://example.com/rules.srs"
                    variant="bordered" isDisabled={busy} value={editor.url} onValueChange={url => setEditor({ ...editor, url })} />
                  <AppSelect label="规则集格式" selectedKeys={[editor.format]} disallowEmptySelection isDisabled={busy}
                    onChange={event => setEditor({ ...editor, format: event.target.value as RuleSetEditor['format'] })}>
                    <SelectItem key="auto">按 URL 后缀识别</SelectItem>
                    <SelectItem key="binary">SRS 二进制</SelectItem>
                    <SelectItem key="source">JSON 源文件</SelectItem>
                  </AppSelect>
                  <Input label="更新间隔（分钟）" type="number" min={1} step={1}
                    description="默认每天更新一次。"
                    variant="bordered" isDisabled={busy} value={editor.interval} onValueChange={interval => setEditor({ ...editor, interval })} />
                  <div>
                    <Checkbox size="sm" isDisabled={busy} isSelected={editor.useGitHubProxy} aria-describedby="rule-set-mirror-help"
                      onValueChange={useGitHubProxy => setEditor({ ...editor, useGitHubProxy })}>
                      使用 GitHub 下载加速镜像
                    </Checkbox>
                    <p id="rule-set-mirror-help" className="mt-1 text-xs text-default-600">使用系统设置中的镜像。镜像地址留空时使用原始 URL。</p>
                  </div>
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
                        {set.remote ? (
                          <p className="text-xs text-default-600">
                            {`远程 ${set.remote.format === 'binary' ? 'SRS' : 'JSON'} · 每 ${set.remote.interval_minutes} 分钟更新${set.remote.use_github_proxy ? ' · 使用 GitHub 镜像' : ''}`}
                          </p>
                        ) : (
                          <p className="text-xs text-default-600">
                            {[`版本 ${set.version}`, `${set.rule_count} 条规则`, ...Object.entries(set.match_counts).map(([field, count]) => `${count} 个${matchLabels[field] ?? field}`)].join(' · ')}
                          </p>
                        )}
                        <p className="break-words text-xs text-default-600">
                          {set.references.length ? `引用自 ${set.references.join('、')}` : '尚未引用'}
                        </p>
                      </div>
                      <div className="flex gap-1">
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
