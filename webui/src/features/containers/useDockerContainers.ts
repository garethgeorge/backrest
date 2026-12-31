import { create } from "@bufbuild/protobuf";
import { StateTopic } from "../../../gen/ts/v1/service_pb";
import {
  type DockerContainer,
  ListDockerContainersRequestSchema,
} from "../../../gen/ts/v1/uiservice_pb";
import { backrestUIService } from "../../api/client";
import { createSyncedResource } from "../../state/syncedResource";

export interface DockerContainersState {
  available: boolean;
  error: string;
  serverVersion: string;
  containers: DockerContainer[];
  loading: boolean;
  initialized: boolean;
}

type DockerContainersData = Omit<
  DockerContainersState,
  "loading" | "initialized"
>;

const initialData: DockerContainersData = {
  available: false,
  error: "",
  serverVersion: "",
  containers: [],
};

const dockerContainersResource = createSyncedResource<
  DockerContainersData,
  boolean | undefined
>({
  topic: StateTopic.DOCKER_CONTAINERS,
  initialValue: initialData,
  fetch: async (forceRefresh = false) => {
    const resp = await backrestUIService.listDockerContainers(
      create(ListDockerContainersRequestSchema, { forceRefresh }),
    );
    return {
      available: resp.available,
      error: resp.error,
      serverVersion: resp.serverVersion,
      containers: resp.containers ?? [],
    };
  },
  onError: (err) => ({
    available: false,
    error: err instanceof Error ? err.message : String(err),
    serverVersion: "",
    containers: [],
  }),
});

export const resetDockerContainersStore = () => {
  dockerContainersResource.reset();
};

export const refreshDockerContainers = (forceRefresh = false): Promise<void> =>
  dockerContainersResource.refresh({
    force: forceRefresh,
    arg: forceRefresh,
  });

export const useDockerContainers = (enabled = true): DockerContainersState => {
  const snapshot = dockerContainersResource.useResource(enabled);
  return {
    ...snapshot.data,
    loading: snapshot.loading,
    initialized: snapshot.initialized,
  };
};
