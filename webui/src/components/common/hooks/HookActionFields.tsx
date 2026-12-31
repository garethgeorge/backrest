import React, { useEffect, useRef, useState } from "react";
import {
  Box,
  Flex,
  IconButton,
  Input,
  SimpleGrid,
  Stack,
  Text,
} from "@chakra-ui/react";
import {
  FiActivity,
  FiBell,
  FiBox,
  FiHash,
  FiInfo,
  FiLayers,
  FiMessageSquare,
  FiRadio,
  FiSend,
  FiTerminal,
} from "react-icons/fi";
import {
  Hook_DockerLifecycle_ModeSchema,
  Hook_OnErrorSchema,
} from "../../../../gen/ts/v1/config_pb";
import { hasUnclosedGoTemplate } from "../../../lib/highlightGrammars";
import { parseSecretRefs } from "../../../lib/secrets";
import * as m from "../../../paraglide/messages";
import { Checkbox } from "../../ui/checkbox";
import { Field } from "../../ui/field";
import { Tooltip } from "../../ui/tooltip";
import { EnumSelector, type EnumOption } from "../EnumSelector";
import { HighlightedInput, HighlightedTextarea } from "../HighlightedField";
import { SecretRefHint } from "../SecretRefHint";
import {
  appendFirstSecretRef,
  DEFAULT_NOTIFICATION_TEMPLATE,
  firstMeaningfulLine,
  formatUrlPreview,
  isNonDefaultTimeout,
} from "./hookSummary";
import type {
  BackgroundCommandHookFields,
  CommandHookFields,
  DockerLifecycleHookFields,
  HookFields,
  HookTypeDef,
} from "./types";

const DEFAULT_GOTIFY_TITLE = "Backrest {{ .EventLabel }} in plan {{ .Plan.Id }}";
const DEFAULT_BG_READY_TIMEOUT = 30;
const DEFAULT_STOP_TIMEOUT = 10;

const DEFAULT_BACKGROUND_COMMAND_SCRIPT = [
  "#!/bin/sh",
  "# Start your background helper (e.g. proxy, rclone serve, mount)",
  "tail -f /dev/null &",
  "child=$!",
  'trap \'kill "$child" 2>/dev/null; wait "$child" 2>/dev/null; exit 0\' TERM INT',
  "",
  "# Signal readiness once setup is complete",
  'echo ready >&"$BACKREST_READY_FD"',
  'wait "$child"',
].join("\n");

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

const formatDockerModeShort = (mode?: string): string => {
  switch (mode) {
    case "MODE_PAUSE_AND_UNPAUSE":
      return m.hooks_preview_docker_pause_unpause();
    case "MODE_START_AND_STOP":
      return m.hooks_preview_docker_start_stop();
    default:
      return m.hooks_preview_docker_stop_restart();
  }
};

const ItemOnErrorSelector = ({
  hook,
  onChange,
}: {
  hook: HookFields;
  onChange: (h: HookFields) => void;
}) => (
  <Flex align="end" gap={1.5} width="full">
    <Box flex={1}>
      <Field label={m.hooks_field_on_error()}>
        <EnumSelector
          options={getOnErrorOptions()}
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
          <Text fontSize="xs">{m.repo_hooks_command_error_info_only()}</Text>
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
  const lastEmittedRef = useRef(joined);

  useEffect(() => {
    if (joined !== lastEmittedRef.current) {
      lastEmittedRef.current = joined;
      setDraft(joined);
    }
  }, [joined]);

  return (
    <Field label={m.hooks_docker_containers_label()}>
      <Input
        placeholder={m.hooks_docker_containers_placeholder()}
        value={draft}
        onChange={(e) => {
          const raw = e.target.value;
          setDraft(raw);
          const parsed = raw
            .split(/[,\n]/)
            .map((s) => s.trim())
            .filter(Boolean);
          lastEmittedRef.current = parsed.join(", ");
          onChange(parsed);
        }}
        size="sm"
        data-testid={testId}
      />
    </Field>
  );
};

const NotificationTemplateField = ({
  value,
  onChange,
}: {
  value?: string;
  onChange: (val: string) => void;
}) => {
  const invalid = hasUnclosedGoTemplate(value);
  return (
    <Field
      label={m.hooks_field_text_template()}
      invalid={invalid}
      errorText={invalid ? m.hooks_options_template_unclosed() : undefined}
    >
      <HighlightedTextarea
        highlight="go-template"
        value={value || ""}
        onValueChange={onChange}
        size="sm"
        minRows={2}
        maxRows={10}
      />
    </Field>
  );
};

const makeUrlNotificationHook = ({
  oneofKey,
  name,
  icon,
  urlField,
  label,
  placeholder,
  emptyUrl,
  stripUserInfo,
}: {
  oneofKey: "actionShoutrrr" | "actionDiscord" | "actionSlack" | "actionHealthchecks";
  name: () => string;
  icon: React.ReactNode;
  urlField: string;
  label: () => string;
  placeholder: () => string;
  emptyUrl?: boolean;
  stripUserInfo?: boolean;
}): HookTypeDef => {
  const initialAction = emptyUrl
    ? { [urlField]: "", template: DEFAULT_NOTIFICATION_TEMPLATE }
    : { template: DEFAULT_NOTIFICATION_TEMPLATE };
  return {
    oneofKey,
    name,
    icon,
    template: { [oneofKey]: initialAction } as HookFields,
    secretFields: [urlField],
    templateFields: ["template"],
    preview: (hook) =>
      formatUrlPreview((hook[oneofKey] as Record<string, string | undefined>)?.[urlField], {
        stripUserInfo,
      }),
    render: ({ hook, onChange }) => {
      const action = (hook[oneofKey] ?? {}) as Record<string, string | undefined>;
      const update = (field: string, val: string) =>
        onChange({ ...hook, [oneofKey]: { ...action, [field]: val } });
      const urlValue = action[urlField] || "";
      return {
        primary: (
          <Field label={label()}>
            <HighlightedInput
              highlight="uri"
              highlightSecrets
              placeholder={placeholder()}
              value={urlValue}
              onValueChange={(val) => update(urlField, val)}
              size="sm"
            />
            <SecretRefHint value={urlValue} />
          </Field>
        ),
        options: (
          <NotificationTemplateField
            value={action.template}
            onChange={(val) => update("template", val)}
          />
        ),
      };
    },
  };
};

export const HOOK_TYPES: readonly HookTypeDef[] = [
  {
    oneofKey: "actionCommand",
    name: () => m.repo_hooks_command_label(),
    icon: <FiTerminal size={14} />,
    template: {
      actionCommand: {
        command: "echo {{ .ShellEscape .Summary }}",
      },
    },
    hasOnErrorOption: true,
    onExitBracketMode: (hook) => {
      if (hook.actionCommand?.exitCommand === undefined) return hook;
      const nextCmd = { ...hook.actionCommand };
      delete nextCmd.exitCommand;
      return { ...hook, actionCommand: nextCmd };
    },
    preview: (hook, { isBracket }) => {
      const cmd = hook.actionCommand ?? {};
      const enter = firstMeaningfulLine(cmd.command);
      if (!isBracket) {
        return enter
          ? { text: enter, mono: true, isEmpty: false }
          : { text: m.hooks_preview_no_script(), mono: false, isEmpty: true };
      }
      const exit = firstMeaningfulLine(cmd.exitCommand);
      if (enter && exit) {
        return { text: `${enter} ⇄ ${exit}`, mono: true, isEmpty: false };
      }
      if (enter) return { text: enter, mono: true, isEmpty: false };
      if (exit) return { text: `⇄ ${exit}`, mono: true, isEmpty: false };
      return { text: m.hooks_preview_no_script(), mono: false, isEmpty: true };
    },
    render: ({ hook, isBracket, onChange }) => {
      const cmd = hook.actionCommand ?? {};
      const updateCommand = (patch: Partial<CommandHookFields>) => {
        onChange({ ...hook, actionCommand: { ...cmd, ...patch } });
      };
      return {
        primary: (
          <Stack gap={3}>
            <Field
              label={
                isBracket ? m.hooks_command_enter_label() : m.hooks_field_script()
              }
            >
              <HighlightedTextarea
                highlight="bash-template"
                value={cmd.command || ""}
                onValueChange={(command) => updateCommand({ command })}
                size="sm"
                data-testid="hook-command"
              />
            </Field>
            {isBracket && (
              <Field label={m.hooks_command_exit_label()}>
                <HighlightedTextarea
                  highlight="bash-template"
                  value={cmd.exitCommand || ""}
                  onValueChange={(exitCommand) => updateCommand({ exitCommand })}
                  size="sm"
                  data-testid="hook-command-exit"
                />
              </Field>
            )}
          </Stack>
        ),
        options: <ItemOnErrorSelector hook={hook} onChange={onChange} />,
      };
    },
  },
  {
    oneofKey: "actionBackgroundCommand",
    name: () => m.hooks_background_command_label(),
    icon: <FiLayers size={14} />,
    template: {
      actionBackgroundCommand: {
        command: DEFAULT_BACKGROUND_COMMAND_SCRIPT,
        readyTimeoutSeconds: DEFAULT_BG_READY_TIMEOUT,
        stopTimeoutSeconds: DEFAULT_STOP_TIMEOUT,
      },
    },
    hasOnErrorOption: true,
    preview: (hook) => {
      const line = firstMeaningfulLine(hook.actionBackgroundCommand?.command);
      return line
        ? { text: line, mono: true, isEmpty: false }
        : { text: m.hooks_preview_no_script(), mono: false, isEmpty: true };
    },
    optionsError: (hook) => {
      const bg = hook.actionBackgroundCommand;
      return (
        (bg?.readyTimeoutSeconds !== undefined && bg.readyTimeoutSeconds < 0) ||
        (bg?.stopTimeoutSeconds !== undefined && bg.stopTimeoutSeconds < 0)
      );
    },
    optionsSummary: (hook) => {
      const bg = hook.actionBackgroundCommand;
      const chips: string[] = [];
      if (isNonDefaultTimeout(bg?.readyTimeoutSeconds, DEFAULT_BG_READY_TIMEOUT)) {
        chips.push(
          m.hooks_options_ready_timeout({
            seconds: String(bg!.readyTimeoutSeconds),
          }),
        );
      }
      if (isNonDefaultTimeout(bg?.stopTimeoutSeconds, DEFAULT_STOP_TIMEOUT)) {
        chips.push(
          m.hooks_options_stop_timeout({
            seconds: String(bg!.stopTimeoutSeconds),
          }),
        );
      }
      return chips;
    },
    render: ({ hook, onChange }) => {
      const bg = hook.actionBackgroundCommand ?? {};
      const updateBg = (patch: Partial<BackgroundCommandHookFields>) => {
        onChange({ ...hook, actionBackgroundCommand: { ...bg, ...patch } });
      };
      return {
        primary: (
          <Stack gap={3} data-testid="hook-background-command-fields">
            <Text fontSize="xs" color="fg.muted">
              {m.hooks_background_command_hint()}
            </Text>
            <Field label={m.hooks_field_script()}>
              <HighlightedTextarea
                highlight="bash-template"
                value={bg.command || ""}
                onValueChange={(command) => updateBg({ command })}
                size="sm"
                data-testid="hook-background-command"
              />
            </Field>
          </Stack>
        ),
        options: (
          <>
            <SimpleGrid columns={{ base: 1, sm: 2 }} gap={3}>
              <SecondsTimeoutInput
                label={m.hooks_background_command_ready_timeout_label()}
                value={bg.readyTimeoutSeconds}
                defaultValue={DEFAULT_BG_READY_TIMEOUT}
                onChange={(readyTimeoutSeconds) =>
                  updateBg({ readyTimeoutSeconds })
                }
                testId="hook-background-ready-timeout"
              />
              <SecondsTimeoutInput
                label={m.hooks_background_command_stop_timeout_label()}
                value={bg.stopTimeoutSeconds}
                defaultValue={DEFAULT_STOP_TIMEOUT}
                onChange={(stopTimeoutSeconds) =>
                  updateBg({ stopTimeoutSeconds })
                }
                testId="hook-background-stop-timeout"
              />
            </SimpleGrid>
            <ItemOnErrorSelector hook={hook} onChange={onChange} />
          </>
        ),
      };
    },
  },
  makeUrlNotificationHook({
    oneofKey: "actionShoutrrr",
    name: () => "Shoutrrr",
    icon: <FiRadio size={14} />,
    urlField: "shoutrrrUrl",
    label: () => m.hooks_field_service_url(),
    placeholder: () => m.hooks_form_list_service_url({ service: "Shoutrrr" }),
    stripUserInfo: true,
  }),
  makeUrlNotificationHook({
    oneofKey: "actionDiscord",
    name: () => "Discord",
    icon: <FiMessageSquare size={14} />,
    urlField: "webhookUrl",
    label: () => m.hooks_field_webhook_url(),
    placeholder: () => m.hooks_form_list_webhook_url({ service: "Discord" }),
    emptyUrl: true,
  }),
  {
    oneofKey: "actionGotify",
    name: () => "Gotify",
    icon: <FiBell size={14} />,
    template: {
      actionGotify: {
        baseUrl: "",
        token: "",
        template: DEFAULT_NOTIFICATION_TEMPLATE,
        titleTemplate: DEFAULT_GOTIFY_TITLE,
        priority: 4,
      },
    },
    secretFields: ["token"],
    templateFields: ["template", "titleTemplate"],
    preview: (hook) =>
      formatUrlPreview(hook.actionGotify?.baseUrl, {
        includePath: true,
        secretValue: hook.actionGotify?.token ?? "",
      }),
    optionsSummary: (hook) => {
      const chips: string[] = [];
      const priority = hook.actionGotify?.priority;
      if (priority !== undefined && priority !== 4) {
        chips.push(m.hooks_options_priority({ priority: String(priority) }));
      }
      const title = (hook.actionGotify?.titleTemplate ?? "").trim();
      if (title !== "" && title !== DEFAULT_GOTIFY_TITLE) {
        chips.push(m.hooks_options_custom_title());
      }
      return chips;
    },
    render: ({ hook, onChange }) => {
      const updateGotify = (field: string, val: any) => {
        onChange({
          ...hook,
          actionGotify: { ...hook.actionGotify, [field]: val },
        });
      };
      const titleInvalid = hasUnclosedGoTemplate(
        hook.actionGotify?.titleTemplate,
      );
      return {
        primary: (
          <Stack gap={3}>
            <Field label={m.hooks_field_base_url()}>
              <HighlightedInput
                highlight="uri"
                placeholder={m.hooks_form_list_service_base_url({
                  service: "Gotify",
                })}
                value={hook.actionGotify?.baseUrl || ""}
                onValueChange={(val) => updateGotify("baseUrl", val)}
                size="sm"
              />
            </Field>
            <Field label={m.hooks_field_token()}>
              <HighlightedInput
                highlight="secret-ref"
                placeholder={m.hooks_form_list_service_token({
                  service: "Gotify",
                })}
                value={hook.actionGotify?.token || ""}
                onValueChange={(val) => updateGotify("token", val)}
                size="sm"
              />
              <SecretRefHint value={hook.actionGotify?.token} />
            </Field>
          </Stack>
        ),
        options: (
          <>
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
                  updateGotify("priority", parseInt(val as string, 10))
                }
                placeholder={m.hooks_form_list_priority()}
                size="sm"
              />
            </Field>
            <Field
              label={m.hooks_field_title_template()}
              invalid={titleInvalid}
              errorText={
                titleInvalid ? m.hooks_options_template_unclosed() : undefined
              }
            >
              <HighlightedInput
                highlight="go-template"
                placeholder={m.hooks_form_list_title_template()}
                value={hook.actionGotify?.titleTemplate || ""}
                onValueChange={(val) => updateGotify("titleTemplate", val)}
                size="sm"
              />
            </Field>
            <NotificationTemplateField
              value={hook.actionGotify?.template}
              onChange={(val) => updateGotify("template", val)}
            />
          </>
        ),
      };
    },
  },
  makeUrlNotificationHook({
    oneofKey: "actionSlack",
    name: () => "Slack",
    icon: <FiHash size={14} />,
    urlField: "webhookUrl",
    label: () => m.hooks_field_webhook_url(),
    placeholder: () => m.hooks_form_list_service_url({ service: "Slack" }),
    emptyUrl: true,
  }),
  makeUrlNotificationHook({
    oneofKey: "actionHealthchecks",
    name: () => "Healthchecks",
    icon: <FiActivity size={14} />,
    urlField: "webhookUrl",
    label: () => m.hooks_field_ping_url(),
    placeholder: () => m.hooks_form_list_ping_url({ service: "Ping" }),
    emptyUrl: true,
  }),
  {
    oneofKey: "actionTelegram",
    name: () => "Telegram",
    icon: <FiSend size={14} />,
    template: {
      actionTelegram: {
        botToken: "",
        chatId: "",
        template: DEFAULT_NOTIFICATION_TEMPLATE,
      },
    },
    secretFields: ["botToken"],
    templateFields: ["template"],
    preview: (hook) => {
      const chatId = (hook.actionTelegram?.chatId ?? "").trim();
      const botToken = hook.actionTelegram?.botToken;
      const parsed = parseSecretRefs(botToken);
      if (chatId) {
        return {
          text: appendFirstSecretRef(
            m.hooks_preview_telegram_chat({ chatId }),
            parsed,
          ),
          mono: true,
          isEmpty: false,
        };
      }
      const refOnly = appendFirstSecretRef("", parsed);
      if (refOnly) {
        return { text: refOnly, mono: true, isEmpty: false };
      }
      if ((botToken ?? "").trim()) {
        return {
          text: m.hooks_preview_telegram_no_chat(),
          mono: false,
          isEmpty: false,
        };
      }
      return {
        text: m.hooks_preview_not_configured(),
        mono: false,
        isEmpty: true,
      };
    },
    render: ({ hook, onChange }) => {
      const updateTelegram = (field: string, val: string) => {
        onChange({
          ...hook,
          actionTelegram: { ...hook.actionTelegram, [field]: val },
        });
      };
      return {
        primary: (
          <Stack gap={3}>
            <Field label={m.hooks_field_bot_token()}>
              <HighlightedInput
                highlight="secret-ref"
                placeholder={m.hooks_form_list_service_token({ service: "Bot" })}
                value={hook.actionTelegram?.botToken || ""}
                onValueChange={(val) => updateTelegram("botToken", val)}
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
          </Stack>
        ),
        options: (
          <NotificationTemplateField
            value={hook.actionTelegram?.template}
            onChange={(val) => updateTelegram("template", val)}
          />
        ),
      };
    },
  },
  {
    oneofKey: "actionDockerLifecycle",
    name: () => m.hooks_docker_lifecycle_label(),
    icon: <FiBox size={14} />,
    template: {
      actionDockerLifecycle: {
        mode: "MODE_STOP_AND_RESTART",
        containers: [],
        stopTimeoutSeconds: DEFAULT_STOP_TIMEOUT,
        onlyRestoreAffected: true,
      },
      onError: "ON_ERROR_FATAL",
    },
    hasOnErrorOption: true,
    preview: (hook, { context }) => {
      const d = hook.actionDockerLifecycle ?? {};
      const modeShort = formatDockerModeShort(d.mode);
      const containers = d.containers ?? [];
      let target: string;
      if (containers.length > 0) {
        const shown = containers.slice(0, 3).join(", ");
        target =
          containers.length > 3 ? `${shown} +${containers.length - 3}` : shown;
      } else if (context === "plan") {
        target = m.hooks_preview_all_plan_containers();
      } else {
        target = m.hooks_preview_no_containers();
      }
      return { text: `${modeShort}: ${target}`, mono: false, isEmpty: false };
    },
    optionsError: (hook) => {
      const t = hook.actionDockerLifecycle?.stopTimeoutSeconds;
      return t !== undefined && t < 0;
    },
    optionsSummary: (hook) => {
      const d = hook.actionDockerLifecycle ?? {};
      const mode = d.mode || "MODE_STOP_AND_RESTART";
      const showsTimeout =
        mode === "MODE_STOP_AND_RESTART" || mode === "MODE_START_AND_STOP";
      const chips: string[] = [];
      if (
        showsTimeout &&
        isNonDefaultTimeout(d.stopTimeoutSeconds, DEFAULT_STOP_TIMEOUT)
      ) {
        chips.push(
          m.hooks_options_stop_timeout({
            seconds: String(d.stopTimeoutSeconds),
          }),
        );
      }
      if (!d.onlyRestoreAffected) {
        chips.push(m.hooks_options_restore_all());
      }
      return chips;
    },
    render: ({ hook, onChange }) => {
      const lifecycle = hook.actionDockerLifecycle ?? {};
      const updateLifecycle = (patch: Partial<DockerLifecycleHookFields>) => {
        onChange({
          ...hook,
          actionDockerLifecycle: { ...lifecycle, ...patch },
        });
      };
      const mode = lifecycle.mode || "MODE_STOP_AND_RESTART";
      const showsTimeout =
        mode === "MODE_STOP_AND_RESTART" || mode === "MODE_START_AND_STOP";
      return {
        primary: (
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
          </Stack>
        ),
        options: (
          <>
            {showsTimeout && (
              <SecondsTimeoutInput
                label={m.hooks_docker_stop_timeout_label()}
                value={lifecycle.stopTimeoutSeconds}
                defaultValue={DEFAULT_STOP_TIMEOUT}
                onChange={(stopTimeoutSeconds) =>
                  updateLifecycle({ stopTimeoutSeconds })
                }
                testId="hook-docker-lifecycle-timeout"
              />
            )}

            <Checkbox
              checked={!!lifecycle.onlyRestoreAffected}
              onCheckedChange={(details) =>
                updateLifecycle({
                  onlyRestoreAffected: details.checked === true,
                })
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
          </>
        ),
      };
    },
  },
];

export const findHookType = (field: HookFields): HookTypeDef | undefined => {
  if (!field) return undefined;
  return HOOK_TYPES.find((hookType) => field[hookType.oneofKey] != null);
};
