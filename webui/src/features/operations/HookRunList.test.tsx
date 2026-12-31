import { create } from "@bufbuild/protobuf";
import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import {
  Hook_Condition,
  Hook_Edge,
  Hook_Scope,
} from "../../../gen/ts/v1/config_pb";
import {
  OperationSchema,
  OperationStatus,
} from "../../../gen/ts/v1/operations_pb";
import { renderWithProviders } from "../../test/render";
import { HookRunList } from "./HookRunList";

describe("HookRunList", () => {
  it("renders scope and edge badge when populated", () => {
    const op = create(OperationSchema, {
      id: 1n,
      status: OperationStatus.STATUS_SUCCESS,
      unixTimeStartMs: 1000n,
      unixTimeEndMs: 1500n,
      op: {
        case: "operationRunHook",
        value: {
          name: "docker_lifecycle hook plan/p1/hook/0",
          scope: Hook_Scope.FLOW,
          edge: Hook_Edge.ENTER,
          condition: Hook_Condition.UNKNOWN,
        },
      },
    });
    renderWithProviders(<HookRunList operations={[op]} />);
    expect(screen.getByText("Docker Lifecycle · p1 #1")).toBeInTheDocument();
    expect(screen.getByText("Entire Flow · Enter")).toBeInTheDocument();
  });

  it("formats background_command hook display names without raw snake_case", () => {
    const op = create(OperationSchema, {
      id: 3n,
      status: OperationStatus.STATUS_SUCCESS,
      unixTimeStartMs: 1000n,
      unixTimeEndMs: 1500n,
      op: {
        case: "operationRunHook",
        value: {
          name: "background_command hook repo/r1/hook/0",
          scope: Hook_Scope.FLOW,
          edge: Hook_Edge.ENTER,
          condition: Hook_Condition.UNKNOWN,
        },
      },
    });
    renderWithProviders(<HookRunList operations={[op]} />);
    expect(screen.getByText("Background Command · r1 #1")).toBeInTheDocument();
  });

  it("falls back to legacy condition badge when scope/edge are unspecified", () => {
    const op = create(OperationSchema, {
      id: 2n,
      status: OperationStatus.STATUS_ERROR,
      unixTimeStartMs: 1000n,
      unixTimeEndMs: 1500n,
      op: {
        case: "operationRunHook",
        value: {
          name: "command hook repo/r1/hook/0",
          scope: Hook_Scope.UNSPECIFIED,
          edge: Hook_Edge.UNSPECIFIED,
          condition: Hook_Condition.SNAPSHOT_ERROR,
        },
      },
    });
    renderWithProviders(<HookRunList operations={[op]} />);
    expect(screen.getByText(/Snapshot Error/)).toBeInTheDocument();
  });

  it("formats structured actionName/ownerId/hookIndex without regex and preserves displayMessage", () => {
    const op = create(OperationSchema, {
      id: 4n,
      status: OperationStatus.STATUS_SUCCESS,
      unixTimeStartMs: 1000n,
      unixTimeEndMs: 1500n,
      displayMessage: "running custom hook status",
      op: {
        case: "operationRunHook",
        value: {
          actionName: "actionDockerLifecycle",
          ownerId: "p1",
          hookIndex: 0,
          scope: Hook_Scope.FLOW,
          edge: Hook_Edge.ENTER,
          condition: Hook_Condition.UNKNOWN,
        },
      },
    });
    renderWithProviders(<HookRunList operations={[op]} />);
    expect(screen.getByText("Docker Lifecycle · p1 #1")).toBeInTheDocument();
    expect(screen.getByText("running custom hook status")).toBeInTheDocument();
  });
});
