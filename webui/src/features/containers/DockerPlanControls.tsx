import React, { useMemo, useState } from "react";
import { Box, Code, Flex, HStack, Input, Stack, Text } from "@chakra-ui/react";
import {
  FiAlertTriangle,
  FiBox,
  FiChevronDown,
  FiChevronRight,
  FiInfo,
  FiPlus,
  FiTerminal,
  FiX,
} from "react-icons/fi";
import {
  DockerMount_AccessMode,
  type DockerContainer,
} from "../../../gen/ts/v1/uiservice_pb";
import type { HookFields } from "../../components/common/HooksFormList";
import { SegmentedControl } from "../../components/common/SegmentedControl";
import { StatusBanner } from "../../components/common/StatusBanner";
import { StatusPill } from "../../components/common/StatusPill";
import { ToggleField } from "../../components/common/ToggleField";
import { Button } from "../../components/ui/button";
import { Checkbox } from "../../components/ui/checkbox";
import { Tooltip } from "../../components/ui/tooltip";
import * as m from "../../paraglide/messages";
import {
  buildDockerLifecycleHookPair,
  getMountRuleMode,
  hasDockerHookAction,
  isMountSelected,
  isSkippedNeedsMount,
  isSystemMountPath,
  normalizeContainerName,
  setAutoSyncInTarget,
  setMountRuleModeInTarget,
  targetFromContainer,
  toggleMountInTarget,
  type DockerContainerTargetJson,
  type DockerMountRuleMode,
  type DockerPlanJson,
} from "./dockerPlanUtils";

export * from "./dockerPlanUtils";

const accessModePill = (mode: DockerMount_AccessMode) => {
  switch (mode) {
    case DockerMount_AccessMode.ACCESS_DIRECT:
      return <StatusPill tone="ok">{m.containers_access_direct()}</StatusPill>;
    case DockerMount_AccessMode.ACCESS_NEEDS_MOUNT:
      return (
        <Tooltip content={m.containers_access_needs_mount_tooltip()}>
          <span>
            <StatusPill tone="warn">
              {m.containers_access_needs_mount()}
            </StatusPill>
          </span>
        </Tooltip>
      );
    default:
      return (
        <StatusPill tone="neutral">
          {m.containers_access_unavailable()}
        </StatusPill>
      );
  }
};

const containerStateTone = (state: string | undefined) => {
  if (!state) return "warn";
  if (state === "running") return "ok";
  return "neutral";
};

const formatContainerCount = (count: number) =>
  count === 1
    ? m.containers_count_one({ count })
    : m.containers_count_other({ count });

const formatMountCount = (count: number) =>
  count === 1
    ? m.containers_mount_count_one({ count })
    : m.containers_mount_count_other({ count });

const TruncatedCode: React.FC<{
  children: string;
  tooltip?: boolean;
  "data-testid"?: string;
}> = ({ children, tooltip = false, "data-testid": testId }) => {
  const codeEl = (
    <Code
      fontSize="xs"
      minW={0}
      maxW="full"
      overflow="hidden"
      tabIndex={tooltip ? 0 : undefined}
      data-testid={testId}
    >
      <Text as="span" display="block" minW={0} truncate>
        {children}
      </Text>
    </Code>
  );

  if (!tooltip) {
    return codeEl;
  }

  return (
    <Tooltip
      content={children}
      portalled
      positionerProps={{ zIndex: 2100 }}
      contentProps={{
        "aria-hidden": true,
        maxW: "min(90vw, 480px)",
        overflowWrap: "anywhere",
        fontFamily: "mono",
        fontSize: "xs",
      }}
    >
      {codeEl}
    </Tooltip>
  );
};

export const DockerContainerBanner: React.FC<{
  dockerCfg?: DockerPlanJson;
  containersByName?: Record<string, DockerContainer | undefined>;
  paths?: string[];
  showMounts?: boolean;
  showDbHint?: boolean;
}> = ({
  dockerCfg,
  containersByName = {},
  paths,
  showMounts = false,
  showDbHint = false,
}) => {
  const targets = dockerCfg?.containers ?? [];
  const hasDatabase = targets.some(
    (t) =>
      containersByName[normalizeContainerName(t.containerName)]?.isDatabase,
  );
  const allTargetsLackPerTargetInfo = targets.every(
    (t) =>
      !(t.cachedDirectPaths?.length) && !(t.mountDestinations?.length),
  );

  return (
    <Stack gap={3} minW={0}>
      <Box
        p={3}
        borderWidth="1px"
        borderColor="border"
        borderRadius="md"
        bg="bg.subtle"
        minW={0}
        data-testid="docker-container-banner"
      >
        <Flex align="center" justify="space-between" gap={2} mb={2} wrap="wrap">
          <HStack gap={2}>
            <Box color="fg.muted" flexShrink={0}>
              <FiBox size={15} />
            </Box>
            <Text fontWeight="semibold" fontSize="sm">
              {m.containers_banner_containers()}
            </Text>
          </HStack>
          <StatusPill tone="info">
            {formatContainerCount(targets.length)}
          </StatusPill>
        </Flex>

        {targets.length > 0 ? (
          <Stack gap={2} minW={0}>
            {targets.map((target) => {
              const targetName = normalizeContainerName(target.containerName);
              const container = containersByName[targetName];
              const project =
                container?.composeProject || target.composeProject;
              const service =
                container?.composeService || target.composeService;
              const stateLabel =
                container?.state || m.containers_state_missing();
              const effectiveMounts = container
                ? container.mounts.filter((mt) => isMountSelected(target, mt))
                : [];
              const skippedMounts = container
                ? container.mounts.filter((mt) =>
                    isSkippedNeedsMount(target, mt),
                  )
                : [];
              const offlineEntries =
                target.cachedDirectPaths?.length
                  ? target.cachedDirectPaths
                  : target.mountDestinations?.length
                    ? target.mountDestinations
                    : allTargetsLackPerTargetInfo
                      ? (paths ?? [])
                      : [];

              return (
                <Box
                  key={targetName}
                  p={2}
                  borderWidth="1px"
                  borderColor="border.subtle"
                  borderRadius="sm"
                  bg="bg"
                  minW={0}
                  data-testid={`docker-banner-container-${targetName}`}
                >
                  <Flex
                    align="center"
                    justify="space-between"
                    gap={2}
                    wrap="wrap"
                    minW={0}
                  >
                    <HStack gap={2} minW={0} maxW="full" flexWrap="wrap">
                      <Text
                        fontWeight="medium"
                        fontSize="xs"
                        overflowWrap="anywhere"
                      >
                        {targetName}
                      </Text>
                      <StatusPill tone={containerStateTone(container?.state)}>
                        {stateLabel}
                      </StatusPill>
                      {project && (
                        <StatusPill tone="mono">
                          <Text
                            as="span"
                            display="block"
                            minW={0}
                            truncate
                            title={`${m.containers_banner_project()}: ${project}${service ? `/${service}` : ""}`}
                          >
                            {m.containers_banner_project()}: {project}
                            {service ? `/${service}` : ""}
                          </Text>
                        </StatusPill>
                      )}
                      {target.autoSyncMounts && (
                        <StatusPill tone="info">
                          {m.containers_banner_auto_sync()}
                        </StatusPill>
                      )}
                    </HStack>

                    {container?.image && (
                      <HStack gap={1.5} minW={0} maxW="full">
                        <Text fontSize="xs" color="fg.muted" flexShrink={0}>
                          {m.containers_banner_image()}:
                        </Text>
                        <TruncatedCode
                          tooltip
                          data-testid={`docker-banner-image-${targetName}`}
                        >
                          {container.image}
                        </TruncatedCode>
                      </HStack>
                    )}
                  </Flex>

                  {showMounts &&
                    (effectiveMounts.length > 0 ||
                      skippedMounts.length > 0 ||
                      offlineEntries.length > 0) && (
                      <Box
                        mt={2}
                        pt={2}
                        borderTopWidth="1px"
                        borderColor="border.subtle"
                        minW={0}
                      >
                        {effectiveMounts.length > 0 ||
                        skippedMounts.length > 0 ? (
                          <Stack gap={1} minW={0}>
                            {effectiveMounts.map((mt) => (
                              <Flex
                                key={mt.destination}
                                align="center"
                                gap={2}
                                fontSize="xs"
                                wrap="wrap"
                                minW={0}
                              >
                                <Code
                                  fontSize="xs"
                                  maxW="full"
                                  whiteSpace="normal"
                                  overflowWrap="anywhere"
                                >
                                  {mt.destination}
                                </Code>
                                {accessModePill(mt.accessMode)}
                                <Text
                                  color="fg.muted"
                                  minW={0}
                                  maxW="full"
                                  truncate
                                  title={mt.resolvedPath || mt.name || mt.source}
                                >
                                  {mt.resolvedPath || mt.name || mt.source}
                                </Text>
                              </Flex>
                            ))}
                            {skippedMounts.map((mt) => (
                              <Flex
                                key={`skipped-${mt.destination}`}
                                align="center"
                                gap={2}
                                fontSize="xs"
                                wrap="wrap"
                                minW={0}
                                data-testid={`docker-banner-skipped-mount-${targetName}-${mt.destination}`}
                              >
                                <Code
                                  fontSize="xs"
                                  maxW="full"
                                  whiteSpace="normal"
                                  overflowWrap="anywhere"
                                >
                                  {mt.destination}
                                </Code>
                                {mt.type === "volume" && mt.name && (
                                  <StatusPill tone="mono">
                                    <Text
                                      as="span"
                                      display="block"
                                      minW={0}
                                      truncate
                                      title={mt.name}
                                    >
                                      {mt.name}
                                    </Text>
                                  </StatusPill>
                                )}
                                <Tooltip
                                  content={
                                    mt.mountHint ||
                                    m.containers_access_needs_mount_tooltip()
                                  }
                                >
                                  <span>
                                    <StatusPill tone="warn">
                                      {m.containers_banner_mount_skipped()}
                                    </StatusPill>
                                  </span>
                                </Tooltip>
                                <Text
                                  color="fg.muted"
                                  fontSize="xs"
                                  minW={0}
                                  maxW="full"
                                  truncate
                                  title={mt.mountHint || mt.source}
                                >
                                  {mt.mountHint || mt.source}
                                </Text>
                              </Flex>
                            ))}
                          </Stack>
                        ) : (
                          <Flex gap={1.5} wrap="wrap" minW={0}>
                            {offlineEntries.map((entry) => (
                              <Code
                                key={entry}
                                fontSize="xs"
                                maxW="full"
                                whiteSpace="normal"
                                overflowWrap="anywhere"
                              >
                                {entry}
                              </Code>
                            ))}
                          </Flex>
                        )}
                      </Box>
                    )}
                </Box>
              );
            })}
          </Stack>
        ) : (
          <Text fontSize="xs" color="fg.muted">
            {m.containers_selected_empty()}
          </Text>
        )}
      </Box>

      {showDbHint && hasDatabase && (
        <StatusBanner
          status="info"
          icon={<FiInfo />}
          data-testid="docker-db-hint"
        >
          <Text>{m.containers_db_hint()}</Text>
        </StatusBanner>
      )}
    </Stack>
  );
};

export const DockerMountScopeSection: React.FC<{
  dockerCfg: DockerPlanJson;
  availableContainers: DockerContainer[];
  containersByName: Record<string, DockerContainer | undefined>;
  otherPlansByContainer?: Record<string, string[]>;
  hidePicker?: boolean;
  onChange: (nextDocker: DockerPlanJson) => void;
}> = ({
  dockerCfg,
  availableContainers,
  containersByName,
  otherPlansByContainer = {},
  hidePicker = false,
  onChange,
}) => {
  const targets = dockerCfg.containers ?? [];
  const [filterText, setFilterText] = useState("");
  const [expandedByName, setExpandedByName] = useState<Record<string, boolean>>(
    () => {
      const init: Record<string, boolean> = {};
      if (targets.length <= 2) {
        for (const t of targets) {
          init[normalizeContainerName(t.containerName)] = true;
        }
      }
      return init;
    },
  );

  const selectedNames = useMemo(
    () => new Set(targets.map((t) => normalizeContainerName(t.containerName))),
    [targets],
  );

  const commitTargets = (nextTargets: DockerContainerTargetJson[]) => {
    const nextDocker: DockerPlanJson = { containers: nextTargets };
    onChange(nextDocker);
  };

  const handleToggleContainerInPlan = (
    container: DockerContainer,
    checked: boolean,
  ) => {
    const normalized = normalizeContainerName(container.name);
    if (checked) {
      if (selectedNames.has(normalized)) return;
      const nextTargets = [...targets, targetFromContainer(container)];
      setExpandedByName((prev) => ({ ...prev, [normalized]: true }));
      commitTargets(nextTargets);
      return;
    }
    commitTargets(
      targets.filter(
        (t) => normalizeContainerName(t.containerName) !== normalized,
      ),
    );
  };

  const handleRemoveTarget = (name: string) => {
    const normalized = normalizeContainerName(name);
    commitTargets(
      targets.filter(
        (t) => normalizeContainerName(t.containerName) !== normalized,
      ),
    );
  };

  const handleUpdateTarget = (
    name: string,
    updater: (prev: DockerContainerTargetJson) => DockerContainerTargetJson,
  ) => {
    const normalized = normalizeContainerName(name);
    commitTargets(
      targets.map((t) =>
        normalizeContainerName(t.containerName) === normalized ? updater(t) : t,
      ),
    );
  };

  const filteredContainers = useMemo(() => {
    const q = filterText.trim().toLowerCase();
    if (!q) return availableContainers;
    return availableContainers.filter((c) => {
      const hay =
        `${c.name} ${c.composeProject} ${c.composeService} ${c.image}`.toLowerCase();
      return hay.includes(q);
    });
  }, [availableContainers, filterText]);

  const unselectedStacks = useMemo(() => {
    const byProject = new Map<string, DockerContainer[]>();
    for (const c of filteredContainers) {
      if (
        !c.composeProject ||
        selectedNames.has(normalizeContainerName(c.name))
      ) {
        continue;
      }
      const list = byProject.get(c.composeProject) ?? [];
      list.push(c);
      byProject.set(c.composeProject, list);
    }
    return Array.from(byProject.entries()).sort((a, b) =>
      a[0].localeCompare(b[0]),
    );
  }, [filteredContainers, selectedNames]);

  const handleAddStack = (stackContainers: DockerContainer[]) => {
    const nextTargets = [...targets];
    const nextExpanded = { ...expandedByName };
    for (const c of stackContainers) {
      const normalized = normalizeContainerName(c.name);
      if (!selectedNames.has(normalized)) {
        nextTargets.push(targetFromContainer(c));
        nextExpanded[normalized] = false;
      }
    }
    setExpandedByName(nextExpanded);
    commitTargets(nextTargets);
  };

  const noDirectMountsWarning = useMemo(() => {
    if (hidePicker) {
      return { containerNames: [] as string[], mountHints: [] as string[] };
    }
    const containerNames: string[] = [];
    const hintSet = new Set<string>();
    for (const target of targets) {
      const targetName = normalizeContainerName(target.containerName);
      const container = containersByName[targetName];
      if (!container) {
        continue;
      }
      const selectedDirectCount = container.mounts.filter((mt) =>
        isMountSelected(target, mt),
      ).length;
      if (selectedDirectCount === 0) {
        containerNames.push(targetName);
        for (const mt of container.mounts) {
          if (
            mt.accessMode === DockerMount_AccessMode.ACCESS_NEEDS_MOUNT &&
            !isSystemMountPath(mt.destination, mt.source) &&
            !(target.excludedMountDestinations ?? []).includes(
              mt.destination,
            ) &&
            mt.mountHint
          ) {
            hintSet.add(mt.mountHint);
          }
        }
      }
    }
    return { containerNames, mountHints: Array.from(hintSet) };
  }, [hidePicker, targets, containersByName]);

  return (
    <Stack gap={4} minW={0}>
      {noDirectMountsWarning.containerNames.length > 0 && (
        <StatusBanner
          status="warning"
          icon={<FiAlertTriangle />}
          data-testid="docker-no-direct-mounts-warning"
        >
          <Stack gap={1.5} minW={0}>
            <Text fontWeight="semibold">
              {m.containers_no_direct_mounts_title()}
            </Text>
            <Text fontSize="xs" overflowWrap="anywhere">
              {m.containers_no_direct_mounts_body({
                containers: noDirectMountsWarning.containerNames.join(", "),
              })}
            </Text>
            {noDirectMountsWarning.mountHints.length > 0 && (
              <Stack gap={1} minW={0} data-testid="docker-no-direct-mounts-hints">
                {noDirectMountsWarning.mountHints.map((hint) => (
                  <Code
                    key={hint}
                    fontSize="xs"
                    whiteSpace="pre-wrap"
                    overflowWrap="anywhere"
                    maxW="full"
                  >
                    {hint}
                  </Code>
                ))}
              </Stack>
            )}
          </Stack>
        </StatusBanner>
      )}
      <Stack
        gap={1.5}
        width="full"
        minW={0}
        role="group"
        aria-label={m.containers_selected_label()}
      >
        <Text fontSize="sm" fontWeight="medium">
          {m.containers_selected_label()}
        </Text>
        {targets.length === 0 ? (
          <Text
            fontSize="sm"
            color="fg.muted"
            data-testid="docker-selected-empty"
          >
            {m.containers_selected_empty()}
          </Text>
        ) : (
          <Stack gap={2} width="full" minW={0}>
            {targets.map((target) => {
              const targetName = normalizeContainerName(target.containerName);
              const container = containersByName[targetName];
              const isExpanded =
                expandedByName[targetName] ?? targets.length === 1;
              const selectedMounts = container
                ? container.mounts.filter((mt) => isMountSelected(target, mt))
                : [];
              const mountBadgeText = container
                ? formatMountCount(selectedMounts.length)
                : target.mountDestinations?.length
                  ? formatMountCount(target.mountDestinations.length)
                  : target.cachedDirectPaths?.length
                    ? formatMountCount(target.cachedDirectPaths.length)
                    : null;
              const otherPlans = otherPlansByContainer[targetName] ?? [];
              const project =
                container?.composeProject || target.composeProject;
              const service =
                container?.composeService || target.composeService;

              return (
                <Box
                  key={targetName}
                  borderWidth="1px"
                  borderColor="border"
                  borderRadius="md"
                  overflow="hidden"
                  minW={0}
                  data-testid={`docker-selected-container-${targetName}`}
                >
                  <Flex
                    align="center"
                    justify="space-between"
                    gap={2}
                    px={3}
                    py={2}
                    bg="bg.subtle"
                    wrap="wrap"
                    minW={0}
                  >
                    <Button
                      variant="ghost"
                      size="xs"
                      px={1}
                      minW={0}
                      maxW="full"
                      overflow="hidden"
                      onClick={() =>
                        setExpandedByName((prev) => ({
                          ...prev,
                          [targetName]: !isExpanded,
                        }))
                      }
                      aria-expanded={isExpanded}
                      data-testid={`docker-expand-container-${targetName}`}
                    >
                      <Box as="span" display="inline-flex" flexShrink={0}>
                        {isExpanded ? <FiChevronDown /> : <FiChevronRight />}
                      </Box>
                      <Text
                        fontWeight="semibold"
                        fontSize="sm"
                        minW={0}
                        truncate
                        title={targetName}
                      >
                        {targetName}
                      </Text>
                    </Button>

                    <HStack gap={1.5} flexWrap="wrap" flex={1} minW={0}>
                      <StatusPill tone={containerStateTone(container?.state)}>
                        {container?.state || m.containers_state_missing()}
                      </StatusPill>
                      {project && (
                        <StatusPill tone="mono">
                          <Text
                            as="span"
                            display="block"
                            minW={0}
                            truncate
                            title={`${project}${service ? `/${service}` : ""}`}
                          >
                            {project}
                            {service ? `/${service}` : ""}
                          </Text>
                        </StatusPill>
                      )}
                      {mountBadgeText && (
                        <StatusPill tone="neutral">{mountBadgeText}</StatusPill>
                      )}
                      {target.autoSyncMounts && (
                        <StatusPill tone="info">
                          {m.containers_banner_auto_sync()}
                        </StatusPill>
                      )}
                      {otherPlans.length > 0 && (
                        <StatusPill tone="warn">
                          <Text
                            as="span"
                            display="block"
                            minW={0}
                            truncate
                            title={m.containers_in_plan_badge({
                              plans: otherPlans.join(", "),
                            })}
                          >
                            {m.containers_in_plan_badge({
                              plans: otherPlans.join(", "),
                            })}
                          </Text>
                        </StatusPill>
                      )}
                    </HStack>

                    <Button
                      variant="ghost"
                      size="xs"
                      flexShrink={0}
                      aria-label={m.containers_remove_from_plan({
                        name: targetName,
                      })}
                      onClick={() => handleRemoveTarget(targetName)}
                      data-testid={`docker-remove-container-${targetName}`}
                    >
                      <FiX />
                    </Button>
                  </Flex>

                  {isExpanded && (
                    <Stack
                      gap={3}
                      p={3}
                      borderTopWidth="1px"
                      borderColor="border.subtle"
                      minW={0}
                    >
                      <ToggleField
                        checked={!!target.autoSyncMounts}
                        onChange={(checked) =>
                          handleUpdateTarget(targetName, (prev) =>
                            setAutoSyncInTarget(prev, container, checked),
                          )
                        }
                        label={m.containers_auto_sync_label()}
                        hint={m.containers_auto_sync_hint()}
                        testId={`docker-auto-sync-toggle-${targetName}`}
                      />

                      {container ? (
                        container.mounts.length === 0 ? (
                          <Text fontSize="xs" color="fg.muted">
                            {m.containers_mounts_empty()}
                          </Text>
                        ) : (
                          <Stack gap={1.5} width="full" minW={0}>
                            {container.mounts.map((mount) => {
                              const isDirect =
                                mount.accessMode ===
                                DockerMount_AccessMode.ACCESS_DIRECT;
                              const isUnavailable =
                                mount.accessMode ===
                                DockerMount_AccessMode.ACCESS_UNAVAILABLE;
                              const disabled = !isDirect;
                              const checked = isMountSelected(target, mount);
                              const ruleMode = getMountRuleMode(target, mount);
                              const detail =
                                mount.resolvedPath ||
                                (mount.name
                                  ? `${mount.type}: ${mount.name}`
                                  : mount.source);
                              const mountInfo = (
                                <Stack gap={1} minW={0} flex={1}>
                                  <HStack gap={2} flexWrap="wrap" minW={0}>
                                    <Code
                                      fontSize="xs"
                                      maxW="full"
                                      whiteSpace="normal"
                                      overflowWrap="anywhere"
                                    >
                                      {mount.destination}
                                    </Code>
                                    <StatusPill tone="mono">
                                      {mount.type}
                                    </StatusPill>
                                    {accessModePill(mount.accessMode)}
                                    {mount.skipReason && (
                                      <StatusPill tone="neutral">
                                        {mount.skipReason}
                                      </StatusPill>
                                    )}
                                  </HStack>
                                  {detail && (
                                    <Text
                                      fontSize="xs"
                                      color="fg.muted"
                                      overflowWrap="anywhere"
                                    >
                                      {detail}
                                    </Text>
                                  )}
                                  {mount.accessMode ===
                                    DockerMount_AccessMode.ACCESS_NEEDS_MOUNT &&
                                    mount.mountHint && (
                                      <Text
                                        fontSize="xs"
                                        color="fg.warning"
                                        overflowWrap="anywhere"
                                        data-testid={`docker-mount-hint-${targetName}-${mount.destination}`}
                                      >
                                        {mount.mountHint}
                                      </Text>
                                    )}
                                </Stack>
                              );

                              if (target.autoSyncMounts) {
                                const autoTooltip =
                                  mount.accessMode ===
                                  DockerMount_AccessMode.ACCESS_NEEDS_MOUNT
                                    ? m.containers_mount_rule_auto_needs_mount_tooltip()
                                    : mount.recommended
                                      ? m.containers_mount_rule_auto_included_tooltip()
                                      : m.containers_mount_rule_auto_skipped_tooltip(
                                          {
                                            reason:
                                              mount.skipReason ||
                                              m.containers_mount_rule_auto_skipped_not_recommended(),
                                          },
                                        );
                                return (
                                  <Flex
                                    key={mount.destination}
                                    p={2}
                                    borderWidth="1px"
                                    borderColor="border"
                                    borderRadius="md"
                                    align="flex-start"
                                    justify="space-between"
                                    gap={3}
                                    wrap="wrap"
                                    minW={0}
                                    opacity={
                                      isUnavailable ||
                                      (!isDirect && ruleMode !== "exclude")
                                        ? 0.7
                                        : 1
                                    }
                                    data-testid={`docker-mount-row-${targetName}-${mount.destination}`}
                                  >
                                    {mountInfo}
                                    <Box
                                      flexShrink={0}
                                      data-testid={`docker-mount-rule-${targetName}-${mount.destination}`}
                                    >
                                      <SegmentedControl
                                        size="xs"
                                        value={ruleMode}
                                        onChange={(val) =>
                                          handleUpdateTarget(
                                            targetName,
                                            (prev) =>
                                              setMountRuleModeInTarget(
                                                prev,
                                                mount,
                                                val as DockerMountRuleMode,
                                                container,
                                              ),
                                          )
                                        }
                                        options={[
                                          {
                                            value: "auto",
                                            label: m.containers_mount_rule_auto(),
                                            tooltip: autoTooltip,
                                          },
                                          {
                                            value: "include",
                                            label:
                                              m.containers_mount_rule_include(),
                                            tooltip: isDirect
                                              ? m.containers_mount_rule_include_tooltip()
                                              : mount.mountHint ||
                                                m.containers_access_needs_mount_tooltip(),
                                            disabled: !isDirect,
                                          },
                                          {
                                            value: "exclude",
                                            label:
                                              m.containers_mount_rule_exclude(),
                                            tooltip:
                                              m.containers_mount_rule_exclude_tooltip(),
                                            disabled: isUnavailable,
                                          },
                                        ]}
                                      />
                                    </Box>
                                  </Flex>
                                );
                              }

                              return (
                                <Flex
                                  key={mount.destination}
                                  p={2}
                                  borderWidth="1px"
                                  borderColor="border"
                                  borderRadius="md"
                                  align="flex-start"
                                  justify="space-between"
                                  gap={3}
                                  minW={0}
                                  opacity={disabled ? 0.7 : 1}
                                  data-testid={`docker-mount-row-${targetName}-${mount.destination}`}
                                >
                                  <Checkbox
                                    width="full"
                                    minW={0}
                                    checked={checked}
                                    disabled={disabled}
                                    onCheckedChange={(details) =>
                                      handleUpdateTarget(targetName, (prev) =>
                                        toggleMountInTarget(
                                          prev,
                                          mount,
                                          details.checked === true,
                                          container,
                                        ),
                                      )
                                    }
                                  >
                                    <Box ml={1} minW={0}>
                                      {mountInfo}
                                    </Box>
                                  </Checkbox>
                                </Flex>
                              );
                            })}
                          </Stack>
                        )
                      ) : (
                        <Stack gap={2} width="full" minW={0}>
                          <StatusBanner status="warning">
                            <Text>{m.containers_mounts_offline_hint()}</Text>
                          </StatusBanner>
                          <Flex gap={1.5} wrap="wrap" minW={0}>
                            {(target.mountDestinations?.length
                              ? target.mountDestinations
                              : (target.cachedDirectPaths ?? [])
                            ).map((dest) => (
                              <Code
                                key={dest}
                                fontSize="xs"
                                maxW="full"
                                whiteSpace="normal"
                                overflowWrap="anywhere"
                              >
                                {dest}
                              </Code>
                            ))}
                          </Flex>
                        </Stack>
                      )}
                    </Stack>
                  )}
                </Box>
              );
            })}
          </Stack>
        )}
      </Stack>

      {!hidePicker && (
        <Stack
          gap={1.5}
          width="full"
          minW={0}
          role="group"
          aria-label={m.containers_add_picker_label()}
        >
          <Text fontSize="sm" fontWeight="medium">
            {m.containers_add_picker_label()}
          </Text>
          <Stack gap={2} width="full" minW={0}>
            <Input
              size="sm"
              value={filterText}
              onChange={(e) => setFilterText(e.target.value)}
              placeholder={m.containers_filter_placeholder()}
              aria-label={m.containers_filter_placeholder()}
              data-testid="docker-picker-filter"
            />

            {unselectedStacks.length > 0 && (
              <HStack gap={1.5} flexWrap="wrap" minW={0}>
                {unselectedStacks.map(([project, stackContainers]) => (
                  <Button
                    key={project}
                    size="xs"
                    variant="outline"
                    onClick={() => handleAddStack(stackContainers)}
                    data-testid={`docker-add-stack-${project}`}
                  >
                    <FiPlus />
                    {m.containers_add_stack({
                      project,
                      count: stackContainers.length,
                    })}
                  </Button>
                ))}
              </HStack>
            )}

            {filteredContainers.length === 0 ? (
              <Text fontSize="xs" color="fg.muted">
                {m.containers_none_discovered()}
              </Text>
            ) : (
              <Stack
                gap={1.5}
                maxH="220px"
                overflowY="auto"
                borderWidth="1px"
                borderColor="border.subtle"
                borderRadius="md"
                p={2}
                minW={0}
              >
                {filteredContainers.map((c) => {
                  const normalized = normalizeContainerName(c.name);
                  const isSelected = selectedNames.has(normalized);
                  const otherPlans = otherPlansByContainer[normalized] ?? [];
                  return (
                    <Flex
                      key={normalized}
                      align="center"
                      justify="space-between"
                      gap={2}
                      px={2}
                      py={1}
                      borderRadius="sm"
                      minW={0}
                      _hover={{ bg: "bg.subtle" }}
                      data-testid={`docker-picker-row-${normalized}`}
                    >
                      <Checkbox
                        width="full"
                        flex={1}
                        minW={0}
                        checked={isSelected}
                        onCheckedChange={(details) =>
                          handleToggleContainerInPlan(
                            c,
                            details.checked === true,
                          )
                        }
                      >
                        <HStack gap={2} ml={1} flexWrap="wrap" minW={0}>
                          <Text
                            fontSize="sm"
                            fontWeight="medium"
                            overflowWrap="anywhere"
                          >
                            {c.name}
                          </Text>
                          <StatusPill tone={containerStateTone(c.state)}>
                            {c.state || m.containers_state_missing()}
                          </StatusPill>
                          {c.composeProject && (
                            <StatusPill tone="mono">
                              <Text
                                as="span"
                                display="block"
                                minW={0}
                                truncate
                                title={`${c.composeProject}${c.composeService ? `/${c.composeService}` : ""}`}
                              >
                                {c.composeProject}
                                {c.composeService ? `/${c.composeService}` : ""}
                              </Text>
                            </StatusPill>
                          )}
                          {otherPlans.length > 0 && (
                            <Box
                              as="span"
                              maxW="full"
                              minW={0}
                              data-testid={`docker-picker-badge-${normalized}`}
                            >
                              <StatusPill tone="info">
                                <Text
                                  as="span"
                                  display="block"
                                  minW={0}
                                  truncate
                                  title={m.containers_in_plan_badge({
                                    plans: otherPlans.join(", "),
                                  })}
                                >
                                  {m.containers_in_plan_badge({
                                    plans: otherPlans.join(", "),
                                  })}
                                </Text>
                              </StatusPill>
                            </Box>
                          )}
                        </HStack>
                      </Checkbox>
                    </Flex>
                  );
                })}
              </Stack>
            )}
          </Stack>
        </Stack>
      )}
    </Stack>
  );
};

export const DockerHookPresets: React.FC<{
  containerNames: string[];
  hooks: HookFields[];
  onChange: (hooks: HookFields[]) => void;
}> = ({ containerNames, hooks, onChange }) => {
  const hasStopStart =
    hasDockerHookAction(hooks, "ACTION_STOP") &&
    hasDockerHookAction(hooks, "ACTION_START");
  const hasPauseUnpause =
    hasDockerHookAction(hooks, "ACTION_PAUSE") &&
    hasDockerHookAction(hooks, "ACTION_UNPAUSE");

  const appendPair = (mode: "stop-start" | "pause-unpause") => {
    if (containerNames.length === 0) return;
    const [startHook, endHook] = buildDockerLifecycleHookPair(mode);
    const toAdd = [startHook, endHook].filter(
      (h) => !hasDockerHookAction(hooks, h.actionDocker?.action ?? ""),
    );
    if (toAdd.length === 0) return;
    onChange([...(hooks || []), ...toAdd]);
  };

  return (
    <Stack
      gap={1.5}
      width="full"
      role="group"
      aria-label={m.containers_hooks_presets_label()}
    >
      <Text fontSize="sm" fontWeight="medium">
        {m.containers_hooks_presets_label()}
      </Text>
      <HStack gap={2} flexWrap="wrap">
        <Button
          size="xs"
          variant="outline"
          disabled={containerNames.length === 0 || hasStopStart}
          onClick={() => appendPair("stop-start")}
          data-testid="docker-add-stop-start-hooks"
        >
          <FiTerminal />
          {m.containers_hooks_add_stop_start()}
        </Button>
        <Button
          size="xs"
          variant="outline"
          disabled={containerNames.length === 0 || hasPauseUnpause}
          onClick={() => appendPair("pause-unpause")}
          data-testid="docker-add-pause-unpause-hooks"
        >
          <FiTerminal />
          {m.containers_hooks_add_pause_unpause()}
        </Button>
      </HStack>
      <Text fontSize="xs" color="fg.muted">
        {m.containers_hooks_presets_hint()}
      </Text>
    </Stack>
  );
};
