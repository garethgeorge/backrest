import React, { useEffect, useMemo, useState } from "react";
import {
  Box,
  Button,
  Flex,
  Spinner,
  Stack,
  Table,
  Text,
  createListCollection,
} from "@chakra-ui/react";
import {
  FiFile,
  FiFolder,
  FiMoreHorizontal,
  FiRefreshCw,
} from "react-icons/fi";
import {
  DiffEntry,
  DiffEntry_Change,
  DiffSnapshotsResponse,
} from "../../../gen/ts/v1/service_pb";
import { ResticSnapshot } from "../../../gen/ts/v1/restic_pb";
import { backrestService } from "../../api/client";
import { useShowModal } from "../../components/common/ModalManager";
import {
  SelectContent,
  SelectItem,
  SelectRoot,
  SelectTrigger,
  SelectValueText,
} from "../../components/ui/select";
import {
  MenuContent,
  MenuItem,
  MenuItemText,
  MenuRoot,
  MenuTrigger,
} from "../../components/ui/menu";
import { Field } from "../../components/ui/field";
import { formatTime, normalizeSnapshotId } from "../../lib/formatting";
import { RestoreModal } from "./SnapshotBrowser";
import * as m from "../../paraglide/messages";

// Children fetched per request. The server holds the whole diff, so this only bounds how many
// rows one huge directory renders before the user asks for more.
const PAGE_SIZE = 500;

const CHANGE_STYLES: Record<
  DiffEntry_Change,
  { color: string; icon: string; label: () => string }
> = {
  [DiffEntry_Change.UNKNOWN]: { color: "fg.muted", icon: "?", label: () => "" },
  [DiffEntry_Change.ADDED]: {
    color: "green.fg",
    icon: "+",
    label: m.snapshot_diff_change_added,
  },
  [DiffEntry_Change.REMOVED]: {
    color: "red.fg",
    icon: "−",
    label: m.snapshot_diff_change_removed,
  },
  [DiffEntry_Change.MODIFIED]: {
    color: "orange.fg",
    icon: "~",
    label: m.snapshot_diff_change_modified,
  },
  [DiffEntry_Change.MIXED]: {
    color: "fg.muted",
    icon: "±",
    label: m.snapshot_diff_change_mixed,
  },
};

const snapshotLabel = (s: ResticSnapshot) =>
  `${normalizeSnapshotId(s.id)} — ${formatTime(Number(s.unixTimeMs))}`;

/**
 * Compares `snapshot` with another snapshot of the same repo, one directory at a time. The
 * older of the two is always the base, so "added" means present only in the newer snapshot.
 */
export const SnapshotDiff = ({
  repoId,
  planId,
  snapshot,
}: {
  repoId: string;
  planId?: string;
  snapshot: ResticSnapshot;
}) => {
  const showModal = useShowModal();
  const [snapshots, setSnapshots] = useState<ResticSnapshot[] | null>(null);
  const [otherId, setOtherId] = useState("");
  const [path, setPath] = useState("/");
  // `key` is the pair + directory `data` lists, so a response for one the user has since left
  // is never shown as the current one.
  const [listing, setListing] = useState<{
    key: string;
    data: DiffSnapshotsResponse;
  } | null>(null);
  const [loading, setLoading] = useState(false);
  const [loadingMore, setLoadingMore] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    let cancelled = false;
    backrestService
      .listSnapshots({ repoId })
      .then((resp) => {
        if (cancelled) return;
        const others = resp.snapshots
          .filter((s) => s.id !== snapshot.id)
          .sort((a, b) => Number(b.unixTimeMs) - Number(a.unixTimeMs));
        setSnapshots(others);
        // Default to the previous snapshot — "what changed in this backup" — else the next one.
        const t = Number(snapshot.unixTimeMs);
        const def =
          others.find((s) => Number(s.unixTimeMs) <= t) ??
          others[others.length - 1];
        setOtherId(def?.id ?? "");
      })
      .catch(
        (e) =>
          !cancelled &&
          setError(m.snapshot_diff_failed({ message: e.message })),
      );
    return () => {
      cancelled = true;
    };
  }, [repoId, snapshot.id, snapshot.unixTimeMs]);

  const other = snapshots?.find((s) => s.id === otherId);
  const [base, target] = !other
    ? [undefined, undefined]
    : Number(other.unixTimeMs) <= Number(snapshot.unixTimeMs)
      ? [other, snapshot]
      : [snapshot, other];
  const pairKey = base && target ? `${base.id}:${target.id}` : "";
  const listingKey = `${pairKey}:${path}`;

  useEffect(() => {
    setPath("/");
  }, [pairKey]);

  useEffect(() => {
    if (!base || !target) return;
    let cancelled = false;
    setLoading(true);
    setError("");
    backrestService
      .diffSnapshots({
        repoId,
        snapshotA: base.id,
        snapshotB: target.id,
        path,
        offset: 0,
        limit: PAGE_SIZE,
      })
      .then((data) => !cancelled && setListing({ key: listingKey, data }))
      .catch(
        (e) =>
          !cancelled &&
          setError(m.snapshot_diff_failed({ message: e.message })),
      )
      .finally(() => !cancelled && setLoading(false));
    return () => {
      cancelled = true;
    };
    // listingKey captures base, target and path.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [repoId, listingKey]);

  const loadMore = async () => {
    if (!base || !target || listing?.key !== listingKey) return;
    const key = listingKey;
    const offset = listing.data.entries.length;
    setLoadingMore(true);
    try {
      const next = await backrestService.diffSnapshots({
        repoId,
        snapshotA: base.id,
        snapshotB: target.id,
        path,
        offset,
        limit: PAGE_SIZE,
      });
      // Append only onto the exact page this request continued from.
      setListing((prev) =>
        prev && prev.key === key && prev.data.entries.length === offset
          ? {
              key,
              data: {
                ...next,
                entries: [...prev.data.entries, ...next.entries],
              },
            }
          : prev,
      );
    } catch (e: any) {
      setError(m.snapshot_diff_failed({ message: e.message }));
    } finally {
      setLoadingMore(false);
    }
  };

  const restore = (entry: DiffEntry) => {
    if (!base || !target) return;
    // A removed path only exists in the base (older) snapshot; everything else restores from the newer one.
    const from = entry.change === DiffEntry_Change.REMOVED ? base : target;
    showModal(
      <RestoreModal
        repoId={repoId}
        planId={planId}
        snapshotId={from.id}
        path={entry.path}
      />,
    );
  };

  const collection = useMemo(
    () =>
      createListCollection({
        items: (snapshots ?? []).map((s) => ({
          value: s.id,
          label: snapshotLabel(s),
        })),
      }),
    [snapshots],
  );

  if (snapshots === null) {
    return error ? (
      <Text color="fg.error">{error}</Text>
    ) : (
      <Spinner size="sm" />
    );
  }
  if (snapshots.length === 0) {
    return <Text color="fg.muted">{m.snapshot_diff_no_other_snapshots()}</Text>;
  }

  // Totals are the whole diff's, identical in every directory's listing — keep showing them while
  // another directory loads.
  const totals = listing?.key.startsWith(pairKey + ":")
    ? listing.data
    : undefined;
  const totalChanges = totals
    ? Number(totals.totalAdded + totals.totalRemoved + totals.totalModified)
    : 0;
  const dir = listing?.key === listingKey ? listing.data : undefined;
  const remaining = dir ? dir.totalEntries - dir.entries.length : 0;
  const crumbs = path.split("/").filter(Boolean);

  return (
    <Stack gap={3} data-testid="snapshot-diff">
      <Field label={m.snapshot_diff_compare_with()}>
        <SelectRoot
          collection={collection}
          value={otherId ? [otherId] : []}
          onValueChange={(e: any) => e.value[0] && setOtherId(e.value[0])}
          size="sm"
        >
          {/* @ts-ignore */}
          <SelectTrigger>
            {/* @ts-ignore */}
            <SelectValueText />
          </SelectTrigger>
          {/* @ts-ignore */}
          <SelectContent zIndex={2000}>
            {collection.items.map((o) => (
              <SelectItem item={o} key={o.value}>
                {o.label}
              </SelectItem>
            ))}
          </SelectContent>
        </SelectRoot>
      </Field>

      {base && target && (
        <Text fontSize="sm" color="fg.muted" fontFamily="mono">
          {normalizeSnapshotId(base.id)} → {normalizeSnapshotId(target.id)}
        </Text>
      )}

      {error && <Text color="fg.error">{error}</Text>}

      {!totals ? (
        loading && (
          <Flex align="center" gap={2} color="fg.muted" fontSize="sm">
            <Spinner size="sm" /> {m.snapshot_diff_running()}
          </Flex>
        )
      ) : totalChanges === 0 ? (
        <Text color="fg.muted">{m.snapshot_diff_no_differences()}</Text>
      ) : (
        <>
          <Flex gap={4} fontSize="sm" fontWeight="medium">
            {totals.totalAdded > 0 && (
              <Text color="green.fg">
                {m.snapshot_diff_total_added({
                  count: totals.totalAdded.toLocaleString(),
                })}
              </Text>
            )}
            {totals.totalRemoved > 0 && (
              <Text color="red.fg">
                {m.snapshot_diff_total_removed({
                  count: totals.totalRemoved.toLocaleString(),
                })}
              </Text>
            )}
            {totals.totalModified > 0 && (
              <Text color="orange.fg">
                {m.snapshot_diff_total_modified({
                  count: totals.totalModified.toLocaleString(),
                })}
              </Text>
            )}
          </Flex>

          <Flex
            gap={1}
            fontSize="sm"
            color="fg.muted"
            wrap="wrap"
            data-testid="snapshot-diff-breadcrumb"
          >
            <Button
              size="xs"
              variant="ghost"
              onClick={() => setPath("/")}
              disabled={path === "/"}
            >
              /
            </Button>
            {crumbs.map((part, i) => {
              const to = "/" + crumbs.slice(0, i + 1).join("/");
              return (
                <Button
                  key={to}
                  size="xs"
                  variant="ghost"
                  onClick={() => setPath(to)}
                  disabled={to === path}
                >
                  {part}
                </Button>
              );
            })}
          </Flex>

          {!dir ? (
            loading && <Spinner size="sm" />
          ) : dir.entries.length === 0 ? (
            <Text color="fg.muted">{m.snapshot_diff_no_changes_here()}</Text>
          ) : (
            <Box>
              <Table.Root size="sm" variant="outline" tableLayout="fixed">
                <Table.Body>
                  {dir.entries.map((entry) => {
                    const style = CHANGE_STYLES[entry.change];
                    return (
                      <Table.Row
                        key={entry.path}
                        data-testid="snapshot-diff-entry"
                        cursor={entry.isDir ? "pointer" : undefined}
                        _hover={entry.isDir ? { bg: "bg.muted" } : undefined}
                        onClick={() => entry.isDir && setPath(entry.path)}
                      >
                        <Table.Cell>
                          <Flex align="center" gap={2} minW={0}>
                            <Box flexShrink={0} color="fg.muted">
                              {entry.isDir ? <FiFolder /> : <FiFile />}
                            </Box>
                            <Text truncate title={entry.path}>
                              {entry.name}
                            </Text>
                          </Flex>
                        </Table.Cell>
                        <Table.Cell width="8rem" whiteSpace="nowrap">
                          <Text
                            as="span"
                            fontFamily="mono"
                            fontSize="xs"
                            color={style.color}
                          >
                            {style.icon} {style.label()}
                          </Text>
                        </Table.Cell>
                        <Table.Cell
                          width="3rem"
                          onClick={(e: any) => e.stopPropagation()}
                        >
                          <MenuRoot>
                            {/* @ts-ignore */}
                            <MenuTrigger asChild>
                              <Button
                                size="xs"
                                variant="ghost"
                                aria-label={m.operation_row_actions()}
                              >
                                <FiMoreHorizontal />
                              </Button>
                            </MenuTrigger>
                            {/* @ts-ignore */}
                            <MenuContent>
                              {/* @ts-ignore */}
                              <MenuItem
                                value="restore"
                                onClick={() => restore(entry)}
                              >
                                <FiRefreshCw />
                                {/* @ts-ignore */}
                                <MenuItemText>
                                  {m.snapshot_browser_restore_to_path()}
                                </MenuItemText>
                              </MenuItem>
                            </MenuContent>
                          </MenuRoot>
                        </Table.Cell>
                      </Table.Row>
                    );
                  })}
                </Table.Body>
              </Table.Root>
              {remaining > 0 && (
                <Flex
                  align="center"
                  justify="center"
                  gap={3}
                  mt={2}
                  fontSize="sm"
                  color="fg.muted"
                >
                  <Text>
                    {m.snapshot_diff_showing({
                      shown: dir.entries.length.toLocaleString(),
                      total: dir.totalEntries.toLocaleString(),
                    })}
                  </Text>
                  <Button
                    size="xs"
                    variant="outline"
                    loading={loadingMore}
                    onClick={loadMore}
                  >
                    {m.snapshot_diff_show_more({
                      count: Math.min(remaining, PAGE_SIZE).toLocaleString(),
                    })}
                  </Button>
                </Flex>
              )}
            </Box>
          )}
        </>
      )}
    </Stack>
  );
};
