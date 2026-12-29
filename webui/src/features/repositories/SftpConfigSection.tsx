import React, { useEffect, useRef, useState } from "react";
import { Box, Code, Input, Stack, Text as CText } from "@chakra-ui/react";
import { backrestService } from "../../api/client";
import { alerts, formatErrorAlert } from "../../components/common/Alerts";
import { copyToClipboard } from "../../lib/browserUtil";
import { NumberInputField } from "../../components/common/NumberInput";
import { StatusBanner } from "../../components/common/StatusBanner";
import {
  AccordionItem,
  AccordionItemContent,
  AccordionItemTrigger,
  AccordionRoot,
} from "../../components/ui/accordion";
import { Button } from "../../components/ui/button";
import { Field } from "../../components/ui/field";
import * as m from "../../paraglide/messages";
import { hasUnsupportedSftpQuotes, isValidSftpPort, parseSftpUri, type SftpFieldsState } from "./sftpFlags";

export interface SftpConfigSectionProps {
  uri: string | undefined;
  identityFile: string;
  port: number | null;
  knownHostsPath: string;
  hasCustomSftpFlags: boolean;
  onUpdateSftpConfig: (updates: Partial<SftpFieldsState>) => void;
  isWindows: boolean;
}

export const SftpConfigSection: React.FC<SftpConfigSectionProps> = ({
  uri,
  identityFile,
  port,
  knownHostsPath,
  hasCustomSftpFlags,
  onUpdateSftpConfig,
  isWindows,
}) => {
  const [setupLoading, setSetupLoading] = useState(false);
  const [generatedPublicKey, setGeneratedPublicKey] = useState<string | null>(
    null,
  );
  const [hostKeyWarning, setHostKeyWarning] = useState<string | null>(null);
  const [keyCopied, setKeyCopied] = useState(false);
  const copyTimeoutRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const setupEpochRef = useRef(0);
  const latestUriRef = useRef(uri);
  latestUriRef.current = uri;

  useEffect(() => {
    return () => {
      setupEpochRef.current += 1;
      if (copyTimeoutRef.current !== null) {
        clearTimeout(copyTimeoutRef.current);
        copyTimeoutRef.current = null;
      }
    };
  }, []);

  useEffect(() => {
    setupEpochRef.current += 1;
    setSetupLoading(false);
  }, [uri]);

  const canGenerateKey = !!parseSftpUri(uri || "").host;
  const identityInvalid = !hasCustomSftpFlags && hasUnsupportedSftpQuotes(identityFile);
  const portInvalid = !hasCustomSftpFlags && port != null && !isValidSftpPort(port);
  const knownHostsInvalid = !hasCustomSftpFlags && hasUnsupportedSftpQuotes(knownHostsPath);

  const handleGenerateKey = async () => {
    if (!uri) return;
    const requestUri = uri;
    const { user, host, port: uriPort } = parseSftpUri(requestUri);
    if (!host) return;
    const epoch = ++setupEpochRef.current;
    const isStale = () => epoch !== setupEpochRef.current || latestUriRef.current !== requestUri;

    setSetupLoading(true);
    setGeneratedPublicKey(null);
    setHostKeyWarning(null);
    try {
      // Precedence for the port used to keyscan the host: explicit SFTP Port
      // field wins, then a port carried in a URL-style URI, otherwise empty so
      // the backend can respect Port from ~/.ssh/config before defaulting to 22.
      const validFieldPort = isValidSftpPort(port) ? port : undefined;
      const effectivePort = validFieldPort ?? uriPort;

      const res = await backrestService.setupSftp({
        host,
        port: effectivePort !== undefined ? effectivePort.toString() : "",
        username: user ?? "",
      });

      if (isStale()) return;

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
      const keyGeneratedMsg = m.add_repo_modal_generated_ssh_keypair_at_keyPath({ keyPath: res.keyPath });
      if (res.error) {
        setHostKeyWarning(res.error);
        alerts.warning(keyGeneratedMsg);
      } else {
        alerts.success(keyGeneratedMsg);
      }
    } catch (e: any) {
      if (isStale()) return;
      alerts.error(formatErrorAlert(e, m.add_repo_modal_sftp_setup_failed()));
    } finally {
      if (!isStale()) setSetupLoading(false);
    }
  };

  const handleCopyKey = async () => {
    if (!(await copyToClipboard(generatedPublicKey || ""))) return;
    if (copyTimeoutRef.current !== null) clearTimeout(copyTimeoutRef.current);
    setKeyCopied(true);
    copyTimeoutRef.current = setTimeout(() => {
      copyTimeoutRef.current = null;
      setKeyCopied(false);
    }, 2000);
  };

  return (
    <Stack gap={4} ml={2} borderLeftWidth={2} pl={4}>
      {hasCustomSftpFlags && (
        <StatusBanner
          status="info"
          data-testid="add-repo-sftp-custom-flags-hint"
        >
          <CText>{m.add_repo_modal_sftp_custom_flags_hint()}</CText>
        </StatusBanner>
      )}

      {!isWindows && !generatedPublicKey && !identityFile && !hasCustomSftpFlags && (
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
                  disabled={!canGenerateKey}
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
            <CText fontWeight="bold" color="green.fg">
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
                  onClick={handleCopyKey}
                  colorPalette={keyCopied ? "green" : undefined}
                >
                  {keyCopied ? m.add_repo_modal_copied() : m.settings_modal_copy()}
                </Button>
              </Box>
            </Box>
            {hostKeyWarning && (
              <StatusBanner status="warning">
                <CText>
                  <strong>{m.add_repo_modal_host_key_scan_failed()}</strong>{" "}
                  {hostKeyWarning}
                </CText>
              </StatusBanner>
            )}
          </Stack>
        </Box>
      )}

      <Field
        label={m.add_repo_modal_sftp_identity_file()}
        helperText={m.add_repo_modal_optional_path_to_an_ssh_identity_file_for_sftp_authenticatio()}
        invalid={identityInvalid}
        errorText={identityInvalid ? m.add_repo_modal_error_sftp_path_quotes() : undefined}
      >
        <Input
          data-testid="add-repo-sftp-identity"
          placeholder={
            isWindows
              ? m.add_repo_modal_sftp_identity_placeholder_windows()
              : "/home/user/.ssh/id_rsa"
          }
          value={identityFile}
          disabled={hasCustomSftpFlags}
          onChange={(e) => onUpdateSftpConfig({ identityFile: e.target.value })}
        />
      </Field>

      <NumberInputField
        label={m.add_repo_modal_sftp_port()}
        helperText={m.add_repo_modal_optional_specify_a_custom_port_for_sftp_connection_defaults(
          { port: 22 },
        )}
        data-testid="add-repo-sftp-port"
        value={port != null && !Number.isNaN(port) ? port.toString() : ""}
        placeholder="22"
        disabled={hasCustomSftpFlags}
        invalid={portInvalid}
        errorText={portInvalid ? m.add_repo_modal_error_sftp_port_invalid() : undefined}
        onValueChange={(e) =>
          onUpdateSftpConfig({
            port: Number.isNaN(e.valueAsNumber) ? null : e.valueAsNumber,
          })
        }
        clampValueOnBlur={false}
        min={1}
        max={65535}
      />

      <Field
        label={m.add_repo_modal_known_hosts_file()}
        helperText={m.add_repo_modal_optional_path_to_a_known_hosts_file_for_host_key_verificatio()}
        invalid={knownHostsInvalid}
        errorText={knownHostsInvalid ? m.add_repo_modal_error_sftp_path_quotes() : undefined}
      >
        <Input
          data-testid="add-repo-sftp-known-hosts"
          placeholder={
            isWindows
              ? m.add_repo_modal_sftp_known_hosts_placeholder_windows()
              : m.add_repo_modal_homeusersshknown_hosts()
          }
          value={knownHostsPath}
          disabled={hasCustomSftpFlags}
          onChange={(e) =>
            onUpdateSftpConfig({ knownHostsPath: e.target.value })
          }
        />
      </Field>
    </Stack>
  );
};
