import React, { useCallback, useEffect, useRef, useState } from "react";
import { Box, Flex, Text, Portal, chakra } from "@chakra-ui/react";
import {
  DialogBackdrop,
  DialogContent,
  DialogPositioner,
  DialogRoot,
} from "@chakra-ui/react";
import { Button } from "../ui/button";
import { CloseButton } from "../ui/close-button";
import { IconType } from "react-icons";
import { FiAlertCircle, FiCheck } from "react-icons/fi";

import * as m from "../../paraglide/messages";
// --- Section definition ---
export interface SectionDef {
  id: string;
  label: string;
  icon: React.ReactElement | IconType;
  badge?: React.ReactNode;
}

// --- TwoPaneModal props ---
interface TwoPaneModalProps {
  isOpen: boolean;
  onClose: () => void;

  // Header
  title: string;
  subtitle?: string;
  headerIcon?: React.ReactElement;
  headerExtra?: React.ReactNode;

  // Sections & nav
  sections: SectionDef[];
  children: React.ReactNode;

  // Save bar
  dirty?: boolean;
  dirtyCount?: number;
  errorCount?: number;
  onSave?: () => void;
  onDiscard?: () => void;
  saving?: boolean;
  saveDisabled?: boolean;
  /** data-testid applied to the default save-bar's Save button (for e2e tests). */
  saveTestId?: string;

  // Explicit-submit footer mode
  footerMode?: "dirty" | "submit";
  leftActions?: React.ReactNode;
  extraActions?: React.ReactNode;
  onSubmit?: () => void;
  submitLabel?: string;
  submitColorPalette?: string;
  submitIcon?: React.ReactNode;
  submitTitle?: string;
  cancelLabel?: string;
  submitting?: boolean;
  submitDisabled?: boolean;
  submitTestId?: string;
  hideSubmit?: boolean;

  // Read-only mode
  readOnly?: boolean;
  readOnlyBanner?: React.ReactNode;

  // Footer override (if you don't want the default save bar)
  footer?: React.ReactNode;

  width?: string | number;
}

export const TwoPaneModal: React.FC<TwoPaneModalProps> = ({
  isOpen,
  onClose,
  title,
  subtitle,
  headerIcon,
  headerExtra,
  sections,
  children,
  dirty = false,
  dirtyCount = 0,
  errorCount = 0,
  onSave,
  onDiscard,
  saving = false,
  saveDisabled = false,
  saveTestId,
  footerMode = "dirty",
  leftActions,
  extraActions,
  onSubmit,
  submitLabel,
  submitColorPalette,
  submitIcon,
  submitTitle,
  cancelLabel,
  submitting = false,
  submitDisabled = false,
  submitTestId,
  hideSubmit = false,
  readOnly = false,
  readOnlyBanner,
  footer,
  width = "900px",
}) => {
  const [scrollEl, setScrollEl] = useState<HTMLDivElement | null>(null);
  const sectionRefs = useRef<Record<string, HTMLElement | null>>({});
  const [activeSection, setActiveSection] = useState(sections[0]?.id || "");

  // Scroll-spy
  useEffect(() => {
    if (!isOpen || !scrollEl) return;
    const onScroll = () => {
      const top = scrollEl.scrollTop;
      let current = sections[0]?.id || "";
      for (const s of sections) {
        const el = sectionRefs.current[s.id];
        if (!el) continue;
        if (el.offsetTop - 40 <= top) current = s.id;
      }
      setActiveSection(current);
    };
    scrollEl.addEventListener("scroll", onScroll, { passive: true });
    onScroll();
    return () => scrollEl.removeEventListener("scroll", onScroll);
  }, [isOpen, scrollEl, sections]);

  const scrollTo = useCallback(
    (id: string) => {
      const el = sectionRefs.current[id];
      if (!el || !scrollEl) return;
      scrollEl.scrollTo({
        top: Math.max(0, el.offsetTop - 16),
        behavior: "smooth",
      });
      setActiveSection(id);
    },
    [scrollEl],
  );

  // Provide ref-registration function to children via context
  const registerRef = useCallback((id: string, el: HTMLElement | null) => {
    sectionRefs.current[id] = el;
  }, []);

  return (
    <DialogRoot
      open={isOpen}
      onOpenChange={(e: { open: boolean }) => !e.open && onClose()}
      closeOnInteractOutside={false}
      size="xl"
    >
      <Portal>
        <DialogBackdrop />
        <DialogPositioner>
          <DialogContent
            maxW={width}
            height="86vh"
            maxH="820px"
            p={0}
            overflow="hidden"
            display="flex"
            flexDirection="column"
          >
            {/* Header */}
            <Flex
              align="center"
              gap={3}
              px={5}
              py={3.5}
              borderBottomWidth="1px"
              borderColor="border"
              flexShrink={0}
            >
              {headerIcon && (
                <Flex
                  w={7}
                  h={7}
                  borderRadius="sm"
                  bg="bg.subtle"
                  borderWidth="1px"
                  borderColor="border"
                  align="center"
                  justify="center"
                  color="fg.muted"
                  flexShrink={0}
                >
                  {headerIcon}
                </Flex>
              )}
              <Box flex={1} minW={0}>
                <Flex align="center" gap={2} flexWrap="nowrap" minW={0}>
                  <Text
                    fontSize="md"
                    fontWeight="semibold"
                    color="fg"
                    whiteSpace="nowrap"
                    flexShrink={0}
                  >
                    {title}
                  </Text>
                  {headerExtra}
                </Flex>
                {subtitle && (
                  <Text
                    fontSize="xs"
                    color="fg.subtle"
                    fontFamily="mono"
                    truncate
                  >
                    {subtitle}
                  </Text>
                )}
              </Box>
              <CloseButton
                size="sm"
                onClick={onClose}
                aria-label={m.button_close()}
                flexShrink={0}
              />
            </Flex>

            {/* Two-pane body */}
            <Flex flex={1} minH={0} direction={{ base: "column", md: "row" }}>
              {/* Nav rail */}
              <Box
                as="nav"
                aria-label={title}
                display="flex"
                flexDirection={{ base: "row", md: "column" }}
                gap={{ base: 1, md: 0 }}
                w={{ base: "full", md: "196px" }}
                borderRightWidth={{ base: 0, md: "1px" }}
                borderBottomWidth={{ base: "1px", md: 0 }}
                borderColor="border"
                py={{ base: 2, md: 3 }}
                px={2}
                flexShrink={0}
                bg="bg.subtle"
                overflowX={{ base: "auto", md: "visible" }}
                overflowY={{ base: "hidden", md: "auto" }}
              >
                {sections.map((s) => {
                  const isActive = activeSection === s.id;
                  return (
                    <chakra.button
                      key={s.id}
                      type="button"
                      onClick={() => scrollTo(s.id)}
                      aria-current={isActive ? "step" : undefined}
                      display="flex"
                      alignItems="center"
                      gap={2}
                      w={{ base: "auto", md: "full" }}
                      flexShrink={0}
                      whiteSpace={{ base: "nowrap", md: "normal" }}
                      py={1.5}
                      px={2.5}
                      bg={isActive ? "bg.muted" : "transparent"}
                      border={0}
                      borderRadius="sm"
                      fontSize="sm"
                      fontWeight={isActive ? "medium" : "normal"}
                      color="fg"
                      cursor="pointer"
                      textAlign="left"
                      mb={{ base: 0, md: 0.5 }}
                      _hover={{ bg: isActive ? "bg.muted" : "bg.emphasized" }}
                    >
                      <Box
                        color={isActive ? "fg" : "fg.muted"}
                        display="inline-flex"
                      >
                        {React.isValidElement(s.icon)
                          ? s.icon
                          : React.createElement(s.icon as IconType, {
                              size: 14,
                            })}
                      </Box>
                      <Text flex={1}>{s.label}</Text>
                      {s.badge !== undefined && s.badge !== null && (
                        <Box
                          as="span"
                          flexShrink={0}
                          data-testid={`two-pane-nav-badge-${s.id}`}
                        >
                          {s.badge}
                        </Box>
                      )}
                    </chakra.button>
                  );
                })}
              </Box>

              {/* Scrolling content */}
              <Box
                ref={setScrollEl}
                position="relative"
                flex={1}
                minW={0}
                overflowY="auto"
                bg="bg.subtle"
                p={5}
              >
                <TwoPaneContext.Provider value={{ registerRef }}>
                  {readOnly && readOnlyBanner && <Box mb={4}>{readOnlyBanner}</Box>}
                  {children}
                </TwoPaneContext.Provider>
                <Box h={10} />
              </Box>
            </Flex>

            {/* Footer / save bar */}
            {footer ? (
              <Box
                borderTopWidth="1px"
                borderColor="border"
                px={4}
                py={2.5}
                flexShrink={0}
              >
                {footer}
              </Box>
            ) : footerMode === "submit" ? (
              <Flex
                align="center"
                gap={2}
                px={4}
                py={2.5}
                borderTopWidth="1px"
                borderColor="border"
                bg="bg.panel"
                flexShrink={0}
              >
                <Box mr="auto">{leftActions}</Box>
                <Flex gap={2} align="center">
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={onClose}
                    disabled={submitting}
                  >
                    {cancelLabel ?? (readOnly ? m.button_close() : m.button_cancel())}
                  </Button>
                  {!readOnly && extraActions}
                  {!readOnly && !hideSubmit && (
                    <Button
                      size="sm"
                      colorPalette={submitColorPalette}
                      title={submitTitle}
                      loading={submitting}
                      disabled={submitDisabled}
                      onClick={onSubmit}
                      data-testid={submitTestId}
                    >
                      {submitIcon}
                      {submitLabel ?? m.add_plan_modal_button_submit()}
                    </Button>
                  )}
                </Flex>
              </Flex>
            ) : readOnly ? (
              <Flex
                align="center"
                justify="flex-end"
                gap={2}
                px={4}
                py={2.5}
                borderTopWidth="1px"
                borderColor="border"
                bg="bg.panel"
                flexShrink={0}
              >
                <Button variant="outline" size="sm" onClick={onClose}>
                  {cancelLabel ?? m.button_close()}
                </Button>
              </Flex>
            ) : (
              <Flex
                align="center"
                gap={2.5}
                px={4}
                py={2.5}
                borderTopWidth="1px"
                borderColor="border"
                bg={dirty ? "orange.50" : "bg.panel"}
                _dark={{ bg: dirty ? "orange.950" : "bg.panel" }}
                transition="background 120ms linear"
                flexShrink={0}
              >
                <Flex align="center" gap={2} flex={1} minW={0}>
                  {dirty ? (
                    <>
                      <Box
                        w={2}
                        h={2}
                        borderRadius="full"
                        bg="orange.400"
                        display="inline-block"
                      />
                      <Text
                        fontSize="sm"
                        color="orange.800"
                        _dark={{ color: "orange.200" }}
                        fontWeight="medium"
                      >
                        {dirtyCount} unsaved{" "}
                        {dirtyCount === 1 ? "change" : "changes"}
                      </Text>
                      {errorCount > 0 && (
                        <Flex
                          align="center"
                          gap={1}
                          ml={2}
                          fontSize="xs"
                          color="red.600"
                          _dark={{ color: "red.300" }}
                        >
                          <FiAlertCircle size={12} />
                          {errorCount} {errorCount === 1 ? "error" : "errors"}{" "}
                          {m.two_pane_modal_to_fix()}
                        </Flex>
                      )}
                    </>
                  ) : (
                    <>
                      <Box color="green.500">
                        <FiCheck size={13} />
                      </Box>
                      <Text fontSize="sm" color="fg.muted">
                        {m.two_pane_modal_all_changes_saved()}
                      </Text>
                    </>
                  )}
                </Flex>
                <Button variant="ghost" size="sm" onClick={onClose}>
                  {m.button_cancel()}
                </Button>
                <Button
                  variant="outline"
                  size="sm"
                  onClick={onDiscard}
                  disabled={!dirty}
                  opacity={dirty ? 1 : 0.45}
                >
                  {m.two_pane_modal_discard_changes()}
                </Button>
                <Button
                  size="sm"
                  data-testid={saveTestId}
                  onClick={onSave}
                  loading={saving}
                  loadingText={m.two_pane_modal_saving()}
                  disabled={!dirty || saveDisabled || errorCount > 0}
                  opacity={
                    !dirty || saveDisabled || errorCount > 0 || saving ? 0.5 : 1
                  }
                >
                  <FiCheck size={12} />
                  {m.two_pane_modal_save_changes()}
                </Button>
              </Flex>
            )}
          </DialogContent>
        </DialogPositioner>
      </Portal>
    </DialogRoot>
  );
};

// --- Context for child sections to register refs ---
interface TwoPaneContextValue {
  registerRef: (id: string, el: HTMLElement | null) => void;
}

const TwoPaneContext = React.createContext<TwoPaneContextValue>({
  registerRef: () => {},
});

export const useTwoPaneRef = () => React.useContext(TwoPaneContext);

export interface ReadOnlyFieldsetProps {
  disabled?: boolean;
  children: React.ReactNode;
}

export const ReadOnlyFieldset: React.FC<ReadOnlyFieldsetProps> = ({
  disabled = false,
  children,
}) => (
  <fieldset
    disabled={disabled}
    style={{
      border: 0,
      padding: 0,
      margin: 0,
      minWidth: 0,
      opacity: disabled ? 0.7 : 1,
      pointerEvents: disabled ? "none" : undefined,
    }}
  >
    {children}
  </fieldset>
);

// --- TwoPaneSection: wraps each section's content with ref registration ---
interface TwoPaneSectionProps {
  id: string;
  children: React.ReactNode;
}

export const TwoPaneSection: React.FC<TwoPaneSectionProps> = ({
  id,
  children,
}) => {
  const { registerRef } = useTwoPaneRef();
  const ref = useCallback(
    (el: HTMLDivElement | null) => {
      registerRef(id, el);
    },
    [id, registerRef],
  );

  return (
    <Box ref={ref} data-section={id} scrollMarginTop="16px">
      {children}
    </Box>
  );
};
