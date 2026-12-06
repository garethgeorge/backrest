import { NumberInput } from "@chakra-ui/react";
import React from "react";
import { Field } from "../ui/field";

interface NumberInputProps extends NumberInput.RootProps {
  label?: string;
  helperText?: string;
  errorText?: string;
  placeholder?: string;
  required?: boolean;
  invalid?: boolean;
}

export const NumberInputField = React.forwardRef<
  HTMLDivElement,
  NumberInputProps
>(function NumberInputField(props, ref) {
  const {
    label,
    helperText,
    errorText,
    placeholder,
    required,
    invalid,
    size = "sm",
    ...rest
  } = props;
  return (
    <Field
      label={label}
      helperText={helperText}
      errorText={errorText}
      required={required}
      invalid={invalid}
    >
      <NumberInput.Root
        ref={ref}
        size={size}
        invalid={invalid}
        {...rest}
        width="full"
      >
        <NumberInput.Control />
        {/* @ts-ignore */}
        <NumberInput.Input placeholder={placeholder} width="full" />
      </NumberInput.Root>
    </Field>
  );
});
