import React from "react";
import { Box, Flex, Text } from "@chakra-ui/react";

interface ToggleFieldProps {
  checked: boolean;
  onChange: (checked: boolean) => void;
  label: React.ReactNode;
  hint?: string;
  disabled?: boolean;
  /** data-testid applied to the clickable root label (for e2e tests). */
  testId?: string;
}

export const ToggleField: React.FC<ToggleFieldProps> = ({
  checked,
  onChange,
  label,
  hint,
  disabled = false,
  testId,
}) => {
  return (
    <Flex
      as="label"
      data-testid={testId}
      align="flex-start"
      gap={2.5}
      cursor={disabled ? "not-allowed" : "pointer"}
      userSelect="none"
      opacity={disabled ? 0.5 : 1}
    >
      {/* Track */}
      <Box
        display="inline-flex"
        w="32px"
        h="18px"
        borderRadius="full"
        bg={checked ? "blue.600" : "gray.300"}
        _dark={{ bg: checked ? "blue.500" : "gray.600" }}
        position="relative"
        transition="background 120ms linear"
        flexShrink={0}
        mt="2px"
        _focusWithin={{
          outline: "2px solid",
          outlineColor: "blue.500",
          outlineOffset: "2px",
        }}
      >
        <input
          type="checkbox"
          disabled={disabled}
          checked={checked}
          onChange={(e) => !disabled && onChange(e.target.checked)}
          style={{
            position: "absolute",
            width: "1px",
            height: "1px",
            padding: 0,
            margin: "-1px",
            overflow: "hidden",
            clip: "rect(0, 0, 0, 0)",
            whiteSpace: "nowrap",
            border: 0,
          }}
        />
        {/* Thumb */}
        <Box
          position="absolute"
          top="2px"
          left={checked ? "16px" : "2px"}
          w="14px"
          h="14px"
          bg="white"
          borderRadius="full"
          transition="left 120ms linear"
          boxShadow="sm"
        />
      </Box>
      <Box display="flex" flexDirection="column" gap={0.5}>
        <Text fontSize="sm" color="fg">
          {label}
        </Text>
        {hint && (
          <Text fontSize="xs" color="fg.subtle">
            {hint}
          </Text>
        )}
      </Box>
    </Flex>
  );
};
