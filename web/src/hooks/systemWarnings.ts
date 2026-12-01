import { createContext, useContext } from "react";
import type { SystemWarning } from "../api/client";

export const SystemWarningsContext = createContext<{
  warnings: SystemWarning[];
  loading: boolean;
  failed: boolean;
  refresh: () => void;
}>({ warnings: [], loading: false, failed: false, refresh: () => {} });

export function useSystemWarnings() {
  return useContext(SystemWarningsContext);
}
