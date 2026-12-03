package admission

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

// SupervisorClaim is a registration the certificate check already accepted.
type SupervisorClaim struct {
	EnvironmentID        string
	RuntimeID            string
	Generation           int64
	SupervisorInstanceID string
	Serial               string
}

// SupervisorGrant is the session assigned to one registration.
type SupervisorGrant struct {
	SessionID string
	Epoch     uint64
}

// RegisterSupervisor records a connected supervisor session.
// An existing session is replaced with a higher epoch.
func (s *Service) RegisterSupervisor(ctx context.Context, claim SupervisorClaim) (SupervisorGrant, error) {
	var grant SupervisorGrant
	err := s.DB.WithTx(ctx, func(q *sqlcgen.Queries) error {
		rt, err := q.GetRuntimeInstance(ctx, claim.RuntimeID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrRejected
		}
		if err != nil {
			return err
		}
		if rt.EnvironmentID != claim.EnvironmentID || rt.Generation != claim.Generation {
			return ErrRejected
		}
		if claim.SupervisorInstanceID == "" || claim.Serial == "" || rt.SidecarCertSerial == nil || *rt.SidecarCertSerial != claim.Serial {
			return ErrRejected
		}
		if !certStillValid(rt.SidecarCertNotAfter, s.Now()) {
			return ErrRejected
		}
		now := s.Now().UTC().Format(time.RFC3339Nano)
		sess, err := q.GetSupervisorSession(ctx, rt.ID)
		if errors.Is(err, sql.ErrNoRows) {
			id := s.NewID()
			if err := q.InsertSupervisorSession(ctx, sqlcgen.InsertSupervisorSessionParams{
				RuntimeInstanceID: rt.ID, SessionID: id, Epoch: 1,
				SupervisorInstanceID: claim.SupervisorInstanceID, Connected: 1, UpdatedAt: now,
			}); err != nil {
				return err
			}
			grant = SupervisorGrant{SessionID: id, Epoch: 1}
			return nil
		}
		if err != nil {
			return err
		}
		next := sess.Epoch + 1
		if next < 1 {
			return journal.ErrStale
		}
		id := s.NewID()
		rows, err := q.ReplaceSupervisorSession(ctx, sqlcgen.ReplaceSupervisorSessionParams{
			SessionID: id, Epoch: next, SupervisorInstanceID: claim.SupervisorInstanceID,
			UpdatedAt: now, RuntimeInstanceID: rt.ID, Epoch_2: next,
		})
		if err != nil {
			return err
		}
		if rows != 1 {
			return journal.ErrStale
		}
		grant = SupervisorGrant{SessionID: id, Epoch: uint64(next)}
		return nil
	})
	return grant, err
}

// ReportSupervisor accepts a report from the current connected epoch.
func (s *Service) ReportSupervisor(ctx context.Context, runtimeID string, epoch uint64) error {
	sess, err := s.DB.Queries().GetSupervisorSession(ctx, runtimeID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (sess.Connected != 1 || uint64(sess.Epoch) != epoch)) {
		return journal.ErrStale
	}
	return err
}

// DisconnectSupervisor marks one epoch disconnected. A newer epoch is left connected.
func (s *Service) DisconnectSupervisor(ctx context.Context, runtimeID string, epoch uint64) error {
	_, err := s.DB.Queries().DisconnectSupervisorSession(ctx, sqlcgen.DisconnectSupervisorSessionParams{
		UpdatedAt: s.Now().UTC().Format(time.RFC3339Nano), RuntimeInstanceID: runtimeID, Epoch: int64(epoch),
	})
	return err
}

// DisconnectAllSupervisors marks every supervisor session disconnected.
func (s *Service) DisconnectAllSupervisors(ctx context.Context) error {
	return s.DB.Queries().DisconnectAllSupervisorSessions(ctx, s.Now().UTC().Format(time.RFC3339Nano))
}

// SupervisorStatus reports the latest runtime's supervisor session.
// An environment with no session is disconnected at epoch 0.
func (s *Service) SupervisorStatus(ctx context.Context, environmentID string) (bool, int64, error) {
	rt, err := s.DB.Queries().GetLatestRuntime(ctx, environmentID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	sess, err := s.DB.Queries().GetSupervisorSession(ctx, rt.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	return sess.Connected == 1, sess.Epoch, nil
}

func (s *Service) supervisorAllowsSubmit(ctx context.Context, q *sqlcgen.Queries, env sqlcgen.Environment) error {
	if env.ObservedState != string(lifecycle.EnvRunning) {
		return nil
	}
	rt, err := q.GetLatestRuntime(ctx, env.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if rt.SidecarCertSerial == nil || *rt.SidecarCertSerial == "" {
		return nil
	}
	sess, err := q.GetSupervisorSession(ctx, rt.ID)
	connected := err == nil && sess.Connected == 1
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if !lifecycle.SubmitAllowed(lifecycle.EnvRunning, connected, certStillValid(rt.SidecarCertNotAfter, s.Now())) {
		return fmt.Errorf("supervisor is not connected: %w", ErrRejected)
	}
	return nil
}

func certStillValid(raw *string, now time.Time) bool {
	if raw == nil || *raw == "" {
		return false
	}
	until, err := time.Parse(time.RFC3339Nano, *raw)
	return err == nil && until.After(now)
}
