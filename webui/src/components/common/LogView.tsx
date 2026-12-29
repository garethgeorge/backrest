import React, { useEffect, useState } from "react";
import { LogDataRequestSchema } from "../../../gen/ts/v1/service_pb";
import { backrestService } from "../../api/client";
import { Button } from "../ui/button";
import { Box, Spinner, Text, Center } from "@chakra-ui/react";
import { create } from "@bufbuild/protobuf";

import * as m from "../../paraglide/messages";
// TODO: refactor this to use the provider pattern
export const LogView = ({ logref }: { logref: string }) => {
  const [logState, setLogState] = useState<{ lines: string[]; version: number }>(
    { lines: [], version: 0 },
  );
  const [limit, setLimit] = useState(100);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    setLimit(100);
    if (!logref) {
      setLogState({ lines: [], version: 0 });
      setLoading(false);
      setError(null);
      return;
    }

    const controller = new AbortController();
    const decoder = new TextDecoder("utf-8");
    const accLines: string[] = [];
    let version = 0;

    setLogState({ lines: accLines, version });
    setLoading(true);
    setError(null);

    const appendText = (text: string) => {
      if (!text) return;
      setLoading(false);
      const parts = text.split("\n");
      if (accLines.length === 0) {
        accLines.push("");
      }
      accLines[accLines.length - 1] += parts[0];
      for (let i = 1; i < parts.length; i++) {
        accLines.push(parts[i]);
      }
      setLogState({ lines: accLines, version: ++version });
    };

    (async () => {
      try {
        for await (const log of backrestService.getLogs(
          create(LogDataRequestSchema, {
            ref: logref,
          }),
          { signal: controller.signal },
        )) {
          if (controller.signal.aborted) return;
          appendText(decoder.decode(log.value, { stream: true }));
        }
        const tail = decoder.decode();
        if (!controller.signal.aborted && tail) {
          appendText(tail);
        }
      } catch (e: any) {
        if (controller.signal.aborted) return;
        setError(e?.message || m.log_view_failed_to_fetch_logs());
      } finally {
        if (!controller.signal.aborted) {
          setLoading(false);
        }
      }
    })();

    return () => {
      controller.abort();
    };
  }, [logref]);

  const { lines } = logState;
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
