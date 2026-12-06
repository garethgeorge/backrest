import {
  Stack,
  Flex,
  Input,
  Text as CText,
  Grid,
  Code,
  Box,
} from "@chakra-ui/react";
import { EnumSelector, EnumOption } from "../../components/common/EnumSelector";

import React, { useEffect, useState } from "react";
import { useShowModal } from "../../components/common/ModalManager";
import {
  CommandPrefix_CPUNiceLevel,
  CommandPrefix_IONiceLevel,
  Repo,
  RepoSchema,
  Schedule_Clock,
} from "../../../gen/ts/v1/config_pb";
import {
  AddRepoRequestSchema,
  CheckRepoExistsRequestSchema,
  RemoveRepoRequestSchema,
} from "../../../gen/ts/v1/service_pb";
import { URIAutocomplete } from "../../components/common/URIAutocomplete";
import { alerts, formatErrorAlert } from "../../components/common/Alerts";
import { namePattern } from "../../lib/util";
import { backrestService } from "../../api/client";
import { ConfirmButton } from "../../components/common/SpinButton";
import { useConfig } from "../../app/provider";
import {
  ScheduleFormItem,
  ScheduleDefaultsInfrequent,
  ScheduleDefaultsDaily,
} from "../../components/common/ScheduleFormItem";
import { isWindows } from "../../state/buildcfg";
import { create, fromJson, toJson } from "@bufbuild/protobuf";
import * as m from "../../paraglide/messages";
import { Button } from "../../components/ui/button";
import { Field } from "../../components/ui/field";
import { PasswordInput } from "../../components/ui/password-input";
import { NumberInputField } from "../../components/common/NumberInput";
import {
  HooksFormList,
  hooksListTooltipText,
} from "../../components/common/HooksFormList";
import { DynamicList } from "../../components/common/DynamicList";
import {
  DialogActionTrigger,
  DialogBody,
  DialogCloseTrigger,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogRoot,
  DialogTitle,
} from "../../components/ui/dialog";
import { FiTag, FiLink, FiClock, FiZap, FiSliders, FiAlertTriangle } from "react-icons/fi";
import {
  TwoPaneModal,
  TwoPaneSection,
  type SectionDef,
} from "../../components/common/TwoPaneModal";
import { SectionCard } from "../../components/common/SectionCard";
import { ToggleField } from "../../components/common/ToggleField";
import { RetentionPolicyView } from "../../components/common/RetentionPolicyView";
import {
  AccordionRoot,
  AccordionItem,
  AccordionItemTrigger,
  AccordionItemContent,
} from "../../components/ui/accordion";

const repoDefaults = create(RepoSchema, {
  prunePolicy: {
    maxUnusedPercent: 10,
    schedule: {
      schedule: {
        case: "cron",
        value: "0 0 1 * *",
      },
      clock: Schedule_Clock.LAST_RUN_TIME,
    },
  },
  checkPolicy: {
    schedule: {
      schedule: {
        case: "cron",
        value: "0 0 1 * *",
      },
      clock: Schedule_Clock.LAST_RUN_TIME,
    },
  },
  // ForgetPolicy defaults to a disabled schedule. Per-plan retention
  // policies handle the common case; the repo-level forget is opt-in.
  // We still seed a clock and a reasonable retention so the UI doesn't
  // start with empty/zero fields when the user enables it.
  forgetPolicy: {
    schedule: {
      schedule: {
        case: "disabled",
        value: true,
      },
      clock: Schedule_Clock.LAST_RUN_TIME,
    },
    retention: {
      policy: {
        case: "policyTimeBucketed",
        value: {
          hourly: 24,
          daily: 30,
          monthly: 12,
        },
      },
    },
  },
  commandPrefix: {
    ioNice: CommandPrefix_IONiceLevel.IO_DEFAULT,
    cpuNice: CommandPrefix_CPUNiceLevel.CPU_DEFAULT,
  },
});

interface ConfirmationState {
  open: boolean;
  title: string;
  content: React.ReactNode;
  onOk: () => void;
  infoOnly?: boolean;
}

// parseSftpUri understands both restic sftp URI shapes:
//   - scp-style:  sftp:[user@]host:/path            (cannot carry a port)
//   - URL-style:  sftp://[user@]host[:port]/path    (supports IPv6 [::1]:port)
// It returns whichever of user/host/port are present. host is "" if the URI
// cannot be parsed.
export const parseSftpUri = (
  uri: string,
): { user?: string; host: string; port?: number } => {
  let rest = uri.replace(/^sftp:/, "");

  const splitUser = (
    authority: string,
  ): { user?: string; hostPart: string } => {
    const at = authority.lastIndexOf("@");
    if (at === -1) return { hostPart: authority };
    return { user: authority.slice(0, at), hostPart: authority.slice(at + 1) };
  };

  const stripHostBrackets = (h: string): string =>
    h.startsWith("[") && h.endsWith("]") ? h.slice(1, -1) : h;

  if (rest.startsWith("//")) {
    // URL-style: //[user@]host[:port]/path
    rest = rest.slice(2);
    const slash = rest.indexOf("/");
    const authority = slash === -1 ? rest : rest.slice(0, slash);
    const { user, hostPart } = splitUser(authority);
    if (hostPart.startsWith("[")) {
      const endBracket = hostPart.indexOf("]");
      if (endBracket !== -1) {
        const host = hostPart.slice(1, endBracket);
        const tail = hostPart.slice(endBracket + 1);
        if (tail.startsWith(":")) {
          const port = parseInt(tail.slice(1), 10);
          return { user, host, port: Number.isNaN(port) ? undefined : port };
        }
        return { user, host };
      }
    }
    const colon = hostPart.lastIndexOf(":");
    if (colon !== -1) {
      const port = parseInt(hostPart.slice(colon + 1), 10);
      return {
        user,
        host: hostPart.slice(0, colon),
        port: Number.isNaN(port) ? undefined : port,
      };
    }
    return { user, host: hostPart };
  }

  // scp-style: [user@]host:/path — the first ':' delimits the path, no port
  // (bracketed IPv6 like [::1]:/path is also supported).
  let authority = rest;
  if (rest.startsWith("[")) {
    const endBracket = rest.indexOf("]");
    if (endBracket !== -1) {
      authority = rest.slice(0, endBracket + 1);
    }
  } else {
    const colon = rest.indexOf(":");
    authority = colon === -1 ? rest : rest.slice(0, colon);
  }
  const { user, hostPart } = splitUser(authority);
  return { user, host: stripHostBrackets(hostPart) };
};

// splitShellTokens splits a shell-style string into tokens while respecting
// single and double quotes and keeping backslashes literal (for Windows paths).
const splitShellTokens = (input: string): string[] => {
  const tokens: string[] = [];
  let buf = "";
  let inSingle = false;
  let inDouble = false;
  let hasToken = false;

  for (let i = 0; i < input.length; i++) {
    const c = input[i];
    if (c === "'" && !inDouble) {
      inSingle = !inSingle;
      hasToken = true;
    } else if (c === '"' && !inSingle) {
      inDouble = !inDouble;
      hasToken = true;
    } else if ((c === " " || c === "\t") && !inSingle && !inDouble) {
      if (hasToken) {
        tokens.push(buf);
        buf = "";
        hasToken = false;
      }
    } else {
      buf += c;
      hasToken = true;
    }
  }
  if (hasToken) {
    tokens.push(buf);
  }
  return tokens;
};

const unwrapMatchingQuotes = (s: string): string => {
  if (
    s.length >= 2 &&
    ((s.startsWith("'") && s.endsWith("'")) ||
      (s.startsWith('"') && s.endsWith('"')))
  ) {
    return s.slice(1, -1);
  }
  return s;
};

const extractOptionFlagValue = (flag: string, key: string): string | null => {
  const trimmed = flag.trim();
  for (const prefix of ["--option=", "-o ", "-o", "--option "]) {
    if (!trimmed.startsWith(prefix)) continue;
    const rawRest = unwrapMatchingQuotes(trimmed.slice(prefix.length).trim());
    if (rawRest.startsWith(`${key}=`)) {
      return unwrapMatchingQuotes(rawRest.slice(key.length + 1));
    }
  }
  return null;
};

export const hasSftpCommandFlag = (flags: string[]): boolean =>
  (flags || []).some(
    (f) => f && extractOptionFlagValue(f, "sftp.command") !== null,
  );

const isSftpArgsFlag = (flag: string): boolean =>
  !!flag && extractOptionFlagValue(flag, "sftp.args") !== null;

export interface ParsedSftpArgs {
  identityFile: string;
  port: number | null;
  knownHostsPath: string;
  hasExplicitBatchMode: boolean;
  extraTokens: string[];
}

export const parseSftpArgsFlag = (flag: string): ParsedSftpArgs | null => {
  const val = extractOptionFlagValue(flag, "sftp.args");
  if (val === null) return null;

  const tokens = splitShellTokens(val);
  let identityFile = "";
  let port: number | null = null;
  let knownHostsPath = "";
  let hasExplicitBatchMode = false;
  const extraTokens: string[] = [];

  for (let i = 0; i < tokens.length; i++) {
    const tok = tokens[i];
    if (tok === "-i" && i + 1 < tokens.length) {
      identityFile = tokens[++i].replace(/^@/, "");
    } else if (tok.startsWith("-i") && tok.length > 2) {
      identityFile = tok.slice(2).replace(/^@/, "");
    } else if (tok === "-p" && i + 1 < tokens.length) {
      const parsed = parseInt(tokens[++i], 10);
      if (!Number.isNaN(parsed)) port = parsed;
    } else if (tok.startsWith("-p") && tok.length > 2 && /^\d+$/.test(tok.slice(2))) {
      port = parseInt(tok.slice(2), 10);
    } else if (tok.startsWith("-oUserKnownHostsFile=")) {
      knownHostsPath = tok.slice("-oUserKnownHostsFile=".length);
    } else if (
      tok === "-o" &&
      i + 1 < tokens.length &&
      tokens[i + 1].startsWith("UserKnownHostsFile=")
    ) {
      knownHostsPath = tokens[++i].slice("UserKnownHostsFile=".length);
    } else if (tok.toLowerCase().startsWith("-obatchmode=")) {
      hasExplicitBatchMode = true;
      if (!tok.toLowerCase().endsWith("=yes")) {
        extraTokens.push(tok);
      }
    } else if (
      tok === "-o" &&
      i + 1 < tokens.length &&
      tokens[i + 1].toLowerCase().startsWith("batchmode=")
    ) {
      hasExplicitBatchMode = true;
      const next = tokens[++i];
      if (!next.toLowerCase().endsWith("=yes")) {
        extraTokens.push("-o", next);
      }
    } else {
      extraTokens.push(tok);
    }
  }

  return {
    identityFile,
    port,
    knownHostsPath,
    hasExplicitBatchMode,
    extraTokens,
  };
};

const formatSshArgValue = (val: string): string => {
  const clean = val.replace(/"/g, "");
  if (/\s/.test(clean)) {
    return `"${clean}"`;
  }
  return clean;
};

const formatSshOption = (optionFlag: string, val: string): string => {
  const clean = val.replace(/"/g, "");
  if (/\s/.test(clean)) {
    return `${optionFlag}="${clean}"`;
  }
  return `${optionFlag}=${clean}`;
};

const formatSshRawToken = (tok: string): string => {
  if (/\s/.test(tok) && !tok.includes('"')) {
    const eqIdx = tok.indexOf("=");
    if (eqIdx !== -1) {
      return `${tok.slice(0, eqIdx)}="${tok.slice(eqIdx + 1)}"`;
    }
    return `"${tok}"`;
  }
  return tok;
};

export interface SftpFieldsState {
  identityFile: string;
  port: number | null;
  knownHostsPath: string;
}

export const applySftpConfigToFlags = (
  currentFlags: string[],
  fields: SftpFieldsState,
): string[] => {
  const flags = [...(currentFlags || [])];
  if (hasSftpCommandFlag(flags)) {
    return flags;
  }

  const existingIdx = flags.findIndex(isSftpArgsFlag);
  const parsedExisting =
    existingIdx !== -1 ? parseSftpArgsFlag(flags[existingIdx]) : null;
  const extraTokens = parsedExisting?.extraTokens ?? [];

  const cleanIdentity = fields.identityFile.startsWith("@")
    ? fields.identityFile.slice(1)
    : fields.identityFile;
  const validPort =
    fields.port != null &&
    !Number.isNaN(fields.port) &&
    fields.port > 0 &&
    fields.port !== 22
      ? fields.port
      : null;
  const knownHostsPath = fields.knownHostsPath;

  const hasCustomExtra = extraTokens.length > 0;
  if (!cleanIdentity && !validPort && !knownHostsPath && !hasCustomExtra) {
    // Nothing custom to pass via sftp.args; leave flags clean so repo.go
    // supplies -oBatchMode=yes at runtime and user custom flags never collide.
    return flags.filter((f) => !isSftpArgsFlag(f));
  }

  const parts: string[] = [];
  const hasExplicitBatchMode = extraTokens.some((t) =>
    t.toLowerCase().includes("batchmode="),
  );
  if (!hasExplicitBatchMode) {
    parts.push("-oBatchMode=yes");
  }
  for (const tok of extraTokens) {
    parts.push(formatSshRawToken(tok));
  }
  if (cleanIdentity) {
    parts.push("-i", formatSshArgValue(cleanIdentity));
  }
  if (validPort !== null) {
    parts.push("-p", String(validPort));
  }
  if (knownHostsPath) {
    parts.push(formatSshOption("-oUserKnownHostsFile", knownHostsPath));
  }

  // Outer single quotes keep Windows backslashes and inner double-quoted
  // spaced paths literal through shlex.Split; repo.go rewrites inner quotes
  // for restic's CSV --option parser at execution time.
  const sftpArgs = parts.join(" ");
  const flagStr = `--option=sftp.args='${sftpArgs}'`;

  if (existingIdx !== -1) {
    flags[existingIdx] = flagStr;
    return flags;
  }
  flags.push(flagStr);
  return flags;
};

// isHostKeyError detects ssh host-key verification failures in an error
// message. restic's sftp backend forwards ssh's stderr into the error it
// returns; ssh prints these markers when the server's host key is unknown or
// does not match the pinned known_hosts entry. Kept in sync with the Go-side
// markers in internal/api/backresthandler.go.
const isHostKeyError = (message: string | undefined): boolean => {
  if (!message) return false;
  const lower = message.toLowerCase();
  return (
    lower.includes("host key verification failed") ||
    lower.includes("remote host identification has changed")
  );
};

interface SftpConfigSectionProps {
  uri: string | undefined;
  identityFile: string;
  port: number | null;
  knownHostsPath: string;
  hasSftpCommand: boolean;
  onUpdateSftpConfig: (updates: Partial<SftpFieldsState>) => void;
  isWindows: boolean;
}

const SftpConfigSection = ({
  uri,
  identityFile,
  port,
  knownHostsPath,
  hasSftpCommand,
  onUpdateSftpConfig,
  isWindows,
}: SftpConfigSectionProps) => {
  const [setupLoading, setSetupLoading] = useState(false);
  const [generatedPublicKey, setGeneratedPublicKey] = useState<string | null>(
    null,
  );
  const [hostKeyWarning, setHostKeyWarning] = useState<string | null>(null);
  const [keyCopied, setKeyCopied] = useState(false);

  const handleGenerateKey = async () => {
    setSetupLoading(true);
    setGeneratedPublicKey(null);
    setHostKeyWarning(null);
    try {
      if (!uri) return;

      const { user, host, port: uriPort } = parseSftpUri(uri);
      if (!host) return;

      // Precedence for the port used to keyscan the host: explicit SFTP Port
      // field wins, then a port carried in a URL-style URI, otherwise empty so
      // the backend can respect Port from ~/.ssh/config before defaulting to 22.
      const validFieldPort =
        port != null && !Number.isNaN(port) && port > 0 ? port : undefined;
      const effectivePort = validFieldPort ?? uriPort;

      const res = await backrestService.setupSftp({
        host,
        port: effectivePort !== undefined ? effectivePort.toString() : "",
        username: user ?? "",
      });

      const updates: Partial<SftpFieldsState> = {
        identityFile: res.keyPath,
      };
      if (uriPort != null && validFieldPort === undefined) {
        updates.port = uriPort;
      }
      if (res.knownHostsPath) {
        updates.knownHostsPath = res.knownHostsPath;
      }
      onUpdateSftpConfig(updates);

      if (res.publicKey) {
        setGeneratedPublicKey(res.publicKey);
      }
      if (res.error) {
        setHostKeyWarning(res.error);
      }
      alerts.success(
        m.add_repo_modal_generated_ssh_keypair_at_keyPath({
          keyPath: res.keyPath,
        }),
      );
    } catch (e: any) {
      alerts.error(formatErrorAlert(e, m.add_repo_modal_sftp_setup_failed()));
    } finally {
      setSetupLoading(false);
    }
  };

  return (
    <Stack gap={4} ml={2} borderLeftWidth={2} pl={4}>
      {hasSftpCommand && (
        <Box
          p={3}
          borderWidth={1}
          borderRadius="md"
          borderColor="blue.400"
          bg="blue.subtle"
          data-testid="add-repo-sftp-command-hint"
        >
          <CText fontSize="sm">
            {m.add_repo_modal_sftp_command_active_hint()}
          </CText>
        </Box>
      )}

      {!isWindows && !generatedPublicKey && !identityFile && !hasSftpCommand && (
        <AccordionRoot collapsible variant="enclosed">
          <AccordionItem value="bootstrap">
            <AccordionItemTrigger>
              {m.add_repo_modal_setup_ssh_key_optional()}
            </AccordionItemTrigger>
            <AccordionItemContent>
              <Stack gap={3} p={2}>
                <CText fontSize="sm">
                  {m.add_repo_modal_click_generate_key_to_create_an_ssh_key_pair_for_this_host_b()}{" "}
                  <Code>{m.add_repo_modal_sshauthorized_keys()}</Code>{" "}
                  {m.add_repo_modal_on_the_remote_server()}
                </CText>
                <Button
                  size="sm"
                  onClick={handleGenerateKey}
                  loading={setupLoading}
                  data-testid="add-repo-sftp-generate-key"
                >
                  {m.add_repo_modal_generate_key()}
                </Button>
              </Stack>
            </AccordionItemContent>
          </AccordionItem>
        </AccordionRoot>
      )}

      {!isWindows && generatedPublicKey && (
        <Box p={4} borderWidth={1} borderRadius="md" bg="bg.subtle">
          <Stack gap={2}>
            <CText fontWeight="bold" color="green.500">
              {m.add_repo_modal_key_generated_successfully()}
            </CText>
            <CText fontSize="sm">
              {m.add_repo_modal_add_the_following_public_key_to()}{" "}
              <Code>{m.add_repo_modal_sshauthorized_keys()}</Code>{" "}
              {m.add_repo_modal_on_the_remote_server_2()}
            </CText>
            <Box position="relative">
              <Code
                p={3}
                display="block"
                whiteSpace="pre-wrap"
                wordBreak="break-all"
              >
                {generatedPublicKey}
              </Code>
              <Box position="absolute" top={1} right={1}>
                <Button
                  size="xs"
                  onClick={() => {
                    navigator.clipboard.writeText(generatedPublicKey || "");
                    setKeyCopied(true);
                    setTimeout(() => setKeyCopied(false), 2000);
                  }}
                  colorPalette={keyCopied ? "green" : undefined}
                >
                  {keyCopied ? "Copied!" : "Copy"}
                </Button>
              </Box>
            </Box>
            {hostKeyWarning && (
              <Box
                p={3}
                borderWidth={1}
                borderRadius="md"
                borderColor="yellow.400"
                bg="yellow.subtle"
              >
                <CText fontSize="sm" color="yellow.700">
                  <strong>{m.add_repo_modal_host_key_scan_failed()}</strong>{" "}
                  {hostKeyWarning}
                </CText>
              </Box>
            )}
          </Stack>
        </Box>
      )}

      <Field
        label={m.add_repo_modal_sftp_identity_file()}
        helperText={m.add_repo_modal_optional_path_to_an_ssh_identity_file_for_sftp_authenticatio()}
      >
        <Input
          data-testid="add-repo-sftp-identity"
          placeholder={
            isWindows
              ? m.add_repo_modal_sftp_identity_placeholder_windows()
              : "/home/user/.ssh/id_rsa"
          }
          value={identityFile}
          disabled={hasSftpCommand}
          onChange={(e) => onUpdateSftpConfig({ identityFile: e.target.value })}
        />
      </Field>

      <Field
        label={m.add_repo_modal_sftp_port()}
        helperText={m.add_repo_modal_optional_specify_a_custom_port_for_sftp_connection_defaults(
          { port: 22 },
        )}
      >
        <NumberInputField
          data-testid="add-repo-sftp-port"
          value={port != null && !Number.isNaN(port) ? port.toString() : undefined}
          disabled={hasSftpCommand}
          onValueChange={(e) =>
            onUpdateSftpConfig({
              port: Number.isNaN(e.valueAsNumber) ? null : e.valueAsNumber,
            })
          }
          min={1}
          max={65535}
          defaultValue={"22"}
        />
      </Field>

      <Field
        label={m.add_repo_modal_known_hosts_file()}
        helperText={m.add_repo_modal_optional_path_to_a_known_hosts_file_for_host_key_verificatio()}
      >
        <Input
          data-testid="add-repo-sftp-known-hosts"
          placeholder={
            isWindows
              ? m.add_repo_modal_sftp_known_hosts_placeholder_windows()
              : m.add_repo_modal_homeusersshknown_hosts()
          }
          value={knownHostsPath}
          disabled={hasSftpCommand}
          onChange={(e) =>
            onUpdateSftpConfig({ knownHostsPath: e.target.value })
          }
        />
      </Field>
    </Stack>
  );
};

export const AddRepoModal = ({
  template,
  onSaveOverride,
}: {
  template: Repo | null;
  onSaveOverride?: (repo: Repo) => Promise<void>;
}) => {
  const [confirmLoading, setConfirmLoading] = useState(false);
  const showModal = useShowModal();
  const [config, setConfig] = useConfig();
  const isRemoteOrigin = !!template?.originInstanceId;

  const [formData, setFormData] = useState<any>(
    template
      ? toJson(RepoSchema, template, { alwaysEmitImplicit: true })
      : toJson(RepoSchema, repoDefaults, { alwaysEmitImplicit: true }),
  );

  const [sftpIdentityFile, setSftpIdentityFile] = useState("");
  const [sftpPort, setSftpPort] = useState<number | null>(null);
  const [sftpKnownHostsPath, setSftpKnownHostsPath] = useState("");

  const [confirmation, setConfirmation] = useState<ConfirmationState>({
    open: false,
    title: "",
    content: null,
    onOk: () => {},
  });

  const syncSftpStateFromFlags = (flags: string[]) => {
    const sftpArgsFlag = (flags || []).find(isSftpArgsFlag);
    const parsed = sftpArgsFlag ? parseSftpArgsFlag(sftpArgsFlag) : null;
    setSftpIdentityFile(parsed?.identityFile ?? "");
    setSftpPort(parsed?.port ?? null);
    setSftpKnownHostsPath(parsed?.knownHostsPath ?? "");
  };

  useEffect(() => {
    setFormData(
      template
        ? toJson(RepoSchema, template, { alwaysEmitImplicit: true })
        : toJson(RepoSchema, repoDefaults, { alwaysEmitImplicit: true }),
    );

    if (template?.uri?.startsWith("sftp:")) {
      syncSftpStateFromFlags(template.flags || []);
    } else {
      setSftpIdentityFile("");
      setSftpPort(null);
      setSftpKnownHostsPath("");
    }
  }, [template]);

  const updateField = (path: string[], value: any) => {
    setFormData((prev: any) => {
      const next = { ...prev };
      let curr = next;
      for (let i = 0; i < path.length - 1; i++) {
        curr[path[i]] = curr[path[i]] ? { ...curr[path[i]] } : {};
        curr = curr[path[i]];
      }
      curr[path[path.length - 1]] = value;
      return next;
    });
  };

  const getField = (path: string[]) => {
    let curr = formData;
    for (const p of path) {
      if (curr === undefined) return undefined;
      curr = curr[p];
    }
    return curr;
  };

  const handleUpdateSftpConfig = (updates: Partial<SftpFieldsState>) => {
    const nextFields: SftpFieldsState = {
      identityFile: updates.identityFile ?? sftpIdentityFile,
      port: updates.port !== undefined ? updates.port : sftpPort,
      knownHostsPath: updates.knownHostsPath ?? sftpKnownHostsPath,
    };
    if (updates.identityFile !== undefined) {
      setSftpIdentityFile(updates.identityFile);
    }
    if (updates.port !== undefined) {
      setSftpPort(updates.port);
    }
    if (updates.knownHostsPath !== undefined) {
      setSftpKnownHostsPath(updates.knownHostsPath);
    }

    setFormData((prev: any) => {
      if (!prev?.uri?.startsWith("sftp:")) return prev;
      const nextFlags = applySftpConfigToFlags(prev.flags || [], nextFields);
      return { ...prev, flags: nextFlags };
    });
  };

  if (!config) return null;

  const hasCustomSftpCommand = hasSftpCommandFlag(
    (getField(["flags"]) as string[]) || [],
  );

  const renderHostKeyUntrustedContent = () => {
    let guidance: string;
    if (isWindows) {
      guidance = m.add_repo_modal_to_proceed_known_hosts_windows();
    } else if (!sftpIdentityFile && !hasCustomSftpCommand) {
      guidance =
        m.add_repo_modal_to_proceed_manually_add_the_correct_host_key_to_your_known_h();
    } else {
      guidance = m.add_repo_modal_to_proceed_known_hosts_manual_unix();
    }
    return (
      <>
        {m.add_repo_modal_the_host_key_for_this_sftp_server_is_not_known_or_does_not_m()}
        <br />
        <br />
        {guidance}
      </>
    );
  };

  const validateLocal = async () => {
    const id = getField(["id"]);
    if (!id?.trim()) {
      throw new Error(m.add_repo_modal_error_repo_name_required());
    }
    if (!namePattern.test(id)) {
      throw new Error(m.settings_auth_name_pattern());
    }
    if (!template && config.repos.find((r) => r.id === id)) {
      throw new Error(m.add_repo_modal_error_repo_exists());
    }

    const uri = getField(["uri"]);
    if (!uri?.trim()) {
      throw new Error(m.add_repo_modal_error_uri_required());
    }

    await envVarSetValidator(formData);

    const flags = getField(["flags"]);
    if (flags && flags.some((f: string) => !/^\-\-?.*$/.test(f))) {
      throw new Error(m.add_repo_modal_error_flag_format());
    }
  };

  const handleDestroy = async () => {
    setConfirmLoading(true);
    try {
      setConfig(
        await backrestService.removeRepo(
          create(RemoveRepoRequestSchema, { repoId: template!.id }),
        ),
      );
      showModal(null);
      alerts.success(
        m.add_repo_modal_success_deleted({
          id: template!.id!,
          uri: template!.uri,
        }),
      );
    } catch (e: any) {
      alerts.error(
        formatErrorAlert(e, m.add_plan_modal_error_destroy_prefix()),
      );
    } finally {
      setConfirmLoading(false);
    }
  };

  const handleOk = async () => {
    setConfirmLoading(true);
    try {
      await validateLocal();

      const doSubmit = async () => {
        const repo = fromJson(RepoSchema, formData, {
          ignoreUnknownFields: true,
        });

        if (onSaveOverride) {
          await onSaveOverride(repo);
          showModal(null);
          alerts.success(m.add_repo_modal_success_updated({ uri: repo.uri }));
          return;
        }

        const req = create(AddRepoRequestSchema, {
          repo: repo,
        });

        if (template !== null) {
          setConfig(await backrestService.addRepo(req));
          showModal(null);
          alerts.success(m.add_repo_modal_success_updated({ uri: repo.uri }));
        } else {
          setConfig(await backrestService.addRepo(req));
          showModal(null);
          alerts.success(m.add_repo_modal_success_added({ uri: repo.uri }));
        }

        try {
          await backrestService.listSnapshots({ repoId: repo.id });
        } catch (e: any) {
          alerts.error(
            formatErrorAlert(e, m.add_repo_modal_error_list_snapshots()),
          );
        }
      };

      try {
        await doSubmit();
      } catch (e: any) {
        if (isHostKeyError(e.message)) {
          setConfirmation({
            open: true,
            title: m.add_repo_modal_unknown_sftp_host_key(),
            content: renderHostKeyUntrustedContent(),
            infoOnly: true,
            onOk: () => {
              setConfirmation((prev) => ({ ...prev, open: false }));
            },
          });
        } else {
          throw e;
        }
      }
    } catch (e: any) {
      alerts.error(
        formatErrorAlert(e, m.settings_error_operation()),
      );
    } finally {
      setConfirmLoading(false);
    }
  };

  const handleTest = async () => {
    setConfirmLoading(true);
    try {
      await validateLocal();
      const doCheck = async () => {
        const repo = fromJson(RepoSchema, formData, {
          ignoreUnknownFields: true,
        });
        const req = create(CheckRepoExistsRequestSchema, {
          repo: repo,
        });

        const response = await backrestService.checkRepoExists(req);

        if (response.hostKeyUntrusted || isHostKeyError(response.error)) {
          setConfirmation({
            open: true,
            title: m.add_repo_modal_unknown_sftp_host_key(),
            content: renderHostKeyUntrustedContent(),
            infoOnly: true,
            onOk: () => {
              setConfirmation((prev) => ({ ...prev, open: false }));
            },
          });
          return;
        }

        if (response.error) {
          throw new Error(response.error);
        }

        if (response.exists) {
          alerts.success(
            m.add_repo_modal_test_success_existing({ uri: repo.uri }),
          );
        } else if (template && repo.uri !== template.uri) {
          alerts.error(
            m.add_repo_modal_test_error_not_found_on_edit({ uri: repo.uri }),
          );
        } else {
          alerts.success(m.add_repo_modal_test_success_new({ uri: repo.uri }));
        }
      };

      try {
        await doCheck();
      } catch (e: any) {
        alerts.error(formatErrorAlert(e, m.add_repo_modal_test_error()));
      }
    } catch (e: any) {
      alerts.error(formatErrorAlert(e, m.add_repo_modal_test_error()));
    } finally {
      setConfirmLoading(false);
    }
  };

  const ioNiceOptions: EnumOption<string>[] = [
    {
      label: "IO_BEST_EFFORT_LOW",
      value: "IO_BEST_EFFORT_LOW",
      description: m.add_repo_modal_field_io_priority_low(),
    },
    {
      label: "IO_BEST_EFFORT_HIGH",
      value: "IO_BEST_EFFORT_HIGH",
      description: m.add_repo_modal_field_io_priority_high(),
    },
    {
      label: "IO_IDLE",
      value: "IO_IDLE",
      description: m.add_repo_modal_field_io_priority_idle(),
    },
    {
      label: "IO_DEFAULT",
      value: "IO_DEFAULT",
      description: m.add_repo_modal_default_system_priority(),
    },
  ];

  const cpuNiceOptions: EnumOption<string>[] = [
    {
      label: "CPU_DEFAULT",
      value: "CPU_DEFAULT",
      description: m.add_repo_modal_field_cpu_priority_default(),
    },
    {
      label: "CPU_HIGH",
      value: "CPU_HIGH",
      description: m.add_repo_modal_field_cpu_priority_high(),
    },
    {
      label: "CPU_LOW",
      value: "CPU_LOW",
      description: m.add_repo_modal_field_cpu_priority_low(),
    },
  ];

  const sections: SectionDef[] = [
    { id: "identity", label: m.add_repo_modal_identity(), icon: <FiTag size={14} /> },
    { id: "connection", label: m.add_repo_modal_connection(), icon: <FiLink size={14} /> },
    { id: "scheduling", label: m.add_repo_modal_scheduling(), icon: <FiClock size={14} /> },
    { id: "hooks", label: m.add_repo_modal_hooks(), icon: <FiZap size={14} /> },
    { id: "advanced", label: m.add_plan_modal_advanced(), icon: <FiSliders size={14} /> },
  ];

  const footer = (
    <Flex gap={2} justify="flex-end" width="full">
      <Button
        variant="outline"
        disabled={confirmLoading}
        onClick={() => showModal(null)}
      >
        {m.button_cancel()}
      </Button>
      {template && (
        <ConfirmButton
          danger
          onClickAsync={handleDestroy}
          confirmTitle={m.add_plan_modal_button_confirm_delete()}
        >
          {m.add_plan_modal_button_delete()}
        </ConfirmButton>
      )}
      {!isRemoteOrigin && (
        <>
          <Button
            variant="subtle"
            loading={confirmLoading}
            onClick={handleTest}
            data-testid="add-repo-test-config"
          >
            {m.add_repo_modal_test_config()}
          </Button>
          <Button
            loading={confirmLoading}
            onClick={handleOk}
            data-testid="add-repo-submit"
          >
            {m.add_plan_modal_button_submit()}
          </Button>
        </>
      )}
    </Flex>
  );

  return (
    <>
      <DialogRoot
        open={confirmation.open}
        onOpenChange={(e) =>
          setConfirmation((prev) => ({ ...prev, open: e.open }))
        }
      >
        <DialogContent>
          <DialogHeader>
            <DialogTitle>{confirmation.title}</DialogTitle>
          </DialogHeader>
          <DialogBody>{confirmation.content}</DialogBody>
          <DialogFooter>
            {confirmation.infoOnly ? (
              <Button onClick={confirmation.onOk}>{m.button_close()}</Button>
            ) : (
              <>
                <DialogActionTrigger asChild>
                  <Button variant="outline">{m.button_cancel()}</Button>
                </DialogActionTrigger>
                <Button onClick={confirmation.onOk}>
                  {m.add_repo_modal_confirm()}
                </Button>
              </>
            )}
          </DialogFooter>
          <DialogCloseTrigger />
        </DialogContent>
      </DialogRoot>

      <TwoPaneModal
        isOpen={true}
        onClose={() => showModal(null)}
        title={
          template
            ? m.add_repo_modal_title_edit()
            : m.add_repo_modal_title_add()
        }
        headerIcon={<FiTag size={14} />}
        sections={sections}
        footer={footer}
      >
        <Box
          opacity={isRemoteOrigin ? 0.7 : 1}
          pointerEvents={isRemoteOrigin ? "none" : undefined}
        >
          {isRemoteOrigin && (
            <Box
              p={3}
              mb={4}
              borderWidth={1}
              borderRadius="md"
              bg="blue.subtle"
              borderColor="blue.400"
              pointerEvents="auto"
            >
              <CText fontSize="sm">
                {m.add_repo_modal_this_repository_is_managed_by_remote_instance()}{" "}
                <strong>{template?.originInstanceId}</strong> {m.add_repo_modal_and_cannot_be_edited_you_may_delete_it_to_remove_the_local_c()}
              </CText>
            </Box>
          )}

          {/* Identity Section */}
          <TwoPaneSection id="identity">
            <SectionCard
              icon={<FiTag size={16} />}
              title={m.add_repo_modal_identity()}
              description={m.add_repo_modal_display_name_identifiers_and_unlock_behaviour()}
            >
              <Stack gap={4}>
                <Field
                  label={m.add_repo_modal_field_repo_name()}
                  helperText={
                    !template
                      ? m.add_repo_modal_field_repo_name_tooltip()
                      : undefined
                  }
                  required
                  invalid={
                    !!getField(["id"]) &&
                    (!namePattern.test(getField(["id"])) ||
                      (!template &&
                        !!config.repos.find((r) => r.id === getField(["id"]))))
                  }
                  errorText={
                    !!getField(["id"]) && !namePattern.test(getField(["id"]))
                      ? m.settings_auth_name_pattern()
                      : m.add_repo_modal_error_repo_exists()
                  }
                >
                  <Input
                    data-testid="add-repo-name"
                    value={getField(["id"])}
                    onChange={(e: React.ChangeEvent<HTMLInputElement>) =>
                      updateField(["id"], e.target.value)
                    }
                    disabled={!!template}
                    placeholder={"repo" + ((config?.repos?.length || 0) + 1)}
                  />
                </Field>

                <ToggleField
                  checked={getField(["autoUnlock"]) || false}
                  onChange={(v) => updateField(["autoUnlock"], v)}
                  label={m.add_repo_modal_field_auto_unlock()}
                  hint={m.add_repo_modal_field_auto_unlock_tooltip()}
                />

                <ToggleField
                  checked={getField(["shared"]) || false}
                  onChange={(v) => updateField(["shared"], v)}
                  label={m.add_repo_modal_shared()}
                  hint="If using multihost management, enables sharing this repo's configuration to all authorized clients with read permission."
                />
                {getField(["shared"]) && (
                  <CText fontSize="sm" color="orange.500">
                    {m.add_repo_modal_shared_forget_hint()}
                  </CText>
                )}
              </Stack>
            </SectionCard>
          </TwoPaneSection>

          {/* Connection Section */}
          <TwoPaneSection id="connection">
            <SectionCard
              icon={<FiLink size={16} />}
              title={m.add_repo_modal_connection()}
              description={m.add_repo_modal_where_the_repo_lives_and_how_backrest_authenticates()}
            >
              <Stack gap={4}>
                <Field
                  label={m.add_repo_modal_field_uri()}
                  helperText={
                    <>
                      {m.add_repo_modal_field_uri_tooltip_title()}
                      <Box as="ul" ml={4} mt={1}>
                        <li>{m.add_repo_modal_field_uri_tooltip_local()}</li>
                        <li>{m.add_repo_modal_field_uri_tooltip_s3()}</li>
                        <li>{m.add_repo_modal_field_uri_tooltip_sftp()}</li>
                        <li>
                          {m.add_repo_modal_guide_text_p1()}{" "}
                          <a
                            href="https://restic.readthedocs.io/en/latest/030_preparing_a_new_repo.html#preparing-a-new-repository"
                            target="_blank"
                            style={{ textDecoration: "underline" }}
                          >
                            {m.add_plan_modal_field_excludes_tooltip_link()}
                          </a>{" "}
                          {m.add_repo_modal_field_uri_tooltip_info()}
                        </li>
                      </Box>
                      {template && !isRemoteOrigin && (
                        <Box mt={2} color="fg.muted">
                          {m.add_repo_modal_field_uri_edit_hint()}
                        </Box>
                      )}
                    </>
                  }
                  required
                >
                  <URIAutocomplete
                    disabled={isRemoteOrigin}
                    value={getField(["uri"])}
                    onChange={(val: string) => updateField(["uri"], val)}
                    inputProps={{ "data-testid": "add-repo-uri" }}
                  />
                </Field>

                {!!template &&
                  !isRemoteOrigin &&
                  (getField(["uri"]) || "") !== template.uri && (
                    <Box
                      p={3}
                      borderWidth={1}
                      borderRadius="md"
                      borderColor="orange.400"
                      bg="orange.50"
                      color="orange.800"
                      _dark={{
                        bg: "orange.950",
                        borderColor: "orange.800",
                        color: "orange.200",
                      }}
                      data-testid="add-repo-uri-change-warning"
                    >
                      <Flex align="flex-start" gap={2}>
                        <Box mt={0.5} flexShrink={0} aria-hidden="true">
                          <FiAlertTriangle />
                        </Box>
                        <CText fontSize="sm">
                          {m.add_repo_modal_warning_uri_change()}
                        </CText>
                      </Flex>
                    </Box>
                  )}

                {getField(["uri"])?.startsWith("sftp:") && (
                  <SftpConfigSection
                    uri={getField(["uri"])}
                    identityFile={sftpIdentityFile}
                    port={sftpPort}
                    knownHostsPath={sftpKnownHostsPath}
                    hasSftpCommand={hasCustomSftpCommand}
                    onUpdateSftpConfig={handleUpdateSftpConfig}
                    isWindows={isWindows}
                  />
                )}

                <Field
                  label={m.login_password_placeholder()}
                  helperText={
                    !template ? (
                      <>
                        {m.add_repo_modal_field_password_tooltip_intro()}
                        <Box as="ul" ml={4} mt={1}>
                          <li>
                            {m.add_repo_modal_field_password_tooltip_entropy()}
                          </li>
                          <li>
                            {m.add_repo_modal_field_password_tooltip_env()}
                          </li>
                          <li>
                            {m.add_repo_modal_field_password_tooltip_generate()}
                          </li>
                        </Box>
                      </>
                    ) : undefined
                  }
                >
                  <Flex gap={2} width="full">
                    <Box flex={1}>
                      <PasswordInput
                        data-testid="add-repo-password"
                        value={getField(["password"])}
                        onChange={(e: React.ChangeEvent<HTMLInputElement>) =>
                          updateField(["password"], e.target.value)
                        }
                        disabled={!!template}
                      />
                    </Box>
                    {!template && (
                      <Button
                        variant="ghost"
                        onClick={() =>
                          updateField(["password"], cryptoRandomPassword())
                        }
                      >
                        {m.add_repo_modal_button_generate()}
                      </Button>
                    )}
                  </Flex>
                </Field>

                {!hasLocalPasswordConfig(formData) && (
                  <Box
                    p={3}
                    borderWidth={1}
                    borderRadius="md"
                    borderColor="orange.400"
                    bg="orange.50"
                    color="orange.800"
                    _dark={{
                      bg: "orange.950",
                      borderColor: "orange.800",
                      color: "orange.200",
                    }}
                    data-testid="add-repo-password-env-hint"
                  >
                    <CText fontSize="sm">
                      {m.add_repo_modal_warning_missing_password()}
                    </CText>
                  </Box>
                )}

                <DynamicList
                  label={m.add_repo_modal_field_env_vars()}
                  items={getField(["env"]) || []}
                  onUpdate={(items: string[]) => updateField(["env"], items)}
                  tooltip={
                    <Stack gap={2}>
                      <CText>{m.add_repo_modal_field_env_vars_tooltip()}</CText>
                      <EnvVarTooltip uri={getField(["uri"])} />
                    </Stack>
                  }
                  placeholder={"KEY=VALUE"}
                />
              </Stack>
            </SectionCard>
          </TwoPaneSection>

          {/* Scheduling Section */}
          <TwoPaneSection id="scheduling">
            <SectionCard
              icon={<FiClock size={16} />}
              title={m.add_repo_modal_prune_policy()}
              description={m.add_repo_modal_field_prune_policy_help()}
            >
              <Stack gap={4}>
                <NumberInputField
                  label={m.add_repo_modal_field_max_unused()}
                  helperText={m.add_repo_modal_field_max_unused_tooltip()}
                  value={getField(["prunePolicy", "maxUnusedPercent"])}
                  onValueChange={(e: {
                    value: string;
                    valueAsNumber: number;
                  }) =>
                    updateField(
                      ["prunePolicy", "maxUnusedPercent"],
                      e.valueAsNumber,
                    )
                  }
                />
                <ScheduleFormItem
                  value={getField(["prunePolicy", "schedule"])}
                  onChange={(val: any) =>
                    updateField(["prunePolicy", "schedule"], val)
                  }
                  defaults={ScheduleDefaultsInfrequent}
                />
              </Stack>
            </SectionCard>

            <SectionCard
              icon={<FiClock size={16} />}
              title={m.add_repo_modal_check_policy()}
              description={m.add_repo_modal_field_check_policy_help()}
            >
              <Stack gap={4}>
                <NumberInputField
                  label={m.add_repo_modal_field_read_data()}
                  helperText={m.add_repo_modal_field_read_data_tooltip()}
                  value={getField(["checkPolicy", "readDataSubsetPercent"])}
                  onValueChange={(e: {
                    value: string;
                    valueAsNumber: number;
                  }) =>
                    updateField(
                      ["checkPolicy", "readDataSubsetPercent"],
                      e.valueAsNumber,
                    )
                  }
                />
                <ScheduleFormItem
                  value={getField(["checkPolicy", "schedule"])}
                  onChange={(val: any) =>
                    updateField(["checkPolicy", "schedule"], val)
                  }
                  defaults={ScheduleDefaultsInfrequent}
                />
              </Stack>
            </SectionCard>

            <SectionCard
              icon={<FiClock size={16} />}
              title={m.add_repo_modal_field_forget_policy()}
              description={m.add_repo_modal_field_forget_policy_help()}
            >
              <Stack gap={4}>
                <ScheduleFormItem
                  value={getField(["forgetPolicy", "schedule"])}
                  onChange={(val: any) =>
                    updateField(["forgetPolicy", "schedule"], val)
                  }
                  defaults={ScheduleDefaultsDaily}
                />
                {(() => {
                  const sched = getField(["forgetPolicy", "schedule"]);
                  return sched && !sched.disabled ? (
                    <Field
                      label={m.add_repo_modal_retention_policy_label()}
                      helperText={m.add_repo_modal_retention_policy_help()}
                    >
                      <RetentionPolicyView
                        retention={getField(["forgetPolicy", "retention"])}
                        onChange={(v: any) =>
                          updateField(["forgetPolicy", "retention"], v)
                        }
                      />
                    </Field>
                  ) : null;
                })()}
              </Stack>
            </SectionCard>
          </TwoPaneSection>

          {/* Hooks Section */}
          <TwoPaneSection id="hooks">
            <SectionCard
              icon={<FiZap size={16} />}
              title={m.add_repo_modal_hooks()}
              description={m.add_repo_modal_run_commands_or_send_notifications_on_operation_events()}
            >
              <Field
                label={m.add_repo_modal_hooks()}
                helperText={hooksListTooltipText}
              >
                <HooksFormList
                  value={getField(["hooks"])}
                  onChange={(v: any) => updateField(["hooks"], v)}
                />
              </Field>
            </SectionCard>
          </TwoPaneSection>

          {/* Advanced Section */}
          <TwoPaneSection id="advanced">
            <SectionCard
              icon={<FiSliders size={16} />}
              title={m.add_plan_modal_advanced()}
              description={m.add_repo_modal_command_priority_extra_flags_and_raw_restic_options()}
            >
              <Stack gap={4} width="full">
                {!isWindows && (
                  <Field label={m.add_repo_modal_field_command_modifiers()}>
                    <Grid templateColumns="1fr 1fr" gap={4} width="full">
                      <Field
                        label={m.add_repo_modal_field_io_priority()}
                        helperText={m.add_repo_modal_field_io_priority_tooltip_intro()}
                      >
                        <EnumSelector
                          options={ioNiceOptions}
                          size="sm"
                          value={getField(["commandPrefix", "ioNice"])}
                          onChange={(val) =>
                            updateField(
                              ["commandPrefix", "ioNice"],
                              val as string,
                            )
                          }
                          placeholder={m.add_repo_modal_field_io_priority_placeholder()}
                        />
                      </Field>
                      <Field
                        label={m.add_repo_modal_field_cpu_priority()}
                        helperText={m.add_repo_modal_field_cpu_priority_tooltip_intro()}
                      >
                        <EnumSelector
                          options={cpuNiceOptions}
                          size="sm"
                          value={getField(["commandPrefix", "cpuNice"])}
                          onChange={(val) =>
                            updateField(
                              ["commandPrefix", "cpuNice"],
                              val as string,
                            )
                          }
                          placeholder={m.add_repo_modal_field_cpu_priority_placeholder()}
                        />
                      </Field>
                    </Grid>
                  </Field>
                )}

                <DynamicList
                  label={m.add_repo_modal_field_flags()}
                  items={getField(["flags"]) || []}
                  onUpdate={(items: string[]) => {
                    updateField(["flags"], items);
                    if (getField(["uri"])?.startsWith("sftp:")) {
                      syncSftpStateFromFlags(items);
                    }
                  }}
                  placeholder="--flag"
                />
              </Stack>
            </SectionCard>
          </TwoPaneSection>

          {/* JSON Preview */}
          <AccordionRoot collapsible variant="plain">
            <AccordionItem value="json-preview">
              <AccordionItemTrigger>
                <CText fontSize="sm" color="fg.muted">
                  {m.add_repo_modal_preview_json()}
                </CText>
              </AccordionItemTrigger>
              <AccordionItemContent>
                <Code
                  display="block"
                  whiteSpace="pre"
                  overflowX="auto"
                  p={2}
                  borderRadius="md"
                  fontSize="xs"
                >
                  {JSON.stringify(formData, null, 2)}
                </Code>
              </AccordionItemContent>
            </AccordionItem>
          </AccordionRoot>
        </Box>
      </TwoPaneModal>
    </>
  );
};

// Utils
const cryptoRandomPassword = (): string => {
  let vals = crypto.getRandomValues(new Uint8Array(64));
  return btoa(String.fromCharCode(...vals)).slice(0, 48);
};

// Validation Logic
const expectedEnvVars: { [scheme: string]: string[][] } = {
  s3: [
    ["AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"],
    ["AWS_SHARED_CREDENTIALS_FILE"],
  ],
  b2: [["B2_ACCOUNT_ID", "B2_ACCOUNT_KEY"]],
  azure: [
    ["AZURE_ACCOUNT_NAME", "AZURE_ACCOUNT_KEY"],
    ["AZURE_ACCOUNT_NAME", "AZURE_ACCOUNT_SAS"],
  ],
  gs: [
    ["GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_PROJECT_ID"],
    ["GOOGLE_ACCESS_TOKEN"],
  ],
};

const PASSWORD_ENV_VARS = new Set([
  "RESTIC_PASSWORD",
  "RESTIC_PASSWORD_COMMAND",
  "RESTIC_PASSWORD_FILE",
]);

export const hasLocalPasswordConfig = (formData: any): boolean => {
  const password = formData?.password;
  if (typeof password === "string" && password.length > 0) {
    return true;
  }

  const envVars: string[] = Array.isArray(formData?.env) ? formData.env : [];
  for (const entry of envVars) {
    if (!entry) continue;
    const idx = entry.indexOf("=");
    if (idx === -1) continue;
    const name = entry.substring(0, idx);
    const val = entry.substring(idx + 1);
    if (PASSWORD_ENV_VARS.has(name) && val.length > 0) {
      return true;
    }
  }

  const flags: string[] = Array.isArray(formData?.flags) ? formData.flags : [];
  const flagTokens: string[] = [];
  for (const f of flags) {
    if (!f) continue;
    for (const token of f.trim().split(/\s+/)) {
      if (token) flagTokens.push(token);
    }
  }
  for (let i = 0; i < flagTokens.length; i++) {
    const arg = flagTokens[i];
    if (arg === "--insecure-no-password") {
      return true;
    }
    if (
      (arg === "--password-file" ||
        arg === "-p" ||
        arg === "--password-command") &&
      i + 1 < flagTokens.length &&
      flagTokens[i + 1].length > 0
    ) {
      return true;
    }
    if (
      (arg.startsWith("--password-file=") &&
        arg.length > "--password-file=".length) ||
      (arg.startsWith("--password-command=") &&
        arg.length > "--password-command=".length) ||
      (arg.startsWith("-p=") && arg.length > "-p=".length) ||
      (arg.startsWith("-p") && arg.length > 2 && !arg.startsWith("-p="))
    ) {
      return true;
    }
  }

  return false;
};

const envVarSetValidator = async (formData: any) => {
  const envVars = formData.env || [];
  const uri = formData.uri;

  if (!uri) {
    return;
  }

  const envVarNames = envVars.map((e: string) => {
    if (!e) return "";
    let idx = e.indexOf("=");
    if (idx === -1) return "";
    return e.substring(0, idx);
  });

  let schemeIdx = uri.indexOf(":");
  if (schemeIdx === -1) {
    return;
  }

  let scheme = uri.substring(0, schemeIdx);
  await checkSchemeEnvVars(scheme, envVarNames);
};

const checkSchemeEnvVars = async (
  scheme: string,
  envVarNames: string[],
): Promise<void> => {
  let expected = expectedEnvVars[scheme];
  if (!expected) {
    return;
  }

  const missingVarsCollection: string[][] = [];

  for (let possibility of expected) {
    const missingVars = possibility.filter(
      (envVar) => !envVarNames.includes(envVar),
    );

    if (missingVars.length === 0) {
      return;
    }

    if (missingVars.length < possibility.length) {
      missingVarsCollection.push(missingVars);
    }
  }

  if (!missingVarsCollection.length) {
    missingVarsCollection.push(...expected);
  }

  throw new Error(
    m.add_repo_modal_missing_env_vars_for_scheme({
      missing: formatMissingEnvVars(missingVarsCollection),
      scheme,
    }),
  );
};

const formatMissingEnvVars = (partialMatches: string[][]): string => {
  return partialMatches
    .map((x) => {
      if (x.length > 1) {
        return `[ ${x.join(", ")} ]`;
      }
      return x[0];
    })
    .join(" or ");
};

const EnvVarTooltip = ({ uri }: { uri: string }) => {
  if (!uri) return null;
  const scheme = uri.split(":")[0];
  const expected = expectedEnvVars[scheme];
  if (!expected) return null;
  return (
    <Box mt={2} p={2} bg="bg.muted" borderRadius="md" borderWidth="1px">
      <CText fontWeight="bold" mb={1}>
        {m.add_repo_modal_recommended_for()} {scheme}:
      </CText>
      <ul style={{ paddingLeft: "1.2em" }}>
        {expected.map((set, i) => (
          <li key={i}>
            {i > 0 && "or "}
            {set.join(" + ")}
          </li>
        ))}
      </ul>
    </Box>
  );
};
