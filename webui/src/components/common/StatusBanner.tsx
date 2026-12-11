import React from "react";
import { Box, Flex, type BoxProps } from "@chakra-ui/react";

export type StatusBannerStatus = "info" | "warning" | "error";

const BANNER_STYLES: Record<
  StatusBannerStatus,
  { bg: string; borderColor: string; color: string }
> = {
  info: {
    bg: "blue.subtle",
    borderColor: "blue.emphasized",
    color: "blue.fg",
  },
  warning: {
    bg: "orange.subtle",
    borderColor: "orange.emphasized",
    color: "orange.fg",
  },
  error: {
    bg: "red.subtle",
    borderColor: "red.emphasized",
    color: "red.fg",
  },
};

export interface StatusBannerProps extends BoxProps {
  status?: StatusBannerStatus;
  icon?: React.ReactNode;
  children: React.ReactNode;
}

/** Semantic status banner using dark-mode-safe Chakra color tokens. */
export const StatusBanner: React.FC<StatusBannerProps> = ({
  status = "info",
  icon,
  children,
  role,
  ...rest
}) => {
  const styles = BANNER_STYLES[status];
  return (
    <Box
      p={3}
      borderWidth={1}
      borderRadius="md"
      fontSize="sm"
      bg={styles.bg}
      borderColor={styles.borderColor}
      color={styles.color}
      role={role ?? (status === "error" ? "alert" : "status")}
      {...rest}
    >
      {icon ? (
        <Flex align="flex-start" gap={2}>
          <Box mt={0.5} flexShrink={0} aria-hidden="true">
            {icon}
          </Box>
          <Box flex={1} minW={0}>
            {children}
          </Box>
        </Flex>
      ) : (
        children
      )}
    </Box>
  );
};
