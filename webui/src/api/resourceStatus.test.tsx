import { create } from "@bufbuild/protobuf";
import { act, renderHook, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { OperationListSchema, OperationSchema, OperationStatus } from "../../gen/ts/v1/operations_pb";
import { OpSelectorSchema } from "../../gen/ts/v1/service_pb";
import { backrestService } from "./client";
import { selectorKey, useResourceStatus } from "./resourceStatus";

const makeOpList = (status: OperationStatus) =>
  create(OperationListSchema, { operations: [create(OperationSchema, { id: 1n, flowId: 1n, unixTimeStartMs: 1_700_000_000_000n, status })] });

describe("useResourceStatus", () => {
  it("handles bigint OpSelector fields and ignores stale results after unregister", async () => {
    const bigSel = create(OpSelectorSchema, { planId: "p", ids: [1n], flowId: 42n, modnoGte: 10n });
    expect(selectorKey(bigSel)).toContain("42");
    let r1!: (v: any) => void, r2!: (v: any) => void;
    vi.mocked(backrestService.getOperations)
      .mockImplementationOnce(() => new Promise((r) => { r1 = r; }))
      .mockImplementationOnce(() => new Promise((r) => { r2 = r; }));
    const first = renderHook(() => useResourceStatus(bigSel));
    await waitFor(() => expect(backrestService.getOperations).toHaveBeenCalledTimes(1));
    first.unmount();
    await act(async () => { r1(makeOpList(OperationStatus.STATUS_ERROR)); await Promise.resolve(); });
    const second = renderHook(() => useResourceStatus(bigSel));
    expect(second.result.current).toBe(OperationStatus.STATUS_UNKNOWN);
    await act(async () => { r2(makeOpList(OperationStatus.STATUS_SUCCESS)); await Promise.resolve(); });
    await waitFor(() => expect(second.result.current).toBe(OperationStatus.STATUS_SUCCESS));
    second.unmount();
  });
});
