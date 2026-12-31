import React from "react";
import type { IconType } from "react-icons";
import {
  FiActivity,
  FiBell,
  FiBox,
  FiHash,
  FiLayers,
  FiMessageSquare,
  FiRadio,
  FiSend,
  FiTerminal,
} from "react-icons/fi";
import {
  createDockerLifecycleHook,
  findHookActionKey,
  type EffectiveTriggerMode,
  type HookActionKey,
  type HookFields,
} from "../../../lib/hookSpec";
import * as m from "../../../paraglide/messages";
import {
  BackgroundCommandHookEditor,
  CommandHookEditor,
  DockerLifecycleHookEditor,
  GotifyHookEditor,
  TemplateNotificationEditor,
  TelegramHookEditor,
  type HookEditorProps,
} from "./HookActionEditors";
import type { PairedToggleConfig } from "./HookTriggersEditor";

export interface HookTypeDef {
  actionKey: HookActionKey;
  Icon: IconType;
  createTemplate: () => HookFields;
  supportsOnError?: boolean;
  pairedToggle?: PairedToggleConfig;
  onTriggerModeChange?: (
    hook: HookFields,
    nextMode: EffectiveTriggerMode,
  ) => HookFields;
  Editor: React.FC<HookEditorProps>;
}

type TemplateNotificationKey =
  | "actionShoutrrr"
  | "actionDiscord"
  | "actionSlack"
  | "actionHealthchecks";

const createTemplateNotificationEditor = <
  K extends TemplateNotificationKey,
  U extends Exclude<keyof NonNullable<HookFields[K]>, "template">,
>(
  actionKey: K,
  urlField: U,
  getUrlLabel: () => string,
  getUrlPlaceholder: () => string,
): React.FC<HookEditorProps> => {
  return ({ hook, onChange }) => {
    const current = hook[actionKey] as
      | (Partial<Record<U, string>> & { template?: string })
      | undefined;
    return (
      <TemplateNotificationEditor
        urlLabel={getUrlLabel()}
        urlPlaceholder={getUrlPlaceholder()}
        urlValue={current?.[urlField]}
        onUrlChange={(val) =>
          onChange({ ...hook, [actionKey]: { ...current, [urlField]: val } })
        }
        templateValue={current?.template}
        onTemplateChange={(template) =>
          onChange({ ...hook, [actionKey]: { ...current, template } })
        }
      />
    );
  };
};

const ShoutrrrHookEditor = createTemplateNotificationEditor(
  "actionShoutrrr",
  "shoutrrrUrl",
  () => m.hooks_field_service_url(),
  () => m.hooks_form_list_service_url({ service: "Shoutrrr" }),
);

const DiscordHookEditor = createTemplateNotificationEditor(
  "actionDiscord",
  "webhookUrl",
  () => m.hooks_field_webhook_url(),
  () => m.hooks_form_list_webhook_url({ service: "Discord" }),
);

const SlackHookEditor = createTemplateNotificationEditor(
  "actionSlack",
  "webhookUrl",
  () => m.hooks_field_webhook_url(),
  () => m.hooks_form_list_service_url({ service: "Slack" }),
);

const HealthchecksHookEditor = createTemplateNotificationEditor(
  "actionHealthchecks",
  "webhookUrl",
  () => m.hooks_field_ping_url(),
  () => m.hooks_form_list_ping_url({ service: "Ping" }),
);

export const HOOK_TYPES: readonly HookTypeDef[] = [
  {
    actionKey: "actionCommand",
    Icon: FiTerminal,
    createTemplate: () => ({
      actionCommand: { command: "echo {{ .ShellEscape .Summary }}" },
    }),
    supportsOnError: true,
    pairedToggle: {
      getLabel: () => m.hooks_command_paired_mode(),
      getHint: () => m.hooks_command_paired_hint(),
      testId: "hook-command-paired-mode",
    },
    onTriggerModeChange: (hook, nextMode) => {
      if (nextMode !== "bracket" && hook.actionCommand?.exitCommand !== undefined) {
        const nextCmd = { ...hook.actionCommand };
        delete nextCmd.exitCommand;
        return { ...hook, actionCommand: nextCmd };
      }
      return hook;
    },
    Editor: CommandHookEditor,
  },
  {
    actionKey: "actionBackgroundCommand",
    Icon: FiLayers,
    createTemplate: () => ({
      actionBackgroundCommand: {
        command: "",
        readyTimeoutSeconds: 30,
        stopTimeoutSeconds: 10,
      },
    }),
    supportsOnError: true,
    Editor: BackgroundCommandHookEditor,
  },
  {
    actionKey: "actionShoutrrr",
    Icon: FiRadio,
    createTemplate: () => ({ actionShoutrrr: { template: "{{ .Summary }}" } }),
    Editor: ShoutrrrHookEditor,
  },
  {
    actionKey: "actionDiscord",
    Icon: FiMessageSquare,
    createTemplate: () => ({
      actionDiscord: { webhookUrl: "", template: "{{ .Summary }}" },
    }),
    Editor: DiscordHookEditor,
  },
  {
    actionKey: "actionGotify",
    Icon: FiBell,
    createTemplate: () => ({
      actionGotify: {
        baseUrl: "",
        token: "",
        template: "{{ .Summary }}",
        titleTemplate: "Backrest {{ .EventLabel }} in plan {{ .Plan.Id }}",
        priority: 4,
      },
    }),
    Editor: GotifyHookEditor,
  },
  {
    actionKey: "actionSlack",
    Icon: FiHash,
    createTemplate: () => ({
      actionSlack: { webhookUrl: "", template: "{{ .Summary }}" },
    }),
    Editor: SlackHookEditor,
  },
  {
    actionKey: "actionHealthchecks",
    Icon: FiActivity,
    createTemplate: () => ({
      actionHealthchecks: { webhookUrl: "", template: "{{ .Summary }}" },
    }),
    Editor: HealthchecksHookEditor,
  },
  {
    actionKey: "actionTelegram",
    Icon: FiSend,
    createTemplate: () => ({
      actionTelegram: { botToken: "", chatId: "", template: "{{ .Summary }}" },
    }),
    Editor: TelegramHookEditor,
  },
  {
    actionKey: "actionDockerLifecycle",
    Icon: FiBox,
    createTemplate: () => createDockerLifecycleHook("MODE_STOP_AND_RESTART"),
    supportsOnError: true,
    Editor: DockerLifecycleHookEditor,
  },
];

export const findHookType = (hook: HookFields): HookTypeDef | undefined => {
  const key = findHookActionKey(hook);
  return key ? HOOK_TYPES.find((t) => t.actionKey === key) : undefined;
};
