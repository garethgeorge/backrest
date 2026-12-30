package migrations_test

// Register built-in hook descriptors and action validators so migration tests
// exercise spec.ValidateHook against the real handlers.
import (
	_ "github.com/garethgeorge/backrest/internal/hook/types"
)
