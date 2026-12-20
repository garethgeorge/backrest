import { describe, expect, it } from "vitest";
import { create } from "@bufbuild/protobuf";
import { RepoSchema } from "../../../gen/ts/v1/config_pb";
import { cloneSiblings } from "./repoClones";

const repo = (id: string, guid: string, cloneOf = "") =>
  create(RepoSchema, { id, guid, cloneOf });

describe("cloneSiblings", () => {
  const primary = repo("a", "X");
  const clone = repo("b", "derived-b", "X");
  const clone2 = repo("c", "derived-c", "X");
  const other = repo("d", "Y");
  const pending = repo("e", "");
  const repos = [primary, clone, clone2, other, pending];

  it("links the original and every copy of the same repository to each other", () => {
    expect(cloneSiblings(repos, primary)).toEqual(["b", "c"]);
    expect(cloneSiblings(repos, clone)).toEqual(["a", "c"]);
  });

  it("returns nothing for unrelated or not-yet-resolved repos", () => {
    expect(cloneSiblings(repos, other)).toEqual([]);
    expect(cloneSiblings(repos, pending)).toEqual([]);
  });
});
