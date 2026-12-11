import React from "react";
import { Box, Flex } from "@chakra-ui/react";
import { FiAlertCircle, FiAlertTriangle, FiFileText, FiTerminal } from "react-icons/fi";
import {
  parseSecretRefs,
  type SecretRef,
  type SecretSyntaxErrorCode,
} from "../../lib/secrets";
import * as m from "../../paraglide/messages";
import { StatusPill } from "./StatusPill";

export interface SecretRefHintProps {
  value: unknown;
  testId?: string;
  warnOnReference?: boolean;
}

const errorMessage = (code: SecretSyntaxErrorCode): string => {
  switch (code) {
    case "unclosed":
      return m.secret_ref_err_unclosed();
    case "empty":
      return m.secret_ref_err_empty();
    case "empty_file_path":
      return m.secret_ref_err_empty_file_path();
    case "nested_file":
      return m.secret_ref_err_nested_file();
    case "invalid_var":
      return m.secret_ref_err_invalid_var();
  }
};

export const SecretRefHint: React.FC<SecretRefHintProps> = ({
  value,
  testId,
  warnOnReference = false,
}) => {
  const parsed = parseSecretRefs(value);
  if (parsed.refs.length === 0 && !parsed.error) {
    return null;
  }

  const seen = new Set<string>();
  const deduped: SecretRef[] = [];
  for (const ref of parsed.refs) {
    const key = ref.kind === "env" ? `env:${ref.name}` : `file:${ref.path}`;
    if (!seen.has(key)) {
      seen.add(key);
      deduped.push(ref);
    }
  }

  const showSingleWarning = warnOnReference && deduped.length === 1;

  return (
    <Flex gap={1.5} wrap="wrap" align="center" mt={1.5} data-testid={testId}>
      {warnOnReference && deduped.length > 0 && (
        <Box as="span" role="status">
          <StatusPill tone="warn" size="xs" icon={<FiAlertTriangle size={11} />}>
            <Box as="span" wordBreak="break-all">
              {deduped.length === 1
                ? deduped[0].kind === "env"
                  ? m.secret_ref_password_env_warning({ name: deduped[0].name })
                  : m.secret_ref_password_file_warning({ path: deduped[0].path })
                : m.secret_ref_password_multi_warning()}
            </Box>
          </StatusPill>
        </Box>
      )}
      {!showSingleWarning &&
        deduped.map((ref) =>
          ref.kind === "env" ? (
            <StatusPill
              key={`env:${ref.name}`}
              tone="info"
              size="xs"
              icon={<FiTerminal size={11} />}
            >
              <Box as="span" wordBreak="break-all">
                {m.secret_ref_from_env({ name: ref.name })}
              </Box>
            </StatusPill>
          ) : (
            <StatusPill
              key={`file:${ref.path}`}
              tone="info"
              size="xs"
              icon={<FiFileText size={11} />}
            >
              <Box as="span" wordBreak="break-all" title={ref.path}>
                {m.secret_ref_from_file({ path: ref.path })}
              </Box>
            </StatusPill>
          ),
        )}
      {parsed.error && (
        <Box as="span" role="alert">
          <StatusPill tone="error" size="xs" icon={<FiAlertCircle size={11} />}>
            {errorMessage(parsed.error)}
          </StatusPill>
        </Box>
      )}
    </Flex>
  );
};
