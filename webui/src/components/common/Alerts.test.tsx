import { afterEach, describe, expect, it, vi } from "vitest";
import { toaster } from "../ui/toaster";
import { alerts } from "./Alerts";

afterEach(() => toaster.dismiss());

describe("alerts.error", () => {
  it("creates a persistent toast that does not auto-dismiss", () => {
    const createSpy = vi.spyOn(toaster, "create");
    alerts.error("something broke");
    expect(createSpy).toHaveBeenCalledWith(
      expect.objectContaining({ type: "error", duration: Infinity }),
    );
    createSpy.mockRestore();
  });

  it("still honors an explicitly supplied duration", () => {
    const createSpy = vi.spyOn(toaster, "create");
    alerts.error("something broke", 10_000);
    expect(createSpy).toHaveBeenCalledWith(
      expect.objectContaining({ type: "error", duration: 10_000 }),
    );
    createSpy.mockRestore();
  });
});
