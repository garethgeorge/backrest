package migrations

import v1 "github.com/garethgeorge/backrest/gen/go/v1"

// migration008ExternalConfigState migrates v7 Config.external_config_state
// into Config.storage_mode and per-repo Repo.guid_uri_hash.
var migration008ExternalConfigState = func(config *v1.Config) error {
	if config == nil || config.ExternalConfigState == nil {
		return nil
	}

	config.StorageMode = v1.Config_STORAGE_MODE_EXTERNAL_OVERLAY
	hashes := config.ExternalConfigState.GetRepoUriHashes()
	for _, r := range config.Repos {
		if r == nil || r.GetGuidUriHash() != "" {
			continue
		}
		if h := hashes[r.GetId()]; h != "" {
			r.GuidUriHash = h
		}
	}
	config.ExternalConfigState = nil
	return nil
}
