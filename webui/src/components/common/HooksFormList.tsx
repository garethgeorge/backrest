import React, { useEffect, useRef, useState } from "react";
import { Box, Button, SimpleGrid, Stack, Text } from "@chakra-ui/react";
import {
  closestCenter,
  DndContext,
  KeyboardSensor,
  PointerSensor,
  useSensor,
  useSensors,
  type DragEndEvent,
} from "@dnd-kit/core";
import {
  arrayMove,
  SortableContext,
  sortableKeyboardCoordinates,
  verticalListSortingStrategy,
} from "@dnd-kit/sortable";
import { FiPlus } from "react-icons/fi";
import { useCapabilities } from "../../app/provider";
import {
  defaultTriggersForDescriptor,
  getHookTypeDescriptor,
} from "../../lib/hookSpec";
import * as m from "../../paraglide/messages";
import { Link } from "../ui/link";
import {
  MenuContent,
  MenuItem,
  MenuItemText,
  MenuRoot,
  MenuTrigger,
} from "../ui/menu";
import { HOOK_TYPES } from "./hooks/HookActionFields";
import { HookRow } from "./hooks/HookRow";
import type {
  HookEditorContext,
  HookFields,
  InheritedRepoHookCount,
} from "./hooks/types";

export type { HookEditorContext, HookFields };

export const hooksListTooltipText = (
  <Text as="span">
    {m.hooks_from_list_a()}
    <Link
      href="https://garethgeorge.github.io/backrest/docs/hooks"
      target="_blank"
      color="blue.500"
    >
      {m.hooks_from_list_b()}
    </Link>
    {m.hooks_from_list_c()}
    <Link
      href="https://garethgeorge.github.io/backrest/cookbooks/command-hook-examples"
      target="_blank"
      color="blue.500"
    >
      {m.hooks_from_list_d()}
    </Link>
    {m.hooks_from_list_e()}
  </Text>
);

interface HooksFormListProps {
  value?: HookFields[];
  defaultValue?: HookFields[];
  onChange?: (value: HookFields[]) => void;
  context?: HookEditorContext;
  readOnly?: boolean;
  inheritedRepoHookCount?: InheritedRepoHookCount;
}

/**
 * HooksFormList renders a compact, reorderable, single-expand accordion of
 * repository or plan hooks with progressive disclosure for secondary options.
 */
export const HooksFormList = ({
  value,
  defaultValue = [],
  onChange,
  context,
  readOnly = false,
  inheritedRepoHookCount,
}: HooksFormListProps) => {
  const caps = useCapabilities();
  const [internalHooks, setInternalHooks] = useState<HookFields[]>(defaultValue);
  const isControlled = value !== undefined;
  const hookList = isControlled ? value : internalHooks;

  // Start row keys at 1 so @dnd-kit never receives a falsy ID (0).
  const nextRowKeyRef = useRef(1);
  const rowKeysRef = useRef<number[]>([]);
  while (rowKeysRef.current.length < hookList.length) {
    rowKeysRef.current.push(nextRowKeyRef.current++);
  }
  if (rowKeysRef.current.length > hookList.length) {
    rowKeysRef.current = rowKeysRef.current.slice(0, hookList.length);
  }

  const [expandedKey, setExpandedKey] = useState<number | null>(null);
  const prevHooksRef = useRef<HookFields[]>(hookList);

  const commitHooks = (next: HookFields[], nextKeys = rowKeysRef.current) => {
    rowKeysRef.current = nextKeys;
    prevHooksRef.current = next;
    if (!isControlled) {
      setInternalHooks(next);
    }
    onChange?.(next);
  };

  // Auto-expand hooks appended externally (e.g. DockerHookPresets) without
  // expanding full replacements or initial mounts.
  useEffect(() => {
    const prev = prevHooksRef.current;
    prevHooksRef.current = hookList;
    if (prev === hookList) return;
    const isPrefixAppend =
      hookList.length > prev.length &&
      prev.every((h, i) => hookList[i] === prev[i]);
    if (isPrefixAppend && !readOnly) {
      setExpandedKey(rowKeysRef.current[hookList.length - 1] ?? null);
    }
  }, [hookList, readOnly]);

  const effectiveExpandedKey =
    expandedKey !== null && rowKeysRef.current.includes(expandedKey)
      ? expandedKey
      : null;

  const sensors = useSensors(
    useSensor(PointerSensor, { activationConstraint: { distance: 5 } }),
    useSensor(KeyboardSensor, {
      coordinateGetter: sortableKeyboardCoordinates,
    }),
  );

  const addHook = (template: HookFields, oneofKey: string) => {
    if (readOnly) return;
    const desc = getHookTypeDescriptor(caps, oneofKey);
    const cloned = JSON.parse(JSON.stringify(template)) as HookFields;
    cloned.triggers = defaultTriggersForDescriptor(desc, context);
    const newKey = nextRowKeyRef.current++;
    setExpandedKey(newKey);
    commitHooks([...hookList, cloned], [...rowKeysRef.current, newKey]);
  };

  const removeHook = (index: number) => {
    if (readOnly) return;
    const removedKey = rowKeysRef.current[index];
    if (expandedKey === removedKey) {
      setExpandedKey(null);
    }
    commitHooks(
      hookList.filter((_, i) => i !== index),
      rowKeysRef.current.filter((_, i) => i !== index),
    );
  };

  const updateHook = (index: number, newHook: HookFields) => {
    if (readOnly) return;
    commitHooks(hookList.map((h, i) => (i === index ? newHook : h)));
  };

  const reorderHooks = (from: number, to: number) => {
    if (
      readOnly ||
      from < 0 ||
      to < 0 ||
      from >= hookList.length ||
      to >= hookList.length ||
      from === to
    ) {
      return;
    }
    commitHooks(
      arrayMove(hookList, from, to),
      arrayMove(rowKeysRef.current, from, to),
    );
  };

  const handleDragEnd = (event: DragEndEvent) => {
    const { active, over } = event;
    if (!over || active.id === over.id) return;
    reorderHooks(
      rowKeysRef.current.indexOf(Number(active.id)),
      rowKeysRef.current.indexOf(Number(over.id)),
    );
  };

  const hasDescriptors = Boolean(caps?.hookTypes?.length);
  const addMenuTypes = hasDescriptors
    ? HOOK_TYPES.filter(
        (t) => getHookTypeDescriptor(caps, t.oneofKey)?.available === true,
      )
    : HOOK_TYPES;

  return (
    <Stack gap={2.5} width="full">
      {inheritedRepoHookCount && inheritedRepoHookCount.count > 0 && (
        <Text
          fontSize="xs"
          color="fg.muted"
          data-testid="hooks-inherited-repo-note"
        >
          {inheritedRepoHookCount.count === 1
            ? m.hooks_inherited_repo_one({
                repo: inheritedRepoHookCount.repoId,
              })
            : m.hooks_inherited_repo_other({
                count: String(inheritedRepoHookCount.count),
                repo: inheritedRepoHookCount.repoId,
              })}
        </Text>
      )}

      {hookList.length > 0 && (
        <Text fontSize="xs" color="fg.muted" data-testid="hooks-ordering-note">
          {m.hooks_ordering_note()}
        </Text>
      )}

      {readOnly && hookList.length === 0 && (
        <Text fontSize="sm" color="fg.muted" fontStyle="italic">
          {m.hooks_empty_readonly()}
        </Text>
      )}

      <DndContext
        sensors={sensors}
        collisionDetection={closestCenter}
        onDragStart={() => {
          if (effectiveExpandedKey !== null) setExpandedKey(null);
        }}
        onDragEnd={handleDragEnd}
      >
        <SortableContext
          items={rowKeysRef.current}
          strategy={verticalListSortingStrategy}
        >
          <Stack gap={2} width="full">
            {hookList.map((hook, index) => {
              const rowKey = rowKeysRef.current[index];
              const isExpanded = effectiveExpandedKey === rowKey;
              return (
                <HookRow
                  key={rowKey}
                  rowKey={rowKey}
                  index={index}
                  total={hookList.length}
                  hook={hook}
                  context={context}
                  readOnly={readOnly}
                  isExpanded={isExpanded}
                  onToggleExpand={() =>
                    setExpandedKey(isExpanded ? null : rowKey)
                  }
                  onMoveUp={() => reorderHooks(index, index - 1)}
                  onMoveDown={() => reorderHooks(index, index + 1)}
                  onRemove={() => removeHook(index)}
                  onChange={(updated) => updateHook(index, updated)}
                />
              );
            })}
          </Stack>
        </SortableContext>
      </DndContext>

      {!readOnly && (
        /* @ts-ignore */
        <MenuRoot>
          {/* @ts-ignore */}
          <MenuTrigger asChild>
            <Button
              variant="outline"
              borderStyle="dashed"
              size="sm"
              width="full"
              data-testid="hooks-add"
            >
              <FiPlus /> {m.add_plan_modal_field_add_hook()}
            </Button>
          </MenuTrigger>
          {/* @ts-ignore */}
          <MenuContent zIndex={2000} minW="320px">
            <SimpleGrid columns={2} gap={1.5} p={2}>
              {addMenuTypes.map((type) => (
                // @ts-ignore
                <MenuItem
                  key={type.oneofKey}
                  value={type.oneofKey}
                  onClick={(e) => {
                    e.stopPropagation();
                    addHook(type.template, type.oneofKey);
                  }}
                  cursor="pointer"
                  justifyContent="flex-start"
                  gap={2}
                  borderRadius="md"
                  _hover={{ bg: "bg.muted" }}
                >
                  <Box
                    color="fg.muted"
                    display="inline-flex"
                    flexShrink={0}
                    aria-hidden="true"
                  >
                    {type.icon}
                  </Box>
                  {/* @ts-ignore */}
                  <MenuItemText>{type.name()}</MenuItemText>
                </MenuItem>
              ))}
            </SimpleGrid>
          </MenuContent>
        </MenuRoot>
      )}
    </Stack>
  );
};
