package restic

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
)

// DiffChange is one changed path reported by a snapshot diff. Modifier is restic's modifier
// column: "+" (added), "-" (removed), or a combination of "M" (content), "T" (type), "U"
// (metadata) and "?" (suspected bitrot). Directory paths end in "/".
type DiffChange struct {
	Path     string `json:"path"`
	Modifier string `json:"modifier"`
}

// Diff runs `restic diff --json snapshotA snapshotB` and calls onChange for every changed path,
// streaming the output rather than buffering it: a diff of two large snapshots can run to
// millions of lines.
func (r *Repo) Diff(ctx context.Context, snapshotA, snapshotB string, onChange func(DiffChange), opts ...GenericOption) error {
	cmd := r.commandWithContext(ctx, []string{"diff", "--json", snapshotA, snapshotB}, opts...)
	errorCollector := errorMessageCollector{}
	// stdout is deliberately not mirrored to the operation log — it can be enormous.
	r.handleOutput(cmd, withStdErrTo(&errorCollector))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("diff: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return errorCollector.AddCmdOutputToError(cmd, err)
	}

	parseErr := parseDiffJSON(stdout, onChange)
	if parseErr != nil {
		_, _ = io.Copy(io.Discard, stdout) // let restic finish writing so Wait can't block on a full pipe
	}
	if err := cmd.Wait(); err != nil {
		return errorCollector.AddCmdOutputToError(cmd, err)
	}
	if parseErr != nil {
		return errorCollector.AddCmdOutputToError(cmd, fmt.Errorf("parsing diff output: %w", parseErr))
	}
	return nil
}

// parseDiffJSON reads `restic diff --json` output: one JSON object per line, of which only
// "change" messages are paths (the trailing "statistics" message is skipped).
func parseDiffJSON(output io.Reader, onChange func(DiffChange)) error {
	scanner := bufio.NewScanner(output)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var msg struct {
			MessageType string `json:"message_type"`
			DiffChange
		}
		if err := json.Unmarshal(line, &msg); err != nil {
			return fmt.Errorf("line %q: %w", line, err)
		}
		if msg.MessageType == "change" && msg.Path != "" {
			onChange(msg.DiffChange)
		}
	}
	return scanner.Err()
}
