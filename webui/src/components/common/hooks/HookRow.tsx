import React from "react";
import {
  Box,
  chakra,
  Flex,
  HStack,
  IconButton,
  Stack,
  Text,
} from "@chakra-ui/react";
import { useSortable } from "@dnd-kit/sortable";
import { CSS } from "@dnd-kit/utilities";
import {
  FiAlertCircle,
  FiChevronDown,
  FiChevronRight,
  FiChevronUp,
  FiTrash2,
} from "react-icons/fi";
import { LuArrowLeftRight, LuGripVertical } from "react-icons/lu";
import { useCapabilities } from "../../../app/provider";
import {
  getHookTypeDescriptor,
  isBracketTrigger,
  type HookEditorContext,
} from "../../../lib/hookSpec";
import * as m from "../../../paraglide/messages";
import { Tooltip } from "../../ui/tooltip";
import { StatusPill } from "../StatusPill";
import { ReadOnlyFieldset } from "../TwoPaneModal";
import { findHookType } from "./HookActionFields";
import { HookOptionsDisclosure } from "./HookOptionsDisclosure";
import {
  hasHookOptionsError,
  hasHookSecretError,
  onErrorShortBadge,
  summarizeHookOptions,
  summarizeTriggers,
} from "./hookSummary";
import { HookTriggersEditor } from "./HookTriggersEditor";
import type { HookActionRenderResult, HookFields } from "./types";

interface HookRowProps {
  rowKey: number;
  index: number;
  total: number;
  hook: HookFields;
  context?: HookEditorContext;
  readOnly?: boolean;
  isExpanded: boolean;
  onToggleExpand: () => void;
  onMoveUp: () => void;
  onMoveDown: () => void;
  onRemove: () => void;
  onChange: (h: HookFields) => void;
}

export const HookRow: React.FC<HookRowProps> = ({
  rowKey,
  index,
  total,
  hook,
  context,
  readOnly = false,
  isExpanded,
  onToggleExpand,
  onMoveUp,
  onMoveDown,
  onRemove,
  onChange,
}) => {
  const caps = useCapabilities();
  const hookType = findHookType(hook);
  const actionKey = (hookType?.oneofKey as string) ?? "";
  const typeName = hookType?.name() ?? "Unknown";
  const desc = getHookTypeDescriptor(caps, actionKey);
  const triggers = hook.triggers ?? [];

  const isBracket = isBracketTrigger(triggers, desc);
  const unsupported = desc !== undefined && !desc.available;

  const triggerSummary = summarizeTriggers(hook, desc, isBracket);
  const errorBadge = onErrorShortBadge(hook.onError);
  const preview = hookType
    ? hookType.preview(hook, { isBracket, context })
    : { text: m.hooks_preview_not_configured(), mono: false, isEmpty: true };
  const secretErr = hasHookSecretError(hook, hookType);
  const optionsErr = hasHookOptionsError(hook, hookType);
  const optionsSummary = summarizeHookOptions(hook, hookType);

  const canDrag = !readOnly && total > 1;
  const {
    attributes,
    listeners,
    setNodeRef,
    transform,
    transition,
    isDragging,
  } = useSortable({ id: rowKey, disabled: !canDrag });

  const style: React.CSSProperties = {
    transform: CSS.Transform.toString(transform),
    transition,
    opacity: isDragging ? 0.85 : undefined,
    zIndex: isDragging ? 10 : undefined,
    position: isDragging ? "relative" : undefined,
  };

  const panelId = `hook-panel-${rowKey}`;
  const actionRendered: HookActionRenderResult = hookType
    ? hookType.render({ hook, isBracket, onChange })
    : { primary: <Text>{m.hooks_form_list_unknown_hook_type()}</Text> };

  return (
    <Box
      ref={setNodeRef}
      style={style}
      borderWidth="1px"
      borderColor={isExpanded ? "border.emphasized" : "border"}
      borderRadius="md"
      bg="bg.panel"
      width="full"
      data-testid="hook-row"
    >
      <Flex align="center" gap={2} px={2.5} py={2} minH="52px">
        {!readOnly && (
          <Box
            w="18px"
            flexShrink={0}
            touchAction="none"
            display="flex"
            alignItems="center"
            justifyContent="center"
            color="fg.muted"
            opacity={canDrag ? 1 : 0.35}
            cursor={canDrag ? "grab" : "default"}
            aria-label={m.hooks_drag_reorder()}
            data-testid="hook-drag-handle"
            {...(canDrag ? attributes : {})}
            {...(canDrag ? listeners : {})}
          >
            <LuGripVertical size={14} />
          </Box>
        )}

        <chakra.button
          type="button"
          flex={1}
          minW={0}
          textAlign="left"
          bg="transparent"
          border={0}
          p={0}
          cursor="pointer"
          onClick={onToggleExpand}
          aria-expanded={isExpanded}
          aria-controls={panelId}
          aria-label={
            isExpanded
              ? m.hooks_collapse_hook({
                  index: String(index + 1),
                  type: typeName,
                })
              : m.hooks_expand_hook({
                  index: String(index + 1),
                  type: typeName,
                })
          }
          data-testid="hook-row-toggle"
        >
          <Stack gap={1} minW={0} w="full">
            <Flex align="center" gap={1.5} wrap="wrap" minW={0}>
              <Box
                as="span"
                display="inline-flex"
                alignItems="center"
                justifyContent="center"
                minW="18px"
                h="18px"
                px={1}
                borderRadius="sm"
                bg="bg.muted"
                color="fg.muted"
                fontSize="2xs"
                fontFamily="mono"
                fontWeight="semibold"
                flexShrink={0}
              >
                {index + 1}
              </Box>
              <HStack gap={1.5} flexShrink={0}>
                {hookType?.icon && (
                  <Box
                    as="span"
                    color="fg.muted"
                    display="inline-flex"
                    aria-hidden="true"
                  >
                    {hookType.icon}
                  </Box>
                )}
                <Text fontSize="sm" fontWeight="semibold" whiteSpace="nowrap">
                  {typeName}
                </Text>
              </HStack>
              {triggerSummary.bracket ? (
                <Tooltip content={m.hooks_trigger_bracket_tooltip()}>
                  <Box as="span" display="inline-flex">
                    <StatusPill
                      size="xs"
                      tone={triggerSummary.primaryTone}
                      icon={<LuArrowLeftRight size={11} aria-hidden="true" />}
                    >
                      {triggerSummary.primaryLabel}
                    </StatusPill>
                  </Box>
                </Tooltip>
              ) : (
                <StatusPill size="xs" tone={triggerSummary.primaryTone}>
                  {triggerSummary.primaryLabel}
                </StatusPill>
              )}
              {triggerSummary.overflowCount > 0 && (
                <Tooltip
                  content={
                    <Box whiteSpace="pre-line" fontSize="xs">
                      {triggerSummary.overflowTooltip}
                    </Box>
                  }
                >
                  <Box as="span" display="inline-flex">
                    <StatusPill
                      size="xs"
                      tone={triggerSummary.hasWarning ? "warn" : "neutral"}
                    >
                      +{triggerSummary.overflowCount}
                    </StatusPill>
                  </Box>
                </Tooltip>
              )}
              {errorBadge && (
                <StatusPill size="xs" tone={errorBadge.tone}>
                  {errorBadge.label}
                </StatusPill>
              )}
              {secretErr && (
                <StatusPill
                  size="xs"
                  tone="error"
                  icon={<FiAlertCircle size={10} />}
                >
                  {m.hooks_summary_invalid_secret()}
                </StatusPill>
              )}
              {!secretErr && optionsErr && (
                <StatusPill
                  size="xs"
                  tone="error"
                  icon={<FiAlertCircle size={10} />}
                >
                  {m.hooks_summary_config_issue()}
                </StatusPill>
              )}
            </Flex>
            <Text
              pl="24px"
              fontSize="xs"
              color={preview.isEmpty ? "fg.subtle" : "fg.muted"}
              fontFamily={preview.mono ? "mono" : undefined}
              fontStyle={preview.isEmpty ? "italic" : undefined}
              truncate
              maxW="full"
              title={preview.text}
              data-testid="hook-row-preview"
            >
              {preview.text}
            </Text>
          </Stack>
        </chakra.button>

        <HStack gap={0.5} flexShrink={0} alignSelf="center">
          {!readOnly && (
            <>
              <IconButton
                size="xs"
                variant="ghost"
                disabled={index === 0}
                onClick={onMoveUp}
                aria-label={m.hooks_move_up()}
                data-testid="hook-move-up"
              >
                <FiChevronUp />
              </IconButton>
              <IconButton
                size="xs"
                variant="ghost"
                disabled={index === total - 1}
                onClick={onMoveDown}
                aria-label={m.hooks_move_down()}
                data-testid="hook-move-down"
              >
                <FiChevronDown />
              </IconButton>
              <IconButton
                size="xs"
                variant="ghost"
                colorPalette="red"
                onClick={onRemove}
                aria-label={m.hooks_form_list_remove_hook()}
                data-testid="hook-remove"
              >
                <FiTrash2 />
              </IconButton>
            </>
          )}
          <Box
            as="span"
            aria-hidden="true"
            px={1}
            color="fg.muted"
            cursor="pointer"
            display="inline-flex"
            alignItems="center"
            onClick={onToggleExpand}
          >
            {isExpanded ? (
              <FiChevronDown size={14} />
            ) : (
              <FiChevronRight size={14} />
            )}
          </Box>
        </HStack>
      </Flex>

      {isExpanded && (
        <Stack
          id={panelId}
          gap={3}
          px={3.5}
          pb={3.5}
          pt={3}
          borderTopWidth="1px"
          borderColor="border"
        >
          <ReadOnlyFieldset disabled={readOnly}>
            <Stack gap={3} width="full">
              {unsupported && (
                <Text
                  fontSize="xs"
                  color="fg.warning"
                  data-testid="hook-unsupported-warning"
                >
                  {m.hooks_unsupported_on_platform()}
                </Text>
              )}
              <HookTriggersEditor
                hook={hook}
                actionKey={actionKey}
                context={context}
                isBracket={isBracket}
                onExitBracketMode={hookType?.onExitBracketMode}
                onChange={onChange}
              />
              {actionRendered.primary}
            </Stack>
          </ReadOnlyFieldset>

          {actionRendered.options && (
            <HookOptionsDisclosure
              summaryChips={optionsSummary}
              hasError={optionsErr}
              readOnly={readOnly}
            >
              {actionRendered.options}
            </HookOptionsDisclosure>
          )}
        </Stack>
      )}
    </Box>
  );
};
