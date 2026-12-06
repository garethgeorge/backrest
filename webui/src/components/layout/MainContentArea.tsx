import { Box } from "@chakra-ui/react";
import {
  BreadcrumbRoot,
  BreadcrumbLink,
  BreadcrumbCurrentLink,
} from "../ui/breadcrumb";
import React from "react";

interface BreadcrumbItem {
  title: string;
  onClick?: () => void;
}

export const MainContentAreaTemplate = ({
  breadcrumbs,
  children,
}: {
  breadcrumbs: BreadcrumbItem[];
  children: React.ReactNode;
}) => {
  return (
    <Box px={{ base: 4, md: 8 }} py={5} maxW="1360px" mx="auto" w="full">
      {breadcrumbs.length > 0 && (
        <BreadcrumbRoot mb={4}>
          {breadcrumbs.map((b, i) => {
            const isLast = i === breadcrumbs.length - 1;
            if (isLast) {
              return (
                <BreadcrumbCurrentLink key={i}>{b.title}</BreadcrumbCurrentLink>
              );
            }
            return (
              <BreadcrumbLink
                key={i}
                onClick={b.onClick}
                cursor={b.onClick ? "pointer" : "default"}
                color={b.onClick ? "blue.fg" : "inherit"}
              >
                {b.title}
              </BreadcrumbLink>
            );
          })}
        </BreadcrumbRoot>
      )}
      <Box minH={280}>{children}</Box>
    </Box>
  );
};
