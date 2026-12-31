import { describe, expect, it } from "vitest";
import {
  hasUnclosedGoTemplate,
  tokenize,
  type HighlightMode,
  type HighlightToken,
  type TokenKind,
} from "./highlightGrammars";
import { SEALED_SECRET_PREFIX } from "./secrets";

function tokenizeLossless(
  text: string,
  mode: HighlightMode,
  opts?: { secrets?: boolean },
): HighlightToken[] {
  const tokens = tokenize(text, mode, opts);
  expect(tokens.map((t) => t.text).join("")).toBe(text);
  for (let i = 1; i < tokens.length; i++) {
    expect(tokens[i].kind).not.toBe(tokens[i - 1].kind);
    expect(tokens[i].text.length).toBeGreaterThan(0);
  }
  return tokens;
}

function kindsOf(tokens: HighlightToken[], text: string): TokenKind[] {
  return tokens.filter((t) => t.text === text).map((t) => t.kind);
}

describe("highlightGrammars", () => {
  it("keeps empty input empty across modes", () => {
    expect(tokenize("", "bash-template")).toEqual([]);
    expect(tokenize("", "uri", { secrets: true })).toEqual([]);
  });

  it("handles secrets orthogonally and matches secret.go parity", () => {
    // Escaped literal is punctuation, valid secret is secret
    const envTokens = tokenizeLossless(
      "KEY=$${LITERAL}-${REAL_VAR}",
      "env-entry",
      { secrets: true },
    );
    expect(kindsOf(envTokens, "KEY")).toEqual(["property"]);
    // Adjacent '=' and '$${' punctuation spans coalesce into one token.
    expect(kindsOf(envTokens, "=$${")).toEqual(["punctuation"]);
    expect(kindsOf(envTokens, "${REAL_VAR}")).toEqual(["secret"]);

    // Sealed secrets produce zero secret tokens
    const sealed = `${SEALED_SECRET_PREFIX}abc123`;
    const sealedTokens = tokenizeLossless(sealed, "secret-ref");
    expect(sealedTokens.some((t) => t.kind === "secret")).toBe(false);

    // Error recovery highlights both broken and valid refs
    const recovered = tokenizeLossless("${} ${GOOD}", "secret-ref");
    expect(kindsOf(recovered, "${}")).toEqual(["error"]);
    expect(kindsOf(recovered, "${GOOD}")).toEqual(["secret"]);

    // Unclosed secret ref marks tail as error
    const unclosed = tokenizeLossless("Bearer ${UNCLOSED", "secret-ref");
    expect(kindsOf(unclosed, "${UNCLOSED")).toEqual(["error"]);

    // Nested ${VAR} inside ${file:...} highlights cleanly as a secret
    const nested = tokenizeLossless(
      "TOKEN=${file:${CREDENTIALS_DIRECTORY}/pw}",
      "env-entry",
      { secrets: true },
    );
    expect(kindsOf(nested, "${file:${CREDENTIALS_DIRECTORY}/pw}")).toEqual([
      "secret",
    ]);
  });

  it("handles PUA sentinel collision without corrupting output", () => {
    const input = "rest:https://\uE000/\uE001/${PASS}@host:8000/repo";
    const tokens = tokenizeLossless(input, "uri", { secrets: true });
    expect(kindsOf(tokens, "${PASS}")).toEqual(["secret"]);
    expect(tokens.some((t) => t.text.includes("\uE000"))).toBe(true);
  });

  it("highlights CLI flags with and without secret expansion", () => {
    const opt = tokenizeLossless("--option s3.connections=16", "flag");
    expect(kindsOf(opt, "--option")).toEqual(["keyword"]);
    expect(kindsOf(opt, "s3.connections")).toEqual(["property"]);
    expect(kindsOf(opt, "16")).toEqual(["number"]);

    const sftp = tokenizeLossless(
      `--option=sftp.args='-oBatchMode=yes -i \${file:/etc/my keys/id}'`,
      "flag",
      { secrets: true },
    );
    expect(kindsOf(sftp, "--option")).toEqual(["keyword"]);
    expect(kindsOf(sftp, "sftp.args")).toEqual(["property"]);
    expect(kindsOf(sftp, "${file:/etc/my keys/id}")).toEqual(["secret"]);

    // Plan backup_flags (secrets: false) leaves ${FOO} plain
    const planFlag = tokenizeLossless("--tag=${FOO}", "flag", {
      secrets: false,
    });
    expect(planFlag.some((t) => t.kind === "secret")).toBe(false);
    expect(kindsOf(planFlag, "--tag")).toEqual(["keyword"]);

    // Durations, sizes, percents
    const units = tokenizeLossless(
      "--retry-lock 5m30s --limit-upload 16M --read-data-subset=10%",
      "flag",
    );
    expect(kindsOf(units, "5m30s")).toEqual(["number"]);
    expect(kindsOf(units, "16M")).toEqual(["number"]);
    expect(kindsOf(units, "10%")).toEqual(["number"]);

    // Unclosed quote stays lossless
    tokenizeLossless("--option='abc", "flag");
  });

  it("highlights restic, rustic, rclone, IPv6, webhook, and local URIs", () => {
    // Secret file path containing '/' must NOT break @host:8000 authority
    const rest = tokenizeLossless(
      "rest:https://user:${file:/run/secrets/pw}@host:8000/repo",
      "uri",
      { secrets: true },
    );
    expect(kindsOf(rest, "rest")).toEqual(["keyword"]);
    expect(kindsOf(rest, "https")).toEqual(["keyword"]);
    expect(kindsOf(rest, "user")).toEqual(["variable"]);
    expect(kindsOf(rest, "${file:/run/secrets/pw}")).toEqual(["secret"]);
    expect(kindsOf(rest, "host")).toEqual(["property"]);
    expect(kindsOf(rest, "8000")).toEqual(["number"]);

    const s3Url = tokenizeLossless("s3:https://${S3_ENDPOINT}/bucket/prefix", "uri", {
      secrets: true,
    });
    expect(kindsOf(s3Url, "s3")).toEqual(["keyword"]);
    expect(kindsOf(s3Url, "${S3_ENDPOINT}")).toEqual(["secret"]);

    const s3Bare = tokenizeLossless("s3:s3.amazonaws.com/bucket", "uri");
    expect(kindsOf(s3Bare, "s3")).toEqual(["keyword"]);
    expect(kindsOf(s3Bare, "s3.amazonaws.com")).toEqual(["property"]);

    const sftp = tokenizeLossless("sftp://user@[::1]:2222/srv/backups", "uri");
    expect(kindsOf(sftp, "[::1]")).toEqual(["property"]);
    expect(kindsOf(sftp, "2222")).toEqual(["number"]);

    const rclone = tokenizeLossless("rclone:gdrive:backups", "uri");
    expect(kindsOf(rclone, "rclone")).toEqual(["keyword"]);
    expect(kindsOf(rclone, "gdrive")).toEqual(["property"]);

    const opendal = tokenizeLossless("opendal:s3", "uri");
    expect(kindsOf(opendal, "opendal")).toEqual(["keyword"]);
    expect(kindsOf(opendal, "s3")).toEqual(["property"]);

    // Windows drive letter C: must NOT be highlighted as a URI scheme
    const win = tokenizeLossless("C:\\backups\\repo", "uri");
    expect(win.some((t) => t.kind === "keyword")).toBe(false);

    // Partial typing and pure secret ref
    tokenizeLossless("s3:", "uri");
    const pureSecret = tokenizeLossless("${REPO_URI}", "uri", { secrets: true });
    expect(pureSecret).toEqual([{ kind: "secret", text: "${REPO_URI}" }]);
  });

  it("splits env-entry only on the first '='", () => {
    const tokens = tokenizeLossless("AWS_OPT=a=b=c", "env-entry", {
      secrets: true,
    });
    expect(kindsOf(tokens, "AWS_OPT")).toEqual(["property"]);
    expect(kindsOf(tokens, "=")).toEqual(["punctuation"]);
    expect(tokens.filter((t) => t.text === "a=b=c").length).toBe(1);

    tokenizeLossless("EMPTY=", "env-entry", { secrets: true });
    tokenizeLossless("NO_EQUALS", "env-entry", { secrets: true });
  });

  it("highlights go-template and bash-template including templates inside quotes", () => {
    const tpl = tokenizeLossless(
      `{{/* comment */}}{{- if eq .Event "error" -}}{{ printf "}}" }}{{ end }}`,
      "go-template",
    );
    expect(tpl.some((t) => t.kind === "comment")).toBe(true);
    expect(tpl.some((t) => t.kind === "template")).toBe(true);
    expect(tpl.some((t) => t.kind === "keyword")).toBe(true);
    expect(tpl.some((t) => t.kind === "property")).toBe(true);
    expect(tpl.some((t) => t.kind === "error")).toBe(false);

    expect(hasUnclosedGoTemplate("{{ .Summary")).toBe(true);
    expect(hasUnclosedGoTemplate("{{ .Summary }}")).toBe(false);
    expect(hasUnclosedGoTemplate("oops }}")).toBe(true);

    // Template inside double & single quotes + bash ${VAR} stays variable (not secret)
    const bashTpl = tokenizeLossless(
      `#!/bin/sh\necho "{{ if eq .Event "error" }}${`{`}HOME}{{ end }}"\nprintf '{{ .Summary }}'\necho "\${HOME}"\n{{ .Unclosed`,
      "bash-template",
    );
    expect(bashTpl.some((t) => t.kind === "comment")).toBe(true);
    expect(bashTpl.some((t) => t.kind === "template")).toBe(true);
    expect(bashTpl.some((t) => t.kind === "secret")).toBe(false);
    expect(bashTpl.some((t) => t.kind === "error" && t.text === "{{")).toBe(true);

    // Literal JSON closing braces in bash are NOT flagged as template errors
    const jsonInBash = tokenizeLossless(`echo '{"a":{"b":1}}'`, "bash-template");
    expect(jsonInBash.some((t) => t.kind === "error")).toBe(false);
  });

  it("highlights globs and json", () => {
    const g = tokenizeLossless("!**/node_modules/*.js", "glob");
    expect(kindsOf(g, "!")).toEqual(["keyword"]);
    expect(kindsOf(g, "**")).toEqual(["variable"]);
    expect(kindsOf(g, "*")).toEqual(["variable"]);

    const j = tokenizeLossless('{"enabled": true, "count": 3}', "json");
    expect(j.some((t) => t.kind === "property")).toBe(true);
    expect(j.some((t) => t.kind === "keyword" && t.text === "true")).toBe(true);
    expect(j.some((t) => t.kind === "number" && t.text === "3")).toBe(true);
  });

  it("highlights dollar-parity secret escapes accurately", () => {
    const odd = tokenizeLossless("$$${REAL_VAR}", "secret-ref");
    expect(odd).toEqual([
      { kind: "punctuation", text: "$$" },
      { kind: "secret", text: "${REAL_VAR}" },
    ]);

    const even = tokenizeLossless("$$$${NOT_A_VAR}", "secret-ref");
    expect(even).toEqual([
      { kind: "punctuation", text: "$$$${" },
      { kind: "plain", text: "NOT_A_VAR}" },
    ]);
  });
});
