import React, { useEffect, useState } from "react";
import {
  Box,
  Button,
  Card,
  Flex,
  HStack,
  IconButton,
  SimpleGrid,
  Stack,
  Text,
  useControllableState,
} from "@chakra-ui/react";
import {
  FiChevronDown,
  FiChevronUp,
  FiPlus,
  FiTrash2,
} from "react-icons/fi";
import { useCapabilities } from "../../app/provider";
import {
  applyTriggerModeSwitch,
  defaultTriggersForDescriptor,
  getHookTypeDescriptor,
  resolveEffectiveTriggerMode,
  type EffectiveTriggerMode,
  type HookEditorContext,
  type HookFields,
  type ScopeTriggerFields,
} from "../../lib/hookSpec";
import { hookActionLabel } from "../../lib/hookLabels";
import * as m from "../../paraglide/messages";
import { Link } from "../ui/link";
import {
  MenuContent,
  MenuItem,
  MenuItemText,
  MenuRoot,
  MenuTrigger,
} from "../ui/menu";
import { ItemOnErrorSelector } from "./hooks/HookActionEditors";
import { HookTriggersEditor } from "./hooks/HookTriggersEditor";
import { HOOK_TYPES, findHookType, type HookTypeDef } from "./hooks/hookRegistry";

export type { HookFields, ScopeTriggerFields, HookEditorContext };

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

interface RowKeyState {
  keys: number[];
  nextId: number;
}

const initRowKeys = (count: number): RowKeyState => ({
  keys: Array.from({ length: count }, (_, i) => i),
  nextId: count,
});

const HookItem = ({
  index,
  total,
  hook,
  context,
  onMoveUp,
  onMoveDown,
  onRemove,
  onChange,
}: {
  index: number;
  total: number;
  hook: HookFields;
  context?: HookEditorContext;
  onMoveUp: () => void;
  onMoveDown: () => void;
  onRemove: () => void;
  onChange: (h: HookFields) => void;
}) => {
  const caps = useCapabilities();
  const hookType = findHookType(hook);
  const desc = hookType
    ? getHookTypeDescriptor(caps, hookType.actionKey)
    : undefined;
  const triggers = hook.triggers ?? [];
  const [modeOverride, setModeOverride] = useState<
    EffectiveTriggerMode | undefined
  >(undefined);
  const triggerMode = resolveEffectiveTriggerMode(desc, triggers, modeOverride);
  const unsupported = desc !== undefined && !desc.available;

  const handleToggleMode = (nextMode: EffectiveTriggerMode) => {
    setModeOverride(nextMode);
    let nextHook: HookFields = {
      ...hook,
      triggers: applyTriggerModeSwitch(triggers, desc, context, nextMode),
    };
    if (hookType?.onTriggerModeChange) {
      nextHook = hookType.onTriggerModeChange(nextHook, nextMode);
    }
    onChange(nextHook);
  };

  return (
    <Card.Root size="sm" variant="outline" width="full">
      <Card.Header pb={2}>
        <Flex align="center" justify="space-between" gap={2}>
          <Text fontWeight="bold">
            {m.hooks_form_list_hook()} {index + 1}:{" "}
            {hookType ? hookActionLabel(hookType.actionKey) : "Unknown"}
          </Text>
          <HStack gap={0.5}>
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
          </HStack>
        </Flex>
      </Card.Header>
      <Card.Body gap={3}>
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
          desc={desc}
          triggers={triggers}
          triggerMode={triggerMode}
          context={context}
          pairedToggle={hookType?.pairedToggle}
          onToggleMode={hookType?.pairedToggle ? handleToggleMode : undefined}
          onChange={(nextTriggers) => onChange({ ...hook, triggers: nextTriggers })}
        />

        {hookType ? (
          <>
            <hookType.Editor
              hook={hook}
              triggerMode={triggerMode}
              onChange={onChange}
            />
            {hookType.supportsOnError && (
              <ItemOnErrorSelector hook={hook} onChange={onChange} />
            )}
          </>
        ) : (
          <Text>{m.hooks_form_list_unknown_hook_type()}</Text>
        )}
      </Card.Body>
    </Card.Root>
  );
};

interface HooksFormListProps {
  value?: HookFields[];
  defaultValue?: HookFields[];
  onChange?: (value: HookFields[]) => void;
  context?: HookEditorContext;
}

/**
 * HooksFormList is a UI component for editing a list of hooks that can apply either at the repo level or at the plan level.
 */
export const HooksFormList = ({
  value,
  defaultValue = [],
  onChange,
  context,
}: HooksFormListProps) => {
  const caps = useCapabilities();
  const [hooks, setHooks] = useControllableState({
    value,
    defaultValue,
    onChange,
  });
  const hookList = hooks || [];
  const [rowState, setRowState] = useState<RowKeyState>(() =>
    initRowKeys(hookList.length),
  );

  // Sync row keys in an effect when hooks are appended/truncated externally.
  useEffect(() => {
    setRowState((prev) => {
      if (prev.keys.length === hookList.length) return prev;
      if (prev.keys.length > hookList.length) {
        return { ...prev, keys: prev.keys.slice(0, hookList.length) };
      }
      const added = hookList.length - prev.keys.length;
      return {
        keys: [
          ...prev.keys,
          ...Array.from({ length: added }, (_, i) => prev.nextId + i),
        ],
        nextId: prev.nextId + added,
      };
    });
  }, [hookList.length]);

  const addHook = (type: HookTypeDef) => {
    const desc = getHookTypeDescriptor(caps, type.actionKey);
    const created = type.createTemplate();
    created.triggers = defaultTriggersForDescriptor(desc, context);
    setRowState((prev) => ({
      keys: [...prev.keys, prev.nextId],
      nextId: prev.nextId + 1,
    }));
    setHooks([...hookList, created]);
  };

  const removeHook = (index: number) => {
    const nextHooks = hookList.filter((_, i) => i !== index);
    setRowState((prev) => ({
      ...prev,
      keys: prev.keys.filter((_, i) => i !== index),
    }));
    setHooks(nextHooks);
  };

  const updateHook = (index: number, newHook: HookFields) => {
    const nextHooks = [...hookList];
    nextHooks[index] = newHook;
    setHooks(nextHooks);
  };

  const moveHook = (index: number, delta: number) => {
    const target = index + delta;
    if (target < 0 || target >= hookList.length) return;
    const nextHooks = [...hookList];
    [nextHooks[index], nextHooks[target]] = [
      nextHooks[target],
      nextHooks[index],
    ];
    setRowState((prev) => {
      const keys = [...prev.keys];
      [keys[index], keys[target]] = [keys[target], keys[index]];
      return { ...prev, keys };
    });
    setHooks(nextHooks);
  };

  const addMenuTypes = HOOK_TYPES.filter((t) => {
    const desc = getHookTypeDescriptor(caps, t.actionKey);
    return desc?.available === true;
  });

  return (
    <Stack gap={4} width="full">
      {hookList.map((hook, index) => (
        <HookItem
          key={rowState.keys[index] ?? rowState.nextId + (index - rowState.keys.length)}
          index={index}
          total={hookList.length}
          hook={hook}
          context={context}
          onMoveUp={() => moveHook(index, -1)}
          onMoveDown={() => moveHook(index, 1)}
          onRemove={() => removeHook(index)}
          onChange={(updated) => updateHook(index, updated)}
        />
      ))}

      {/* @ts-ignore */}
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
                key={type.actionKey}
                value={type.actionKey}
                onClick={(e: React.MouseEvent) => {
                  e.stopPropagation();
                  addHook(type);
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
                  <type.Icon size={14} />
                </Box>
                {/* @ts-ignore */}
                <MenuItemText>{hookActionLabel(type.actionKey)}</MenuItemText>
              </MenuItem>
            ))}
          </SimpleGrid>
        </MenuContent>
      </MenuRoot>
    </Stack>
  );
};
