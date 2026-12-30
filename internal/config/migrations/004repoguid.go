package migrations

import (
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

// migration004RepoGuid is a no-op; empty Repo.Guid values are now resolved to
// real restic repository GUIDs at startup via NewPendingInitializeTask and
// migrateRepoOpGUIDs rather than stamping synthetic sha256(repo.Id) placeholders.
// Kept as a dedicated function (rather than &noop) so config version 2/3
// upgrades continue cleanly to CurrentVersion.
var migration004RepoGuid = func(config *v1.Config) error {
	return nil
}
