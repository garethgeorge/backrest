import React, {
  useEffect,
  useState,
  useMemo,
  useRef,
  useCallback,
} from "react";
import { createListCollection } from "@chakra-ui/react";
import {
  ComboboxRoot,
  ComboboxInput,
  ComboboxContent,
  ComboboxItem,
  ComboboxControl,
  ComboboxEmpty,
} from "../ui/combobox";
import { debounce } from "../../lib/util";
import { backrestUIService } from "../../api/client";
import { isWindows } from "../../state/buildcfg";
import { StringList } from "../../../gen/ts/types/value_pb";

export const URIAutocomplete = (props: any) => {
  const sep = isWindows ? "\\" : "/";
  // Extract specific props we handle manually, pass rest to Root.
  // inputProps (e.g. data-testid) are forwarded to the underlying input element.
  const { value, onChange, placeholder, disabled, inputProps, ...rest } = props;

  // value is string
  const [items, setItems] = useState<{ label: string; value: string }[]>([]);
  const requestSeqRef = useRef(0);
  // Zag.js fires onOpenChange in the same turn as onInputValueChange before
  // React commits the updated `value` prop; track the latest value in a ref so
  // onOpenChange doesn't re-fetch with a stale value and supersede the in-flight request.
  const latestValueRef = useRef<string>(value || "");
  useEffect(() => {
    latestValueRef.current = value || "";
  }, [value]);

  // Create collection for Combobox
  const collection = useMemo(
    () =>
      createListCollection({
        items: items.filter((i) => i.value.startsWith(value || "")),
      }),
    [items, value],
  );

  const doFetch = useCallback((inputVal: string) => {
    const seq = ++requestSeqRef.current;
    const lastSlash = inputVal.lastIndexOf(sep);
    // Skip non-empty slash-less relative inputs and non-filesystem URI schemes
    // (e.g. s3:, sftp:, b2:, rclone:); allow single-letter Windows drive prefixes.
    if (
      (lastSlash === -1 && inputVal !== "") ||
      /^[a-zA-Z][a-zA-Z0-9+.-]+:/.test(inputVal)
    ) {
      setItems([]);
      return;
    }

    const searchVal = lastSlash !== -1 ? inputVal.substring(0, lastSlash) : "";
    const query = searchVal + sep;

    backrestUIService
      .pathAutocomplete({ value: query })
      .then((res: StringList) => {
        if (requestSeqRef.current !== seq) return;

        if (!res.values) {
          setItems([]);
          return;
        }
        const newItems = res.values.map((v) => ({
          label: searchVal + sep + v,
          value: searchVal + sep + v,
        }));
        setItems(newItems);
      })
      .catch((e) => {
        if (requestSeqRef.current !== seq) return;
        console.error("Path autocomplete error:", e);
      });
  }, [sep]);

  // Debounced fetch
  const debouncedFetch = useMemo(() => debounce(doFetch, 300), [doFetch]);
  useEffect(() => () => {
    debouncedFetch.cancel();
    requestSeqRef.current++;
  }, [debouncedFetch]);

  const handleInputValueChange = (e: any) => {
    const val = e.inputValue;
    latestValueRef.current = val;
    if (onChange) onChange(val);

    // If typing a separator, fetch immediately. Otherwise debounce.
    if (val.endsWith(sep)) {
      debouncedFetch.cancel();
      doFetch(val);
    } else {
      debouncedFetch(val);
    }
  };

  const handleOpenChange = (e: any) => {
    if (e.open) {
      debouncedFetch.cancel();
      doFetch(latestValueRef.current);
    }
  };

  return (
    <ComboboxRoot
      collection={collection}
      disabled={disabled}
      inputValue={value || ""}
      onInputValueChange={handleInputValueChange}
      onOpenChange={handleOpenChange}
      allowCustomValue
      inputBehavior="autocomplete"
      // @ts-ignore
      width="full"
      style={{ width: "100%" }}
      {...rest}
    >
      <ComboboxControl hideTrigger>
        {/* @ts-ignore */}
        <ComboboxInput
          placeholder={placeholder}
          style={{ width: "100%" }}
          {...inputProps}
        />
      </ComboboxControl>
      <ComboboxContent zIndex={2000}>
        {collection.items.map((item) => (
          <ComboboxItem key={item.value} item={item}>
            {item.label}
          </ComboboxItem>
        ))}
      </ComboboxContent>
    </ComboboxRoot>
  );
};
