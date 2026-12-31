import { create, toJson } from "@bufbuild/protobuf";
import React, { useState } from "react";
import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import {
  Hook_Scope,
  HookSchema,
  PlanSchema,
} from "../../../gen/ts/v1/config_pb";
import {
  BUILTIN_HOOK_TYPE_DESCRIPTORS,
  makeCapabilities,
  makePlan,
} from "../../test/proto";
import * as m from "../../paraglide/messages";
import { HooksFormList, HookFields } from "./HooksFormList";
import { HOOK_TYPES } from "./hooks/HookActionFields";
import {
  HOOK_ACTION_KEYS,
  hasEmptyEdgeTriggers,
  normalizeLoadedHooks,
} from "../../lib/hookSpec";
import { renderWithProviders } from "../../test/render";

const openAddHookMenu = async (user: ReturnType<typeof userEvent.setup>) => {
  await user.click(
    screen.getByRole("button", { name: m.add_plan_modal_field_add_hook() }),
  );
};

const pointerFreeUser = () => userEvent.setup({ pointerEventsCheck: 0 });

describe("HooksFormList", () => {
  it("renders an empty state with just the add-hook control", () => {
    const onChange = vi.fn();
    renderWithProviders(<HooksFormList onChange={onChange} />);

    expect(
      screen.getByRole("button", { name: m.add_plan_modal_field_add_hook() }),
    ).toBeInTheDocument();
    expect(screen.queryByTestId("hook-row")).not.toBeInTheDocument();
  });

  it("adding a COMMAND hook emits descriptor-default triggers without deprecated conditions", async () => {
    const onChange = vi.fn();
    const { user } = renderWithProviders(
      <HooksFormList context="plan" onChange={onChange} />,
    );

    await openAddHookMenu(user);
    await user.click(
      await screen.findByRole("menuitem", {
        name: m.repo_hooks_command_label(),
      }),
    );

    expect(onChange).toHaveBeenCalledTimes(1);
    const emitted = onChange.mock.calls[0][0] as HookFields[];
    expect(emitted).toHaveLength(1);
    expect(emitted[0]).toEqual({
      triggers: [{ scope: "SCOPE_TASK_BACKUP", edges: ["EDGE_ENTER"] }],
      actionCommand: { command: "echo {{ .ShellEscape .Summary }}" },
    });
    expect("conditions" in emitted[0]).toBe(false);
    expect(
      within(screen.getByTestId("hook-row")).getByText(
        m.repo_hooks_command_label(),
      ),
    ).toBeInTheDocument();
    expect(screen.getByTestId("hook-row-toggle")).toHaveAttribute(
      "aria-expanded",
      "true",
    );
  });

  it("handles alwaysEmitImplicit null/undefined oneof keys cleanly", () => {
    const hook: HookFields = {
      triggers: [{ scope: "SCOPE_TASK_BACKUP", edges: ["EDGE_ENTER"] }],
      actionCommand: undefined,
      actionDiscord: undefined,
      actionSlack: { webhookUrl: "https://example.com", template: "hi" },
    };
    renderWithProviders(<HooksFormList defaultValue={[hook]} />);
    expect(within(screen.getByTestId("hook-row")).getByText("Slack")).toBeInTheDocument();
    expect(screen.getByTestId("hook-row-toggle")).toHaveAttribute(
      "aria-expanded",
      "false",
    );
  });

  it("supports BRACKET mode for DockerLifecycle and BackgroundCommand", async () => {
    const onChange = vi.fn();
    const { user } = renderWithProviders(
      <HooksFormList context="repo" onChange={onChange} />,
    );

    await openAddHookMenu(user);
    await user.click(
      await screen.findByRole("menuitem", {
        name: m.hooks_docker_lifecycle_label(),
      }),
    );
    expect(onChange).toHaveBeenLastCalledWith([
      {
        triggers: [{ scope: "SCOPE_FLOW" }],
        onError: "ON_ERROR_FATAL",
        actionDockerLifecycle: {
          mode: "MODE_STOP_AND_RESTART",
          containers: [],
          stopTimeoutSeconds: 10,
          onlyRestoreAffected: true,
        },
      },
    ]);
    expect(screen.getByTestId("hook-triggers-bracket")).toBeInTheDocument();
    expect(
      screen.getByTestId("hook-docker-lifecycle-fields"),
    ).toBeInTheDocument();

    await openAddHookMenu(user);
    await user.click(
      await screen.findByRole("menuitem", {
        name: m.hooks_background_command_label(),
      }),
    );
    expect(onChange).toHaveBeenLastCalledWith([
      expect.objectContaining({ actionDockerLifecycle: expect.anything() }),
      {
        triggers: [{ scope: "SCOPE_FLOW" }],
        actionBackgroundCommand: {
          command: expect.stringContaining("BACKREST_READY_FD"),
          readyTimeoutSeconds: 30,
          stopTimeoutSeconds: 10,
        },
      },
    ]);
    expect(
      screen.getByTestId("hook-background-command-fields"),
    ).toBeInTheDocument();
    expect(
      screen.getByText(m.hooks_background_command_hint()),
    ).toBeInTheDocument();
  });

  it("toggles Command hook between explicit edges and paired enter/exit scripts", async () => {
    const onChange = vi.fn();
    const { user } = renderWithProviders(
      <HooksFormList context="plan" onChange={onChange} />,
    );

    await openAddHookMenu(user);
    await user.click(
      await screen.findByRole("menuitem", {
        name: m.repo_hooks_command_label(),
      }),
    );
    expect(screen.queryByTestId("hook-command-exit")).not.toBeInTheDocument();

    await user.click(screen.getByTestId("hook-command-mode-bracket"));
    const pairedHook = onChange.mock.calls.at(-1)![0] as HookFields[];
    expect(pairedHook[0].triggers).toEqual([{ scope: "SCOPE_TASK_BACKUP" }]);
    expect(screen.getByTestId("hook-command-exit")).toBeInTheDocument();

    await user.type(screen.getByTestId("hook-command-exit"), "umount /mnt");
    const withExit = onChange.mock.calls.at(-1)![0] as HookFields[];
    expect(withExit[0].actionCommand?.exitCommand).toBe("umount /mnt");

    await user.click(screen.getByTestId("hook-command-mode-edges"));
    const backToEdges = onChange.mock.calls.at(-1)![0] as HookFields[];
    expect(backToEdges[0].triggers).toEqual([
      { scope: "SCOPE_TASK_BACKUP", edges: ["EDGE_ENTER"] },
    ]);
    expect(backToEdges[0].actionCommand?.exitCommand).toBeUndefined();
    expect(screen.queryByTestId("hook-command-exit")).not.toBeInTheDocument();
  });

  it("hides unsupported hook types from Add Hook menu while showing platform warning and descriptor scopes", async () => {
    const existing: HookFields[] = [
      {
        triggers: [{ scope: "SCOPE_FLOW" }],
        actionBackgroundCommand: { command: "echo >&3" },
      },
    ];
    const { user } = renderWithProviders(
      <HooksFormList context="repo" defaultValue={existing} />,
      {
        capabilities: makeCapabilities({
          hookTypes: BUILTIN_HOOK_TYPE_DESCRIPTORS.map((d) =>
            d.actionName === "actionBackgroundCommand"
              ? { ...d, available: false }
              : d,
          ),
        }),
      },
    );

    await user.click(screen.getByTestId("hook-row-toggle"));
    expect(screen.getByTestId("hook-triggers-bracket")).toBeInTheDocument();
    expect(
      screen.getByTestId("hook-unsupported-warning"),
    ).toHaveTextContent(m.hooks_unsupported_on_platform());
    await openAddHookMenu(user);
    expect(
      screen.queryByRole("menuitem", {
        name: m.hooks_background_command_label(),
      }),
    ).not.toBeInTheDocument();
    expect(
      await screen.findByRole("menuitem", {
        name: m.repo_hooks_command_label(),
      }),
    ).toBeInTheDocument();
  });

  it("preserves paired enter/exit Command mode when deleting an earlier explicit-edge Command hook", async () => {
    const initial: HookFields[] = [
      {
        triggers: [{ scope: "SCOPE_TASK_BACKUP", edges: ["EDGE_ENTER"] }],
        actionCommand: { command: "echo edge" },
      },
      {
        triggers: [{ scope: "SCOPE_FLOW" }],
        actionCommand: { command: "mount /mnt", exitCommand: "umount /mnt" },
      },
    ];
    const { user } = renderWithProviders(
      <HooksFormList context="repo" defaultValue={initial} />,
    );

    await user.click(screen.getAllByTestId("hook-row-toggle")[1]);
    const removeButtons = screen.getAllByTestId("hook-remove");
    await user.click(removeButtons[0]);

    expect(screen.getByTestId("hook-command-exit")).toHaveValue("umount /mnt");
  });

  it("renders Healthchecks in bracket-only mode without custom edges toggle", async () => {
    const onChange = vi.fn();
    const { user } = renderWithProviders(
      <HooksFormList context="plan" onChange={onChange} />,
    );

    await openAddHookMenu(user);
    await user.click(
      await screen.findByRole("menuitem", { name: "Healthchecks" }),
    );
    expect(onChange).toHaveBeenLastCalledWith([
      {
        triggers: [{ scope: "SCOPE_TASK_BACKUP" }],
        actionHealthchecks: { webhookUrl: "", template: "{{ .Summary }}" },
      },
    ]);
    expect(screen.getByTestId("hook-triggers-bracket")).toBeInTheDocument();
    expect(
      screen.queryByTestId("hook-command-paired-mode"),
    ).not.toBeInTheDocument();
  });

  it("defaults event-driven notification hooks to SCOPE_TASK_BACKUP and EDGE_EXIT", async () => {
    for (const context of ["plan", "repo"] as const) {
      const onChange = vi.fn();
      const { user, unmount } = renderWithProviders(
        <HooksFormList context={context} onChange={onChange} />,
      );

      await openAddHookMenu(user);
      await user.click(await screen.findByRole("menuitem", { name: "Discord" }));

      expect(onChange).toHaveBeenLastCalledWith([
        {
          triggers: [{ scope: "SCOPE_TASK_BACKUP", edges: ["EDGE_EXIT"] }],
          actionDiscord: { webhookUrl: "", template: "{{ .Summary }}" },
        },
      ]);
      unmount();
    }
  });

  it("filters prune/check scopes on plan context but keeps them on repo context", async () => {
    const initial: HookFields[] = [
      {
        triggers: [{ scope: "SCOPE_TASK_BACKUP", edges: ["EDGE_ENTER"] }],
        actionCommand: { command: "" },
      },
    ];
    const user = pointerFreeUser();

    const planView = renderWithProviders(
      <HooksFormList context="plan" defaultValue={initial} />,
    );
    await user.click(planView.getByTestId("hook-row-toggle"));
    const planScopeSelect = within(
      planView.getByTestId("hook-trigger-scope"),
    ).getByRole("combobox");
    await user.click(planScopeSelect);
    expect(
      screen.queryByRole("option", { name: /SCOPE_TASK_PRUNE/ }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("option", { name: /SCOPE_TASK_CHECK/ }),
    ).not.toBeInTheDocument();
    planView.unmount();

    const repoView = renderWithProviders(
      <HooksFormList context="repo" defaultValue={initial} />,
    );
    await user.click(repoView.getByTestId("hook-row-toggle"));
    const repoScopeSelect = within(
      repoView.getByTestId("hook-trigger-scope"),
    ).getByRole("combobox");
    await user.click(repoScopeSelect);
    expect(
      await screen.findByRole("option", { name: /SCOPE_TASK_PRUNE/ }),
    ).toBeInTheDocument();
    expect(
      await screen.findByRole("option", { name: /SCOPE_TASK_CHECK/ }),
    ).toBeInTheDocument();
  });

  it("supports multi-trigger rows", async () => {
    const onChange = vi.fn();
    const initial: HookFields[] = [
      {
        triggers: [{ scope: "SCOPE_TASK_BACKUP", edges: ["EDGE_EXIT_ERROR"] }],
        actionCommand: { command: "echo hi" },
      },
    ];
    const { user } = renderWithProviders(
      <HooksFormList
        context="repo"
        defaultValue={initial}
        onChange={onChange}
      />,
    );

    await user.click(screen.getByTestId("hook-row-toggle"));
    await user.click(screen.getByTestId("hook-trigger-add"));
    const emitted = onChange.mock.calls.at(-1)![0] as HookFields[];
    expect(emitted[0].triggers).toHaveLength(2);
    expect(emitted[0].triggers![0]).toEqual({
      scope: "SCOPE_TASK_BACKUP",
      edges: ["EDGE_EXIT_ERROR"],
    });
    expect(emitted[0].triggers![1].scope).not.toBe("SCOPE_TASK_BACKUP");
    expect(emitted[0].triggers![1].edges).toEqual(["EDGE_ENTER"]);
  });

  it("keeps Command custom-edges editor mounted when clearing the last edge", async () => {
    const onChange = vi.fn();
    const initial: HookFields[] = [
      {
        triggers: [{ scope: "SCOPE_TASK", edges: ["EDGE_EXIT_ERROR"] }],
        actionCommand: { command: "echo hi" },
      },
    ];
    const user = pointerFreeUser();
    renderWithProviders(
      <HooksFormList context="repo" defaultValue={initial} onChange={onChange} />,
    );

    await user.click(screen.getByTestId("hook-row-toggle"));
    const edgesSelect = within(
      screen.getByTestId("hook-trigger-edges"),
    ).getByRole("combobox");
    await user.click(edgesSelect);
    await user.click(
      await screen.findByRole("option", { name: /EDGE_EXIT_ERROR/ }),
    );

    expect(screen.getByTestId("hook-trigger-edges")).toBeInTheDocument();
    expect(
      screen.getByText(m.hooks_trigger_edges_required()),
    ).toBeInTheDocument();
    const emitted = onChange.mock.calls.at(-1)![0] as HookFields[];
    expect(emitted[0].triggers).toEqual([{ scope: "SCOPE_TASK", edges: [] }]);

    // Adding a trigger row in Command custom-edges mode populates defaultEdges instead of [].
    await user.click(screen.getByTestId("hook-trigger-add"));
    const afterAdd = onChange.mock.calls.at(-1)![0] as HookFields[];
    expect(afterAdd[0].triggers![1].edges!.length).toBeGreaterThan(0);
  });

  it("renders omitted actionDockerLifecycle.onlyRestoreAffected as unchecked", async () => {
    const initial: HookFields[] = [
      {
        triggers: [{ scope: "SCOPE_FLOW" }],
        actionDockerLifecycle: {
          mode: "MODE_STOP_AND_RESTART",
          containers: ["pg"],
        },
      },
    ];
    const { user } = renderWithProviders(
      <HooksFormList defaultValue={initial} />,
    );
    await user.click(screen.getByTestId("hook-row-toggle"));
    await user.click(screen.getByTestId("hook-options-toggle"));
    const checkbox = screen
      .getByTestId("hook-docker-lifecycle-only-restore")
      .querySelector("input");
    expect(checkbox).not.toBeChecked();
  });

  it("preserves a saved context-filtered scope in plan context", async () => {
    const initial: HookFields[] = [
      {
        triggers: [{ scope: "SCOPE_TASK_PRUNE", edges: ["EDGE_EXIT_ERROR"] }],
        actionCommand: { command: "echo pruned" },
      },
    ];
    const { user } = renderWithProviders(
      <HooksFormList context="plan" defaultValue={initial} />,
    );
    await user.click(screen.getByTestId("hook-row-toggle"));
    expect(
      within(screen.getByTestId("hook-trigger-scope")).getByRole("combobox"),
    ).toHaveTextContent(m.hook_scope_task_prune());
  });

  it("reorders and removes hooks and keeps expandedKey attached to moved row", async () => {
    const onChange = vi.fn();
    const initial: HookFields[] = [
      {
        triggers: [{ scope: "SCOPE_TASK_BACKUP", edges: ["EDGE_ENTER"] }],
        actionCommand: { command: "first" },
      },
      {
        triggers: [{ scope: "SCOPE_TASK_BACKUP", edges: ["EDGE_EXIT"] }],
        actionCommand: { command: "second" },
      },
    ];
    const { user } = renderWithProviders(
      <HooksFormList defaultValue={initial} onChange={onChange} />,
    );

    await user.click(screen.getAllByTestId("hook-row-toggle")[0]);
    const moveDownButtons = screen.getAllByTestId("hook-move-down");
    expect(moveDownButtons[1]).toBeDisabled();
    await user.click(moveDownButtons[0]);
    const reordered = onChange.mock.calls.at(-1)![0] as HookFields[];
    expect(reordered.map((h) => h.actionCommand?.command)).toEqual([
      "second",
      "first",
    ]);
    // Expanded row moved with "first" to index 1.
    expect(screen.getByTestId("hook-command")).toHaveValue("first");

    const removeButtons = screen.getAllByRole("button", {
      name: m.hooks_form_list_remove_hook(),
    });
    await user.click(removeButtons[0]);
    const afterRemove = onChange.mock.calls.at(-1)![0] as HookFields[];
    expect(afterRemove.map((h) => h.actionCommand?.command)).toEqual(["first"]);
  });

  it("displays env and file secret reference hints on hook secret fields", async () => {
    const initial: HookFields[] = [
      {
        triggers: [{ scope: "SCOPE_TASK", edges: ["EDGE_EXIT_ERROR"] }],
        actionDiscord: {
          webhookUrl: "https://discord.com/api/webhooks/${DISCORD_HOOK}",
          template: "{{ .Summary }}",
        },
      },
      {
        triggers: [{ scope: "SCOPE_TASK", edges: ["EDGE_EXIT_ERROR"] }],
        actionGotify: {
          baseUrl: "https://gotify.example.com",
          token: "${file:/run/secrets/gotify-token}",
          template: "{{ .Summary }}",
          titleTemplate: "Title",
          priority: 4,
        },
      },
    ];
    const { user } = renderWithProviders(
      <HooksFormList defaultValue={initial} onChange={vi.fn()} />,
    );

    const toggles = screen.getAllByTestId("hook-row-toggle");
    await user.click(toggles[0]);
    expect(screen.getByText("Env: DISCORD_HOOK")).toBeInTheDocument();

    await user.click(toggles[1]);
    expect(
      screen.getByText("File: /run/secrets/gotify-token"),
    ).toBeInTheDocument();
  });

  it("preserves DockerContainerListInput draft mid-typing", async () => {
    const initial: HookFields[] = [
      {
        triggers: [{ scope: "SCOPE_TASK_BACKUP" }],
        actionDockerLifecycle: {
          mode: "MODE_STOP_AND_RESTART",
          containers: ["app1"],
        },
      },
    ];
    const onChange = vi.fn();
    const { user } = renderWithProviders(
      <HooksFormList defaultValue={initial} onChange={onChange} />,
    );
    await user.click(screen.getByTestId("hook-row-toggle"));
    const input = screen.getByTestId("hook-docker-lifecycle-containers");
    await user.type(input, ",app2");
    expect(input).toHaveValue("app1,app2");
    expect(onChange).toHaveBeenLastCalledWith([
      {
        triggers: [{ scope: "SCOPE_TASK_BACKUP" }],
        actionDockerLifecycle: {
          mode: "MODE_STOP_AND_RESTART",
          containers: ["app1", "app2"],
        },
      },
    ]);
  });

  it("keeps HOOK_TYPES aligned with proto HookSchema action keys and validates actionWebhook empty edges", () => {
    const expected = HOOK_ACTION_KEYS.filter((k) => k !== "actionWebhook").sort();
    const actual = HOOK_TYPES.map((t) => t.oneofKey).sort();
    expect(actual).toEqual(expected);
    expect(HOOK_ACTION_KEYS).toContain("actionWebhook");
    expect(
      hasEmptyEdgeTriggers(
        [{ triggers: [{ scope: "SCOPE_FLOW", edges: [] }], actionWebhook: { webhookUrl: "https://example.com" } }],
        makeCapabilities({ hookTypes: BUILTIN_HOOK_TYPE_DESCRIPTORS }),
      ),
    ).toBe(true);
  });

  it("keeps SCOPE_TASK_BACKUP Command hook in edges mode when clearing its last edge", async () => {
    const onChange = vi.fn();
    const initial: HookFields[] = [
      {
        triggers: [{ scope: "SCOPE_TASK_BACKUP", edges: ["EDGE_ENTER"] }],
        actionCommand: { command: "echo hi" },
      },
    ];
    const user = pointerFreeUser();
    renderWithProviders(
      <HooksFormList context="plan" defaultValue={initial} onChange={onChange} />,
    );

    await user.click(screen.getByTestId("hook-row-toggle"));
    const edgesSelect = within(
      screen.getByTestId("hook-trigger-edges"),
    ).getByRole("combobox");
    await user.click(edgesSelect);
    await user.click(await screen.findByRole("option", { name: /EDGE_ENTER/ }));

    expect(screen.getByTestId("hook-trigger-edges")).toBeInTheDocument();
    const emitted = onChange.mock.calls.at(-1)![0] as HookFields[];
    expect(emitted[0].triggers).toEqual([
      { scope: "SCOPE_TASK_BACKUP", edges: [] },
    ]);
    expect(
      hasEmptyEdgeTriggers(
        emitted,
        makeCapabilities({ hookTypes: BUILTIN_HOOK_TYPE_DESCRIPTORS }),
      ),
    ).toBe(true);
  });

  it("preserves paired Command bracket mode after alwaysEmitImplicit JSON round-trip", async () => {
    const plan = makePlan({
      hooks: [
        create(HookSchema, {
          triggers: [{ scope: Hook_Scope.TASK_BACKUP }],
          action: {
            case: "actionCommand",
            value: { command: "mount /mnt", exitCommand: "umount /mnt" },
          },
        }),
      ],
    });
    const raw = toJson(PlanSchema, plan, { alwaysEmitImplicit: true }) as {
      hooks?: HookFields[];
    };
    const normalized = normalizeLoadedHooks(raw.hooks) ?? [];

    expect(
      hasEmptyEdgeTriggers(
        normalized,
        makeCapabilities({ hookTypes: BUILTIN_HOOK_TYPE_DESCRIPTORS }),
      ),
    ).toBe(false);

    const { user } = renderWithProviders(
      <HooksFormList context="plan" defaultValue={normalized} />,
    );
    await user.click(screen.getByTestId("hook-row-toggle"));
    expect(screen.getByTestId("hook-command-exit")).toHaveValue("umount /mnt");
  });

  it("keeps Add Hook options and allows bracket hooks when capabilities is null", async () => {
    const { user } = renderWithProviders(
      <HooksFormList context="plan" onChange={vi.fn()} />,
      { capabilities: null },
    );

    await openAddHookMenu(user);
    expect(
      await screen.findByRole("menuitem", {
        name: m.repo_hooks_command_label(),
      }),
    ).toBeInTheDocument();
    expect(
      hasEmptyEdgeTriggers(
        [
          {
            triggers: [{ scope: "SCOPE_TASK_BACKUP" }],
            actionCommand: { command: "mount", exitCommand: "umount" },
          },
        ],
        null,
      ),
    ).toBe(false);
  });

  it("auto-expands external prefix appends but not full replacements", async () => {
    const h0: HookFields = {
      triggers: [{ scope: "SCOPE_TASK_BACKUP", edges: ["EDGE_ENTER"] }],
      actionCommand: { command: "one" },
    };
    const h1: HookFields = {
      triggers: [{ scope: "SCOPE_FLOW" }],
      actionDockerLifecycle: { mode: "MODE_STOP_AND_RESTART", containers: [] },
    };
    const r0: HookFields = {
      triggers: [{ scope: "SCOPE_TASK_BACKUP", edges: ["EDGE_ENTER"] }],
      actionCommand: { command: "replaced-0" },
    };
    const r1: HookFields = {
      triggers: [{ scope: "SCOPE_TASK_BACKUP", edges: ["EDGE_EXIT"] }],
      actionCommand: { command: "replaced-1" },
    };

    const Harness = () => {
      const [list, setList] = useState<HookFields[]>([h0]);
      return (
        <div>
          <button type="button" onClick={() => setList((prev) => [...prev, h1])}>
            append
          </button>
          <button type="button" onClick={() => setList([r0, r1])}>
            replace
          </button>
          <HooksFormList value={list} />
        </div>
      );
    };

    const { user } = renderWithProviders(<Harness />);
    expect(screen.getByTestId("hook-row-toggle")).toHaveAttribute(
      "aria-expanded",
      "false",
    );

    await user.click(screen.getByRole("button", { name: "append" }));
    const afterAppend = screen.getAllByTestId("hook-row-toggle");
    expect(afterAppend).toHaveLength(2);
    expect(afterAppend[0]).toHaveAttribute("aria-expanded", "false");
    expect(afterAppend[1]).toHaveAttribute("aria-expanded", "true");

    await user.click(afterAppend[1]);
    expect(afterAppend[1]).toHaveAttribute("aria-expanded", "false");

    await user.click(screen.getByRole("button", { name: "replace" }));
    const afterReplace = screen.getAllByTestId("hook-row-toggle");
    expect(afterReplace[0]).toHaveAttribute("aria-expanded", "false");
    expect(afterReplace[1]).toHaveAttribute("aria-expanded", "false");
  });

  it("auto-opens Options on unclosed template errors and supports read-only inspection", async () => {
    const initial: HookFields[] = [
      {
        triggers: [{ scope: "SCOPE_TASK", edges: ["EDGE_EXIT_ERROR"] }],
        actionSlack: {
          webhookUrl: "https://hooks.slack.com/services/a/b/c",
          template: "{{ .Unclosed",
        },
      },
    ];
    const { user } = renderWithProviders(
      <HooksFormList defaultValue={initial} readOnly />,
    );

    expect(screen.queryByTestId("hooks-add")).not.toBeInTheDocument();
    expect(screen.queryByTestId("hook-drag-handle")).not.toBeInTheDocument();
    expect(screen.queryByTestId("hook-move-up")).not.toBeInTheDocument();
    expect(screen.queryByTestId("hook-remove")).not.toBeInTheDocument();
    expect(screen.getByText(m.hooks_summary_config_issue())).toBeInTheDocument();

    const rowToggle = screen.getByTestId("hook-row-toggle");
    expect(rowToggle).toBeEnabled();
    await user.click(rowToggle);

    // Options auto-opened because template has unclosed {{ delimiter.
    const optionsToggle = screen.getByTestId("hook-options-toggle");
    expect(optionsToggle).toBeEnabled();
    expect(optionsToggle).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByText(m.hooks_options_template_unclosed())).toBeInTheDocument();
    const textarea = screen.getByRole("textbox", {
      name: m.hooks_field_text_template(),
    });
    expect(textarea.closest("fieldset")).toBeDisabled();
  });
});
