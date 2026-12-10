import { createContext, useContext } from 'react';

export const DesktopMode = createContext(false);
export const useDesktopMode = () => useContext(DesktopMode);
