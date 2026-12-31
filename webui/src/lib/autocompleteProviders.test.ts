import { describe, expect, it } from "vitest";
import {
  backupFlagAutocompleteProvider,
  flagAutocompleteProvider,
} from "./autocompleteProviders";

const suggest = (input: string) => flagAutocompleteProvider.getItems!(input);

describe("flag autocomplete providers", () => {
  it("filters top-level flags by prefix and returns empty for unknown or free-form/boolean flags", () => {
    expect(suggest("--ca")).toEqual([
      { label: "--cacert <file>", value: "--cacert" },
      { label: "--cache-dir <directory>", value: "--cache-dir" },
    ]);
    expect(suggest("--xyz")).toEqual([]);
    expect(suggest("--http-user-agent asdf")).toEqual([]);
    expect(suggest("--no-cache ")).toEqual([]);
    expect(suggest("--unknown-flag foo")).toEqual([]);
    // Prototype-key safety (must not resolve Object.prototype properties).
    expect(suggest("-o toString=")).toEqual([]);
    expect(suggest("--constructor ")).toEqual([]);
  });

  it.each([
    [
      "--compression ",
      [
        "--compression auto",
        "--compression off",
        "--compression fastest",
        "--compression better",
        "--compression max",
      ],
    ],
    ["--compression=f", ["--compression=fastest"]],
    ["--compression max", []],
    [
      "--group-by host,",
      ["--group-by host,paths", "--group-by host,tags", "--group-by host,paths,tags"],
    ],
    ["-g p", ["-g paths,tags", "-g paths"]],
    ["--verbose=", ["--verbose=1", "--verbose=2"]],
    ["-v=", ["-v=1", "-v=2"]],
    ["--verbose ", []],
    ["-v ", []],
    ["-o s3.s", ["-o s3.storage-class="]],
    [
      "--option s3.storage-class=st",
      ["--option s3.storage-class=STANDARD", "--option s3.storage-class=STANDARD_IA"],
    ],
    ["-o azure.access-tier=c", ["-o azure.access-tier=Cool", "-o azure.access-tier=Cold"]],
    ["-o s3.region=us-east-1", []],
    ["-o s3.bucket-lookup=dns", []],
  ])("suggests values for %j", (input, expectedValues) => {
    expect(suggest(input).map((i) => i.value)).toEqual(expectedValues);
  });

  it("includes backup and global flags in backupFlagAutocompleteProvider", () => {
    const backup = backupFlagAutocompleteProvider.getItems!("--");
    expect(backup.some((i) => i.value === "--one-file-system")).toBe(true);
    expect(backup.some((i) => i.value === "--skip-if-unchanged")).toBe(true);
    expect(backup.some((i) => i.value === "--stuck-request-timeout")).toBe(true);
  });
});
