import { fireEvent, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { FiSettings } from "react-icons/fi";
import { describe, expect, it, vi } from "vitest";
import { renderWithProviders } from "../../test/render";
import { TwoPaneModal, TwoPaneSection, type SectionDef } from "./TwoPaneModal";

const SECTIONS: SectionDef[] = [{ id: "sec1", label: "One", icon: FiSettings }, { id: "sec2", label: "Two", icon: FiSettings }];

describe("TwoPaneModal", () => {
  it("disables Save while saving and attaches scroll-spy on open", async () => {
    const onSave = vi.fn();
    const { user, unmount } = renderWithProviders(
      <TwoPaneModal isOpen onClose={vi.fn()} title="S" sections={SECTIONS} dirty dirtyCount={1} saving onSave={onSave} saveTestId="save-btn">
        <TwoPaneSection id="sec1">B1</TwoPaneSection>
      </TwoPaneModal>,
    );
    const saveBtn = await screen.findByTestId("save-btn");
    expect(saveBtn).toBeDisabled();
    await user.click(saveBtn);
    expect(onSave).not.toHaveBeenCalled();
    unmount();
    const Harness = () => {
      const [open, setOpen] = useState(false);
      return (<><button onClick={() => setOpen(true)}>open</button><TwoPaneModal isOpen={open} onClose={() => setOpen(false)} title="S" sections={SECTIONS}><TwoPaneSection id="sec1">B1</TwoPaneSection><TwoPaneSection id="sec2">B2</TwoPaneSection></TwoPaneModal></>);
    };
    const h = renderWithProviders(<Harness />);
    await h.user.click(screen.getByRole("button", { name: "open" }));
    const sec2 = (await screen.findByText("B2")).closest('[data-section="sec2"]') as HTMLElement;
    Object.defineProperty(sec2, "offsetTop", { value: 300, configurable: true });
    sec2.parentElement!.scrollTop = 300;
    fireEvent.scroll(sec2.parentElement!);
    await waitFor(() => expect(screen.getByRole("button", { name: "Two" })).toHaveAttribute("aria-current", "step"));
  });
});
