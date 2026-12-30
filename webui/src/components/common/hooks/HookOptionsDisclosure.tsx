import React, { useState } from "react";
import { Box, chakra, Flex, Text } from "@chakra-ui/react";
import { FiAlertCircle, FiChevronDown, FiChevronRight } from "react-icons/fi";
import * as m from "../../../paraglide/messages";
import { StatusPill } from "../StatusPill";
import { ReadOnlyFieldset } from "../TwoPaneModal";

export interface HookOptionsDisclosureProps {
  summaryChips: string[];
  hasError: boolean;
  readOnly?: boolean;
  children: React.ReactNode;
}

/**
 * Progressive-disclosure wrapper for secondary hook options. The toggle button
 * stays outside ReadOnlyFieldset so external-config / remote viewers can still
 * inspect options, while the expanded body is disabled when readOnly is true.
 */
export const HookOptionsDisclosure: React.FC<HookOptionsDisclosureProps> = ({
  summaryChips,
  hasError,
  readOnly = false,
  children,
}) => {
  const [open, setOpen] = useState(() => hasError);

  return (
    <Box
      borderTopWidth="1px"
      borderColor="border.subtle"
      pt={2}
      width="full"
    >
      <chakra.button
        type="button"
        onClick={() => setOpen((prev) => !prev)}
        aria-expanded={open}
        display="flex"
        alignItems="center"
        gap={1.5}
        w="full"
        py={1}
        px={1}
        border={0}
        bg="transparent"
        borderRadius="sm"
        cursor="pointer"
        textAlign="left"
        fontSize="xs"
        color="fg.muted"
        _hover={{ bg: "bg.subtle", color: "fg" }}
        data-testid="hook-options-toggle"
      >
        <Box as="span" display="inline-flex" flexShrink={0} aria-hidden="true">
          {open ? <FiChevronDown size={13} /> : <FiChevronRight size={13} />}
        </Box>
        <Text fontWeight="medium" color="fg.muted" flexShrink={0}>
          {m.hooks_options_label()}
        </Text>
        {summaryChips.length > 0 && (
          <Text
            truncate
            minW={0}
            flex={1}
            color="fg.subtle"
            data-testid="hook-options-summary"
          >
            {summaryChips.join(" · ")}
          </Text>
        )}
        {hasError && (
          <Box as="span" ml="auto" flexShrink={0}>
            <StatusPill
              size="xs"
              tone="error"
              icon={<FiAlertCircle size={10} />}
            >
              {m.hooks_summary_config_issue()}
            </StatusPill>
          </Box>
        )}
      </chakra.button>

      {open && (
        <Box pt={2.5} pb={1}>
          <ReadOnlyFieldset disabled={readOnly}>
            <Flex direction="column" gap={3} width="full">
              {children}
            </Flex>
          </ReadOnlyFieldset>
        </Box>
      )}
    </Box>
  );
};
