import React, { useEffect } from "react";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { create } from "@bufbuild/protobuf";
import * as m from "../../paraglide/messages";
import { AddPlanModal } from "./AddPlanModal";
import { renderWithProviders } from "../../test/render";
import { makeCapabilities, makeConfig, makePlan, makeRepo } from "../../test/proto";
import { backrestService, backrestUIService } from "../../api/client";
import { alerts } from "../../components/common/Alerts";
import { useShowModal } from "../../components/common/ModalManager";
import { StringListSchema } from "../../../gen/ts/types/value_pb";
import type { CapabilitiesResponse } from "../../../gen/ts/v1/uiservice_pb";
import {
  HookSchema,
  Hook_Edge,
  Hook_Scope,
  type Config,
  type Plan,
} from "../../../gen/ts/v1/config_pb";

// --- Harness -----------------------------------------------------------------
// AddPlanModal closes itself by calling showModal(null). Rendering it through the
// ModalManager (rather than directly) makes that call actually unmount the modal,
// so "modal closes" can be asserted via the title disappearing from the DOM.
const ModalHarness = (props: {
  template: Plan | null;
  onSaveOverride?: (plan: Plan) => Promise<void>;
}) => {
  const showModal = useShowModal();
  useEffect(() => {
    showModal(
      <AddPlanModal
        template={props.template}
        onSaveOverride={props.onSaveOverride}
      />,
    );
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  return null;
};

const newUser = () => userEvent.setup({ pointerEventsCheck: 0 });

const renderModal = (opts: {
  config: Config;
  template?: Plan | null;
  onSaveOverride?: (plan: Plan) => Promise<void>;
  capabilities?: CapabilitiesResponse | null;
}) =>
  renderWithProviders(
    <ModalHarness
      template={opts.template ?? null}
      onSaveOverride={opts.onSaveOverride}
    />,
    { config: opts.config, capabilities: opts.capabilities },
  );

// --- Field helpers -----------------------------------------------------------
const nameInput = (config: Config): HTMLElement =>
  screen.getByPlaceholderText("plan" + (config.plans.length + 1));

const typeName = async (
  user: ReturnType<typeof newUser>,
  config: Config,
  value: string,
) => {
  const input = nameInput(config);
  await user.clear(input);
  await user.type(input, value);
};

const selectRepo = async (user: ReturnType<typeof newUser>, repoId = "r1") => {
  // The Select trigger's accessible name comes from its enclosing Field label.
  const trigger = screen.getByRole("combobox", {
    name: m.add_plan_modal_field_repository(),
  });
  await user.click(trigger);
  const option = await screen.findByRole("option", { name: repoId });
  await user.click(option);
};

const addPath = async (user: ReturnType<typeof newUser>, path: string) => {
  // The first "Add" button belongs to the (first) paths DynamicList.
  const addButtons = screen.getAllByRole("button", {
    name: m.add_plan_modal_field_add(),
  });
  await user.click(addButtons[0]);
  const input = await screen.findByPlaceholderText(
    m.add_plan_modal_field_paths(),
  );
  // Paste rather than type: the URIAutocomplete is a controlled combobox and
  // per-keystroke typing races with its re-render, dropping characters.
  input.focus();
  await user.paste(path);
  await waitFor(() =>
    expect(
      screen.getByPlaceholderText(m.add_plan_modal_field_paths()),
    ).toHaveValue(path),
  );
};

const submit = async (user: ReturnType<typeof newUser>) => {
  const button = screen.getByRole("button", {
    name: m.add_plan_modal_button_submit(),
  });
  await user.click(button);
};

const configWithRepo = (extra?: Parameters<typeof makeConfig>[0]) =>
  makeConfig({
    repos: [makeRepo({ id: "r1", guid: "g1" })],
    ...extra,
  });

describe("AddPlanModal", () => {
  beforeEach(() => {
    // The paths field uses URIAutocomplete which calls pathAutocomplete while
    // typing; give it a resolving stub so keystrokes don't throw.
    vi.mocked(backrestUIService.pathAutocomplete).mockResolvedValue(
      create(StringListSchema, {}),
    );
  });

  it("renders the create-mode form (name, repo select, paths, submit)", async () => {
    const config = configWithRepo();
    renderModal({ config });

    expect(
      await screen.findByText(m.app_menu_add_plan()),
    ).toBeInTheDocument();
    // Plan name input (placeholder derives from existing plan count).
    expect(screen.getByPlaceholderText("plan1")).toBeInTheDocument();
    // Repo select shows its placeholder before a choice is made.
    expect(
      screen.getByText(m.add_plan_modal_field_repository_select()),
    ).toBeInTheDocument();
    // Paths section label.
    expect(
      screen.getByText(m.add_plan_modal_field_paths()),
    ).toBeInTheDocument();
    // Submit button.
    expect(
      screen.getByRole("button", { name: m.add_plan_modal_button_submit() }),
    ).toBeInTheDocument();
  });

  it("lets the user pick a repository from the (portalled) select", async () => {
    const config = configWithRepo();
    renderModal({ config });
    const user = newUser();

    await screen.findByText(m.app_menu_add_plan());
    // Before selection, the placeholder is visible.
    expect(
      screen.getByText(m.add_plan_modal_field_repository_select()),
    ).toBeInTheDocument();

    await selectRepo(user, "r1");

    // After selection the placeholder is replaced by the chosen repo id.
    await waitFor(() => {
      expect(
        screen.queryByText(m.add_plan_modal_field_repository_select()),
      ).not.toBeInTheDocument();
    });
    expect(screen.getAllByText("r1").length).toBeGreaterThan(0);
  });

  it("blocks submit for an invalid plan id (namePattern) and never calls setConfig", async () => {
    const config = configWithRepo();
    const { setConfig } = renderModal({ config });
    const user = newUser();
    const errorSpy = vi.spyOn(alerts, "error");

    await screen.findByText(m.app_menu_add_plan());
    await typeName(user, config, "bad name"); // space fails namePattern
    await submit(user);

    await waitFor(() => expect(errorSpy).toHaveBeenCalled());
    const [content] = errorSpy.mock.calls[errorSpy.mock.calls.length - 1];
    expect(String(content)).toContain(
      m.settings_auth_name_pattern(),
    );
    expect(backrestService.setConfig).not.toHaveBeenCalled();
    expect(setConfig).not.toHaveBeenCalled();
  });

  it("blocks submit for a duplicate plan id already in the config", async () => {
    const config = configWithRepo({
      plans: [makePlan({ id: "dup", repo: "r1" })],
    });
    renderModal({ config });
    const user = newUser();
    const errorSpy = vi.spyOn(alerts, "error");

    await screen.findByText(m.app_menu_add_plan());
    await typeName(user, config, "dup");
    await submit(user);

    await waitFor(() => expect(errorSpy).toHaveBeenCalled());
    const [content] = errorSpy.mock.calls[errorSpy.mock.calls.length - 1];
    expect(String(content)).toContain(
      m.add_plan_modal_validation_plan_exists(),
    );
    expect(backrestService.setConfig).not.toHaveBeenCalled();
  });

  it("blocks submit when no repository is selected", async () => {
    const config = configWithRepo();
    renderModal({ config });
    const user = newUser();
    const errorSpy = vi.spyOn(alerts, "error");

    await screen.findByText(m.app_menu_add_plan());
    await typeName(user, config, "valid-plan");
    await submit(user); // repo left empty

    await waitFor(() => expect(errorSpy).toHaveBeenCalled());
    const [content] = errorSpy.mock.calls[errorSpy.mock.calls.length - 1];
    expect(String(content)).toContain(
      m.add_plan_modal_validation_repository_required(),
    );
    expect(backrestService.setConfig).not.toHaveBeenCalled();
  });

  it("creates a plan: appends to config.plans, saves, and closes", async () => {
    const config = configWithRepo();
    vi.mocked(backrestService.setConfig).mockImplementation(
      async (c: any) => c,
    );
    const { setConfig } = renderModal({ config });
    const user = newUser();

    await screen.findByText(m.app_menu_add_plan());
    await typeName(user, config, "my-plan");
    await selectRepo(user, "r1");
    await addPath(user, "/foo");
    await submit(user);

    await waitFor(() =>
      expect(backrestService.setConfig).toHaveBeenCalledTimes(1),
    );
    const savedConfig = vi.mocked(backrestService.setConfig).mock
      .calls[0][0] as Config;
    expect(savedConfig.plans).toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          id: "my-plan",
          repo: "r1",
          paths: ["/foo"],
        }),
      ]),
    );
    // Context setConfig receives the resolved (server) config.
    expect(setConfig).toHaveBeenCalledWith(savedConfig);
    // Modal closes on success.
    await waitFor(() =>
      expect(
        screen.queryByText(m.app_menu_add_plan()),
      ).not.toBeInTheDocument(),
    );
  });

  it("edit mode: prefills fields, keeps id immutable, and replaces (not appends) the plan", async () => {
    const plan = makePlan({ id: "p1", repo: "r1", paths: ["/existing"] });
    const config = configWithRepo({ plans: [plan] });
    vi.mocked(backrestService.setConfig).mockImplementation(
      async (c: any) => c,
    );
    const { setConfig } = renderModal({ config, template: plan });
    const user = newUser();

    // Update-mode title + prefilled, disabled id input.
    expect(
      await screen.findByText(m.add_plan_modal_title_update()),
    ).toBeInTheDocument();
    const idInput = screen.getByDisplayValue("p1");
    expect(idInput).toBeDisabled();
    // Repo shown as the prefilled value.
    expect(screen.getAllByText("r1").length).toBeGreaterThan(0);

    await submit(user);

    await waitFor(() =>
      expect(backrestService.setConfig).toHaveBeenCalledTimes(1),
    );
    const savedConfig = vi.mocked(backrestService.setConfig).mock
      .calls[0][0] as Config;
    // Replaced in place: length unchanged, same id present.
    expect(savedConfig.plans).toHaveLength(1);
    expect(savedConfig.plans[0].id).toBe("p1");
    expect(setConfig).toHaveBeenCalledWith(savedConfig);
  });

  it("calls onSaveOverride with the built plan and does NOT call backrestService.setConfig", async () => {
    const config = configWithRepo();
    const onSaveOverride = vi.fn(async () => {});
    renderModal({ config, onSaveOverride });
    const user = newUser();

    await screen.findByText(m.app_menu_add_plan());
    await typeName(user, config, "ov-plan");
    await selectRepo(user, "r1");
    await addPath(user, "/bar");
    await submit(user);

    await waitFor(() => expect(onSaveOverride).toHaveBeenCalledTimes(1));
    expect(onSaveOverride).toHaveBeenCalledWith(
      expect.objectContaining({ id: "ov-plan", repo: "r1", paths: ["/bar"] }),
    );
    expect(backrestService.setConfig).not.toHaveBeenCalled();
    // Modal still closes after the override resolves.
    await waitFor(() =>
      expect(
        screen.queryByText(m.app_menu_add_plan()),
      ).not.toBeInTheDocument(),
    );
  });

  it("surfaces an error and keeps the modal open when setConfig rejects", async () => {
    const config = configWithRepo();
    vi.mocked(backrestService.setConfig).mockRejectedValue(
      new Error("save boom"),
    );
    const { setConfig } = renderModal({ config });
    const user = newUser();
    const errorSpy = vi.spyOn(alerts, "error");

    await screen.findByText(m.app_menu_add_plan());
    await typeName(user, config, "my-plan");
    await selectRepo(user, "r1");
    await addPath(user, "/foo");
    await submit(user);

    await waitFor(() => expect(errorSpy).toHaveBeenCalled());
    // Backend was called, but the context config was never updated...
    expect(backrestService.setConfig).toHaveBeenCalledTimes(1);
    expect(setConfig).not.toHaveBeenCalled();
    // ...and the modal remains open.
    expect(screen.getByText(m.app_menu_add_plan())).toBeInTheDocument();
  });

  it("warns about outer whitespace without changing paths or excludes", async () => {
    const plan = makePlan({
      id: "p1",
      repo: "r1",
      paths: ["/my files"],
      excludes: [" *.tmp"],
      iexcludes: ["*.LOG "],
    });
    const config = configWithRepo({ plans: [plan] });
    vi.mocked(backrestService.setConfig).mockImplementation(
      async (c) => c as Config,
    );
    renderModal({ config, template: plan });
    const user = newUser();
    const warning = m.add_plan_modal_whitespace_warning();

    await screen.findByText(m.add_plan_modal_title_update());
    const path = screen.getByDisplayValue("/my files");
    expect(path).not.toHaveAccessibleDescription(warning);
    expect(
      screen.getByPlaceholderText(m.add_plan_modal_field_excludes()),
    ).toHaveAccessibleDescription(warning);
    expect(
      screen.getByPlaceholderText(m.add_plan_modal_field_iexcludes()),
    ).toHaveAccessibleDescription(warning);

    path.focus();
    await user.paste(" ");
    expect(path).toHaveAccessibleDescription(warning);
    await user.keyboard("{Backspace}");
    expect(path).not.toHaveAccessibleDescription(warning);
    await user.paste(" ");
    await submit(user);

    await waitFor(() =>
      expect(backrestService.setConfig).toHaveBeenCalledTimes(1),
    );
    const saved = vi.mocked(backrestService.setConfig).mock.calls[0][0] as Config;
    expect(saved.plans[0].paths).toEqual(["/my files "]);
    expect(saved.plans[0].excludes).toEqual([" *.tmp"]);
    expect(saved.plans[0].iexcludes).toEqual(["*.LOG "]);
  });

  it("enables path autocompletion on Excludes and Case-insensitive Excludes inputs", async () => {
    vi.mocked(backrestUIService.pathAutocomplete).mockImplementation(
      async (req: any) => {
        if (req?.value === "/var/") {
          return create(StringListSchema, { values: ["log", "cache"] });
        }
        if (req?.value === "/tmp/") {
          return create(StringListSchema, { values: ["scratch"] });
        }
        return create(StringListSchema, { values: [] });
      },
    );
    vi.mocked(backrestService.setConfig).mockImplementation(async (c: any) => c);

    const config = configWithRepo();
    renderModal({ config });
    const user = newUser();

    await screen.findByText(m.app_menu_add_plan());
    await typeName(user, config, "excl-plan");
    await selectRepo(user, "r1");
    await addPath(user, "/home");

    const excludesGroup = screen.getByRole("group", {
      name: m.add_plan_modal_field_excludes(),
    });
    await user.click(
      within(excludesGroup).getByRole("button", {
        name: m.add_plan_modal_field_add(),
      }),
    );
    const excludesInput = within(excludesGroup).getByRole("combobox");
    await user.click(excludesInput);
    await user.paste("/var/");
    await waitFor(() => expect(excludesInput).toHaveValue("/var/"));
    await waitFor(() =>
      expect(backrestUIService.pathAutocomplete).toHaveBeenCalledWith({
        value: "/var/",
      }),
    );
    await user.click(await screen.findByRole("option", { name: "/var/log" }));
    expect(excludesInput).toHaveValue("/var/log");

    const iexcludesGroup = screen.getByRole("group", {
      name: m.add_plan_modal_field_iexcludes(),
    });
    await user.click(
      within(iexcludesGroup).getByRole("button", {
        name: m.add_plan_modal_field_add(),
      }),
    );
    const iexcludesInput = within(iexcludesGroup).getByRole("combobox");
    await user.click(iexcludesInput);
    await user.paste("/tmp/");
    await waitFor(() => expect(iexcludesInput).toHaveValue("/tmp/"));
    await waitFor(() =>
      expect(backrestUIService.pathAutocomplete).toHaveBeenCalledWith({
        value: "/tmp/",
      }),
    );
    await user.click(
      await screen.findByRole("option", { name: "/tmp/scratch" }),
    );
    expect(iexcludesInput).toHaveValue("/tmp/scratch");

    await submit(user);
    await waitFor(() =>
      expect(backrestService.setConfig).toHaveBeenCalledTimes(1),
    );
    const savedConfig = vi.mocked(backrestService.setConfig).mock
      .calls[0][0] as Config;
    expect(savedConfig.plans[0].excludes).toEqual(["/var/log"]);
    expect(savedConfig.plans[0].iexcludes).toEqual(["/tmp/scratch"]);
  });

  it("renders read-only view mode when configReadOnly is true while preserving JSON preview and close", async () => {
    const plan = makePlan({ id: "daily-plan", repo: "r1", paths: ["/data"] });
    const config = makeConfig({
      repos: [makeRepo({ id: "r1", guid: "g1" })],
      plans: [plan],
    });
    renderModal({
      config,
      template: plan,
      capabilities: makeCapabilities({ configReadOnly: true }),
    });
    const user = newUser();

    expect(
      await screen.findByText(m.add_plan_modal_title_view()),
    ).toBeInTheDocument();
    expect(
      screen.getByTestId("external-config-modal-banner"),
    ).toBeInTheDocument();
    expect(screen.queryByTestId("add-plan-submit")).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: m.add_plan_modal_button_delete() }),
    ).not.toBeInTheDocument();

    const nameEl = screen.getByTestId("add-plan-name");
    expect(nameEl.closest("fieldset")).toBeDisabled();

    await user.click(screen.getByText(m.add_plan_modal_preview_json()));
    expect(
      screen.getByText(
        (_, el) =>
          el?.tagName === "CODE" && /"id": "daily-plan"/.test(el.textContent ?? ""),
      ),
    ).toBeInTheDocument();

    const closeButtons = screen.getAllByRole("button", {
      name: m.button_close(),
    });
    expect(closeButtons.length).toBeGreaterThanOrEqual(1);
    await user.click(closeButtons[closeButtons.length - 1]);
    await waitFor(() =>
      expect(
        screen.queryByText(m.add_plan_modal_title_view()),
      ).not.toBeInTheDocument(),
    );
  });

  it("badges pending repos in the repository selector and displays a warning hint when selected", async () => {
    const config = makeConfig({
      repos: [
        makeRepo({ id: "active-repo", guid: "g1" }),
        makeRepo({ id: "pending-repo", guid: "" }),
      ],
    });
    renderModal({ config });
    const user = newUser();

    await screen.findByText(m.app_menu_add_plan());
    const trigger = screen.getByRole("combobox", {
      name: m.add_plan_modal_field_repository(),
    });
    await user.click(trigger);

    const activeOption = await screen.findByRole("option", {
      name: "active-repo",
    });
    expect(activeOption).not.toHaveTextContent(
      m.repo_badge_pending_initialization(),
    );

    const pendingOption = screen.getByRole("option", {
      name: new RegExp(
        `pending-repo.*${m.repo_badge_pending_initialization()}`,
      ),
    });
    expect(pendingOption).toBeInTheDocument();

    await user.click(pendingOption);

    const hint = await screen.findByTestId("add-plan-pending-repo-hint");
    expect(hint).toHaveTextContent(
      m.plan_repo_pending_banner({ repo: "pending-repo" }),
    );
  });

  it("allows sub-hourly plan when repo forget is scheduled, flags empty repo, and rejects bare --", async () => {
    const repo = makeRepo({ id: "r-forget", guid: "g1", forgetPolicy: { schedule: { schedule: { case: "cron", value: "0 2 * * *" } }, retention: { policy: { case: "policyKeepLastN", value: 10 } } } });
    const plan = makePlan({ id: "sub", repo: "r-forget", paths: ["/data"], schedule: { schedule: { case: "cron", value: "*/15 * * * *" } }, retention: { policy: { case: "policyTimeBucketed", value: { hourly: 24, daily: 30, monthly: 12, keepLastN: 0 } } } });
    vi.mocked(backrestService.setConfig).mockImplementation(async (c: any) => c);
    const { unmount } = renderModal({ config: makeConfig({ repos: [repo], plans: [plan] }), template: plan });
    const user = newUser();
    expect(await screen.findByText(m.add_plan_modal_retention_managed_by_repo())).toBeInTheDocument();
    await submit(user);
    await waitFor(() => expect(backrestService.setConfig).toHaveBeenCalledTimes(1));
    unmount();

    vi.mocked(backrestService.setConfig).mockClear();
    const errorSpy = vi.spyOn(alerts, "error");
    const cfg = configWithRepo();
    renderModal({ config: cfg });
    await screen.findByText(m.app_menu_add_plan());
    await typeName(user, cfg, "flag-plan");
    await submit(user);
    expect(await screen.findByText(m.add_plan_modal_validation_repository_required())).toBeInTheDocument();
    await selectRepo(user, "r1");
    await addPath(user, "/data");
    const flagsGroup = screen.getByRole("group", { name: m.add_plan_modal_field_backup_flags() });
    await user.click(within(flagsGroup).getByRole("button", { name: m.add_plan_modal_field_add() }));
    const flagInput = within(flagsGroup).getByRole("combobox");
    flagInput.focus();
    await user.paste("--");
    await submit(user);
    await waitFor(() => expect(errorSpy).toHaveBeenCalled());
    expect(backrestService.setConfig).not.toHaveBeenCalled();
    await user.clear(flagInput);
    flagInput.focus();
    await user.paste("  --one-file-system  ");
    await submit(user);
    await waitFor(() => expect(backrestService.setConfig).toHaveBeenCalledTimes(1));
  });

  it("shows Hooks nav badge, inherited repo hook note, and read-only hook inspection", async () => {
    const repo = makeRepo({
      id: "hooked-repo",
      guid: "g1",
      hooks: [
        create(HookSchema, {
          triggers: [{ scope: Hook_Scope.FLOW }],
          action: {
            case: "actionHealthchecks",
            value: { webhookUrl: "https://hc-ping.com/demo" },
          },
        }),
      ],
    });
    const plan = makePlan({
      id: "hooked-plan",
      repo: "hooked-repo",
      paths: ["/data"],
      hooks: [
        create(HookSchema, {
          triggers: [
            { scope: Hook_Scope.TASK_BACKUP, edges: [Hook_Edge.ENTER] },
          ],
          action: {
            case: "actionCommand",
            value: { command: "echo plan" },
          },
        }),
      ],
    });
    renderModal({
      config: makeConfig({ repos: [repo], plans: [plan] }),
      template: plan,
      capabilities: makeCapabilities({ configReadOnly: true }),
    });
    const user = newUser();

    expect(
      await screen.findByTestId("two-pane-nav-badge-hooks"),
    ).toHaveTextContent("1");
    expect(screen.getByTestId("hooks-inherited-repo-note")).toHaveTextContent(
      m.hooks_inherited_repo_one({ repo: "hooked-repo" }),
    );
    const toggle = screen.getByTestId("hook-row-toggle");
    expect(toggle).toBeEnabled();
    await user.click(toggle);
    expect(screen.getByTestId("hook-command").closest("fieldset")).toBeDisabled();
  });
});
