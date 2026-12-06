import React, {
  Suspense,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import {
  FiCalendar,
  FiDatabase,
  FiPlus,
  FiCheckCircle,
  FiAlertTriangle,
  FiSettings,
  FiLoader,
  FiServer,
  FiEdit2,
  FiMenu,
  FiHome,
  FiChevronRight,
} from "react-icons/fi";

import {
  Box,
  Flex,
  Button,
  Text,
  Spinner,
  IconButton,
  chakra,
} from "@chakra-ui/react";
import { Tooltip } from "../components/ui/tooltip";
import { keyframes } from "@emotion/react";

import {
  AccordionRoot,
  AccordionItem,
  AccordionItemTrigger,
  AccordionItemContent,
} from "../components/ui/accordion";
import {
  DrawerBackdrop,
  DrawerBody,
  DrawerCloseTrigger,
  DrawerContent,
  DrawerHeader,
  DrawerRoot,
  DrawerTitle,
  DrawerTrigger,
} from "../components/ui/drawer";
import { Config, Plan, Repo } from "../../gen/ts/v1/config_pb";
import { alerts } from "../components/common/Alerts";
import { useShowModal } from "../components/common/ModalManager";
import { StatusBanner } from "../components/common/StatusBanner";
import { uiBuildVersion } from "../state/buildcfg";
import { ActivityBar } from "../components/layout/ActivityBar";
import { OperationStatus } from "../../gen/ts/v1/operations_pb";
import { useResourceStatus } from "../api/resourceStatus";
import LogoSvg from "../../assets/logo.svg";
import { keyBy } from "../lib/util";
import { Code } from "@connectrpc/connect";
import { LoginModal } from "../features/auth/LoginModal";
import { backrestService, syncStateService, setAuthToken } from "../api/client";
import { useConfig } from "./provider";
import { shouldShowSettings } from "../state/configutil";
import { OpSelector, OpSelectorSchema } from "../../gen/ts/v1/service_pb";
import { colorForStatus } from "../api/flowDisplayAggregator";
import {
  Route,
  Routes,
  useNavigate,
  useParams,
  useLocation,
} from "react-router";
import { MainContentAreaTemplate } from "../components/layout/MainContentArea";
import { create } from "@bufbuild/protobuf";
import {
  PeerState,
  PlanMetadata,
  RepoMetadata,
  SetRemoteClientConfigRequestSchema,
} from "../../gen/ts/v1sync/syncservice_pb";
import { useSyncStates } from "../state/peerStates";
import * as m from "../paraglide/messages";
import { Link } from "../components/ui/link";
import { EmptyState } from "../components/ui/empty-state";
import { ColorModeButton } from "../components/ui/color-mode";

const spin = keyframes`
  from { transform: rotate(0deg); }
  to { transform: rotate(360deg); }
`;

const SummaryDashboard = React.lazy(() =>
  import("../features/dashboard/SummaryDashboard").then((m) => ({
    default: m.SummaryDashboard,
  })),
);

const GettingStartedGuide = React.lazy(() =>
  import("../features/dashboard/GettingStartedGuide").then((m) => ({
    default: m.GettingStartedGuide,
  })),
);

const PlanView = React.lazy(() =>
  import("../features/plans/PlanView").then((m) => ({
    default: m.PlanView,
  })),
);

const RepoView = React.lazy(() =>
  import("../features/repositories/RepoView").then((m) => ({
    default: m.RepoView,
  })),
);

const SelectorView = React.lazy(() =>
  import("../features/repositories/SelectorView").then((m) => ({
    default: m.SelectorView,
  })),
);

// Wrappers for consistent views with breadcrumbs and error handling
const RepoViewContainer = () => {
  const { repoId } = useParams();
  const [config] = useConfig();

  if (!config) {
    return (
      <Box p={10}>
        <Spinner />
      </Box>
    );
  }

  const repo = config.repos.find((r) => r.id === repoId);

  return (
    <MainContentAreaTemplate
      breadcrumbs={[{ title: m.app_breadcrumb_repo() }, { title: repoId! }]}
      key={repoId}
    >
      {repo ? (
        <>
          {repo.originInstanceId && (
            <StatusBanner status="info" mb={4}>
              {(() => {
                const origin = repo.originInstanceId;
                const text = m.app_remote_repo_info({ origin }) as string;
                const [before, ...rest] = text.split(origin);
                return (
                  <>
                    {before}
                    <strong>{origin}</strong>
                    {rest.join(origin)}
                  </>
                );
              })()}
            </StatusBanner>
          )}
          <RepoView repo={repo} />
        </>
      ) : (
        <EmptyState title={m.app_repo_not_found({ repoId: repoId || "" })} />
      )}
    </MainContentAreaTemplate>
  );
};

const RemoteRepoViewContainer = () => {
  const { peerInstanceId, repoId } = useParams();
  const peerStates = useSyncStates();

  // Peer state is used to find the right repo
  const peerState = peerStates.find(
    (state) => state.peerInstanceId === peerInstanceId,
  );
  const peerRepo = (peerState?.knownRepos || []).find((r) => r.id === repoId);

  return (
    <MainContentAreaTemplate
      breadcrumbs={[
        { title: m.peer_default_name() },
        { title: peerInstanceId || m.app_unknown_peer() },
        { title: m.app_breadcrumb_repo() },
        { title: repoId || m.app_unknown_repo() },
      ]}
      key={`${peerInstanceId}-${repoId}`}
    >
      {peerRepo ? (
        <SelectorView
          title={m.app_remote_repo_title({ id: peerRepo.id })}
          sel={create(OpSelectorSchema, {
            originalInstanceKeyid: peerState?.peerKeyid,
            repoGuid: peerRepo.guid,
          })}
        />
      ) : (
        <EmptyState title={m.app_repo_not_found({ repoId: repoId || "" })} />
      )}
    </MainContentAreaTemplate>
  );
};

const RemotePlanViewContainer = () => {
  const { peerInstanceId, planId } = useParams();
  const peerStates = useSyncStates();

  const peerState = peerStates.find(
    (state) => state.peerInstanceId === peerInstanceId,
  );
  const peerPlan = (peerState?.knownPlans || []).find((p) => p.id === planId);

  return (
    <MainContentAreaTemplate
      breadcrumbs={[
        { title: m.peer_default_name() },
        { title: peerInstanceId || m.app_unknown_peer() },
        { title: m.app_breadcrumb_plan() },
        { title: planId || "" },
      ]}
      key={`${peerInstanceId}-${planId}`}
    >
      {peerPlan ? (
        <SelectorView
          title={peerPlan.id}
          sel={create(OpSelectorSchema, {
            originalInstanceKeyid: peerState?.peerKeyid,
            planId: peerPlan.id,
          })}
        />
      ) : (
        <EmptyState title={m.app_plan_not_found({ planId: planId || "" })} />
      )}
    </MainContentAreaTemplate>
  );
};

const PlanViewContainer = () => {
  const { planId } = useParams();
  const [config] = useConfig();

  if (!config) {
    return (
      <Box p={10}>
        <Spinner />
      </Box>
    );
  }

  const plan = config.plans.find((p) => p.id === planId);
  return (
    <MainContentAreaTemplate
      breadcrumbs={[{ title: m.app_breadcrumb_plan() }, { title: planId! }]}
      key={planId}
    >
      {plan ? (
        <PlanView plan={plan} />
      ) : (
        <EmptyState title={m.app_plan_not_found({ planId: planId || "" })} />
      )}
    </MainContentAreaTemplate>
  );
};

const SidebarIconSlot = ({ children }: { children: React.ReactNode }) => (
  <Box
    as="span"
    display="inline-flex"
    alignItems="center"
    justifyContent="center"
    w="18px"
    flexShrink={0}
  >
    {children}
  </Box>
);

const SidebarNavRow = ({
  pl = 6,
  icon,
  typeLabel,
  label,
  subtitle,
  tooltipContent,
  active,
  onClick,
  onEdit,
  editLabel,
  testId,
}: {
  pl?: number;
  icon: React.ReactNode;
  typeLabel?: string;
  label: string;
  subtitle?: string;
  tooltipContent?: React.ReactNode;
  active: boolean;
  onClick: () => void;
  onEdit?: (e: React.MouseEvent) => void;
  editLabel?: string;
  testId?: string;
}) => {
  const labelContent = (
    <Box flex="1" minW={0} overflow="hidden" userSelect="none">
      <Text
        fontSize="sm"
        fontWeight={active ? "semibold" : "normal"}
        overflow="hidden"
        textOverflow="ellipsis"
        whiteSpace="nowrap"
        title={tooltipContent ? undefined : label}
      >
        {label}
      </Text>
      {subtitle && (
        <Text
          fontSize="xs"
          color="fg.muted"
          overflow="hidden"
          textOverflow="ellipsis"
          whiteSpace="nowrap"
          title={tooltipContent ? undefined : subtitle}
        >
          {subtitle}
        </Text>
      )}
    </Box>
  );

  return (
    <Flex
      align="center"
      w="full"
      minW={0}
      pl={pl}
      pr={3}
      gap={1}
      borderLeftWidth="3px"
      borderLeftColor={active ? "blue.500" : "transparent"}
      bg={active ? "bg.emphasized" : "transparent"}
      _hover={{ bg: active ? "bg.emphasized" : "bg.muted" }}
      className="group"
      data-testid={testId}
    >
      <chakra.button
        type="button"
        display="flex"
        alignItems="center"
        gap={2}
        flex="1"
        minW={0}
        py={1.5}
        bg="transparent"
        border={0}
        textAlign="left"
        cursor="pointer"
        onClick={onClick}
        aria-current={active ? "page" : undefined}
      >
        <SidebarIconSlot>{icon}</SidebarIconSlot>
        {typeLabel && (
          <Text color="fg.muted" fontSize="xs" flexShrink={0}>
            {typeLabel}
          </Text>
        )}
        {tooltipContent ? (
          <Tooltip content={tooltipContent}>{labelContent}</Tooltip>
        ) : (
          labelContent
        )}
      </chakra.button>
      {onEdit && (
        <Box
          flexShrink={0}
          opacity={{ base: 0.75, lg: 0 }}
          _groupHover={{ opacity: 1 }}
          _focusWithin={{ opacity: 1 }}
          transition="opacity 0.2s"
        >
          <IconButton
            size="xs"
            variant="ghost"
            aria-label={editLabel}
            title={editLabel}
            onClick={onEdit}
          >
            <FiEdit2 />
          </IconButton>
        </Box>
      )}
    </Flex>
  );
};

const PeerNavItem = ({
  icon,
  typeLabel,
  name,
  active,
  onClick,
  onEdit,
  editLabel,
  testId,
}: {
  icon: React.ReactNode;
  typeLabel: string;
  name: string;
  active: boolean;
  onClick: () => void;
  onEdit?: (e: React.MouseEvent) => void;
  editLabel?: string;
  testId?: string;
}) => (
  <SidebarNavRow
    pl={10}
    icon={icon}
    typeLabel={typeLabel}
    label={name}
    tooltipContent={name}
    active={active}
    onClick={onClick}
    onEdit={onEdit}
    editLabel={editLabel}
    testId={testId}
  />
);

const PeerInstanceSection = ({
  peerState,
  sel,
  remoteConfig,
  isActive,
  handleNav,
  handleRemoteRepoEdit,
  handleRemotePlanEdit,
}: {
  peerState: PeerState;
  sel: OpSelector;
  remoteConfig: PeerState["remoteConfig"];
  isActive: (path: string) => boolean;
  handleNav: (path: string) => void;
  handleRemoteRepoEdit: (repo: Repo) => void;
  handleRemotePlanEdit: (plan: Plan) => void;
}) => {
  const [expanded, setExpanded] = useState(false);

  return (
    <Box mb={2}>
      <chakra.button
        type="button"
        aria-expanded={expanded}
        display="flex"
        alignItems="center"
        gap={2}
        w="full"
        minW={0}
        pl={6}
        pr={3}
        py={1.5}
        border={0}
        borderLeftWidth="3px"
        borderLeftColor="transparent"
        bg="transparent"
        textAlign="left"
        cursor="pointer"
        _hover={{ bg: "bg.muted" }}
        onClick={() => setExpanded((prev) => !prev)}
      >
        <Box
          transform={expanded ? "rotate(90deg)" : undefined}
          transition="transform 0.2s"
          display="inline-flex"
          alignItems="center"
          flexShrink={0}
        >
          <FiChevronRight size={14} />
        </Box>
        <SidebarIconSlot>
          <IconForResource selector={sel} />
        </SidebarIconSlot>
        <Text
          fontWeight="medium"
          fontSize="sm"
          flex="1"
          minW={0}
          overflow="hidden"
          textOverflow="ellipsis"
          whiteSpace="nowrap"
          title={peerState.peerInstanceId}
        >
          {peerState.peerInstanceId}
        </Text>
      </chakra.button>

      {expanded && (
        <>
          {peerState.knownRepos.map((repo: RepoMetadata) => {
            const repoPath = `/peer/${peerState.peerInstanceId}/repo/${repo.id}`;
            const editableRepo = remoteConfig?.repos?.find(
              (r: Repo) => r.guid === repo.guid,
            );
            return (
              <PeerNavItem
                key={repo.guid}
                icon={
                  <IconForResource
                    selector={create(OpSelectorSchema, {
                      originalInstanceKeyid: peerState.peerKeyid,
                      repoGuid: repo.guid,
                    })}
                  />
                }
                typeLabel="repo"
                name={repo.id}
                active={isActive(repoPath)}
                onClick={() => handleNav(repoPath)}
                onEdit={
                  editableRepo
                    ? () => handleRemoteRepoEdit(editableRepo)
                    : undefined
                }
                editLabel={m.app_menu_edit_repo()}
                testId={`sidebar-item-peer-${peerState.peerInstanceId}-repo-${repo.id}`}
              />
            );
          })}

          {peerState.knownPlans.map((planMeta: PlanMetadata) => {
            const planPath = `/peer/${peerState.peerInstanceId}/plan/${planMeta.id}`;
            const editablePlan = remoteConfig?.plans?.find(
              (p: Plan) => p.id === planMeta.id,
            );
            return (
              <PeerNavItem
                key={planMeta.id}
                icon={
                  <IconForResource
                    selector={create(OpSelectorSchema, {
                      originalInstanceKeyid: peerState.peerKeyid,
                      planId: planMeta.id,
                    })}
                  />
                }
                typeLabel="plan"
                name={planMeta.id}
                active={isActive(planPath)}
                onClick={() => handleNav(planPath)}
                onEdit={
                  editablePlan
                    ? () => handleRemotePlanEdit(editablePlan)
                    : undefined
                }
                editLabel={m.app_menu_edit_plan()}
                testId={`sidebar-item-peer-${peerState.peerInstanceId}-plan-${planMeta.id}`}
              />
            );
          })}
        </>
      )}
    </Box>
  );
};

const SidebarPlanItem = React.memo(
  ({
    plan,
    repoGuid,
    active,
    onNav,
    onEdit,
  }: {
    plan: Plan;
    repoGuid: string | undefined;
    active: boolean;
    onNav: (path: string) => void;
    onEdit: (plan: Plan) => void;
  }) => {
    const sel = useMemo(
      () =>
        create(OpSelectorSchema, {
          originalInstanceKeyid: "",
          planId: plan.id,
          repoGuid: repoGuid,
        }),
      [plan.id, repoGuid],
    );
    const planPath = `/plan/${plan.id}`;
    return (
      <SidebarNavRow
        icon={<IconForResource selector={sel} />}
        label={plan.id}
        tooltipContent={plan.id}
        active={active}
        onClick={() => onNav(planPath)}
        onEdit={() => onEdit(plan)}
        editLabel={m.app_menu_edit_plan()}
        testId={`sidebar-item-plan-${plan.id}`}
      />
    );
  },
);

const SidebarRepoItem = React.memo(
  ({
    repo,
    instanceId,
    active,
    onNav,
    onEdit,
  }: {
    repo: Repo;
    instanceId: string;
    active: boolean;
    onNav: (path: string) => void;
    onEdit: (repo: Repo) => void;
  }) => {
    const sel = useMemo(
      () =>
        create(OpSelectorSchema, {
          instanceId: instanceId,
          repoGuid: repo.guid,
        }),
      [instanceId, repo.guid],
    );
    const repoPath = `/repo/${repo.id}`;
    return (
      <SidebarNavRow
        icon={<IconForResource selector={sel} />}
        label={repo.id}
        subtitle={repo.originInstanceId || undefined}
        tooltipContent={repo.uri}
        active={active}
        onClick={() => onNav(repoPath)}
        onEdit={() => onEdit(repo)}
        editLabel={m.app_menu_edit_repo()}
        testId={`sidebar-item-repo-${repo.id}`}
      />
    );
  },
);

export const SidebarContent = ({ onClose }: { onClose?: () => void }) => {
  const [config] = useConfig();
  const peerStates = useSyncStates();
  const showModal = useShowModal();
  const navigate = useNavigate();
  const location = useLocation();

  const handleNav = (path: string) => {
    navigate(path);
    onClose?.();
  };

  const isActive = (path: string) => location.pathname === path;

  const reposById = useMemo(
    () => (config ? keyBy(config.repos, (r) => r.id) : {}),
    [config?.repos],
  );

  // Replicate getSidenavItems functionality with Chakra components
  if (!config) return null;

  const configPlans = config.plans || [];
  const localRepos = (config.repos || []).filter((r) => !r.originInstanceId);
  const remoteRepos = (config.repos || []).filter((r) => !!r.originInstanceId);
  const authorizedClientKeyids = new Set(
    (config.multihost?.authorizedClients || []).map((c) => c.keyid),
  );
  const authorizedPeerStates = peerStates.filter((peerState) =>
    authorizedClientKeyids.has(peerState.peerKeyid),
  );

  return (
    <Flex
      direction="column"
      w="full"
      minW={0}
      h="full"
      overflow="hidden"
      overflowX="hidden"
      data-testid="sidebar-content"
    >
      <Box flex="1" minW={0} overflowY="auto" overflowX="hidden" py={2}>
        <AccordionRoot
          multiple
          defaultValue={["plans", "repos", "authorized-clients"]}
          variant="plain"
          lazyMount
          w="full"
        >
          {/* DASHBOARD */}
          <chakra.button
            type="button"
            w="full"
            display="flex"
            alignItems="center"
            gap={2}
            textAlign="left"
            border={0}
            borderLeftWidth="3px"
            borderLeftColor={isActive("/") ? "blue.500" : "transparent"}
            cursor="pointer"
            onClick={() => handleNav("/")}
            aria-current={isActive("/") ? "page" : undefined}
            px={3}
            py={2}
            bg={isActive("/") ? "bg.emphasized" : "transparent"}
            fontSize="sm"
            fontWeight={isActive("/") ? "semibold" : "normal"}
            _hover={{ bg: isActive("/") ? "bg.emphasized" : "bg.muted" }}
            userSelect="none"
          >
            <SidebarIconSlot>
              <FiHome />
            </SidebarIconSlot>
            <Text
              fontSize="sm"
              fontWeight={isActive("/") ? "semibold" : "normal"}
            >
              {m.app_menu_dashboard()}
            </Text>
          </chakra.button>

          {/* PLANS SECTION */}
          <AccordionItem value="plans">
            <AccordionItemTrigger
              px={3}
              py={2}
              borderLeftWidth="3px"
              borderLeftColor="transparent"
              _hover={{ bg: "bg.muted" }}
            >
              <Flex align="center" gap={2} color="fg.muted">
                <SidebarIconSlot>
                  <FiCalendar />
                </SidebarIconSlot>
                <Text
                  fontSize="xs"
                  fontWeight="semibold"
                  textTransform="uppercase"
                  letterSpacing="wider"
                >
                  {m.app_menu_plans()}
                </Text>
              </Flex>
            </AccordionItemTrigger>
            <AccordionItemContent pb={2}>
              <Button
                variant="ghost"
                size="sm"
                width="full"
                justifyContent="flex-start"
                gap={2}
                pl={6}
                pr={3}
                mb={1}
                borderRadius={0}
                borderLeftWidth="3px"
                borderLeftColor="transparent"
                fontSize="sm"
                fontWeight="normal"
                _hover={{ bg: "bg.muted" }}
                onClick={async () => {
                  const { AddPlanModal } =
                    await import("../features/plans/AddPlanModal");
                  showModal(<AddPlanModal template={null} />);
                  onClose?.();
                }}
                data-testid="sidebar-add-plan"
              >
                <SidebarIconSlot>
                  <FiPlus />
                </SidebarIconSlot>
                <Text as="span" fontSize="sm">
                  {m.app_menu_add_plan()}
                </Text>
              </Button>
              {configPlans.map((plan) => (
                <SidebarPlanItem
                  key={plan.id}
                  plan={plan}
                  repoGuid={reposById[plan.repo]?.guid}
                  active={isActive(`/plan/${plan.id}`)}
                  onNav={handleNav}
                  onEdit={async (plan) => {
                    const { AddPlanModal } =
                      await import("../features/plans/AddPlanModal");
                    showModal(<AddPlanModal template={plan} />);
                    onClose?.();
                  }}
                />
              ))}
            </AccordionItemContent>
          </AccordionItem>

          {/* REPOS SECTION */}
          <AccordionItem value="repos">
            <AccordionItemTrigger
              px={3}
              py={2}
              borderLeftWidth="3px"
              borderLeftColor="transparent"
              _hover={{ bg: "bg.muted" }}
            >
              <Flex align="center" gap={2} color="fg.muted">
                <SidebarIconSlot>
                  <FiDatabase />
                </SidebarIconSlot>
                <Text
                  fontSize="xs"
                  fontWeight="semibold"
                  textTransform="uppercase"
                  letterSpacing="wider"
                >
                  {m.app_menu_repos()}
                </Text>
              </Flex>
            </AccordionItemTrigger>
            <AccordionItemContent pb={2}>
              <Button
                variant="ghost"
                size="sm"
                width="full"
                justifyContent="flex-start"
                gap={2}
                pl={6}
                pr={3}
                mb={1}
                borderRadius={0}
                borderLeftWidth="3px"
                borderLeftColor="transparent"
                fontSize="sm"
                fontWeight="normal"
                _hover={{ bg: "bg.muted" }}
                onClick={async () => {
                  const { AddRepoModal } =
                    await import("../features/repositories/AddRepoModal");
                  showModal(<AddRepoModal template={null} />);
                  onClose?.();
                }}
                data-testid="sidebar-add-repo"
              >
                <SidebarIconSlot>
                  <FiPlus />
                </SidebarIconSlot>
                <Text as="span" fontSize="sm">
                  {m.app_menu_add_repo()}
                </Text>
              </Button>
              {localRepos.map((repo) => (
                <SidebarRepoItem
                  key={repo.id}
                  repo={repo}
                  instanceId={config.instance}
                  active={isActive(`/repo/${repo.id}`)}
                  onNav={handleNav}
                  onEdit={async (repo) => {
                    const { AddRepoModal } =
                      await import("../features/repositories/AddRepoModal");
                    showModal(<AddRepoModal template={repo} />);
                    onClose?.();
                  }}
                />
              ))}
              {remoteRepos.length > 0 && (
                <>
                  <Text
                    fontSize="xs"
                    fontWeight="semibold"
                    textTransform="uppercase"
                    letterSpacing="wider"
                    color="fg.muted"
                    pl={6}
                    pr={3}
                    pt={2}
                    pb={1}
                  >
                    {m.app_remote()}
                  </Text>
                  {remoteRepos.map((repo) => (
                    <SidebarRepoItem
                      key={repo.id}
                      repo={repo}
                      instanceId={config.instance}
                      active={isActive(`/repo/${repo.id}`)}
                      onNav={handleNav}
                      onEdit={async (repo) => {
                        const { AddRepoModal } =
                          await import("../features/repositories/AddRepoModal");
                        showModal(<AddRepoModal template={repo} />);
                        onClose?.();
                      }}
                    />
                  ))}
                </>
              )}
            </AccordionItemContent>
          </AccordionItem>

          {/* REMOTE INSTANCES / AUTHORIZED CLIENTS */}
          {config.multihost?.authorizedClients?.length ? (
            <AccordionItem value="authorized-clients">
              <AccordionItemTrigger
                px={3}
                py={2}
                borderLeftWidth="3px"
                borderLeftColor="transparent"
                _hover={{ bg: "bg.muted" }}
              >
                <Flex align="center" gap={2} color="fg.muted">
                  <SidebarIconSlot>
                    <FiServer />
                  </SidebarIconSlot>
                  <Text
                    fontSize="xs"
                    fontWeight="semibold"
                    textTransform="uppercase"
                    letterSpacing="wider"
                  >
                    {m.app_menu_remote_instances()}
                  </Text>
                </Flex>
              </AccordionItemTrigger>
              <AccordionItemContent pb={2}>
                {authorizedPeerStates.map((peerState) => {
                  const sel = create(OpSelectorSchema, {
                    originalInstanceKeyid: peerState.peerKeyid,
                  });

                  const remoteConfig = peerState.remoteConfig;

                  const handleRemoteRepoEdit = async (repo: Repo) => {
                    const { AddRepoModal } =
                      await import("../features/repositories/AddRepoModal");
                    showModal(
                      <AddRepoModal
                        template={repo}
                        onSaveOverride={async (updatedRepo) => {
                          await syncStateService.setRemoteClientConfig(
                            create(SetRemoteClientConfigRequestSchema, {
                              peerKeyid: peerState.peerKeyid,
                              repos: [updatedRepo],
                            }),
                          );
                          alerts.success(m.app_remote_repo_updated());
                        }}
                      />,
                    );
                    onClose?.();
                  };

                  const handleRemotePlanEdit = async (plan: Plan) => {
                    const { AddPlanModal } =
                      await import("../features/plans/AddPlanModal");
                    showModal(
                      <AddPlanModal
                        template={plan}
                        onSaveOverride={async (updatedPlan) => {
                          await syncStateService.setRemoteClientConfig(
                            create(SetRemoteClientConfigRequestSchema, {
                              peerKeyid: peerState.peerKeyid,
                              plans: [updatedPlan],
                            }),
                          );
                          alerts.success(m.app_remote_plan_updated());
                        }}
                      />,
                    );
                    onClose?.();
                  };

                  return (
                    <PeerInstanceSection
                      key={peerState.peerKeyid}
                      peerState={peerState}
                      sel={sel}
                      remoteConfig={remoteConfig}
                      isActive={isActive}
                      handleNav={handleNav}
                      handleRemoteRepoEdit={handleRemoteRepoEdit}
                      handleRemotePlanEdit={handleRemotePlanEdit}
                    />
                  );
                })}
              </AccordionItemContent>
            </AccordionItem>
          ) : null}
        </AccordionRoot>
      </Box>

      {/* PINNED SETTINGS FOOTER */}
      <Box flexShrink={0} borderTopWidth="1px" borderColor="border" py={1.5}>
        <Button
          variant="ghost"
          size="sm"
          width="full"
          justifyContent="flex-start"
          px={3}
          borderLeftWidth="3px"
          borderLeftColor="transparent"
          borderRadius={0}
          gap={2}
          fontSize="sm"
          fontWeight="normal"
          onClick={async () => {
            const { SettingsModal } =
              await import("../features/settings/SettingsModal");
            showModal(<SettingsModal />);
            onClose?.();
          }}
        >
          <SidebarIconSlot>
            <FiSettings />
          </SidebarIconSlot>
          {m.app_menu_settings()}
        </Button>
      </Box>
    </Flex>
  );
};

export const Sidebar = () => {
  return (
    <Box
      w="280px"
      minW="280px"
      maxW="280px"
      bg="bg.panel"
      borderRightWidth="1px"
      borderColor="border"
      h="full"
      overflow="hidden"
      flexShrink={0}
      display={{ base: "none", lg: "block" }}
      data-testid="sidebar"
    >
      <SidebarContent />
    </Box>
  );
};

export const App: React.FC = () => {
  const navigate = useNavigate();
  const [config] = useConfig();

  return (
    <Flex direction="column" h="100vh">
      {/* HEADER */}
      <Flex
        as="header"
        align="center"
        px={4}
        h="60px"
        bg="#1b232c" // Maintain original brand color
        color="white"
        flexShrink={0}
      >
        <Box display={{ base: "block", lg: "none" }} mr={2}>
          <MobileNavTrigger />
        </Box>
        <chakra.button
          type="button"
          display="inline-flex"
          alignItems="center"
          bg="transparent"
          border={0}
          p={0}
          cursor="pointer"
          onClick={() => navigate("/")}
          mr={4}
        >
          <img
            src={LogoSvg}
            alt="Backrest"
            style={{ height: "28px", display: "block" }}
          />
        </chakra.button>

        <Flex align="center" gap={4} minW={0}>
          <Link
            href="https://github.com/garethgeorge/backrest"
            target="_blank"
            color="whiteAlpha.800"
            fontSize="xs"
            display={{ base: "none", lg: "block" }}
          >
            {uiBuildVersion}
          </Link>
          <Box fontSize="xs" minW={0}>
            <ActivityBar />
          </Box>
        </Flex>

        <Flex ml="auto" align="center" gap={4}>
          <Text
            fontSize="xs"
            color="whiteAlpha.700"
            display={{ base: "none", lg: "block" }}
          >
            {config && config.instance ? config.instance : undefined}
          </Text>
          <ColorModeButton color="white" />
          {config && !config.auth?.disabled && (
            <Button
              variant="ghost"
              size="sm"
              color="white"
              _hover={{ bg: "whiteAlpha.200" }}
              onClick={() => {
                setAuthToken("");
                window.location.reload();
              }}
            >
              {m.app_logout()}
            </Button>
          )}
        </Flex>
      </Flex>

      {/* MAIN LAYOUT */}
      <Flex flex="1" overflow="hidden">
        {/* SIDEBAR */}
        <Sidebar />

        {/* CONTENT AREA */}
        <Box flex="1" minW={0} overflowY="auto" bg="bg.canvas">
          <AuthenticationBoundary>
            <Suspense
              fallback={
                <Box p={10}>
                  <Spinner />
                </Box>
              }
            >
              <Routes>
                <Route
                  path="/"
                  element={
                    <MainContentAreaTemplate
                      breadcrumbs={[{ title: m.app_breadcrumb_summary() }]}
                    >
                      <SummaryDashboard />
                    </MainContentAreaTemplate>
                  }
                />
                <Route
                  path="/getting-started"
                  element={
                    <MainContentAreaTemplate
                      breadcrumbs={[
                        { title: m.app_breadcrumb_getting_started() },
                      ]}
                    >
                      <GettingStartedGuide />
                    </MainContentAreaTemplate>
                  }
                />
                <Route path="/plan/:planId" element={<PlanViewContainer />} />
                <Route path="/repo/:repoId" element={<RepoViewContainer />} />
                <Route
                  path="/peer/:peerInstanceId/repo/:repoId"
                  element={<RemoteRepoViewContainer />}
                />
                <Route
                  path="/peer/:peerInstanceId/plan/:planId"
                  element={<RemotePlanViewContainer />}
                />
                <Route
                  path="/*"
                  element={
                    <MainContentAreaTemplate breadcrumbs={[]}>
                      <EmptyState
                        title="404"
                        description={m.app_page_not_found()}
                      />
                    </MainContentAreaTemplate>
                  }
                />
              </Routes>
            </Suspense>
          </AuthenticationBoundary>
        </Box>
      </Flex>
    </Flex>
  );
};

const MobileNavTrigger = () => {
  const [open, setOpen] = useState(false);
  return (
    <DrawerRoot
      placement="start"
      open={open}
      onOpenChange={(e) => setOpen(e.open)}
    >
      <DrawerTrigger asChild>
        <IconButton variant="ghost" size="sm" color="white" aria-label={m.app_menu()}>
          <FiMenu />
        </IconButton>
      </DrawerTrigger>
      <DrawerContent>
        <DrawerHeader
          display="flex"
          alignItems="center"
          justifyContent="space-between"
          borderBottomWidth="1px"
          borderColor="border"
          px={4}
          py={3}
        >
          <DrawerTitle>{m.app_menu()}</DrawerTitle>
          <DrawerCloseTrigger position="static" />
        </DrawerHeader>
        <DrawerBody p={0} overflow="hidden">
          <SidebarContent onClose={() => setOpen(false)} />
        </DrawerBody>
      </DrawerContent>
    </DrawerRoot>
  );
};

export const AuthenticationBoundary = ({
  children,
}: {
  children: React.ReactNode;
}) => {
  const [config, setConfig] = useConfig();
  const showModal = useShowModal();
  const [isLoading, setIsLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const abortRef = useRef<AbortController | null>(null);

  // Load the config, retrying transient failures with backoff before giving up.
  // A single slow response — the backend busy during a backup, a backgrounded
  // tab throttling timers, a momentary connection stall — shouldn't drop the
  // whole UI to an error screen that only a full reload recovers from.
  const loadConfig = useCallback(async () => {
    abortRef.current?.abort();
    const controller = new AbortController();
    abortRef.current = controller;
    const { signal } = controller;

    setIsLoading(true);
    setError(null);

    const maxAttempts = 4;
    let lastErr: any = null;
    for (let attempt = 0; attempt < maxAttempts; attempt++) {
      if (signal.aborted) return;
      const attemptController = new AbortController();
      const onParentAbort = () => attemptController.abort();
      signal.addEventListener("abort", onParentAbort, { once: true });

      let timeoutId: ReturnType<typeof setTimeout> | null = null;
      try {
        const timeoutPromise = new Promise<never>((_, reject) => {
          timeoutId = setTimeout(() => {
            attemptController.abort();
            reject(
              new Error(m.app_request_timed_out_backend_may_be_unavailable()),
            );
          }, 10000);
        });
        const config = (await Promise.race([
          backrestService.getConfig({}, { signal: attemptController.signal }),
          timeoutPromise,
        ])) as Config;
        if (signal.aborted) return;
        setConfig(config);
        if (shouldShowSettings(config)) {
          const { SettingsModal } =
            await import("../features/settings/SettingsModal");
          if (signal.aborted) return;
          showModal(<SettingsModal />);
        } else {
          showModal(null);
        }
        setIsLoading(false);
        return;
      } catch (err: any) {
        if (signal.aborted) return;
        lastErr = err;
        if (err.code === Code.Unauthenticated) {
          setIsLoading(false);
          showModal(<LoginModal />);
          return;
        }
        const transient =
          err.code === undefined ||
          err.code === Code.Unavailable ||
          err.code === Code.DeadlineExceeded;
        if (!transient) break;
        if (attempt < maxAttempts - 1) {
          await new Promise<void>((resolve) => {
            if (signal.aborted) return resolve();
            const onAbort = () => {
              clearTimeout(backoffTimer);
              resolve();
            };
            const backoffTimer = setTimeout(() => {
              signal.removeEventListener("abort", onAbort);
              resolve();
            }, 1000 * 2 ** attempt);
            signal.addEventListener("abort", onAbort, { once: true });
          });
        }
      } finally {
        if (timeoutId !== null) clearTimeout(timeoutId);
        signal.removeEventListener("abort", onParentAbort);
      }
    }

    if (signal.aborted) return;
    setIsLoading(false);
    const msg = lastErr?.message || m.app_error_initial_config();
    setError(msg);
    alerts.error(msg, 0);
  }, [setConfig, showModal]);

  useEffect(() => {
    void loadConfig();
    return () => {
      abortRef.current?.abort();
    };
  }, [loadConfig]);

  if (isLoading) {
    return (
      <Box p={10} display="flex" justifyContent="center">
        <Spinner size="xl" />
      </Box>
    );
  }

  if (error && !config) {
    return (
      <EmptyState
        title={m.app_failed_to_load_configuration()}
        description={error}
        icon={<FiAlertTriangle />}
      >
        <Button onClick={() => loadConfig()}>{m.app_retry()}</Button>
      </EmptyState>
    );
  }

  if (!config) {
    return <></>;
  }

  return <>{children}</>;
};

const IconForResource = React.memo(({ selector }: { selector: OpSelector }) => {
  const status = useResourceStatus(selector);
  return iconForStatus(status);
});

const iconForStatus = (status: OperationStatus) => {
  const color = colorForStatus(status);
  switch (status) {
    case OperationStatus.STATUS_ERROR:
      return <FiAlertTriangle style={{ color }} />;
    case OperationStatus.STATUS_WARNING:
      return <FiAlertTriangle style={{ color }} />; // Using AlertTriangle for warning too
    case OperationStatus.STATUS_INPROGRESS:
      return (
        <Box animation={`${spin} 2s linear infinite`} lineHeight={0}>
          <FiLoader style={{ color }} />
        </Box>
      );
    case OperationStatus.STATUS_UNKNOWN:
      return <FiLoader style={{ color }} />;
    default:
      return <FiCheckCircle style={{ color }} />;
  }
};
