import React from "react";
import { fireEvent, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { FiFolder } from "react-icons/fi";
import { OperationStatus } from "../../../gen/ts/v1/operations_pb";
import type { OpSelector } from "../../../gen/ts/v1/service_pb";
import { useResourceStatus } from "../../api/resourceStatus";
import { renderWithProviders } from "../../test/render";
import * as m from "../../paraglide/messages";
import { IconForResource, SidebarNavRow } from "./SidebarNavRow";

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

describe("SidebarNavRow", () => {
  it("blurs the edit button on pointer click but preserves focus on keyboard activation", () => {
    const onEdit = vi.fn();
    renderWithProviders(
      <SidebarNavRow
        icon={<FiFolder />}
        label="local-archive"
        active={false}
        onClick={vi.fn()}
        onEdit={onEdit}
        editLabel="Edit repo"
      />,
    );

    const editBtn = screen.getByRole("button", { name: "Edit repo" });

    // Pointer click (detail > 0) blurs before invoking onEdit so modal close
    // does not restore a lingering :focus-visible outline on the hover button.
    editBtn.focus();
    expect(editBtn).toHaveFocus();
    fireEvent.click(editBtn, { detail: 1 });
    expect(onEdit).toHaveBeenCalledTimes(1);
    expect(editBtn).not.toHaveFocus();

    // Keyboard activation (detail === 0) retains focus for accessible return.
    editBtn.focus();
    fireEvent.click(editBtn, { detail: 0 });
    expect(onEdit).toHaveBeenCalledTimes(2);
    expect(editBtn).toHaveFocus();
  });
});
