import React, { useState, useMemo, useRef, useEffect } from "react";
import { Input, Box } from "@chakra-ui/react";
import { useConfig } from "../../app/provider";
import type { Config } from "../../../gen/ts/v1/config_pb";

/**
 * Collects the distinct, non-empty values of `field` for hooks of type
 * `action` (e.g. "actionTelegram" / "botToken") across all repos and plans in
 * the loaded config. Purely client-side; relies on the config as served by
 * the backend (so any redaction applied there is respected).
 */
export const collectHookFieldValues = (
  config: Config | null | undefined,
  action: string,
  field: string,
): string[] => {
  const values = new Set<string>();
  const hookLists = [
    ...(config?.repos ?? []).map((r) => r.hooks),
    ...(config?.plans ?? []).map((p) => p.hooks),
  ];
  for (const hooks of hookLists) {
    for (const hook of hooks ?? []) {
      if (hook.action?.case !== action) continue;
      const v = (hook.action.value as unknown as Record<string, unknown>)[
        field
      ];
      if (typeof v === "string" && v !== "") values.add(v);
    }
  }
  return Array.from(values).sort();
};

interface HookAutocompleteInputProps {
  value: string;
  onChange: (value: string) => void;
  placeholder?: string;
  action: string;
  field: string;
  inputProps?: any;
  allHooks?: any[];
}

export const HookAutocompleteInput = ({
  value,
  onChange,
  placeholder,
  action,
  field,
  inputProps,
  allHooks,
}: HookAutocompleteInputProps) => {
  const [config] = useConfig();
  const items = useMemo(
    () => collectHookFieldValues(config, action, field),
    [config, action, field],
  );
  const [open, setOpen] = useState(false);
  const wrapperRef = useRef<HTMLDivElement>(null);

  const unsavedValues = useMemo(
    () =>
      Array.from(
        new Set(
          (allHooks || [])
            .map((h) => h[action]?.[field])
            .filter((v) => typeof v === "string" && v !== "")
        )
      ),
    [allHooks, action, field]
  );

  const filteredItems = useMemo(() => {
    const prefix = (value || "").toLowerCase();
    return Array.from(new Set([...items, ...unsavedValues]))
      .filter((i) => i !== value && i.toLowerCase().startsWith(prefix));
  }, [items, unsavedValues, value]);

  const handleInputChange = (e: React.ChangeEvent<HTMLInputElement>) => {
    onChange(e.target.value);
    setOpen(true);
  };

  const handleFocus = () => {
    setOpen(true);
  };

  const selectItem = (item: string) => {
    onChange(item);
    setOpen(false);
  };

  useEffect(() => {
    if (!open) return;
    const handleClickOutside = (e: MouseEvent) => {
      if (wrapperRef.current && !wrapperRef.current.contains(e.target as Node)) {
        setOpen(false);
      }
    };
    document.addEventListener("mousedown", handleClickOutside);
    return () => document.removeEventListener("mousedown", handleClickOutside);
  }, [open]);

  return (
    <Box ref={wrapperRef} position="relative" width="100%">
      <Input
        placeholder={placeholder}
        value={value || ""}
        onChange={handleInputChange}
        onFocus={handleFocus}
        onKeyDown={(e) => { if (e.key === "Escape") setOpen(false); }}
        size="sm"
        width="100%"
        {...inputProps}
      />
      {open && filteredItems.length > 0 && (
        <Box
          position="absolute"
          top="100%"
          left={0}
          right={0}
          zIndex={2000}
          background="white"
          border="1px solid"
          borderColor="gray.200"
          borderRadius="md"
          boxShadow="md"
          maxHeight="200px"
          overflowY="auto"
          _dark={{ background: "gray.800", borderColor: "gray.600" }}
        >
          {filteredItems.map((item) => (
            <Box
              key={item}
              onMouseDown={(e) => { e.preventDefault(); selectItem(item); }}
              _hover={{ bg: "gray.100", _dark: { bg: "gray.700" } }}
              padding="6px 12px"
              cursor="pointer"
              fontSize="sm"
            >
              {item}
            </Box>
          ))}
        </Box>
      )}
    </Box>
  );
};
