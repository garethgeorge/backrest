import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import * as m from "../../paraglide/messages";
import { alerts } from "./Alerts";
import { FormModal } from "./FormModal";
import { renderWithProviders } from "../../test/render";

// Zag's dismissable-layer wires outside-click detection through two deferred
// requestAnimationFrame ticks plus a setTimeout(0) capture-phase pointerdown
// listener on document; wait for registration before dispatching pointerDown.
const waitForInteractOutsideReady = () =>
  act(
    () =>
      new Promise<void>((resolve) =>
        requestAnimationFrame(() =>
          requestAnimationFrame(() => setTimeout(resolve, 20)),
        ),
      ),
  );

describe("FormModal", () => {
  it("renders title, children, and footer in a portal dialog when open", async () => {
    renderWithProviders(
      <FormModal
        isOpen={true}
        onClose={vi.fn()}
        title="My Form Title"
        footer={<button>Save</button>}
      >
        <div>form body content</div>
      </FormModal>,
    );

    expect(await screen.findByText("My Form Title")).toBeInTheDocument();
    expect(screen.getByText("form body content")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save" })).toBeInTheDocument();
  });

  it("does not render its content when isOpen is false", () => {
    renderWithProviders(
      <FormModal isOpen={false} onClose={vi.fn()} title="Hidden Title">
        <div>hidden body</div>
      </FormModal>,
    );

    expect(screen.queryByText("Hidden Title")).not.toBeInTheDocument();
    expect(screen.queryByText("hidden body")).not.toBeInTheDocument();
  });

  it("calls onClose when the close trigger is clicked", async () => {
    const onClose = vi.fn();
    const { user } = renderWithProviders(
      <FormModal isOpen={true} onClose={onClose} title="Closable">
        <div>body</div>
      </FormModal>,
    );

    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("Closable");
    const closeButton = within(dialog).getByRole("button", {
      name: m.button_close(),
    });
    await user.click(closeButton);

    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("hides the close trigger and ignores Escape when closable is false", async () => {
    const onClose = vi.fn();
    const { user } = renderWithProviders(
      <FormModal
        isOpen={true}
        onClose={onClose}
        title="Locked Modal"
        closable={false}
      >
        <div>body</div>
      </FormModal>,
    );

    const dialog = await screen.findByRole("dialog");
    expect(
      within(dialog).queryByRole("button", { name: m.button_close() }),
    ).not.toBeInTheDocument();

    await user.keyboard("{Escape}");
    expect(onClose).not.toHaveBeenCalled();
  });

  it("defaults closeOnInteractOutside to false so outside clicks do not dismiss editing modals", async () => {
    const onClose = vi.fn();
    renderWithProviders(
      <FormModal isOpen={true} onClose={onClose} title="Default Modal">
        <div>body</div>
      </FormModal>,
    );

    await screen.findByRole("dialog");
    await waitForInteractOutsideReady();

    const backdrop = document.querySelector(
      '[data-part="backdrop"]',
    ) as HTMLElement;
    expect(backdrop).toBeInTheDocument();
    fireEvent.pointerDown(backdrop);

    await waitForInteractOutsideReady();
    expect(onClose).not.toHaveBeenCalled();
  });

  it("closes on outside click when closeOnInteractOutside is true", async () => {
    const onClose = vi.fn();
    renderWithProviders(
      <FormModal
        isOpen={true}
        onClose={onClose}
        title="Read-Only Modal"
        closeOnInteractOutside={true}
      >
        <div>body</div>
      </FormModal>,
    );

    await screen.findByRole("dialog");
    await waitForInteractOutsideReady();

    const backdrop = document.querySelector(
      '[data-part="backdrop"]',
    ) as HTMLElement;
    expect(backdrop).toBeInTheDocument();
    fireEvent.pointerDown(backdrop);

    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
  });

  it("does not close when interacting with a toast even if closeOnInteractOutside is true", async () => {
    const onClose = vi.fn();
    renderWithProviders(
      <FormModal
        isOpen={true}
        onClose={onClose}
        title="Read-Only Modal"
        closeOnInteractOutside={true}
      >
        <div>body</div>
      </FormModal>,
    );

    await screen.findByRole("dialog");
    await waitForInteractOutsideReady();

    act(() => {
      alerts.error("toast over close-on-outside modal");
    });

    const toastTitle = await screen.findByText(
      /toast over close-on-outside modal/,
    );
    const toastRoot = toastTitle.closest(
      '[data-scope="toast"][data-part="root"]',
    ) as HTMLElement;
    const toastClose = toastRoot.querySelector(
      '[data-scope="toast"][data-part="close-trigger"]',
    ) as HTMLElement;

    // Clicking inside the toast body or its close trigger must not dismiss the modal.
    fireEvent.pointerDown(toastTitle);
    fireEvent.pointerDown(toastClose);
    await waitForInteractOutsideReady();
    expect(onClose).not.toHaveBeenCalled();

    // Clicking the backdrop outside the toast still dismisses the modal.
    const backdrop = document.querySelector(
      '[data-part="backdrop"]',
    ) as HTMLElement;
    expect(backdrop).toBeInTheDocument();
    fireEvent.pointerDown(backdrop);
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
  });
});
