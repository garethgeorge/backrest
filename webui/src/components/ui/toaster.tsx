"use client";

import {
  Toaster as ChakraToaster,
  Portal,
  Spinner,
  Stack,
  Toast,
  createToaster,
} from "@chakra-ui/react";

// Toasts sit above dialogs, so they must not cover dialog footers where the
// primary actions (Submit/Save) live; top-end keeps them clear of those.
export const toaster = createToaster({
  placement: "top-end",
  pauseOnPageIdle: true,
});

export const Toaster = () => {
  return (
    <Portal>
      {/* Omit tabindex on the toast group/root containers so mousedown text
          selection over an open modal does not fire focusin into Zag's dialog
          focus trap (which would refocus the modal and collapse the selection). */}
      <ChakraToaster toaster={toaster} tabIndex={null as any}>
        {(toast: any) => (
          // Modal dialogs set `body { pointer-events: none }` via Zag's
          // dismissable layer; keep pointer-events enabled on each toast card
          // (not the group wrapper) so toasts stay selectable, hover-pausable,
          // and closeable over open modals without blocking background clicks.
          <Toast.Root
            width={{ md: "500px" }}
            pointerEvents="auto"
            tabIndex={null as any}
          >
            {toast.type === "loading" ? (
              <Spinner size="sm" color="blue.solid" />
            ) : (
              // @ts-ignore
              <Toast.Indicator />
            )}
            <Stack gap="1" flex="1" maxWidth="100%" userSelect="text">
              {toast.title && (
                // @ts-ignore
                <Toast.Title userSelect="text">{toast.title}</Toast.Title>
              )}
              {toast.description && (
                // @ts-ignore
                <Toast.Description userSelect="text">
                  {toast.description}
                </Toast.Description>
              )}
            </Stack>
            {toast.action && (
              // @ts-ignore
              <Toast.ActionTrigger>{toast.action.label}</Toast.ActionTrigger>
            )}
            {/* @ts-ignore */}
            <Toast.CloseTrigger />
          </Toast.Root>
        )}
      </ChakraToaster>
    </Portal>
  );
};
