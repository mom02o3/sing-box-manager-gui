import { useCallback, useEffect, useMemo, useState } from 'react';
import { Button, Checkbox, Input, Modal, ModalBody, ModalContent, ModalFooter, ModalHeader, Switch, useDisclosure } from '@nextui-org/react';
import { AlertCircle, AppWindow, Play, Plus, RefreshCw, Search, Trash2 } from 'lucide-react';
import { Link } from 'react-router-dom';
import { errorMessage, jailApi, type JailDesktopEntry } from '../api';
import { toast } from '../components/Toast';
import ConfirmModal from '../components/ConfirmModal';

const sectionClass = 'rounded border border-zinc-200 bg-white dark:border-white/10 dark:bg-zinc-950';

interface JailStatus {
  available: boolean;
  enabled: boolean;
  reason: string;
  installed_path?: string;
}

export default function JailApps() {
  const [status, setStatus] = useState<JailStatus | null>(null);
  const [apps, setApps] = useState<JailDesktopEntry[]>([]);
  const [candidates, setCandidates] = useState<JailDesktopEntry[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadingCandidates, setLoadingCandidates] = useState(false);
  const [unavailable, setUnavailable] = useState('');
  const [busyFile, setBusyFile] = useState('');
  const [adding, setAdding] = useState(false);
  const [changingVisibility, setChangingVisibility] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [query, setQuery] = useState('');
  const [pendingAdd, setPendingAdd] = useState<JailDesktopEntry | null>(null);
  const [hideOriginal, setHideOriginal] = useState(false);
  const [pendingDelete, setPendingDelete] = useState<JailDesktopEntry | null>(null);
  const { isOpen, onOpen, onClose } = useDisclosure();

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const [statusRes, appsRes] = await Promise.all([jailApi.status(), jailApi.apps()]);
      setStatus(statusRes.data.data);
      setApps(appsRes.data.data || []);
      setUnavailable('');
    } catch (error) {
      setUnavailable(errorMessage(error, '无法读取 jail 应用'));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const openAdd = async () => {
    onOpen();
    setQuery('');
    setLoadingCandidates(true);
    try {
      const res = await jailApi.candidates();
      setCandidates(res.data.data || []);
    } catch (error) {
      toast.error(errorMessage(error, '无法读取已安装的应用'));
    } finally {
      setLoadingCandidates(false);
    }
  };

  const closeAddConfirmation = () => {
    if (adding) return;
    setPendingAdd(null);
    setHideOriginal(false);
  };

  const add = async () => {
    if (!pendingAdd || adding) return;
    const entry = pendingAdd;
    setAdding(true);
    try {
      await jailApi.add(entry.path, hideOriginal);
      // 添加成功后连同“选择已安装的应用”列表一起关闭，不要把用户留在候选列表里。
      setPendingAdd(null);
      setHideOriginal(false);
      setQuery('');
      onClose();
      toast.success(`已生成 ${entry.name} 的 jail 启动器`);
      setCandidates((current) => current.map((item) => (item.path === entry.path ? { ...item, added: true } : item)));
      await load();
    } catch (error) {
      toast.error(errorMessage(error, '生成 jail 启动器失败'));
    } finally {
      setAdding(false);
    }
  };

  const setOriginalHidden = async (entry: JailDesktopEntry, hidden: boolean) => {
    if (loading || busyFile || changingVisibility) return;
    setChangingVisibility(true);
    setBusyFile(entry.file);
    try {
      const res = await jailApi.setOriginalHidden(entry.file, hidden);
      const saved = res.data.data.hidden_original;
      setApps((current) => current.map((item) => item.file === entry.file ? { ...item, hidden_original: saved } : item));
    } catch (error) {
      toast.error(errorMessage(error, '无法更改原启动器的隐藏状态'));
    } finally {
      setBusyFile('');
      setChangingVisibility(false);
    }
  };

  const launch = async (entry: JailDesktopEntry) => {
    setBusyFile(entry.file);
    try {
      const res = await jailApi.launch(entry.file);
      toast.success(res.data?.message || `已启动 ${entry.name}`);
    } catch (error) {
      toast.error(errorMessage(error, '启动失败'));
    } finally {
      setBusyFile('');
    }
  };
  const remove = async () => {
    if (!pendingDelete || deleting) return; // 确认按钮只有 isLoading，没有禁用，重复点击要在这里挡住。
    setDeleting(true);
    setBusyFile(pendingDelete.file);
    try {
      const res = await jailApi.remove(pendingDelete.file);
      if (res.data?.warning) toast.error(res.data.warning);
      else toast.success(`已删除 ${pendingDelete.name}`);
      setPendingDelete(null);
      await load();
    } catch (error) {
      toast.error(errorMessage(error, '删除失败'));
    } finally {
      setDeleting(false);
      setBusyFile('');
    }
  };

  const filtered = useMemo(() => {
    const keyword = query.trim().toLowerCase();
    if (!keyword) return candidates;
    return candidates.filter((entry) =>
      [entry.name, entry.comment, entry.file, entry.exec].some((value) => value?.toLowerCase().includes(keyword))
    );
  }, [candidates, query]);

  if (unavailable) {
    return (
      <div className={`${sectionClass} flex items-start gap-2.5 p-5 font-mono text-xs text-danger`}>
        <AlertCircle className="size-4 shrink-0 mt-0.5" />
        <span className="flex-1">{unavailable}</span>
        <Button
          size="sm"
          variant="flat"
          className="font-mono text-xs rounded-[3px] shrink-0"
          startContent={<RefreshCw className="size-3.5" />}
          isLoading={loading}
          onPress={() => void load()}
        >
          重试
        </Button>
      </div>
    );
  }

  return (
    <div className="space-y-6">
      <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-3">
        <div>
          <h1 className="text-xl md:text-2xl font-semibold text-zinc-900 dark:text-white tracking-tight">
            Jail 应用管理
          </h1>
          <p className="text-xs text-zinc-500 dark:text-zinc-400 mt-1 max-w-2xl leading-relaxed">
            把已有的 .desktop 改写成经 jail-run 启动的版本。
          </p>
        </div>
        <div className="flex items-center gap-2 shrink-0">
          <Button
            size="sm"
            variant="flat"
            className="font-mono text-xs rounded-[3px]"
            startContent={<RefreshCw className="size-3.5" />}
            isLoading={loading}
            isDisabled={changingVisibility}
            onPress={() => void load()}
          >
            刷新
          </Button>
          <Button
            size="sm"
            className="font-mono text-xs font-semibold rounded-[3px] bg-[#ff5722] text-white px-4"
            startContent={<Plus className="size-3.5" />}
            onPress={() => void openAdd()}
          >
            添加应用
          </Button>
        </div>
      </div>

      {status && !status.enabled && (
        <div className="flex items-start gap-2.5 rounded border border-warning/40 bg-warning/10 p-4 font-mono text-xs text-warning">
          <AlertCircle className="size-4 shrink-0 mt-0.5" />
          <span>
            jail 网络命名空间未开启，生成启动器不受影响，但启动应用前需要先在{' '}
            <Link to="/settings" className="underline">系统设置</Link> 里开启。
          </span>
        </div>
      )}

      <div className={`${sectionClass} px-4 py-2.5`}>
        {!loading && <p className="mb-1 text-xs text-zinc-500">共 {apps.length} 个应用</p>}
        {apps.length === 0 ? (
          <p className="font-mono text-xs text-zinc-500 py-6 text-center">
            {loading ? '正在读取…' : '还没有 jail 应用。点击右上角“添加应用”从已安装的应用里选择。'}
          </p>
        ) : (
          <ul className="divide-y divide-zinc-200 dark:divide-white/10">
            {apps.map((entry) => (
              <li key={entry.file} className="flex flex-col gap-2 py-2 lg:flex-row lg:items-center lg:gap-4">
                <div className="min-w-0 flex-1">
                  <div className="flex items-center gap-2">
                    <AppWindow className="size-4 text-[#ff5722] shrink-0" />
                    <span className="font-medium text-sm text-zinc-900 dark:text-zinc-100 truncate">{entry.name}</span>
                    {!entry.managed && (
                      <span className="shrink-0 font-mono text-[10px] px-1.5 py-0.5 rounded-[2px] border border-zinc-300 dark:border-white/10 text-zinc-500">
                        手动创建
                      </span>
                    )}
                  </div>
                  <p className="mt-0.5 break-all font-mono text-[11px] leading-4 text-zinc-500">
                    {entry.file}{entry.origin && <> · 来源：{entry.origin}</>}
                  </p>
                  <p className="break-all font-mono text-[11px] leading-4 text-zinc-400">{entry.exec}</p>
                </div>
                <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5 lg:shrink-0 lg:flex-nowrap">
                  <div className="shrink-0" title={entry.origin ? undefined : '没有原启动器记录'}>
                    <Switch
                      size="sm"
                      aria-label={`隐藏 ${entry.name} 的原启动器`}
                      isSelected={entry.hidden_original}
                      isDisabled={!entry.managed || !entry.origin || loading || !!busyFile}
                      onValueChange={(hidden) => void setOriginalHidden(entry, hidden)}
                      classNames={{ label: 'text-xs text-zinc-600 dark:text-zinc-400' }}
                    >
                      隐藏原启动器
                    </Switch>
                  </div>
                  <div className="flex shrink-0 items-center gap-2">
                    <Button
                      size="sm"
                      className="font-mono text-xs rounded-[3px] bg-[#ff5722] text-white"
                      startContent={<Play className="size-3.5" />}
                      isLoading={!changingVisibility && !deleting && busyFile === entry.file}
                      isDisabled={!!busyFile}
                      onPress={() => void launch(entry)}
                    >
                      启动
                    </Button>
                    <Button
                      size="sm"
                      variant="flat"
                      color="danger"
                      className="font-mono text-xs rounded-[3px]"
                      startContent={<Trash2 className="size-3.5" />}
                      isDisabled={!entry.managed || !!busyFile}
                      title={entry.managed ? '删除启动器文件' : '手动创建的 jail 启动器不在这里删除'}
                      onPress={() => setPendingDelete(entry)}
                    >
                      删除
                    </Button>
                  </div>
                </div>
              </li>
            ))}
          </ul>
        )}
      </div>

      <Modal
        isOpen={isOpen && !pendingAdd}
        onClose={() => { if (!pendingAdd) onClose(); }}
        size="3xl"
        scrollBehavior="inside"
        classNames={{
          base: 'bg-[#0b0c10] border border-white/[0.1] rounded-[4px] text-zinc-100',
          header: 'border-b border-white/[0.08] font-mono text-sm text-white',
          body: 'py-4 px-4',
          footer: 'border-t border-white/[0.08]',
        }}
      >
        <ModalContent>
          <ModalHeader>选择已安装的应用</ModalHeader>
          <ModalBody>
            <Input
              size="sm"
              placeholder="搜索应用名称、文件名或命令"
              value={query}
              onValueChange={setQuery}
              startContent={<Search className="size-3.5 text-zinc-500" />}
              classNames={{ input: 'font-mono text-xs' }}
            />
            {loadingCandidates ? (
              <p className="font-mono text-xs text-zinc-500 py-6 text-center">正在扫描应用目录…</p>
            ) : filtered.length === 0 ? (
              <p className="font-mono text-xs text-zinc-500 py-6 text-center">没有可添加的应用</p>
            ) : (
              <ul className="divide-y divide-white/[0.08]">
                {filtered.map((entry) => (
                  <li key={entry.path} className="py-2.5 flex items-center justify-between gap-3">
                    <div className="min-w-0">
                      <p className="text-sm text-zinc-100 truncate">{entry.name}</p>
                      <p className="font-mono text-[11px] text-zinc-500 break-all">{entry.path}</p>
                      <p className="font-mono text-[11px] text-zinc-600 break-all">{entry.exec}</p>
                    </div>
                    <Button
                      size="sm"
                      className="font-mono text-xs rounded-[3px] bg-[#ff5722] text-white shrink-0"
                      isDisabled={entry.added || adding}
                      onPress={() => {
                        setHideOriginal(false);
                        setPendingAdd(entry);
                      }}
                    >
                      {entry.added ? '已添加' : '添加'}
                    </Button>
                  </li>
                ))}
              </ul>
            )}
          </ModalBody>
          <ModalFooter>
            <Button size="sm" variant="light" className="font-mono text-xs text-zinc-400" onPress={onClose}>
              关闭
            </Button>
          </ModalFooter>
        </ModalContent>
      </Modal>

      <ConfirmModal
        title="确认添加应用"
        isOpen={pendingAdd !== null}
        busy={adding}
        onClose={closeAddConfirmation}
        onConfirm={() => void add()}
        confirmLabel="确认添加"
      >
        <p>为「{pendingAdd?.name}」创建 jail 启动器？</p>
        <Checkbox size="sm" isDisabled={adding} isSelected={hideOriginal} onValueChange={setHideOriginal}>
          同时隐藏原启动器
        </Checkbox>
        <p className="text-zinc-400">之后可在应用列表里关闭隐藏，或删除 jail 启动器以恢复原来的设置。</p>
      </ConfirmModal>

      <ConfirmModal
        title="删除 jail 启动器"
        isOpen={pendingDelete !== null}
        busy={deleting}
        onClose={() => setPendingDelete(null)}
        onConfirm={() => void remove()}
        confirmLabel="删除"
      >
        <p>
          将删除 <span className="font-mono">{pendingDelete?.file}</span>。已启动的进程不会被结束。
        </p>
        {pendingDelete?.hidden_original ? (
          <p>
            原应用启动器 <span className="font-mono">{pendingDelete.origin}</span> 会恢复为隐藏前的状态。
          </p>
        ) : (
          <p>
            原应用 <span className="font-mono">{pendingDelete?.origin}</span> 不受影响。
          </p>
        )}
      </ConfirmModal>
    </div>
  );
}
