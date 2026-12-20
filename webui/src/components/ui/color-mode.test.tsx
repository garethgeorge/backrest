import { fireEvent, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";
import { ColorModeButton } from "./color-mode";
import { renderWithProviders } from "../../test/render";
import {
  CUSTOM_STYLE_ELEMENT_ID,
  THEME_STORAGE_KEY,
} from "../../lib/theme";

describe("ColorModeButton theme menu", () => {
  beforeEach(() => {
    window.localStorage.clear();
    document.documentElement.removeAttribute("data-theme");
    document.getElementById(CUSTOM_STYLE_ELEMENT_ID)?.remove();
  });

  it("opens a theme selector menu from the Toggle color mode button and applies CSS themes", async () => {
    const { user } = renderWithProviders(<ColorModeButton />);

    const trigger = await screen.findByRole("button", {
      name: "Toggle color mode",
    });
    await user.click(trigger);

    const nordOption = await screen.findByTestId("theme-option-nord");
    await user.click(nordOption);

    expect(document.documentElement.getAttribute("data-theme")).toBe("nord");
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBe("nord");

    // Switching back to Light clears data-theme
    await user.click(trigger);
    const lightOption = await screen.findByTestId("theme-option-light");
    await user.click(lightOption);

    expect(document.documentElement.getAttribute("data-theme")).toBeNull();
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBe("light");
  });

  it("opens the Custom CSS modal and injects custom CSS on apply", async () => {
    const { user } = renderWithProviders(<ColorModeButton />);

    const trigger = await screen.findByRole("button", {
      name: "Toggle color mode",
    });
    await user.click(trigger);

    const customOption = await screen.findByTestId("theme-option-custom-css");
    await user.click(customOption);

    expect(await screen.findByText("Custom CSS Theme")).toBeInTheDocument();

    const toggle = screen.getByTestId("custom-css-enable-toggle");
    await user.click(toggle);

    const textarea = screen.getByTestId("custom-css-textarea");
    fireEvent.change(textarea, {
      target: { value: ":root { --backrest-header-bg: #112233; }" },
    });

    await user.click(screen.getByRole("button", { name: "Apply" }));

    const styleEl = document.getElementById(CUSTOM_STYLE_ELEMENT_ID);
    expect(styleEl).not.toBeNull();
    expect(styleEl?.textContent).toBe(
      ":root { --backrest-header-bg: #112233; }",
    );
  });
});
