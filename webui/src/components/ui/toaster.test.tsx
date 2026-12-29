import { act, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { FormModal } from "../common/FormModal";
import { alerts } from "../common/Alerts";
import { renderWithProviders } from "../../test/render";

const waitForDialogEffects = () =>
  act(
    () =>
      new Promise<void>((resolve) =>
        requestAnimationFrame(() =>
          requestAnimationFrame(() => setTimeout(resolve, 30)),
        ),
      ),
  );

describe("Toaster", () => {
  it("sets pointer-events: auto and omits container tabindex on toast root over an open modal dialog", async () => {
    renderWithProviders(
      <FormModal isOpen={true} onClose={vi.fn()} title="Modal With Toast">
        <input data-testid="modal-input" defaultValue="value" />
      </FormModal>,
    );

    await screen.findByRole("dialog");
    await waitForDialogEffects();

    // Zag's dismissable layer disables pointer events on document.body while a
    // modal dialog is open.
    expect(document.body.style.pointerEvents).toBe("none");

    act(() => {
      alerts.error("failed to initialize repo: connection refused");
    });

    const title = await screen.findByText(/connection refused/);
    const root = title.closest(
      '[data-scope="toast"][data-part="root"]',
    ) as HTMLElement;
    const group = title.closest(
      '[data-scope="toast"][data-part="group"]',
    ) as HTMLElement;

    expect(root).toBeInTheDocument();
    expect(group).toBeInTheDocument();

    // Toast root overrides body's pointer-events: none via its own Chakra class
    // (verified even without Zag's inline pointerEvents style), while the outer
    // group wrapper inherits pointer-events: none so empty space stays pass-through.
    expect(getComputedStyle(group).pointerEvents).toBe("none");
    expect(getComputedStyle(root).pointerEvents).toBe("auto");
    root.style.pointerEvents = "";
    expect(getComputedStyle(root).pointerEvents).toBe("auto");

    // Text inside the toast remains selectable, and omitting tabindex on the
    // toast containers prevents mousedown text selection from firing focusin
    // into the dialog's focus trap.
    expect(getComputedStyle(title).userSelect).toBe("text");
    expect(group).not.toHaveAttribute("tabindex");
    expect(root).not.toHaveAttribute("tabindex");
  });

  it("allows dismissing a toast via its close button while a modal dialog is open", async () => {
    const { user } = renderWithProviders(
      <FormModal isOpen={true} onClose={vi.fn()} title="Modal With Toast">
        <div>modal body</div>
      </FormModal>,
    );

    await screen.findByRole("dialog");
    await waitForDialogEffects();

    act(() => {
      alerts.error("dismissable error toast");
    });

    const title = await screen.findByText(/dismissable error toast/);
    const root = title.closest(
      '[data-scope="toast"][data-part="root"]',
    ) as HTMLElement;
    const closeBtn = root.querySelector(
      '[data-scope="toast"][data-part="close-trigger"]',
    ) as HTMLButtonElement;
    expect(closeBtn).toBeInTheDocument();

    await user.click(closeBtn);

    await waitFor(() => {
      expect(root).toHaveAttribute("data-state", "closed");
      expect(getComputedStyle(root).pointerEvents).toBe("none");
    });
  });
});
