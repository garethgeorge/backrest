import React, { useEffect, useRef, useState } from "react";
import {
  Box,
  Flex,
  IconButton,
  Input,
  SimpleGrid,
  Stack,
  Text,
  Textarea,
} from "@chakra-ui/react";
import { FiInfo } from "react-icons/fi";
import {
  Hook_DockerLifecycle_ModeSchema,
  Hook_OnErrorSchema,
} from "../../../../gen/ts/v1/config_pb";
import type {
  BackgroundCommandHookFields,
  CommandHookFields,
  DockerLifecycleHookFields,
  EffectiveTriggerMode,
  GotifyHookFields,
  HookFields,
  TelegramHookFields,
} from "../../../lib/hookSpec";
import * as m from "../../../paraglide/messages";
import { Checkbox } from "../../ui/checkbox";
import { Field } from "../../ui/field";
import { Tooltip } from "../../ui/tooltip";
import { EnumSelector, type EnumOption } from "../EnumSelector";
import { SecretRefHint } from "../SecretRefHint";

export interface HookEditorProps {
  hook: HookFields;
  triggerMode: EffectiveTriggerMode;
  onChange: (h: HookFields) => void;
}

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

export const ItemOnErrorSelector = ({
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

export const CommandHookEditor: React.FC<HookEditorProps> = ({
  hook,
  triggerMode,
  onChange,
}) => {
  const cmd = hook.actionCommand ?? {};
  const isPaired = triggerMode === "bracket";
  const update = (patch: Partial<CommandHookFields>) =>
    onChange({ ...hook, actionCommand: { ...cmd, ...patch } });

  return (
    <Stack gap={3}>
      <Field
        label={
          isPaired ? m.hooks_command_enter_label() : m.hooks_field_script()
        }
      >
        <Textarea
          fontFamily="monospace"
          value={cmd.command || ""}
          onChange={(e) => update({ command: e.target.value })}
          size="sm"
          data-testid="hook-command"
        />
      </Field>
      {isPaired && (
        <Field label={m.hooks_command_exit_label()}>
          <Textarea
            fontFamily="monospace"
            value={cmd.exitCommand || ""}
            onChange={(e) => update({ exitCommand: e.target.value })}
            size="sm"
            data-testid="hook-command-exit"
          />
        </Field>
      )}
    </Stack>
  );
};

export const BackgroundCommandHookEditor: React.FC<HookEditorProps> = ({
  hook,
  onChange,
}) => {
  const bg = hook.actionBackgroundCommand ?? {};
  const update = (patch: Partial<BackgroundCommandHookFields>) =>
    onChange({ ...hook, actionBackgroundCommand: { ...bg, ...patch } });

  return (
    <Stack gap={3} data-testid="hook-background-command-fields">
      <Text fontSize="xs" color="fg.muted">
        {m.hooks_background_command_hint()}
      </Text>
      <Field label={m.hooks_field_script()}>
        <Textarea
          fontFamily="monospace"
          value={bg.command || ""}
          onChange={(e) => update({ command: e.target.value })}
          size="sm"
          data-testid="hook-background-command"
        />
      </Field>
      <SimpleGrid columns={{ base: 1, sm: 2 }} gap={3}>
        <SecondsTimeoutInput
          label={m.hooks_background_command_ready_timeout_label()}
          value={bg.readyTimeoutSeconds}
          defaultValue={30}
          onChange={(readyTimeoutSeconds) => update({ readyTimeoutSeconds })}
          testId="hook-background-ready-timeout"
        />
        <SecondsTimeoutInput
          label={m.hooks_background_command_stop_timeout_label()}
          value={bg.stopTimeoutSeconds}
          defaultValue={10}
          onChange={(stopTimeoutSeconds) => update({ stopTimeoutSeconds })}
          testId="hook-background-stop-timeout"
        />
      </SimpleGrid>
    </Stack>
  );
};

export const DockerLifecycleHookEditor: React.FC<HookEditorProps> = ({
  hook,
  onChange,
}) => {
  const lifecycle = hook.actionDockerLifecycle ?? {};
  const update = (patch: Partial<DockerLifecycleHookFields>) =>
    onChange({ ...hook, actionDockerLifecycle: { ...lifecycle, ...patch } });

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
            onChange={(val) => update({ mode: val as string })}
            size="sm"
          />
        </Box>
      </Field>

      <DockerContainerListInput
        containers={lifecycle.containers}
        onChange={(containers) => update({ containers })}
        testId="hook-docker-lifecycle-containers"
      />

      {showsTimeout && (
        <SecondsTimeoutInput
          label={m.hooks_docker_stop_timeout_label()}
          value={lifecycle.stopTimeoutSeconds}
          defaultValue={10}
          onChange={(stopTimeoutSeconds) => update({ stopTimeoutSeconds })}
          testId="hook-docker-lifecycle-timeout"
        />
      )}

      <Checkbox
        checked={!!lifecycle.onlyRestoreAffected}
        onCheckedChange={(details) =>
          update({ onlyRestoreAffected: details.checked === true })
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
    </Stack>
  );
};

export const TemplateNotificationEditor = ({
  urlLabel,
  urlPlaceholder,
  urlValue,
  onUrlChange,
  templateValue,
  onTemplateChange,
}: {
  urlLabel: string;
  urlPlaceholder: string;
  urlValue?: string;
  onUrlChange: (value: string) => void;
  templateValue?: string;
  onTemplateChange: (value: string) => void;
}) => (
  <Stack gap={3}>
    <Field label={urlLabel}>
      <Input
        placeholder={urlPlaceholder}
        value={urlValue || ""}
        onChange={(e) => onUrlChange(e.target.value)}
        size="sm"
      />
      <SecretRefHint value={urlValue} />
    </Field>
    <Field label={m.hooks_field_text_template()}>
      <Textarea
        fontFamily="monospace"
        value={templateValue || ""}
        onChange={(e) => onTemplateChange(e.target.value)}
        size="sm"
      />
    </Field>
  </Stack>
);

export const GotifyHookEditor: React.FC<HookEditorProps> = ({
  hook,
  onChange,
}) => {
  const gotify = hook.actionGotify ?? {};
  const update = (patch: Partial<GotifyHookFields>) =>
    onChange({ ...hook, actionGotify: { ...gotify, ...patch } });

  return (
    <Stack gap={3}>
      <Field label={m.hooks_field_base_url()}>
        <Input
          placeholder={m.hooks_form_list_service_base_url({
            service: "Gotify",
          })}
          value={gotify.baseUrl || ""}
          onChange={(e) => update({ baseUrl: e.target.value })}
          size="sm"
        />
      </Field>
      <Field label={m.hooks_field_token()}>
        <Input
          placeholder={m.hooks_form_list_service_token({ service: "Gotify" })}
          value={gotify.token || ""}
          onChange={(e) => update({ token: e.target.value })}
          size="sm"
        />
        <SecretRefHint value={gotify.token} />
      </Field>
      <Field label={m.hooks_field_title_template()}>
        <Input
          placeholder={m.hooks_form_list_title_template()}
          value={gotify.titleTemplate || ""}
          onChange={(e) => update({ titleTemplate: e.target.value })}
          size="sm"
        />
      </Field>
      <Field label={m.hooks_field_text_template()}>
        <Textarea
          fontFamily="monospace"
          value={gotify.template || ""}
          onChange={(e) => update({ template: e.target.value })}
          size="sm"
        />
      </Field>
      <Field label={m.hooks_field_priority()}>
        <EnumSelector
          options={[
            { label: "0 - " + m.hooks_form_list_no_notification(), value: "0" },
            {
              label: "1 - " + m.hooks_form_list_icon_in_notification_bar(),
              value: "1",
            },
            {
              label:
                "4 - " + m.hooks_form_list_icon_in_notification_bar_sound(),
              value: "4",
            },
            {
              label:
                "8 - " +
                m.hooks_form_list_icon_in_notification_bar_sound_vibration(),
              value: "8",
            },
          ]}
          value={String(gotify.priority ?? 4)}
          onChange={(val) => update({ priority: parseInt(val as string, 10) })}
          placeholder={m.hooks_form_list_priority()}
          size="sm"
        />
      </Field>
    </Stack>
  );
};

export const TelegramHookEditor: React.FC<HookEditorProps> = ({
  hook,
  onChange,
}) => {
  const telegram = hook.actionTelegram ?? {};
  const update = (patch: Partial<TelegramHookFields>) =>
    onChange({ ...hook, actionTelegram: { ...telegram, ...patch } });

  return (
    <Stack gap={3}>
      <Field label={m.hooks_field_bot_token()}>
        <Input
          placeholder={m.hooks_form_list_service_token({ service: "Bot" })}
          value={telegram.botToken || ""}
          onChange={(e) => update({ botToken: e.target.value })}
          size="sm"
        />
        <SecretRefHint value={telegram.botToken} />
      </Field>
      <Field label={m.hooks_field_chat_id()}>
        <Input
          placeholder={m.hooks_form_list_chat_id()}
          value={telegram.chatId || ""}
          onChange={(e) => update({ chatId: e.target.value })}
          size="sm"
        />
      </Field>
      <Field label={m.hooks_field_text_template()}>
        <Textarea
          fontFamily="monospace"
          value={telegram.template || ""}
          onChange={(e) => update({ template: e.target.value })}
          size="sm"
        />
      </Field>
    </Stack>
  );
};
