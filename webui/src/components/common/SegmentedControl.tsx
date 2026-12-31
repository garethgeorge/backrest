import React from "react";
import { Box } from "@chakra-ui/react";
import { Button } from "../ui/button";
import { Tooltip } from "../ui/tooltip";

export interface SegmentedControlOption {
  value: string;
  label: React.ReactNode;
  tooltip?: React.ReactNode;
  disabled?: boolean;
  testId?: string;
}

export interface SegmentedControlProps {
  options: SegmentedControlOption[];
  value: string;
  onChange: (val: string) => void;
  size?: "xs" | "sm";
  fullWidth?: boolean;
  testId?: string;
}

export const SegmentedControl: React.FC<SegmentedControlProps> = ({
  options,
  value,
  onChange,
  size = "sm",
  fullWidth = false,
  testId,
}) => {
  return (
    <Box
      display={fullWidth ? "flex" : "inline-flex"}
      width={fullWidth ? "full" : undefined}
      flexWrap="wrap"
      gap={1}
      p="3px"
      bg="bg.muted"
      borderWidth="1px"
      borderColor="border"
      borderRadius="md"
      role="group"
      data-testid={testId}
    >
      {options.map((opt) => {
        const active = value === opt.value;
        const button = (
          <Button
            key={opt.value}
            type="button"
            size={size === "xs" ? "2xs" : "xs"}
            variant="ghost"
            disabled={opt.disabled}
            aria-pressed={active}
            data-testid={opt.testId}
            flex={fullWidth ? 1 : undefined}
            onClick={() => onChange(opt.value)}
            bg={active ? "bg.panel" : "transparent"}
            color={active ? "fg" : "fg.muted"}
            shadow={active ? "xs" : undefined}
            fontWeight={active ? "medium" : undefined}
            _hover={
              active ? { bg: "bg.panel" } : { bg: "bg.subtle", color: "fg" }
            }
          >
            {opt.label}
          </Button>
        );

        return opt.tooltip !== undefined ? (
          <Tooltip key={opt.value} content={opt.tooltip}>
            {button}
          </Tooltip>
        ) : (
          button
        );
      })}
    </Box>
  );
};
