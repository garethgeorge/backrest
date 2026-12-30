import { screen, waitFor } from "@testing-library/react";
import { useEffect } from "react";
import { describe, expect, it, vi } from "vitest";
import { renderWithProviders } from "../../test/render";
import { HeavyAccordion } from "./HeavyAccordion";

describe("HeavyAccordion", () => {
  it("unmounts collapsed children and remounts on re-expand", async () => {
    const onMount = vi.fn();
    const onUnmount = vi.fn();
    const Child = () => {
      useEffect(() => { onMount(); return () => onUnmount(); }, []);
      return <div>Live log body</div>;
    };
    const { user } = renderWithProviders(
      <HeavyAccordion defaultExpanded={["logs"]} items={[{ key: "logs", label: "Output", children: <Child /> }]} />,
    );
    expect(onMount).toHaveBeenCalledTimes(1);
    await user.click(screen.getByRole("button", { name: "Output" }));
    await waitFor(() => expect(onUnmount).toHaveBeenCalledTimes(1));
    await user.click(screen.getByRole("button", { name: "Output" }));
    expect(await screen.findByText("Live log body")).toBeInTheDocument();
    expect(onMount).toHaveBeenCalledTimes(2);
  });
});
