import { create } from "@bufbuild/protobuf";
import { act, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { OperationListSchema } from "../../../gen/ts/v1/operations_pb";
import { backrestService } from "../../api/client";
import * as m from "../../paraglide/messages";
import { makeConfig, makeRepo } from "../../test/proto";
import { renderWithProviders } from "../../test/render";
import { RunCommandModal } from "./RunCommandModal";
describe("RunCommandModal", () => {
  it("ignores whitespace, disables input while running, and clears input only on success", async () => {
    vi.mocked(backrestService.getOperations).mockResolvedValue(create(OperationListSchema, { operations: [] }));
    const repo = makeRepo({ id: "repo1", guid: "guid1" }); let resolveRun!: () => void, rejectRun!: (err: Error) => void;
    vi.mocked(backrestService.runCommand).mockImplementationOnce(() => new Promise<any>((_, rej) => (rejectRun = rej))).mockImplementationOnce(() => new Promise<any>((res) => (resolveRun = () => res({}))));
    const { user } = renderWithProviders(<RunCommandModal repo={repo} />, { config: makeConfig({ instance: "host1", repos: [repo] }) }); const input = await screen.findByPlaceholderText(m.repo_command_tooltip()); await user.type(input, "   {Enter}"); expect(backrestService.runCommand).not.toHaveBeenCalled();
    await user.clear(input); await user.type(input, "  snapshots  {Enter}"); await waitFor(() => expect(backrestService.runCommand).toHaveBeenLastCalledWith(expect.objectContaining({ repoId: "repo1", command: "snapshots" })));
    expect(input).toBeDisabled(); await act(async () => rejectRun(new Error("boom"))); await waitFor(() => expect(input).not.toBeDisabled()); expect(input).toHaveValue("  snapshots  ");
    await user.type(input, "{Enter}"); await waitFor(() => expect(backrestService.runCommand).toHaveBeenCalledTimes(2)); await act(async () => resolveRun()); await waitFor(() => expect(input).toHaveValue(""));
  });
});