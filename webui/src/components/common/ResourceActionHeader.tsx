import React from "react";
import { Box, Flex, Heading, IconButton } from "@chakra-ui/react";
import { FiChevronDown } from "react-icons/fi";
import { SpinButton } from "./SpinButton";
import { MenuContent, MenuRoot, MenuTrigger } from "../ui/menu";
import * as m from "../../paraglide/messages";

export interface ResourceActionHeaderProps {
  title: React.ReactNode;
  secondaryAction?: React.ReactNode;
  primaryLabel: React.ReactNode;
  onPrimaryClick: () => Promise<void>;
  primaryTestId?: string;
  menuItems: React.ReactNode;
  moreActionsLabel?: string;
  metadata?: React.ReactNode;
}

/** Shared header with wrapping title, optional secondary action, primary SpinButton, action menu, and metadata row. */
export const ResourceActionHeader: React.FC<ResourceActionHeaderProps> = ({
  title,
  secondaryAction,
  primaryLabel,
  onPrimaryClick,
  primaryTestId,
  menuItems,
  moreActionsLabel,
  metadata,
}) => {
  return (
    <Box mb={4}>
      <Flex gap={4} align="center" wrap="wrap">
        <Heading size="xl" minW={0} overflowWrap="anywhere">
          {title}
        </Heading>
        <Box flex="1" />

        <Flex gap={2} align="center" wrap="wrap">
          {secondaryAction}
          <Flex align="center">
            <SpinButton
              type="primary"
              onClickAsync={onPrimaryClick}
              data-testid={primaryTestId}
              borderRightRadius={0}
            >
              {primaryLabel}
            </SpinButton>
            <MenuRoot>
              <MenuTrigger asChild>
                <IconButton
                  variant="subtle"
                  colorPalette="blue"
                  borderLeftRadius={0}
                  borderLeftWidth="1px"
                  borderLeftColor="blue.300"
                  _dark={{ borderLeftColor: "blue.700" }}
                  ml="-1px"
                  aria-label={moreActionsLabel ?? m.plan_view_more_actions()}
                >
                  <FiChevronDown />
                </IconButton>
              </MenuTrigger>
              <MenuContent>{menuItems}</MenuContent>
            </MenuRoot>
          </Flex>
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
