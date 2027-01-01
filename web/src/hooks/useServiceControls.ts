import { useNavigate } from 'react-router-dom';
import { errorMessage } from '../api';
import { toast } from '../components/Toast';
import { useStore, type ServiceAction } from '../store';

const actionLabels: Record<ServiceAction, string> = {
  start: '启动',
  stop: '停止',
  restart: '重启',
};

export default function useServiceControls(showError?: (title: string, error: unknown) => void) {
  const navigate = useNavigate();
  const settings = useStore((state) => state.settings);
  const serviceAction = useStore((state) => state.serviceAction);
  const runServiceAction = useStore((state) => state.runServiceAction);
  const dnsBypass = settings?.deployment_role === 'gateway' && settings.gateway?.access_mode === 'dns';
  const gatewayRole = settings?.deployment_role === 'gateway';
  const needsGatewayEnable = gatewayRole && !settings.gateway?.enabled;

  const controlService = async (action: ServiceAction) => {
    if (action === 'start' && needsGatewayEnable) {
      navigate('/gateway');
      return;
    }

    const label = actionLabels[action];
    try {
      if (await runServiceAction(action)) {
        toast.success(action === 'stop' && dnsBypass
          ? 'DNS 旁路已停止并恢复接管资源。再次使用请检查并启用。'
          : `服务已${label}`);
      }
    } catch (error) {
      const title = `${label}失败`;
      if (showError) {
        showError(title, error);
      } else {
        toast.error(errorMessage(error, title));
      }
    }
  };

  return { serviceAction, needsGatewayEnable, controlService };
}
