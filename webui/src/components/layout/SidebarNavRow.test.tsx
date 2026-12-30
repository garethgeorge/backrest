import React from "react";
import { fireEvent, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { FiFolder } from "react-icons/fi";
import { renderWithProviders } from "../../test/render";
import { SidebarNavRow } from "./SidebarNavRow";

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
