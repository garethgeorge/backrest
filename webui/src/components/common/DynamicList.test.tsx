import React, { useState } from "react";
import { screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import * as m from "../../paraglide/messages";
import { DynamicList } from "./DynamicList";
import { renderWithProviders } from "../../test/render";

// NOTE: drag-to-reorder (dnd-kit's PointerSensor + DragEndEvent) relies on
// browser pointer-event geometry that jsdom does not implement, so reordering
// via drag is intentionally not exercised here. The add/remove/edit paths
// below cover the same onUpdate contract without needing real drag gestures.

describe("DynamicList", () => {
  it("renders one input per item plus an Add control", () => {
    const onUpdate = vi.fn();
    renderWithProviders(
      <DynamicList label="Paths" items={["a", "b"]} onUpdate={onUpdate} />,
    );

    const inputs = screen.getAllByRole("textbox");
    expect(inputs).toHaveLength(2);
    expect(inputs[0]).toHaveValue("a");
    expect(inputs[1]).toHaveValue("b");
    expect(
      screen.getByRole("button", { name: m.add_plan_modal_field_add() }),
    ).toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: "Remove" })).toHaveLength(2);
  });

  it("appends an empty item and calls onUpdate when the Add control is clicked", async () => {
    const onUpdate = vi.fn();
    const { user } = renderWithProviders(
      <DynamicList label="Paths" items={["a", "b"]} onUpdate={onUpdate} />,
    );

    await user.click(
      screen.getByRole("button", { name: m.add_plan_modal_field_add() }),
    );

    expect(onUpdate).toHaveBeenCalledTimes(1);
    expect(onUpdate).toHaveBeenCalledWith(["a", "b", ""]);
  });

  it("removes the targeted item and calls onUpdate with the item excluded", async () => {
    const onUpdate = vi.fn();
    const { user } = renderWithProviders(
      <DynamicList label="Paths" items={["a", "b", "c"]} onUpdate={onUpdate} />,
    );

    const removeButtons = screen.getAllByRole("button", { name: "Remove" });
    await user.click(removeButtons[1]); // remove "b"

    expect(onUpdate).toHaveBeenCalledTimes(1);
    expect(onUpdate).toHaveBeenCalledWith(["a", "c"]);
  });

  it("propagates edits typed into an item's input through onUpdate", async () => {
    const onUpdate = vi.fn();
    const { user } = renderWithProviders(
      <DynamicList label="Paths" items={["a", "b"]} onUpdate={onUpdate} />,
    );

    const inputs = screen.getAllByRole("textbox");
    await user.type(inputs[0], "x");

    // Each keystroke fires onChange against the original `items` prop (it does
    // not update local state), so the last call reflects "a" + "x" typed once.
    expect(onUpdate).toHaveBeenCalledWith(["ax", "b"]);
  });

  it("syncs rendered items when external state appends or shrinks items", async () => {
    const ExternalHarness = () => {
      const [items, setItems] = useState(["a"]);
      return (
        <>
          <DynamicList label="Paths" items={items} onUpdate={setItems} />
          <button type="button" onClick={() => setItems(["a", "b", "c"])}>
            expand
          </button>
          <button type="button" onClick={() => setItems(["a"])}>
            shrink
          </button>
        </>
      );
    };

    const { user } = renderWithProviders(<ExternalHarness />);
    expect(screen.getAllByRole("textbox")).toHaveLength(1);

    await user.click(screen.getByRole("button", { name: "expand" }));
    const expanded = screen.getAllByRole("textbox");
    expect(expanded).toHaveLength(3);
    expect(expanded[2]).toHaveValue("c");

    await user.click(screen.getByRole("button", { name: "shrink" }));
    expect(screen.getAllByRole("textbox")).toHaveLength(1);
  });

  it("renders secret reference hints below items only when showSecretRefHint is enabled", () => {
    const { unmount } = renderWithProviders(
      <DynamicList
        label="Env"
        items={["KEY=${SECRET_VAL}"]}
        onUpdate={vi.fn()}
        testId="env-list"
      />,
    );
    expect(screen.queryByTestId("env-list-secret-hint-0")).not.toBeInTheDocument();

    unmount();
    renderWithProviders(
      <DynamicList
        label="Env"
        items={["KEY=${SECRET_VAL}"]}
        onUpdate={vi.fn()}
        showSecretRefHint
        testId="env-list"
      />,
    );
    expect(screen.getByTestId("env-list-secret-hint-0")).toHaveTextContent(
      "Env: SECRET_VAL",
    );
  });

  it("renders warning and error feedback from validateItem with aria attributes", () => {
    renderWithProviders(
      <DynamicList
        label="Values"
        items={["warn", "err", "ok"]}
        onUpdate={vi.fn()}
        validateItem={(value) => {
          if (value === "warn") {
            return { severity: "warning", message: "trim me" };
          }
          if (value === "err") {
            return { severity: "error", message: "bad value" };
          }
          return null;
        }}
      />,
    );

    const inputs = screen.getAllByRole("textbox");
    expect(inputs[0]).toHaveAccessibleDescription("trim me");
    expect(inputs[0]).not.toHaveAttribute("aria-invalid", "true");
    expect(screen.getByText("trim me")).toHaveAttribute("role", "status");

    expect(inputs[1]).toHaveAccessibleDescription("bad value");
    expect(inputs[1]).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByText("bad value")).toHaveAttribute("role", "alert");

    expect(inputs[2]).not.toHaveAccessibleDescription();
    expect(inputs[2]).not.toHaveAttribute("aria-invalid");
  });
});
