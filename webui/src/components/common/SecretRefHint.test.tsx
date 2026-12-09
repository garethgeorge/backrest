import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { SEALED_SECRET_PREFIX } from "../../lib/secrets";
import { renderWithProviders } from "../../test/render";
import { PasswordInput } from "../ui/password-input";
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

  it("renders explicit warning in password mode when a reference is detected", () => {
    renderWithProviders(
      <PasswordInput
        value="p7#x${Qa}9kL!"
        onChange={() => {}}
        showSecretRefHint
        secretRefTestId="pw-hint"
        data-testid="pw-input"
      />,
    );

    expect(screen.getByTestId("pw-input")).toHaveAttribute("type", "password");
    const hint = screen.getByTestId("pw-hint");
    expect(hint).toHaveTextContent("Will be read as a reference to $Qa; type $${ for a literal ${");
  });

  it("renders explicit warning for file reference when warnOnReference is enabled", () => {
    renderWithProviders(
      <SecretRefHint
        value="${file:/run/secrets/pw}"
        testId="hint"
        warnOnReference
      />,
    );

    expect(screen.getByTestId("hint")).toHaveTextContent(
      "Will be read as a file reference (/run/secrets/pw); type $${ for a literal ${",
    );
  });
});
