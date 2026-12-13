import { useCallback, useEffect, useEffectEvent, useState } from 'react';
import { Button } from '@nextui-org/react';
import { registerUnsavedChanges } from '../utils/unsavedChanges';
import { isAxiosError } from 'axios';
import { Link } from 'react-router-dom';
import { configApi, errorMessage, gatewayApi, kernelApi } from '../api';
import { useStore } from '../store';
import { useDesktopMode } from '../store/desktopMode';
import ConfirmModal from '../components/ConfirmModal';
import { toast } from '../components/Toast';
import ConfigPreview from '../components/ConfigPreview';
import type { ConfigPreviewInfo } from '../components/ConfigPreview';
import ConfigDiffView from '../components/ConfigDiffView';
import type { ConfigSplitDiff } from '../components/ConfigDiffView';
import ConfigPatchEditor from '../components/ConfigPatchEditor';
import type { ConfigPatchChange, ConfigPatchState } from '../components/ConfigPatchEditor';

interface ConfigVersion {name: string; hash: string; updated_at: string; bytes: number; preview: string; preview_info?: ConfigPreviewInfo}
interface ConfigDiff { current: string; candidate: string; changed: boolean; current_info?: ConfigPreviewInfo; candidate_info?: ConfigPreviewInfo; split?: ConfigSplitDiff; patch_changes?: ConfigPatchChange[] | null; patch_revision?: string }

export default function Configuration() {
  const desktop = useDesktopMode();
  const [versions, setVersions] = useState<ConfigVersion[]>([]);
  const [restoreHash,setRestoreHash] = useState('');
  const [diff, setDiff] = useState<ConfigDiff | null>(null);
  const [busy, setBusy] = useState('');
  const [error, setError] = useState('');
  const [patchError, setPatchError] = useState('');
  const [checkResult, setCheckResult] = useState('');
  const [checkedRevision, setCheckedRevision] = useState('');
  const [patch, setPatch] = useState<ConfigPatchState | null>(null);
  const [patchInput, setPatchInput] = useState<{ text: string; revision: string } | null>(null);
  const [confirm, setConfirm] = useState(false);
  const [platform, setPlatform] = useState('未知');
  const [gatewayEnabled, setGatewayEnabled] = useState(false);
  const settings = useStore((state) => state.settings);
  const refreshStatus = useStore((state) => state.fetchServiceStatus);
  const backupPending = useStore((state) => state.backupPendingApply);
  const patchDraft = patch?.draft || '[]';
  const patchText = patchInput?.text ?? patchDraft;
  const patchDirty = patchText !== patchDraft;
  const patchConflict = patchDirty && patchInput?.revision !== patch?.revision;
  const patchPending = patch?.pending ?? false;
  const patchPreview = diff?.patch_revision && diff.patch_revision === patch?.revision ? diff : null;
  const gateway = settings?.deployment_role === 'gateway';
  const canApplyHere = !gateway || (gatewayEnabled && patchPending);

  const refresh = useCallback(async () => {
    setBusy('preview'); setError(''); setPatchError(''); setCheckedRevision(''); setCheckResult('');
    // 桌面应用没有 /gateway/status，平台信息改从 /kernel/info 取（同样来自 runtime.GOOS）。
    const [preview, platformInfo, history, patchState] = await Promise.allSettled([
      configApi.diff(), desktop ? kernelApi.getInfo() : gatewayApi.status(), configApi.versions(), configApi.getPatch(),
    ]);
    const candidate: ConfigDiff | null = preview.status === 'fulfilled' ? preview.value.data.data : null;
    const savedPatch: ConfigPatchState | null = patchState.status === 'fulfilled' ? patchState.value.data.data : null;
    const previewStale = candidate && savedPatch && candidate.patch_revision !== savedPatch.revision;
    setDiff(previewStale ? null : candidate);
    if (previewStale) setPatchError('补丁草案在预览期间已变化，请重新拉取对比');
    if (preview.status === 'rejected') setPatchError(errorMessage(preview.reason, '候选配置预览失败'));
    if (platformInfo.status === 'fulfilled') {
      const info = platformInfo.value.data.data;
      setPlatform((desktop ? info.os : info.platform) || '未知');
      if (!desktop) setGatewayEnabled(info.enabled === true);
    }
    if (history.status === 'fulfilled') setVersions(history.value.data.data);
    if (savedPatch) setPatch(savedPatch);
    const failed = [patchState, platformInfo, history].find((result) => result.status === 'rejected');
    if (failed?.status === 'rejected') setError(errorMessage(failed.reason, '配置预览失败'));
    setBusy('');
  }, [desktop]);
  useEffect(() => { void useStore.getState().fetchSettings(); void refresh(); }, [refresh]);

  const editPatch = (value: string | null) => {
    if (!patch) return;
    setPatchInput((current) => value === null || value === patchDraft
      ? null
      : { text: value, revision: current?.revision ?? patch.revision });
    setCheckedRevision('');
    setCheckResult('');
    if (value !== null) setPatchError('');
  };

  // closing 表示桌面应用关闭窗口前的保存：窗口随后就要关闭，不等候选配置预览刷新；
  // 补丁编辑区可能是折叠的，失败时另用提示告诉用户原因。
  const savePatch = async (draft: string, closing = false): Promise<boolean> => {
    if (!patchInput || patchConflict) return false;
    setBusy('patch'); setPatchError('');
    let saved = false;
    try {
      const response = await configApi.savePatch(draft, patchInput.revision);
      setPatch(response.data.data);
      setPatchInput(null);
      saved = true;
      if (!closing) await refresh();
    } catch (cause) {
      if (isAxiosError(cause) && cause.response?.status === 409) await refresh();
      const message = errorMessage(cause, '保存补丁草案失败');
      setPatchError(message);
      if (closing) toast.error(message);
    } finally {
      setBusy('');
    }
    if (saved && closing) void refresh();
    return saved;
  };
  // 桌面应用关闭窗口时，用户可以在对话框中直接保存补丁草案；校验与“保存并预览”一致。
  const savePatchBeforeClose = useEffectEvent(async () => {
    if (busy || patchConflict) {
      toast.info('补丁草案正在处理或存在版本冲突，请在配置审阅页处理后再关闭窗口');
      return false;
    }
    const draft = patchText.trim();
    let valid = false;
    try { valid = Array.isArray(JSON.parse(draft || '[]')); } catch { /* 下面统一提示 */ }
    if (!valid) {
      const message = '补丁草案必须是有效的 JSON 操作数组，修正后再保存';
      setPatchError(message);
      toast.error(message);
      return false;
    }
    return savePatch(draft, true);
  });
  useEffect(() => {
    if (!patchDirty) return;
    return registerUnsavedChanges({ summary: '配置审阅：高级配置补丁草案', save: () => savePatchBeforeClose() });
  }, [patchDirty]);

  const check = async () => {
    setBusy('check'); setError(''); setCheckedRevision(''); setCheckResult('');
    try {
      const { data } = await configApi.check();
      if (data.data.hash !== diff?.candidate_info?.hash || data.data.patch_revision !== diff?.patch_revision || data.data.patch_revision !== patch?.revision) {
        // 页面停留期间配置或补丁变了：自动重新拉取，避免用户卡在“请重新拉取对比”。
        await refresh();
        setError('候选配置已变化，已重新拉取对比，请再次校验');
        return false;
      }
      setCheckResult(data.message);
      setCheckedRevision(data.data.revision);
      return true;
    } catch (cause) {
      setError(errorMessage(cause, '候选配置校验失败'));
      return false;
    } finally {
      setBusy('');
    }
  };

  const reviewForApply = async () => {
    if (patchPending && !(await check())) return;
    setConfirm(true);
  };

  const apply = async () => {
    setBusy('apply'); setError('');
    try { await configApi.apply(checkedRevision); toast.success('配置已校验并应用；运行中的实例已通过健康检查'); await useStore.getState().fetchSettings(); await refreshStatus(); await refresh(); }
    catch (cause) {
      setCheckedRevision(''); setCheckResult('');
      if (isAxiosError(cause) && cause.response?.status === 409) await refresh();
      setError(errorMessage(cause, '应用失败，请查看恢复结果'));
    }
    finally { setBusy(''); setConfirm(false); }
  };

  const restore = async () => {
    setBusy('restore');setError('');
    try {const response=await configApi.restore(restoreHash);toast.success(response.data.message);await useStore.getState().fetchSettings();await refreshStatus();await refresh();}
    catch(cause){setError(errorMessage(cause,'版本恢复失败'));}
    finally{setBusy('');setRestoreHash('');}
  };
  return (
    <div className="space-y-6">
      {/* 极客头部 */}
      <div className="flex flex-col md:flex-row md:items-end justify-between gap-4 border-b border-zinc-200/80 dark:border-white/[0.08] pb-5">
        <div>
          <h1 className="text-2xl font-bold tracking-tight text-zinc-900 dark:text-white font-sans flex items-center gap-3">
            配置审阅与发布
          </h1>
        </div>

        <div className="flex items-center gap-2 font-mono text-xs">
          <span className="px-2 py-1 rounded-[2px] bg-zinc-100 dark:bg-white/[0.04] border border-zinc-200 dark:border-white/[0.08] text-zinc-700 dark:text-zinc-300">
            ROLE: <b className="text-zinc-900 dark:text-white">{settings?.deployment_role === 'gateway' ? 'GATEWAY' : 'STANDALONE'}</b>
          </span>
          <span className="px-2 py-1 rounded-[2px] bg-zinc-100 dark:bg-white/[0.04] border border-zinc-200 dark:border-white/[0.08] text-zinc-700 dark:text-zinc-300">
            OS: <b className="text-zinc-900 dark:text-white">{platform}</b>
          </span>
        </div>
      </div>

      <div className="flex flex-wrap items-center gap-4 text-xs font-mono">
        <Link className="text-[#ff5722] hover:text-[#ff6e40] flex items-center gap-1 transition-colors" to="/configuration/import">
          <span>&rarr; 导入外部 sing-box JSON 配置</span>
        </Link>
        <span className="text-zinc-700">|</span>
        <Link className="text-zinc-400 hover:text-white transition-colors" to="/rules">
          查看分流规则匹配优先级
        </Link>
      </div>

      <p className="text-xs font-mono text-zinc-500">
        比较已应用的 JSON 配置与根据当前设置编译的候选配置。差异和原文预览均已在服务端脱敏。
      </p>

      {patch && (
        <ConfigPatchEditor
          state={patch}
          value={patchText}
          dirty={patchDirty}
          conflict={patchConflict}
          busy={busy}
          error={patchError}
          changes={patchPreview?.patch_changes ?? []}
          onChange={editPatch}
          onReset={() => {
            editPatch(null);
            if (!patchPreview) void refresh();
            else setPatchError('');
          }}
          onKeepEdits={() => setPatchInput({ text: patchText, revision: patch.revision })}
          onSave={savePatch}
        />
      )}

      {(error || (!patch && patchError)) ? (
        <div role="alert" className="p-3.5 rounded-[3px] bg-rose-500/10 border border-rose-500/30 text-rose-400 font-mono text-xs whitespace-pre-wrap">
          [ERROR] {error || patchError}
        </div>
      ) : null}

      {backupPending && diff?.changed && (
        <div className="rounded-[3px] border border-amber-500/40 bg-amber-500/10 p-3 font-mono text-xs leading-relaxed text-amber-800 dark:text-amber-200">
          导入的备份仍是草案，尚未生效，期间自动应用已暂停。请按顺序操作：① 校验候选配置语法 ② 立即原子应用配置 ③ 在弹窗中确认。
        </div>
      )}

      {/* 控制操作栏 */}
      <div className="flex flex-wrap items-center gap-2.5 font-mono text-xs">
        <Button
          size="sm"
          className="rounded-[3px] font-mono text-xs border border-white/[0.1] bg-[#12141d] hover:bg-[#181c28] text-zinc-200"
          isDisabled={!!busy}
          isLoading={busy === 'preview'}
          onPress={refresh}
        >
          重新拉取对比
        </Button>
        {!patchPending && (
          <Button
            size="sm"
            className="rounded-[3px] font-mono text-xs border border-cyan-600/40 bg-cyan-500/10 text-cyan-800 hover:bg-cyan-500/20 dark:border-cyan-500/30 dark:text-cyan-300"
            isDisabled={!!busy || !patchPreview || patchDirty}
            isLoading={busy === 'check'}
            onPress={check}
          >
            校验候选配置语法
          </Button>
        )}
        <Button
          size="sm"
          className="rounded-[3px] font-mono text-xs bg-[#ff5722] hover:bg-[#ff6e40] text-black font-semibold uppercase tracking-wider shadow-geek-glow"
          isDisabled={!!busy || patchDirty || !canApplyHere || (patchPending ? !patchPreview : !checkedRevision)}
          isLoading={patchPending && busy === 'check'}
          onPress={reviewForApply}
        >
          {patchPending ? '校验并发布补丁' : '立即原子应用配置'}
        </Button>
        {gateway && !canApplyHere && (
          <Link to="/gateway" className="text-xs font-mono text-[#ff5722] hover:underline self-center ml-2">
            网关模式请在「部署与设备」中安全应用 &rarr;
          </Link>
        )}
      </div>

      {!patchPending && !patchDirty && canApplyHere && diff?.changed && (
        <p className="font-mono text-xs text-zinc-500 dark:text-zinc-400">
          {checkedRevision ? '校验已通过，可以应用候选配置。' : '应用前需先校验候选配置语法；校验通过后「立即原子应用配置」才可点击。'}
        </p>
      )}

      {diff && (
        <div className="space-y-3 font-mono text-xs">
          <div className="flex items-center gap-2 text-zinc-400">
            <span className={`size-2 rounded-full ${diff.changed ? 'bg-amber-400' : 'bg-emerald-400'}`}></span>
            <span>{diff.changed ? 'DIFF STATUS: 存在未应用的改动 (PENDING CHANGES)' : 'DIFF STATUS: 候选配置与当前一致 (IN SYNC)'}</span>
          </div>

          {diff.changed && <ConfigDiffView split={diff.split} />}
          <details className="rounded border border-zinc-200 bg-white dark:border-white/10 dark:bg-[#0b0c10]">
            <summary className="cursor-pointer px-3 py-2.5 font-semibold text-zinc-700 dark:text-zinc-300">原文预览与下载</summary>
            <div className="grid gap-4 border-t border-zinc-200 p-3 dark:border-white/10 xl:grid-cols-2">
              {([
                { title: '当前已生效配置', content: diff.current, source: 'current' as const, info: diff.current_info },
                { title: '候选配置', content: diff.candidate, source: 'candidate' as const, info: diff.candidate_info },
              ]).map((item) => (
                <div key={item.source} className="min-w-0 space-y-2 rounded border border-zinc-200 bg-[#050608] p-3 dark:border-white/10">
                  <h3 className="font-semibold text-zinc-700 dark:text-zinc-200">{item.title}</h3>
                  <ConfigPreview content={item.content} info={item.info} source={item.source} patchDraft={item.source === 'candidate'} />
                </div>
              ))}
            </div>
          </details>
        </div>
      )}

      {/* 校验结果控制台 */}
      {Boolean(checkResult) && (
        <div className="rounded-[4px] border border-emerald-500/30 bg-[#070b09] overflow-hidden font-mono text-xs">
          <div className="h-8 px-4 border-b border-emerald-500/20 bg-emerald-950/20 flex items-center justify-between text-emerald-400">
            <span>语法与运行时依赖校验通过</span>
            <span className="text-[10px]">OK</span>
          </div>
          <pre className="p-4 text-[11px] text-zinc-300 whitespace-pre-wrap break-all">
            {checkResult}
          </pre>
        </div>
      )}

      {/* 配置版本流水线 */}
      <div className="rounded-[4px] border border-white/[0.08] bg-[#0b0c10] overflow-hidden">
        <div className="h-9 px-4 border-b border-white/[0.08] bg-[#0e1017] flex items-center justify-between">
          <span className="font-mono text-xs text-white font-semibold">历史快照</span>
        </div>
        <div className="p-4 space-y-3 font-mono text-xs">
          <p className="text-zinc-500 text-[11px]">
            系统自动保留当前版本与上一次备份版本。若新配置出现意外，可一键校验并安全回滚。
          </p>
          <div className="space-y-2">
            {versions.map((version) => (
              <div key={version.name} className="flex flex-wrap items-center justify-between p-3 rounded-[3px] bg-[#07080b] border border-white/[0.05] gap-3">
                <div className="flex items-center gap-3">
                  <span className={`text-[10px] px-1.5 py-0.5 rounded-[2px] font-bold ${version.name === 'current' ? 'bg-emerald-500/10 text-emerald-400 border border-emerald-500/30' : 'bg-white/[0.05] text-zinc-400 border border-white/[0.08]'}`}>
                    {version.name === 'current' ? 'CURRENT' : 'PREVIOUS'}
                  </span>
                  <span className="text-zinc-300 font-semibold">{version.hash.slice(0, 12)}</span>
                  <span className="text-zinc-500 text-[11px]">{new Date(version.updated_at).toLocaleString()}</span>
                  <span className="text-zinc-600 text-[10px]">{version.bytes} bytes</span>
                </div>
                {version.name === 'previous' && (
                  <Button
                    size="sm"
                    className="rounded-[2px] font-mono text-xs bg-amber-500/10 border border-amber-500/20 text-amber-800 dark:text-amber-300 hover:bg-amber-500/20"
                    isDisabled={!!busy}
                    onPress={() => setRestoreHash(version.hash)}
                  >
                    恢复此版本
                  </Button>
                )}
              </div>
            ))}
          </div>
        </div>
      </div>

      <ConfirmModal
        isOpen={!!restoreHash}
        title="恢复前一配置快照"
        busy={busy === 'restore'}
        onClose={() => setRestoreHash('')}
        onConfirm={restore}
        confirmLabel="校验并回滚"
      >
        <div className="space-y-3 font-mono text-xs">
          <p>前一版本必须通过内核语法校验；运行中的实例会重启并做健康检查，失败自动恢复。</p>
          <ConfigPreview content={versions.find((v) => v.name === 'previous')?.preview || ''} info={versions.find((v) => v.name === 'previous')?.preview_info} source="previous" />
        </div>
      </ConfirmModal>

      <ConfirmModal
        isOpen={confirm}
        title={patchPending ? '发布补丁并应用配置' : '应用并激活候选配置'}
        busy={busy === 'apply'}
        onClose={() => setConfirm(false)}
        onConfirm={apply}
        confirmLabel={patchPending ? '确认发布' : '原子应用并重启'}
      >
        <p className="font-mono text-xs text-zinc-300 leading-relaxed">
          服务端会重新生成并校验候选配置，备份当前配置，再原子切换并检查内核健康状态。正在活跃的长连接可能会短暂重置。
          {patchPending && ' 补丁草案会随本次配置发布，并用于后续自动应用。'}
        </p>
      </ConfirmModal>
    </div>
  );
}
