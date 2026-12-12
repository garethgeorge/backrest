import { screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import * as m from "../../paraglide/messages";
import { RepoView } from "./RepoView";
import { renderWithProviders } from "../../test/render";
import { makeCapabilities, makeConfig, makeRepo } from "../../test/proto";

vi.mock("../operations/OperationListView", () => ({
  OperationListView: () => <div data-testid="operation-list-view-stub" />,
}));
vi.mock("../operations/OperationTreeView", () => ({
  OperationTreeView: () => <div data-testid="operation-tree-view-stub" />,
}));

const repo = makeRepo({ id: "test-repo", guid: "test-repo-guid" });
const config = makeConfig({ repos: [repo] });

const openActionsMenu = async (
  user: ReturnType<typeof renderWithProviders>["user"],
) => {
  const trigger = await screen.findByRole("button", { name: "More actions" });
  await user.click(trigger);
};

describe("RepoView", () => {
  it("shows Run Command menu item when run_command capability is allowed", async () => {
    const { user } = renderWithProviders(<RepoView repo={repo} />, {
      config,
      capabilities: makeCapabilities({
        security: {
          profile: "permissive",
          allowedCapabilities: ["run_command", "command_hooks", "notification_hooks"],
        },
      }),
    });

    await openActionsMenu(user);
    expect(
      await screen.findByRole("menuitem", { name: m.op_type_run_command() }),
    ).toBeInTheDocument();
  });

  it("hides Run Command menu item when run_command capability is denied", async () => {
    const { user } = renderWithProviders(<RepoView repo={repo} />, {
      config,
      capabilities: makeCapabilities({
        security: {
          profile: "hardened",
          allowedCapabilities: ["command_hooks", "notification_hooks", "docker_read"],
        },
      }),
    });

    await openActionsMenu(user);
    expect(
      await screen.findByRole("menuitem", { name: m.repo_button_prune() }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("menuitem", { name: m.op_type_run_command() }),
    ).not.toBeInTheDocument();
  });
});
