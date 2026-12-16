import { useState } from "react";

function readPreference(key: string): boolean | undefined {
  try {
    const value = window.localStorage.getItem(key);
    if (value === "true") return true;
    if (value === "false") return false;
  } catch (error) {
    reportUnavailable("read", key, error);
  }
}

function reportUnavailable(operation: "read" | "write", key: string, error: unknown): void {
  console.warn("layout_preference_storage_unavailable", {
    operation,
    key,
    kind: error instanceof Error ? error.name : typeof error,
  });
}

/** key 由布局拥有，挂载期间保持不变。用户尚未选择时，显示当前默认值。 */
export function useLayoutPreference(key: string, defaultValue = false) {
  const [preference, setPreference] = useState(() => readPreference(key));
  const update = (value: boolean) => {
    setPreference(value);
    try {
      window.localStorage.setItem(key, String(value));
    } catch (error) {
      reportUnavailable("write", key, error);
    }
  };

  return [preference ?? defaultValue, update] as const;
}
