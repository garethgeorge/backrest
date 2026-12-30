import React, { useMemo, useState } from "react";
import { Box, Flex, IconButton, Input, Text, chakra } from "@chakra-ui/react";
import { clone, create } from "@bufbuild/protobuf";
import { FiBox, FiChevronRight, FiEye, FiPlus, FiRefreshCw } from "react-icons/fi";
import {
  ConfigSchema,
  DockerContainerTargetSchema,
  type Plan,
  type Repo,
} from "../../../gen/ts/v1/config_pb";
import { OpSelectorSchema } from "../../../gen/ts/v1/service_pb";
import type { DockerContainer } from "../../../gen/ts/v1/uiservice_pb";
import { backrestService } from "../../api/client";
import {
  canMutateConfig,
  useCapabilities,
  useConfig,
} from "../../app/provider";
import { alerts, formatErrorAlert } from "../../components/common/Alerts";
import { useShowModal } from "../../components/common/ModalManager";
import {
  IconForResource,
  PendingResourceIcon,
  SidebarIconSlot,
  SidebarNavRow,
} from "../../components/layout/SidebarNavRow";
import {
  AccordionItem,
  AccordionItemContent,
  AccordionItemTrigger,
} from "../../components/ui/accordion";
import { Button } from "../../components/ui/button";
import {
  MenuContent,
  MenuItem,
  MenuRoot,
  MenuSeparator,
  MenuTrigger,
} from "../../components/ui/menu";
import * as m from "../../paraglide/messages";
import {
  normalizeContainerName,
  targetFromContainer,
} from "./dockerPlanUtils";
import {
  refreshDockerContainers,
  useDockerContainers,
} from "./useDockerContainers";

const formatContainerCount = (count: number) =>
  count === 1
    ? m.containers_count_one({ count })
    : m.containers_count_other({ count });

export const SidebarContainersSection: React.FC<{
  containerPlans: Plan[];
  reposById: Record<string, Repo>;
  isActive: (path: string) => boolean;
  onNav: (path: string) => void;
  onClose?: () => void;
}> = ({ containerPlans, reposById, isActive, onNav, onClose }) => {
  const [config, setConfig] = useConfig();
  const configMutable = canMutateConfig(useCapabilities());
  const { available, error, containers, loading } = useDockerContainers();
  const showModal = useShowModal();
  const [showUnprotected, setShowUnprotected] = useState(false);
  const [filterText, setFilterText] = useState("");

  const containersByName = useMemo(() => {
    const map: Record<string, DockerContainer> = {};
    for (const c of containers) {
      map[normalizeContainerName(c.name)] = c;
    }
    return map;
  }, [containers]);

  const unprotected = useMemo(() => {
    const protectedNames = new Set<string>();
    for (const plan of containerPlans) {
      for (const target of plan.docker?.containers ?? []) {
        const name = normalizeContainerName(target.containerName);
        if (name) {
          protectedNames.add(name);
        }
      }
    }
    return containers.filter(
      (c) => !protectedNames.has(normalizeContainerName(c.name)),
    );
  }, [containers, containerPlans]);

  const filteredUnprotected = useMemo(() => {
    const q = filterText.trim().toLowerCase();
    if (!q) return unprotected;
    return unprotected.filter(
      (c) =>
        c.name.toLowerCase().includes(q) ||
        c.composeProject.toLowerCase().includes(q) ||
        c.image.toLowerCase().includes(q),
    );
  }, [unprotected, filterText]);

  const openNewPlanModal = async (initialContainers?: DockerContainer[]) => {
    const { AddPlanModal } = await import("../plans/AddPlanModal");
    showModal(
      <AddPlanModal
        template={null}
        dockerMode
        initialContainers={initialContainers}
      />,
    );
    onClose?.();
  };

  const handleAddContainerToPlan = async (
    container: DockerContainer,
    targetPlan: Plan,
  ) => {
    if (!config) return;
    try {
      const configCopy = clone(ConfigSchema, config);
      const planCopy = configCopy.plans.find((p) => p.id === targetPlan.id);
      if (!planCopy?.docker) return;

      const normalized = normalizeContainerName(container.name);
      const existingNames = new Set(
        planCopy.docker.containers.map((t) =>
          normalizeContainerName(t.containerName),
        ),
      );
      if (existingNames.has(normalized)) {
        onClose?.();
        return;
      }

      const targetJson = targetFromContainer(container);
      planCopy.docker.containers.push(
        create(DockerContainerTargetSchema, {
          containerName: normalized,
          composeProject: container.composeProject,
          composeService: container.composeService,
          autoSyncMounts: true,
          cachedDirectPaths: targetJson.cachedDirectPaths ?? [],
        }),
      );

      const updated = await backrestService.setConfig(configCopy);
      setConfig(updated);
      void refreshDockerContainers(true);
      alerts.success(
        m.containers_added_to_plan_success({
          container: container.name,
          plan: targetPlan.id,
        }),
      );
      onClose?.();
    } catch (e: unknown) {
      alerts.error(formatErrorAlert(e, m.settings_error_operation()));
    }
  };

  if (
    (!available || (!configMutable && containers.length === 0)) &&
    containerPlans.length === 0
  ) {
    return null;
  }

  const refreshButton = (
    <IconButton
      variant="ghost"
      size="xs"
      aria-label={m.containers_refresh()}
      title={m.containers_refresh()}
      disabled={loading}
      aria-busy={loading}
      onClick={() => void refreshDockerContainers(true)}
      data-testid="sidebar-containers-refresh"
    >
      <FiRefreshCw />
    </IconButton>
  );

  return (
    <AccordionItem value="containers">
      <AccordionItemTrigger
        px={3}
        py={2}
        borderLeftWidth="3px"
        borderLeftColor="transparent"
        _hover={{ bg: "bg.muted" }}
      >
        <Flex align="center" gap={2} color="fg.muted">
          <SidebarIconSlot>
            <FiBox />
          </SidebarIconSlot>
          <Text
            fontSize="xs"
            fontWeight="semibold"
            textTransform="uppercase"
            letterSpacing="wider"
          >
            {m.app_menu_containers()}
          </Text>
        </Flex>
      </AccordionItemTrigger>
      <AccordionItemContent pb={2}>
        {available && configMutable && (
          <Flex align="center" gap={1} pr={2} mb={1}>
            <Button
              variant="ghost"
              size="sm"
              flex="1"
              justifyContent="flex-start"
              gap={2}
              pl={6}
              pr={2}
              borderRadius={0}
              borderLeftWidth="3px"
              borderLeftColor="transparent"
              fontSize="sm"
              fontWeight="normal"
              _hover={{ bg: "bg.muted" }}
              onClick={() => openNewPlanModal()}
              data-testid="sidebar-add-container-plan"
            >
              <SidebarIconSlot>
                <FiPlus />
              </SidebarIconSlot>
              <Text as="span" fontSize="sm">
                {m.containers_add_plan()}
              </Text>
            </Button>
            {refreshButton}
          </Flex>
        )}

        {containerPlans.map((plan) => {
          const targets = plan.docker?.containers ?? [];
          const containerNames = targets
            .map((t) => normalizeContainerName(t.containerName))
            .filter(Boolean);
          const allMissing =
            available &&
            containerNames.length > 0 &&
            containerNames.every((name) => !containersByName[name]);
          const subtitle = allMissing
            ? m.containers_missing_subtitle()
            : formatContainerCount(targets.length);
          const tooltipContent = containerNames.join(", ") || plan.id;

          const targetRepo = reposById[plan.repo];
          const isRepoPending = Boolean(targetRepo && !targetRepo.guid);
          const sel = create(OpSelectorSchema, {
            originalInstanceKeyid: "",
            planId: plan.id,
            repoGuid: targetRepo?.guid,
          });
          return (
            <SidebarNavRow
              key={plan.id}
              icon={
                isRepoPending ? (
                  <PendingResourceIcon />
                ) : (
                  <IconForResource selector={sel} />
                )
              }
              label={plan.id}
              subtitle={subtitle}
              tooltipContent={tooltipContent}
              active={isActive(`/plan/${plan.id}`)}
              onClick={() => onNav(`/plan/${plan.id}`)}
              onEdit={async () => {
                const { AddPlanModal } = await import("../plans/AddPlanModal");
                showModal(<AddPlanModal template={plan} dockerMode />);
                onClose?.();
              }}
              editIcon={!configMutable ? <FiEye /> : undefined}
              editLabel={
                configMutable
                  ? m.containers_edit_backup()
                  : m.app_menu_view_plan()
              }
              testId={`sidebar-item-container-${plan.id}`}
            />
          );
        })}

        {!available && containerPlans.length > 0 && (
          <Flex
            align="center"
            justify="space-between"
            gap={1}
            pl={6}
            pr={2}
            py={1}
          >
            <Text
              fontSize="xs"
              color="fg.muted"
              data-testid="sidebar-docker-unavailable"
            >
              {error
                ? m.containers_daemon_error({ error })
                : m.containers_daemon_unreachable()}
            </Text>
            {refreshButton}
          </Flex>
        )}

        {available &&
          !configMutable &&
          unprotected.length === 0 &&
          containerPlans.length > 0 && (
            <Flex
              align="center"
              justify="space-between"
              gap={1}
              pl={6}
              pr={2}
              py={1}
            >
              <Text fontSize="xs" color="fg.muted">
                {m.containers_unprotected_count({ count: 0 })}
              </Text>
              {refreshButton}
            </Flex>
          )}

        {unprotected.length > 0 && (
          <Box mt={containerPlans.length > 0 ? 1 : 0}>
            <Flex align="center" gap={1} pr={!configMutable && available ? 2 : 0}>
              <chakra.button
                type="button"
                aria-expanded={showUnprotected}
                data-testid="sidebar-unprotected-toggle"
                display="flex"
                alignItems="center"
                flex="1"
                minW={0}
                pl={6}
                pr={3}
                py={1.5}
                borderLeftWidth="3px"
                borderLeftColor="transparent"
                bg="transparent"
                border={0}
                textAlign="left"
                cursor="pointer"
                color="fg.muted"
                fontSize="xs"
                _hover={{ bg: "bg.muted", color: "fg" }}
                onClick={() => setShowUnprotected((prev) => !prev)}
              >
                <Box
                  transform={showUnprotected ? "rotate(90deg)" : undefined}
                  transition="transform 0.2s"
                  display="inline-flex"
                  alignItems="center"
                  mr={1.5}
                  flexShrink={0}
                >
                  <FiChevronRight size={13} />
                </Box>
                <Text>
                  {m.containers_unprotected_count({ count: unprotected.length })}
                </Text>
              </chakra.button>
              {!configMutable && available && refreshButton}
            </Flex>

            {showUnprotected && (
              <Box>
                {unprotected.length > 8 && (
                  <Box pl={9} pr={3} py={1}>
                    <Input
                      size="xs"
                      value={filterText}
                      onChange={(e) => setFilterText(e.target.value)}
                      placeholder={m.containers_filter_placeholder()}
                      data-testid="sidebar-unprotected-filter"
                    />
                  </Box>
                )}
                {filteredUnprotected.map((c) => {
                  const isRunning = c.state === "running";
                  const rowButton = (onClick?: () => void) => (
                    <chakra.button
                      key={c.id || c.name}
                      type="button"
                      data-testid={`sidebar-unprotected-container-${c.name}`}
                      display="flex"
                      alignItems="center"
                      gap={2}
                      w="full"
                      minW={0}
                      pl={12}
                      pr={3}
                      py={1}
                      bg="transparent"
                      border={0}
                      textAlign="left"
                      disabled={!configMutable}
                      cursor={configMutable ? "pointer" : "default"}
                      opacity={configMutable ? 1 : 0.7}
                      _hover={configMutable ? { bg: "bg.muted" } : undefined}
                      onClick={onClick}
                    >
                      <Box
                        w="7px"
                        h="7px"
                        borderRadius="full"
                        bg={isRunning ? "green.500" : "gray.400"}
                        flexShrink={0}
                      />
                      <Box flex="1" minW={0} overflow="hidden">
                        <Text
                          fontSize="sm"
                          overflow="hidden"
                          textOverflow="ellipsis"
                          whiteSpace="nowrap"
                          title={c.name}
                        >
                          {c.name}
                        </Text>
                        {c.composeProject && (
                          <Text
                            fontSize="xs"
                            color="fg.muted"
                            overflow="hidden"
                            textOverflow="ellipsis"
                            whiteSpace="nowrap"
                            title={c.composeProject}
                          >
                            {c.composeProject}
                          </Text>
                        )}
                      </Box>
                    </chakra.button>
                  );

                  if (!configMutable) {
                    return rowButton();
                  }

                  if (containerPlans.length === 0) {
                    return rowButton(() => void openNewPlanModal([c]));
                  }

                  return (
                    <MenuRoot key={c.id || c.name}>
                      <MenuTrigger asChild>{rowButton()}</MenuTrigger>
                      <MenuContent>
                        {containerPlans.map((plan) => (
                          <MenuItem
                            key={plan.id}
                            value={`add-to-${plan.id}`}
                            data-testid={`sidebar-add-to-plan-${c.name}-${plan.id}`}
                            onClick={() =>
                              void handleAddContainerToPlan(c, plan)
                            }
                          >
                            {m.containers_add_to_plan({ plan: plan.id })}
                          </MenuItem>
                        ))}
                        <MenuSeparator />
                        <MenuItem
                          value="new-container-plan"
                          data-testid={`sidebar-new-plan-for-${c.name}`}
                          onClick={() => void openNewPlanModal([c])}
                        >
                          {m.containers_new_plan()}
                        </MenuItem>
                      </MenuContent>
                    </MenuRoot>
                  );
                })}
              </Box>
            )}
          </Box>
        )}
      </AccordionItemContent>
    </AccordionItem>
  );
};
