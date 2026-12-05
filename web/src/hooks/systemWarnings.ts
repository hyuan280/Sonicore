import { createContext, useContext } from "react";
import type { SystemWarning } from "../api/client";

export const SystemWarningsContext = createContext<{
  warnings: SystemWarning[];
  loading: boolean;
  failed: boolean;
  error?: unknown;
  refresh: () => void;
}>({ warnings: [], loading: false, failed: false, refresh: () => {} });

export function useSystemWarnings() {
  return useContext(SystemWarningsContext);
}
