import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { NextUIProvider } from '@nextui-org/react';
import './index.css';
import { installTextAssist } from './utils/textAssist';
import App from './App.tsx';

// macOS 桌面面板默认关闭拼写/语法检查和自动更正、自动大写。
installTextAssist();

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <NextUIProvider>
      <App />
    </NextUIProvider>
  </StrictMode>,
);
