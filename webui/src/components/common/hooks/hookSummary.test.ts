import { describe, expect, it } from "vitest";
import { isBracketTrigger } from "../../../lib/hookSpec";
import { BUILTIN_HOOK_TYPE_DESCRIPTORS } from "../../../test/proto";
import { findHookType } from "./HookActionFields";
import {
  firstMeaningfulLine,
  hasHookOptionsError,
  hasHookSecretError,
  onErrorShortBadge,
  summarizeHookOptions,
  summarizeTriggers,
} from "./hookSummary";
import type { HookFields } from "./types";

const descFor = (actionName: string) =>
  BUILTIN_HOOK_TYPE_DESCRIPTORS.find((d) => d.actionName === actionName);

describe("hookSummary", () => {
  it("skips leading comment lines when code follows", () => {
    expect(firstMeaningfulLine("#!/bin/sh\n# setup\necho  hi\n")).toBe("echo hi");
    expect(firstMeaningfulLine("#!/bin/sh\n# only comments")).toBe("#!/bin/sh");
    expect(firstMeaningfulLine("   \n  ")).toBe("");
  });

  it.each<[HookFields, boolean, "plan" | "repo" | undefined, string, boolean]>([
    [{ actionCommand: { command: "echo edge" } }, false, undefined, "echo edge", true],
    [
      { actionCommand: { command: "mount /mnt/backup", exitCommand: "umount /mnt/backup" } },
      true,
      undefined,
      "mount /mnt/backup ⇄ umount /mnt/backup",
      true,
    ],
    [
      { actionBackgroundCommand: { command: "#!/bin/sh\nserve --port 8080" } },
      true,
      undefined,
      "serve --port 8080",
      true,
    ],
    [
      {
        actionDockerLifecycle: {
          mode: "MODE_PAUSE_AND_UNPAUSE",
          containers: ["pg", "redis", "nginx", "app"],
        },
      },
      true,
      "plan",
      "Pause/Unpause: pg, redis, nginx +1",
      false,
    ],
    [
      { actionDockerLifecycle: { mode: "MODE_STOP_AND_RESTART" } },
      true,
      "plan",
      "Stop/Restart: all plan containers",
      false,
    ],
    [
      { actionHealthchecks: { webhookUrl: "https://hc-ping.com/${HC_UUID}" } },
      true,
      undefined,
      "hc-ping.com · ${HC_UUID}",
      true,
    ],
    [
      { actionDiscord: { webhookUrl: "https://discord.com/api/webhooks/123/secret-token" } },
      false,
      undefined,
      "discord.com",
      true,
    ],
    [
      { actionSlack: { webhookUrl: "${SLACK_URL}" } },
      false,
      undefined,
      "${SLACK_URL}",
      true,
    ],
    // Strips userinfo@ credentials in Shoutrrr URLs.
    [
      { actionShoutrrr: { shoutrrrUrl: "smtp://user:supersecret@smtp.example.com:587/?to=a" } },
      false,
      undefined,
      "smtp://smtp.example.com:587",
      true,
    ],
    [
      {
        actionGotify: {
          baseUrl: "https://gotify.example.com/app/",
          token: "${file:/run/secrets/gotify}",
        },
      },
      false,
      undefined,
      "gotify.example.com/app · ${file:/run/secrets/gotify}",
      true,
    ],
    [
      { actionTelegram: { chatId: "-100123", botToken: "${TG_TOKEN}" } },
      false,
      undefined,
      "Chat -100123 · ${TG_TOKEN}",
      true,
    ],
  ])("formats 1-line preview (%#)", (hook, isBracket, context, text, mono) => {
    const def = findHookType(hook)!;
    expect(def.preview(hook, { isBracket, context })).toEqual({
      text,
      mono,
      isEmpty: false,
    });
  });

  it("summarizes triggers, overflow, warnings, empty command triggers, and error badges", () => {
    expect(
      summarizeTriggers(
        { triggers: [{ scope: "SCOPE_FLOW" }] },
        descFor("actionDockerLifecycle"),
        true,
      ),
    ).toMatchObject({
      bracket: true,
      primaryLabel: "Entire Flow",
      primaryTone: "info",
      overflowCount: 0,
      hasWarning: false,
    });

    // Regression: actionCommand with empty triggers must warn, not show bracket pill.
    const cmdDesc = descFor("actionCommand");
    expect(isBracketTrigger([], cmdDesc)).toBe(false);
    expect(
      summarizeTriggers({ triggers: [] }, cmdDesc, isBracketTrigger([], cmdDesc)),
    ).toMatchObject({
      bracket: false,
      primaryLabel: "No triggers",
      primaryTone: "warn",
      hasWarning: true,
    });

    expect(
      summarizeTriggers(
        {
          triggers: [
            {
              scope: "SCOPE_TASK_BACKUP",
              edges: ["EDGE_EXIT_ERROR", "EDGE_EXIT_WARNING"],
            },
            { scope: "SCOPE_TASK_CHECK", edges: [] },
          ],
        },
        descFor("actionDiscord"),
        false,
      ),
    ).toMatchObject({
      bracket: false,
      primaryLabel: "Backup Task · Exit Error",
      overflowCount: 2,
      hasWarning: true,
    });

    expect(onErrorShortBadge(undefined)).toBeNull();
    expect(onErrorShortBadge("")).toBeNull();
    expect(onErrorShortBadge("ON_ERROR_IGNORE")).toBeNull();
    expect(onErrorShortBadge("ON_ERROR_FATAL")).toMatchObject({
      label: "Fatal",
      tone: "error",
    });
  });

  it("summarizes non-default options and detects secret/options errors", () => {
    const bgHook: HookFields = {
      actionBackgroundCommand: { readyTimeoutSeconds: 0, stopTimeoutSeconds: 10 },
    };
    expect(summarizeHookOptions(bgHook, findHookType(bgHook))).toEqual([]);

    const dockerHook: HookFields = {
      onError: "ON_ERROR_FATAL",
      actionDockerLifecycle: {
        mode: "MODE_STOP_AND_RESTART",
        stopTimeoutSeconds: 30,
        onlyRestoreAffected: false,
      },
    };
    expect(summarizeHookOptions(dockerHook, findHookType(dockerHook))).toEqual([
      "Fatal",
      "Stop 30s",
      "Restore all",
    ]);

    const gotifyHook: HookFields = {
      actionGotify: { priority: 8, titleTemplate: "Custom", template: "Body" },
    };
    expect(summarizeHookOptions(gotifyHook, findHookType(gotifyHook))).toEqual([
      "Priority 8",
      "Custom title",
      "Custom template",
    ]);

    const badSecret: HookFields = {
      actionDiscord: { webhookUrl: "https://discord.com/${UNCLOSED" },
    };
    expect(hasHookSecretError(badSecret, findHookType(badSecret))).toBe(true);

    const badTpl: HookFields = {
      actionSlack: { webhookUrl: "https://hooks.slack.com/x", template: "{{ .Err" },
    };
    expect(hasHookOptionsError(badTpl, findHookType(badTpl))).toBe(true);

    const negTimeout: HookFields = {
      actionBackgroundCommand: { command: "x", stopTimeoutSeconds: -5 },
    };
    expect(hasHookOptionsError(negTimeout, findHookType(negTimeout))).toBe(true);
  });
});
