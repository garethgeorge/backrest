package migrations

import (
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"go.uber.org/zap"
)

var migration003RelativeScheduling = func(config *v1.Config) error {
	zap.L().Info("applying config migration 003: relative scheduling")
	for _, repo := range config.Repos {
		if schedule := repo.GetPrunePolicy().GetSchedule(); schedule != nil {
			schedule.Clock = v1.Schedule_CLOCK_LAST_RUN_TIME
		}

		if schedule := repo.GetCheckPolicy().GetSchedule(); schedule != nil {
			schedule.Clock = v1.Schedule_CLOCK_LAST_RUN_TIME
		}
	}
	return nil
}
