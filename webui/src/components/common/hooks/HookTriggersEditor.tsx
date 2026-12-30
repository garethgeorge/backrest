import { Box, Button, Flex, IconButton, Stack, Text } from "@chakra-ui/react";
import { FiPlus, FiTrash2 } from "react-icons/fi";
import {
  HookTypeDescriptor_TriggerMode,
  type HookTypeDescriptor,
} from "../../../../gen/ts/v1/uiservice_pb";
import {
  ALL_HOOK_EDGES,
  ALL_HOOK_SCOPES,
  filterScopeNamesForContext,
  toEdgeNames,
  type EffectiveTriggerMode,
  type HookEditorContext,
  type ScopeTriggerFields,
} from "../../../lib/hookSpec";
import { hookEdgeLabel, hookScopeLabel } from "../../../lib/hookLabels";
import * as m from "../../../paraglide/messages";
import { Checkbox } from "../../ui/checkbox";
import { Field } from "../../ui/field";
import { EnumSelector, type EnumOption } from "../EnumSelector";

const toEnumOptions = (
  names: string[],
  labelFn: (name: string) => string,
): EnumOption<string>[] =>
  names.map((name) => ({
    label: labelFn(name),
    value: name,
    description: name,
  }));

const withCurrentScope = (scopes: string[], current?: string): string[] =>
  current && !scopes.includes(current) ? [current, ...scopes] : scopes;

const SingleScopeTriggerEditor = ({
  scopes,
  value,
  hint,
  onSelect,
}: {
  scopes: string[];
  value: string;
  hint: string;
  onSelect: (scope: string) => void;
}) => (
  <Stack gap={1.5} width="full">
    <Field label={m.hooks_field_scope()}>
      <Box width="full" data-testid="hook-trigger-scope">
        <EnumSelector
          options={toEnumOptions(withCurrentScope(scopes, value), hookScopeLabel)}
          value={value}
          onChange={(val) => onSelect(Array.isArray(val) ? val[0] : val)}
          placeholder={m.hooks_trigger_scope_placeholder()}
          size="sm"
        />
      </Box>
    </Field>
    <Text fontSize="xs" color="fg.muted">
      {hint}
    </Text>
  </Stack>
);

const EdgeTriggerRows = ({
  triggers,
  allowedScopes,
  defaultEdges,
  onChange,
}: {
  triggers: ScopeTriggerFields[];
  allowedScopes: string[];
  defaultEdges: string[];
  onChange: (next: ScopeTriggerFields[]) => void;
}) => {
  const edgeNames = toEdgeNames(ALL_HOOK_EDGES);
  const fallbackEdges =
    defaultEdges.length > 0 ? defaultEdges : edgeNames.slice(0, 1);
  const rows =
    triggers.length > 0
      ? triggers
      : [{ scope: allowedScopes[0] ?? "SCOPE_TASK", edges: fallbackEdges }];
  const usedScopes = new Set(rows.map((r) => r.scope));
  const unusedScopes = allowedScopes.filter((s) => !usedScopes.has(s));
  const edgeOptions = toEnumOptions(edgeNames, hookEdgeLabel);

  const updateRow = (idx: number, patch: Partial<ScopeTriggerFields>) => {
    onChange(rows.map((r, i) => (i === idx ? { ...r, ...patch } : r)));
  };

  return (
    <Stack gap={2} width="full">
      {rows.map((row, idx) => {
        const scopeOpts = toEnumOptions(
          withCurrentScope(
            allowedScopes.filter((s) => s === row.scope || !usedScopes.has(s)),
            row.scope,
          ),
          hookScopeLabel,
        );
        const missingEdges = !row.edges || row.edges.length === 0;
        return (
          <Stack key={idx} gap={1} width="full">
            <Flex
              gap={2}
              align="end"
              width="full"
              wrap={{ base: "wrap", sm: "nowrap" }}
              data-testid="hook-trigger-row"
            >
              <Box flex="1" minW="150px" data-testid="hook-trigger-scope">
                <Field label={idx === 0 ? m.hooks_field_scope() : undefined}>
                  <EnumSelector
                    options={scopeOpts}
                    value={row.scope}
                    onChange={(val) =>
                      updateRow(idx, {
                        scope: Array.isArray(val) ? val[0] : val,
                      })
                    }
                    placeholder={m.hooks_trigger_scope_placeholder()}
                    size="sm"
                  />
                </Field>
              </Box>
              <Box flex="2" minW="200px" data-testid="hook-trigger-edges">
                <Field label={idx === 0 ? m.hooks_field_edges() : undefined}>
                  <EnumSelector
                    multiSelect
                    options={edgeOptions}
                    value={row.edges ?? []}
                    onChange={(val) =>
                      updateRow(idx, {
                        edges: Array.isArray(val) ? val : [val],
                      })
                    }
                    placeholder={m.hooks_trigger_edges_placeholder()}
                    size="sm"
                  />
                </Field>
              </Box>
              {rows.length > 1 && (
                <IconButton
                  size="sm"
                  variant="ghost"
                  colorPalette="red"
                  onClick={() => onChange(rows.filter((_, i) => i !== idx))}
                  aria-label={m.hooks_trigger_remove()}
                  data-testid="hook-trigger-remove"
                >
                  <FiTrash2 />
                </IconButton>
              )}
            </Flex>
            {missingEdges && (
              <Text fontSize="xs" color="fg.error">
                {m.hooks_trigger_edges_required()}
              </Text>
            )}
          </Stack>
        );
      })}
      {unusedScopes.length > 0 && (
        <Button
          size="xs"
          variant="ghost"
          alignSelf="flex-start"
          onClick={() =>
            onChange([
              ...rows,
              { scope: unusedScopes[0], edges: [...fallbackEdges] },
            ])
          }
          data-testid="hook-trigger-add"
        >
          <FiPlus /> {m.hooks_trigger_add()}
        </Button>
      )}
    </Stack>
  );
};

export interface PairedToggleConfig {
  getLabel: () => string;
  getHint: () => string;
  testId: string;
}

export const HookTriggersEditor = ({
  desc,
  triggers,
  triggerMode,
  context,
  pairedToggle,
  onToggleMode,
  onChange,
}: {
  desc: HookTypeDescriptor | undefined;
  triggers: ScopeTriggerFields[];
  triggerMode: EffectiveTriggerMode;
  context?: HookEditorContext;
  pairedToggle?: PairedToggleConfig;
  onToggleMode?: (nextMode: EffectiveTriggerMode) => void;
  onChange: (next: ScopeTriggerFields[]) => void;
}) => {
  const allowedScopes = filterScopeNamesForContext(
    desc?.allowedScopes ?? ALL_HOOK_SCOPES,
    context,
  );
  const defaultEdges = toEdgeNames(
    desc && desc.defaultEdges.length > 0 ? desc.defaultEdges : ALL_HOOK_EDGES,
  );
  const isFlexible =
    desc?.triggerMode === HookTypeDescriptor_TriggerMode.FLEXIBLE;
  const bracketScopes = allowedScopes.filter((s) => s !== "SCOPE_TASK");
  const bracketValue = bracketScopes.includes(triggers[0]?.scope ?? "")
    ? triggers[0].scope
    : triggers[0]?.scope || bracketScopes[0] || "SCOPE_FLOW";

  const containerTestId = isFlexible
    ? "hook-triggers-flexible"
    : triggerMode === "bracket"
      ? "hook-triggers-bracket"
      : "hook-triggers-edges";

  return (
    <Stack gap={2} width="full" data-testid={containerTestId}>
      {(isFlexible || triggerMode === "edges") && (
        <Flex align="center" justify="space-between" gap={2} wrap="wrap">
          <Text fontSize="sm" fontWeight="medium">
            {m.hooks_field_triggers()}
          </Text>
          {isFlexible && pairedToggle && onToggleMode && (
            <Checkbox
              checked={triggerMode === "bracket"}
              onCheckedChange={(details) =>
                onToggleMode(details.checked === true ? "bracket" : "edges")
              }
              data-testid={pairedToggle.testId}
            >
              <Text fontSize="xs">{pairedToggle.getLabel()}</Text>
            </Checkbox>
          )}
        </Flex>
      )}

      {triggerMode === "bracket" ? (
        <SingleScopeTriggerEditor
          scopes={bracketScopes}
          value={bracketValue}
          hint={
            isFlexible && pairedToggle
              ? pairedToggle.getHint()
              : m.hooks_trigger_bracket_hint()
          }
          onSelect={(nextScope) => onChange([{ scope: nextScope }])}
        />
      ) : (
        <EdgeTriggerRows
          triggers={triggers}
          allowedScopes={allowedScopes}
          defaultEdges={defaultEdges}
          onChange={onChange}
        />
      )}
    </Stack>
  );
};
