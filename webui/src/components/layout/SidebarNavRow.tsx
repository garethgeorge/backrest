import React from "react";
import { Box, Flex, IconButton, Text, chakra } from "@chakra-ui/react";
import { keyframes } from "@emotion/react";
import {
  FiAlertTriangle,
  FiCheckCircle,
  FiClock,
  FiEdit2,
  FiLoader,
  FiPauseCircle,
} from "react-icons/fi";
import { OperationStatus } from "../../../gen/ts/v1/operations_pb";
import type { OpSelector } from "../../../gen/ts/v1/service_pb";
import { colorForStatus } from "../../api/flowDisplayAggregator";
import { useResourceStatus } from "../../api/resourceStatus";
import * as m from "../../paraglide/messages";
import { Tooltip } from "../ui/tooltip";

const spin = keyframes`
  from { transform: rotate(0deg); }
  to { transform: rotate(360deg); }
`;

export const SidebarIconSlot = ({ children }: { children: React.ReactNode }) => (
  <Box
    as="span"
    display="inline-flex"
    alignItems="center"
    justifyContent="center"
    w="18px"
    flexShrink={0}
  >
    {children}
  </Box>
);

export const SidebarNavRow = ({
  pl = 6,
  icon,
  typeLabel,
  label,
  subtitle,
  tooltipContent,
  active,
  onClick,
  onEdit,
  editLabel,
  editIcon,
  testId,
}: {
  pl?: number;
  icon: React.ReactNode;
  typeLabel?: string;
  label: string;
  subtitle?: string;
  tooltipContent?: React.ReactNode;
  active: boolean;
  onClick: () => void;
  onEdit?: (e: React.MouseEvent) => void;
  editLabel?: string;
  editIcon?: React.ReactNode;
  testId?: string;
}) => {
  const labelContent = (
    <Box flex="1" minW={0} overflow="hidden" userSelect="none">
      <Text
        fontSize="sm"
        fontWeight={active ? "semibold" : "normal"}
        overflow="hidden"
        textOverflow="ellipsis"
        whiteSpace="nowrap"
        title={tooltipContent ? undefined : label}
      >
        {label}
      </Text>
      {subtitle && (
        <Text
          fontSize="xs"
          color="fg.muted"
          overflow="hidden"
          textOverflow="ellipsis"
          whiteSpace="nowrap"
          title={tooltipContent ? undefined : subtitle}
        >
          {subtitle}
        </Text>
      )}
    </Box>
  );

  return (
    <Flex
      align="center"
      w="full"
      minW={0}
      pl={pl}
      pr={3}
      gap={1}
      borderLeftWidth="3px"
      borderLeftColor={active ? "blue.500" : "transparent"}
      bg={active ? "bg.emphasized" : "transparent"}
      _hover={{ bg: active ? "bg.emphasized" : "bg.muted" }}
      className="group"
      data-testid={testId}
    >
      <chakra.button
        type="button"
        display="flex"
        alignItems="center"
        gap={2}
        flex="1"
        minW={0}
        py={1.5}
        bg="transparent"
        border={0}
        textAlign="left"
        cursor="pointer"
        onClick={onClick}
        aria-current={active ? "page" : undefined}
      >
        <SidebarIconSlot>{icon}</SidebarIconSlot>
        {typeLabel && (
          <Text color="fg.muted" fontSize="xs" flexShrink={0}>
            {typeLabel}
          </Text>
        )}
        {tooltipContent ? (
          <Tooltip content={tooltipContent}>{labelContent}</Tooltip>
        ) : (
          labelContent
        )}
      </chakra.button>
      {onEdit && (
        <Box
          flexShrink={0}
          opacity={{ base: 0.75, lg: 0 }}
          _groupHover={{ opacity: 1 }}
          css={{ "&:has(:focus-visible)": { opacity: 1 } }}
          transition="opacity 0.2s"
        >
          <IconButton
            size="xs"
            variant="ghost"
            aria-label={editLabel}
            title={editLabel}
            onClick={(e) => {
              if (e.detail > 0) {
                e.currentTarget.blur();
              }
              onEdit(e);
            }}
          >
            {editIcon ?? <FiEdit2 />}
          </IconButton>
        </Box>
      )}
    </Flex>
  );
};

export const PendingResourceIcon = () => (
  <Box
    as="span"
    display="inline-flex"
    alignItems="center"
    color="orange.fg"
    title={m.repo_badge_pending_initialization()}
    aria-label={m.repo_badge_pending_initialization()}
    data-testid="resource-status-pending"
  >
    <FiClock />
  </Box>
);

export const IconForResource = React.memo(
  ({
    selector,
    manualOnly,
  }: {
    selector: OpSelector;
    // When true, a healthy resource shows a pause icon instead of a check,
    // so a plan with scheduling disabled is not read as still scheduled.
    manualOnly?: boolean;
  }) => {
    const status = useResourceStatus(selector);
    return iconForStatus(status, manualOnly);
  },
);

const iconForStatus = (status: OperationStatus, manualOnly?: boolean) => {
  const color = colorForStatus(status);
  switch (status) {
    case OperationStatus.STATUS_ERROR:
      return <FiAlertTriangle style={{ color }} />;
    case OperationStatus.STATUS_WARNING:
      return <FiAlertTriangle style={{ color }} />;
    case OperationStatus.STATUS_INPROGRESS:
      return (
        <Box animation={`${spin} 2s linear infinite`} lineHeight={0}>
          <FiLoader style={{ color }} />
        </Box>
      );
    case OperationStatus.STATUS_UNKNOWN:
      return <FiLoader style={{ color }} />;
    case OperationStatus.STATUS_SUCCESS:
      if (manualOnly) {
        return (
          <Box as="span" color="fg.muted" lineHeight={0}>
            <FiPauseCircle title={m.plan_manual_only_label()} />
          </Box>
        );
      }
      return <FiCheckCircle style={{ color }} />;
    default:
      return <FiCheckCircle style={{ color }} />;
  }
};
