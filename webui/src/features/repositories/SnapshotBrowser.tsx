import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  ListSnapshotFilesRequestSchema,
  LsEntry,
  LsEntrySchema,
  RestoreSnapshotRequestSchema,
} from "../../../gen/ts/v1/service_pb";
import {
  FiAlertTriangle,
  FiBox,
  FiChevronRight,
  FiFile,
  FiFolder,
  FiHardDrive,
  FiDownload,
  FiInfo,
  FiRefreshCw,
  FiMoreHorizontal,
} from "react-icons/fi";
import { useShowModal } from "../../components/common/ModalManager";
import {
  formatBytes,
  formatRestoreTargetPath,
} from "../../lib/formatting";
import { URIAutocomplete } from "../../components/common/URIAutocomplete";
import { Checkbox } from "../../components/ui/checkbox";
import { backrestService, backrestUIService } from "../../api/client";
import { ConfirmButton } from "../../components/common/SpinButton";
import { SegmentedControl } from "../../components/common/SegmentedControl";
import { StatusPill } from "../../components/common/StatusPill";
import { useConfig } from "../../app/provider";
import { isWindows } from "../../state/buildcfg";
import { create, toJsonString } from "@bufbuild/protobuf";
import {
  createTreeCollection,
  Flex,
  Box,
  Code,
  Text,
  Button,
  Stack,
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
} from "../../components/ui/tree-view";
import {
  MenuRoot,
  MenuTrigger,
  MenuContent,
  MenuItem,
  MenuItemText,
} from "../../components/ui/menu";
import { Tooltip } from "../../components/ui/tooltip";
import { FormModal } from "../../components/common/FormModal";
import { Field } from "../../components/ui/field";
import { alerts } from "../../components/common/Alerts";
import { useDockerContainers } from "../containers/useDockerContainers";
import {
  buildDockerSnapshotTreeModel,
  type SnapshotContainerGroup,
  type SnapshotSkippedMount,
} from "./snapshotContainerTree";

import * as m from "../../paraglide/messages";
const SnapshotBrowserContext = React.createContext<{
  snapshotId: string;
  planId?: string;
  repoId: string;
  showModal: (modal: React.ReactNode) => void;
} | null>(null);

type SnapshotNodeKind =
  | "container"
  | "mount"
  | "other-paths"
  | "skipped-mount"
  | "empty-notice"
  | "entry";

interface SnapshotNode {
  key: string;
  kind: SnapshotNodeKind;
  snapshotPath?: string;
  title: React.ReactNode;
  children?: SnapshotNode[];
  isLeaf?: boolean;
  entry?: LsEntry;
}

const normalizePathKey = (rawPath: string): string => {
  const trimmed = rawPath.trim();
  if (!trimmed || trimmed === "/") return "/";
  return trimmed.replace(/\/+$/, "") || "/";
};

const containerStateTone = (state: string | undefined) => {
  if (!state) return "warn";
  if (state === "running") return "ok";
  return "neutral";
};

const ContainerGroupTitle = ({ group }: { group: SnapshotContainerGroup }) => {
  const stateLabel = group.state || m.containers_state_missing();
  return (
    <Flex align="center" gap={2} wrap="wrap" minW={0}>
      <Text fontWeight="semibold" fontSize="sm">
        {group.containerName}
      </Text>
      <StatusPill size="xs" tone={containerStateTone(group.state)}>
        {stateLabel}
      </StatusPill>
      {group.composeProject && (
        <StatusPill size="xs" tone="mono">
          {m.containers_banner_project()}: {group.composeProject}
          {group.composeService ? `/${group.composeService}` : ""}
        </StatusPill>
      )}
      {group.mounts.length === 0 && (
        <StatusPill size="xs" tone="warn">
          {m.snapshot_browser_not_in_snapshot()}
        </StatusPill>
      )}
    </Flex>
  );
};

const SkippedMountTitle = ({
  mount,
  containerName,
}: {
  mount: SnapshotSkippedMount;
  containerName: string;
}) => (
  <Flex
    align="center"
    gap={2}
    wrap="wrap"
    minW={0}
    data-testid={`snapshot-skipped-mount-${containerName}-${mount.destination}`}
  >
    <Code fontSize="xs" flexShrink={0}>
      {mount.destination}
    </Code>
    {mount.volumeName && (
      <StatusPill size="xs" tone="mono">
        {mount.volumeName}
      </StatusPill>
    )}
    <Tooltip
      content={mount.mountHint || m.containers_access_needs_mount_tooltip()}
    >
      <span>
        <StatusPill size="xs" tone="warn">
          {m.snapshot_browser_mount_not_backed_up()}
        </StatusPill>
      </span>
    </Tooltip>
    <Text fontSize="xs" color="fg.muted" minW={0} truncate>
      {mount.mountHint || mount.source}
    </Text>
  </Flex>
);

export const SnapshotBrowser = ({
  repoId,
  planId,
  snapshotId,
  snapshotOpId,
  snapshotPaths,
}: React.PropsWithoutRef<{
  snapshotId: string;
  snapshotOpId?: bigint;
  repoId: string;
  planId?: string;
  snapshotPaths?: string[];
}>) => {
  const showModal = useShowModal();
  const [config] = useConfig();
  const plan = useMemo(
    () => config?.plans.find((p) => p.id === planId),
    [config, planId],
  );
  const dockerTargets = plan?.docker?.containers ?? [];
  const isDockerPlan = dockerTargets.length > 0;
  const canBrowseByContainer =
    isDockerPlan && (snapshotPaths?.length ?? 0) > 0;
  const { containers } = useDockerContainers(isDockerPlan);

  const [userViewMode, setUserViewMode] = useState<
    "containers" | "filesystem" | null
  >(null);
  const effectiveViewMode: "containers" | "filesystem" = canBrowseByContainer
    ? (userViewMode ?? "containers")
    : "filesystem";

  const [loadedEntriesByPath, setLoadedEntriesByPath] = useState<
    Record<string, LsEntry[]>
  >({});
  const [loadedSelfEntryByPath, setLoadedSelfEntryByPath] = useState<
    Record<string, LsEntry>
  >({});
  const [loadingPaths, setLoadingPaths] = useState<Set<string>>(
    () => new Set(),
  );
  const [expandedKeys, setExpandedKeys] = useState<Set<string>>(
    () => new Set(),
  );

  const requestEpochRef = useRef(0);
  const inFlightPathsRef = useRef<Set<string>>(new Set());
  const autoExpandedKeysRef = useRef<Set<string>>(new Set());

  useEffect(() => {
    requestEpochRef.current += 1;
    inFlightPathsRef.current.clear();
    autoExpandedKeysRef.current.clear();
    setLoadedEntriesByPath({});
    setLoadedSelfEntryByPath({});
    setLoadingPaths(new Set());
    setExpandedKeys(new Set());
  }, [repoId, snapshotId]);

  const loadPath = useCallback(
    async (snapshotPath: string) => {
      const normKey = normalizePathKey(snapshotPath);
      if (inFlightPathsRef.current.has(normKey)) {
        return;
      }

      const epoch = requestEpochRef.current;
      const reqPath = normKey === "/" ? "/" : `${normKey}/`;
      inFlightPathsRef.current.add(normKey);
      setLoadingPaths((prev) => {
        const next = new Set(prev);
        next.add(normKey);
        return next;
      });

      try {
        const resp = await backrestService.listSnapshotFiles(
          create(ListSnapshotFilesRequestSchema, {
            path: reqPath,
            repoId,
            snapshotId,
          }),
        );
        if (epoch !== requestEpochRef.current) {
          return;
        }

        const baseNorm = normalizePathKey(resp.path || reqPath);
        const entries = resp.entries ?? [];
        const selfEntry = entries.find(
          (entry) => normalizePathKey(entry.path ?? "") === normKey,
        );
        // Filter out the queried path itself (plus any short self-references) to avoid recursion.
        const children = entries.filter((entry) => {
          const entryPath = entry.path ?? "";
          const entryNorm = normalizePathKey(entryPath);
          if (baseNorm === "/") {
            return entryNorm !== "/" && entryPath.length > 1;
          }
          return entryNorm !== baseNorm && entryPath.length > baseNorm.length;
        });

        const storedChildren =
          children.length === 0 && selfEntry?.type === "file"
            ? [selfEntry]
            : children;

        setLoadedEntriesByPath((prev) => ({
          ...prev,
          [normKey]: storedChildren,
        }));
        if (selfEntry) {
          setLoadedSelfEntryByPath((prev) => ({
            ...prev,
            [normKey]: selfEntry,
          }));
        }
      } catch (e: any) {
        if (epoch === requestEpochRef.current) {
          alerts.error(
            m.snapshot_browser_failed_to_load_snapshot_files_message({
              message: e.message,
            }),
          );
        }
      } finally {
        inFlightPathsRef.current.delete(normKey);
        if (epoch === requestEpochRef.current) {
          setLoadingPaths((prev) => {
            const next = new Set(prev);
            next.delete(normKey);
            return next;
          });
        }
      }
    },
    [repoId, snapshotId],
  );

  const dockerModel = useMemo(() => {
    if (!canBrowseByContainer) {
      return null;
    }
    return buildDockerSnapshotTreeModel({
      targets: dockerTargets,
      containers,
      snapshotPaths: snapshotPaths ?? [],
    });
  }, [canBrowseByContainer, dockerTargets, containers, snapshotPaths]);

  useEffect(() => {
    if (effectiveViewMode === "filesystem") {
      if (!autoExpandedKeysRef.current.has("fs:/")) {
        autoExpandedKeysRef.current.add("fs:/");
        setExpandedKeys((prev) => {
          if (prev.has("/")) return prev;
          const next = new Set(prev);
          next.add("/");
          return next;
        });
      }
      if (!Object.prototype.hasOwnProperty.call(loadedEntriesByPath, "/")) {
        void loadPath("/");
      }
      return;
    }

    if (!dockerModel) return;
    const keysToExpand: string[] = [];
    for (const g of dockerModel.groups) {
      const k = `container:${g.containerName}`;
      if (!autoExpandedKeysRef.current.has(k)) {
        autoExpandedKeysRef.current.add(k);
        keysToExpand.push(k);
      }
    }
    if (
      dockerModel.otherPaths.length > 0 &&
      !autoExpandedKeysRef.current.has("other-paths")
    ) {
      autoExpandedKeysRef.current.add("other-paths");
      keysToExpand.push("other-paths");
    }
    if (keysToExpand.length > 0) {
      setExpandedKeys((prev) => {
        const next = new Set(prev);
        for (const k of keysToExpand) {
          next.add(k);
        }
        return next;
      });
    }
  }, [effectiveViewMode, dockerModel, loadedEntriesByPath, loadPath]);

  const treeData = useMemo((): SnapshotNode[] => {
    const buildChildNodes = (
      parentKey: string,
      snapshotPath: string,
      prefixKeys: boolean,
    ): SnapshotNode[] => {
      const entries = loadedEntriesByPath[normalizePathKey(snapshotPath)] ?? [];
      return entries.map((entry) => {
        const entryPath = entry.path!;
        const nodeKey = prefixKeys ? `${parentKey}::${entryPath}` : entryPath;
        const isLeaf = entry.type === "file";
        return {
          key: nodeKey,
          kind: "entry",
          snapshotPath: entryPath,
          title: <FileNode entry={entry} snapshotOpId={snapshotOpId} />,
          isLeaf,
          children: isLeaf
            ? undefined
            : buildChildNodes(nodeKey, entryPath, prefixKeys),
          entry,
        };
      });
    };

    if (effectiveViewMode === "containers" && dockerModel) {
      const nodes: SnapshotNode[] = dockerModel.groups.map((group) => {
        const containerKey = `container:${group.containerName}`;
        const children: SnapshotNode[] = [];

        for (const mt of group.mounts) {
          const mountKey = `${containerKey}::mount:${mt.destination ?? ""}::${mt.snapshotPath}`;
          const mountEntry =
            loadedSelfEntryByPath[normalizePathKey(mt.snapshotPath)] ??
            create(LsEntrySchema, {
              path: mt.snapshotPath,
              name: mt.destination || mt.snapshotPath,
              type: "dir",
            });
          children.push({
            key: mountKey,
            kind: "mount",
            snapshotPath: mt.snapshotPath,
            isLeaf: false,
            children: buildChildNodes(mountKey, mt.snapshotPath, true),
            entry: mountEntry,
            title: (
              <FileNode
                entry={mountEntry}
                snapshotOpId={snapshotOpId}
                titleContent={
                  mt.destination ? (
                    <Flex align="center" gap={2} minW={0} wrap="wrap">
                      <Code fontSize="xs" flexShrink={0}>
                        {mt.destination}
                      </Code>
                      {mt.volumeName && (
                        <StatusPill size="xs" tone="mono">
                          {mt.volumeName}
                        </StatusPill>
                      )}
                      <Text
                        fontSize="xs"
                        fontFamily="mono"
                        color="fg.muted"
                        minW={0}
                        truncate
                      >
                        {mt.snapshotPath}
                      </Text>
                    </Flex>
                  ) : (
                    <Code fontSize="xs" minW={0} truncate>
                      {mt.snapshotPath}
                    </Code>
                  )
                }
              />
            ),
          });
        }

        for (const sm of group.skippedMounts) {
          children.push({
            key: `${containerKey}::skipped:${sm.destination}`,
            kind: "skipped-mount",
            isLeaf: true,
            title: (
              <SkippedMountTitle
                mount={sm}
                containerName={group.containerName}
              />
            ),
          });
        }

        if (children.length === 0) {
          children.push({
            key: `${containerKey}::empty`,
            kind: "empty-notice",
            isLeaf: true,
            title: (
              <Text fontSize="xs" color="fg.muted" fontStyle="italic">
                {m.snapshot_browser_no_mounts_in_snapshot()}
              </Text>
            ),
          });
        }

        return {
          key: containerKey,
          kind: "container",
          isLeaf: false,
          children,
          title: <ContainerGroupTitle group={group} />,
        };
      });

      if (dockerModel.otherPaths.length > 0) {
        nodes.push({
          key: "other-paths",
          kind: "other-paths",
          isLeaf: false,
          title: (
            <Text fontWeight="semibold" fontSize="sm">
              {m.snapshot_browser_other_paths()}
            </Text>
          ),
          children: dockerModel.otherPaths.map((p) => {
            const mountKey = `other-paths::mount::${p}`;
            const mountEntry =
              loadedSelfEntryByPath[normalizePathKey(p)] ??
              create(LsEntrySchema, {
                path: p,
                name: p,
                type: "dir",
              });
            return {
              key: mountKey,
              kind: "mount",
              snapshotPath: p,
              isLeaf: false,
              children: buildChildNodes(mountKey, p, true),
              entry: mountEntry,
              title: (
                <FileNode
                  entry={mountEntry}
                  snapshotOpId={snapshotOpId}
                  titleContent={
                    <Code fontSize="xs" minW={0} truncate>
                      {p}
                    </Code>
                  }
                />
              ),
            };
          }),
        });
      }

      return nodes;
    }

    const rootEntry = create(LsEntrySchema, {
      path: "/",
      type: "directory",
      name: "/",
    });
    return [
      {
        key: "/",
        kind: "entry",
        snapshotPath: "/",
        title: <FileNode entry={rootEntry} snapshotOpId={snapshotOpId} />,
        isLeaf: false,
        children: buildChildNodes("/", "/", false),
        entry: rootEntry,
      },
    ];
  }, [
    effectiveViewMode,
    dockerModel,
    loadedEntriesByPath,
    loadedSelfEntryByPath,
    snapshotOpId,
  ]);

  const collection = useMemo(() => {
    return createTreeCollection<SnapshotNode>({
      nodeToValue: (node: SnapshotNode) => node?.key ?? "",
      nodeToString: (node: SnapshotNode) => node?.key ?? "",
      nodeToChildrenCount: (node: SnapshotNode) =>
        node.children ? node.children.length : undefined,

      rootNode: {
        key: "root",
        kind: "entry",
        title: "root",
        children: treeData,
        entry: create(LsEntrySchema, {}),
        isLeaf: false,
      },
    });
  }, [treeData]);

  return (
    <SnapshotBrowserContext.Provider
      value={{ snapshotId, repoId, planId, showModal }}
    >
      {canBrowseByContainer && (
        <Flex mb={2} data-testid="snapshot-browser-view-mode">
          <SegmentedControl
            size="xs"
            value={effectiveViewMode}
            onChange={(val) =>
              setUserViewMode(
                val === "filesystem" ? "filesystem" : "containers",
              )
            }
            options={[
              {
                value: "containers",
                label: m.snapshot_browser_view_by_container(),
              },
              {
                value: "filesystem",
                label: m.snapshot_browser_view_filesystem(),
              },
            ]}
          />
        </Flex>
      )}
      <Box minH="200px" overflow="auto">
        {/* @ts-ignore */}
        <TreeViewRoot
          collection={collection}
          expandedValue={Array.from(expandedKeys)}
        >
          <TreeViewTree>
            <TreeViewNode
              render={({ node }: { node: SnapshotNode }) => {
                const isBranch = !!node.children;
                if (isBranch) {
                  const isExpanded = expandedKeys.has(node.key);
                  const normTargetPath = node.snapshotPath
                    ? normalizePathKey(node.snapshotPath)
                    : null;
                  const isLoading = Boolean(
                    normTargetPath && loadingPaths.has(normTargetPath),
                  );
                  const branchIcon = isLoading ? (
                    <Spinner size="xs" />
                  ) : node.kind === "container" ? (
                    <FiBox />
                  ) : node.kind === "mount" ? (
                    <FiHardDrive />
                  ) : (
                    <FiFolder />
                  );
                  return (
                    <TreeViewBranchControl
                      cursor="pointer"
                      onClick={(e: any) => {
                        e.stopPropagation();
                        if (isLoading) return;
                        const newExpanded = new Set(expandedKeys);
                        if (newExpanded.has(node.key)) {
                          newExpanded.delete(node.key);
                        } else {
                          newExpanded.add(node.key);
                          if (node.snapshotPath) {
                            void loadPath(node.snapshotPath);
                          }
                        }
                        setExpandedKeys(newExpanded);
                      }}
                    >
                      <Box
                        mr={1}
                        display="inline-flex"
                        alignItems="center"
                        justifyContent="center"
                        flexShrink={0}
                        color="fg.muted"
                        transform={isExpanded ? "rotate(90deg)" : undefined}
                        transition="transform 0.15s"
                      >
                        <FiChevronRight size={13} />
                      </Box>
                      <Box
                        mr={2}
                        display="inline-flex"
                        alignItems="center"
                        flexShrink={0}
                      >
                        {branchIcon}
                      </Box>
                      <TreeViewBranchText flex={1} minW={0}>
                        {node.title}
                      </TreeViewBranchText>
                    </TreeViewBranchControl>
                  );
                }
                const leafIcon =
                  node.kind === "skipped-mount" ? (
                    <Box color="orange.fg" display="inline-flex">
                      <FiAlertTriangle />
                    </Box>
                  ) : node.kind === "empty-notice" ? null : (
                    <FiFile />
                  );
                return (
                  // @ts-ignore
                  <TreeViewItem value={node.key}>
                    <Box w="13px" mr={1} flexShrink={0} aria-hidden="true" />
                    {leafIcon && (
                      <Box
                        mr={2}
                        display="inline-flex"
                        alignItems="center"
                        flexShrink={0}
                      >
                        {leafIcon}
                      </Box>
                    )}
                    <TreeViewItemText flex={1} minW={0}>
                      {node.title}
                    </TreeViewItemText>
                  </TreeViewItem>
                );
              }}
            />
          </TreeViewTree>
        </TreeViewRoot>
      </Box>
    </SnapshotBrowserContext.Provider>
  );
};

const FileNode = ({
  entry,
  snapshotOpId,
  titleContent,
}: {
  entry: LsEntry;
  snapshotOpId?: bigint;
  titleContent?: React.ReactNode;
}) => {
  const { snapshotId, repoId, planId, showModal } = React.useContext(
    SnapshotBrowserContext,
  )!;

  const doDownload = () => {
    backrestUIService
      .getDownloadURL({ opId: snapshotOpId!, filePath: entry.path! })
      .then((resp) => {
        window.open(resp.value, "_blank");
      })
      .catch((e) => {
        alerts.error(
          m.snapshot_browser_failed_to_fetch_download_url_message({
            message: e.message,
          }),
        );
      });
  };

  const showInfo = () => {
    showModal(
      <FormModal
        title={m.snapshot_browser_path_info_for_path({ path: entry.path })}
        isOpen={true}
        onClose={() => showModal(null)}
        footer={null}
      >
        <Box as="pre" overflow="auto" p={2} bg="bg.muted" borderRadius="md">
          {toJsonString(LsEntrySchema, entry, {
            prettySpaces: 2,
          })}
        </Box>
      </FormModal>,
    );
  };

  const restore = () => {
    showModal(
      <RestoreModal
        path={entry.path!}
        repoId={repoId}
        planId={planId}
        snapshotId={snapshotId}
      />,
    );
  };

  return (
    <Flex
      align="center"
      justify="space-between"
      gap={2}
      width="full"
      minW={0}
      data-testid="snapshot-browser-entry"
    >
      {titleContent ? (
        <Box minW={0} flex={1}>
          {titleContent}
        </Box>
      ) : (
        <Flex align="center" gap={2} minW={0} flex={1}>
          <Text minW={0} truncate>
            {entry.name}
          </Text>
          {entry.type === "file" && (
            <Text
              as="span"
              flexShrink={0}
              whiteSpace="nowrap"
              fontFamily="mono"
              fontSize="xs"
              color="fg.muted"
            >
              ({formatBytes(Number(entry.size))})
            </Text>
          )}
        </Flex>
      )}

      <Box flexShrink={0} onClick={(e: any) => e.stopPropagation()}>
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
            <MenuItem value="info" onClick={showInfo}>
              <FiInfo />
              {/* @ts-ignore */}
              <MenuItemText>{m.snapshot_browser_info()}</MenuItemText>
            </MenuItem>
            {/* @ts-ignore */}
            <MenuItem
              value="restore"
              onClick={restore}
              data-testid="snapshot-restore"
            >
              <FiRefreshCw />
              {/* @ts-ignore */}
              <MenuItemText>{m.snapshot_browser_restore_to_path()}</MenuItemText>
            </MenuItem>
            {snapshotOpId ? (
              // @ts-ignore
              <MenuItem
                value="download"
                onClick={doDownload}
                data-testid="snapshot-download"
              >
                <FiDownload />
                {/* @ts-ignore */}
                <MenuItemText>{m.snapshot_browser_download()}</MenuItemText>
              </MenuItem>
            ) : null}
          </MenuContent>
        </MenuRoot>
      </Box>
    </Flex>
  );
};

export const RestoreModal = ({
  repoId,
  planId,
  snapshotId,
  path,
}: {
  repoId: string;
  planId?: string;
  snapshotId: string;
  path: string;
}) => {
  const showModal = useShowModal();
  const defaultPath = useMemo(() => {
    return formatRestoreTargetPath(path, snapshotId, isWindows);
  }, [path, snapshotId, isWindows]);
  const [target, setTarget] = useState(defaultPath);
  const [allowExistingTarget, setAllowExistingTarget] = useState(false);

  useEffect(() => {
    setTarget(defaultPath);
  }, [defaultPath]);

  const handleOk = async () => {
    try {
      await backrestService.restore(
        create(RestoreSnapshotRequestSchema, {
          repoId,
          planId,
          snapshotId,
          path,
          target,
          allowExistingTarget,
        }),
      );
      alerts.success(m.snapshot_browser_restore_started_successfully());
      showModal(null);
    } catch (e: any) {
      alerts.error(m.snapshot_browser_failed_to_restore_message({ message: e.message }));
    }
  };

  return (
    <FormModal
      title={m.snapshot_browser_restore_path({ path: path })}
      isOpen={true}
      onClose={() => showModal(null)}
      footer={
        <>
          <Button variant="ghost" onClick={() => showModal(null)}>
            {m.button_cancel()}
          </Button>
          <ConfirmButton
            onClickAsync={handleOk}
            confirmTitle={m.snapshot_browser_confirm_restore()}
          >
            {m.op_type_restore()}
          </ConfirmButton>
        </>
      }
    >
      <Stack gap={4}>
        <Text>
          {m.snapshot_browser_if_restoring_to_a_specific_path_ensure_that_the_path_does_no()}
        </Text>
        <Text>
          {m.snapshot_browser_you_may_set_the_path_to_an_empty_string_to_restore_to_your_d()}
        </Text>

        <Field label={m.snapshot_browser_restore_to_path()}>
          <URIAutocomplete
            placeholder={m.snapshot_browser_restoring_to_downloads()}
            value={target}
            onChange={(val: string) => setTarget(val || "")}
          />
        </Field>

        <Checkbox
          checked={allowExistingTarget}
          onCheckedChange={(details) =>
            setAllowExistingTarget(details.checked === true)
          }
          data-testid="restore-allow-existing-target"
        >
          {m.snapshot_browser_allow_existing_target()}
        </Checkbox>
      </Stack>
    </FormModal>
  );
};
