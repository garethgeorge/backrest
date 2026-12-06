import React from "react";
import { Box, Flex, Group, Heading, IconButton } from "@chakra-ui/react";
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
}

/** Shared header with wrapping title, optional secondary action, primary SpinButton, and action menu. */
export const ResourceActionHeader: React.FC<ResourceActionHeaderProps> = ({
  title,
  secondaryAction,
  primaryLabel,
  onPrimaryClick,
  primaryTestId,
  menuItems,
  moreActionsLabel,
}) => {
  return (
    <Flex gap={4} align="center" wrap="wrap" mb={4}>
      <Heading size="xl" minW={0} overflowWrap="anywhere">
        {title}
      </Heading>
      <Box flex="1" />

      <Flex gap={2} align="center" wrap="wrap">
        {secondaryAction}
        <Group attached>
          <SpinButton
            type="primary"
            onClickAsync={onPrimaryClick}
            data-testid={primaryTestId}
          >
            {primaryLabel}
          </SpinButton>
          <MenuRoot>
            <MenuTrigger asChild>
              <IconButton
                variant="subtle"
                colorPalette="blue"
                aria-label={moreActionsLabel ?? m.plan_view_more_actions()}
              >
                <FiChevronDown />
              </IconButton>
            </MenuTrigger>
            <MenuContent>{menuItems}</MenuContent>
          </MenuRoot>
        </Group>
      </Flex>
    </Flex>
  );
};
