import React from "react";
import { screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { backrestUIService } from "../../api/client";
import {
  HighlightedCode,
  HighlightedInput,
  HighlightedTextarea,
} from "./HighlightedField";
import { renderWithProviders } from "../../test/render";

vi.mock("../../api/client", () => ({
  backrestUIService: {
    pathAutocomplete: vi.fn().mockResolvedValue({ values: ["data", "media"] }),
  },
}));

describe("HighlightedField", () => {
  it("renders HighlightedInput backdrop only when non-empty and unmasked", () => {
    const emptyView = renderWithProviders(
      <HighlightedInput
        highlight="secret-ref"
        value=""
        onValueChange={() => {}}
        placeholder="enter secret"
        data-testid="sec-input"
      />,
    );
    expect(screen.getByTestId("sec-input")).toBeInTheDocument();
    expect(
      emptyView.container.querySelector("[data-highlight-backdrop]"),
    ).not.toBeInTheDocument();
    emptyView.unmount();

    const maskedView = renderWithProviders(
      <HighlightedInput
        highlight="secret-ref"
        type="password"
        value="${API_KEY}"
        onValueChange={() => {}}
        data-testid="sec-input"
      />,
    );
    expect(
      maskedView.container.querySelector("[data-highlight-backdrop]"),
    ).not.toBeInTheDocument();
    maskedView.unmount();

    const revealedView = renderWithProviders(
      <HighlightedInput
        highlight="secret-ref"
        type="text"
        value="Bearer ${API_KEY}"
        onValueChange={() => {}}
        data-testid="sec-input"
      />,
    );
    const backdrop = revealedView.container.querySelector(
      "[data-highlight-backdrop]",
    );
    expect(backdrop).toBeInTheDocument();
    expect(backdrop?.textContent).toBe("Bearer ${API_KEY}");
  });

  it("supports flag autocomplete and inserts raw flag value on selection", async () => {
    const onValueChange = vi.fn();
    const { user, container } = renderWithProviders(
      <HighlightedInput
        autocomplete="flag"
        highlight="flag"
        value="--ca"
        onValueChange={onValueChange}
        data-testid="flag-input"
      />,
    );
    const input = screen.getByTestId("flag-input");
    expect(input).toHaveAttribute("role", "combobox");
    expect(
      container.querySelector("[data-highlight-backdrop]")?.textContent,
    ).toBe("--ca");

    await user.click(input);
    await user.keyboard("{ArrowDown}");
    const option = await screen.findByRole("option", {
      name: "--cacert <file>",
    });
    await user.click(option);
    expect(onValueChange).toHaveBeenCalledWith("--cacert");
  });

  it("hides empty flag dropdown for free-form values and shows knowable enum options", async () => {
    const freeform = renderWithProviders(
      <HighlightedInput
        autocomplete="flag"
        highlight="flag"
        value="--http-user-agent asdf"
        onValueChange={() => {}}
        data-testid="flag-freeform"
      />,
    );
    await freeform.user.click(screen.getByTestId("flag-freeform"));
    expect(screen.queryByText(/no flags found/i)).not.toBeInTheDocument();
    const listbox = freeform.container.ownerDocument.querySelector(
      '[role="listbox"]',
    );
    expect(listbox).toBeTruthy();
    expect(listbox).toHaveAttribute("hidden");
    expect(listbox).toHaveStyle({ display: "none" });
    freeform.unmount();

    const enumView = renderWithProviders(
      <HighlightedInput
        autocomplete="flag"
        highlight="flag"
        value="--compression "
        onValueChange={() => {}}
        data-testid="flag-enum"
      />,
    );
    const enumInput = screen.getByTestId("flag-enum");
    await enumView.user.click(enumInput);
    await enumView.user.keyboard("{ArrowDown}");
    expect(
      await screen.findByRole("option", { name: "auto" }),
    ).toBeInTheDocument();
    expect(screen.getByRole("option", { name: "max" })).toBeInTheDocument();
  });

  it("renders HighlightedTextarea with auto-grow sizer and bash-template tokens", () => {
    const { container } = renderWithProviders(
      <HighlightedTextarea
        highlight="bash-template"
        value={'echo "{{ .Plan.Id }}"'}
        onValueChange={() => {}}
        data-testid="cmd-textarea"
      />,
    );
    expect(screen.getByTestId("cmd-textarea")).toHaveValue(
      'echo "{{ .Plan.Id }}"',
    );
    expect(
      container.querySelector("[data-highlight-backdrop]"),
    ).toBeInTheDocument();
    expect(
      container.querySelector("[data-replicated-value]"),
    ).toBeInTheDocument();
  });

  it("does not invoke async pathAutocomplete on initial mount before input or open", () => {
    vi.mocked(backrestUIService.pathAutocomplete).mockClear();
    renderWithProviders(
      <HighlightedInput
        autocomplete="path"
        value="/data"
        onValueChange={() => {}}
        data-testid="path-input"
      />,
    );
    expect(backrestUIService.pathAutocomplete).not.toHaveBeenCalled();
  });

  it("renders flat HighlightedCode without per-line div wrappers", () => {
    const { container } = renderWithProviders(
      <HighlightedCode code={'{\n  "id": "demo"\n}'} language="json" />,
    );
    const codeEl = container.querySelector("pre code");
    expect(codeEl).toBeInTheDocument();
    expect(codeEl?.querySelector("div")).toBeNull();
    expect(codeEl?.textContent).toBe('{\n  "id": "demo"\n}');
  });

  it("renders warning and error feedback from validate with aria attributes", () => {
    const validate = (value: string) => {
      if (value === "warn") {
        return { severity: "warning" as const, message: "trim me" };
      }
      if (value === "err") {
        return { severity: "error" as const, message: "bad value" };
      }
      return null;
    };

    renderWithProviders(
      <>
        <HighlightedInput value="warn" validate={validate} data-testid="w" />
        <HighlightedInput value="err" validate={validate} data-testid="e" />
        <HighlightedInput value="ok" validate={validate} data-testid="o" />
      </>,
    );

    const warnInput = screen.getByTestId("w");
    expect(warnInput).toHaveAccessibleDescription("trim me");
    expect(warnInput).not.toHaveAttribute("aria-invalid", "true");
    expect(screen.getByText("trim me")).toHaveAttribute("role", "status");

    const errInput = screen.getByTestId("e");
    expect(errInput).toHaveAccessibleDescription("bad value");
    expect(errInput).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByText("bad value")).toHaveAttribute("role", "alert");

    const okInput = screen.getByTestId("o");
    expect(okInput).not.toHaveAccessibleDescription();
    expect(okInput).not.toHaveAttribute("aria-invalid");
  });
});
