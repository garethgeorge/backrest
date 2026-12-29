// @vitest-environment node
import { describe, expect, it } from "vitest";
import {
  buildCronFromBuilderState,
  describeCron,
  getCronFieldOrder,
  isSubHourlyCron,
  parseCronToBuilderState,
  switchBuilderCadence,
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

  it("treats 6-field expressions as year-last and 7-field as seconds-first year-last", () => {
    expect(getCronFieldOrder(5)).toEqual(["minute", "hour", "dom", "month", "dow"]);
    expect(getCronFieldOrder(6)).toEqual(["minute", "hour", "dom", "month", "dow", "year"]);
    expect(getCronFieldOrder(7)).toEqual(["second", "minute", "hour", "dom", "month", "dow", "year"]);

    const six = tokenizeCron("0 0 1 1 * 2030");
    expect(six.valid).toBe(true);
    expect(six.tokens.map((t) => t.field)).toEqual(getCronFieldOrder(6));

    const seven = tokenizeCron("30 0 2 * * MON-FRI 2030-2035");
    expect(seven.valid).toBe(true);
    expect(seven.tokens.map((t) => t.field)).toEqual(getCronFieldOrder(7));
  });

  it("requires exact lowercase aliases matching hashicorp/cronexpr and rejects extras", () => {
    for (const alias of [
      "@hourly",
      "@daily",
      "@weekly",
      "@monthly",
      "@yearly",
      "@annually",
    ]) {
      const res = tokenizeCron(alias);
      expect(res.valid, alias).toBe(true);
      expect(res.isAlias).toBe(true);
      expect(res.tokens[0].field).toBe("alias");
      expect(res.tokens[0].subtokens[0].kind).toBe("alias");
    }

    for (const badAlias of ["@DAILY", "@Monthly", "@Hourly", "@reboot"]) {
      const res = tokenizeCron(badAlias);
      expect(res.valid, badAlias).toBe(false);
      expect(res.error).toContain(badAlias);
    }

    const extra = tokenizeCron("@daily extra");
    expect(extra.valid).toBe(false);
    expect(extra.tokens[1].field).toBe("extra");
  });

  it("supports Quartz modifiers, lists, steps, and Sunday 0/7 parity", () => {
    const validCases = [
      "0 10 * * 0",
      "0 10 * * 7",
      "0 10 * * 05",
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
      "*/59 * * * *",
      "0 */23 * * *",
      "0 0 */31 * *",
      "0 0 * */12 *",
      "0 0 * * */6",
      "0 0 1 1 * */59",
      "0 0 1 1 * */60",
      "0 0 1 1 * 2000-2099/100",
      "0 0 1 JUL *",
      "0 0 1 april *",
      "05 09 * * *",
      "*/05 * * * *",
    ];
    for (const expr of validCases) {
      expect(tokenizeCron(expr).valid, expr).toBe(true);
    }
    expect(tokenizeCron("0 0 1 JUL *").tokens[3].subtokens.map((s) => s.kind)).toEqual(["name"]);
    expect(tokenizeCron("0 0 1 april *").tokens[3].subtokens.map((s) => s.kind)).toEqual(["name"]);
  });

  it("rejects invalid syntax, bare L in dow, step overflow, multi-leading-zero atoms, and bad #", () => {
    const invalidCases = [
      "",
      "   ",
      "0 0 * *",
      "0 0 0 * * * * *",
      "0 25 * * *",
      "0 0 * * L",
      "0 0 5L * *",
      "0 0 * * 5W",
      "0 0 * * 1#6",
      "0 0 * * 1#0",
      "0 0 * * 1#01",
      "0 0 1-5W * *",
      "*/0 * * * *",
      "*/00 * * * *",
      "*/005 * * * *",
      "*/60 * * * *",
      "0 */24 * * *",
      "0 0 */32 * *",
      "0 0 * */13 *",
      "0 0 * * */7",
      "0 0 1 1 * */2100",
      "0 0 * * 1/0",
      "0 5-2 * * *",
      "0 0 * * FRI-MON",
      "0 0 * * * 1969",
      "0 0 * * * 2100",
      "005 * * * *",
      "000 * * * *",
      "0 0 005 * *",
      "0 0 * * 07",
      "0 0 * * 005",
      "0 0 1 1 * 02030",
      "0 0 * * * 203",
    ];
    for (const expr of invalidCases) {
      expect(tokenizeCron(expr).valid, expr).toBe(false);
    }

    const badHour = tokenizeCron("0 25 * * *");
    expect(badHour.tokens[1].error).toMatch(/hour allows 0-23/i);
  });
});

describe("describeCron", () => {
  it("describes valid 5-field expressions, aliases, and 6-field year-last expressions", () => {
    expect(describeCron("0 2 * * *")).toMatch(/02:00|2:00/i);
    expect(describeCron("@daily")).toMatch(/12:00 AM|00:00/i);
    expect(describeCron("@hourly")).toMatch(/hour/i);
    expect(describeCron("0 0 1 1 * 2030")).toMatch(/2030/);
    expect(describeCron("0 25 * * *")).toBeNull();
    expect(describeCron("@DAILY")).toBeNull();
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
  it("detects sub-hourly schedules accurately including duplicate list entries", () => {
    expect(isSubHourlyCron("* * * * *")).toBe(true);
    expect(isSubHourlyCron("*/15 * * * *")).toBe(true);
    expect(isSubHourlyCron("*/59 * * * *")).toBe(true);
    expect(isSubHourlyCron("0,30 * * * *")).toBe(true);
    expect(isSubHourlyCron("0-5 * * * *")).toBe(true);
    expect(isSubHourlyCron("*/30 * * * * * *")).toBe(true);

    expect(isSubHourlyCron("0,0 * * * *")).toBe(false);
    expect(isSubHourlyCron("0,00 * * * *")).toBe(false);
    expect(isSubHourlyCron("5-5,5 * * * *")).toBe(false);
    expect(isSubHourlyCron("59/10 * * * *")).toBe(false);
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
    expect(parseCronToBuilderState("0 2 * * 0-5")).toEqual({
      cadence: "weekly",
      days: [0, 1, 2, 3, 4, 5],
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

  it("classifies complex, multi-field, Sunday-ending dow ranges, and invalid expressions as custom", () => {
    for (const expr of [
      "0 2 * * MON-SUN",
      "0 2 * * 1-7",
      "0 2 * * 0-7",
      "0 2 * * 0-0",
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

  it("switches builder cadence preserving existing hour/minute and cadence-specific fields", () => {
    const weekly = { cadence: "weekly" as const, days: [1, 3, 5], hour: 6, minute: 45 };
    expect(switchBuilderCadence(weekly, "minutes")).toEqual({
      cadence: "minutes",
      intervalMinutes: 15,
    });
    expect(switchBuilderCadence(weekly, "hourly")).toEqual({
      cadence: "hourly",
      intervalHours: 1,
      minute: 45,
    });
    expect(switchBuilderCadence(weekly, "daily")).toEqual({
      cadence: "daily",
      hour: 6,
      minute: 45,
    });
    expect(switchBuilderCadence(weekly, "weekly")).toEqual(weekly);
    expect(switchBuilderCadence(weekly, "monthly")).toEqual({
      cadence: "monthly",
      mode: "day",
      day: 1,
      hour: 6,
      minute: 45,
    });
    expect(switchBuilderCadence({ cadence: "custom" }, "daily")).toEqual({
      cadence: "daily",
      hour: 2,
      minute: 0,
    });
    expect(switchBuilderCadence(weekly, "unknown")).toBeNull();
  });
});
