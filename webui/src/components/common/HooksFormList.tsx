import React, { useEffect, useRef, useState } from "react";
import {
  Hook_Docker_ActionSchema,
  Hook_DockerLifecycle_ModeSchema,
  Hook_Edge,
  Hook_OnErrorSchema,
} from "../../../gen/ts/v1/config_pb";
import { HookTypeDescriptor_TriggerMode } from "../../../gen/ts/v1/uiservice_pb";
import {
  Box,
  Button,
  Stack,
  Input,
  Text,
  IconButton,
  Card,
  Textarea,
  Flex,
  useControllableState,
  SimpleGrid,
  HStack,
} from "@chakra-ui/react";
import {
  FiPlus,
  FiTrash2,
  FiInfo,
  FiTerminal,
  FiBell,
  FiMessageSquare,
  FiSend,
  FiActivity,
  FiHash,
  FiRadio,
  FiBox,
  FiLayers,
  FiChevronUp,
  FiChevronDown,
} from "react-icons/fi";
import {
  MenuTrigger,
  MenuContent,
  MenuItem,
  MenuItemText,
  MenuRoot,
} from "../ui/menu";
import { Field } from "../ui/field";
import { Tooltip } from "../ui/tooltip";
import { Checkbox } from "../ui/checkbox";
import { Link } from "../ui/link";
import { EnumSelector, EnumOption } from "./EnumSelector";
import { SecretRefHint } from "./SecretRefHint";
import { useCapabilities } from "../../app/provider";
import {
  ALL_HOOK_EDGES,
  ALL_HOOK_SCOPES,
  convertConditionsToTriggers,
  defaultTriggersForDescriptor,
  filterScopeNamesForContext,
  getHookTypeDescriptor,
  getHookTypeDescriptors,
  hookEdgeName,
  type HookEditorContext,
  type ScopeTriggerFields,
} from "../../lib/hookSpec";
import { hookEdgeLabel, hookScopeLabel } from "../../lib/hookLabels";
import * as m from "../../paraglide/messages";

export type { ScopeTriggerFields, HookEditorContext };

export interface DockerHookFields {
  action?: string;
  containers?: string[];
  stopTimeoutSeconds?: number;
  onlyRestoreAffected?: boolean;
}

export interface DockerLifecycleHookFields {
  mode?: string;
  containers?: string[];
  stopTimeoutSeconds?: number;
  onlyRestoreAffected?: boolean;
}

export interface CommandHookFields {
  command?: string;
  exitCommand?: string;
}

export interface BackgroundCommandHookFields {
  command?: string;
  readyTimeoutSeconds?: number;
  stopTimeoutSeconds?: number;
}

export interface HookFields {
  conditions?: string[];
  triggers?: ScopeTriggerFields[];
  onError?: string;
  actionCommand?: CommandHookFields;
  actionBackgroundCommand?: BackgroundCommandHookFields;
  actionGotify?: any;
  actionDiscord?: any;
  actionWebhook?: any;
  actionSlack?: any;
  actionShoutrrr?: any;
  actionHealthchecks?: any;
  actionTelegram?: any;
  actionDocker?: DockerHookFields;
  actionDockerLifecycle?: DockerLifecycleHookFields;
}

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

const getOnErrorOptions = (): EnumOption<string>[] => {
  const labels: Record<string, string> = {
    ON_ERROR_IGNORE: m.hooks_on_error_ignore(),
    ON_ERROR_CANCEL: m.hooks_on_error_cancel(),
    ON_ERROR_FATAL: m.hooks_on_error_fatal(),
    ON_ERROR_RETRY_1MINUTE: m.hooks_on_error_retry_1m(),
    ON_ERROR_RETRY_10MINUTES: m.hooks_on_error_retry_10m(),
    ON_ERROR_RETRY_EXPONENTIAL_BACKOFF: m.hooks_on_error_retry_exp(),
  };
  return Hook_OnErrorSchema.values.map((v) => ({
    label: labels[v.name] || v.name,
    value: v.name,
  }));
};

const getDockerActionOptions = (): EnumOption<string>[] => {
  const labels: Record<string, string> = {
    ACTION_STOP: m.hooks_docker_action_stop(),
    ACTION_START: m.hooks_docker_action_start(),
    ACTION_PAUSE: m.hooks_docker_action_pause(),
    ACTION_UNPAUSE: m.hooks_docker_action_unpause(),
  };
  return Hook_Docker_ActionSchema.values
    .filter((v) => v.name !== "ACTION_UNKNOWN")
    .map((v) => ({
      label: labels[v.name] ?? v.name,
      value: v.name,
    }));
};

const getDockerLifecycleModeOptions = (): EnumOption<string>[] => {
  const labels: Record<string, string> = {
    MODE_STOP_AND_RESTART: m.hooks_docker_mode_stop_restart(),
    MODE_PAUSE_AND_UNPAUSE: m.hooks_docker_mode_pause_unpause(),
    MODE_START_AND_STOP: m.hooks_docker_mode_start_stop(),
  };
  return Hook_DockerLifecycle_ModeSchema.values
    .filter((v) => v.name !== "MODE_UNSPECIFIED")
    .map((v) => ({
      label: labels[v.name] ?? v.name,
      value: v.name,
    }));
};

const toScopeOptions = (names: string[]): EnumOption<string>[] =>
  names.map((name) => ({
    label: hookScopeLabel(name),
    value: name,
    description: name,
  }));

const toEdgeOptions = (names: string[]): EnumOption<string>[] =>
  names.map((name) => ({
    label: hookEdgeLabel(name),
    value: name,
    description: name,
  }));

const withCurrentScope = (scopes: string[], current?: string): string[] =>
  current && !scopes.includes(current) ? [current, ...scopes] : scopes;

const toEdgeNames = (edges: Hook_Edge[]): string[] =>
  edges.map(hookEdgeName).filter((e) => e !== "EDGE_UNSPECIFIED");

const effectiveTriggers = (hook: HookFields): ScopeTriggerFields[] => {
  if (hook.triggers && hook.triggers.length > 0) {
    return hook.triggers;
  }
  if (hook.conditions && hook.conditions.length > 0) {
    return convertConditionsToTriggers(hook.conditions);
  }
  return [];
};

const withTriggers = (
  hook: HookFields,
  triggers: ScopeTriggerFields[],
): HookFields => {
  const next: HookFields = { ...hook, triggers };
  delete next.conditions;
  return next;
};

const updateHookAction = (
  hook: HookFields,
  patch: Partial<HookFields>,
): HookFields => {
  const next: HookFields = { ...hook, ...patch };
  if (
    (!hook.triggers || hook.triggers.length === 0) &&
    hook.conditions &&
    hook.conditions.length > 0
  ) {
    next.triggers = convertConditionsToTriggers(hook.conditions);
    delete next.conditions;
  }
  return next;
};

const DockerContainerListInput = ({
  containers,
  onChange,
  testId,
}: {
  containers?: string[];
  onChange: (containers: string[]) => void;
  testId: string;
}) => {
  const joined = (containers ?? []).join(", ");
  const [draft, setDraft] = useState(joined);

  useEffect(() => {
    setDraft(joined);
  }, [joined]);

  return (
    <Field label={m.hooks_docker_containers_label()}>
      <Input
        placeholder={m.hooks_docker_containers_placeholder()}
        value={draft}
        onChange={(e) => {
          const raw = e.target.value;
          setDraft(raw);
          onChange(
            raw
              .split(/[,\n]/)
              .map((s) => s.trim())
              .filter(Boolean),
          );
        }}
        size="sm"
        data-testid={testId}
      />
    </Field>
  );
};

const SecondsTimeoutInput = ({
  label,
  value,
  defaultValue,
  onChange,
  testId,
}: {
  label: string;
  value?: number;
  defaultValue: number;
  onChange: (seconds: number) => void;
  testId: string;
}) => (
  <Field label={label}>
    <Input
      type="number"
      min={0}
      value={value ?? defaultValue}
      onChange={(e) => {
        const parsed = parseInt(e.target.value, 10);
        onChange(Number.isNaN(parsed) ? defaultValue : Math.max(0, parsed));
      }}
      size="sm"
      data-testid={testId}
    />
  </Field>
);

const DockerHookBuilder = ({
  hook,
  onChange,
}: {
  hook: HookFields;
  onChange: (h: HookFields) => void;
}) => {
  const dockerHook = hook.actionDocker ?? {};
  const updateDocker = (patch: Partial<DockerHookFields>) => {
    onChange(
      updateHookAction(hook, {
        actionDocker: { ...dockerHook, ...patch },
      }),
    );
  };

  const action = dockerHook.action || "ACTION_STOP";

  return (
    <Stack gap={3} data-testid="hook-docker-fields">
      <Text fontSize="xs" color="orange.fg">
        {m.hooks_legacy_docker_notice()}
      </Text>
      <Field label={m.hooks_docker_action_label()}>
        <Box width="full" data-testid="hook-docker-action">
          <EnumSelector
            options={getDockerActionOptions()}
            value={action}
            onChange={(val) => {
              const nextAction = val as string;
              const patch: Partial<DockerHookFields> = { action: nextAction };
              if (
                nextAction === "ACTION_START" ||
                nextAction === "ACTION_UNPAUSE"
              ) {
                patch.onlyRestoreAffected =
                  dockerHook.onlyRestoreAffected ?? true;
              }
              updateDocker(patch);
            }}
            size="sm"
          />
        </Box>
      </Field>

      <DockerContainerListInput
        containers={dockerHook.containers}
        onChange={(containers) => updateDocker({ containers })}
        testId="hook-docker-containers"
      />

      {action === "ACTION_STOP" && (
        <SecondsTimeoutInput
          label={m.hooks_docker_stop_timeout_label()}
          value={dockerHook.stopTimeoutSeconds}
          defaultValue={10}
          onChange={(stopTimeoutSeconds) => updateDocker({ stopTimeoutSeconds })}
          testId="hook-docker-timeout"
        />
      )}

      {(action === "ACTION_START" || action === "ACTION_UNPAUSE") && (
        <Checkbox
          checked={!!dockerHook.onlyRestoreAffected}
          onCheckedChange={(details) =>
            updateDocker({ onlyRestoreAffected: details.checked === true })
          }
          data-testid="hook-docker-only-restore"
        >
          <Stack gap={0} ml={1}>
            <Text fontSize="sm">
              {m.hooks_docker_only_restore_affected_label()}
            </Text>
            <Text fontSize="xs" color="fg.muted">
              {m.hooks_docker_only_restore_affected_hint()}
            </Text>
          </Stack>
        </Checkbox>
      )}

      <ItemOnErrorSelector hook={hook} onChange={onChange} />
    </Stack>
  );
};

const DockerLifecycleHookBuilder = ({
  hook,
  onChange,
}: {
  hook: HookFields;
  onChange: (h: HookFields) => void;
}) => {
  const lifecycle = hook.actionDockerLifecycle ?? {};
  const updateLifecycle = (patch: Partial<DockerLifecycleHookFields>) => {
    onChange(
      updateHookAction(hook, {
        actionDockerLifecycle: { ...lifecycle, ...patch },
      }),
    );
  };

  const mode = lifecycle.mode || "MODE_STOP_AND_RESTART";
  const showsTimeout =
    mode === "MODE_STOP_AND_RESTART" || mode === "MODE_START_AND_STOP";

  return (
    <Stack gap={3} data-testid="hook-docker-lifecycle-fields">
      <Field label={m.hooks_docker_lifecycle_mode_label()}>
        <Box width="full" data-testid="hook-docker-lifecycle-mode">
          <EnumSelector
            options={getDockerLifecycleModeOptions()}
            value={mode}
            onChange={(val) => updateLifecycle({ mode: val as string })}
            size="sm"
          />
        </Box>
      </Field>

      <DockerContainerListInput
        containers={lifecycle.containers}
        onChange={(containers) => updateLifecycle({ containers })}
        testId="hook-docker-lifecycle-containers"
      />

      {showsTimeout && (
        <SecondsTimeoutInput
          label={m.hooks_docker_stop_timeout_label()}
          value={lifecycle.stopTimeoutSeconds}
          defaultValue={10}
          onChange={(stopTimeoutSeconds) =>
            updateLifecycle({ stopTimeoutSeconds })
          }
          testId="hook-docker-lifecycle-timeout"
        />
      )}

      <Checkbox
        checked={!!lifecycle.onlyRestoreAffected}
        onCheckedChange={(details) =>
          updateLifecycle({ onlyRestoreAffected: details.checked === true })
        }
        data-testid="hook-docker-lifecycle-only-restore"
      >
        <Stack gap={0} ml={1}>
          <Text fontSize="sm">
            {m.hooks_docker_lifecycle_only_restore_label()}
          </Text>
          <Text fontSize="xs" color="fg.muted">
            {m.hooks_docker_lifecycle_only_restore_hint()}
          </Text>
        </Stack>
      </Checkbox>

      <ItemOnErrorSelector hook={hook} onChange={onChange} />
    </Stack>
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
  const nextRowKeyRef = useRef(0);
  const rowKeysRef = useRef<number[]>([]);
  const hookList = hooks || [];
  while (rowKeysRef.current.length < hookList.length) {
    rowKeysRef.current.push(nextRowKeyRef.current++);
  }
  if (rowKeysRef.current.length > hookList.length) {
    rowKeysRef.current = rowKeysRef.current.slice(0, hookList.length);
  }

  const addHook = (template: HookFields, oneofKey: string) => {
    const desc = getHookTypeDescriptor(caps, oneofKey);
    const cloned = JSON.parse(JSON.stringify(template)) as HookFields;
    cloned.triggers = defaultTriggersForDescriptor(desc, context);
    delete cloned.conditions;
    rowKeysRef.current = [...rowKeysRef.current, nextRowKeyRef.current++];
    setHooks([...hookList, cloned]);
  };

  const removeHook = (index: number) => {
    const newHooks = [...hookList];
    newHooks.splice(index, 1);
    const newKeys = [...rowKeysRef.current];
    newKeys.splice(index, 1);
    rowKeysRef.current = newKeys;
    setHooks(newHooks);
  };

  const updateHook = (index: number, newHook: HookFields) => {
    const newHooks = [...hookList];
    newHooks[index] = newHook;
    setHooks(newHooks);
  };

  const moveHook = (index: number, delta: number) => {
    const list = [...hookList];
    const target = index + delta;
    if (target < 0 || target >= list.length) return;
    [list[index], list[target]] = [list[target], list[index]];
    const keys = [...rowKeysRef.current];
    [keys[index], keys[target]] = [keys[target], keys[index]];
    rowKeysRef.current = keys;
    setHooks(list);
  };

  const availableActions = new Set(
    getHookTypeDescriptors(caps).map((d) => d.actionName),
  );
  const addMenuTypes = getHookTypes().filter(
    (t) =>
      !t.hiddenFromAddMenu && availableActions.has(t.oneofKey as string),
  );

  return (
    <Stack gap={4} width="full">
      {hookList.map((hook, index) => (
        <HookItem
          key={rowKeysRef.current[index]}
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
                key={type.name}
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
                <MenuItemText>{type.name}</MenuItemText>
              </MenuItem>
            ))}
          </SimpleGrid>
        </MenuContent>
      </MenuRoot>
    </Stack>
  );
};

const SingleScopeTriggerEditor = ({
  scopes,
  value,
  hint,
  onSelect,
  testId,
}: {
  scopes: string[];
  value: string;
  hint: string;
  onSelect: (scope: string) => void;
  testId?: string;
}) => (
  <Stack gap={1.5} width="full" data-testid={testId}>
    <Field label={m.hooks_field_scope()}>
      <Box width="full" data-testid="hook-trigger-scope">
        <EnumSelector
          options={toScopeOptions(withCurrentScope(scopes, value))}
          value={value}
          onChange={(val) => onSelect(Array.isArray(val) ? val[0] : val)}
          placeholder={m.hooks_trigger_scope_placeholder()}
          size="sm"
        />
      </Box>
    </Field>
    <Text fontSize="xs" color="fg.muted">
      {hint}
    </Text>
  </Stack>
);

const EdgeTriggerRows = ({
  triggers,
  allowedScopes,
  allowedEdges,
  defaultEdges,
  onChange,
}: {
  triggers: ScopeTriggerFields[];
  allowedScopes: string[];
  allowedEdges: string[];
  defaultEdges: string[];
  onChange: (next: ScopeTriggerFields[]) => void;
}) => {
  const fallbackEdges =
    defaultEdges.length > 0 ? defaultEdges : allowedEdges.slice(0, 1);
  const rows =
    triggers.length > 0
      ? triggers
      : [{ scope: allowedScopes[0] ?? "SCOPE_TASK", edges: fallbackEdges }];
  const usedScopes = new Set(rows.map((r) => r.scope));
  const unusedScopes = allowedScopes.filter((s) => !usedScopes.has(s));
  const edgeOptions = toEdgeOptions(allowedEdges);

  const updateRow = (idx: number, patch: Partial<ScopeTriggerFields>) => {
    const next = rows.map((r, i) => (i === idx ? { ...r, ...patch } : r));
    onChange(next);
  };

  const removeRow = (idx: number) => {
    onChange(rows.filter((_, i) => i !== idx));
  };

  const addRow = () => {
    if (unusedScopes.length === 0) return;
    onChange([...rows, { scope: unusedScopes[0], edges: [...fallbackEdges] }]);
  };

  return (
    <Stack gap={2} width="full">
      {rows.map((row, idx) => {
        const scopeOpts = toScopeOptions(
          withCurrentScope(
            allowedScopes.filter((s) => s === row.scope || !usedScopes.has(s)),
            row.scope,
          ),
        );
        return (
          <Flex
            key={idx}
            gap={2}
            align="end"
            width="full"
            wrap={{ base: "wrap", sm: "nowrap" }}
            data-testid="hook-trigger-row"
          >
            <Box flex="1" minW="150px" data-testid="hook-trigger-scope">
              <Field label={idx === 0 ? m.hooks_field_scope() : undefined}>
                <EnumSelector
                  options={scopeOpts}
                  value={row.scope}
                  onChange={(val) =>
                    updateRow(idx, {
                      scope: Array.isArray(val) ? val[0] : val,
                    })
                  }
                  placeholder={m.hooks_trigger_scope_placeholder()}
                  size="sm"
                />
              </Field>
            </Box>
            <Box flex="2" minW="200px" data-testid="hook-trigger-edges">
              <Field label={idx === 0 ? m.hooks_field_edges() : undefined}>
                <EnumSelector
                  multiSelect
                  options={edgeOptions}
                  value={row.edges ?? []}
                  onChange={(val) =>
                    updateRow(idx, {
                      edges: Array.isArray(val) ? val : [val],
                    })
                  }
                  placeholder={m.hooks_trigger_edges_placeholder()}
                  size="sm"
                />
              </Field>
            </Box>
            {rows.length > 1 && (
              <IconButton
                size="sm"
                variant="ghost"
                colorPalette="red"
                onClick={() => removeRow(idx)}
                aria-label={m.hooks_trigger_remove()}
                data-testid="hook-trigger-remove"
              >
                <FiTrash2 />
              </IconButton>
            )}
          </Flex>
        );
      })}
      {unusedScopes.length > 0 && (
        <Button
          size="xs"
          variant="ghost"
          alignSelf="flex-start"
          onClick={addRow}
          data-testid="hook-trigger-add"
        >
          <FiPlus /> {m.hooks_trigger_add()}
        </Button>
      )}
    </Stack>
  );
};

const isExplicitTriggerSet = (triggers: ScopeTriggerFields[]): boolean =>
  triggers.length > 1 ||
  triggers.some(
    (t) => (t.edges?.length ?? 0) > 0 || t.scope === "SCOPE_TASK",
  );

const HookTriggersEditor = ({
  hook,
  actionKey,
  context,
  customEdgesMode,
  setCustomEdgesMode,
  onChange,
}: {
  hook: HookFields;
  actionKey: string;
  context?: HookEditorContext;
  customEdgesMode: boolean;
  setCustomEdgesMode: (v: boolean) => void;
  onChange: (h: HookFields) => void;
}) => {
  const caps = useCapabilities();
  const desc = getHookTypeDescriptor(caps, actionKey);
  const triggers = effectiveTriggers(hook);

  const allowedScopes = filterScopeNamesForContext(
    desc?.allowedScopes ?? ALL_HOOK_SCOPES,
    context,
  );
  const allowedEdges = toEdgeNames(
    desc && desc.allowedEdges.length > 0 ? desc.allowedEdges : ALL_HOOK_EDGES,
  );
  const defaultEdges = toEdgeNames(
    desc && desc.defaultEdges.length > 0 ? desc.defaultEdges : ALL_HOOK_EDGES,
  );

  if (desc?.triggerMode === HookTypeDescriptor_TriggerMode.BRACKET) {
    const scope = triggers[0]?.scope || allowedScopes[0] || "SCOPE_FLOW";
    return (
      <SingleScopeTriggerEditor
        scopes={allowedScopes}
        value={scope}
        hint={m.hooks_trigger_bracket_hint()}
        onSelect={(nextScope) =>
          onChange(withTriggers(hook, [{ scope: nextScope }]))
        }
        testId="hook-triggers-bracket"
      />
    );
  }

  if (desc?.triggerMode === HookTypeDescriptor_TriggerMode.FLEXIBLE) {
    const isCommand = actionKey === "actionCommand";
    const isCustomEdges = customEdgesMode || isExplicitTriggerSet(triggers);
    const bracketScopes = allowedScopes.filter((s) => s !== "SCOPE_TASK");
    const firstBracketScope =
      bracketScopes.includes(triggers[0]?.scope ?? "")
        ? triggers[0].scope
        : (bracketScopes[0] ?? "SCOPE_FLOW");

    const switchToExplicitEdges = () => {
      setCustomEdgesMode(true);
      const nextHook = withTriggers(hook, [
        { scope: firstBracketScope, edges: [...defaultEdges] },
      ]);
      if (isCommand && nextHook.actionCommand?.exitCommand !== undefined) {
        const nextCmd = { ...nextHook.actionCommand };
        delete nextCmd.exitCommand;
        nextHook.actionCommand = nextCmd;
      }
      onChange(nextHook);
    };

    const switchToBracketMode = () => {
      setCustomEdgesMode(false);
      onChange(withTriggers(hook, [{ scope: firstBracketScope }]));
    };

    return (
      <Stack gap={2} width="full" data-testid="hook-triggers-flexible">
        <Flex align="center" justify="space-between" gap={2} wrap="wrap">
          <Text fontSize="sm" fontWeight="medium">
            {m.hooks_field_triggers()}
          </Text>
          {isCommand ? (
            <Checkbox
              checked={!isCustomEdges}
              onCheckedChange={(details) => {
                if (details.checked === true) {
                  switchToBracketMode();
                } else {
                  switchToExplicitEdges();
                }
              }}
              data-testid="hook-command-paired-mode"
            >
              <Text fontSize="xs">{m.hooks_command_paired_mode()}</Text>
            </Checkbox>
          ) : (
            <Checkbox
              checked={isCustomEdges}
              onCheckedChange={(details) => {
                if (details.checked === true) {
                  switchToExplicitEdges();
                } else {
                  switchToBracketMode();
                }
              }}
              data-testid="hook-custom-edges"
            >
              <Text fontSize="xs">{m.hooks_trigger_custom_edges()}</Text>
            </Checkbox>
          )}
        </Flex>

        {isCustomEdges ? (
          <EdgeTriggerRows
            triggers={triggers}
            allowedScopes={allowedScopes}
            allowedEdges={allowedEdges}
            defaultEdges={defaultEdges}
            onChange={(next) => onChange(withTriggers(hook, next))}
          />
        ) : (
          <SingleScopeTriggerEditor
            scopes={bracketScopes}
            value={triggers[0]?.scope || firstBracketScope}
            hint={
              isCommand
                ? m.hooks_command_paired_hint()
                : m.hooks_trigger_flexible_default_hint()
            }
            onSelect={(nextScope) =>
              onChange(withTriggers(hook, [{ scope: nextScope }]))
            }
          />
        )}
      </Stack>
    );
  }

  return (
    <Stack gap={1.5} width="full" data-testid="hook-triggers-edges">
      <Text fontSize="sm" fontWeight="medium">
        {m.hooks_field_triggers()}
      </Text>
      <EdgeTriggerRows
        triggers={triggers}
        allowedScopes={allowedScopes}
        allowedEdges={allowedEdges}
        defaultEdges={defaultEdges}
        onChange={(next) => onChange(withTriggers(hook, next))}
      />
    </Stack>
  );
};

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
  const hookType = findHookType(hook);
  const actionKey = (hookType?.oneofKey as string) ?? "";
  const typeName = hookType?.name ?? "Unknown";
  const triggers = effectiveTriggers(hook);
  const [customEdgesMode, setCustomEdgesMode] = useState(() =>
    isExplicitTriggerSet(triggers),
  );
  useEffect(() => {
    setCustomEdgesMode(isExplicitTriggerSet(triggers));
    // Reset only when switching to a different hook action type so clearing
    // the last edge mid-edit does not unmount the custom-edges editor.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [actionKey]);
  const isCommandPaired =
    actionKey === "actionCommand" &&
    !customEdgesMode &&
    !isExplicitTriggerSet(triggers);

  return (
    <Card.Root size="sm" variant="outline" width="full">
      <Card.Header pb={2}>
        <Flex align="center" justify="space-between" gap={2}>
          <Text fontWeight="bold">
            {m.hooks_form_list_hook()} {index + 1}: {typeName}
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
        <HookTriggersEditor
          hook={hook}
          actionKey={actionKey}
          context={context}
          customEdgesMode={customEdgesMode}
          setCustomEdgesMode={setCustomEdgesMode}
          onChange={onChange}
        />

        <HookBuilder
          hookType={hookType}
          hook={hook}
          isCommandPaired={isCommandPaired}
          onChange={onChange}
        />
      </Card.Body>
    </Card.Root>
  );
};

interface HookTypeDef {
  name: string;
  icon: React.ReactNode;
  template: HookFields;
  oneofKey: keyof HookFields;
  hiddenFromAddMenu?: boolean;
  component: ({
    hook,
    isCommandPaired,
    onChange,
  }: {
    hook: HookFields;
    isCommandPaired?: boolean;
    onChange: (h: HookFields) => void;
  }) => React.ReactNode;
}

const getHookTypes = (): HookTypeDef[] => [
  {
    name: m.repo_hooks_command_label(),
    icon: <FiTerminal size={14} />,
    template: {
      actionCommand: {
        command: "echo {{ .ShellEscape .Summary }}",
      },
    },
    oneofKey: "actionCommand",
    component: ({ hook, isCommandPaired, onChange }) => {
      const cmd = hook.actionCommand ?? {};
      const updateCommand = (patch: Partial<CommandHookFields>) => {
        onChange(
          updateHookAction(hook, {
            actionCommand: { ...cmd, ...patch },
          }),
        );
      };
      return (
        <Stack gap={3}>
          <Field
            label={
              isCommandPaired
                ? m.hooks_command_enter_label()
                : m.hooks_field_script()
            }
          >
            <Textarea
              fontFamily="monospace"
              value={cmd.command || ""}
              onChange={(e) => updateCommand({ command: e.target.value })}
              size="sm"
              data-testid="hook-command"
            />
          </Field>
          {isCommandPaired && (
            <Field label={m.hooks_command_exit_label()}>
              <Textarea
                fontFamily="monospace"
                value={cmd.exitCommand || ""}
                onChange={(e) => updateCommand({ exitCommand: e.target.value })}
                size="sm"
                data-testid="hook-command-exit"
              />
            </Field>
          )}
          <ItemOnErrorSelector hook={hook} onChange={onChange} />
        </Stack>
      );
    },
  },
  {
    name: m.hooks_background_command_label(),
    icon: <FiLayers size={14} />,
    template: {
      actionBackgroundCommand: {
        command: "",
        readyTimeoutSeconds: 30,
        stopTimeoutSeconds: 10,
      },
    },
    oneofKey: "actionBackgroundCommand",
    component: ({ hook, onChange }) => {
      const bg = hook.actionBackgroundCommand ?? {};
      const updateBg = (patch: Partial<BackgroundCommandHookFields>) => {
        onChange(
          updateHookAction(hook, {
            actionBackgroundCommand: { ...bg, ...patch },
          }),
        );
      };
      return (
        <Stack gap={3} data-testid="hook-background-command-fields">
          <Text fontSize="xs" color="fg.muted">
            {m.hooks_background_command_hint()}
          </Text>
          <Field label={m.hooks_field_script()}>
            <Textarea
              fontFamily="monospace"
              value={bg.command || ""}
              onChange={(e) => updateBg({ command: e.target.value })}
              size="sm"
              data-testid="hook-background-command"
            />
          </Field>
          <SimpleGrid columns={{ base: 1, sm: 2 }} gap={3}>
            <SecondsTimeoutInput
              label={m.hooks_background_command_ready_timeout_label()}
              value={bg.readyTimeoutSeconds}
              defaultValue={30}
              onChange={(readyTimeoutSeconds) =>
                updateBg({ readyTimeoutSeconds })
              }
              testId="hook-background-ready-timeout"
            />
            <SecondsTimeoutInput
              label={m.hooks_background_command_stop_timeout_label()}
              value={bg.stopTimeoutSeconds}
              defaultValue={10}
              onChange={(stopTimeoutSeconds) =>
                updateBg({ stopTimeoutSeconds })
              }
              testId="hook-background-stop-timeout"
            />
          </SimpleGrid>
          <ItemOnErrorSelector hook={hook} onChange={onChange} />
        </Stack>
      );
    },
  },
  {
    name: "Shoutrrr",
    icon: <FiRadio size={14} />,
    template: {
      actionShoutrrr: {
        template: "{{ .Summary }}",
      },
    },
    oneofKey: "actionShoutrrr",
    component: ({ hook, onChange }) => {
      const updateShoutrrr = (field: string, val: string) => {
        onChange(
          updateHookAction(hook, {
            actionShoutrrr: { ...hook.actionShoutrrr, [field]: val },
          }),
        );
      };
      return (
        <Stack gap={3}>
          <Field label={m.hooks_field_service_url()}>
            <Input
              placeholder={m.hooks_form_list_service_url({
                service: "Shoutrrr",
              })}
              value={hook.actionShoutrrr?.shoutrrrUrl || ""}
              onChange={(e) => updateShoutrrr("shoutrrrUrl", e.target.value)}
              size="sm"
            />
            <SecretRefHint value={hook.actionShoutrrr?.shoutrrrUrl} />
          </Field>
          <Field label={m.hooks_field_text_template()}>
            <Textarea
              fontFamily="monospace"
              value={hook.actionShoutrrr?.template || ""}
              onChange={(e) => updateShoutrrr("template", e.target.value)}
              size="sm"
            />
          </Field>
        </Stack>
      );
    },
  },
  {
    name: "Discord",
    icon: <FiMessageSquare size={14} />,
    template: {
      actionDiscord: {
        webhookUrl: "",
        template: "{{ .Summary }}",
      },
    },
    oneofKey: "actionDiscord",
    component: ({ hook, onChange }) => {
      const updateDiscord = (field: string, val: string) => {
        onChange(
          updateHookAction(hook, {
            actionDiscord: { ...hook.actionDiscord, [field]: val },
          }),
        );
      };
      return (
        <Stack gap={3}>
          <Field label={m.hooks_field_webhook_url()}>
            <Input
              placeholder={m.hooks_form_list_webhook_url({
                service: "Discord",
              })}
              value={hook.actionDiscord?.webhookUrl || ""}
              onChange={(e) => updateDiscord("webhookUrl", e.target.value)}
              size="sm"
            />
            <SecretRefHint value={hook.actionDiscord?.webhookUrl} />
          </Field>
          <Field label={m.hooks_field_text_template()}>
            <Textarea
              fontFamily="monospace"
              value={hook.actionDiscord?.template || ""}
              onChange={(e) => updateDiscord("template", e.target.value)}
              size="sm"
            />
          </Field>
        </Stack>
      );
    },
  },
  {
    name: "Gotify",
    icon: <FiBell size={14} />,
    template: {
      actionGotify: {
        baseUrl: "",
        token: "",
        template: "{{ .Summary }}",
        titleTemplate: "Backrest {{ .EventLabel }} in plan {{ .Plan.Id }}",
        priority: 4,
      },
    },
    oneofKey: "actionGotify",
    component: ({ hook, onChange }) => {
      const updateGotify = (field: string, val: any) => {
        onChange(
          updateHookAction(hook, {
            actionGotify: { ...hook.actionGotify, [field]: val },
          }),
        );
      };
      return (
        <Stack gap={3}>
          <Field label={m.hooks_field_base_url()}>
            <Input
              placeholder={m.hooks_form_list_service_base_url({
                service: "Gotify",
              })}
              value={hook.actionGotify?.baseUrl || ""}
              onChange={(e) => updateGotify("baseUrl", e.target.value)}
              size="sm"
            />
          </Field>
          <Field label={m.hooks_field_token()}>
            <Input
              placeholder={m.hooks_form_list_service_token({
                service: "Gotify",
              })}
              value={hook.actionGotify?.token || ""}
              onChange={(e) => updateGotify("token", e.target.value)}
              size="sm"
            />
            <SecretRefHint value={hook.actionGotify?.token} />
          </Field>
          <Field label={m.hooks_field_title_template()}>
            <Input
              placeholder={m.hooks_form_list_title_template()}
              value={hook.actionGotify?.titleTemplate || ""}
              onChange={(e) => updateGotify("titleTemplate", e.target.value)}
              size="sm"
            />
          </Field>
          <Field label={m.hooks_field_text_template()}>
            <Textarea
              fontFamily="monospace"
              value={hook.actionGotify?.template || ""}
              onChange={(e) => updateGotify("template", e.target.value)}
              size="sm"
            />
          </Field>
          <Field label={m.hooks_field_priority()}>
            <EnumSelector
              options={[
                {
                  label: "0 - " + m.hooks_form_list_no_notification(),
                  value: "0",
                },
                {
                  label:
                    "1 - " + m.hooks_form_list_icon_in_notification_bar(),
                  value: "1",
                },
                {
                  label:
                    "4 - " +
                    m.hooks_form_list_icon_in_notification_bar_sound(),
                  value: "4",
                },
                {
                  label:
                    "8 - " +
                    m.hooks_form_list_icon_in_notification_bar_sound_vibration(),
                  value: "8",
                },
              ]}
              value={String(hook.actionGotify?.priority ?? 4)}
              onChange={(val) =>
                updateGotify("priority", parseInt(val as string))
              }
              placeholder={m.hooks_form_list_priority()}
              size="sm"
            />
          </Field>
        </Stack>
      );
    },
  },
  {
    name: "Slack",
    icon: <FiHash size={14} />,
    template: {
      actionSlack: {
        webhookUrl: "",
        template: "{{ .Summary }}",
      },
    },
    oneofKey: "actionSlack",
    component: ({ hook, onChange }) => {
      const updateSlack = (field: string, val: string) => {
        onChange(
          updateHookAction(hook, {
            actionSlack: { ...hook.actionSlack, [field]: val },
          }),
        );
      };
      return (
        <Stack gap={3}>
          <Field label={m.hooks_field_webhook_url()}>
            <Input
              placeholder={m.hooks_form_list_service_url({ service: "Slack" })}
              value={hook.actionSlack?.webhookUrl || ""}
              onChange={(e) => updateSlack("webhookUrl", e.target.value)}
              size="sm"
            />
            <SecretRefHint value={hook.actionSlack?.webhookUrl} />
          </Field>
          <Field label={m.hooks_field_text_template()}>
            <Textarea
              fontFamily="monospace"
              value={hook.actionSlack?.template || ""}
              onChange={(e) => updateSlack("template", e.target.value)}
              size="sm"
            />
          </Field>
        </Stack>
      );
    },
  },
  {
    name: "Healthchecks",
    icon: <FiActivity size={14} />,
    template: {
      actionHealthchecks: {
        webhookUrl: "",
        template: "{{ .Summary }}",
      },
    },
    oneofKey: "actionHealthchecks",
    component: ({ hook, onChange }) => {
      const updateHealthchecks = (field: string, val: string) => {
        onChange(
          updateHookAction(hook, {
            actionHealthchecks: { ...hook.actionHealthchecks, [field]: val },
          }),
        );
      };
      return (
        <Stack gap={3}>
          <Field label={m.hooks_field_ping_url()}>
            <Input
              placeholder={m.hooks_form_list_ping_url({ service: "Ping" })}
              value={hook.actionHealthchecks?.webhookUrl || ""}
              onChange={(e) => updateHealthchecks("webhookUrl", e.target.value)}
              size="sm"
            />
            <SecretRefHint value={hook.actionHealthchecks?.webhookUrl} />
          </Field>
          <Field label={m.hooks_field_text_template()}>
            <Textarea
              fontFamily="monospace"
              value={hook.actionHealthchecks?.template || ""}
              onChange={(e) => updateHealthchecks("template", e.target.value)}
              size="sm"
            />
          </Field>
        </Stack>
      );
    },
  },
  {
    name: "Telegram",
    icon: <FiSend size={14} />,
    template: {
      actionTelegram: {
        botToken: "",
        chatId: "",
        template: "{{ .Summary }}",
      },
    },
    oneofKey: "actionTelegram",
    component: ({ hook, onChange }) => {
      const updateTelegram = (field: string, val: string) => {
        onChange(
          updateHookAction(hook, {
            actionTelegram: { ...hook.actionTelegram, [field]: val },
          }),
        );
      };
      return (
        <Stack gap={3}>
          <Field label={m.hooks_field_bot_token()}>
            <Input
              placeholder={m.hooks_form_list_service_token({ service: "Bot" })}
              value={hook.actionTelegram?.botToken || ""}
              onChange={(e) => updateTelegram("botToken", e.target.value)}
              size="sm"
            />
            <SecretRefHint value={hook.actionTelegram?.botToken} />
          </Field>
          <Field label={m.hooks_field_chat_id()}>
            <Input
              placeholder={m.hooks_form_list_chat_id()}
              value={hook.actionTelegram?.chatId || ""}
              onChange={(e) => updateTelegram("chatId", e.target.value)}
              size="sm"
            />
          </Field>
          <Field label={m.hooks_field_text_template()}>
            <Textarea
              fontFamily="monospace"
              value={hook.actionTelegram?.template || ""}
              onChange={(e) => updateTelegram("template", e.target.value)}
              size="sm"
            />
          </Field>
        </Stack>
      );
    },
  },
  {
    name: m.hooks_docker_lifecycle_label(),
    icon: <FiBox size={14} />,
    template: {
      actionDockerLifecycle: {
        mode: "MODE_STOP_AND_RESTART",
        containers: [],
        stopTimeoutSeconds: 10,
        onlyRestoreAffected: true,
      },
      onError: "ON_ERROR_FATAL",
    },
    oneofKey: "actionDockerLifecycle",
    component: ({ hook, onChange }) => (
      <DockerLifecycleHookBuilder hook={hook} onChange={onChange} />
    ),
  },
  {
    name: m.hooks_docker_label(),
    icon: <FiBox size={14} />,
    hiddenFromAddMenu: true,
    template: {
      actionDocker: {
        action: "ACTION_STOP",
        containers: [],
        stopTimeoutSeconds: 10,
      },
    },
    oneofKey: "actionDocker",
    component: ({ hook, onChange }) => (
      <DockerHookBuilder hook={hook} onChange={onChange} />
    ),
  },
];

const findHookType = (field: HookFields): HookTypeDef | undefined => {
  if (!field) return undefined;
  return getHookTypes().find((hookType) => field[hookType.oneofKey] != null);
};

const HookBuilder = ({
  hookType,
  hook,
  isCommandPaired,
  onChange,
}: {
  hookType: HookTypeDef | undefined;
  hook: HookFields;
  isCommandPaired?: boolean;
  onChange: (h: HookFields) => void;
}) => {
  if (!hook || !hookType) {
    return <Text>{m.hooks_form_list_unknown_hook_type()}</Text>;
  }
  return hookType.component({ hook, isCommandPaired, onChange });
};

const ItemOnErrorSelector = ({
  hook,
  onChange,
}: {
  hook: HookFields;
  onChange: (h: HookFields) => void;
}) => {
  return (
    <Flex align="end" gap={1.5} width="full">
      <Box flex={1}>
        <Field label={m.hooks_field_on_error()}>
          <EnumSelector
            options={getOnErrorOptions()}
            value={hook.onError || ""}
            onChange={(val) =>
              onChange(updateHookAction(hook, { onError: val as string }))
            }
            placeholder={m.repo_hooks_command_error_tooltip()}
            size="sm"
          />
        </Field>
      </Box>
      <Tooltip
        content={
          <Box>
            <Text fontWeight="bold">
              {m.repo_hooks_command_error_info_what()}
            </Text>
            <Text fontSize="xs">
              {m.repo_hooks_command_error_info_only()}
            </Text>
            <Stack gap={1} mt={1} fontSize="xs">
              <Text>• {m.repo_hooks_command_error_info_ignore()}</Text>
              <Text>• {m.repo_hooks_command_error_info_fatal()}</Text>
              <Text>• {m.repo_hooks_command_error_info_cancel()}</Text>
            </Stack>
          </Box>
        }
      >
        <IconButton aria-label="info" size="sm" variant="ghost">
          <FiInfo />
        </IconButton>
      </Tooltip>
    </Flex>
  );
};
