import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  Box,
  Flex,
  Heading,
  Text,
  EmptyState,
  VStack,
  Center,
  Spinner,
} from "@chakra-ui/react";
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
  LuFileQuestion,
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
}: React.PropsWithoutRef<{
  req: GetOperationsRequest;
  isPlanView?: boolean;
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
        onSelect={handleSelect}
        selectedFlowId={selectedBackupId}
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

// Row heights measured from the live DOM (branch control 32px, leaf with
// subtitle 52px, single-line leaf 32px).
const ROW_HEIGHTS = {
  branch: 32,
  leafSub: 52,
  leafPlain: 32,
} as const;

const CHEVRON_WIDTH = "20px";
const OVERSCAN = 10;
const INITIAL_WINDOW = 60;

interface TreeRowData {
  node: OpTreeNode;
  depth: number;
  isBranch: boolean;
  expanded: boolean;
  height: number;
}

const rowHeight = (node: OpTreeNode, isBranch: boolean): number => {
  if (isBranch) return ROW_HEIGHTS.branch;
  return node.backup?.subtitleComponents?.length
    ? ROW_HEIGHTS.leafSub
    : ROW_HEIGHTS.leafPlain;
};

const flattenTree = (
  nodes: OpTreeNode[],
  expanded: Set<string>,
): TreeRowData[] => {
  const rows: TreeRowData[] = [];
  const walk = (list: OpTreeNode[], depth: number) => {
    for (const node of list) {
      const isBranch = !!node.children?.length;
      const isExpanded = isBranch && expanded.has(node.id);
      rows.push({
        node,
        depth,
        isBranch,
        expanded: isExpanded,
        height: rowHeight(node, isBranch),
      });
      if (isExpanded) walk(node.children!, depth + 1);
    }
  };
  walk(nodes, 0);
  return rows;
};

// offsets[i] = top of row i, offsets[n] = total height.
const buildOffsets = (rows: TreeRowData[]): number[] => {
  const offsets = new Array<number>(rows.length + 1);
  let acc = 0;
  for (let i = 0; i < rows.length; i++) {
    offsets[i] = acc;
    acc += rows[i].height;
  }
  offsets[rows.length] = acc;
  return offsets;
};

const lowerBound = (offsets: number[], target: number): number => {
  let lo = 0;
  let hi = offsets.length;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (offsets[mid] < target) lo = mid + 1;
    else hi = mid;
  }
  return lo;
};

// Node ids embed NUL separators; sanitize for use in DOM ids.
const rowDomId = (id: string) => `vtrow-${id.replaceAll("\0", "/")}`;

// The nearest ancestor that actually scrolls (content taller than viewport);
// overflow-style alone is not enough: a height-unconstrained overflow:auto box
// never scrolls, and the real scroller may be further up (app shell).
const findScrollParent = (el: HTMLElement): HTMLElement | null => {
  let p = el.parentElement;
  while (p) {
    if (p.scrollHeight > p.clientHeight + 1) return p;
    p = p.parentElement;
  }
  return null;
};

const TreeRow = React.memo(
  ({
    node,
    depth,
    isBranch,
    expanded,
    selected,
    tabIndex,
    top,
    height,
    onToggle,
    onSelectLeaf,
  }: {
    node: OpTreeNode;
    depth: number;
    isBranch: boolean;
    expanded: boolean;
    selected: boolean;
    tabIndex: number;
    top: number;
    height: number;
    onToggle: (id: string) => void;
    onSelectLeaf: (node: OpTreeNode) => void;
  }) => (
    <Box
      id={rowDomId(node.id)}
      role="treeitem"
      aria-level={depth + 1}
      aria-selected={selected}
      aria-expanded={isBranch ? expanded : undefined}
      tabIndex={tabIndex}
      data-testid={isBranch ? undefined : "tree-node"}
      onClick={() => (isBranch ? onToggle(node.id) : onSelectLeaf(node))}
      style={{ position: "absolute", top, left: 0, right: 0, height }}
    >
      <Box
        display="flex"
        alignItems="center"
        gap="8px"
        rounded="4px"
        userSelect="none"
        height="100%"
        fontSize="sm"
        paddingInlineStart={`${12 + 24 * depth}px`}
        paddingInlineEnd="12px"
        paddingBlock="6px"
        bg={selected ? "colorPalette.subtle" : undefined}
        color={selected ? "colorPalette.fg" : undefined}
        cursor={isBranch ? "pointer" : undefined}
        _hover={{ bg: selected ? undefined : "bg.muted" }}
        _focusVisible={{
          outlineWidth: "2px",
          outlineStyle: "solid",
          outlineColor: "border.emphasized",
          outlineOffset: "-2px",
        }}
      >
        {isBranch ? (
          <>
            <Box
              transform={expanded ? "rotate(90deg)" : undefined}
              transition="transform 0.2s"
              display="inline-flex"
              alignItems="center"
              justifyContent="center"
              w={CHEVRON_WIDTH}
              flexShrink={0}
            >
              <LuChevronRight size="14px" />
            </Box>
            <Box
              display="inline-flex"
              alignItems="center"
              justifyContent="center"
              w="24px"
              flexShrink={0}
            >
              <LuFolder />
            </Box>
            <Text flex="1">{node.label}</Text>
          </>
        ) : (
          <>
            <Box w={CHEVRON_WIDTH} flexShrink={0} />
            <Box
              display="inline-flex"
              alignItems="center"
              justifyContent="center"
              w="24px"
              flexShrink={0}
            >
              {node.icon ? node.icon : <LuFile />}
            </Box>
            <Box flex="1">
              {node.backup ? (
                <VStack align="start" gap="0">
                  <Text>{node.label}</Text>
                  {node.backup.subtitleComponents &&
                    node.backup.subtitleComponents.length > 0 && (
                      <Text color="fg.muted" fontSize="xs" fontFamily="mono">
                        {node.backup.subtitleComponents.join(", ")}
                      </Text>
                    )}
                </VStack>
              ) : (
                <Text>{node.label}</Text>
              )}
            </Box>
          </>
        )}
      </Box>
    </Box>
  ),

  (a, b) =>
    a.node === b.node &&
    a.depth === b.depth &&
    a.isBranch === b.isBranch &&
    a.expanded === b.expanded &&
    a.selected === b.selected &&
    a.tabIndex === b.tabIndex &&
    a.top === b.top &&
    a.height === b.height,
);

const DisplayOperationTree = React.memo(
  ({
    operations,
    isPlanView,
    onSelect,
    selectedFlowId,
  }: {
    operations: FlowDisplayInfo[];
    isPlanView?: boolean;
    onSelect?: (flow: FlowDisplayInfo | null) => any;
    selectedFlowId: bigint | null;
  }) => {
    const buildTreeData = () => {
      const leafGroupFn = (op: FlowDisplayInfo) => op.flowID.toString(16);
      const leafFn = (groupKey: string, ops: FlowDisplayInfo[]) => {
        const b = ops[0];
        let icon: React.ReactNode | null = <LuFileQuestion />;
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


    const { nodes, initialExpanded } = useMemo(() => {
      const nodes = buildTreeData();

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

      return { nodes, initialExpanded: Array.from(toExpand) };
    }, [operations, isPlanView]);

    const [expandedValue, setExpandedValue] = useState<string[]>(
      initialExpanded,
    );
    // When operations change, merge the fresh initial expansion into the
    // current expanded keys (mirrors the previous effect's union behavior),
    // adjusting state during render so the tree shows the right expansion
    // without an extra commit.
    const [prevOperations, setPrevOperations] = useState(operations);
    const [prevIsPlanView, setPrevIsPlanView] = useState(isPlanView);
    if (prevOperations !== operations || prevIsPlanView !== isPlanView) {
      setPrevOperations(operations);
      setPrevIsPlanView(isPlanView);
      setExpandedValue((prev) =>
        Array.from(new Set([...prev, ...initialExpanded])),
      );
    }

    const selectedLeafId = useMemo(() => {
      if (selectedFlowId === null) return null;
      const findLeafId = (list: OpTreeNode[]): string | null => {
        for (const n of list) {
          if (n.backup && n.backup.flowID === selectedFlowId) return n.id;
          if (n.children) {
            const inner = findLeafId(n.children);
            if (inner) return inner;
          }
        }
        return null;
      };
      return findLeafId(nodes);
    }, [nodes, selectedFlowId]);

    const rows = useMemo(
      () => flattenTree(nodes, new Set(expandedValue)),
      [nodes, expandedValue],
    );
    const offsets = useMemo(() => buildOffsets(rows), [rows]);
    const totalHeight = offsets[rows.length];


    const rowsRef = useRef(rows);
    const offsetsRef = useRef(offsets);
    rowsRef.current = rows;
    offsetsRef.current = offsets;

    const listRef = useRef<HTMLDivElement>(null);
    const [win, setWin] = useState<{ start: number; end: number } | null>(
      null,
    );
    const [focusNodeId, setFocusNodeId] = useState<string | null>(null);

    const computeWindow = useCallback(() => {
      const listEl = listRef.current;
      if (!listEl) return;

      const scrollEl = findScrollParent(listEl);
      const listRect = listEl.getBoundingClientRect();
      let scrollTop: number;
      let listTop: number;
      let viewport: number;
      if (scrollEl) {
        const scrollRect = scrollEl.getBoundingClientRect();
        scrollTop = scrollEl.scrollTop;
        listTop = listRect.top - scrollRect.top + scrollTop;
        viewport = scrollEl.clientHeight;
      } else {
        scrollTop = window.scrollY;
        listTop = listRect.top + scrollTop;
        viewport = window.innerHeight;
      }
      const offs = offsetsRef.current;
      const n = rowsRef.current.length;
      if (n === 0) {
        setWin((prev) => (prev?.start === 0 && prev?.end === 0 ? prev : { start: 0, end: 0 }));
        return;
      }
      const top = scrollTop - listTop;
      const bottom = top + viewport;
      let start: number;
      let end: number;
      if (viewport <= 0 || offs[n] <= viewport) {
        // No usable viewport (or everything fits): render every row. This is
        // also the jsdom path, where layout heights are all zero.
        start = 0;
        end = n;
      } else {
        start = Math.max(0, lowerBound(offs, top) - 1 - OVERSCAN);
        end = Math.min(n, lowerBound(offs, bottom) + OVERSCAN);
      }
      setWin((prev) =>
        prev && prev.start === start && prev.end === end ? prev : { start, end },
      );
    }, []);

    const framePending = useRef(false);
    const requestUpdate = useCallback(() => {
      if (framePending.current) return;
      framePending.current = true;
      requestAnimationFrame(() => {
        framePending.current = false;
        computeWindow();
      });
    }, [computeWindow]);

    useEffect(() => {
      const listEl = listRef.current;
      const scrollEl = listEl ? findScrollParent(listEl) : null;
      computeWindow();
      const targets: EventTarget[] = [window];
      if (scrollEl) targets.push(scrollEl);
      for (const t of targets) {
        t.addEventListener("scroll", requestUpdate, { passive: true });
      }
      window.addEventListener("resize", requestUpdate);
      let ro: ResizeObserver | null = null;
      if (typeof ResizeObserver !== "undefined") {
        ro = new ResizeObserver(requestUpdate);
        if (listEl) ro.observe(listEl);
        if (scrollEl) ro.observe(scrollEl);
      }
      return () => {
        for (const t of targets) {
          t.removeEventListener("scroll", requestUpdate);
        }
        window.removeEventListener("resize", requestUpdate);
        ro?.disconnect();
      };
    }, [computeWindow, requestUpdate]);


    useEffect(() => {
      computeWindow();
    }, [rows, computeWindow]);


    useEffect(() => {
      if (!focusNodeId) return;
      const el = document.getElementById(rowDomId(focusNodeId));
      if (el) {
        el.focus();
        el.scrollIntoView({ block: "nearest" });
      }
    }, [focusNodeId]);

    const toggleNode = useCallback((id: string) => {
      setExpandedValue((prev) =>
        prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id],
      );
    }, []);

    const selectLeaf = useCallback(
      (node: OpTreeNode) => {
        setExpandedValue((prev) => Array.from(new Set([...prev, node.id])));
        onSelect && onSelect(node.backup ?? null);
      },
      [onSelect],
    );

    const handleKeyDown = useCallback(
      (e: React.KeyboardEvent) => {
        const list = rowsRef.current;
        const n = list.length;
        if (n === 0) return;
        // Current row = whatever actually holds DOM focus (click or Tab may
        // land on a row the roving state does not know about yet).
        const activeId = document.activeElement?.id;
        let idx = -1;
        if (activeId) {
          for (let i = 0; i < n; i++) {
            if (rowDomId(list[i].node.id) === activeId) {
              idx = i;
              break;
            }
          }
        }
        if (idx < 0) {
          idx = focusNodeId
            ? Math.max(
                0,
                list.findIndex((r) => r.node.id === focusNodeId),
              )
            : 0;
        }
        const cur = list[idx];
        switch (e.key) {
          case "ArrowDown":
            e.preventDefault();
            setFocusNodeId(list[Math.min(idx + 1, n - 1)].node.id);
            break;
          case "ArrowUp":
            e.preventDefault();
            setFocusNodeId(list[Math.max(idx - 1, 0)].node.id);
            break;
          case "Home":
            e.preventDefault();
            setFocusNodeId(list[0].node.id);
            break;
          case "End":
            e.preventDefault();
            setFocusNodeId(list[n - 1].node.id);
            break;
          case "ArrowRight":
            e.preventDefault();
            if (!cur.isBranch) break;
            if (!cur.expanded) toggleNode(cur.node.id);
            else setFocusNodeId(cur.node.children![0].id);
            break;
          case "ArrowLeft": {
            e.preventDefault();
            if (cur.isBranch && cur.expanded) {
              toggleNode(cur.node.id);
              break;
            }
            const sep = cur.node.id.lastIndexOf("\0");
            if (sep >= 0) setFocusNodeId(cur.node.id.slice(0, sep));
            break;
          }
          case "Enter":
          case " ":
            e.preventDefault();
            if (cur.isBranch) toggleNode(cur.node.id);
            else selectLeaf(cur.node);
            break;
        }
      },
      [focusNodeId, toggleNode, selectLeaf],
    );

    const renderStart = win?.start ?? 0;
    const renderEnd = win?.end ?? Math.min(rows.length, INITIAL_WINDOW);
    const selectedSet = useMemo(
      () => new Set(selectedLeafId ? [selectedLeafId] : []),
      [selectedLeafId],
    );

    return (
      <Box
        ref={listRef}
        role="tree"
        aria-label={m.operation_tree_view_root()}
        onKeyDown={handleKeyDown}
        style={{ position: "relative", height: totalHeight }}
      >
        {rows.slice(renderStart, renderEnd).map((row, i) => {
          const idx = renderStart + i;
          return (
            <TreeRow
              key={row.node.id}
              node={row.node}
              depth={row.depth}
              isBranch={row.isBranch}
              expanded={row.expanded}
              selected={selectedSet.has(row.node.id)}
              tabIndex={
                focusNodeId
                  ? row.node.id === focusNodeId
                    ? 0
                    : -1
                  : idx === renderStart
                    ? 0
                    : -1
              }
              top={offsets[idx]}
              height={row.height}
              onToggle={toggleNode}
              onSelectLeaf={selectLeaf}
            />
          );
        })}
      </Box>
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
