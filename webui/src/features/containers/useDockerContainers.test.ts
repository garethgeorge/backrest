import { renderHook, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { create } from "@bufbuild/protobuf";
import { backrestUIService } from "../../api/client";
import {
  DockerContainerSchema,
  ListDockerContainersResponseSchema,
  type ListDockerContainersResponse,
} from "../../../gen/ts/v1/uiservice_pb";
import {
  refreshDockerContainers,
  resetDockerContainersStore,
  useDockerContainers,
} from "./useDockerContainers";

describe("useDockerContainers store", () => {
  beforeEach(() => {
    resetDockerContainersStore();
  });

  afterEach(() => {
    resetDockerContainersStore();
  });

  it("ignores stale out-of-order responses when a newer forced refresh resolves first", async () => {
    let resolveFirst!: (val: ListDockerContainersResponse) => void;
    let resolveSecond!: (val: ListDockerContainersResponse) => void;

    vi.mocked(backrestUIService.listDockerContainers)
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveFirst = resolve;
          }),
      )
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveSecond = resolve;
          }),
      );

    const { result } = renderHook(() => useDockerContainers(true));

    // Initial request is now in flight; issue a newer forced refresh.
    const secondPromise = refreshDockerContainers(true);

    resolveSecond(
      create(ListDockerContainersResponseSchema, {
        available: true,
        serverVersion: "29.0.0",
        containers: [
          create(DockerContainerSchema, { id: "new", name: "newer-container" }),
        ],
      }),
    );
    await secondPromise;

    await waitFor(() => {
      expect(result.current.containers.map((c) => c.name)).toEqual([
        "newer-container",
      ]);
      expect(result.current.loading).toBe(false);
    });

    // Now the older response resolves with stale data -> must be ignored.
    resolveFirst(
      create(ListDockerContainersResponseSchema, {
        available: true,
        serverVersion: "28.0.0",
        containers: [
          create(DockerContainerSchema, { id: "old", name: "stale-container" }),
        ],
      }),
    );
    await Promise.resolve();

    expect(result.current.containers.map((c) => c.name)).toEqual([
      "newer-container",
    ]);
    expect(result.current.serverVersion).toBe("29.0.0");
  });

  it("preserves error message when listDockerContainers rejects", async () => {
    vi.mocked(backrestUIService.listDockerContainers).mockRejectedValue(
      new Error("socket EACCES"),
    );

    const { result } = renderHook(() => useDockerContainers(true));

    await waitFor(() => {
      expect(result.current.initialized).toBe(true);
    });

    expect(result.current.available).toBe(false);
    expect(result.current.error).toContain("socket EACCES");
  });
});
