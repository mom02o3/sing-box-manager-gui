import { errorMessage } from '../api';
import { useDesktopMode } from '../store/desktopMode';
import { useCallback, useEffect, useEffectEvent, useMemo, useState, useRef } from 'react';
import {
  Input,
  Button,
  Switch,
  Modal,
  ModalContent,
  ModalHeader,
  ModalBody,
  ModalFooter,
  Progress,
  Textarea,
  useDisclosure,
} from '@nextui-org/react';
import { AppSelect, SelectItem } from '../components/AppSelect';
import FinalOutboundSelect from '../components/FinalOutboundSelect';
import {
  Save,
  Download,
  Terminal,
  CheckCircle,
  AlertCircle,
  Plus,
  Pencil,
  Trash2,
  Server,
  Eye,
  EyeOff,
  Copy,
  RefreshCw,
  Wifi,
  Shield,
  Layers,
  Globe,
  Radio,
  Cpu,
  RotateCcw,
} from 'lucide-react';
import { useStore } from '../store';
import type { Settings as SettingsType, HostEntry } from '../store';
import { daemonApi, desktopTunApi, kernelApi, settingsApi } from '../api';
import type { DesktopTunState } from '../api';
import { toast } from '../components/Toast';
import ConfirmModal from '../components/ConfirmModal';
import PanelPreferences from '../components/PanelPreferences';
import DesktopWindowPreference from '../components/DesktopWindowPreference';
import PasswordSettings from '../components/PasswordSettings';
import UpdatePanel from '../components/UpdatePanel';
import SettingsBackup from '../components/SettingsBackup';
import { copyText } from '../utils/clipboard';
import { Link } from 'react-router-dom';
import { changedSettingKeys } from '../utils/settingsDirty';
import { registerUnsavedChanges } from '../utils/unsavedChanges';

function randomSecret() {
  return Array.from(crypto.getRandomValues(new Uint8Array(24)), (byte) =>
    byte.toString(16).padStart(2, '0')
  ).join('');
}

// 未保存提示里展示的字段名；未收录的字段直接显示原始键名。
const settingLabels: Record<string, string> = {
  singbox_path: '内核路径',
  config_path: '配置文件路径',
  mixed_port: '混合代理端口',
  tun_enabled: 'TUN 虚拟网卡',
  jail_netns: 'jail 网络命名空间',
  allow_lan: '局域网访问',
  proxy_dns: '代理 DNS',
  direct_dns: '直连 DNS',
  hosts: 'Hosts 映射',
  web_port: '管理端口',
  clash_api_port: 'Clash API 端口',
  clash_ui_path: 'Clash UI 路径',
  clash_api_secret: '内核控制接口密钥',
  log_level: '日志级别',
  dns_query_log_enabled: 'DNS 查询记录',
  final_outbound: '默认出站',
  ruleset_base_url: '规则集来源',
  auto_start_singbox: '开机自启内核',
  auto_restart_singbox: '内核意外退出自动重启',
  auto_apply: '自动应用',
  subscription_interval: '订阅更新间隔',
  github_proxy: 'GitHub 代理',
  deployment_role: '部署角色',
  gateway: '网关配置',
  device_groups: '设备分组',
  devices: '设备',
  split_dns: 'Split DNS',
  proxy_plan: '代理方案',
};

function describeChanges(keys: string[]) {
  return keys.map((key) => settingLabels[key] || key).join('、');
}

interface TunCapability {
  available: boolean;
  can_authorize?: boolean;
  reason?: string;
  hint?: string;
}

interface KernelInfo {
  installed: boolean;
  version: string;
  path: string;
  os: string;
  arch: string;
  tun?: TunCapability;
  // 服务部署下 TUN 意图未生效的原因（无权限时按 mixed 降级运行）。
  tun_degraded?: string;
}

interface DownloadProgress {
  status: 'idle' | 'preparing' | 'downloading' | 'extracting' | 'installing' | 'completed' | 'error';
  progress: number;
  message: string;
  downloaded?: number;
  total?: number;
}

interface GithubRelease {
  tag_name: string;
  name: string;
}

export default function Settings() {
  const desktop = useDesktopMode();
  const { settings, fetchSettings, updateSettings, backupPendingApply } = useStore();
  const [formData, setFormData] = useState<SettingsType | null>(null);
  // 最近一次从后端读到的设置，作为"已保存"的基准，用来判断表单是否有未保存修改。
  const [savedSettings, setSavedSettings] = useState<SettingsType | null>(null);
  const [daemonStatus, setDaemonStatus] = useState<{ installed: boolean; running: boolean; supported: boolean } | null>(null);

  // 内核相关状态
  const [kernelInfo, setKernelInfo] = useState<KernelInfo | null>(null);
  // 桌面 TUN 是会话内开关：状态只来自 /desktop/tun，不写进设置表单。
  const [tunState, setTunState] = useState<DesktopTunState | null>(null);
  const [tunBusy, setTunBusy] = useState(false);
  const [releases, setReleases] = useState<GithubRelease[]>([]);
  const [selectedVersion, setSelectedVersion] = useState<string>('');
  const [showDownloadModal, setShowDownloadModal] = useState(false);
  const [downloading, setDownloading] = useState(false);
  const [downloadProgress, setDownloadProgress] = useState<DownloadProgress | null>(null);
  const pollIntervalRef = useRef<ReturnType<typeof setInterval> | null>(null);

  // Hosts 相关状态
  const [systemHosts, setSystemHosts] = useState<HostEntry[]>([]);
  const { isOpen: isHostModalOpen, onOpen: onHostModalOpen, onClose: onHostModalClose } = useDisclosure();
  const [editingHost, setEditingHost] = useState<HostEntry | null>(null);
  const [hostFormData, setHostFormData] = useState({ domain: '', enabled: true });
  const [ipsText, setIpsText] = useState('');

  // 密钥显示状态与卸载确认
  const [showSecret, setShowSecret] = useState(false);
  const [uninstallConfirm, setUninstallConfirm] = useState(false);
  const [saving, setSaving] = useState(false);
  const [coreAutoStart, setCoreAutoStart] = useState<boolean | null>(null);
  const [savingCoreAutoStart, setSavingCoreAutoStart] = useState(false);
  const [coreAutoRestart, setCoreAutoRestart] = useState<boolean | null>(null);
  const [savingCoreAutoRestart, setSavingCoreAutoRestart] = useState(false);
  // jail（仅 Linux 桌面）：能力与开关由 /desktop/jail 提供
  const [jailInfo, setJailInfo] = useState<{ available: boolean; enabled: boolean; reason: string; installed_path?: string } | null>(null);

  const fetchJailInfo = useCallback(async () => {
    try {
      const res = await kernelApi.getDesktopJail();
      setJailInfo(res.data.data);
    } catch {
      // 探测失败时保留上一次的结果：不能在未知状态下把用户已开启的 jail 提交成关闭。
    }
  }, []);

  const fetchTunState = useCallback(async () => {
    try {
      setTunState(await desktopTunApi.status());
    } catch {
      // 探测失败时保留上一次结果，避免把仍然生效的 TUN 显示成关闭。
    }
  }, []);
  const fetchKernelInfo = useCallback(async () => {
    try {
      const res = await kernelApi.getInfo();
      setKernelInfo(res.data.data);
    } catch (error) {
      toast.error(errorMessage(error, '请求失败，请检查管理服务'));
    }
  }, []);

  useEffect(() => {
    fetchSettings();
    if (!desktop) fetchDaemonStatus();
    fetchKernelInfo();
    fetchSystemHosts();
    if (desktop) {
      void fetchJailInfo();
      void fetchTunState();
    }
  }, [desktop, fetchSettings, fetchKernelInfo, fetchJailInfo, fetchTunState]);

  useEffect(() => {
    if (settings) {
      setSavedSettings(settings);
      setFormData(settings);
    }
  }, [settings]);

  // 托盘切换 TUN 后重新读取权威状态，不再复用事件里的布尔值。

  useEffect(() => {
    if (!desktop) return;
    const syncTrayTun = () => {
      // 托盘切换由后端权威落盘，这里重新读取状态而不是复用事件里的布尔值。
      void fetchTunState();
      void fetchKernelInfo();
    };
    window.addEventListener('sbm:desktop-tun-changed', syncTrayTun);
    return () => window.removeEventListener('sbm:desktop-tun-changed', syncTrayTun);
  }, [desktop, fetchKernelInfo, fetchTunState]);

  useEffect(() => {
    return () => {
      if (pollIntervalRef.current) {
        clearInterval(pollIntervalRef.current);
      }
    };
  }, []);

  // 服务部署保留 TUN 意图：无权限时后端按 mixed 降级运行并给出原因，
  // 界面不再把表单改成关闭，否则一次打开页面就会清掉用户的设置。
  const baseline = savedSettings;
  const changedKeys = useMemo(
    () => (formData && baseline ? changedSettingKeys(formData, baseline) : []),
    [formData, baseline]
  );
  const isDirty = changedKeys.length > 0;
  const tunControlsBusy = saving;
  const changeSummary = describeChanges(changedKeys);

  const handleDiscard = () => {
    if (!baseline) return;
    setFormData(baseline);
    toast.info('已放弃未保存的修改');
  };

  // 有未保存修改时关闭页面/窗口会直接丢失编辑，交给浏览器拦截确认。
  useEffect(() => {
    if (!isDirty) return;
    const warn = (event: BeforeUnloadEvent) => {
      event.preventDefault();
      event.returnValue = '';
    };
    window.addEventListener('beforeunload', warn);
    return () => window.removeEventListener('beforeunload', warn);
  }, [isDirty]);

  const fetchSystemHosts = async () => {
    try {
      const res = await settingsApi.getSystemHosts();
      setSystemHosts(res.data.data || []);
    } catch (error) {
      toast.error(errorMessage(error, '请求失败，请检查管理服务'));
    }
  };

  const handleAddHost = () => {
    setEditingHost(null);
    setHostFormData({ domain: '', enabled: true });
    setIpsText('');
    onHostModalOpen();
  };

  const handleEditHost = (host: HostEntry) => {
    setEditingHost(host);
    setHostFormData({ domain: host.domain, enabled: host.enabled });
    setIpsText(host.ips.join('\n'));
    onHostModalOpen();
  };

  const handleDeleteHost = (id: string) => {
    if (!formData?.hosts) return;
    setFormData({
      ...formData,
      hosts: formData.hosts.filter((h) => h.id !== id),
    });
  };

  const handleToggleHost = (id: string, enabled: boolean) => {
    if (!formData?.hosts) return;
    setFormData({
      ...formData,
      hosts: formData.hosts.map((h) => (h.id === id ? { ...h, enabled } : h)),
    });
  };

  const handleSubmitHost = () => {
    const ips = ipsText
      .split('\n')
      .map((ip) => ip.trim())
      .filter((ip) => ip);

    const ipv4Regex = /^(\d{1,3}\.){3}\d{1,3}$/;
    const ipv6Regex = /^([a-fA-F0-9:]+)$/;
    const invalidIps = ips.filter((ip) => !ipv4Regex.test(ip) && !ipv6Regex.test(ip));
    if (invalidIps.length > 0) {
      toast.error(`无效的 IP 地址: ${invalidIps.join(', ')}`);
      return;
    }

    const domainRegex = /^[a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?)*$/;
    if (!domainRegex.test(hostFormData.domain)) {
      toast.error('无效的域名格式');
      return;
    }

    if (ips.length === 0) {
      toast.error('请输入至少一个 IP 地址');
      return;
    }

    const hosts = formData?.hosts || [];

    if (editingHost) {
      setFormData({
        ...formData!,
        hosts: hosts.map((h) =>
          h.id === editingHost.id
            ? { ...h, domain: hostFormData.domain, ips, enabled: hostFormData.enabled }
            : h
        ),
      });
    } else {
      const newHost: HostEntry = {
        id: crypto.randomUUID(),
        domain: hostFormData.domain,
        ips,
        enabled: hostFormData.enabled,
      };
      setFormData({
        ...formData!,
        hosts: [...hosts, newHost],
      });
    }

    onHostModalClose();
  };

  const fetchDaemonStatus = async () => {
    try {
      const res = await daemonApi.status();
      setDaemonStatus(res.data.data);
    } catch (error) {
      toast.error(errorMessage(error, '请求失败，请检查管理服务'));
    }
  };

  const fetchReleases = async () => {
    try {
      const res = await kernelApi.getReleases();
      setReleases(res.data.data || []);
      if (res.data.data && res.data.data.length > 0) {
        setSelectedVersion(res.data.data[0].tag_name);
      }
    } catch (error) {
      toast.error(errorMessage(error, '请求失败，请检查管理服务'));
    }
  };

  const handleCopySecret = async () => {
    if (!formData?.clash_api_secret) return;
    if (await copyText(formData.clash_api_secret)) {
      toast.success('API 密钥已复制到剪贴板');
    } else {
      toast.error('复制失败');
    }
  };

  const handleGenerateSecret = () => {
    setFormData({ ...formData!, clash_api_secret: randomSecret() });
    toast.success('已生成新密钥，请保存设置');
  };

  // 返回是否已保存，供桌面应用关闭窗口前的“保存”选项判断能否关闭。
  const handleSave = async (): Promise<boolean> => {
    if (!formData || tunControlsBusy) return false;
    setSaving(true);
    try {
      await updateSettings({
        ...formData,
        // 桌面 TUN 是会话内开关，设置表单只透传已保存的值（后端原样保留）。
        tun_enabled: !!formData.tun_enabled,
        // jail 只在 Linux 桌面可用：确认不可用时按关闭提交；能力探测失败时保持原值，
        // 避免一次无关的保存把已开启的 jail 关掉（后端守卫仍会在不可用模式强制为 false）。
        jail_netns: jailInfo === null
          ? !!formData.jail_netns
          : (desktop && jailInfo.available === true ? !!formData.jail_netns : false),
      });
      if (desktop) {
        void fetchJailInfo();
        void fetchTunState();
      }
      toast.success('设置已持久化保存');
      return true;
    } catch (error) {
      toast.error(errorMessage(error, '保存设置失败'));
      return false;
    } finally {
      setSaving(false);
    }
  };

  // 桌面应用关闭窗口时，用户可以在对话框中直接保存这些修改。
  const saveBeforeClose = useEffectEvent(async () => {
    if (tunControlsBusy) {
      toast.info('正在保存设置或等待系统授权，完成后再关闭窗口');
      return false;
    }
    return handleSave();
  });
  useEffect(() => {
    if (!isDirty) return;
    return registerUnsavedChanges({ summary: `系统设置：${changeSummary}`, save: () => saveBeforeClose() });
  }, [isDirty, changeSummary]);

  // 桌面 TUN 开关直接调用运行时接口：不进设置表单，也不产生“未保存”状态。
  const handleDesktopTun = async (enabled: boolean) => {
    if (tunBusy) return;
    setTunBusy(true);
    try {
      const next = await desktopTunApi.setEnabled(enabled);
      setTunState(next);
      await fetchKernelInfo();
      toast.success(next.enabled ? 'TUN 已开启' : 'TUN 已关闭');
    } catch (error) {
      toast.error(errorMessage(error, '切换 TUN 模式失败'));
      await fetchTunState();
    } finally {
      setTunBusy(false);
    }
  };

  const handleCoreAutoStart = async (enabled: boolean) => {
    setSavingCoreAutoStart(true);
    try {
      const res = await settingsApi.updateCoreAutoStart(enabled);
      setCoreAutoStart(res.data.data.enabled);
      toast.success('已保存 sing-box 自动启动设置');
    } catch (error) {
      toast.error(errorMessage(error, '保存自动启动设置失败'));
    } finally {
      setSavingCoreAutoStart(false);
    }
  };

  const handleCoreAutoRestart = async (enabled: boolean) => {
    setSavingCoreAutoRestart(true);
    try {
      const res = await settingsApi.updateCoreAutoRestart(enabled);
      setCoreAutoRestart(res.data.data.enabled);
      toast.success(enabled ? '已开启内核意外退出自动重启' : '已关闭内核意外退出自动重启');
    } catch (error) {
      toast.error(errorMessage(error, '保存自动重启设置失败'));
    } finally {
      setSavingCoreAutoRestart(false);
    }
  };

  const handleInstallDaemon = async () => {
    try {
      const res = await daemonApi.install();
      const data = res.data;
      if (data.action === 'exit') {
        toast.success(data.message);
      } else if (data.action === 'manual') {
        toast.info(data.message);
      } else {
        toast.success(data.message || '系统守护进程已成功安装');
      }
      await fetchDaemonStatus();
    } catch (error) {
      toast.error(errorMessage(error, '安装服务失败'));
    }
  };

  const handleUninstallDaemon = async () => {
    try {
      await daemonApi.uninstall();
      toast.success('系统守护进程已卸载');
      await fetchDaemonStatus();
      setUninstallConfirm(false);
    } catch (error) {
      toast.error(errorMessage(error, '卸载服务失败'));
    }
  };

  const handleRestartDaemon = async () => {
    try {
      await daemonApi.restart();
      toast.success('后台服务正在重启...');
      await fetchDaemonStatus();
    } catch (error) {
      toast.error(errorMessage(error, '重启服务失败'));
    }
  };

  const openDownloadModal = async () => {
    await fetchReleases();
    setDownloadProgress(null);
    setShowDownloadModal(true);
  };

  const startDownload = async () => {
    if (!selectedVersion) return;
    setDownloading(true);
    setDownloadProgress({ status: 'preparing', progress: 0, message: '正在连接 GitHub Releases 校验二进制签名...' });

    try {
      await kernelApi.download(selectedVersion);
      pollIntervalRef.current = setInterval(async () => {
        try {
          const res = await kernelApi.getProgress();
          const progress = res.data.data;
          setDownloadProgress(progress);

          if (progress.status === 'completed' || progress.status === 'error') {
            if (pollIntervalRef.current) {
              clearInterval(pollIntervalRef.current);
              pollIntervalRef.current = null;
            }
            setDownloading(false);

            if (progress.status === 'completed') {
              await fetchKernelInfo();
              setTimeout(() => setShowDownloadModal(false), 1500);
            }
          }
        } catch (error) {
          toast.error(errorMessage(error, '进度请求中断，请检查服务'));
        }
      }, 500);
    } catch (error) {
      setDownloading(false);
      setDownloadProgress({
        status: 'error',
        progress: 0,
        message: errorMessage(error, '下载初始化失败'),
      });
    }
  };

  if (!formData) {
    return (
      <div className="flex items-center justify-center p-12 text-zinc-500 font-mono text-xs">
        <div className="flex items-center gap-2">
          <div className="w-2 h-2 rounded-full bg-interface-orange" />
          <span>INITIALIZING_SETTINGS_STORE...</span>
        </div>
      </div>
    );
  }

  const tunCapability = kernelInfo?.tun;
  const tunAvailable = tunCapability?.available === true;
  const tunDegraded = kernelInfo?.tun_degraded || '';
  // 桌面 TUN 的开关状态只来自运行时接口；服务部署仍以设置里的意图为准。
  const tunEnabled = desktop
    ? tunState?.enabled === true
    : (formData.deployment_role === 'gateway'
      ? formData.gateway?.access_mode !== 'dns'
      : !!formData.tun_enabled);
  const tunCanAuthorize = desktop && tunState?.can_authorize === true;
  // 不可用时禁用：已开启仍可点击（关闭需要重新授权），否则必须先能申请授权。
  const tunSwitchDisabled = desktop
    ? tunControlsBusy || tunBusy || tunState === null || (!tunEnabled && !tunState.available && !tunCanAuthorize)
    : tunControlsBusy || formData.deployment_role === 'gateway' || !tunAvailable;
  const tunDescription = tunBusy
    ? '正在切换 TUN 模式，请稍候…'
    : formData.deployment_role === 'gateway'
      ? formData.gateway?.access_mode === 'dns'
        ? 'DNS 旁路模式使用限定 FakeIP 的 TProxy，不在此处激活单机 TUN'
        : '完整网关接管已激活，由系统网络接管流水线统一调度'
      : desktop
        ? tunState?.enabled
          ? '已创建 TUN 虚拟网卡接管全局 IP 流量；仅本次运行有效，重启后关闭'
          : tunState?.available
            ? '开启后接管全局 IP 流量，会请求系统授权；状态不写入设置，重启后自动关闭'
            : tunState?.reason || tunCapability?.reason || '当前进程无法创建 TUN 虚拟网卡'
        : tunAvailable
          ? '创建 TUN 虚拟网卡接管操作系统全局 IP 流量'
          : tunCapability?.reason || '当前进程无法创建 TUN 虚拟网卡';

  return (
    <div className="space-y-6">
      {/* 头部面板 */}
      <div className="flex flex-col md:flex-row md:items-center justify-between gap-4 pb-4 border-b border-zinc-200/80 dark:border-white/[0.08]">
        <div>
          <div className="flex items-center gap-2 mb-1.5">
            <span className="font-mono text-xs text-zinc-500">
              系统：<span className="text-zinc-700 dark:text-zinc-300 font-semibold">{kernelInfo?.os || 'linux'}</span> /{' '}
              <span className="text-zinc-700 dark:text-zinc-300 font-semibold">{kernelInfo?.arch || 'unknown'}</span>
            </span>
          </div>
          <h1 className="text-xl md:text-2xl font-semibold text-zinc-900 dark:text-white tracking-tight font-sans">
            全局运行环境与系统设置
          </h1>
          <p className="text-xs text-zinc-500 dark:text-zinc-400 mt-1 max-w-2xl leading-relaxed">
            当前部署角色：
            <span className="font-mono text-zinc-800 dark:text-zinc-200 font-medium ml-1">
              {formData.deployment_role === 'gateway'
                ? formData.gateway?.access_mode === 'dns'
                  ? 'DNS 分流旁路 (FakeIP TProxy)'
                  : '完整网关接管 (Gateway TUN)'
                : '单机代理 (Standalone)'}
            </span>
            。
            {!desktop && (
              <>
                接入模式与设备策略请在{' '}
                <Link to="/gateway" className="text-interface-orange hover:underline font-mono">
                  [部署与设备]
                </Link>{' '}
                管理。
              </>
            )}
          </p>
        </div>

        <div className="flex items-center gap-2.5 shrink-0">
          {isDirty ? (
            <span
              className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-[3px] border border-amber-500/50 bg-amber-500/10 font-mono text-[11px] text-amber-700 dark:text-amber-300"
              title={`未保存的修改：${changeSummary}`}
            >
              <span className="w-1.5 h-1.5 rounded-full bg-amber-500" />
              {changedKeys.length} 项未保存
            </span>
          ) : (
            <span className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-[3px] border border-default-200 dark:border-white/10 font-mono text-[11px] text-zinc-500">
              <CheckCircle className="w-3 h-3 text-emerald-500" />
              已保存
            </span>
          )}
          <Button
            color="primary"
            size="sm"
            className={`font-mono text-xs font-semibold rounded-[3px] px-5 ${isDirty
              ? 'bg-interface-orange text-white shadow-geek-glow'
              : 'bg-default-100 dark:bg-white/[0.06] text-default-500'}`}
            startContent={<Save className="w-3.5 h-3.5" />}
            isLoading={saving}
            isDisabled={tunControlsBusy}
            onPress={handleSave}
          >
            {saving ? '保存中…' : '保存所有设置'}
          </Button>
        </div>
      </div>

      <PanelPreferences />

      {desktop && <DesktopWindowPreference />}

      <SettingsBackup pending={backupPendingApply} unsaved={isDirty}
        applyPath={settings?.deployment_role === 'gateway' ? '/gateway' : '/configuration'} onSaved={fetchSettings} />

      {!desktop && <PasswordSettings />}

      {/* 快捷导航定位 */}
      <div className="flex flex-wrap items-center gap-2 p-2 rounded-[3px] border border-white/[0.06] bg-default-100/40 dark:bg-black/30 text-xs font-mono">
        <span className="text-[11px] text-zinc-500">快速跳转：</span>
        {!desktop && <button
          type="button"
          onClick={() => document.getElementById('section-update')?.scrollIntoView({ behavior: 'smooth' })}
          className="px-2.5 py-1 rounded-[2px] bg-white/[0.04] hover:bg-white/[0.08] text-zinc-300 hover:text-white transition-colors cursor-pointer"
        >
          版本更新
        </button>}
        <button
          type="button"
          onClick={() => document.getElementById('section-kernel')?.scrollIntoView({ behavior: 'smooth' })}
          className="px-2.5 py-1 rounded-[2px] bg-white/[0.04] hover:bg-white/[0.08] text-zinc-300 hover:text-white transition-colors cursor-pointer"
        >
          核心引擎
        </button>
        <button
          type="button"
          onClick={() => document.getElementById('section-network')?.scrollIntoView({ behavior: 'smooth' })}
          className="px-2.5 py-1 rounded-[2px] bg-white/[0.04] hover:bg-white/[0.08] text-zinc-300 hover:text-white transition-colors cursor-pointer"
        >
          端口与入站
        </button>
        <button
          type="button"
          onClick={() => document.getElementById('section-hosts')?.scrollIntoView({ behavior: 'smooth' })}
          className="px-2.5 py-1 rounded-[2px] bg-white/[0.04] hover:bg-white/[0.08] text-zinc-300 hover:text-white transition-colors cursor-pointer"
        >
          DNS 与 Hosts
        </button>
        {!desktop && daemonStatus?.supported && (
          <button
            type="button"
            onClick={() => document.getElementById('section-daemon')?.scrollIntoView({ behavior: 'smooth' })}
            className="px-2.5 py-1 rounded-[2px] bg-white/[0.04] hover:bg-white/[0.08] text-zinc-300 hover:text-white transition-colors cursor-pointer"
          >
            后台常驻服务
          </button>
        )}
      </div>

      {!desktop && <UpdatePanel />}

      {/* 1. sing-box 内核状态与下载 */}
      <div id="section-kernel" className="rounded-[4px] border border-white/[0.08] bg-[#0a0a0e] overflow-hidden scroll-mt-16">
        <div className="flex items-center justify-between px-4 py-2.5 bg-[#0d0e12] border-b border-white/[0.08]">
          <div className="flex items-center gap-2">
            <Terminal className="w-4 h-4 text-interface-orange" />
            <h2 className="font-mono text-xs font-semibold text-white tracking-wide uppercase">
              核心引擎
            </h2>
          </div>
          <span className="font-mono text-[10px] text-zinc-500">
            BIN_TARGET: {kernelInfo?.path || 'bin/sing-box'}
          </span>
        </div>

        <div className="p-4 space-y-4">
          <div className="flex flex-col sm:flex-row sm:items-center justify-between p-3.5 rounded-[3px] bg-[#0d0e12] border border-white/[0.08] gap-4">
            <div className="flex items-center gap-3">
              {kernelInfo?.installed ? (
                <>
                  <div className="w-8 h-8 rounded-[3px] bg-emerald-500/10 border border-emerald-500/30 flex items-center justify-center text-emerald-400 shrink-0">
                    <CheckCircle className="w-4 h-4" />
                  </div>
                  <div>
                    <div className="flex items-center gap-2">
                      <span className="font-mono text-xs font-semibold text-white">sing-box 二进制就绪</span>
                      <span className="font-mono text-[10px] px-1.5 py-0.5 rounded-[2px] bg-emerald-500/20 text-emerald-300 border border-emerald-500/30">
                        {kernelInfo.version || 'v1.11.x'}
                      </span>
                    </div>
                    <p className="font-mono text-[11px] text-zinc-500 mt-0.5">
                      架构: {kernelInfo.os}/{kernelInfo.arch} · 位于: {kernelInfo.path || '默认搜索路径'}
                    </p>
                  </div>
                </>
              ) : (
                <>
                  <div className="w-8 h-8 rounded-[3px] bg-amber-500/10 border border-amber-500/30 flex items-center justify-center text-amber-800 dark:text-amber-400 shrink-0">
                    <AlertCircle className="w-4 h-4" />
                  </div>
                  <div>
                    <div className="flex items-center gap-2">
                      <span className="font-mono text-xs font-semibold text-amber-800 dark:text-amber-400">内核二进制缺失</span>
                      <span className="font-mono text-[10px] px-1.5 py-0.5 rounded-[2px] bg-amber-500/20 text-amber-800 dark:text-amber-300 border border-amber-500/30">
                        NOT_FOUND
                      </span>
                    </div>
                    <p className="font-mono text-[11px] text-zinc-500 mt-0.5">
                      需要下载 sing-box 官方内核方可启动代理与网关功能
                    </p>
                  </div>
                </>
              )}
            </div>

            <Button
              size="sm"
              variant={kernelInfo?.installed ? 'flat' : 'solid'}
              color={kernelInfo?.installed ? 'default' : 'primary'}
              className={`font-mono text-xs rounded-[3px] ${
                kernelInfo?.installed
                  ? 'bg-white/[0.05] border border-white/[0.08] text-zinc-300 hover:text-white hover:bg-white/[0.08]'
                  : 'bg-interface-orange text-white shadow-geek-glow'
              }`}
              startContent={<Download className="w-3.5 h-3.5" />}
              onPress={openDownloadModal}
            >
              {kernelInfo?.installed ? '更新 / 切换内核版本' : '下载官方内核'}
            </Button>
          </div>

          <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
            <Input
              label="配置文件生成路径 (CONFIG_PATH)"
              placeholder="generated/config.json"
              value={formData.config_path}
              onChange={(e) => setFormData({ ...formData, config_path: e.target.value })}
              classNames={{
                label: 'font-mono text-xs text-zinc-400',
                input: 'font-mono text-xs text-zinc-200',
                inputWrapper: 'bg-[#060608] border border-white/[0.08] rounded-[2px] hover:border-white/[0.16] focus-within:!border-interface-orange/60',
              }}
            />
            <Input
              label="GitHub 下载加速镜像 (GH_PROXY)"
              placeholder="例如 https://ghproxy.net/"
              description="用于国内网络加速从 GitHub 抓取内核二进制与规则包，留空直连"
              value={formData.github_proxy || ''}
              onChange={(e) => setFormData({ ...formData, github_proxy: e.target.value })}
              classNames={{
                label: 'font-mono text-xs text-zinc-400',
                input: 'font-mono text-xs text-zinc-200',
                description: 'font-mono text-[10px] text-zinc-500',
                inputWrapper: 'bg-[#060608] border border-white/[0.08] rounded-[2px] hover:border-white/[0.16] focus-within:!border-interface-orange/60',
              }}
            />
          </div>
        </div>
      </div>

      {/* 2. 入站与网络代理配置 */}
      <div id="section-network" className="rounded-[4px] border border-white/[0.08] bg-[#0a0a0e] overflow-hidden scroll-mt-16">
        <div className="flex items-center justify-between px-4 py-2.5 bg-[#0d0e12] border-b border-white/[0.08]">
          <div className="flex items-center gap-2">
            <Radio className="w-4 h-4 text-interface-orange" />
            <h2 className="font-mono text-xs font-semibold text-white tracking-wide uppercase">
              端口与入站
            </h2>
          </div>
          <span className="font-mono text-[10px] text-zinc-500">
            ROLE: {formData.deployment_role ? formData.deployment_role.toUpperCase() : 'STANDALONE'}
          </span>
        </div>

        <div className="p-4 space-y-4">
          <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
            <Input
              type="number"
              label="本地混合代理端口 (MIXED_PORT)"
              placeholder="2080"
              description="同时支持 HTTP/HTTPS 与 SOCKS5 代理协议"
              value={String(formData.mixed_port)}
              onChange={(e) => setFormData({ ...formData, mixed_port: parseInt(e.target.value) || 2080 })}
              classNames={{
                label: 'font-mono text-xs text-zinc-400',
                input: 'font-mono text-xs text-zinc-200',
                description: 'font-mono text-[10px] text-zinc-500',
                inputWrapper: 'bg-[#060608] border border-white/[0.08] rounded-[2px] hover:border-white/[0.16] focus-within:!border-interface-orange/60',
              }}
            />

            <div className="p-3 bg-[#0d0e12] border border-white/[0.08] rounded-[3px] flex items-center justify-between gap-3">
              <div className="min-w-0">
                <p className="font-mono text-xs font-semibold text-zinc-200">TUN 虚拟网卡模式</p>
                <p className="font-mono text-[10px] text-zinc-500 mt-0.5 leading-relaxed" aria-live="polite">
                  {tunDescription}
                </p>
                {desktop && tunState?.orphan && (
                  <p className="font-mono text-[10px] text-amber-800 dark:text-amber-400 mt-1 leading-relaxed break-all">
                    TUN 内核仍在运行，但授权会话已失效；关闭时会重新请求系统授权。
                  </p>
                )}
                {desktop && !tunEnabled && !tunState?.available && tunState?.hint && (
                  <p className="font-mono text-[10px] text-amber-800 dark:text-amber-400 mt-1 leading-relaxed break-all">
                    {tunState.hint}
                  </p>
                )}
                {!desktop && formData.deployment_role !== 'gateway' && (
                  <p className="font-mono text-[10px] text-amber-800 dark:text-amber-400 mt-1 leading-relaxed break-all">
                    {tunDegraded
                      ? `TUN 未生效：${tunDegraded}；当前以 mixed 代理运行，部分流量可能不经过代理。`
                      : tunAvailable
                        ? 'TUN 设置会随服务重启恢复；保存 TUN 时自动开启内核自动启动。'
                        : tunCapability?.hint || '以 root 运行管理器，或为该内核补足创建 TUN 的权限后再开启'}
                  </p>
                )}
              </div>
              <Switch
                size="sm"
                aria-label="TUN 虚拟网卡模式"
                isDisabled={tunSwitchDisabled}
                isSelected={tunEnabled}
                onValueChange={(enabled) => {
                  if (desktop) {
                    void handleDesktopTun(enabled);
                    return;
                  }
                  setFormData({ ...formData, tun_enabled: enabled });
                }}
                classNames={{
                  wrapper: 'group-data-[selected=true]:bg-[#ff5722]',
                }}
              />
            </div>

            {desktop && jailInfo?.available && (
              <div className="p-3 bg-[#0d0e12] border border-white/[0.08] rounded-[3px] flex items-center justify-between gap-3">
                <div className="min-w-0">
                  <p className="font-mono text-xs font-semibold text-zinc-200">jail 网络命名空间</p>
                  <p className="font-mono text-[10px] text-zinc-500 mt-0.5 leading-relaxed">
                    由 sbm 持有独立的网络命名空间；应用配置重启 sing-box 时，jail 里的应用不需要重启。
                    开启后会把 jail-run 安装到 {jailInfo.installed_path || '~/.local/bin/jail-run'}。
                  </p>
                </div>
                <Switch
                  size="sm"
                  isSelected={!!formData.jail_netns}
                  onValueChange={(enabled) => setFormData({ ...formData, jail_netns: enabled })}
                  classNames={{
                    wrapper: 'group-data-[selected=true]:bg-[#ff5722]',
                  }}
                />
              </div>
            )}
          </div>

          <div className="p-3 bg-[#0d0e12] border border-white/[0.08] rounded-[3px] flex items-center justify-between">
            <div className="flex items-center gap-3">
              <div className="p-2 rounded-[2px] bg-interface-orange/10 border border-interface-orange/20 text-interface-orange">
                <Wifi className="w-4 h-4" />
              </div>
              <div>
                <p className="font-mono text-xs font-semibold text-zinc-200">允许局域网外部设备访问 (ALLOW_LAN)</p>
                <p className="font-mono text-[10px] text-zinc-500 mt-0.5">
                  开启后 mixed 端口将绑定 0.0.0.0，同一局域网设备可将本机设为 HTTP/SOCKS 代理上网
                </p>
              </div>
            </div>
            <Switch
              size="sm"
              isSelected={formData.allow_lan}
              onValueChange={(enabled) => {
                const updates: Partial<typeof formData> = { allow_lan: enabled };
                if (enabled && !formData.clash_api_secret) {
                  updates.clash_api_secret = randomSecret();
                }
                setFormData({ ...formData, ...updates });
              }}
              classNames={{
                wrapper: 'group-data-[selected=true]:bg-[#ff5722]',
              }}
            />
          </div>

          {/* Clash API 密钥保险箱 */}
          {formData.clash_api_port > 0 && (
            <div className="p-3.5 rounded-[3px] bg-[#0c0d12] border border-amber-500/30 space-y-2">
              <div className="flex items-center justify-between">
                <div className="flex items-center gap-2">
                  <Shield className="w-3.5 h-3.5 text-amber-800 dark:text-amber-400" />
                  <span className="font-mono text-xs font-semibold text-amber-800 dark:text-amber-400">
                    内核控制接口密钥
                  </span>
                </div>
                <span className="font-mono text-[10px] px-1.5 py-0.2 rounded-[2px] bg-amber-500/10 text-amber-800 dark:text-amber-400 border border-amber-500/20">
                  CRITICAL_TOKEN
                </span>
              </div>
              <p className="font-mono text-[11px] text-zinc-400 leading-relaxed">
                内置面板由管理后端连接本机内核，无需在代理页填写密钥。应用新配置后控制接口仅监听本机，与 mixed 的局域网访问开关独立。
              </p>
              <div className="flex items-center gap-2 pt-1">
                <Input
                  type={showSecret ? 'text' : 'password'}
                  value={formData.clash_api_secret || ''}
                  onChange={(e) => setFormData({ ...formData, clash_api_secret: e.target.value })}
                  placeholder="保存设置后将自动生成"
                  size="sm"
                  className="flex-1"
                  classNames={{
                    input: 'font-mono text-xs text-zinc-200',
                    inputWrapper: 'bg-[#060608] border border-white/[0.08] rounded-[2px]',
                  }}
                  endContent={
                    <button
                      type="button"
                      onClick={() => setShowSecret(!showSecret)}
                      className="text-zinc-500 hover:text-zinc-300"
                    >
                      {showSecret ? <EyeOff className="w-3.5 h-3.5" /> : <Eye className="w-3.5 h-3.5" />}
                    </button>
                  }
                />
                <Button
                  isIconOnly
                  size="sm"
                  variant="flat"
                  className="bg-white/[0.06] border border-white/[0.08] text-zinc-300 hover:text-white rounded-[2px]"
                  onPress={handleCopySecret}
                  isDisabled={!formData.clash_api_secret}
                  title="复制密钥"
                >
                  <Copy className="w-3.5 h-3.5" />
                </Button>
                <Button
                  isIconOnly
                  size="sm"
                  variant="flat"
                  className="bg-white/[0.06] border border-white/[0.08] text-zinc-300 hover:text-white rounded-[2px]"
                  onPress={handleGenerateSecret}
                  title="重新随机生成"
                >
                  <RefreshCw className="w-3.5 h-3.5" />
                </Button>
              </div>
            </div>
          )}
        </div>
      </div>

      {/* 3. DNS 与 Hosts 映射矩阵 */}
      <div id="section-hosts" className="rounded-[4px] border border-white/[0.08] bg-[#0a0a0e] overflow-hidden scroll-mt-16">
        <div className="flex items-center justify-between px-4 py-2.5 bg-[#0d0e12] border-b border-white/[0.08]">
          <div className="flex items-center gap-2">
            <Globe className="w-4 h-4 text-interface-orange" />
            <h2 className="font-mono text-xs font-semibold text-white tracking-wide uppercase">
              DNS 与域名映射
            </h2>
          </div>
          <span className="font-mono text-[10px] text-zinc-500">
            TOTAL_HOSTS: {(formData.hosts?.length || 0) + systemHosts.length}
          </span>
        </div>

        <div className="p-4 space-y-4">
          <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
            <Input
              label="远程代理 DNS 上游 (DoH)"
              placeholder="https://1.1.1.1/dns-query"
              value={formData.proxy_dns}
              onChange={(e) => setFormData({ ...formData, proxy_dns: e.target.value })}
              classNames={{
                label: 'font-mono text-xs text-zinc-400',
                input: 'font-mono text-xs text-zinc-200',
                inputWrapper: 'bg-[#060608] border border-white/[0.08] rounded-[2px] hover:border-white/[0.16] focus-within:!border-interface-orange/60',
              }}
            />
            <Input
              label="国内直连 DNS 上游 (DoH / UDP)"
              placeholder="https://dns.alidns.com/dns-query"
              value={formData.direct_dns}
              onChange={(e) => setFormData({ ...formData, direct_dns: e.target.value })}
              classNames={{
                label: 'font-mono text-xs text-zinc-400',
                input: 'font-mono text-xs text-zinc-200',
                inputWrapper: 'bg-[#060608] border border-white/[0.08] rounded-[2px] hover:border-white/[0.16] focus-within:!border-interface-orange/60',
              }}
            />
          </div>

          {/* Hosts 映射列表与操作 */}
          <div className="pt-3 border-t border-white/[0.06] space-y-3">
            <div className="flex items-center justify-between">
              <div>
                <h3 className="font-mono text-xs font-semibold text-zinc-200">
                  静态域名映射
                </h3>
                <p className="font-mono text-[10px] text-zinc-500 mt-0.5">
                  优先级最高，仅直接作用于 sing-box 内核内联 DNS
                </p>
              </div>
              <Button
                size="sm"
                color="primary"
                className="font-mono text-xs rounded-[2px] bg-interface-orange text-white shadow-geek-glow"
                startContent={<Plus className="w-3.5 h-3.5" />}
                onPress={handleAddHost}
              >
                添加自定义映射
              </Button>
            </div>

            {/* 用户自定义 Hosts */}
            {formData.hosts && formData.hosts.length > 0 && (
              <div className="space-y-2">
                <span className="font-mono text-[10px] text-zinc-500 uppercase tracking-wider">
                  CUSTOM_RULES ({formData.hosts.length})
                </span>
                <div className="space-y-1.5">
                  {formData.hosts.map((host) => (
                    <div
                      key={host.id}
                      className="flex items-center justify-between p-2.5 bg-[#0d0e12] border border-white/[0.06] rounded-[3px] hover:border-white/[0.12] transition-colors"
                    >
                      <div className="flex-1 min-w-0 pr-3">
                        <div className="flex items-center gap-2">
                          <Server className="w-3.5 h-3.5 text-interface-orange shrink-0" />
                          <span className="font-mono text-xs font-semibold text-zinc-200 truncate">
                            {host.domain}
                          </span>
                          {!host.enabled && (
                            <span className="font-mono text-[9px] px-1 py-0.2 rounded-[2px] bg-zinc-800 text-zinc-400">
                              DISABLED
                            </span>
                          )}
                        </div>
                        <div className="flex gap-1.5 mt-1 flex-wrap">
                          {host.ips.map((ip, idx) => (
                            <span
                              key={idx}
                              className="font-mono text-[10px] px-1.5 py-0.2 bg-[#060608] border border-white/[0.08] text-zinc-300 rounded-[2px]"
                            >
                              {ip}
                            </span>
                          ))}
                        </div>
                      </div>

                      <div className="flex items-center gap-1.5 shrink-0">
                        <Button
                          isIconOnly
                          size="sm"
                          variant="light"
                          className="text-zinc-400 hover:text-white"
                          onPress={() => handleEditHost(host)}
                        >
                          <Pencil className="w-3.5 h-3.5" />
                        </Button>
                        <Button
                          isIconOnly
                          size="sm"
                          variant="light"
                          className="text-zinc-400 hover:text-red-400"
                          onPress={() => handleDeleteHost(host.id)}
                        >
                          <Trash2 className="w-3.5 h-3.5" />
                        </Button>
                        <Switch
                          size="sm"
                          isSelected={host.enabled}
                          onValueChange={(enabled) => handleToggleHost(host.id, enabled)}
                          classNames={{
                            wrapper: 'group-data-[selected=true]:bg-[#ff5722]',
                          }}
                        />
                      </div>
                    </div>
                  ))}
                </div>
              </div>
            )}

            {/* 系统 Host 只读 */}
            {systemHosts.length > 0 && (
              <div className="space-y-2 pt-2">
                <div className="flex items-center gap-2">
                  <span className="font-mono text-[10px] text-zinc-500 uppercase tracking-wider">
                    SYSTEM_DETECTED (/etc/hosts)
                  </span>
                  <span className="font-mono text-[9px] px-1.5 py-0.2 rounded-[2px] bg-zinc-800 text-zinc-400 border border-white/[0.06]">
                    READ_ONLY
                  </span>
                </div>
                <div className="space-y-1.5">
                  {systemHosts.map((host) => (
                    <div
                      key={host.id}
                      className="flex items-center justify-between p-2.5 bg-[#08080b] border border-white/[0.04] rounded-[3px] opacity-75"
                    >
                      <div className="flex-1 min-w-0">
                        <div className="flex items-center gap-2">
                          <Server className="w-3.5 h-3.5 text-zinc-500 shrink-0" />
                          <span className="font-mono text-xs text-zinc-300 truncate">
                            {host.domain}
                          </span>
                        </div>
                        <div className="flex gap-1.5 mt-1 flex-wrap">
                          {host.ips.map((ip, idx) => (
                            <span
                              key={idx}
                              className="font-mono text-[10px] px-1.5 py-0.2 bg-[#060608] border border-white/[0.06] text-zinc-400 rounded-[2px]"
                            >
                              {ip}
                            </span>
                          ))}
                        </div>
                      </div>
                    </div>
                  ))}
                </div>
              </div>
            )}

            {(!formData.hosts || formData.hosts.length === 0) && systemHosts.length === 0 && (
              <p className="font-mono text-xs text-zinc-600 text-center py-4">
                暂无自定义 Hosts 映射规则
              </p>
            )}
          </div>
        </div>
      </div>

      {/* 4. 控制面板与自动化流水线 */}
      <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
        {/* 控制面板端口 */}
        <div className="rounded-[4px] border border-white/[0.08] bg-[#0a0a0e] overflow-hidden">
          <div className="flex items-center justify-between px-4 py-2.5 bg-[#0d0e12] border-b border-white/[0.08]">
            <div className="flex items-center gap-2">
              <Layers className="w-4 h-4 text-interface-orange" />
              <h2 className="font-mono text-xs font-semibold text-white tracking-wide uppercase">
                管理端口
              </h2>
            </div>
          </div>
          <div className="p-4 space-y-3">
            <p className="font-mono text-[10px] text-zinc-500 leading-relaxed">
              {desktop ? '桌面面板使用本机回环端口。' : '管理 API 默认仅监听 127.0.0.1 本地回环。远程访问推荐使用 SSH 隧道或内置 TLS 反向代理。'}
            </p>
            <div className="grid grid-cols-2 gap-3">
              {!desktop && <Input
                type="number"
                label="Web 管理端口"
                placeholder="9090"
                disabled
                value={String(formData.web_port)}
                classNames={{
                  label: 'font-mono text-xs text-zinc-500',
                  input: 'font-mono text-xs text-zinc-400',
                  inputWrapper: 'bg-[#060608] border border-white/[0.04] rounded-[2px] opacity-75',
                }}
              />}
              <Input
                type="number"
                label="内核控制 API 端口"
                placeholder="9091"
                value={String(formData.clash_api_port)}
                onChange={(e) => setFormData({ ...formData, clash_api_port: Number(e.target.value) })}
                classNames={{
                  label: 'font-mono text-xs text-zinc-400',
                  input: 'font-mono text-xs text-zinc-200',
                  inputWrapper: 'bg-[#060608] border border-white/[0.08] rounded-[2px]',
                }}
              />
            </div>
            <FinalOutboundSelect
              value={formData.final_outbound}
              onChange={(value) => setFormData((current) => current && { ...current, final_outbound: value })}
            />
            <label className="block space-y-2 text-xs text-zinc-600 dark:text-zinc-400">
              <span>内核日志输出级别</span>
              <select value={formData.log_level || 'info'} onChange={e => setFormData({ ...formData, log_level: e.target.value as SettingsType['log_level'] })} className="w-full rounded border border-zinc-200 bg-white px-3 py-2 text-zinc-900 dark:border-white/10 dark:bg-zinc-950 dark:text-zinc-100">
                {['trace', 'debug', 'info', 'warn', 'error', 'fatal', 'panic'].map(level => <option key={level} value={level}>{level}</option>)}
              </select>
              <span className="block leading-relaxed">随配置保存并按自动应用设置生效；对运行中的内核应用会重启服务。日志页的级别过滤只改变显示。端口设为 0 会停用代理和连接控制。</span>
              {formData.dns_query_log_enabled && <span className="block text-amber-700 dark:text-amber-300">DNS 查询记录已开启，实际输出至少为 debug；关闭采集后恢复这里选择的级别。</span>}
            </label>
          </div>
        </div>

        {/* 自动化配置 */}
        <div className="rounded-[4px] border border-white/[0.08] bg-[#0a0a0e] overflow-hidden">
          <div className="flex items-center justify-between px-4 py-2.5 bg-[#0d0e12] border-b border-white/[0.08]">
            <div className="flex items-center gap-2">
              <Cpu className="w-4 h-4 text-interface-orange" />
              <h2 className="font-mono text-xs font-semibold text-white tracking-wide uppercase">
                自动化
              </h2>
            </div>
          </div>
          <div className="p-4 space-y-4">
            <div className="p-3 bg-[#0d0e12] border border-white/[0.08] rounded-[3px] flex items-center justify-between gap-4">
              <div>
                <p id="core-auto-restart-label" className="font-mono text-xs font-semibold text-zinc-200">
                  内核意外退出自动重启
                </p>
                <p id="core-auto-restart-description" className="font-mono text-[10px] text-zinc-500 mt-0.5 leading-relaxed">
                  内核异常退出时记录原因，并按退避自动重新启动已应用的配置；连续失败或短时间内反复崩溃会停止重试，届时可在服务页手动启动。
                </p>
              </div>
              <Switch
                size="sm"
                aria-labelledby="core-auto-restart-label"
                aria-describedby="core-auto-restart-description"
                isSelected={coreAutoRestart ?? settings?.auto_restart_singbox ?? true}
                isDisabled={savingCoreAutoRestart}
                onValueChange={(enabled) => void handleCoreAutoRestart(enabled)}
                classNames={{ wrapper: 'group-data-[selected=true]:bg-[#ff5722]' }}
              />
            </div>

            {!desktop && <div className="p-3 bg-[#0d0e12] border border-white/[0.08] rounded-[3px] flex items-center justify-between gap-4">
              <div>
                <p id="core-auto-start-label" className="font-mono text-xs font-semibold text-zinc-200">
                  随管理器启动 sing-box
                </p>
                <p id="core-auto-start-description" className="font-mono text-[10px] text-zinc-500 mt-0.5 leading-relaxed">
                  切换即保存。下次启动管理器时使用已应用的配置。{formData.deployment_role === 'gateway' && ' 网关需已启用且状态正常。'}
                </p>
              </div>
              <Switch
                size="sm"
                aria-labelledby="core-auto-start-label"
                aria-describedby="core-auto-start-description"
                isSelected={coreAutoStart ?? settings?.auto_start_singbox ?? false}
                isDisabled={savingCoreAutoStart}
                onValueChange={(enabled) => void handleCoreAutoStart(enabled)}
                classNames={{ wrapper: 'group-data-[selected=true]:bg-[#ff5722]' }}
              />
            </div>}

            <div className="p-3 bg-[#0d0e12] border border-white/[0.08] rounded-[3px] flex items-center justify-between">
              <div>
                <p className="font-mono text-xs font-semibold text-zinc-200">
                  配置变更后自动原子应用
                </p>
                <p className="font-mono text-[10px] text-zinc-500 mt-0.5 leading-relaxed">
                  策略经候选校验、备份和健康检查后应用，失败时自动秒级回滚
                </p>
              </div>
              <Switch
                size="sm"
                isSelected={formData.auto_apply}
                onValueChange={(enabled) => setFormData({ ...formData, auto_apply: enabled })}
                classNames={{
                  wrapper: 'group-data-[selected=true]:bg-[#ff5722]',
                }}
              />
            </div>

            <Input
              type="number"
              label="远程订阅自动更新周期 (分钟)"
              placeholder="60"
              description="设置为 0 表示禁用自动轮询后台更新"
              value={String(formData.subscription_interval)}
              onChange={(e) => setFormData({ ...formData, subscription_interval: parseInt(e.target.value) || 0 })}
              classNames={{
                label: 'font-mono text-xs text-zinc-400',
                input: 'font-mono text-xs text-zinc-200',
                description: 'font-mono text-[10px] text-zinc-500',
                inputWrapper: 'bg-[#060608] border border-white/[0.08] rounded-[2px]',
              }}
            />
          </div>
        </div>
      </div>

      {/* 5. 守护进程服务管理 (Daemon) */}
      {!desktop && daemonStatus?.supported && (
        <div id="section-daemon" className="rounded-[4px] border border-white/[0.08] bg-[#0a0a0e] overflow-hidden scroll-mt-16">
          <div className="flex items-center justify-between px-4 py-2.5 bg-[#0d0e12] border-b border-white/[0.08]">
            <div className="flex items-center gap-2">
              <Server className="w-4 h-4 text-interface-orange" />
              <h2 className="font-mono text-xs font-semibold text-white tracking-wide uppercase">
                开机自启与后台守护
              </h2>
            </div>
            {daemonStatus && (
              <span
                className={`font-mono text-[10px] px-2 py-0.5 rounded-[2px] border ${
                  daemonStatus.installed
                    ? 'bg-emerald-500/10 text-emerald-400 border-emerald-500/30'
                    : 'bg-zinc-800 text-zinc-400 border-white/[0.08]'
                }`}
              >
                {daemonStatus.installed ? 'STATUS: INSTALLED' : 'STATUS: UNINSTALLED'}
              </span>
            )}
          </div>
          <div className="p-4 flex flex-col md:flex-row md:items-center justify-between gap-4">
            <p className="font-mono text-xs text-zinc-400 max-w-xl leading-relaxed">
              安装后台服务（systemd user / launchd LaunchAgent）可使 sbm 进程常驻，终端会话关闭后仍然维持 Web 控制台工作，并在异常退出时自动拉起。
              <span className="block mt-1 text-[11px] text-amber-600 dark:text-amber-400">
                该服务以当前用户身份运行，无法创建 TUN 虚拟网卡；需要 TUN 时请给内核补足 CAP_NET_ADMIN（Linux setcap）或改用系统级服务。
              </span>
            </p>
            <div className="flex items-center gap-2 shrink-0">
              {daemonStatus?.installed ? (
                <>
                  <Button
                    size="sm"
                    variant="flat"
                    className="font-mono text-xs bg-white/[0.05] border border-white/[0.08] text-zinc-200 hover:text-white rounded-[2px]"
                    onPress={handleRestartDaemon}
                  >
                    重启守护进程
                  </Button>
                  <Button
                    size="sm"
                    variant="flat"
                    className="font-mono text-xs bg-red-950/20 border border-red-500/30 text-red-400 hover:bg-red-950/40 rounded-[2px]"
                    onPress={() => setUninstallConfirm(true)}
                  >
                    卸载服务
                  </Button>
                </>
              ) : (
                <Button
                  size="sm"
                  color="primary"
                  className="font-mono text-xs rounded-[2px] bg-interface-orange text-white shadow-geek-glow px-4"
                  onPress={handleInstallDaemon}
                >
                  一键安装后台服务
                </Button>
              )}
            </div>
          </div>
        </div>
      )}

      {/* 底部浮动保存栏 */}
      <div className={`sticky bottom-4 z-10 flex flex-col sm:flex-row sm:items-center justify-between gap-3 p-4 rounded-[4px] border backdrop-blur-md shadow-2xl ${isDirty
        ? 'border-amber-500/60 bg-amber-50/95 dark:bg-amber-950/60'
        : 'border-default-200 dark:border-white/[0.1] bg-content1/95'}`}>
        <div className="flex items-start gap-2.5 font-mono text-xs text-default-500 min-w-0">
          {isDirty ? (
            <>
              <AlertCircle className="w-4 h-4 text-amber-500 shrink-0 mt-0.5" />
              <div className="min-w-0">
                <p className="font-semibold text-amber-700 dark:text-amber-300">
                  有 {changedKeys.length} 项修改尚未保存，点击右侧"保存所有设置"后才会生效。
                </p>
                <p className="mt-1 text-[11px] break-words">未保存的修改：{changeSummary}</p>
              </div>
            </>
          ) : (
            <>
              <Terminal className="w-4 h-4 text-interface-orange shrink-0" />
              <span>当前设置与已保存内容一致。修改设置后请点击保存，配置将写入后端持久化存储。</span>
            </>
          )}
        </div>
        <div className="flex items-center gap-2 shrink-0">
          {isDirty && (
            <Button
              size="sm"
              variant="light"
              className="font-mono text-xs rounded-[3px] text-default-600 dark:text-zinc-300"
              startContent={<RotateCcw className="w-3.5 h-3.5" />}
              isDisabled={tunControlsBusy}
              onPress={handleDiscard}
            >
              放弃修改
            </Button>
          )}
          <Button
            color="primary"
            size="sm"
            className={`font-mono text-xs font-semibold rounded-[3px] px-6 ${isDirty
              ? 'bg-interface-orange text-white shadow-geek-glow'
              : 'bg-default-100 dark:bg-white/[0.06] text-default-500'}`}
            startContent={<Save className="w-3.5 h-3.5" />}
            isLoading={saving}
            isDisabled={tunControlsBusy}
            onPress={handleSave}
          >
            {saving ? '保存中…' : '保存所有设置'}
          </Button>
        </div>
      </div>

      {/* 内核下载模态框 */}
      <Modal
        isOpen={showDownloadModal}
        onClose={() => !downloading && setShowDownloadModal(false)}
        classNames={{
          base: 'bg-[#0b0c10] border border-white/[0.1] rounded-[4px] shadow-2xl text-zinc-100',
          header: 'border-b border-white/[0.08] py-3 px-4 font-mono text-sm uppercase text-white',
          body: 'py-4 px-4 space-y-4',
          footer: 'border-t border-white/[0.08] py-3 px-4',
        }}
      >
        <ModalContent>
          <ModalHeader className="flex items-center gap-2">
            <Download className="w-4 h-4 text-interface-orange" />
            下载 sing-box 内核
          </ModalHeader>
          <ModalBody>
            <div className="space-y-3">
              <AppSelect
                label="选择发布的 Release 版本"
                placeholder="选择要部署的 tag"
                selectedKeys={selectedVersion ? [selectedVersion] : []}
                onSelectionChange={(keys) => {
                  const selected = Array.from(keys)[0] as string;
                  if (selected) setSelectedVersion(selected);
                }}
                isDisabled={downloading}
              >
                {releases.map((release) => (
                  <SelectItem key={release.tag_name} textValue={release.tag_name}>
                    {release.tag_name} {release.name ? `- ${release.name}` : ''}
                  </SelectItem>
                ))}
              </AppSelect>

              {kernelInfo && (
                <p className="font-mono text-[11px] text-zinc-400">
                  目标平台检测为: <span className="text-interface-orange">{kernelInfo.os}/{kernelInfo.arch}</span>
                </p>
              )}

              {downloadProgress && (
                <div className="p-3 bg-[#060608] border border-white/[0.08] rounded-[3px] space-y-2">
                  <div className="flex justify-between font-mono text-xs">
                    <span className="text-zinc-400 uppercase tracking-wider">
                      STATUS: {downloadProgress.status}
                    </span>
                    <span className="text-interface-orange font-bold">
                      {downloadProgress.progress}%
                    </span>
                  </div>
                  <Progress
                    value={downloadProgress.progress}
                    color={
                      downloadProgress.status === 'error'
                        ? 'danger'
                        : downloadProgress.status === 'completed'
                        ? 'success'
                        : 'primary'
                    }
                    size="sm"
                    classNames={{
                      track: 'bg-[#15161c]',
                      indicator: 'bg-interface-orange',
                    }}
                  />
                  <p
                    className={`font-mono text-[11px] ${
                      downloadProgress.status === 'error'
                        ? 'text-red-400'
                        : downloadProgress.status === 'completed'
                        ? 'text-emerald-400'
                        : 'text-zinc-400'
                    }`}
                  >
                    &gt; {downloadProgress.message}
                  </p>
                </div>
              )}
            </div>
          </ModalBody>
          <ModalFooter>
            <Button
              size="sm"
              variant="flat"
              className="font-mono text-xs bg-white/[0.05] border border-white/[0.08] text-zinc-300 rounded-[2px]"
              onPress={() => setShowDownloadModal(false)}
              isDisabled={downloading}
            >
              取消
            </Button>
            <Button
              size="sm"
              color="primary"
              className="font-mono text-xs rounded-[2px] bg-interface-orange text-white shadow-geek-glow px-4"
              onPress={startDownload}
              isLoading={downloading}
              isDisabled={!selectedVersion || downloading}
            >
              启动下载与安装
            </Button>
          </ModalFooter>
        </ModalContent>
      </Modal>

      {/* Hosts 编辑模态框 */}
      <Modal
        isOpen={isHostModalOpen}
        onClose={onHostModalClose}
        classNames={{
          base: 'bg-[#0b0c10] border border-white/[0.1] rounded-[4px] shadow-2xl text-zinc-100',
          header: 'border-b border-white/[0.08] py-3 px-4 font-mono text-sm uppercase text-white',
          body: 'py-4 px-4 space-y-4',
          footer: 'border-t border-white/[0.08] py-3 px-4',
        }}
      >
        <ModalContent>
          <ModalHeader className="flex items-center gap-2">
            <Server className="w-4 h-4 text-interface-orange" />
            {editingHost ? '编辑域名映射' : '添加域名映射'}
          </ModalHeader>
          <ModalBody className="space-y-3">
            <Input
              label="目标域名 (DOMAIN)"
              placeholder="例如：api.openai.com 或 router.local"
              value={hostFormData.domain}
              onChange={(e) => setHostFormData({ ...hostFormData, domain: e.target.value })}
              classNames={{
                label: 'font-mono text-xs text-zinc-400',
                input: 'font-mono text-xs text-zinc-200',
                inputWrapper: 'bg-[#060608] border border-white/[0.08] rounded-[2px]',
              }}
            />
            <Textarea
              label="解析目标 IP 列表 (IPv4 / IPv6)"
              placeholder={'每行一条 IP 地址：\n192.168.1.1\n10.0.0.1\n2606:4700::6810:85e5'}
              value={ipsText}
              onChange={(e) => setIpsText(e.target.value)}
              minRows={3}
              classNames={{
                label: 'font-mono text-xs text-zinc-400',
                input: 'font-mono text-xs text-zinc-200',
                inputWrapper: 'bg-[#060608] border border-white/[0.08] rounded-[2px]',
              }}
            />
            <div className="flex items-center justify-between p-3 bg-[#060608] border border-white/[0.06] rounded-[2px]">
              <span className="font-mono text-xs text-zinc-300">是否立即激活该映射</span>
              <Switch
                size="sm"
                isSelected={hostFormData.enabled}
                onValueChange={(enabled) => setHostFormData({ ...hostFormData, enabled })}
                classNames={{
                  wrapper: 'group-data-[selected=true]:bg-[#ff5722]',
                }}
              />
            </div>
          </ModalBody>
          <ModalFooter>
            <Button
              size="sm"
              variant="flat"
              className="font-mono text-xs bg-white/[0.05] border border-white/[0.08] text-zinc-300 rounded-[2px]"
              onPress={onHostModalClose}
            >
              取消
            </Button>
            <Button
              size="sm"
              color="primary"
              className="font-mono text-xs rounded-[2px] bg-interface-orange text-white shadow-geek-glow px-4"
              onPress={handleSubmitHost}
              isDisabled={!hostFormData.domain || !ipsText.trim()}
            >
              {editingHost ? '保存变更' : '创建映射'}
            </Button>
          </ModalFooter>
        </ModalContent>
      </Modal>

      {/* 卸载后台服务二次确认 */}
      {!desktop && <ConfirmModal
        isOpen={uninstallConfirm}
        title="卸载后台服务 (DAEMON_UNINSTALL)"
        onClose={() => setUninstallConfirm(false)}
        onConfirm={handleUninstallDaemon}
        confirmLabel="确认卸载系统服务"
      >
        <p className="font-mono text-xs text-zinc-300 leading-relaxed">
          卸载后，sbm 管理服务将不再于系统启动时自启，当前的后台守护进程将停止运行。当前活动的 Web 管理连接与终端代理可能立即中断。
        </p>
      </ConfirmModal>}
    </div>
  );
}
