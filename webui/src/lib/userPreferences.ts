import { useState, useEffect } from "react";
import {
  getLocale,
  isLocale,
  setLocale,
  locales,
  // @ts-ignore
} from "../paraglide/runtime";

interface UserPreferences {
  language: string;
}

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
      setLocale(value);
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
