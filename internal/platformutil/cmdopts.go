package platformutil

import "time"

// GracefulCancelTimeout is the grace period given to canceled subprocesses
// (e.g. restic) to clean up after receiving SIGINT before forced termination.
const GracefulCancelTimeout = 5 * time.Second
