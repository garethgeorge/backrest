package orchestrator

import (
	"fmt"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/oplog"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

// SeparateClonedRepos repairs configs written before clone detection existed, in which two
// configured repos — copies of the same repository whose snapshots have since diverged — share
// one guid. Every such repo after the first gets its own guid (config.SeparateClonedRepoGUIDs)
// and the operations it recorded move to that guid, so the copies stop sharing one snapshot
// index. Operations are moved before the config is written: if the process stops in between,
// the next start finds the duplicate again and the move is a no-op for what already moved.
// Every copy in an affected group is then re-indexed, since while they shared a guid each copy's
// indexing marked the other's snapshots forgotten. Call at startup, before Run.
func (o *Orchestrator) SeparateClonedRepos() error {
	cfgMgr, log := o.configMgr, o.OpLog
	if cfgMgr == nil || log == nil {
		return nil
	}
	cfg, err := cfgMgr.Get()
	if err != nil {
		return fmt.Errorf("get config: %w", err)
	}
	planned := proto.Clone(cfg).(*v1.Config)
	changed := config.SeparateClonedRepoGUIDs(planned)
	if len(changed) == 0 {
		return nil
	}

	for _, old := range changed {
		newGUID := config.FindRepo(planned, old.Id).GetGuid()
		repoID := old.Id
		// Not filtered by instance: index operations carry the instance that created the snapshot
		// (from its tags), which needn't be this one.
		q := oplog.Query{}.SetRepoGUID(old.Guid)
		q.DeprecatedRepoID = &repoID
		moved := 0
		if err := log.Transform(q, func(op *v1.Operation) (*v1.Operation, error) {
			op.RepoGuid = newGUID
			moved++
			return op, nil
		}); err != nil {
			return fmt.Errorf("move operations of repo %q to its own guid: %w", old.Id, err)
		}
		zap.L().Warn("repo shares its repository ID with another configured repo; giving it its own guid so their snapshot histories stay separate",
			zap.String("repo", old.Id), zap.String("repository_id", old.Guid), zap.Int("operations_moved", moved))
	}

	if err := cfgMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
		if len(config.SeparateClonedRepoGUIDs(c)) == 0 {
			return nil, nil
		}
		c.Modno++
		return c, nil
	}); err != nil {
		return fmt.Errorf("update config: %w", err)
	}
	if err := o.RefreshConfig(); err != nil {
		return fmt.Errorf("apply config: %w", err)
	}

	affected := map[string]bool{}
	for _, old := range changed {
		affected[old.Guid] = true
	}
	updated, err := cfgMgr.Get()
	if err != nil {
		return fmt.Errorf("get config: %w", err)
	}
	var reindex []*v1.Repo
	for _, r := range updated.Repos {
		if affected[config.RepoEngineID(r)] {
			reindex = append(reindex, r)
		}
	}
	o.scheduleSnapshotIndexForRepos(reindex)
	return nil
}
