// @vitest-environment node
import { describe, expect, it } from "vitest";
import {
  buildCronFromBuilderState,
  describeCron,
  isSubHourlyCron,
  parseCronToBuilderState,
  tokenizeCron,
} from "./cronUtil";

describe("tokenizeCron", () => {
  it("tokenizes 5-field expressions with exact offsets and subtoken kinds", () => {
    const expr = "0  0/4 15W JAN-MAR 1#1";
    const result = tokenizeCron(expr);
    expect(result.valid).toBe(true);
    expect(result.isAlias).toBe(false);
    expect(result.fieldCount).toBe(5);
    expect(result.tokens.map((t) => t.field)).toEqual([
      "minute",
      "hour",
      "dom",
      "month",
      "dow",
    ]);
    for (const tok of result.tokens) {
      expect(expr.slice(tok.start, tok.end)).toBe(tok.raw);
      expect(tok.subtokens.map((s) => s.raw).join("")).toBe(tok.raw);
    }
    expect(result.tokens[1].subtokens.map((s) => s.kind)).toEqual([
      "number",
      "operator",
      "number",
    ]);
    expect(result.tokens[2].subtokens.map((s) => s.kind)).toEqual([
      "number",
      "modifier",
    ]);
    expect(result.tokens[3].subtokens.map((s) => s.kind)).toEqual([
      "name",
      "operator",
      "name",
    ]);
    expect(result.tokens[4].subtokens.map((s) => s.kind)).toEqual([
      "number",
      "modifier",
      "number",
    ]);
  });

  it("treats 6-field expressions as year-last (hashicorp/cronexpr)", () => {
    const result = tokenizeCron("0 0 1 1 * 2030");
    expect(result.valid).toBe(true);
    expect(result.fieldCount).toBe(6);
    expect(result.tokens.map((t) => t.field)).toEqual([
      "minute",
      "hour",
      "dom",
      "month",
      "dow",
      "year",
    ]);
  });

  it("treats 7-field expressions as seconds-first and year-last", () => {
    const result = tokenizeCron("30 0 2 * * MON-FRI 2030-2035");
    expect(result.valid).toBe(true);
    expect(result.fieldCount).toBe(7);
    expect(result.tokens.map((t) => t.field)).toEqual([
      "second",
      "minute",
      "hour",
      "dom",
      "month",
      "dow",
      "year",
    ]);
  });

  it("accepts supported aliases case-insensitively and rejects @reboot and extras", () => {
    for (const alias of [
      "@hourly",
      "@DAILY",
      "@weekly",
      "@Monthly",
      "@yearly",
      "@annually",
    ]) {
      const res = tokenizeCron(alias);
      expect(res.valid, alias).toBe(true);
      expect(res.isAlias).toBe(true);
      expect(res.tokens[0].field).toBe("alias");
      expect(res.tokens[0].subtokens[0].kind).toBe("alias");
    }

    const reboot = tokenizeCron("@reboot");
    expect(reboot.valid).toBe(false);
    expect(reboot.error).toMatch(/@reboot/);

    const extra = tokenizeCron("@daily extra");
    expect(extra.valid).toBe(false);
    expect(extra.tokens[1].field).toBe("extra");
  });

  it("supports Quartz modifiers, lists, steps, and Sunday 0/7 parity", () => {
    const validCases = [
      "0 10 * * 0",
      "0 10 * * 7",
      "0 0 * * 1#1",
      "0 0 * * MON#1",
      "0 0 * * 5L",
      "0 0 * * FRIL",
      "0 0 L * *",
      "0 0 LW * *",
      "0 0 15W * *",
      "0 0 * * 1-7",
      "0 0 * * MON-SUN",
      "0 0 1,15 JAN,FEB 1-5/2",
      "0 0 29 2 *",
      "0 0 1 1 * 2099",
    ];
    for (const expr of validCases) {
      expect(tokenizeCron(expr).valid, expr).toBe(true);
    }
  });

  it("rejects invalid syntax, out-of-range fields, reversed ranges, and bad steps/modifiers", () => {
    expect(tokenizeCron("").valid).toBe(false);
    expect(tokenizeCron("   ").valid).toBe(false);
    expect(tokenizeCron("0 0 * *").valid).toBe(false);
    expect(tokenizeCron("0 0 0 * * * * *").valid).toBe(false);

    const badHour = tokenizeCron("0 25 * * *");
    expect(badHour.valid).toBe(false);
    expect(badHour.tokens[1].error).toMatch(/hour allows 0-23/i);

    expect(tokenizeCron("0 0 * * 1#6").valid).toBe(false);
    expect(tokenizeCron("0 0 1-5W * *").valid).toBe(false);
    expect(tokenizeCron("*/0 * * * *").valid).toBe(false);
    expect(tokenizeCron("0 0 * * 1/0").valid).toBe(false);
    expect(tokenizeCron("0 5-2 * * *").valid).toBe(false);
    expect(tokenizeCron("0 0 * * FRI-MON").valid).toBe(false);
    expect(tokenizeCron("0 0 * * * 1969").valid).toBe(false);
    expect(tokenizeCron("0 0 * * * 2100").valid).toBe(false);
  });
});

describe("describeCron", () => {
  it("describes valid 5-field expressions, aliases, and 6-field year-last expressions", () => {
    expect(describeCron("0 2 * * *")).toMatch(/02:00|2:00/i);
    expect(describeCron("@daily")).toMatch(/12:00 AM|00:00/i);
    expect(describeCron("@hourly")).toMatch(/hour/i);
    expect(describeCron("0 0 1 1 * 2030")).toMatch(/2030/);
    expect(describeCron("0 25 * * *")).toBeNull();
    expect(describeCron("@reboot")).toBeNull();
  });

  it("reuses a pre-parsed CronParseResult when supplied", () => {
    const parsed = tokenizeCron("0 2 * * *");
    expect(describeCron("0 2 * * *", parsed)).toMatch(/02:00|2:00/i);
    const invalid = tokenizeCron("0 25 * * *");
    expect(describeCron("0 25 * * *", invalid)).toBeNull();
  });
});

describe("isSubHourlyCron", () => {
  it("detects sub-hourly schedules accurately", () => {
    expect(isSubHourlyCron("* * * * *")).toBe(true);
    expect(isSubHourlyCron("*/15 * * * *")).toBe(true);
    expect(isSubHourlyCron("0,30 * * * *")).toBe(true);
    expect(isSubHourlyCron("0-5 * * * *")).toBe(true);
    expect(isSubHourlyCron("*/30 * * * * * *")).toBe(true);

    expect(isSubHourlyCron("@daily")).toBe(false);
    expect(isSubHourlyCron("@hourly")).toBe(false);
    expect(isSubHourlyCron("@monthly")).toBe(false);
    expect(isSubHourlyCron("0 0 * * *")).toBe(false);
    expect(isSubHourlyCron("0 0/4 * * *")).toBe(false);
    expect(isSubHourlyCron("0 * * * *")).toBe(false);
    expect(isSubHourlyCron("5-5 * * * *")).toBe(false);
    expect(isSubHourlyCron("*/60 * * * *")).toBe(false);
    expect(isSubHourlyCron(undefined)).toBe(false);
    expect(isSubHourlyCron("")).toBe(false);
    expect(isSubHourlyCron("not a cron")).toBe(false);
  });
});

describe("builder state round-trips", () => {
  it("parses and builds canonical cadences cleanly", () => {
    expect(parseCronToBuilderState("* * * * *")).toEqual({
      cadence: "minutes",
      intervalMinutes: 1,
    });
    expect(parseCronToBuilderState("*/15 * * * *")).toEqual({
      cadence: "minutes",
      intervalMinutes: 15,
    });
    expect(
      buildCronFromBuilderState({ cadence: "minutes", intervalMinutes: 15 }),
    ).toBe("*/15 * * * *");

    expect(parseCronToBuilderState("@hourly")).toEqual({
      cadence: "hourly",
      intervalHours: 1,
      minute: 0,
    });
    expect(parseCronToBuilderState("0 0/4 * * *")).toEqual({
      cadence: "hourly",
      intervalHours: 4,
      minute: 0,
    });
    expect(
      buildCronFromBuilderState({
        cadence: "hourly",
        intervalHours: 4,
        minute: 0,
      }),
    ).toBe("0 */4 * * *");

    expect(parseCronToBuilderState("@daily")).toEqual({
      cadence: "daily",
      hour: 0,
      minute: 0,
    });
    expect(
      buildCronFromBuilderState({ cadence: "daily", hour: 2, minute: 30 }),
    ).toBe("30 2 * * *");

    expect(parseCronToBuilderState("0 2 * * 1-5")).toEqual({
      cadence: "weekly",
      days: [1, 2, 3, 4, 5],
      hour: 2,
      minute: 0,
    });
    expect(parseCronToBuilderState("0 2 * * MON-SUN")).toEqual({
      cadence: "weekly",
      days: [0, 1, 2, 3, 4, 5, 6],
      hour: 2,
      minute: 0,
    });
    expect(
      buildCronFromBuilderState({
        cadence: "weekly",
        days: [1, 2, 3, 4, 5],
        hour: 2,
        minute: 0,
      }),
    ).toBe("0 2 * * 1-5");
    expect(
      buildCronFromBuilderState({
        cadence: "weekly",
        days: [1, 3, 5],
        hour: 2,
        minute: 30,
      }),
    ).toBe("30 2 * * 1,3,5");

    expect(parseCronToBuilderState("@weekly")).toEqual({
      cadence: "weekly",
      days: [0],
      hour: 0,
      minute: 0,
    });
    expect(parseCronToBuilderState("@monthly")).toEqual({
      cadence: "monthly",
      mode: "day",
      day: 1,
      hour: 0,
      minute: 0,
    });
    expect(parseCronToBuilderState("0 0 L * *")).toEqual({
      cadence: "monthly",
      mode: "lastDay",
      day: 1,
      hour: 0,
      minute: 0,
    });
    expect(
      buildCronFromBuilderState({
        cadence: "monthly",
        mode: "lastDay",
        day: 1,
        hour: 0,
        minute: 0,
      }),
    ).toBe("0 0 L * *");
  });

  it("classifies complex, multi-field, and invalid expressions as custom", () => {
    for (const expr of [
      "0 9,17 * * *",
      "0 0 1,15 * *",
      "0 0 * * 1#1",
      "0 0 15W * *",
      "0 0 1 1 * 2030",
      "0 0 1 * * * *",
      "@yearly",
      "0 25 * * *",
    ]) {
      expect(parseCronToBuilderState(expr), expr).toEqual({
        cadence: "custom",
      });
    }
  });
});
