import React, { useEffect, useRef, useState } from "react";
import { Box, Flex, Text, Textarea } from "@chakra-ui/react";
import { FiDownload, FiTrash2, FiUpload } from "react-icons/fi";
import { FormModal } from "../common/FormModal";
import { ToggleField } from "../common/ToggleField";
import { Button } from "./button";
import { DEFAULT_CUSTOM_CSS_TEMPLATE, useAppTheme } from "../../lib/theme";
import * as m from "../../paraglide/messages";

export interface CustomThemeModalProps {
  isOpen: boolean;
  onClose: () => void;
}

export const CustomThemeModal: React.FC<CustomThemeModalProps> = ({
  isOpen,
  onClose,
}) => {
  const { customCss, customCssEnabled, saveCustomCss, clearCustomCss } =
    useAppTheme();
  const [draftCss, setDraftCss] = useState(customCss);
  const [draftEnabled, setDraftEnabled] = useState(customCssEnabled);
  const fileInputRef = useRef<HTMLInputElement | null>(null);

  useEffect(() => {
    if (isOpen) {
      setDraftCss(customCss);
      setDraftEnabled(customCssEnabled);
    }
  }, [isOpen, customCss, customCssEnabled]);

  const handleImportFile = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    if (!file) return;
    const text = await file.text();
    setDraftCss(text);
    setDraftEnabled(true);
    // Reset input value so re-importing the same file triggers onChange.
    e.target.value = "";
  };

  const handleExportFile = () => {
    const blob = new Blob([draftCss], { type: "text/css;charset=utf-8" });
    const url = URL.createObjectURL(blob);
    const link = document.createElement("a");
    link.href = url;
    link.download = "backrest-theme.css";
    document.body.appendChild(link);
    link.click();
    link.remove();
    URL.revokeObjectURL(url);
  };

  const handleReset = () => {
    setDraftCss("");
    setDraftEnabled(false);
    clearCustomCss();
  };

  const handleSave = () => {
    saveCustomCss(draftCss, draftEnabled);
    onClose();
  };

  return (
    <FormModal
      isOpen={isOpen}
      onClose={onClose}
      title={m.theme_custom_css_title()}
      size="large"
      footer={
        <Flex justify="space-between" align="center" width="full" gap={2}>
          <Button
            variant="ghost"
            size="sm"
            colorPalette="red"
            onClick={handleReset}
            disabled={!draftCss && !draftEnabled}
          >
            <FiTrash2 /> {m.theme_custom_css_reset()}
          </Button>
          <Flex gap={2}>
            <Button variant="outline" size="sm" onClick={onClose}>
              {m.button_cancel()}
            </Button>
            <Button colorPalette="blue" size="sm" onClick={handleSave}>
              {m.theme_custom_css_apply()}
            </Button>
          </Flex>
        </Flex>
      }
    >
      <Flex direction="column" gap={4}>
        <Text fontSize="sm" color="fg.muted">
          {m.theme_custom_css_description()}
        </Text>

        <Flex justify="space-between" align="center" flexWrap="wrap" gap={2}>
          <ToggleField
            checked={draftEnabled}
            onChange={setDraftEnabled}
            label={m.theme_custom_css_enable()}
            testId="custom-css-enable-toggle"
          />
          <Flex gap={2}>
            <input
              ref={fileInputRef}
              type="file"
              accept=".css,text/css"
              onChange={handleImportFile}
              style={{ display: "none" }}
              data-testid="custom-css-file-input"
            />
            <Button
              variant="outline"
              size="xs"
              onClick={() => fileInputRef.current?.click()}
            >
              <FiUpload /> {m.theme_custom_css_import()}
            </Button>
            <Button
              variant="outline"
              size="xs"
              onClick={handleExportFile}
              disabled={!draftCss.trim()}
            >
              <FiDownload /> {m.theme_custom_css_export()}
            </Button>
          </Flex>
        </Flex>

        <Box>
          <Textarea
            value={draftCss}
            onChange={(e) => setDraftCss(e.target.value)}
            placeholder={DEFAULT_CUSTOM_CSS_TEMPLATE}
            fontFamily="monospace"
            fontSize="xs"
            rows={14}
            spellCheck={false}
            data-testid="custom-css-textarea"
          />
        </Box>
      </Flex>
    </FormModal>
  );
};
