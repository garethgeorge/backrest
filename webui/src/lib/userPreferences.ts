import { useState, useEffect } from "react";
import {
  getLocale,
  isLocale,
  setLocale,
  locales,
  // @ts-ignore
} from "../paraglide/runtime";

const STORAGE_KEY = "PARAGLIDE_LOCALE";

interface UserPreferences {
  language: string;
}

const defaultPreferences: UserPreferences = {
  language: getLocale(),
};

export const useUserPreferences = () => {
  const [preferences, setPreferences] = useState<UserPreferences>(() => ({
    language: getLocale(),
  }));

  const updatePreference = <K extends keyof UserPreferences>(
    key: K,
    value: UserPreferences[K],
  ) => {
    setPreferences((prev) => {
      const next = { ...prev, [key]: value };
      return next;
    });

    if (key === "language" && isLocale(value)) {
      setLocale(value, { reload: false });
    }
  };

  // Sync initial state if needed
  useEffect(() => {
    if (
      preferences.language &&
      isLocale(preferences.language) &&
      preferences.language !== getLocale()
    ) {
      setLocale(preferences.language, { reload: false });
    }
  }, []);

  return {
    preferences,
    updatePreference,
    availableLanguages: locales,
  };
};
