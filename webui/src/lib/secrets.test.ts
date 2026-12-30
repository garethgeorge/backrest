import { describe, expect, it } from "vitest";
import { parseSecretRefs, SEALED_SECRET_PREFIX } from "./secrets";

describe("parseSecretRefs", () => {
  it("returns empty refs for non-strings, empty strings, plain strings, and sealed tokens", () => {
    expect(parseSecretRefs(undefined)).toEqual({
      refs: [],
      isPureReference: false,
      hasEscapes: false,
    });
    expect(parseSecretRefs("")).toEqual({
      refs: [],
      isPureReference: false,
      hasEscapes: false,
    });
    expect(parseSecretRefs("$2b$10$abcdefghijklmnopqrstuuABCDEF")).toEqual({
      refs: [],
      isPureReference: false,
      hasEscapes: false,
    });
    expect(parseSecretRefs(`${SEALED_SECRET_PREFIX}abc123`)).toEqual({
      refs: [],
      isPureReference: false,
      hasEscapes: false,
    });
  });

  it("parses pure and embedded env references", () => {
    expect(parseSecretRefs("${REPO_PASSWORD}")).toEqual({
      refs: [{ kind: "env", name: "REPO_PASSWORD", raw: "${REPO_PASSWORD}" }],
      isPureReference: true,
      hasEscapes: false,
    });

    expect(parseSecretRefs("B2_ACCOUNT_KEY=${B2_KEY}")).toEqual({
      refs: [{ kind: "env", name: "B2_KEY", raw: "${B2_KEY}" }],
      isPureReference: false,
      hasEscapes: false,
    });
  });

  it("parses file references and nested env vars in file paths", () => {
    expect(parseSecretRefs("${file:/run/secrets/repo-pw}")).toEqual({
      refs: [
        {
          kind: "file",
          path: "/run/secrets/repo-pw",
          envVars: [],
          raw: "${file:/run/secrets/repo-pw}",
        },
      ],
      isPureReference: true,
      hasEscapes: false,
    });

    expect(
      parseSecretRefs("${file:${CREDENTIALS_DIRECTORY}/repo-pw}"),
    ).toEqual({
      refs: [
        {
          kind: "file",
          path: "${CREDENTIALS_DIRECTORY}/repo-pw",
          envVars: ["CREDENTIALS_DIRECTORY"],
          raw: "${file:${CREDENTIALS_DIRECTORY}/repo-pw}",
        },
      ],
      isPureReference: true,
      hasEscapes: false,
    });

    expect(parseSecretRefs("Bearer ${file:/etc/creds/tok}")).toEqual({
      refs: [
        {
          kind: "file",
          path: "/etc/creds/tok",
          envVars: [],
          raw: "${file:/etc/creds/tok}",
        },
      ],
      isPureReference: false,
      hasEscapes: false,
    });
  });

  it("ignores escaped $${...} sequences while preserving unescaped references", () => {
    expect(parseSecretRefs("$${NOT_A_VAR}")).toEqual({
      refs: [],
      isPureReference: false,
      hasEscapes: true,
    });

    expect(parseSecretRefs("$${ESC}-${REAL_VAR}")).toEqual({
      refs: [{ kind: "env", name: "REAL_VAR", raw: "${REAL_VAR}" }],
      isPureReference: false,
      hasEscapes: true,
    });

    expect(parseSecretRefs("${file:$${literal}/pw}")).toEqual({
      refs: [
        {
          kind: "file",
          path: "${literal}/pw",
          envVars: [],
          raw: "${file:$${literal}/pw}",
        },
      ],
      isPureReference: true,
      hasEscapes: false,
    });

    expect(parseSecretRefs("$$${REAL_VAR}")).toEqual({
      refs: [{ kind: "env", name: "REAL_VAR", raw: "${REAL_VAR}" }],
      isPureReference: false,
      hasEscapes: true,
    });

    expect(parseSecretRefs("$$$${NOT_A_VAR}")).toEqual({
      refs: [],
      isPureReference: false,
      hasEscapes: true,
    });

    expect(parseSecretRefs("$$${file:/run/secrets/pw}")).toEqual({
      refs: [
        {
          kind: "file",
          path: "/run/secrets/pw",
          envVars: [],
          raw: "${file:/run/secrets/pw}",
        },
      ],
      isPureReference: false,
      hasEscapes: true,
    });

    expect(parseSecretRefs("${file:$$${CREDENTIALS_DIRECTORY}/pw}")).toEqual({
      refs: [
        {
          kind: "file",
          path: "$${CREDENTIALS_DIRECTORY}/pw",
          envVars: ["CREDENTIALS_DIRECTORY"],
          raw: "${file:$$${CREDENTIALS_DIRECTORY}/pw}",
        },
      ],
      isPureReference: true,
      hasEscapes: false,
    });

    expect(parseSecretRefs("pw$$123")).toEqual({
      refs: [],
      isPureReference: false,
      hasEscapes: false,
    });
  });

  it("detects multiple refs in one string as non-pure", () => {
    expect(parseSecretRefs("https://${USER}:${PASS}@rest.example.com")).toEqual({
      refs: [
        { kind: "env", name: "USER", raw: "${USER}" },
        { kind: "env", name: "PASS", raw: "${PASS}" },
      ],
      isPureReference: false,
      hasEscapes: false,
    });
  });

  it("reports syntax errors matching backend secret.ValidateSyntax", () => {
    expect(parseSecretRefs("${UNCLOSED")).toMatchObject({
      isPureReference: false,
      error: "unclosed",
    });
    expect(parseSecretRefs("${}")).toMatchObject({
      isPureReference: false,
      error: "empty",
    });
    expect(parseSecretRefs("${file:}")).toMatchObject({
      isPureReference: false,
      error: "empty_file_path",
    });
    expect(parseSecretRefs("${file:${file:/tmp/nested}}")).toMatchObject({
      isPureReference: false,
      error: "nested_file",
    });
    expect(parseSecretRefs("${BAD$VAR}")).toMatchObject({
      isPureReference: false,
      error: "invalid_var",
    });
    expect(parseSecretRefs("p7#x${a b}9kL!")).toMatchObject({
      isPureReference: false,
      error: "invalid_var",
    });
    expect(parseSecretRefs("p7#x${#!}9kL!")).toMatchObject({
      isPureReference: false,
      error: "invalid_var",
    });
    expect(parseSecretRefs("${1ABC}")).toMatchObject({
      isPureReference: false,
      error: "invalid_var",
    });
    expect(parseSecretRefs("$$${1ABC}")).toMatchObject({
      isPureReference: false,
      error: "invalid_var",
    });
    expect(parseSecretRefs("$$${UNCLOSED")).toMatchObject({
      isPureReference: false,
      error: "unclosed",
    });
    expect(parseSecretRefs("${_valid_Var_123}")).toEqual({
      refs: [{ kind: "env", name: "_valid_Var_123", raw: "${_valid_Var_123}" }],
      isPureReference: true,
      hasEscapes: false,
    });
  });
});
