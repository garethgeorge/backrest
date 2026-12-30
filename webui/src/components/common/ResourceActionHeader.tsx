import React from "react";
import { Box, Flex, Heading, IconButton } from "@chakra-ui/react";
import { FiChevronDown } from "react-icons/fi";
import { SpinButton } from "./SpinButton";
import { MenuContent, MenuRoot, MenuTrigger } from "../ui/menu";
import * as m from "../../paraglide/messages";

export interface ResourceActionHeaderProps {
  title: React.ReactNode;
  secondaryAction?: React.ReactNode;
  primaryLabel?: React.ReactNode;
  onPrimaryClick?: () => Promise<void>;
  primaryTestId?: string;
  primaryDisabled?: boolean;
  menuItems?: React.ReactNode;
  moreActionsLabel?: string;
  metadata?: React.ReactNode;
}

/** Shared header with wrapping title, optional secondary action, optional primary SpinButton / action menu, and metadata row. */
export const ResourceActionHeader: React.FC<ResourceActionHeaderProps> = ({
  title,
  secondaryAction,
  primaryLabel,
  onPrimaryClick,
  primaryTestId,
  primaryDisabled,
  menuItems,
  moreActionsLabel,
  metadata,
}) => {
  const hasPrimary = Boolean(primaryLabel && onPrimaryClick);
  const hasMenu = Boolean(menuItems);

  return (
    <Box mb={4}>
      <Flex gap={4} align="center" wrap="wrap">
        <Heading size="xl" minW={0} overflowWrap="anywhere">
          {title}
        </Heading>
        <Box flex="1" />

        <Flex gap={2} align="center" wrap="wrap">
          {secondaryAction}
          {(hasPrimary || hasMenu) && (
            <Flex align="center">
              {hasPrimary && onPrimaryClick && (
                <SpinButton
                  type="primary"
                  onClickAsync={onPrimaryClick}
                  data-testid={primaryTestId}
                  disabled={primaryDisabled}
                  borderRightRadius={hasMenu ? 0 : undefined}
                >
                  {primaryLabel}
                </SpinButton>
              )}
              {hasMenu && (
                <MenuRoot>
                  <MenuTrigger asChild>
                    <IconButton
                      variant="subtle"
                      colorPalette="blue"
                      borderLeftRadius={hasPrimary ? 0 : undefined}
                      borderLeftWidth={hasPrimary ? "1px" : undefined}
                      borderLeftColor={hasPrimary ? "blue.300" : undefined}
                      _dark={
                        hasPrimary
                          ? { borderLeftColor: "blue.700" }
                          : undefined
                      }
                      ml={hasPrimary ? "-1px" : undefined}
                      aria-label={moreActionsLabel ?? m.plan_view_more_actions()}
                    >
                      <FiChevronDown />
                    </IconButton>
                  </MenuTrigger>
                  <MenuContent>{menuItems}</MenuContent>
                </MenuRoot>
              )}
            </Flex>
          )}
        </Flex>
      </Flex>
      {metadata && (
        <Flex
          wrap="wrap"
          align="center"
          gap={2}
          mt={2}
          fontSize="xs"
          color="fg.muted"
        >
          {metadata}
        </Flex>
      )}
    </Box>
  );
};
