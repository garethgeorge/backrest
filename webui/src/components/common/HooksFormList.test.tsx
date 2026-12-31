import { create, toJson } from "@bufbuild/protobuf";
import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import {
  Hook_Scope,
  HookSchema,
  PlanSchema,
} from "../../../gen/ts/v1/config_pb";
import { BUILTIN_HOOK_TYPE_DESCRIPTORS, makeCapabilities, makePlan } from "../../test/proto";
import * as m from "../../paraglide/messages";
import { HooksFormList, HookFields } from "./HooksFormList";
import { HOOK_TYPES } from "./hooks/hookRegistry";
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
    expect(screen.queryByText(/Hook 1:/)).not.toBeInTheDocument();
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
      screen.getByText(`Hook 1: ${m.repo_hooks_command_label()}`),
    ).toBeInTheDocument();
  });

  it("handles alwaysEmitImplicit null/undefined oneof keys cleanly", () => {
    const hook: HookFields = {
      triggers: [{ scope: "SCOPE_TASK_BACKUP", edges: ["EDGE_ENTER"] }],
      actionCommand: undefined,
      actionDiscord: undefined,
      actionSlack: { webhookUrl: "https://example.com", template: "hi" },
    };
    renderWithProviders(<HooksFormList defaultValue={[hook]} />);
    expect(screen.getByText("Hook 1: Slack")).toBeInTheDocument();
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
          command: "",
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

    await user.click(screen.getByTestId("hook-command-paired-mode"));
    const pairedHook = onChange.mock.calls.at(-1)![0] as HookFields[];
    expect(pairedHook[0].triggers).toEqual([{ scope: "SCOPE_TASK_BACKUP" }]);
    expect(screen.getByTestId("hook-command-exit")).toBeInTheDocument();

    await user.type(screen.getByTestId("hook-command-exit"), "umount /mnt");
    const withExit = onChange.mock.calls.at(-1)![0] as HookFields[];
    expect(withExit[0].actionCommand?.exitCommand).toBe("umount /mnt");

    await user.click(screen.getByTestId("hook-command-paired-mode"));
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

    const edgesSelect = within(
      screen.getByTestId("hook-trigger-edges"),
    ).getByRole("combobox");
    await user.click(edgesSelect);
    await user.click(await screen.findByRole("option", { name: /EDGE_EXIT_ERROR/ }));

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

  it("renders omitted actionDockerLifecycle.onlyRestoreAffected as unchecked", () => {
    const initial: HookFields[] = [
      {
        triggers: [{ scope: "SCOPE_FLOW" }],
        actionDockerLifecycle: {
          mode: "MODE_STOP_AND_RESTART",
          containers: ["pg"],
        },
      },
    ];
    renderWithProviders(<HooksFormList defaultValue={initial} />);
    const checkbox = screen
      .getByTestId("hook-docker-lifecycle-only-restore")
      .querySelector("input");
    expect(checkbox).not.toBeChecked();
  });

  it("preserves a saved context-filtered scope in plan context", () => {
    const initial: HookFields[] = [
      {
        triggers: [{ scope: "SCOPE_TASK_PRUNE", edges: ["EDGE_EXIT_ERROR"] }],
        actionCommand: { command: "echo pruned" },
      },
    ];
    renderWithProviders(<HooksFormList context="plan" defaultValue={initial} />);
    expect(
      within(screen.getByTestId("hook-trigger-scope")).getByRole("combobox"),
    ).toHaveTextContent(m.hook_scope_task_prune());
  });

  it("reorders and removes hooks", async () => {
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

    const moveDownButtons = screen.getAllByTestId("hook-move-down");
    expect(moveDownButtons[1]).toBeDisabled();
    await user.click(moveDownButtons[0]);
    const reordered = onChange.mock.calls.at(-1)![0] as HookFields[];
    expect(reordered.map((h) => h.actionCommand?.command)).toEqual([
      "second",
      "first",
    ]);

    const removeButtons = screen.getAllByRole("button", {
      name: m.hooks_form_list_remove_hook(),
    });
    await user.click(removeButtons[0]);
    const afterRemove = onChange.mock.calls.at(-1)![0] as HookFields[];
    expect(afterRemove.map((h) => h.actionCommand?.command)).toEqual(["first"]);
  });

  it("displays env and file secret reference hints on hook secret fields", () => {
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
    renderWithProviders(
      <HooksFormList defaultValue={initial} onChange={vi.fn()} />,
    );

    expect(screen.getByText("Env: DISCORD_HOOK")).toBeInTheDocument();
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
    const actual = HOOK_TYPES.map((t) => t.actionKey).sort();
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

  it("preserves paired Command bracket mode after alwaysEmitImplicit JSON round-trip", () => {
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

    renderWithProviders(
      <HooksFormList context="plan" defaultValue={normalized} />,
    );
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
});
