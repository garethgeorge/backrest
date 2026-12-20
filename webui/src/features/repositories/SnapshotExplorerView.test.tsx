import { screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { create } from "@bufbuild/protobuf";
import * as m from "../../paraglide/messages";
import { SnapshotExplorerView } from "./SnapshotExplorerView";
import { App } from "../../app/App";
import { renderWithProviders } from "../../test/render";
import {
  makeConfig,
  makeRepo,
  makePlan,
  connectError,
  Code,
} from "../../test/proto";
import { backrestService } from "../../api/client";
import { alerts } from "../../components/common/Alerts";
import {
  ResticSnapshotListSchema,
  ResticSnapshotSchema,
} from "../../../gen/ts/v1/restic_pb";
import {
  OperationListSchema,
  OperationSchema,
} from "../../../gen/ts/v1/operations_pb";

vi.mock("./SnapshotBrowser", () => ({
  SnapshotBrowser: ({
    repoId,
    snapshotId,
    snapshotOpId,
    planId,
  }: {
    repoId: string;
    snapshotId: string;
    snapshotOpId?: bigint;
    planId?: string;
  }) => (
    <div
      data-testid="snapshot-browser-stub"
      data-repo-id={repoId}
      data-snapshot-id={snapshotId}
      data-snapshot-op-id={snapshotOpId ? String(snapshotOpId) : ""}
      data-plan-id={planId ?? ""}
    />
  ),
}));

const makeSnapshot = (overrides: {
  id: string;
  unixTimeMs: bigint;
  hostname?: string;
  username?: string;
  paths?: string[];
  tags?: string[];
}) =>
  create(ResticSnapshotSchema, {
    id: overrides.id,
    unixTimeMs: overrides.unixTimeMs,
    hostname: overrides.hostname ?? "host-1",
    username: overrides.username ?? "alice",
    paths: overrides.paths ?? ["/home/alice/docs"],
    tags: overrides.tags ?? ["daily"],
  });

const config = makeConfig({
  repos: [
    makeRepo({ id: "repo-alpha", guid: "guid-alpha" }),
    makeRepo({ id: "repo-beta", guid: "guid-beta" }),
  ],
  plans: [makePlan({ id: "plan-docs", repo: "repo-alpha" })],
});

describe("SnapshotExplorerView", () => {
  it("shows empty state when no repositories are configured", async () => {
    renderWithProviders(<SnapshotExplorerView />, {
      config: makeConfig({ repos: [], plans: [] }),
    });

    expect(
      await screen.findByText(m.snapshot_explorer_no_repos_title()),
    ).toBeInTheDocument();
  });

  it("loads snapshots newest-first, selects the latest, and resolves snapshotOpId", async () => {
    const olderSnap = makeSnapshot({
      id: "11111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
      unixTimeMs: 1700000000000n,
      paths: ["/data/older"],
      tags: ["archive"],
    });
    const newerSnap = makeSnapshot({
      id: "22222222bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
      unixTimeMs: 1700100000000n,
      paths: ["/data/newer"],
      tags: ["daily"],
    });

    vi.mocked(backrestService.listSnapshots).mockResolvedValue(
      create(ResticSnapshotListSchema, {
        snapshots: [olderSnap, newerSnap],
      }),
    );
    vi.mocked(backrestService.getOperations).mockResolvedValue(
      create(OperationListSchema, {
        operations: [
          create(OperationSchema, {
            id: 42n,
            planId: "plan-docs",
            op: {
              case: "operationIndexSnapshot",
              value: { snapshot: newerSnap },
            },
          }),
        ],
      }),
    );

    const { user } = renderWithProviders(<SnapshotExplorerView />, {
      config,
      route: "/snapshots",
    });

    await waitFor(() => {
      const browser = screen.getByTestId("snapshot-browser-stub");
      expect(browser).toHaveAttribute("data-repo-id", "repo-alpha");
      expect(browser).toHaveAttribute("data-snapshot-id", newerSnap.id);
      expect(browser).toHaveAttribute("data-snapshot-op-id", "42");
      expect(browser).toHaveAttribute("data-plan-id", "plan-docs");
    });

    // Clicking the older snapshot updates SnapshotBrowser
    await user.click(screen.getByTestId("snapshot-item-11111111"));

    await waitFor(() => {
      expect(screen.getByTestId("snapshot-browser-stub")).toHaveAttribute(
        "data-snapshot-id",
        olderSnap.id,
      );
    });
  });

  it("filters snapshots by search query and supports refreshing", async () => {
    const snapA = makeSnapshot({
      id: "aaaaaaaa11111111111111111111111111111111111111111111111111111111",
      unixTimeMs: 1700100000000n,
      paths: ["/var/www"],
      tags: ["web"],
    });
    const snapB = makeSnapshot({
      id: "bbbbbbbb22222222222222222222222222222222222222222222222222222222",
      unixTimeMs: 1700000000000n,
      paths: ["/etc/nginx"],
      tags: ["config"],
    });

    vi.mocked(backrestService.listSnapshots).mockResolvedValue(
      create(ResticSnapshotListSchema, { snapshots: [snapA, snapB] }),
    );

    const { user } = renderWithProviders(<SnapshotExplorerView />, {
      config,
      route: "/snapshots",
    });

    await screen.findByTestId("snapshot-item-aaaaaaaa");
    expect(screen.getByTestId("snapshot-item-bbbbbbbb")).toBeInTheDocument();

    const searchInput = screen.getByTestId("snapshot-explorer-search");
    await user.type(searchInput, "nginx");

    expect(
      screen.queryByTestId("snapshot-item-aaaaaaaa"),
    ).not.toBeInTheDocument();
    expect(screen.getByTestId("snapshot-item-bbbbbbbb")).toBeInTheDocument();

    const callsBefore = vi.mocked(backrestService.listSnapshots).mock.calls
      .length;
    await user.click(screen.getByTestId("snapshot-explorer-refresh"));
    await waitFor(() => {
      expect(
        vi.mocked(backrestService.listSnapshots).mock.calls.length,
      ).toBeGreaterThan(callsBefore);
    });
  });

  it("shows an error alert when listing snapshots fails", async () => {
    vi.mocked(backrestService.listSnapshots).mockRejectedValue(
      connectError(Code.Internal, "repo locked"),
    );
    const errorSpy = vi.spyOn(alerts, "error");

    renderWithProviders(<SnapshotExplorerView />, {
      config,
      route: "/snapshots",
    });

    await waitFor(() => {
      expect(errorSpy).toHaveBeenCalledWith(
        m.snapshot_explorer_failed_to_load({ message: "[internal] repo locked" }),
      );
    });
  });

  it("is accessible from the left sidebar menu in App", async () => {
    vi.mocked(backrestService.getConfig).mockResolvedValue(config);
    vi.mocked(backrestService.listSnapshots).mockResolvedValue(
      create(ResticSnapshotListSchema, { snapshots: [] }),
    );

    const { user } = renderWithProviders(<App />, {
      config,
      statefulConfig: true,
      route: "/getting-started",
    });

    const menuItem = await screen.findByTestId(
      "sidebar-item-snapshot-explorer",
    );
    expect(menuItem).toHaveTextContent(m.app_menu_snapshot_explorer());

    await user.click(menuItem);

    expect(
      await screen.findByText(m.snapshot_explorer_no_snapshots_title()),
    ).toBeInTheDocument();
  });
});
