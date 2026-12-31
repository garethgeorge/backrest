import type React from "react";
import type {
  BackgroundCommandHookFields,
  CommandHookFields,
  DockerLifecycleHookFields,
  EffectiveTriggerMode,
  HookActionKey,
  HookEditorContext,
  HookFields,
  ScopeTriggerFields,
} from "../../../lib/hookSpec";

export type {
  BackgroundCommandHookFields,
  CommandHookFields,
  DockerLifecycleHookFields,
  EffectiveTriggerMode,
  HookActionKey,
  HookEditorContext,
  HookFields,
  ScopeTriggerFields,
};

export interface InheritedRepoHookCount {
  repoId: string;
  count: number;
}

export interface HookPreview {
  text: string;
  mono: boolean;
  isEmpty: boolean;
}

export interface HookActionRenderResult {
  primary: React.ReactNode;
  options?: React.ReactNode;
}

export interface HookTypeDef {
  oneofKey: HookActionKey;
  name: () => string;
  icon: React.ReactNode;
  template: HookFields;
  secretFields?: readonly string[];
  templateFields?: readonly string[];
  hasOnErrorOption?: boolean;
  preview: (
    hook: HookFields,
    opts: { isBracket: boolean; context?: HookEditorContext },
  ) => HookPreview;
  optionsSummary?: (hook: HookFields) => string[];
  optionsError?: (hook: HookFields) => boolean;
  onExitBracketMode?: (hook: HookFields) => HookFields;
  render: (args: {
    hook: HookFields;
    isBracket: boolean;
    onChange: (h: HookFields) => void;
  }) => HookActionRenderResult;
}
