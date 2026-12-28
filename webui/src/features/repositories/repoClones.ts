import type { Repo } from "../../../gen/ts/v1/config_pb";

/** The repository ID `repo` was identified by: its guid, or for a clone the ID it shares. */
const engineId = (repo: Repo) => repo.cloneOf || repo.guid;

/**
 * IDs of the other configured repos that are copies of the same underlying repository as `repo`
 * (e.g. a cloned drive). The server gives each copy its own guid and marks all but the first with
 * `cloneOf`, so their snapshot histories stay separate even though restic reports one repository ID.
 */
export const cloneSiblings = (repos: Repo[], repo: Repo): string[] => {
  const id = engineId(repo);
  if (!id) return [];
  return repos
    .filter((r) => r.id !== repo.id && engineId(r) === id)
    .map((r) => r.id);
};
