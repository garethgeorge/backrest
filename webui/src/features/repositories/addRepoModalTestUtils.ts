import { create } from "@bufbuild/protobuf";
import { screen } from "@testing-library/react";
import { vi } from "vitest";
import { StringListSchema } from "../../../gen/ts/types/value_pb";
import { ResticSnapshotListSchema } from "../../../gen/ts/v1/restic_pb";
import { backrestService, backrestUIService } from "../../api/client";
import * as m from "../../paraglide/messages";
import type { renderWithProviders } from "../../test/render";

// The URIAutocomplete combobox is the only <input role="combobox"> in the
// modal (the Advanced-section EnumSelectors render as <button> triggers).
export const getUriInput = (): HTMLInputElement =>
  screen
    .getAllByRole("combobox")
    .find((el) => el.tagName === "INPUT") as HTMLInputElement;

export const getPasswordInput = (): HTMLInputElement =>
  screen.getByLabelText(m.login_password_placeholder()) as HTMLInputElement;

// Fills the three required create-mode fields (name / uri / password).
export const fillCreateForm = async (
  user: ReturnType<typeof renderWithProviders>["user"],
  { id, uri, password }: { id: string; uri: string; password: string },
) => {
  const nameInput = await screen.findByPlaceholderText("repo1");
  await user.type(nameInput, id);
  // The autocomplete combobox drops characters under per-key typing; paste the
  // whole URI in a single input event instead.
  await user.click(getUriInput());
  await user.paste(uri);
  await user.type(getPasswordInput(), password);
};

export const findJsonCode = (pattern: RegExp) =>
  screen.findByText(
    (_, el) => el?.tagName === "CODE" && pattern.test(el.textContent ?? ""),
  );

export const mockDefaultRepoModalRpc = () => {
  // pathAutocomplete is called by the URIAutocomplete on every keystroke; it
  // must return a thenable StringList or the input handler throws.
  vi.mocked(backrestUIService.pathAutocomplete).mockResolvedValue(
    create(StringListSchema, { values: [] }),
  );
  vi.mocked(backrestService.listSnapshots).mockResolvedValue(
    create(ResticSnapshotListSchema, {}),
  );
};
