import React, { useEffect, useState } from "react";
import {
  LogDataRequest,
  LogDataRequestSchema,
} from "../../../gen/ts/v1/service_pb";
import { backrestService } from "../../api/client";
import { Button } from "../ui/button";
import { Box, Spinner, Text, Center } from "@chakra-ui/react";
import { create } from "@bufbuild/protobuf";

import * as m from "../../paraglide/messages";
// TODO: refactor this to use the provider pattern
export const LogView = ({ logref }: { logref: string }) => {
  const [lines, setLines] = useState<string[]>([]);
  const [limit, setLimit] = useState(100);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (!logref) {
      setLoading(false);
      return;
    }

    const controller = new AbortController();
    setLines([]);
    setLoading(true);
    setError(null);

    (async () => {
      try {
        for await (const log of backrestService.getLogs(
          create(LogDataRequestSchema, {
            ref: logref,
          }),
          { signal: controller.signal },
        )) {
          // If we receive data, we are no longer "loading" in the sense of waiting for connection
          setLoading(false);
          const text = new TextDecoder("utf-8").decode(log.value);
          const lines = text.split("\n");
          setLines((prev) => {
            const copy = [...prev];
            if (copy.length === 0) {
              copy.push("");
            }
            copy[copy.length - 1] += lines[0];
            copy.push(...lines.slice(1));
            return copy;
          });
        }
      } catch (e: any) {
        if (
          e.name !== "AbortError" &&
          !e.message?.includes("signal is aborted without reason")
        ) {
          setError(e.message || m.log_view_failed_to_fetch_logs());
        }
      } finally {
        setLoading(false);
      }
    })();

    return () => {
      setLines([]);
      controller.abort();
    };
  }, [logref]);

  let displayLines = lines;
  if (lines.length > limit) {
    displayLines = lines.slice(0, limit);
  }

  return (
    <Box
      data-testid="log-view"
      overflowX="auto"
      overflowY="auto"
      maxH="300px"
      width="100%"
      bg="bg.muted"
      borderWidth="1px"
      borderColor="border.subtle"
      p={3}
      borderRadius="md"
      fontFamily="mono"
      fontSize="xs"
      lineHeight="1.5"
    >
      {error && (
        <Text color="fg.error" mb={2} fontWeight="bold">
          {m.log_view_error()} {error}
        </Text>
      )}

      {displayLines.map((line, i) => (
        <pre
          style={{ margin: "0px", whiteSpace: "pre", overflow: "visible" }}
          key={i}
        >
          {line}
        </pre>
      ))}

      {loading && lines.length === 0 && (
        <Center h="100%" minH="64px">
          <Spinner color="fg.muted" />
        </Center>
      )}

      {!loading && !error && displayLines.length === 0 && (
        <Text color="fg.muted">{m.log_view_no_output()}</Text>
      )}

      {lines.length > limit ? (
        <>
          <Button
            variant="ghost"
            size="xs"
            onClick={() => setLimit(limit * 10)}
            mt={2}
          >
            {m.log_view_show()} {Math.min(limit * 9, lines.length - limit)} {m.log_view_more_lines_out_of()}{" "}
            {lines.length} {m.log_view_available()}
          </Button>
        </>
      ) : null}
    </Box>
  );
};
