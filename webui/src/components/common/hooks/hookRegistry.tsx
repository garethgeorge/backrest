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
import { hookKindLabel } from "../../../lib/hookLabels";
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
  getLabel: () => string;
  createTemplate: () => HookFields;
  supportsOnError?: boolean;
  pairedToggle?: PairedToggleConfig;
  onTriggerModeChange?: (
    hook: HookFields,
    nextMode: EffectiveTriggerMode,
  ) => HookFields;
  Editor: React.FC<HookEditorProps>;
}

const ShoutrrrHookEditor: React.FC<HookEditorProps> = ({ hook, onChange }) => (
  <TemplateNotificationEditor
    urlLabel={m.hooks_field_service_url()}
    urlPlaceholder={m.hooks_form_list_service_url({ service: "Shoutrrr" })}
    urlValue={hook.actionShoutrrr?.shoutrrrUrl}
    onUrlChange={(shoutrrrUrl) =>
      onChange({
        ...hook,
        actionShoutrrr: { ...hook.actionShoutrrr, shoutrrrUrl },
      })
    }
    templateValue={hook.actionShoutrrr?.template}
    onTemplateChange={(template) =>
      onChange({
        ...hook,
        actionShoutrrr: { ...hook.actionShoutrrr, template },
      })
    }
  />
);

const DiscordHookEditor: React.FC<HookEditorProps> = ({ hook, onChange }) => (
  <TemplateNotificationEditor
    urlLabel={m.hooks_field_webhook_url()}
    urlPlaceholder={m.hooks_form_list_webhook_url({ service: "Discord" })}
    urlValue={hook.actionDiscord?.webhookUrl}
    onUrlChange={(webhookUrl) =>
      onChange({
        ...hook,
        actionDiscord: { ...hook.actionDiscord, webhookUrl },
      })
    }
    templateValue={hook.actionDiscord?.template}
    onTemplateChange={(template) =>
      onChange({
        ...hook,
        actionDiscord: { ...hook.actionDiscord, template },
      })
    }
  />
);

const SlackHookEditor: React.FC<HookEditorProps> = ({ hook, onChange }) => (
  <TemplateNotificationEditor
    urlLabel={m.hooks_field_webhook_url()}
    urlPlaceholder={m.hooks_form_list_service_url({ service: "Slack" })}
    urlValue={hook.actionSlack?.webhookUrl}
    onUrlChange={(webhookUrl) =>
      onChange({
        ...hook,
        actionSlack: { ...hook.actionSlack, webhookUrl },
      })
    }
    templateValue={hook.actionSlack?.template}
    onTemplateChange={(template) =>
      onChange({
        ...hook,
        actionSlack: { ...hook.actionSlack, template },
      })
    }
  />
);

const HealthchecksHookEditor: React.FC<HookEditorProps> = ({
  hook,
  onChange,
}) => (
  <TemplateNotificationEditor
    urlLabel={m.hooks_field_ping_url()}
    urlPlaceholder={m.hooks_form_list_ping_url({ service: "Ping" })}
    urlValue={hook.actionHealthchecks?.webhookUrl}
    onUrlChange={(webhookUrl) =>
      onChange({
        ...hook,
        actionHealthchecks: { ...hook.actionHealthchecks, webhookUrl },
      })
    }
    templateValue={hook.actionHealthchecks?.template}
    onTemplateChange={(template) =>
      onChange({
        ...hook,
        actionHealthchecks: { ...hook.actionHealthchecks, template },
      })
    }
  />
);

export const HOOK_TYPES: readonly HookTypeDef[] = [
  {
    actionKey: "actionCommand",
    Icon: FiTerminal,
    getLabel: () => hookKindLabel("actionCommand"),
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
    getLabel: () => hookKindLabel("actionBackgroundCommand"),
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
    getLabel: () => hookKindLabel("actionShoutrrr"),
    createTemplate: () => ({ actionShoutrrr: { template: "{{ .Summary }}" } }),
    Editor: ShoutrrrHookEditor,
  },
  {
    actionKey: "actionDiscord",
    Icon: FiMessageSquare,
    getLabel: () => hookKindLabel("actionDiscord"),
    createTemplate: () => ({
      actionDiscord: { webhookUrl: "", template: "{{ .Summary }}" },
    }),
    Editor: DiscordHookEditor,
  },
  {
    actionKey: "actionGotify",
    Icon: FiBell,
    getLabel: () => hookKindLabel("actionGotify"),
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
    getLabel: () => hookKindLabel("actionSlack"),
    createTemplate: () => ({
      actionSlack: { webhookUrl: "", template: "{{ .Summary }}" },
    }),
    Editor: SlackHookEditor,
  },
  {
    actionKey: "actionHealthchecks",
    Icon: FiActivity,
    getLabel: () => hookKindLabel("actionHealthchecks"),
    createTemplate: () => ({
      actionHealthchecks: { webhookUrl: "", template: "{{ .Summary }}" },
    }),
    Editor: HealthchecksHookEditor,
  },
  {
    actionKey: "actionTelegram",
    Icon: FiSend,
    getLabel: () => hookKindLabel("actionTelegram"),
    createTemplate: () => ({
      actionTelegram: { botToken: "", chatId: "", template: "{{ .Summary }}" },
    }),
    Editor: TelegramHookEditor,
  },
  {
    actionKey: "actionDockerLifecycle",
    Icon: FiBox,
    getLabel: () => hookKindLabel("actionDockerLifecycle"),
    createTemplate: () => {
      const created = createDockerLifecycleHook("MODE_STOP_AND_RESTART");
      delete created.triggers;
      return created;
    },
    supportsOnError: true,
    Editor: DockerLifecycleHookEditor,
  },
];

export const findHookType = (hook: HookFields): HookTypeDef | undefined => {
  const key = findHookActionKey(hook);
  return key ? HOOK_TYPES.find((t) => t.actionKey === key) : undefined;
};
