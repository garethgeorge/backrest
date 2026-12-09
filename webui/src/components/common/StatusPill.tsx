import React from "react";
import { Box } from "@chakra-ui/react";
import { OperationStatus } from "../../../gen/ts/v1/operations_pb";

export type PillTone = "neutral" | "ok" | "warn" | "error" | "info" | "mono";
export type PillSize = "xs" | "sm";

export interface StatusPillProps {
  tone?: PillTone;
  size?: PillSize;
  icon?: React.ReactNode;
  children: React.ReactNode;
}

const toneStyles: Record<PillTone, { bg: string; color: string }> = {
  neutral: { bg: "bg.muted", color: "fg.muted" },
  ok: { bg: "green.subtle", color: "green.fg" },
  warn: { bg: "orange.subtle", color: "orange.fg" },
  error: { bg: "red.subtle", color: "red.fg" },
  info: { bg: "blue.subtle", color: "blue.fg" },
  mono: { bg: "bg.muted", color: "fg" },
};

const sizeStyles: Record<
  PillSize,
  { px: number; py: number | string; fontSize: string; lineHeight: string }
> = {
  xs: { px: 1.5, py: "1px", fontSize: "xs", lineHeight: "1.25" },
  sm: { px: 2, py: 0.5, fontSize: "xs", lineHeight: "1.35" },
};

/** Maps an operation status enum value to its semantic StatusPill tone. */
export const pillToneForOpStatus = (status: OperationStatus): PillTone => {
  switch (status) {
    case OperationStatus.STATUS_SUCCESS:
      return "ok";
    case OperationStatus.STATUS_WARNING:
    case OperationStatus.STATUS_USER_CANCELLED:
      return "warn";
    case OperationStatus.STATUS_ERROR:
    case OperationStatus.STATUS_SYSTEM_CANCELLED:
      return "error";
    case OperationStatus.STATUS_INPROGRESS:
      return "info";
    default:
      return "neutral";
  }
};

/** Compact semantic status or metadata pill compatible with light and dark modes. */
export const StatusPill: React.FC<StatusPillProps> = ({
  tone = "neutral",
  size = "sm",
  icon,
  children,
}) => {
  const styles = toneStyles[tone];
  const dims = sizeStyles[size];
  return (
    <Box
      as="span"
      display="inline-flex"
      alignItems="center"
      maxW="full"
      minW={0}
      gap={1}
      px={dims.px}
      py={dims.py}
      borderRadius="sm"
      fontSize={dims.fontSize}
      lineHeight={dims.lineHeight}
      fontWeight="medium"
      fontFamily={tone === "mono" ? "mono" : undefined}
      bg={styles.bg}
      color={styles.color}
    >
      {icon && (
        <Box as="span" display="inline-flex" alignItems="center" flexShrink={0}>
          {icon}
        </Box>
      )}
      {children}
    </Box>
  );
};
