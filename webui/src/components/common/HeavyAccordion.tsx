import React, { useEffect, useState } from "react";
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
  const [visitedKeys, setVisitedKeys] = useState<Set<string>>(new Set());

  useEffect(() => {
    if (defaultExpanded.length > 0) {
      setVisitedKeys((prev) => {
        let changed = false;
        for (const k of defaultExpanded) {
          if (!prev.has(k)) {
            changed = true;
            break;
          }
        }
        if (changed) {
          const next = new Set(prev);
          defaultExpanded.forEach((k) => next.add(k));
          return next;
        }
        return prev;
      });
    }
  }, [defaultExpanded.join(",")]);

  const handleAccordionChange = (e: { value: string[] }) => {
    setVisitedKeys((prev) => {
      let changed = false;
      for (const k of e.value) {
        if (!prev.has(k)) {
          changed = true;
          break;
        }
      }
      if (changed) {
        const next = new Set(prev);
        e.value.forEach((k) => next.add(k));
        return next;
      }
      return prev;
    });
  };

  return (
    <AccordionRoot
      collapsible
      multiple
      defaultValue={defaultExpanded}
      variant="plain"
      onValueChange={handleAccordionChange}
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
            {visitedKeys.has(item.key) || defaultExpanded.includes(item.key)
              ? item.children
              : null}
          </AccordionItemContent>
        </AccordionItem>
      ))}
    </AccordionRoot>
  );
};
