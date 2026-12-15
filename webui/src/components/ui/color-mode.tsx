"use client";

import type { IconButtonProps } from "@chakra-ui/react";
import { Box, ClientOnly, Flex, IconButton, Skeleton, Text } from "@chakra-ui/react";
import { ThemeProvider, useTheme } from "next-themes";
import type { ThemeProviderProps } from "next-themes";
import * as React from "react";
import { FiCheck, FiCode } from "react-icons/fi";
import { LuMonitor, LuMoon, LuPalette, LuSun } from "react-icons/lu";

import * as m from "../../paraglide/messages";
import {
  BUILT_IN_THEMES,
  ThemeDefinition,
  ThemeId,
  useAppTheme,
} from "../../lib/theme";
import {
  MenuContent,
  MenuItem,
  MenuRoot,
  MenuSeparator,
  MenuTrigger,
} from "./menu";
import { CustomThemeModal } from "./CustomThemeModal";

export interface ColorModeProviderProps extends ThemeProviderProps {}

export function ColorModeProvider(props: ColorModeProviderProps) {
  return (
    <ThemeProvider attribute="class" disableTransitionOnChange {...props} />
  );
}

export function useColorMode() {
  const { resolvedTheme, setTheme } = useTheme();
  const toggleColorMode = () => {
    setTheme(resolvedTheme === "light" ? "dark" : "light");
  };
  return {
    colorMode: resolvedTheme,
    setColorMode: setTheme,
    toggleColorMode,
  };
}

export function useColorModeValue<T>(light: T, dark: T) {
  const { colorMode } = useColorMode();
  return colorMode === "dark" ? dark : light;
}

function getThemeLabel(id: ThemeId): string {
  switch (id) {
    case "system":
      return m.theme_system();
    case "light":
      return m.theme_light();
    case "dark":
      return m.theme_dark();
    case "nord":
      return m.theme_nord();
    case "dracula":
      return m.theme_dracula();
    case "catppuccin-mocha":
      return m.theme_catppuccin_mocha();
    case "catppuccin-latte":
      return m.theme_catppuccin_latte();
    case "solarized-dark":
      return m.theme_solarized_dark();
    case "solarized-light":
      return m.theme_solarized_light();
  }
}

const ThemeItemIcon = ({ theme }: { theme: ThemeDefinition }) => {
  if (theme.id === "system") return <LuMonitor />;
  if (theme.id === "light") return <LuSun />;
  if (theme.id === "dark") return <LuMoon />;
  return (
    <Box
      boxSize="14px"
      borderRadius="full"
      background={theme.swatch.bg}
      borderWidth="2px"
      borderColor={theme.swatch.accent}
      flexShrink={0}
    />
  );
};

export interface ColorModeButtonProps extends IconButtonProps {}

export const ColorModeButton = React.forwardRef<
  HTMLButtonElement,
  ColorModeButtonProps
>(function ColorModeButton(props, ref) {
  const {
    themeId,
    activeTheme,
    setAppTheme,
    customCss,
    customCssEnabled,
  } = useAppTheme();
  const [customModalOpen, setCustomModalOpen] = React.useState(false);

  const baseThemes = BUILT_IN_THEMES.filter((t) => t.cssTheme === null);
  const cssThemes = BUILT_IN_THEMES.filter((t) => t.cssTheme !== null);
  const hasActiveCustomCss = customCssEnabled && customCss.trim().length > 0;

  return (
    <ClientOnly fallback={<Skeleton boxSize="8" />}>
      <MenuRoot positioning={{ placement: "bottom-end" }}>
        <MenuTrigger asChild>
          <IconButton
            variant="ghost"
            aria-label={m.color_mode_toggle_color_mode()}
            size="sm"
            ref={ref}
            _hover={{ bg: "whiteAlpha.200" }}
            data-testid="color-mode-menu-trigger"
            {...props}
            css={{
              _icon: {
                width: "5",
                height: "5",
              },
            }}
          >
            {activeTheme.cssTheme || hasActiveCustomCss ? (
              <LuPalette />
            ) : (
              <ColorModeIcon />
            )}
          </IconButton>
        </MenuTrigger>
        <MenuContent minW="210px" zIndex={1500}>
          {baseThemes.map((theme) => (
            <MenuItem
              key={theme.id}
              value={theme.id}
              onClick={() => setAppTheme(theme.id)}
              data-testid={`theme-option-${theme.id}`}
            >
              <Flex align="center" justify="space-between" width="full" gap={2}>
                <Flex align="center" gap={2}>
                  <ThemeItemIcon theme={theme} />
                  <Text fontSize="sm">{getThemeLabel(theme.id)}</Text>
                </Flex>
                {themeId === theme.id && <FiCheck />}
              </Flex>
            </MenuItem>
          ))}

          <MenuSeparator />

          {cssThemes.map((theme) => (
            <MenuItem
              key={theme.id}
              value={theme.id}
              onClick={() => setAppTheme(theme.id)}
              data-testid={`theme-option-${theme.id}`}
            >
              <Flex align="center" justify="space-between" width="full" gap={2}>
                <Flex align="center" gap={2}>
                  <ThemeItemIcon theme={theme} />
                  <Text fontSize="sm">{getThemeLabel(theme.id)}</Text>
                </Flex>
                {themeId === theme.id && <FiCheck />}
              </Flex>
            </MenuItem>
          ))}

          <MenuSeparator />

          <MenuItem
            value="custom-css"
            onClick={() => setCustomModalOpen(true)}
            data-testid="theme-option-custom-css"
          >
            <Flex align="center" justify="space-between" width="full" gap={2}>
              <Flex align="center" gap={2}>
                <FiCode />
                <Text fontSize="sm">{m.theme_custom_css_menu()}</Text>
              </Flex>
              {hasActiveCustomCss && (
                <Box boxSize="8px" borderRadius="full" bg="blue.500" />
              )}
            </Flex>
          </MenuItem>
        </MenuContent>
      </MenuRoot>

      <CustomThemeModal
        isOpen={customModalOpen}
        onClose={() => setCustomModalOpen(false)}
      />
    </ClientOnly>
  );
});

export const ColorModeIcon = () => {
  const { colorMode } = useColorMode();
  return colorMode === "dark" ? <LuMoon /> : <LuSun />;
};
