package config_test

import (
	// Register built-in hook handlers so ValidateConfig tests in package config
	// exercise full descriptor and action-specific validation.
	_ "github.com/garethgeorge/backrest/internal/hook/types"
)
