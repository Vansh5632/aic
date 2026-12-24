package journal

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

func (l *Loop) retireExposures(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance, hasRuntime bool) (bool, error) {
	mode := "PLANNED"
	deadline := l.Now().Add(time.Second)
	drain, err := l.DB.Queries().GetLatestExposureDrain(ctx, env.ID)
	if err == nil {
		mode = drain.Mode
		if parsed, parseErr := time.Parse(time.RFC3339Nano, drain.DrainDeadlineAt); parseErr == nil {
			deadline = parsed
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	gen := int64(1)
	if hasRuntime {
		gen = runtime.Generation
	}
	return l.Exposures.RetireEnvironment(ctx, env.ID, gen, mode, deadline)
}
