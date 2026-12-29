import { create } from "@bufbuild/protobuf";
import { screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { Schedule_Clock } from "../../../gen/ts/v1/config_pb";
import { PreviewScheduleResponseSchema } from "../../../gen/ts/v1/uiservice_pb";
import { backrestUIService } from "../../api/client";
import * as m from "../../paraglide/messages";
import {
  ScheduleDefaultsDaily,
  ScheduleDefaultsInfrequent,
  ScheduleFormItem,
} from "./ScheduleFormItem";
import { renderWithProviders } from "../../test/render";

// ScheduleFormItem is a controlled component operating on the protobuf-es
// toJson "flat" form-data shape (oneof fields hoisted to top-level keys, enum
// as its string NAME) rather than the nested { schedule: { case, value } }
// runtime shape - see the component's own comments. The harness below mirrors
// that contract: it holds the emitted value in state and re-renders, so mode
// switches and edits can be composed the same way a real form would use them.
const Harness = (props: {
  onChange: (val: any) => void;
  defaults?: typeof ScheduleDefaultsDaily;
  initial?: any;
}) => {
  const [value, setValue] = useState<any>(props.initial);
  return (
    <ScheduleFormItem
      value={value}
      defaults={props.defaults}
      onChange={(v) => {
        props.onChange(v);
        setValue(v);
      }}
    />
  );
};

describe("ScheduleFormItem", () => {
  it("initializes a missing clock to the defaults' clock enum name on mount", async () => {
    const onChange = vi.fn();
    renderWithProviders(
      <Harness onChange={onChange} defaults={ScheduleDefaultsDaily} />,
    );

    // ScheduleDefaultsDaily.clock = Schedule_Clock.LOCAL -> "CLOCK_LOCAL"
    expect(onChange).toHaveBeenCalledWith({ clock: "CLOCK_LOCAL" });
  });

  it("initializes clock to CLOCK_LAST_RUN_TIME under ScheduleDefaultsInfrequent", async () => {
    const onChange = vi.fn();
    renderWithProviders(
      <Harness onChange={onChange} defaults={ScheduleDefaultsInfrequent} />,
    );

    expect(onChange).toHaveBeenCalledWith({ clock: "CLOCK_LAST_RUN_TIME" });
  });

  it("switching to the days-interval mode applies defaults.maxFrequencyDays", async () => {
    const onChange = vi.fn();
    const { user } = renderWithProviders(
      <Harness onChange={onChange} defaults={ScheduleDefaultsInfrequent} />,
    );

    await user.click(
      screen.getByRole("button", {
        name: m.add_plan_modal_schedule_interval_days(),
      }),
    );

    expect(onChange).toHaveBeenLastCalledWith({
      clock: "CLOCK_LAST_RUN_TIME",
      maxFrequencyDays: ScheduleDefaultsInfrequent.maxFrequencyDays,
    });
    expect(ScheduleDefaultsInfrequent.maxFrequencyDays).toBe(30);
  });

  it("switching to the hours-interval mode applies defaults.maxFrequencyHours", async () => {
    const onChange = vi.fn();
    const { user } = renderWithProviders(
      <Harness onChange={onChange} defaults={ScheduleDefaultsDaily} />,
    );

    await user.click(
      screen.getByRole("button", {
        name: m.add_plan_modal_schedule_interval_hours(),
      }),
    );

    expect(onChange).toHaveBeenLastCalledWith({
      clock: "CLOCK_LOCAL",
      maxFrequencyHours: ScheduleDefaultsDaily.maxFrequencyHours,
    });
    expect(ScheduleDefaultsDaily.maxFrequencyHours).toBe(24);
  });

  it("lists Cron as the first schedule type option and uses canonical staggered defaults", () => {
    renderWithProviders(
      <Harness onChange={vi.fn()} defaults={ScheduleDefaultsDaily} />,
    );

    const group = screen
      .getByRole("button", { name: m.add_plan_modal_schedule_cron() })
      .closest('[role="group"]')!;
    const buttons = within(group as HTMLElement).getAllByRole("button");
    expect(buttons.map((b) => b.textContent)).toEqual([
      m.add_plan_modal_schedule_cron(),
      m.add_plan_modal_schedule_interval_hours(),
      m.add_plan_modal_schedule_interval_days(),
      m.add_plan_modal_schedule_disabled_label(),
    ]);
    expect(ScheduleDefaultsDaily.cron).toBe("0 */4 * * *");
    expect(ScheduleDefaultsInfrequent.cron).toBe("0 4 1 * *");
  });

  it("switching to cron mode applies defaults.cron", async () => {
    const onChange = vi.fn();
    const { user } = renderWithProviders(
      <Harness onChange={onChange} defaults={ScheduleDefaultsDaily} />,
    );

    await user.click(
      screen.getByRole("button", { name: m.add_plan_modal_schedule_cron() }),
    );

    expect(onChange).toHaveBeenLastCalledWith({
      clock: "CLOCK_LOCAL",
      cron: ScheduleDefaultsDaily.cron,
    });
  });

  it("switching to disabled mode sets disabled: true and preserves clock", async () => {
    const onChange = vi.fn();
    const { user } = renderWithProviders(
      <Harness onChange={onChange} defaults={ScheduleDefaultsDaily} />,
    );

    await user.click(
      screen.getByRole("button", {
        name: m.add_plan_modal_schedule_disabled_label(),
      }),
    );

    expect(onChange).toHaveBeenLastCalledWith({
      clock: "CLOCK_LOCAL",
      disabled: true,
    });
    // Disabled mode hides the clock selector entirely.
    expect(
      screen.queryByText(m.add_plan_modal_schedule_reference_clock()),
    ).not.toBeInTheDocument();
  });

  it("keeps builder hidden until focus while showing field legend below the input", async () => {
    const onChange = vi.fn();
    const { user } = renderWithProviders(
      <Harness
        onChange={onChange}
        defaults={ScheduleDefaultsDaily}
        initial={{ clock: "CLOCK_LOCAL", cron: "0 */4 * * *" }}
      />,
    );

    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: m.cron_cadence_minutes() }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: m.cron_cadence_monthly() }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: m.cron_builder_done() }),
    ).not.toBeInTheDocument();

    // Colored field legend lives directly beneath the input even at rest.
    for (const label of [
      m.cron_field_minute(),
      m.cron_field_hour(),
      m.cron_field_dom(),
      m.cron_field_month(),
      m.cron_field_dow(),
    ]) {
      expect(screen.getByRole("button", { name: label })).toBeVisible();
    }

    const cronInput = screen.getByDisplayValue("0 */4 * * *");
    await user.click(cronInput);

    const dialog = await screen.findByRole("dialog");
    expect(
      within(dialog).getByRole("button", { name: m.cron_cadence_weekly() }),
    ).toBeVisible();
    expect(
      within(dialog).queryByRole("button", { name: m.cron_field_hour() }),
    ).not.toBeInTheDocument();
  });

  it("editing the cron expression input propagates the new cron string", async () => {
    const onChange = vi.fn();
    const { user } = renderWithProviders(
      <Harness
        onChange={onChange}
        defaults={ScheduleDefaultsDaily}
        initial={{ clock: "CLOCK_LOCAL", cron: "0 0 * * *" }}
      />,
    );

    const cronInput = screen.getByDisplayValue("0 0 * * *");
    await user.type(cronInput, "1");

    expect(onChange).toHaveBeenLastCalledWith({
      clock: "CLOCK_LOCAL",
      cron: "0 0 * * *1",
    });
  });

  it("clearing the cron expression stays in cron mode and shows required error", async () => {
    const onChange = vi.fn();
    const { user } = renderWithProviders(
      <Harness
        onChange={onChange}
        defaults={ScheduleDefaultsDaily}
        initial={{ clock: "CLOCK_LOCAL", cron: "0 0 * * *" }}
      />,
    );

    const cronInput = screen.getByDisplayValue("0 0 * * *");
    await user.clear(cronInput);

    expect(onChange).toHaveBeenLastCalledWith({
      clock: "CLOCK_LOCAL",
      cron: "",
    });
    expect(screen.getByDisplayValue("")).toBeInTheDocument();
    const popdown = await screen.findByRole("dialog");
    expect(
      within(popdown).getAllByText(m.cron_error_required()),
    ).toHaveLength(1);
  });

  it("opens the popdown builder on focus and updates cron live for Weekly, Monthly, and Hourly", async () => {
    const onChange = vi.fn();
    const { user } = renderWithProviders(
      <Harness
        onChange={onChange}
        defaults={ScheduleDefaultsDaily}
        initial={{ clock: "CLOCK_LOCAL", cron: "0 2 * * 1-5" }}
      />,
    );

    await user.click(screen.getByDisplayValue("0 2 * * 1-5"));
    const popdown = await screen.findByRole("dialog");

    // Toggle Tuesday and Thursday off to leave Mon/Wed/Fri.
    await user.click(
      within(popdown).getByRole("button", { name: m.cron_weekday_tue() }),
    );
    await user.click(
      within(popdown).getByRole("button", { name: m.cron_weekday_thu() }),
    );
    expect(onChange).toHaveBeenLastCalledWith({
      clock: "CLOCK_LOCAL",
      cron: "0 2 * * 1,3,5",
    });

    // Switch to Monthly and pick Last day (L).
    await user.click(
      within(popdown).getByRole("button", { name: m.cron_cadence_monthly() }),
    );
    await user.click(
      within(popdown).getByRole("button", {
        name: m.cron_builder_monthly_last_day(),
      }),
    );
    expect(onChange).toHaveBeenLastCalledWith({
      clock: "CLOCK_LOCAL",
      cron: "0 2 L * *",
    });

    // Switch to Hourly via the builder cadence tab.
    await user.click(
      within(popdown).getByRole("button", { name: m.cron_cadence_hourly() }),
    );
    expect(onChange).toHaveBeenLastCalledWith({
      clock: "CLOCK_LOCAL",
      cron: "0 * * * *",
    });
  });

  it("moves focus into the popdown on Tab and closes on Escape while staying focused on input", async () => {
    const onChange = vi.fn();
    const { user } = renderWithProviders(
      <Harness
        onChange={onChange}
        defaults={ScheduleDefaultsDaily}
        initial={{ clock: "CLOCK_LOCAL", cron: "0 2 * * 1-5" }}
      />,
    );

    const cronInput = screen.getByDisplayValue("0 2 * * 1-5");
    await user.click(cronInput);
    const popdown = await screen.findByRole("dialog");

    await user.tab();
    expect(popdown.contains(document.activeElement)).toBe(true);
    expect(document.activeElement).toBe(
      within(popdown).getByRole("button", { name: m.cron_cadence_minutes() }),
    );

    // Shift+Tab from first focusable returns to the cron input.
    await user.tab({ shift: true });
    expect(document.activeElement).toBe(cronInput);

    // Escape closes only the popdown and leaves focus on the input.
    await user.keyboard("{Escape}");
    await waitFor(() => {
      const dialog = screen.queryByRole("dialog");
      expect(!dialog || dialog.getAttribute("data-state") === "closed").toBe(
        true,
      );
    });
    expect(cronInput).toBeInTheDocument();
    expect(document.activeElement).toBe(cronInput);

    // Re-clicking the input reopens the popdown.
    await user.click(cronInput);
    expect(await screen.findByRole("dialog")).toHaveAttribute(
      "data-state",
      "open",
    );
  });

  it("closes the popdown when clicking Done", async () => {
    const onChange = vi.fn();
    const { user } = renderWithProviders(
      <Harness
        onChange={onChange}
        defaults={ScheduleDefaultsDaily}
        initial={{ clock: "CLOCK_LOCAL", cron: "0 2 * * 1-5" }}
      />,
    );

    await user.click(screen.getByDisplayValue("0 2 * * 1-5"));
    const popdown = await screen.findByRole("dialog");
    await user.click(
      within(popdown).getByRole("button", { name: m.cron_builder_done() }),
    );

    await waitFor(() => {
      const dialog = screen.queryByRole("dialog");
      expect(!dialog || dialog.getAttribute("data-state") === "closed").toBe(
        true,
      );
    });
  });

  it("preserves custom expressions when focusing the cron input", async () => {
    const onChange = vi.fn();
    const { user } = renderWithProviders(
      <Harness
        onChange={onChange}
        defaults={ScheduleDefaultsDaily}
        initial={{ clock: "CLOCK_LOCAL", cron: "0 0 * * 1#1" }}
      />,
    );

    await user.click(screen.getByDisplayValue("0 0 * * 1#1"));
    const popdown = await screen.findByRole("dialog");

    expect(
      within(popdown).getByText(m.cron_builder_custom_notice()),
    ).toBeInTheDocument();
    expect(screen.getByDisplayValue("0 0 * * 1#1")).toBeInTheDocument();
    expect(onChange).not.toHaveBeenCalled();
  });

  it("displays field-specific error once without duplicating or showing custom notice, and skips previewSchedule", async () => {
    const onChange = vi.fn();
    const { user } = renderWithProviders(
      <Harness
        onChange={onChange}
        defaults={ScheduleDefaultsDaily}
        initial={{ clock: "CLOCK_LOCAL", cron: "0 25 * * *" }}
      />,
    );

    // At rest: single error message in the document.
    expect(screen.getAllByText(/hour allows 0-23/i)).toHaveLength(1);

    // When opened and Hour legend clicked (outside popdown): syntax hint swaps into the popdown's bottom syntax line, error shown ONCE inside popdown, custom notice hidden.
    await user.click(screen.getByDisplayValue("0 25 * * *"));
    const popdown = await screen.findByRole("dialog");
    await user.click(
      screen.getByRole("button", { name: m.cron_field_hour() }),
    );

    expect(within(popdown).getByText(m.cron_hint_hour())).toBeVisible();
    expect(within(popdown).getAllByText(/hour allows 0-23/i)).toHaveLength(1);
    expect(
      within(popdown).queryByText(m.cron_builder_custom_notice()),
    ).not.toBeInTheDocument();

    await new Promise((r) => setTimeout(r, 250));
    expect(backrestUIService.previewSchedule).not.toHaveBeenCalled();
  });

  it("calls previewSchedule (debounced) for valid cron and renders returned nextRunTimesMs", async () => {
    const run1 = new Date(Date.UTC(2030, 0, 2, 3, 0, 0));
    const run2 = new Date(Date.UTC(2030, 0, 3, 3, 0, 0));
    vi.mocked(backrestUIService.previewSchedule).mockResolvedValue(
      create(PreviewScheduleResponseSchema, {
        valid: true,
        error: "",
        nextRunTimesMs: [BigInt(run1.getTime()), BigInt(run2.getTime())],
      }),
    );

    renderWithProviders(
      <Harness
        onChange={vi.fn()}
        defaults={ScheduleDefaultsDaily}
        initial={{ clock: "CLOCK_UTC", cron: "0 3 * * *" }}
      />,
    );

    await waitFor(() => {
      expect(backrestUIService.previewSchedule).toHaveBeenCalledTimes(1);
    });
    const callArg = vi.mocked(backrestUIService.previewSchedule).mock
      .calls[0][0];
    expect(callArg.count).toBe(3);
    expect(callArg.schedule?.clock).toBe(Schedule_Clock.UTC);
    expect(callArg.schedule?.schedule).toEqual({
      case: "cron",
      value: "0 3 * * *",
    });

    const fmt = new Intl.DateTimeFormat(undefined, {
      weekday: "short",
      month: "short",
      day: "numeric",
      hour: "2-digit",
      minute: "2-digit",
      hour12: false,
      timeZone: "UTC",
    });
    await waitFor(() => {
      expect(screen.getByText(fmt.format(run1))).toBeInTheDocument();
      expect(screen.getByText(fmt.format(run2))).toBeInTheDocument();
    });
  });

  it("shows backend validation error, marks input invalid, and hides custom notice for impossible dates", async () => {
    const backendMsg =
      'invalid cron "0 0 30 2 *": expression never matches a real date';
    vi.mocked(backrestUIService.previewSchedule).mockResolvedValue(
      create(PreviewScheduleResponseSchema, {
        valid: false,
        error: backendMsg,
        nextRunTimesMs: [],
      }),
    );

    const { user } = renderWithProviders(
      <Harness
        onChange={vi.fn()}
        defaults={ScheduleDefaultsDaily}
        initial={{ clock: "CLOCK_UTC", cron: "0 0 30 2 *" }}
      />,
    );

    const cronInput = screen.getByDisplayValue("0 0 30 2 *");
    await waitFor(() => {
      expect(screen.getByText(backendMsg)).toBeInTheDocument();
    });
    expect(cronInput).toHaveAttribute("aria-invalid", "true");

    await user.click(cronInput);
    const popdown = await screen.findByRole("dialog");
    expect(
      within(popdown).queryByText(m.cron_builder_custom_notice()),
    ).not.toBeInTheDocument();
    expect(within(popdown).getAllByText(backendMsg)).toHaveLength(1);
  });

  it("assigns distinct ids to Hour and Minute NumberInputs inside Field", async () => {
    const onChange = vi.fn();
    const { user } = renderWithProviders(
      <Harness
        onChange={onChange}
        defaults={ScheduleDefaultsDaily}
        initial={{ clock: "CLOCK_LOCAL", cron: "0 2 * * 1,3,5" }}
      />,
    );

    await user.click(screen.getByDisplayValue("0 2 * * 1,3,5"));
    const popdown = await screen.findByRole("dialog");
    const hourInput = within(popdown).getByRole("spinbutton", {
      name: m.cron_builder_hour_aria(),
    });
    const minuteInput = within(popdown).getByRole("spinbutton", {
      name: m.cron_builder_minute_aria(),
    });
    expect(hourInput.id).toBeTruthy();
    expect(minuteInput.id).toBeTruthy();
    expect(hourInput.id).not.toBe(minuteInput.id);
  });

  it("selecting a different reference clock updates the clock field only", async () => {
    const onChange = vi.fn();
    const { user } = renderWithProviders(
      <Harness
        onChange={onChange}
        defaults={ScheduleDefaultsDaily}
        initial={{ clock: "CLOCK_LOCAL", cron: "0 0 * * *" }}
      />,
    );

    await user.click(
      screen.getByRole("radio", { name: m.add_plan_modal_schedule_time_utc() }),
    );

    expect(onChange).toHaveBeenLastCalledWith({
      clock: "CLOCK_UTC",
      cron: "0 0 * * *",
    });
  });
});
