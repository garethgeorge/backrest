import { screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { OperationStatus } from "../../../gen/ts/v1/operations_pb";
import type { OpSelector } from "../../../gen/ts/v1/service_pb";
import { useResourceStatus } from "../../api/resourceStatus";
import { renderWithProviders } from "../../test/render";
import * as m from "../../paraglide/messages";
import { IconForResource } from "./SidebarNavRow";

vi.mock("../../api/resourceStatus", () => ({
  useResourceStatus: vi.fn(),
}));

const selector = {} as OpSelector;

describe("IconForResource", () => {
  beforeEach(() => {
    vi.mocked(useResourceStatus).mockReset();
  });

  it("shows the manual-only pause icon for a successful plan with scheduling disabled", () => {
    vi.mocked(useResourceStatus).mockReturnValue(OperationStatus.STATUS_SUCCESS);

    renderWithProviders(<IconForResource selector={selector} manualOnly />);

    expect(screen.getByTitle(m.plan_manual_only_label())).toBeInTheDocument();
  });

  it("keeps the plain success check when scheduling is enabled", () => {
    vi.mocked(useResourceStatus).mockReturnValue(OperationStatus.STATUS_SUCCESS);

    renderWithProviders(<IconForResource selector={selector} />);

    expect(
      screen.queryByTitle(m.plan_manual_only_label()),
    ).not.toBeInTheDocument();
  });

  it.each([
    ["error", OperationStatus.STATUS_ERROR],
    ["warning", OperationStatus.STATUS_WARNING],
    ["in progress", OperationStatus.STATUS_INPROGRESS],
    ["pending", OperationStatus.STATUS_PENDING],
    ["user cancelled", OperationStatus.STATUS_USER_CANCELLED],
  ])(
    "does not replace the %s status icon with the manual-only icon",
    (_name, status) => {
      vi.mocked(useResourceStatus).mockReturnValue(status);

      renderWithProviders(<IconForResource selector={selector} manualOnly />);

      expect(
        screen.queryByTitle(m.plan_manual_only_label()),
      ).not.toBeInTheDocument();
    },
  );
});
