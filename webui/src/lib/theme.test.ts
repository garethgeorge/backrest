import { beforeEach, describe, expect, it } from "vitest";
import {
  applyCustomCssToDocument,
  applyThemeToDocument,
  CUSTOM_CSS_ENABLED_KEY,
  CUSTOM_CSS_STORAGE_KEY,
  CUSTOM_STYLE_ELEMENT_ID,
  getStoredCustomCss,
  getStoredCustomCssEnabled,
  getStoredThemeId,
  getThemeDefinition,
  initializeTheme,
  THEME_STORAGE_KEY,
} from "./theme";

describe("theme utilities", () => {
  beforeEach(() => {
    window.localStorage.clear();
    document.documentElement.removeAttribute("data-theme");
    document.getElementById(CUSTOM_STYLE_ELEMENT_ID)?.remove();
  });

  it("defaults to system theme when nothing is stored", () => {
    expect(getStoredThemeId()).toBe("system");
  });

  it("reads a valid stored theme id", () => {
    window.localStorage.setItem(THEME_STORAGE_KEY, "nord");
    expect(getStoredThemeId()).toBe("nord");
  });

  it("falls back to legacy next-themes key when backrest-theme is absent", () => {
    window.localStorage.setItem("theme", "dark");
    expect(getStoredThemeId()).toBe("dark");
  });

  it("ignores invalid stored theme ids and defaults to system", () => {
    window.localStorage.setItem(THEME_STORAGE_KEY, "unknown-theme");
    expect(getStoredThemeId()).toBe("system");
  });

  it("applies and removes data-theme attribute on documentElement", () => {
    applyThemeToDocument("dracula");
    expect(document.documentElement.getAttribute("data-theme")).toBe("dracula");

    applyThemeToDocument("light");
    expect(document.documentElement.getAttribute("data-theme")).toBeNull();
  });

  it("returns matching theme definitions with base colorMode", () => {
    expect(getThemeDefinition("nord").colorMode).toBe("dark");
    expect(getThemeDefinition("catppuccin-latte").colorMode).toBe("light");
    expect(getThemeDefinition("system").colorMode).toBe("system");
  });

  it("injects, updates, and removes custom CSS style element", () => {
    applyCustomCssToDocument(":root { --backrest-header-bg: #123456; }", true);
    const styleEl = document.getElementById(CUSTOM_STYLE_ELEMENT_ID);
    expect(styleEl).not.toBeNull();
    expect(styleEl?.textContent).toBe(":root { --backrest-header-bg: #123456; }");

    applyCustomCssToDocument(":root { --backrest-header-bg: #654321; }", true);
    expect(document.getElementById(CUSTOM_STYLE_ELEMENT_ID)?.textContent).toBe(
      ":root { --backrest-header-bg: #654321; }",
    );

    applyCustomCssToDocument(":root { --backrest-header-bg: #654321; }", false);
    expect(document.getElementById(CUSTOM_STYLE_ELEMENT_ID)).toBeNull();
  });

  it("removes custom CSS style element when CSS is empty or whitespace", () => {
    applyCustomCssToDocument("   \n  ", true);
    expect(document.getElementById(CUSTOM_STYLE_ELEMENT_ID)).toBeNull();
  });

  it("initializes both stored theme and custom CSS from localStorage", () => {
    window.localStorage.setItem(THEME_STORAGE_KEY, "solarized-dark");
    window.localStorage.setItem(
      CUSTOM_CSS_STORAGE_KEY,
      ".backrest-header { border-bottom: 2px solid red; }",
    );
    window.localStorage.setItem(CUSTOM_CSS_ENABLED_KEY, "true");

    expect(getStoredCustomCss()).toBe(
      ".backrest-header { border-bottom: 2px solid red; }",
    );
    expect(getStoredCustomCssEnabled()).toBe(true);

    initializeTheme();
    expect(document.documentElement.getAttribute("data-theme")).toBe(
      "solarized-dark",
    );
    expect(document.getElementById(CUSTOM_STYLE_ELEMENT_ID)?.textContent).toBe(
      ".backrest-header { border-bottom: 2px solid red; }",
    );
  });
});
