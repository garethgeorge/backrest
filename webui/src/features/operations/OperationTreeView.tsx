import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  Box,
  Flex,
  Heading,
  Text,
  createTreeCollection,
  EmptyState,
  VStack,
  Center,
  Spinner,
} from "@chakra-ui/react";
import {
  TreeViewRoot,
  TreeViewTree,
  TreeViewNode,
  TreeViewItem,
  TreeViewBranchControl,
  TreeViewBranchText,
  TreeViewItemText,
  TreeViewBranchTrigger,
} from "../../components/ui/tree-view";
import {
  DialogRoot,
  DialogContent,
  DialogBody,
  DialogCloseTrigger,
} from "../../components/ui/dialog";
import {
  Splitter,
  SplitterPanel,
  SplitterResizeTrigger,
} from "../../components/ui/splitter";
import { groupBy } from "../../lib/util";
import {
  formatDate,
  formatMonth,
  formatTime,
  localISOTime,
  normalizeSnapshotId,
} from "../../lib/formatting";
import { FiAlertCircle } from "react-icons/fi";
import {
  LuInfo,
  LuFolder,
  LuFile,
  LuChevronRight,
} from "react-icons/lu";
import { Operation, OperationStatus } from "../../../gen/ts/v1/operations_pb";
import { alerts, formatErrorAlert } from "../../components/common/Alerts";
import { OperationListView } from "./OperationListView";
import {
  ClearHistoryRequestSchema,
  ForgetRequestSchema,
  GetOperationsRequestSchema,
  type GetOperationsRequest,
} from "../../../gen/ts/v1/service_pb";
import { isMobile } from "../../lib/browserUtil";
import { backrestService } from "../../api/client";
import { ConfirmButton } from "../../components/common/SpinButton";
import { OplogState, syncStateFromRequest } from "../../api/logState";
import {
  FlowDisplayInfo,
  displayInfoForFlow,
  displayTypeToString,
  getSnapshotIDForOp,
  nameForStatus,
} from "../../api/flowDisplayAggregator";
import {
  pillToneForOpStatus,
  StatusPill,
} from "../../components/common/StatusPill";
import { OperationIcon } from "./OperationIcon";
import { shouldHideOperation } from "../../api/oplog";
import { StickyPanel } from "../../components/common/StickyPanel";
import { create, toJsonString } from "@bufbuild/protobuf";
import { useConfig } from "../../app/provider";

import * as m from "../../paraglide/messages";
interface OpTreeNode {
  id: string;
  label: string;
  children?: OpTreeNode[];
  backup?: FlowDisplayInfo;
  icon?: React.ReactNode;
}

const TREE_SPLITTER_PANELS = [
  { id: "tree", minSize: 20, maxSize: 70 },
  { id: "view", minSize: 30 },
];

export const OperationTreeView = ({
  req,
  isPlanView,
  selectedFlowId,
  selectPending,
}: React.PropsWithoutRef<{
  req: GetOperationsRequest;
  isPlanView?: boolean;
  selectedFlowId?: string;
  selectPending?: boolean;
}>) => {
  const config = useConfig()[0];
  const setScreenWidth = useState(window.innerWidth)[1];
  const [backups, setBackups] = useState<FlowDisplayInfo[]>([]);
  const [selectedBackupId, setSelectedBackupId] = useState<bigint | null>(null);
  const [loading, setLoading] = useState(true);
  const [forgettingSnapshotIds, setForgettingSnapshotIds] = useState<
    Set<string>
  >(() => new Set());
  const [panelSizes, setPanelSizes] = useState<number[]>([42, 58]);
  const handleSplitterResize = useCallback(
    (details: { size: number[] }) => {
      setPanelSizes(details.size);
    },
    [],
  );

  // track the screen width so we can switch between mobile and desktop layouts.
  useEffect(() => {
    const handleResize = () => {
      setScreenWidth(window.innerWidth);
    };
    window.addEventListener("resize", handleResize);
    return () => {
      window.removeEventListener("resize", handleResize);
    };
  }, []);

  // track backups for this operation tree view.
  useEffect(() => {
    setSelectedBackupId(null);

    const logState = new OplogState((op) => !shouldHideOperation(op));

    const backupInfoByFlowID = new Map<bigint, FlowDisplayInfo>();
    logState.subscribe((ids, flowIDs) => {
      for (const flowID of flowIDs) {
        const ops = logState.getByFlowID(flowID);
        if (
          !ops ||
          ops.length === 0 ||
          ops.every((o) => o.op.case === "operationRunHook")
        ) {
          // sometimes hook operations become awkwardly orphaned. These are ignored.
          backupInfoByFlowID.delete(flowID);
          continue;
        }

        backupInfoByFlowID.set(flowID, displayInfoForFlow(ops));
      }

      setBackups([...backupInfoByFlowID.values()].filter((b) => !b.hidden));
      setLoading(false);
    });

    return syncStateFromRequest(
      logState,
      req,
      (err) => {
        alerts.error(
          formatErrorAlert(
            err,
            m.operation_tree_view_api_error_message({ message: "" }),
          ),
        );
      },
      () => {
        setLoading(false);
      },
    );
  }, [toJsonString(GetOperationsRequestSchema, req)]);

  // Stable identity per backups update, so React.memo(DisplayOperationTree)
  // works and an unrelated re-render never rebuilds/remounts the tree.
  // (Hooks must precede the early returns below.)
  const backupsByInstance = useMemo(
    () =>
      groupBy(backups, (b) => {
        return b.instanceID;
      }),
    [backups],
  );

  // Stable select handler (setState is state-stable, no stale closure).
  const handleSelect = useCallback((flow: FlowDisplayInfo | null) => {
    if (flow) {
      setSelectedBackupId(flow.flowID);
    }
  }, []);

  const handleForgetSnapshot = useCallback(
    async (backup: FlowDisplayInfo, targetSnapshotId: string) => {
      setForgettingSnapshotIds((prev) => {
        const next = new Set(prev);
        next.add(targetSnapshotId);
        return next;
      });
      try {
        await backrestService.forget(
          create(ForgetRequestSchema, {
            planId: backup.planID!,
            repoId: backup.repoID!,
            snapshotId: targetSnapshotId,
          }),
        );
        alerts.success(m.operation_tree_view_snapshot_forget_scheduled());
      } catch (e: any) {
        alerts.error(
          formatErrorAlert(
            e,
            m.operation_tree_view_failed_to_forget_snapshot_e({ e: "" }),
          ),
        );
      } finally {
        setForgettingSnapshotIds((prev) => {
          if (!prev.has(targetSnapshotId)) return prev;
          const next = new Set(prev);
          next.delete(targetSnapshotId);
          return next;
        });
      }
    },
    [],
  );

  if (loading && backups.length === 0) {
    return (
      <Center height="100%">
        <Spinner size="lg" />
      </Center>
    );
  }

  if (backups.length === 0) {
    return (
      <EmptyState.Root>
        <EmptyState.Content>
          <EmptyState.Indicator>
            <LuInfo />
          </EmptyState.Indicator>
          <VStack textAlign="center">
            <EmptyState.Title>{m.operation_tree_view_no_operations_found()}</EmptyState.Title>
            <EmptyState.Description>
              {m.operation_tree_view_there_are_no_operations_to_display()}
            </EmptyState.Description>
          </VStack>
        </EmptyState.Content>
      </EmptyState.Root>
    );
  }

  const useMobileLayout = isMobile();

  let primaryTree: React.ReactNode | null = null;
  const allTrees: React.ReactNode[] = [];

  for (const instance of Object.keys(backupsByInstance)) {
    const instanceBackups = backupsByInstance[instance];
    const instTree = (
      <DisplayOperationTree
        operations={instanceBackups}
        isPlanView={isPlanView}
        initialSelectedFlowId={selectedFlowId}
        selectPending={selectPending}
        onSelect={handleSelect}
      />
    );

    if (instance === config?.instance) {
      primaryTree = instTree;
    } else {
      allTrees.push(
        <Box key={instance} marginTop="4">
          <Heading size="md" marginBottom="2">
            {instance}
          </Heading>
          {instTree}
        </Box>,
      );
    }
  }

  if (primaryTree) {
    allTrees.unshift(
      <Box key={config?.instance ?? "local"} marginTop="4">
        {allTrees.length > 0 ? (
          <Heading size="md" marginBottom="2">
            {config?.instance}
          </Heading>
        ) : null}
        {primaryTree}
      </Box>,
    );
  }

  const selectedBackup =
    selectedBackupId !== null
      ? backups.find((b) => b.flowID === selectedBackupId)
      : undefined;

  if (useMobileLayout) {
    return (
      <>
        <DialogRoot
          open={!!selectedBackup}
          onOpenChange={(e: { open: boolean }) => {
            if (!e.open) setSelectedBackupId(null);
          }}
          size="lg"
        >
          <DialogContent>
            <DialogCloseTrigger />
            <DialogBody>
              <BackupView
                key={selectedBackup ? selectedBackup.flowID.toString() : "empty"}
                backup={selectedBackup}
                forgettingSnapshotIds={forgettingSnapshotIds}
                onForgetSnapshot={handleForgetSnapshot}
              />
            </DialogBody>
          </DialogContent>
        </DialogRoot>

        {allTrees}
      </>
    );
  }

  return (
    <Flex direction="column" gap="4" height="100%">
      <Splitter
        panels={TREE_SPLITTER_PANELS}
        size={panelSizes}
        onResize={handleSplitterResize}
      >
        <SplitterPanel id="tree" pr={3}>
          <Box overflowY="auto" height="100%">
            {allTrees}
          </Box>
        </SplitterPanel>
        <SplitterResizeTrigger id="tree:view" />
        <SplitterPanel id="view">
          <Box paddingLeft="2" height="100%" overflow="hidden">
            <StickyPanel>
              {selectedBackupId !== null ? (
                <BackupView
                  key={
                    selectedBackup ? selectedBackup.flowID.toString() : "empty"
                  }
                  backup={selectedBackup}
                  forgettingSnapshotIds={forgettingSnapshotIds}
                  onForgetSnapshot={handleForgetSnapshot}
                />
              ) : null}
            </StickyPanel>
          </Box>
        </SplitterPanel>
      </Splitter>
    </Flex>
  );
};

const DisplayOperationTree = React.memo(
  ({
    operations,
    isPlanView,
    onSelect,
    initialSelectedFlowId,
    selectPending,
  }: {
    operations: FlowDisplayInfo[];
    isPlanView?: boolean;
    onSelect?: (flow: FlowDisplayInfo | null) => any;
    initialSelectedFlowId?: string;
    selectPending?: boolean;
  }) => {
    const buildTreeData = () => {
      const leafGroupFn = (op: FlowDisplayInfo) => op.flowID.toString(16);
      const leafFn = (groupKey: string, ops: FlowDisplayInfo[]) => {
        const b = ops[0];
        let icon: React.ReactNode;
        if (
          b.status === OperationStatus.STATUS_ERROR ||
          b.status === OperationStatus.STATUS_WARNING
        ) {
          icon = (
            <Box
              as="span"
              display="inline-flex"
              alignItems="center"
              color={
                b.status === OperationStatus.STATUS_ERROR
                  ? "fg.error"
                  : "fg.warning"
              }
            >
              <FiAlertCircle />
            </Box>
          );
        } else {
          icon = <OperationIcon status={b.status} type={b.type} />;
        }

        return {
          id: groupKey,
          label: `${displayTypeToString(b.type)} ${formatTime(b.displayTime)}`,
          backup: b,
          icon,
        };
      };
      const compareByTimeDesc = (
        op1: FlowDisplayInfo,
        op2: FlowDisplayInfo,
      ): number => {
        if (op1.displayTime !== op2.displayTime) {
          return op2.displayTime - op1.displayTime;
        }
        if (op1.flowID === op2.flowID) return 0;
        return op1.flowID < op2.flowID ? 1 : -1;
      };
      const compareByPlanAsc = (
        op1: FlowDisplayInfo,
        op2: FlowDisplayInfo,
      ): number => {
        if (op1.planID === op2.planID) return 0;
        return op1.planID < op2.planID ? -1 : 1;
      };

      const buildLevel = (
        ops: FlowDisplayInfo[],
        levels: any[],
        prefix: string,
      ): OpTreeNode[] => {
        if (levels.length === 0) {
          const groups = groupBy(ops, leafGroupFn);
          const sortedKeys = Object.keys(groups).sort((a, b) =>
            compareByTimeDesc(groups[a][0], groups[b][0]),
          );
          return sortedKeys.map((key) =>
            leafFn(prefix + "\0" + key, groups[key]),
          );
        }

        const currentLevel = levels[0];
        const nextLevels = levels.slice(1);
        const groups = groupBy(ops, currentLevel.groupingFn);
        const sortedKeys = Object.keys(groups).sort((a, b) =>
          currentLevel.compareFn(groups[a][0], groups[b][0]),
        );

        return sortedKeys.map((key) => {
          const groupOps = groups[key];
          const groupKey = prefix + "\0" + key;
          const exemplar = groupOps[0];
          const children = buildLevel(groupOps, nextLevels, groupKey);
          return {
            id: groupKey,
            label:
              currentLevel.titleFn(exemplar) +
              (groupOps.length > 1 ? ` (${groupOps.length})` : ""),
            children,
          };
        });
      };

      const planLayer = {
        groupingFn: (op: FlowDisplayInfo) => op.planID,
        titleFn: (exemplar: FlowDisplayInfo) => exemplar.planID,
        compareFn: compareByPlanAsc,
      };

      const monthLayer = {
        groupingFn: (op: FlowDisplayInfo) =>
          localISOTime(op.displayTime).slice(0, 7),
        titleFn: (exemplar: FlowDisplayInfo) =>
          formatMonth(exemplar.displayTime),
        compareFn: compareByTimeDesc,
      };

      const dayLayer = {
        groupingFn: (op: FlowDisplayInfo) =>
          localISOTime(op.displayTime).slice(0, 10),
        titleFn: (exemplar: FlowDisplayInfo) =>
          formatDate(exemplar.displayTime),
        compareFn: compareByTimeDesc,
      };

      const spec = isPlanView
        ? { levels: [monthLayer, dayLayer] }
        : { levels: [planLayer, monthLayer, dayLayer] };
      return buildLevel(operations, spec.levels, "");
    };

    // Build the tree collection in a memo keyed on operations identity, not
    // in an effect: the previous effect rebuilt the whole Chakra collection
    // (remounting every tree node) whenever operations identity changed,
    // which happened on every unrelated re-render.
    const { collection, initialExpanded } = useMemo(() => {
      const nodes = buildTreeData();
      const collection = createTreeCollection<OpTreeNode>({
        nodeToValue: (node: OpTreeNode) => node.id,
        nodeToString: (node: OpTreeNode) => node.label,
        rootNode: {
          id: "ROOT",
          label: m.operation_tree_view_root(),
          children: nodes,
        },
      });

      // Identify the 5 most recent operations
      const CACHE_SIZE = 5;
      const sortedOps = [...operations].sort((a, b) => {
        if (a.displayTime !== b.displayTime) {
          return b.displayTime - a.displayTime;
        }
        if (a.flowID === b.flowID) return 0;
        return a.flowID < b.flowID ? 1 : -1;
      });
      const recentFlowIds = new Set(
        sortedOps.slice(0, CACHE_SIZE).map((op) => op.flowID.toString()),
      );

      // Calculate initial expansion.
      const toExpand = new Set<string>();

      const expandRecent = (node: OpTreeNode): boolean => {
        let hasRecent = false;
        if (node.children) {
          for (const child of node.children) {
            if (expandRecent(child)) {
              hasRecent = true;
            }
          }
        }
        if (node.backup && recentFlowIds.has(node.backup.flowID.toString())) {
          hasRecent = true;
        }

        if (hasRecent) {
          toExpand.add(node.id);
        }
        return hasRecent;
      };

      const expandFirst = (node: OpTreeNode) => {
        toExpand.add(node.id);
        if (node.children && node.children.length > 0) {
          expandFirst(node.children[0]);
        }
      };

      if (nodes.length > 0) {
        nodes.forEach((n) => expandRecent(n));
        expandFirst(nodes[0]);
      }

      return { collection, initialExpanded: Array.from(toExpand) };
    }, [operations, isPlanView]);

    const [expandedValue, setExpandedValue] = useState<string[]>(
      initialExpanded,
    );
    const [seenAutoExpanded, setSeenAutoExpanded] = useState<Set<string>>(
      () => new Set(initialExpanded),
    );
    // When operations change, only auto-expand newly seen initial branches so
    // branches explicitly collapsed by the user stay collapsed across updates.
    const [prevOperations, setPrevOperations] = useState(operations);
    const [prevIsPlanView, setPrevIsPlanView] = useState(isPlanView);
    if (prevOperations !== operations || prevIsPlanView !== isPlanView) {
      setPrevOperations(operations);
      setPrevIsPlanView(isPlanView);
      const newlyExpanded = initialExpanded.filter(
        (id) => !seenAutoExpanded.has(id),
      );
      if (newlyExpanded.length > 0) {
        setSeenAutoExpanded((prev) => new Set([...prev, ...newlyExpanded]));
        setExpandedValue((prev) =>
          Array.from(new Set([...prev, ...newlyExpanded])),
        );
      }
    }
    const [selectedValue, setSelectedValue] = useState<string[]>([]);

    const onSelectRef = useRef(onSelect);
    useEffect(() => {
      onSelectRef.current = onSelect;
    });
    const lastAppliedSelection = useRef<string | undefined>(undefined);

    useEffect(() => {
      const selectionKey =
        initialSelectedFlowId ?? (selectPending ? "PENDING" : undefined);
      if (!selectionKey) return;
      // Only apply an initial selection once. The collection is rebuilt as
      // new operation data arrives, but we don't want to reset the user's
      // manual selection each time.
      if (lastAppliedSelection.current === selectionKey) {
        return;
      }

      const matches = (n: OpTreeNode): boolean => {
        if (initialSelectedFlowId) {
          return n.backup?.flowID.toString() === initialSelectedFlowId;
        }
        if (selectPending) {
          return n.backup?.status === OperationStatus.STATUS_PENDING;
        }
        return false;
      };

      const find = (
        nodes: OpTreeNode[],
        path: string[],
      ): { node: OpTreeNode; path: string[] } | undefined => {
        for (const n of nodes) {
          if (matches(n)) {
            return { node: n, path };
          }
          if (n.children) {
            const found = find(n.children, [...path, n.id]);
            if (found) return found;
          }
        }
      };

      const result = find(collection.rootNode.children ?? [], []);
      if (!result) return;

      const { node, path } = result;
      setSelectedValue([node.id]);
      setExpandedValue((prev) =>
        Array.from(new Set([...prev, ...path, node.id])),
      );
      onSelectRef.current?.(node.backup!);
      lastAppliedSelection.current = selectionKey;
    }, [initialSelectedFlowId, selectPending, collection]);

    const renderNode = useCallback(
      ({ node, nodeState }: { node: OpTreeNode; nodeState: any }) =>
        nodeState.isBranch ? (
          <TreeViewBranchControl cursor="pointer">
            <Box
              transform={nodeState.expanded ? "rotate(90deg)" : undefined}
              transition="transform 0.2s"
              display="inline-flex"
              alignItems="center"
              justifyContent="center"
              w="20px"
              flexShrink={0}
            >
              <LuChevronRight size="14px" />
            </Box>
            <TreeViewBranchTrigger>
              <Box
                display="inline-flex"
                alignItems="center"
                justifyContent="center"
                w="24px"
                flexShrink={0}
              >
                <LuFolder />
              </Box>
            </TreeViewBranchTrigger>
            <TreeViewBranchText>{node.label}</TreeViewBranchText>
          </TreeViewBranchControl>
        ) : (
          <TreeViewItem data-testid="tree-node">
            {/* Spacer to match chevron width */}
            <Box w="20px" flexShrink={0} />
            <Box
              display="inline-flex"
              alignItems="center"
              justifyContent="center"
              w="24px"
              flexShrink={0}
            >
              {node.icon ? node.icon : <LuFile />}
            </Box>
            <TreeViewItemText>
              {node.backup ? (
                <VStack align="start" gap="0">
                  <Text>
                    {displayTypeToString(node.backup.type)}{" "}
                    {formatTime(node.backup.displayTime)}
                  </Text>
                  {node.backup.subtitleComponents &&
                    node.backup.subtitleComponents.length > 0 && (
                      <Text color="fg.muted" fontSize="xs" fontFamily="mono">
                        {node.backup.subtitleComponents.join(", ")}
                      </Text>
                    )}
                </VStack>
              ) : (
                node.label
              )}
            </TreeViewItemText>
          </TreeViewItem>
        ),
      [],
    );

    return (
      <TreeViewRoot
        collection={collection}
        expandedValue={expandedValue}
        onExpandedChange={(details) => setExpandedValue(details.expandedValue)}
        selectedValue={selectedValue}
        onSelectionChange={(details: any) => {
          const values = details?.selectedValue ?? [];
          setSelectedValue(values);

          if (!details.selectedNodes || details.selectedNodes.length === 0)
            return;
          if (details.selectedNodes[0].backup) {
            onSelect && onSelect(details.selectedNodes[0].backup);
          }
        }}
      >
        <TreeViewTree>
          <TreeViewNode<OpTreeNode> render={renderNode} />
        </TreeViewTree>
      </TreeViewRoot>
    );
  },
);

const opSortRank = (op: Operation): number => {
  switch (op.op.case) {
    case "operationIndexSnapshot":
      return 0;
    case "operationBackup":
      return 1;
    case "operationRestore":
    case "operationPrune":
    case "operationCheck":
    case "operationUnlock":
    case "operationInitialize":
    case "operationStats":
    case "operationRunCommand":
      return 2;
    case "operationForget":
      return 4;
    default:
      return 3;
  }
};

const BackupView = ({
  backup,
  forgettingSnapshotIds,
  onForgetSnapshot,
}: {
  backup?: FlowDisplayInfo;
  forgettingSnapshotIds: Set<string>;
  onForgetSnapshot: (
    backup: FlowDisplayInfo,
    targetSnapshotId: string,
  ) => Promise<void>;
}) => {
  if (!backup) {
    return (
      <EmptyState.Root>
        <EmptyState.Title>{m.operation_tree_view_backup_not_found()}</EmptyState.Title>
      </EmptyState.Root>
    );
  } else {
    const snapshotInFlow = backup.operations.find(
      (op) => op.op.case === "operationIndexSnapshot",
    );
    const snapshotId = snapshotInFlow ? getSnapshotIDForOp(snapshotInFlow) : "";
    const targetSnapshotId = backup.snapshotID || snapshotId;
    const isForgetting =
      targetSnapshotId !== "" && forgettingSnapshotIds.has(targetSnapshotId);

    const deleteButton =
      snapshotInFlow && snapshotId ? (
        <ConfirmButton
          key={targetSnapshotId || backup.flowID.toString()}
          variant="ghost"
          confirmTitle={m.operation_tree_view_confirm_forget()}
          confirmTimeout={2000}
          onClickAsync={() => onForgetSnapshot(backup, targetSnapshotId)}
          disabled={isForgetting}
          aria-busy={isForgetting || undefined}
          colorPalette="red"
          data-testid="forget-snapshot"
        >
          {isForgetting ? (
            <>
              <Spinner size="xs" />
              {m.operation_tree_view_forget_destructive()}
            </>
          ) : (
            m.operation_tree_view_forget_destructive()
          )}
        </ConfirmButton>
      ) : (
        <ConfirmButton
          key={`clear-${backup.flowID.toString()}`}
          variant="ghost"
          confirmTitle={m.operation_tree_view_confirm_clear()}
          onClickAsync={async () => {
            try {
              await backrestService.clearHistory(
                create(ClearHistoryRequestSchema, {
                  selector: {
                    flowId: backup.flowID,
                  },
                }),
              );
            } catch (e: any) {
              alerts.error(formatErrorAlert(e, m.plan_error_clear_history()));
            }
          }}
        >
          {m.operation_tree_view_delete_event()}
        </ConfirmButton>
      );

    const orderedOps = [...backup.operations].sort((a, b) => {
      const rankDiff = opSortRank(a) - opSortRank(b);
      if (rankDiff !== 0) return rankDiff;
      return Number(a.id - b.id);
    });

    return (
      <Box width="100%">
        <Flex
          align="center"
          justify="space-between"
          gap={3}
          pb={3}
          mb={3}
          borderBottomWidth="1px"
          borderColor="border"
          wrap="wrap"
        >
          <Flex align="center" gap={2} wrap="wrap">
            <Heading size="md">{formatTime(backup.displayTime)}</Heading>
            <StatusPill tone={pillToneForOpStatus(backup.status)}>
              {nameForStatus(backup.status)}
            </StatusPill>
            {targetSnapshotId && (
              <StatusPill tone="mono">
                {normalizeSnapshotId(targetSnapshotId)}
              </StatusPill>
            )}
          </Flex>
          {backup.status !== OperationStatus.STATUS_PENDING &&
          backup.status !== OperationStatus.STATUS_INPROGRESS
            ? deleteButton
            : null}
        </Flex>
        <OperationListView
          key={backup.flowID}
          useOperations={orderedOps}
          inFlowContext={true}
          preserveOrder={true}
        />
      </Box>
    );
  }
};
