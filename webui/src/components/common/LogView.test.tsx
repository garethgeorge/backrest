import { create } from "@bufbuild/protobuf";
import { screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { BytesValueSchema } from "../../../gen/ts/types/value_pb";
import { backrestService } from "../../api/client";
import { renderWithProviders } from "../../test/render";
import { LogView } from "./LogView";

describe("LogView", () => {
  it("decodes split UTF-8 chunks, resets limit on logref change, and ignores abort errors", async () => {
    const full = new TextEncoder().encode("hello 🎉 日本語\nsecond line");
    vi.mocked(backrestService.getLogs).mockImplementationOnce(async function* () {
      yield create(BytesValueSchema, { value: full.slice(0, 8) });
      yield create(BytesValueSchema, { value: full.slice(8) });
    });
    const first = renderWithProviders(<LogView logref="utf8" />);
    expect(await screen.findByText("hello 🎉 日本語")).toBeInTheDocument();
    expect(screen.getByText("second line")).toBeInTheDocument();
    first.unmount();

    const longLog = new TextEncoder().encode(Array.from({ length: 120 }, (_, i) => `line-${i}`).join("\n"));
    let sig1: AbortSignal | undefined;
    vi.mocked(backrestService.getLogs)
      .mockImplementationOnce((_r, o) => {
        sig1 = o?.signal;
        return (async function* () {
          yield create(BytesValueSchema, { value: longLog });
          await new Promise<void>((_res, rej) => o?.signal?.addEventListener("abort", () => rej(new Error("canceled")), { once: true }));
        })();
      })
      .mockImplementationOnce(async function* () { yield create(BytesValueSchema, { value: longLog }); });
    const Switcher = () => { const [r, setR] = useState("r1"); return (<><button onClick={() => setR("r2")}>switch</button><LogView logref={r} /></>); };
    const { user } = renderWithProviders(<Switcher />);
    await user.click(await screen.findByRole("button", { name: /more lines/i }));
    expect(screen.getByText("line-119")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "switch" }));
    await waitFor(() => expect(sig1?.aborted).toBe(true));
    expect(await screen.findByRole("button", { name: /more lines/i })).toBeInTheDocument();
    expect(screen.queryByText("line-119")).not.toBeInTheDocument();
    expect(screen.queryByText(/canceled/i)).not.toBeInTheDocument();
  });
});
