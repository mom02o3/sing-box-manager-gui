import { BrowserRouter, Routes, Route, Navigate } from 'react-router-dom';
import { lazy, Suspense, type ReactNode } from 'react';
import Layout from './components/Layout';
import Dashboard from './pages/Dashboard';
import { ToastContainer } from './components/ToastContainer';
import AuthGate from './components/AuthGate';
import { useDesktopMode } from './store/desktopMode';
// 除首页外均按路由拆分，首屏只下载仪表盘所需代码。
const Subscriptions = lazy(() => import('./pages/Subscriptions'));
const Rules = lazy(() => import('./pages/Rules'));
const Settings = lazy(() => import('./pages/Settings'));
const Logs = lazy(() => import('./pages/Logs'));
const Gateway = lazy(() => import('./pages/Gateway'));
const ConfigurationImport = lazy(() => import('./pages/ConfigurationImport'));
const Configuration = lazy(() => import('./pages/Configuration'));
const Proxies = lazy(() => import('./pages/Proxies'));
const Connections = lazy(() => import('./pages/Connections'));
const DNSQueries = lazy(() => import('./pages/DNSQueries'));
const Agent = lazy(() => import('./pages/Agent'));
const JailApps = lazy(() => import('./pages/JailApps'));

function ServerOnly({ children }: { children: ReactNode }) {
  return useDesktopMode() ? <Navigate to="/" replace /> : children;
}

// jail 应用管理只在桌面应用里可用；页面内部再按后端返回的能力判断是否支持。
function DesktopOnly({ children }: { children: ReactNode }) {
  return useDesktopMode() ? children : <Navigate to="/" replace />;
}

function App() {
  return (
    <BrowserRouter>
      <ToastContainer />
      <AuthGate><Layout>
        <Suspense fallback={<p className="text-default-500">正在加载管理页面…</p>}><Routes>
          <Route path="/" element={<Dashboard />} />
          <Route path="/subscriptions" element={<Subscriptions />} />
          <Route path="/proxies" element={<Proxies />} />
          <Route path="/connections" element={<Connections />} />
          <Route path="/dns-queries" element={<DNSQueries />} />
          <Route path="/rules" element={<Rules />} />
          <Route path="/logs" element={<Logs />}>
            <Route path="manager" element={null} />
            <Route path="recent-domains" element={null} />
          </Route>
          <Route path="/settings" element={<Settings />} />
          <Route path="/jail-apps" element={<DesktopOnly><JailApps /></DesktopOnly>} />
          <Route path="/agent" element={<ServerOnly><Agent /></ServerOnly>} />
          <Route path="/gateway" element={<ServerOnly><Gateway /></ServerOnly>} />
          <Route path="/migration" element={<Navigate to="/configuration/import" replace />} />
          <Route path="/configuration/import" element={<ConfigurationImport />} />
          <Route path="/configuration" element={<Configuration />} />
        </Routes></Suspense>
      </Layout></AuthGate>
    </BrowserRouter>
  );
}

export default App;
