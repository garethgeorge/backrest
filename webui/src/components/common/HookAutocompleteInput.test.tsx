import React from "react";
import { describe, it, expect } from "vitest";
import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import {
  HookAutocompleteInput,
  collectHookFieldValues,
} from "./HookAutocompleteInput";
import { renderWithProviders } from "../../test/render";
import { create } from "@bufbuild/protobuf";
import {
  ConfigSchema,
  Hook_TelegramSchema,
  HookSchema,
  PlanSchema,
  RepoSchema,
} from "../../../gen/ts/v1/config_pb";

const telegramHook = (botToken: string, chatId = "") =>
  create(HookSchema, {
    action: {
      case: "actionTelegram",
      value: create(Hook_TelegramSchema, { botToken, chatId }),
    },
  });

const testConfig = create(ConfigSchema, {
  repos: [
    create(RepoSchema, { id: "r1", hooks: [telegramHook("abc")] }),
  ],
  plans: [
    create(PlanSchema, {
      id: "p1",
      hooks: [telegramHook("def"), telegramHook("abc"), telegramHook("")],
    }),
    create(PlanSchema, { id: "p2", hooks: [telegramHook("ghi")] }),
  ],
});

describe("collectHookFieldValues", () => {
  it("returns sorted distinct non-empty values from repos and plans", () => {
    expect(collectHookFieldValues(testConfig, "actionTelegram", "botToken")).toEqual(
      ["abc", "def", "ghi"],
    );
  });

  it("ignores other action types and unknown fields", () => {
    expect(collectHookFieldValues(testConfig, "actionSlack", "webhookUrl")).toEqual([]);
    expect(collectHookFieldValues(testConfig, "actionTelegram", "nope")).toEqual([]);
  });

  it("handles a missing config", () => {
    expect(collectHookFieldValues(null, "actionTelegram", "botToken")).toEqual([]);
  });
});

describe("HookAutocompleteInput", () => {
  it("allows typing a custom value without losing focus (parent re-renders on each keystroke)", async () => {
    const user = userEvent.setup({ pointerEventsCheck: 0 });

    // Parent simulates the real form: state lives in parent, each keystroke
    // triggers setFormData -> re-render -> value prop changes.
    const Wrapper = () => {
      const [value, setValue] = React.useState("");
      return (
        <HookAutocompleteInput
          value={value}
          onChange={setValue}
          action="actionTelegram"
          field="botToken"
          placeholder="Bot Token"
        />
      );
    };

    renderWithProviders(<Wrapper />, { config: testConfig });

    const input = screen.getByPlaceholderText("Bot Token");
    await user.click(input);
    await user.type(input, "my-custom-token");

    expect(input).toHaveValue("my-custom-token");
  });

  it("shows dropdown on focus without typing", async () => {
    const user = userEvent.setup({ pointerEventsCheck: 0 });

    const Wrapper = () => {
      const [value, setValue] = React.useState("");
      return (
        <HookAutocompleteInput
          value={value}
          onChange={setValue}
          action="actionTelegram"
          field="botToken"
          placeholder="Bot Token"
        />
      );
    };

    renderWithProviders(<Wrapper />, { config: testConfig });

    const input = screen.getByPlaceholderText("Bot Token");
    await user.click(input);

    // Dropdown should appear with fetched suggestions
    const option = await screen.findByText("abc");
    expect(option).toBeInTheDocument();
    expect(screen.getByText("def")).toBeInTheDocument();
    expect(screen.getByText("ghi")).toBeInTheDocument();
  });

  it("includes values from unsaved hooks in the same form", async () => {
    const user = userEvent.setup({ pointerEventsCheck: 0 });
    renderWithProviders(
      <HookAutocompleteInput
        value=""
        onChange={() => {}}
        action="actionTelegram"
        field="botToken"
        placeholder="Bot Token"
        allHooks={[{ actionTelegram: { botToken: "unsaved-1" } }]}
      />,
      { config: testConfig },
    );
    await user.click(screen.getByPlaceholderText("Bot Token"));
    expect(await screen.findByText("unsaved-1")).toBeInTheDocument();
    expect(screen.getByText("abc")).toBeInTheDocument();
  });

  it("selecting a suggestion fills the input", async () => {
    const user = userEvent.setup({ pointerEventsCheck: 0 });

    const Wrapper = () => {
      const [value, setValue] = React.useState("");
      return (
        <HookAutocompleteInput
          value={value}
          onChange={setValue}
          action="actionTelegram"
          field="botToken"
          placeholder="Bot Token"
        />
      );
    };

    renderWithProviders(<Wrapper />, { config: testConfig });

    const input = screen.getByPlaceholderText("Bot Token");
    await user.click(input);

    const option = await screen.findByText("abc");
    await user.click(option);

    expect(input).toHaveValue("abc");
  });
});
