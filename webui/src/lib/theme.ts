import { useCallback, useEffect, useState } from "react";
import { useTheme } from "next-themes";

export type ThemeId =
  | "system"
  | "light"
  | "dark"
  | "nord"
  | "dracula"
  | "catppuccin-mocha"
  | "catppuccin-latte"
  | "solarized-dark"
  | "solarized-light";

export interface ThemeDefinition {
  id: ThemeId;
  colorMode: "system" | "light" | "dark";
  cssTheme: string | null;
  swatch: {
    bg: string;
    accent: string;
  };
}

export const BUILT_IN_THEMES: readonly ThemeDefinition[] = [
  {
    id: "system",
    colorMode: "system",
    cssTheme: null,
    swatch: { bg: "linear-gradient(135deg, #ffffff 50%, #18181b 50%)", accent: "#3182ce" },
  },
  {
    id: "light",
    colorMode: "light",
    cssTheme: null,
    swatch: { bg: "#ffffff", accent: "#3182ce" },
  },
  {
    id: "dark",
    colorMode: "dark",
    cssTheme: null,
    swatch: { bg: "#18181b", accent: "#63b3ed" },
  },
  {
    id: "nord",
    colorMode: "dark",
    cssTheme: "nord",
    swatch: { bg: "#2e3440", accent: "#88c0d0" },
  },
  {
    id: "dracula",
    colorMode: "dark",
    cssTheme: "dracula",
    swatch: { bg: "#282a36", accent: "#bd93f9" },
  },
  {
    id: "catppuccin-mocha",
    colorMode: "dark",
    cssTheme: "catppuccin-mocha",
    swatch: { bg: "#1e1e2e", accent: "#89b4fa" },
  },
  {
    id: "catppuccin-latte",
    colorMode: "light",
    cssTheme: "catppuccin-latte",
    swatch: { bg: "#eff1f5", accent: "#1e66f5" },
  },
  {
    id: "solarized-dark",
    colorMode: "dark",
    cssTheme: "solarized-dark",
    swatch: { bg: "#002b36", accent: "#268bd2" },
  },
  {
    id: "solarized-light",
    colorMode: "light",
    cssTheme: "solarized-light",
    swatch: { bg: "#fdf6e3", accent: "#268bd2" },
  },
];

export const THEME_STORAGE_KEY = "backrest-theme";
export const CUSTOM_CSS_STORAGE_KEY = "backrest-custom-css";
export const CUSTOM_CSS_ENABLED_KEY = "backrest-custom-css-enabled";
export const CUSTOM_STYLE_ELEMENT_ID = "backrest-custom-theme-css";

export const DEFAULT_CUSTOM_CSS_TEMPLATE = `/* Example Backrest custom theme CSS
:root {
  --backrest-header-bg: #1b232c;
  --backrest-header-fg: #ffffff;
  --chakra-colors-bg-canvas: #0f172a;
  --chakra-colors-bg-panel: #1e293b;
  --chakra-colors-bg-muted: #334155;
  --chakra-colors-fg: #f8fafc;
  --chakra-colors-border: #334155;
}
*/`;

const VALID_THEME_IDS = new Set<string>(BUILT_IN_THEMES.map((t) => t.id));

function safeGetItem(key: string): string | null {
  try {
    return typeof window !== "undefined" ? window.localStorage.getItem(key) : null;
  } catch {
    return null;
  }
}

function safeSetItem(key: string, value: string): void {
  try {
    if (typeof window !== "undefined") {
      window.localStorage.setItem(key, value);
    }
  } catch {
    // Ignore storage quota or private-browsing errors.
  }
}

function safeRemoveItem(key: string): void {
  try {
    if (typeof window !== "undefined") {
      window.localStorage.removeItem(key);
    }
  } catch {
    // Ignore storage errors.
  }
}

export function getThemeDefinition(id: ThemeId): ThemeDefinition {
  return BUILT_IN_THEMES.find((t) => t.id === id) ?? BUILT_IN_THEMES[0];
}

export function getStoredThemeId(): ThemeId {
  const stored = safeGetItem(THEME_STORAGE_KEY);
  if (stored && VALID_THEME_IDS.has(stored)) {
    return stored as ThemeId;
  }
  // Fall back to existing next-themes preference if user previously toggled light/dark.
  const legacy = safeGetItem("theme");
  if (legacy === "light" || legacy === "dark" || legacy === "system") {
    return legacy;
  }
  return "system";
}

export function getStoredCustomCss(): string {
  return safeGetItem(CUSTOM_CSS_STORAGE_KEY) ?? "";
}

export function getStoredCustomCssEnabled(): boolean {
  return safeGetItem(CUSTOM_CSS_ENABLED_KEY) === "true";
}

export function applyThemeToDocument(themeId: ThemeId): void {
  if (typeof document === "undefined") return;
  const def = getThemeDefinition(themeId);
  if (def.cssTheme) {
    document.documentElement.setAttribute("data-theme", def.cssTheme);
  } else {
    document.documentElement.removeAttribute("data-theme");
  }
}

export function applyCustomCssToDocument(css: string, enabled: boolean): void {
  if (typeof document === "undefined") return;
  const existing = document.getElementById(CUSTOM_STYLE_ELEMENT_ID);
  const trimmed = css.trim();

  if (!enabled || !trimmed) {
    existing?.remove();
    return;
  }

  let styleEl = existing as HTMLStyleElement | null;
  if (!styleEl) {
    styleEl = document.createElement("style");
    styleEl.id = CUSTOM_STYLE_ELEMENT_ID;
    document.head.appendChild(styleEl);
  }
  styleEl.textContent = css;
}

export function initializeTheme(): void {
  const themeId = getStoredThemeId();
  applyThemeToDocument(themeId);
  applyCustomCssToDocument(getStoredCustomCss(), getStoredCustomCssEnabled());
}

type ThemeChangeListener = () => void;
const listeners = new Set<ThemeChangeListener>();

function notifyListeners() {
  for (const listener of listeners) {
    listener();
  }
}

export function useAppTheme() {
  const { resolvedTheme, setTheme: setNextTheme } = useTheme();
  const [themeId, setThemeIdState] = useState<ThemeId>(getStoredThemeId);
  const [customCss, setCustomCssState] = useState<string>(getStoredCustomCss);
  const [customCssEnabled, setCustomCssEnabledState] = useState<boolean>(
    getStoredCustomCssEnabled,
  );

  useEffect(() => {
    const syncFromStorage = () => {
      setThemeIdState(getStoredThemeId());
      setCustomCssState(getStoredCustomCss());
      setCustomCssEnabledState(getStoredCustomCssEnabled());
    };
    listeners.add(syncFromStorage);
    return () => {
      listeners.delete(syncFromStorage);
    };
  }, []);

  // Ensure document attributes and next-themes stay synchronized with stored theme on mount.
  useEffect(() => {
    const def = getThemeDefinition(themeId);
    applyThemeToDocument(themeId);
    setNextTheme(def.colorMode);
  }, [themeId, setNextTheme]);

  useEffect(() => {
    applyCustomCssToDocument(customCss, customCssEnabled);
  }, [customCss, customCssEnabled]);

  const setAppTheme = useCallback(
    (nextId: ThemeId) => {
      const def = getThemeDefinition(nextId);
      safeSetItem(THEME_STORAGE_KEY, def.id);
      applyThemeToDocument(def.id);
      setNextTheme(def.colorMode);
      setThemeIdState(def.id);
      notifyListeners();
    },
    [setNextTheme],
  );

  const saveCustomCss = useCallback((css: string, enabled: boolean) => {
    safeSetItem(CUSTOM_CSS_STORAGE_KEY, css);
    safeSetItem(CUSTOM_CSS_ENABLED_KEY, enabled ? "true" : "false");
    applyCustomCssToDocument(css, enabled);
    setCustomCssState(css);
    setCustomCssEnabledState(enabled);
    notifyListeners();
  }, []);

  const clearCustomCss = useCallback(() => {
    safeRemoveItem(CUSTOM_CSS_STORAGE_KEY);
    safeSetItem(CUSTOM_CSS_ENABLED_KEY, "false");
    applyCustomCssToDocument("", false);
    setCustomCssState("");
    setCustomCssEnabledState(false);
    notifyListeners();
  }, []);

  return {
    themeId,
    activeTheme: getThemeDefinition(themeId),
    resolvedColorMode: resolvedTheme,
    setAppTheme,
    customCss,
    customCssEnabled,
    saveCustomCss,
    clearCustomCss,
  };
}
