import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { SEALED_SECRET_PREFIX } from "../../lib/secrets";
import { renderWithProviders } from "../../test/render";
import { SecretRefHint } from "./SecretRefHint";

describe("SecretRefHint", () => {
  it("renders nothing for plain strings, escaped $${...}, and sealed tokens", () => {
    renderWithProviders(
      <SecretRefHint value="plain-password" testId="hint" />,
    );
    expect(screen.queryByTestId("hint")).not.toBeInTheDocument();

    renderWithProviders(
      <SecretRefHint value="$${ESCAPED_VAR}" testId="hint" />,
    );
    expect(screen.queryByTestId("hint")).not.toBeInTheDocument();

    renderWithProviders(
      <SecretRefHint value={`${SEALED_SECRET_PREFIX}opaque`} testId="hint" />,
    );
    expect(screen.queryByTestId("hint")).not.toBeInTheDocument();
  });

  it("renders deduplicated env and file reference pills", () => {
    renderWithProviders(
      <SecretRefHint
        value="https://${API_USER}:${API_USER}@host/${file:/run/secrets/api-key}"
        testId="hint"
      />,
    );

    const hint = screen.getByTestId("hint");
    expect(hint).toHaveTextContent("Env: API_USER");
    expect(screen.getAllByText("Env: API_USER")).toHaveLength(1);
    expect(hint).toHaveTextContent("File: /run/secrets/api-key");
  });

  it("renders syntax error alert pill for malformed secret expressions", () => {
    renderWithProviders(<SecretRefHint value="${UNCLOSED" testId="hint" />);

    const alert = screen.getByRole("alert");
    expect(alert).toHaveTextContent(/Unclosed secret reference/i);
  });
});
