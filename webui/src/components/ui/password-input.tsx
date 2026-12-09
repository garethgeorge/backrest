"use client";

import type { GroupProps, InputProps } from "@chakra-ui/react";
import {
  Box,
  IconButton,
  Input,
  mergeRefs,
  useControllableState,
} from "@chakra-ui/react";
import * as React from "react";
import { LuEye, LuEyeOff } from "react-icons/lu";
import { InputGroup } from "./input-group";
import { isSealedSecret } from "../../lib/secrets";
import { SecretRefHint } from "../common/SecretRefHint";

import * as m from "../../paraglide/messages";
export interface PasswordInputProps extends InputProps {
  rootProps?: GroupProps;
  attach?: React.ReactNode;
  showSecretRefHint?: boolean;
  secretRefTestId?: string;
}

export const PasswordInput = React.forwardRef<
  HTMLInputElement,
  PasswordInputProps
>(function PasswordInput(props, ref) {
  const {
    rootProps,
    attach,
    value,
    placeholder,
    disabled,
    showSecretRefHint,
    secretRefTestId,
    ...rest
  } = props;
  const [visible, setVisible] = useControllableState({ defaultValue: false });
  const inputRef = React.useRef<HTMLInputElement>(null);
  const sealed = isSealedSecret(value);
  const effectiveVisible = visible && !sealed;

  const inputGroup = (
    <InputGroup
      width="full"
      endElement={
        <Box display="flex" gap="1" alignItems="center">
          {attach}
          <IconButton
            variant="ghost"
            disabled={sealed || disabled}
            aria-label={
              effectiveVisible
                ? m.password_input_hide_password()
                : m.password_input_show_password()
            }
            onClick={() => {
              setVisible(!visible);
              inputRef.current?.focus();
            }}
          >
            {effectiveVisible ? <LuEyeOff /> : <LuEye />}
          </IconButton>
        </Box>
      }
      {...(showSecretRefHint ? undefined : rootProps)}
    >
      <Input
        {...rest}
        disabled={disabled}
        value={sealed ? "" : value}
        placeholder={sealed ? m.password_input_sealed_placeholder() : placeholder}
        ref={mergeRefs(ref, inputRef)}
        type={effectiveVisible ? "text" : "password"}
      />
    </InputGroup>
  );

  if (!showSecretRefHint) {
    return inputGroup;
  }

  return (
    <Box width="full" {...rootProps}>
      {inputGroup}
      <SecretRefHint value={value} testId={secretRefTestId} warnOnReference />
    </Box>
  );
});
