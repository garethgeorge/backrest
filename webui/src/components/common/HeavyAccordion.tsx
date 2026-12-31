import React, { useEffect, useRef, useState } from "react";
import {
  AccordionItem,
  AccordionItemContent,
  AccordionItemTrigger,
  AccordionRoot,
} from "../ui/accordion";
import { Flex, Text } from "@chakra-ui/react";

export interface HeavyAccordionItem {
  key: string;
  label: string;
  badge?: React.ReactNode;
  children: React.ReactNode;
  /** Optional data-testid applied to this item's accordion trigger. */
  testId?: string;
}

interface HeavyAccordionProps {
  items: HeavyAccordionItem[];
  defaultExpanded?: string[];
}

export const HeavyAccordion = ({
  items,
  defaultExpanded = [],
}: HeavyAccordionProps) => {
  const [openKeys, setOpenKeys] = useState<string[]>(() => [...defaultExpanded]);
  const seenDefaultsRef = useRef<Set<string>>(new Set(defaultExpanded));

  useEffect(() => {
    const newlyExpanded = defaultExpanded.filter(
      (k) => !seenDefaultsRef.current.has(k),
    );
    if (newlyExpanded.length > 0) {
      newlyExpanded.forEach((k) => seenDefaultsRef.current.add(k));
      setOpenKeys((prev) => Array.from(new Set([...prev, ...newlyExpanded])));
    }
  }, [defaultExpanded]);

  const openSet = new Set(openKeys);

  return (
    <AccordionRoot
      collapsible
      multiple
      value={openKeys}
      variant="plain"
      onValueChange={(e) => setOpenKeys(e.value)}
    >
      {items.map((item) => (
        <AccordionItem key={item.key} value={item.key} border="none">
          <AccordionItemTrigger py={2} data-testid={item.testId}>
            <Flex align="center" gap={2} minW={0}>
              <Text fontSize="sm" fontWeight="medium">
                {item.label}
              </Text>
              {item.badge}
            </Flex>
          </AccordionItemTrigger>
          <AccordionItemContent pb={4}>
            {openSet.has(item.key) ? item.children : null}
          </AccordionItemContent>
        </AccordionItem>
      ))}
    </AccordionRoot>
  );
};
