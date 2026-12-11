import React, { useCallback, useEffect, useMemo, useState } from "react";
import {
  Badge,
  Box,
  Code,
  Flex,
  Heading,
  Input,
  SimpleGrid,
  Spinner,
  Stack,
  Text,
  createListCollection,
} from "@chakra-ui/react";
import { FiDatabase, FiFolder, FiRefreshCw, FiSearch } from "react-icons/fi";
import { create } from "@bufbuild/protobuf";
import { useSearchParams } from "react-router";
import { ResticSnapshot } from "../../../gen/ts/v1/restic_pb";
import {
  GetOperationsRequestSchema,
  ListSnapshotsRequestSchema,
  OpSelectorSchema,
} from "../../../gen/ts/v1/service_pb";
import { backrestService } from "../../api/client";
import { useConfig } from "../../app/provider";
import { alerts } from "../../components/common/Alerts";
import { Button } from "../../components/ui/button";
import { EmptyState } from "../../components/ui/empty-state";
import { InputGroup } from "../../components/ui/input-group";
import {
  SelectContent,
  SelectItem,
  SelectRoot,
  SelectTrigger,
  SelectValueText,
} from "../../components/ui/select";
import {
  formatBytes,
  formatTime,
  normalizeSnapshotId,
} from "../../lib/formatting";
import * as m from "../../paraglide/messages";
import { SnapshotBrowser } from "./SnapshotBrowser";

const ALL_PLANS_VALUE = "__all__";

export const SnapshotExplorerView: React.FC = () => {
  const [config] = useConfig();
  const [searchParams, setSearchParams] = useSearchParams();

  const repos = config?.repos ?? [];
  const plans = config?.plans ?? [];

  const initialRepoParam = searchParams.get("repo") || "";
  const initialPlanParam = searchParams.get("plan") || "";
  const initialSnapshotParam = searchParams.get("snapshot") || "";

  const [selectedRepoId, setSelectedRepoId] = useState<string>(() => {
    if (initialRepoParam && repos.some((r) => r.id === initialRepoParam)) {
      return initialRepoParam;
    }
    return repos[0]?.id ?? "";
  });
  const [selectedPlanId, setSelectedPlanId] = useState<string>(initialPlanParam);
  const [searchQuery, setSearchQuery] = useState<string>("");
  const [snapshots, setSnapshots] = useState<ResticSnapshot[]>([]);
  const [loading, setLoading] = useState<boolean>(false);
  const [selectedSnapshotId, setSelectedSnapshotId] = useState<string>(
    initialSnapshotParam,
  );
  const [snapshotOpMeta, setSnapshotOpMeta] = useState<{
    opId?: bigint;
    planId?: string;
  }>({});
  const [refreshCounter, setRefreshCounter] = useState<number>(0);

  // Keep selectedRepoId valid when config loads or changes.
  useEffect(() => {
    if (repos.length === 0) {
      setSelectedRepoId("");
      return;
    }
    if (!selectedRepoId || !repos.some((r) => r.id === selectedRepoId)) {
      setSelectedRepoId(repos[0].id);
    }
  }, [repos, selectedRepoId]);

  const selectedRepo = useMemo(
    () => repos.find((r) => r.id === selectedRepoId),
    [repos, selectedRepoId],
  );

  const plansForRepo = useMemo(
    () => plans.filter((p) => p.repo === selectedRepoId),
    [plans, selectedRepoId],
  );

  // Reset plan filter if it doesn't belong to the currently selected repo.
  useEffect(() => {
    if (
      selectedPlanId &&
      !plansForRepo.some((p) => p.id === selectedPlanId)
    ) {
      setSelectedPlanId("");
    }
  }, [plansForRepo, selectedPlanId]);

  const repoCollection = useMemo(
    () =>
      createListCollection({
        items: repos.map((repo) => ({
          label: repo.originInstanceId
            ? `${repo.id} (${repo.originInstanceId})`
            : repo.id,
          value: repo.id,
        })),
      }),
    [repos],
  );

  const planCollection = useMemo(
    () =>
      createListCollection({
        items: [
          { label: m.snapshot_explorer_all_plans(), value: ALL_PLANS_VALUE },
          ...plansForRepo.map((plan) => ({
            label: plan.id,
            value: plan.id,
          })),
        ],
      }),
    [plansForRepo],
  );

  // Fetch snapshots for the selected repo (and optional plan).
  useEffect(() => {
    if (!selectedRepoId) {
      setSnapshots([]);
      return;
    }

    let cancelled = false;
    setLoading(true);

    backrestService
      .listSnapshots(
        create(ListSnapshotsRequestSchema, {
          repoId: selectedRepoId,
          planId: selectedPlanId || "",
        }),
      )
      .then((resp) => {
        if (cancelled) return;
        const sorted = [...(resp.snapshots ?? [])].sort(
          (a, b) => Number(b.unixTimeMs) - Number(a.unixTimeMs),
        );
        setSnapshots(sorted);
      })
      .catch((e: any) => {
        if (cancelled) return;
        setSnapshots([]);
        alerts.error(
          m.snapshot_explorer_failed_to_load({
            message: e?.message || String(e),
          }),
        );
      })
      .finally(() => {
        if (!cancelled) {
          setLoading(false);
        }
      });

    return () => {
      cancelled = true;
    };
  }, [selectedRepoId, selectedPlanId, refreshCounter]);

  const filteredSnapshots = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    if (!q) return snapshots;
    return snapshots.filter((snap) => {
      const idMatch =
        snap.id.toLowerCase().includes(q) ||
        normalizeSnapshotId(snap.id).toLowerCase().includes(q);
      const hostMatch = snap.hostname.toLowerCase().includes(q);
      const userMatch = snap.username.toLowerCase().includes(q);
      const tagMatch = snap.tags.some((t) => t.toLowerCase().includes(q));
      const pathMatch = snap.paths.some((p) => p.toLowerCase().includes(q));
      return idMatch || hostMatch || userMatch || tagMatch || pathMatch;
    });
  }, [snapshots, searchQuery]);

  // Auto-select the newest matching snapshot when selection is empty or stale.
  useEffect(() => {
    if (filteredSnapshots.length === 0) {
      if (selectedSnapshotId) setSelectedSnapshotId("");
      return;
    }
    if (!filteredSnapshots.some((s) => s.id === selectedSnapshotId)) {
      setSelectedSnapshotId(filteredSnapshots[0].id);
    }
  }, [filteredSnapshots, selectedSnapshotId]);

  const selectedSnapshot = useMemo(
    () => filteredSnapshots.find((s) => s.id === selectedSnapshotId) ?? null,
    [filteredSnapshots, selectedSnapshotId],
  );

  // Look up the index operation for the selected snapshot so SnapshotBrowser can enable downloads.
  useEffect(() => {
    if (!selectedRepo || !selectedSnapshot) {
      setSnapshotOpMeta({});
      return;
    }

    let cancelled = false;
    backrestService
      .getOperations(
        create(GetOperationsRequestSchema, {
          selector: create(OpSelectorSchema, {
            repoGuid: selectedRepo.guid,
            snapshotId: selectedSnapshot.id,
          }),
          lastN: 10n,
        }),
      )
      .then((resp) => {
        if (cancelled) return;
        const indexOp = resp.operations.find(
          (op) => op.op.case === "operationIndexSnapshot",
        );
        if (indexOp) {
          setSnapshotOpMeta({
            opId: indexOp.id,
            planId: indexOp.planId || selectedPlanId || undefined,
          });
        } else {
          setSnapshotOpMeta({ planId: selectedPlanId || undefined });
        }
      })
      .catch(() => {
        if (!cancelled) {
          setSnapshotOpMeta({ planId: selectedPlanId || undefined });
        }
      });

    return () => {
      cancelled = true;
    };
  }, [selectedRepo, selectedSnapshot, selectedPlanId]);

  const handleRepoChange = useCallback(
    (repoId: string) => {
      setSelectedRepoId(repoId);
      setSelectedPlanId("");
      setSelectedSnapshotId("");
      setSearchParams(repoId ? { repo: repoId } : {}, { replace: true });
    },
    [setSearchParams],
  );

  const handlePlanChange = useCallback(
    (planValue: string) => {
      const nextPlan = planValue === ALL_PLANS_VALUE ? "" : planValue;
      setSelectedPlanId(nextPlan);
      setSelectedSnapshotId("");
      const nextParams: Record<string, string> = {};
      if (selectedRepoId) nextParams.repo = selectedRepoId;
      if (nextPlan) nextParams.plan = nextPlan;
      setSearchParams(nextParams, { replace: true });
    },
    [selectedRepoId, setSearchParams],
  );

  if (repos.length === 0) {
    return (
      <Box>
        <Heading size="xl" mb={4}>
          {m.app_menu_snapshot_explorer()}
        </Heading>
        <EmptyState
          icon={<FiDatabase />}
          title={m.snapshot_explorer_no_repos_title()}
          description={m.snapshot_explorer_no_repos_description()}
        />
      </Box>
    );
  }

  return (
    <Box>
      <Flex gap={4} align="center" wrap="wrap" mb={4}>
        <Heading size="xl">{m.app_menu_snapshot_explorer()}</Heading>
        <Box flex="1" />
        <Button
          size="sm"
          variant="outline"
          loading={loading}
          onClick={() => setRefreshCounter((c) => c + 1)}
          data-testid="snapshot-explorer-refresh"
        >
          <FiRefreshCw />
          {m.snapshot_explorer_refresh()}
        </Button>
      </Flex>

      {/* Filters bar */}
      <Flex gap={3} wrap="wrap" mb={4} align="center">
        <Box minW="220px" flex={{ base: "1 1 220px", md: "0 1 260px" }}>
          <SelectRoot
            collection={repoCollection}
            size="sm"
            value={selectedRepoId ? [selectedRepoId] : []}
            onValueChange={(e: any) => {
              if (e.value[0]) handleRepoChange(e.value[0]);
            }}
          >
            <SelectTrigger ariaLabel={m.snapshot_explorer_select_repo()}>
              <SelectValueText
                placeholder={m.snapshot_explorer_select_repo()}
              />
            </SelectTrigger>
            <SelectContent>
              {repoCollection.items.map((item) => (
                <SelectItem item={item} key={item.value}>
                  {item.label}
                </SelectItem>
              ))}
            </SelectContent>
          </SelectRoot>
        </Box>

        {plansForRepo.length > 0 && (
          <Box minW="200px" flex={{ base: "1 1 200px", md: "0 1 240px" }}>
            <SelectRoot
              collection={planCollection}
              size="sm"
              value={[selectedPlanId || ALL_PLANS_VALUE]}
              onValueChange={(e: any) => {
                if (e.value[0]) handlePlanChange(e.value[0]);
              }}
            >
              <SelectTrigger ariaLabel={m.snapshot_explorer_filter_plan()}>
                <SelectValueText
                  placeholder={m.snapshot_explorer_filter_plan()}
                />
              </SelectTrigger>
              <SelectContent>
                {planCollection.items.map((item) => (
                  <SelectItem item={item} key={item.value}>
                    {item.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </SelectRoot>
          </Box>
        )}

        <Box flex="1" minW="220px">
          <InputGroup startElement={<FiSearch />} width="full">
            <Input
              size="sm"
              placeholder={m.snapshot_explorer_search_placeholder()}
              value={searchQuery}
              onChange={(e) => setSearchQuery(e.target.value)}
              data-testid="snapshot-explorer-search"
            />
          </InputGroup>
        </Box>
      </Flex>

      {/* Main two-pane explorer */}
      <Flex
        direction={{ base: "column", lg: "row" }}
        gap={4}
        align="stretch"
      >
        {/* Left pane: Snapshots list */}
        <Box
          w={{ base: "full", lg: "340px" }}
          flexShrink={0}
          bg="bg.panel"
          borderWidth="1px"
          borderColor="border"
          borderRadius="md"
          overflow="hidden"
          display="flex"
          flexDirection="column"
          maxH={{ base: "320px", lg: "calc(100vh - 230px)" }}
        >
          <Flex
            align="center"
            justify="space-between"
            px={4}
            py={2.5}
            borderBottomWidth="1px"
            borderColor="border"
            flexShrink={0}
          >
            <Text fontSize="sm" fontWeight="semibold">
              {m.snapshot_explorer_snapshots_count({
                count: filteredSnapshots.length,
              })}
            </Text>
            {loading && <Spinner size="xs" />}
          </Flex>

          <Box overflowY="auto" flex="1">
            {loading && snapshots.length === 0 ? (
              <Flex justify="center" align="center" py={10}>
                <Spinner />
              </Flex>
            ) : filteredSnapshots.length === 0 ? (
              <Box p={4}>
                <EmptyState
                  title={m.snapshot_explorer_no_snapshots_title()}
                  description={m.snapshot_explorer_no_snapshots_description()}
                />
              </Box>
            ) : (
              <Stack gap={0}>
                {filteredSnapshots.map((snap) => {
                  const isSelected = snap.id === selectedSnapshotId;
                  const shortId = normalizeSnapshotId(snap.id);
                  return (
                    <Box
                      key={snap.id}
                      px={4}
                      py={2.5}
                      cursor="pointer"
                      bg={isSelected ? "bg.emphasized" : undefined}
                      _hover={{ bg: isSelected ? "bg.emphasized" : "bg.muted" }}
                      borderBottomWidth="1px"
                      borderColor="border"
                      onClick={() => setSelectedSnapshotId(snap.id)}
                      data-testid={`snapshot-item-${shortId}`}
                    >
                      <Flex align="center" justify="space-between" gap={2}>
                        <Text fontSize="sm" fontWeight="medium">
                          {formatTime(Number(snap.unixTimeMs))}
                        </Text>
                        <Code fontSize="xs">{shortId}</Code>
                      </Flex>
                      {snap.paths.length > 0 && (
                        <Text
                          fontSize="xs"
                          color="fg.muted"
                          mt={1}
                          overflow="hidden"
                          textOverflow="ellipsis"
                          whiteSpace="nowrap"
                          title={snap.paths.join(", ")}
                        >
                          {snap.paths.join(", ")}
                        </Text>
                      )}
                      {(snap.hostname || snap.tags.length > 0) && (
                        <Flex gap={1.5} wrap="wrap" mt={1.5}>
                          {snap.hostname && (
                            <Badge size="xs" variant="subtle">
                              {snap.hostname}
                            </Badge>
                          )}
                          {snap.tags.slice(0, 3).map((tag) => (
                            <Badge
                              key={tag}
                              size="xs"
                              variant="outline"
                              colorPalette="blue"
                            >
                              {tag}
                            </Badge>
                          ))}
                          {snap.tags.length > 3 && (
                            <Badge size="xs" variant="outline">
                              +{snap.tags.length - 3}
                            </Badge>
                          )}
                        </Flex>
                      )}
                    </Box>
                  );
                })}
              </Stack>
            )}
          </Box>
        </Box>

        {/* Right pane: Snapshot details & file browser */}
        <Box flex="1" minW="0">
          {!selectedSnapshot ? (
            <Box
              bg="bg.panel"
              borderWidth="1px"
              borderColor="border"
              borderRadius="md"
              p={8}
            >
              <EmptyState
                icon={<FiFolder />}
                title={m.snapshot_explorer_select_snapshot()}
              />
            </Box>
          ) : (
            <Stack gap={4}>
              {/* Snapshot metadata summary */}
              <Box
                bg="bg.panel"
                borderWidth="1px"
                borderColor="border"
                borderRadius="md"
                p={4}
              >
                <Flex
                  align="center"
                  justify="space-between"
                  wrap="wrap"
                  gap={2}
                  mb={3}
                >
                  <Flex align="center" gap={2} wrap="wrap">
                    <Heading size="md">
                      {formatTime(Number(selectedSnapshot.unixTimeMs))}
                    </Heading>
                    <Code fontSize="sm">
                      {normalizeSnapshotId(selectedSnapshot.id)}
                    </Code>
                  </Flex>
                  {selectedSnapshot.hostname && (
                    <Text fontSize="sm" color="fg.muted">
                      {selectedSnapshot.username
                        ? `${selectedSnapshot.username}@${selectedSnapshot.hostname}`
                        : selectedSnapshot.hostname}
                    </Text>
                  )}
                </Flex>

                <SimpleGrid columns={{ base: 1, md: 2, xl: 3 }} gap={3}>
                  {selectedSnapshot.paths.length > 0 && (
                    <Box>
                      <Text fontSize="xs" fontWeight="semibold" color="fg.muted">
                        {m.snapshot_explorer_paths()}
                      </Text>
                      <Text fontSize="sm" wordBreak="break-all">
                        {selectedSnapshot.paths.join(", ")}
                      </Text>
                    </Box>
                  )}

                  {selectedSnapshot.tags.length > 0 && (
                    <Box>
                      <Text fontSize="xs" fontWeight="semibold" color="fg.muted">
                        {m.op_row_tags()}
                      </Text>
                      <Flex gap={1} wrap="wrap" mt={0.5}>
                        {selectedSnapshot.tags.map((tag) => (
                          <Badge
                            key={tag}
                            size="xs"
                            variant="outline"
                            colorPalette="blue"
                          >
                            {tag}
                          </Badge>
                        ))}
                      </Flex>
                    </Box>
                  )}

                  {selectedSnapshot.summary && (
                    <Box>
                      <Text fontSize="xs" fontWeight="semibold" color="fg.muted">
                        {m.op_row_total_bytes()}
                      </Text>
                      <Text fontSize="sm">
                        {formatBytes(
                          Number(
                            selectedSnapshot.summary.totalBytesProcessed,
                          ),
                        )}{" "}
                        (
                        {selectedSnapshot.summary.totalFilesProcessed.toLocaleString()}{" "}
                        {m.snapshot_explorer_files().toLowerCase()})
                      </Text>
                    </Box>
                  )}
                </SimpleGrid>
              </Box>

              {/* File browser */}
              <Box
                bg="bg.panel"
                borderWidth="1px"
                borderColor="border"
                borderRadius="md"
                overflow="hidden"
              >
                <Flex
                  align="center"
                  gap={2}
                  px={4}
                  py={2.5}
                  borderBottomWidth="1px"
                  borderColor="border"
                >
                  <FiFolder />
                  <Text fontSize="sm" fontWeight="semibold">
                    {m.op_row_snapshot_browser()}
                  </Text>
                </Flex>
                <Box p={4}>
                  <SnapshotBrowser
                    key={`${selectedRepoId}-${selectedSnapshot.id}`}
                    repoId={selectedRepoId}
                    snapshotId={selectedSnapshot.id}
                    snapshotOpId={snapshotOpMeta.opId}
                    planId={snapshotOpMeta.planId}
                  />
                </Box>
              </Box>
            </Stack>
          )}
        </Box>
      </Flex>
    </Box>
  );
};
