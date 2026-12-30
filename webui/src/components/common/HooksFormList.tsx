import React, { useEffect, useRef, useState } from "react";
import {
  HookSchema,
  Hook_ConditionSchema,
  Hook_Docker_ActionSchema,
  Hook_OnErrorSchema,
} from "../../../gen/ts/v1/config_pb";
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
  FiPlay,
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
import { backrestService } from "../../api/client";
import { canMutateConfig, useCapabilities } from "../../app/provider";
import { alerts, formatErrorAlert } from "./Alerts";
import { fromJson } from "@bufbuild/protobuf";
import * as m from "../../paraglide/messages";

export interface DockerHookFields {
  action?: string;
  containers?: string[];
  stopTimeoutSeconds?: number;
  onlyRestoreAffected?: boolean;
}

export interface HookFields {
  conditions: string[];
  onError?: string;
  actionCommand?: any;
  actionGotify?: any;
  actionDiscord?: any;
  actionWebhook?: any;
  actionSlack?: any;
  actionShoutrrr?: any;
  actionHealthchecks?: any;
  actionTelegram?: any;
  actionDocker?: DockerHookFields;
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

const hookConditionDescriptions: Record<string, string> = {
  CONDITION_SNAPSHOT_START:
    m.repo_hooks_command_runs_condition_snapshot_start(),
  CONDITION_SNAPSHOT_END: m.repo_hooks_command_runs_condition_snapshot_end(),
  CONDITION_SNAPSHOT_SUCCESS:
    m.repo_hooks_command_runs_condition_snapshot_success(),
  CONDITION_SNAPSHOT_ERROR:
    m.repo_hooks_command_runs_condition_snapshot_error(),
  CONDITION_SNAPSHOT_WARNING:
    m.repo_hooks_command_runs_condition_snapshot_warning(),
  CONDITION_SNAPSHOT_SKIPPED:
    m.repo_hooks_command_runs_condition_snapshot_skipped(),
  CONDITION_PRUNE_START: m.repo_hooks_command_runs_condition_prune_start(),
  CONDITION_PRUNE_SUCCESS: m.repo_hooks_command_runs_condition_prune_success(),
  CONDITION_PRUNE_ERROR: m.repo_hooks_command_runs_condition_prune_error(),
  CONDITION_CHECK_START: m.repo_hooks_command_runs_condition_check_start(),
  CONDITION_CHECK_SUCCESS: m.repo_hooks_command_runs_condition_check_success(),
  CONDITION_CHECK_ERROR: m.repo_hooks_command_runs_condition_check_error(),
  CONDITION_FORGET_START: m.repo_hooks_command_runs_condition_forget_start(),
  CONDITION_FORGET_SUCCESS:
    m.repo_hooks_command_runs_condition_forget_success(),
  CONDITION_FORGET_ERROR: m.repo_hooks_command_runs_condition_forget_error(),
  CONDITION_ANY_ERROR: m.repo_hooks_command_runs_condition_any_error(),
  CONDITION_UNKNOWN: m.repo_hooks_command_runs_condition_unknown(),
};

const hookConditionLabels: Record<string, string> = {
  CONDITION_ANY_ERROR: m.hook_cond_any_error(),
  CONDITION_SNAPSHOT_START: m.hook_cond_snapshot_start(),
  CONDITION_SNAPSHOT_END: m.hook_cond_snapshot_end(),
  CONDITION_SNAPSHOT_ERROR: m.hook_cond_snapshot_error(),
  CONDITION_SNAPSHOT_WARNING: m.hook_cond_snapshot_warning(),
  CONDITION_SNAPSHOT_SUCCESS: m.hook_cond_snapshot_success(),
  CONDITION_SNAPSHOT_SKIPPED: m.hook_cond_snapshot_skipped(),
  CONDITION_PRUNE_START: m.hook_cond_prune_start(),
  CONDITION_PRUNE_ERROR: m.hook_cond_prune_error(),
  CONDITION_PRUNE_SUCCESS: m.hook_cond_prune_success(),
  CONDITION_CHECK_START: m.hook_cond_check_start(),
  CONDITION_CHECK_ERROR: m.hook_cond_check_error(),
  CONDITION_CHECK_SUCCESS: m.hook_cond_check_success(),
  CONDITION_FORGET_START: m.hook_cond_forget_start(),
  CONDITION_FORGET_ERROR: m.hook_cond_forget_error(),
  CONDITION_FORGET_SUCCESS: m.hook_cond_forget_success(),
};

const hookOnErrorLabels: Record<string, string> = {
  ON_ERROR_IGNORE: m.hooks_on_error_ignore(),
  ON_ERROR_CANCEL: m.hooks_on_error_cancel(),
  ON_ERROR_FATAL: m.hooks_on_error_fatal(),
  ON_ERROR_RETRY_1MINUTE: m.hooks_on_error_retry_1m(),
  ON_ERROR_RETRY_10MINUTES: m.hooks_on_error_retry_10m(),
  ON_ERROR_RETRY_EXPONENTIAL_BACKOFF: m.hooks_on_error_retry_exp(),
};

const conditionOptions: EnumOption<string>[] = Hook_ConditionSchema.values
  .filter((v) => v.name !== "CONDITION_UNKNOWN")
  .map((v) => ({
    label: hookConditionLabels[v.name] || v.name,
    value: v.name,
    description: hookConditionDescriptions[v.name]
      ? `${v.name} · ${hookConditionDescriptions[v.name]}`
      : v.name,
  }));

const onErrorOptions: EnumOption<string>[] = Hook_OnErrorSchema.values.map(
  (v) => ({
    label: hookOnErrorLabels[v.name] || v.name,
    value: v.name,
  }),
);

const dockerActionDescriptions: Record<string, string> = {
  ACTION_STOP: m.hooks_docker_action_stop(),
  ACTION_START: m.hooks_docker_action_start(),
  ACTION_PAUSE: m.hooks_docker_action_pause(),
  ACTION_UNPAUSE: m.hooks_docker_action_unpause(),
};

const dockerActionOptions: EnumOption<string>[] =
  Hook_Docker_ActionSchema.values
    .filter((v) => v.name !== "ACTION_UNKNOWN")
    .map((v) => ({
      label: dockerActionDescriptions[v.name] ?? v.name,
      value: v.name,
    }));

const DockerHookBuilder = ({
  hook,
  onChange,
}: {
  hook: HookFields;
  onChange: (h: HookFields) => void;
}) => {
  const dockerHook = hook.actionDocker ?? {};
  const joinedContainers = (dockerHook.containers ?? []).join(", ");
  const [containersDraft, setContainersDraft] = useState(joinedContainers);
  const lastEmittedRef = useRef(joinedContainers);

  useEffect(() => {
    if (joinedContainers !== lastEmittedRef.current) {
      lastEmittedRef.current = joinedContainers;
      setContainersDraft(joinedContainers);
    }
  }, [joinedContainers]);

  const updateDocker = (patch: Partial<DockerHookFields>) => {
    onChange({
      ...hook,
      actionDocker: { ...dockerHook, ...patch },
    });
  };

  const action = dockerHook.action || "ACTION_STOP";

  return (
    <Stack gap={3} data-testid="hook-docker-fields">
      <Field label={m.hooks_docker_action_label()}>
        <Box width="full" data-testid="hook-docker-action">
          <EnumSelector
            options={dockerActionOptions}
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

      <Field label={m.hooks_docker_containers_label()}>
        <Input
          placeholder={m.hooks_docker_containers_placeholder()}
          value={containersDraft}
          onChange={(e) => {
            const raw = e.target.value;
            setContainersDraft(raw);
            const parsed = raw
              .split(/[,\n]/)
              .map((s) => s.trim())
              .filter(Boolean);
            lastEmittedRef.current = parsed.join(", ");
            updateDocker({ containers: parsed });
          }}
          size="sm"
          data-testid="hook-docker-containers"
        />
      </Field>

      {action === "ACTION_STOP" && (
        <Field label={m.hooks_docker_stop_timeout_label()}>
          <Input
            type="number"
            min={0}
            value={dockerHook.stopTimeoutSeconds ?? 10}
            onChange={(e) => {
              const parsed = parseInt(e.target.value, 10);
              updateDocker({
                stopTimeoutSeconds: Number.isNaN(parsed)
                  ? 10
                  : Math.max(0, parsed),
              });
            }}
            size="sm"
            data-testid="hook-docker-timeout"
          />
        </Field>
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

interface HooksFormListProps {
  value?: HookFields[];
  defaultValue?: HookFields[];
  onChange?: (value: HookFields[]) => void;
}

/**
 * HooksFormList is a UI component for editing a list of hooks that can apply either at the repo level or at the plan level.
 */
export const HooksFormList = ({
  value,
  defaultValue = [],
  onChange,
}: HooksFormListProps) => {
  const [hooks, setHooks] = useControllableState({
    value,
    defaultValue,
    onChange,
  });

  const addHook = (template: HookFields) => {
    setHooks([...(hooks || []), template]);
  };

  const removeHook = (index: number) => {
    const newHooks = [...(hooks || [])];
    newHooks.splice(index, 1);
    setHooks(newHooks);
  };

  const updateHook = (index: number, newHook: HookFields) => {
    const newHooks = [...(hooks || [])];
    newHooks[index] = newHook;
    setHooks(newHooks);
  };

  return (
    <Stack gap={4} width="full">
      {(hooks || []).map((hook, index) => (
        <HookItem
          key={index}
          index={index}
          hook={hook}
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
        <MenuContent zIndex={2000} minW="300px">
          <SimpleGrid columns={2} gap={1.5} p={2}>
            {hookTypes.map((type) => (
              // @ts-ignore
              <MenuItem
                key={type.name}
                value={type.oneofKey}
                onClick={(e) => {
                  e.stopPropagation();
                  addHook(JSON.parse(JSON.stringify(type.template))); // Deep clone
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

const isTestableHook = (hook: HookFields): boolean =>
  Boolean(
    hook.actionDiscord ||
      hook.actionGotify ||
      hook.actionSlack ||
      hook.actionShoutrrr ||
      hook.actionHealthchecks ||
      hook.actionTelegram,
  );

const HookItem = ({
  index,
  hook,
  onRemove,
  onChange,
}: {
  index: number;
  hook: HookFields;
  onRemove: () => void;
  onChange: (h: HookFields) => void;
}) => {
  const typeName = findHookTypeName(hook);
  const [testing, setTesting] = useState(false);
  // The server refuses TestHook when the config is read-only (external config mode)
  // and only allows testing notification hooks.
  const canTest = canMutateConfig(useCapabilities()) && isTestableHook(hook);

  const handleTest = async () => {
    if (testing) return;
    setTesting(true);
    try {
      const hookProto = fromJson(HookSchema, hook as any, { ignoreUnknownFields: true });
      await backrestService.testHook(hookProto);
      alerts.success(m.hooks_form_list_test_success());
    } catch (e: any) {
      alerts.error(formatErrorAlert(e, m.hooks_form_list_test_error()));
    } finally {
      setTesting(false);
    }
  };

  // @ts-ignore
  const handleConditionChange = (value: string | string[]) => {
    onChange({
      ...hook,
      conditions: Array.isArray(value) ? value : [value],
    });
  };

  return (
    <Card.Root size="sm" variant="outline" width="full">
      <Card.Header pb={2}>
        <Flex align="center" justify="space-between">
          <Text fontWeight="bold">
            {m.hooks_form_list_hook()} {index + 1}: {typeName}
          </Text>
          <Flex align="center" gap={1}>
            {canTest && (
              <Tooltip content={m.hooks_form_list_test_hook()}>
                <IconButton
                  size="xs"
                  variant="ghost"
                  colorPalette="blue"
                  onClick={handleTest}
                  aria-label={m.hooks_form_list_test_hook()}
                  loading={testing}
                  data-testid="hook-test"
                >
                  <FiPlay />
                </IconButton>
              </Tooltip>
            )}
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
          </Flex>
        </Flex>
      </Card.Header>
      <Card.Body gap={3}>
        <Field label={m.hooks_field_conditions()}>
          <HookConditionsTooltip>
            <Box width="full" data-testid="hook-conditions">
              <EnumSelector
                multiSelect
                options={conditionOptions}
                value={hook.conditions}
                onChange={handleConditionChange}
                placeholder={m.repo_hooks_command_runs_when()}
                size="sm"
              />
            </Box>
          </HookConditionsTooltip>
        </Field>

        <HookBuilder hook={hook} onChange={onChange} />
      </Card.Body>
    </Card.Root>
  );
};

const hookTypes: {
  name: string;
  icon: React.ReactNode;
  template: HookFields;
  oneofKey: string;
  component: ({
    hook,
    onChange,
  }: {
    hook: HookFields;
    onChange: (h: HookFields) => void;
  }) => React.ReactNode;
}[] = [
  {
    name: m.repo_hooks_command_label(),
    icon: <FiTerminal size={14} />,
    template: {
      actionCommand: {
        command: "echo {{ .ShellEscape .Summary }}",
      },
      conditions: [],
    },
    oneofKey: "actionCommand",
    component: ({ hook, onChange }) => {
      const updateCommand = (val: string) => {
        onChange({
          ...hook,
          actionCommand: { ...hook.actionCommand, command: val },
        });
      };
      return (
        <Stack gap={3}>
          <Field label={m.hooks_field_script()}>
            <Textarea
              fontFamily="monospace"
              value={hook.actionCommand?.command || ""}
              onChange={(e) => updateCommand(e.target.value)}
              size="sm"
              data-testid="hook-command"
            />
          </Field>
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
      conditions: [],
    },
    oneofKey: "actionShoutrrr",
    component: ({ hook, onChange }) => {
      const updateShoutrrr = (field: string, val: string) => {
        onChange({
          ...hook,
          actionShoutrrr: { ...hook.actionShoutrrr, [field]: val },
        });
      };
      return (
        <Stack gap={3}>
          <Field label={m.hooks_field_service_url()}>
            <Input
              placeholder={m.hooks_form_list_service_url({ service: "Shoutrrr" })}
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
      conditions: [],
    },
    oneofKey: "actionDiscord",
    component: ({ hook, onChange }) => {
      const updateDiscord = (field: string, val: string) => {
        onChange({
          ...hook,
          actionDiscord: { ...hook.actionDiscord, [field]: val },
        });
      };
      return (
        <Stack gap={3}>
          <Field label={m.hooks_field_webhook_url()}>
            <Input
              placeholder={m.hooks_form_list_webhook_url({ service: "Discord" })}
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
        titleTemplate:
          "Backrest {{ .EventName .Event }} in plan {{ .Plan.Id }}",
        priority: 4,
      },
      conditions: [],
    },
    oneofKey: "actionGotify",
    component: ({ hook, onChange }) => {
      const updateGotify = (field: string, val: any) => {
        onChange({
          ...hook,
          actionGotify: { ...hook.actionGotify, [field]: val },
        });
      };
      return (
        <Stack gap={3}>
          <Field label={m.hooks_field_base_url()}>
            <Input
              placeholder={m.hooks_form_list_service_base_url({ service: "Gotify" })}
              value={hook.actionGotify?.baseUrl || ""}
              onChange={(e) => updateGotify("baseUrl", e.target.value)}
              size="sm"
            />
          </Field>
          <Field label={m.hooks_field_token()}>
            <Input
              placeholder={m.hooks_form_list_service_token({ service: "Gotify" })}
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
                { label: "0 - " + m.hooks_form_list_no_notification(), value: "0" },
                { label: "1 - " + m.hooks_form_list_icon_in_notification_bar(), value: "1" },
                { label: "4 - " + m.hooks_form_list_icon_in_notification_bar_sound(), value: "4" },
                {
                  label: "8 - " + m.hooks_form_list_icon_in_notification_bar_sound_vibration(),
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
      conditions: [],
    },
    oneofKey: "actionSlack",
    component: ({ hook, onChange }) => {
      const updateSlack = (field: string, val: string) => {
        onChange({
          ...hook,
          actionSlack: { ...hook.actionSlack, [field]: val },
        });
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
      conditions: [],
    },
    oneofKey: "actionHealthchecks",
    component: ({ hook, onChange }) => {
      const updateHealthchecks = (field: string, val: string) => {
        onChange({
          ...hook,
          actionHealthchecks: { ...hook.actionHealthchecks, [field]: val },
        });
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
      conditions: [],
    },
    oneofKey: "actionTelegram",
    component: ({ hook, onChange }) => {
      const updateTelegram = (field: string, val: string) => {
        onChange({
          ...hook,
          actionTelegram: { ...hook.actionTelegram, [field]: val },
        });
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
    name: m.hooks_docker_label(),
    icon: <FiBox size={14} />,
    template: {
      actionDocker: {
        action: "ACTION_STOP",
        containers: [],
        stopTimeoutSeconds: 10,
      },
      conditions: [],
    },
    oneofKey: "actionDocker",
    component: ({ hook, onChange }) => (
      <DockerHookBuilder hook={hook} onChange={onChange} />
    ),
  },
];

const findHookTypeName = (field: HookFields): string => {
  if (!field) {
    return "Unknown";
  }
  for (const hookType of hookTypes) {
    if (field[hookType.oneofKey as keyof HookFields] != null) {
      return hookType.name;
    }
  }
  return "Unknown";
};

const HookBuilder = ({
  hook,
  onChange,
}: {
  hook: HookFields;
  onChange: (h: HookFields) => void;
}) => {
  if (!hook) {
    return <Text>{m.hooks_form_list_unknown_hook_type()}</Text>;
  }

  for (const hookType of hookTypes) {
    if (hook[hookType.oneofKey as keyof HookFields] != null) {
      return hookType.component({ hook, onChange });
    }
  }

  return <Text>{m.hooks_form_list_unknown_hook_type()}</Text>;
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
            options={onErrorOptions}
            value={hook.onError || ""}
            onChange={(val) => onChange({ ...hook, onError: val as string })}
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

const HookConditionsTooltip = ({ children }: { children: React.ReactNode }) => {
  return (
    <Tooltip
      content={
        <Box>
          <Text fontWeight="bold">
            {m.repo_hooks_command_runs_info_available()}
          </Text>
          <Stack gap={0} fontSize="xs">
            <Text>• {m.repo_hooks_command_runs_info_any_error()}</Text>
            <Text>• {m.repo_hooks_command_runs_info_start()}</Text>
            <Text>• {m.repo_hooks_command_runs_info_end()}</Text>
            <Text>• {m.repo_hooks_command_runs_info_success()}</Text>
            <Text>• {m.repo_hooks_command_runs_info_error()}</Text>
            <Text>• {m.repo_hooks_command_runs_info_warning()}</Text>
            <Text>• {m.repo_hooks_command_runs_info_prune_start()}</Text>
            <Text>• {m.repo_hooks_command_runs_info_docs()}</Text>
          </Stack>
        </Box>
      }
    >
      {children}
    </Tooltip>
  );
};
