package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/protobuf/proto"
)

const opSidecarCertRenew = "SIDECAR_CERT_RENEW"

// renewSidecarCertificates closes renewals whose runtime is no longer served,
// finishes unfinished renewals, then starts one where the stored certificate
// is inside the renew-before window or already expired.
func (l *Loop) renewSidecarCertificates(ctx context.Context) error {
	enabled, err := l.sidecarEnabled()
	if err != nil || !enabled {
		return err
	}
	if err := l.closeAbandonedRenewals(ctx); err != nil {
		return err
	}
	envs, err := l.DB.Queries().ListEnvironments(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, env := range envs {
		if err := l.renewEnvironment(ctx, env); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (l *Loop) closeAbandonedRenewals(ctx context.Context) error {
	var errs []error
	for _, state := range []lifecycle.JournalState{lifecycle.OpPending, lifecycle.OpExecuting, lifecycle.OpUncertain} {
		ops, err := l.DB.Queries().ListOperationsByState(ctx, string(state))
		if err != nil {
			return err
		}
		for _, op := range ops {
			if op.OperationType != opSidecarCertRenew {
				continue
			}
			keep, err := l.renewalStillCurrent(ctx, op)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if keep {
				continue
			}
			if err := l.closeRenewal(ctx, op); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (l *Loop) renewalStillCurrent(ctx context.Context, op sqlcgen.Operation) (bool, error) {
	runtime, err := l.DB.Queries().GetRuntimeInstance(ctx, op.TargetID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	env, err := l.DB.Queries().GetEnvironment(ctx, runtime.EnvironmentID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if env.ObservedState == string(lifecycle.EnvUnknown) || env.ObservedState == string(lifecycle.EnvError) {
		return true, nil
	}
	ok, err := l.runtimeStillServed(ctx, env, runtime)
	if err != nil || !ok {
		return false, err
	}
	latest, hasLatest, err := l.latest(ctx, env.ID)
	if err != nil || !hasLatest {
		return false, err
	}
	return latest.ID == runtime.ID, nil
}

func (l *Loop) runtimeStillServed(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance) (bool, error) {
	if env.DesiredState == lifecycle.DesiredDeleted {
		return false, nil
	}
	switch lifecycle.EnvState(env.ObservedState) {
	case lifecycle.EnvAbsent, lifecycle.EnvUnknown, lifecycle.EnvError:
		return false, nil
	}
	recreate, err := l.recreateOpen(ctx, env.ID)
	if err != nil || recreate {
		return false, err
	}
	if runtime.SidecarCertSerial == nil || *runtime.SidecarCertSerial == "" {
		return false, nil
	}
	return true, nil
}

func (l *Loop) closeRenewal(ctx context.Context, op sqlcgen.Operation) error {
	now := l.Now().UTC().Format(time.RFC3339Nano)
	switch op.State {
	case string(lifecycle.OpPending):
		_, err := Observe(ctx, dbTx(l.DB), op, lifecycle.OpWithdraw, 0, now, "runtime is no longer renewed")
		return err
	case string(lifecycle.OpExecuting):
		attempt, err := l.openRenewAttempt(ctx, op.ID)
		if err != nil {
			return err
		}
		moved, err := Observe(ctx, dbTx(l.DB), op, lifecycle.OpAmbiguous, attempt, now, "runtime is no longer renewed; file result not verified")
		if err != nil {
			return err
		}
		_, err = Observe(ctx, dbTx(l.DB), moved, lifecycle.OpDefinitiveFail, 0, now, "runtime is no longer renewed; file result not verified")
		return err
	case string(lifecycle.OpUncertain):
		_, err := Observe(ctx, dbTx(l.DB), op, lifecycle.OpDefinitiveFail, 0, now, "runtime is no longer renewed; file result not verified")
		return err
	default:
		return nil
	}
}

func (l *Loop) renewEnvironment(ctx context.Context, env sqlcgen.Environment) error {
	runtime, hasRuntime, err := l.latest(ctx, env.ID)
	if err != nil || !hasRuntime {
		return err
	}
	served, err := l.runtimeStillServed(ctx, env, runtime)
	if err != nil || !served {
		return err
	}
	if env.ObservedState == string(lifecycle.EnvUnknown) {
		return nil
	}
	if err := l.reconcileRenew(ctx, runtime); err != nil {
		return err
	}
	runtime, err = l.DB.Queries().GetRuntimeInstance(ctx, runtime.ID)
	if err != nil {
		return err
	}
	if !l.certNeedsRenewal(runtime) {
		return nil
	}
	return l.renewOne(ctx, env, runtime)
}

func (l *Loop) certNeedsRenewal(runtime sqlcgen.RuntimeInstance) bool {
	if runtime.SidecarCertNotAfter == nil || *runtime.SidecarCertNotAfter == "" {
		return false
	}
	until, err := time.Parse(time.RFC3339Nano, *runtime.SidecarCertNotAfter)
	if err != nil {
		return false
	}
	return !until.After(l.Now().Add(l.Policy.SidecarCertRenewBefore))
}

func (l *Loop) reconcileRenew(ctx context.Context, runtime sqlcgen.RuntimeInstance) error {
	for _, state := range []lifecycle.JournalState{lifecycle.OpPending, lifecycle.OpExecuting, lifecycle.OpUncertain} {
		ops, err := l.DB.Queries().ListOperationsByState(ctx, string(state))
		if err != nil {
			return err
		}
		for _, op := range ops {
			if op.OperationType != opSidecarCertRenew || op.TargetID != runtime.ID {
				continue
			}
			if err := l.finishRenew(ctx, runtime, op); err != nil {
				return err
			}
		}
	}
	return nil
}

func (l *Loop) renewOne(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance) error {
	serial := *runtime.SidecarCertSerial
	req := renewRequest(env, runtime, serial)
	fp, err := Fingerprint(req)
	if err != nil {
		return err
	}
	payload, err := proto.Marshal(req)
	if err != nil {
		return err
	}
	now := l.Now().UTC().Format(time.RFC3339Nano)
	result, err := Begin(ctx, dbTx(l.DB), sqlcgen.InsertOperationParams{
		ID: l.NewID(), ScopeType: "PROJECT", ScopeID: env.ProjectID,
		IdempotencyKey: "sidecar-cert-renew:" + runtime.ID + ":" + serial,
		Fingerprint:    fp, Payload: payload, OperationType: opSidecarCertRenew,
		TargetID: runtime.ID, CreatedAt: now,
	})
	if err != nil {
		return err
	}
	if result.Created {
		if err := hit("after_sidecar_renew_intent"); err != nil {
			return err
		}
	}
	return l.finishRenew(ctx, runtime, result.Operation)
}

func (l *Loop) finishRenew(ctx context.Context, runtime sqlcgen.RuntimeInstance, op sqlcgen.Operation) error {
	if op.State == string(lifecycle.OpSucceeded) || op.State == string(lifecycle.OpFailed) || op.State == string(lifecycle.OpAborted) {
		return nil
	}
	req, err := decodeRenew(op.Payload)
	if err != nil {
		return err
	}
	if req.GetExpectedGeneration() != runtime.Generation || req.GetTargetId() != runtime.ID {
		return fmt.Errorf("renewal generation does not match runtime %s", runtime.ID)
	}
	if op.State == string(lifecycle.OpPending) {
		moved, err := Authorize(ctx, dbTx(l.DB), op, l.NewID(), l.Now().UTC().Format(time.RFC3339Nano))
		if err != nil {
			return err
		}
		op = moved
	}
	if op.State == string(lifecycle.OpUncertain) {
		moved, err := Observe(ctx, dbTx(l.DB), op, lifecycle.OpSafeRetry, 0, l.Now().UTC().Format(time.RFC3339Nano), "safe retry")
		if err != nil {
			return err
		}
		op = moved
		if _, err := startAttempt(ctx, dbTx(l.DB), op.ID, l.NewID(), l.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	_, adopted, err := l.renewMaterial(runtime, req.GetSidecarCertSerial())
	if err != nil {
		_ = l.markRenewUncertain(ctx, op)
		return err
	}
	if !adopted {
		if _, err := l.Issuer.Issue(runtime.ID, runtime.Generation); err != nil {
			_ = l.markRenewUncertain(ctx, op)
			return err
		}
	}
	if err := hit("after_sidecar_renew_cert"); err != nil {
		return err
	}
	seen, err := l.Issuer.Inspect(runtime.ID, runtime.Generation)
	if err != nil {
		_ = l.markRenewUncertain(ctx, op)
		return err
	}
	if !l.pairCurrent(seen) {
		_ = l.markRenewUncertain(ctx, op)
		return fmt.Errorf("renewed certificate is not usable")
	}
	if seen.Serial == req.GetSidecarCertSerial() && runtime.SidecarCertSerial != nil && *runtime.SidecarCertSerial == seen.Serial {
		return l.observeRenew(ctx, op)
	}
	serial := seen.Serial
	until := seen.NotAfter.UTC().Format(time.RFC3339Nano)
	if err := l.DB.Queries().SetSidecarCertificate(ctx, sqlcgen.SetSidecarCertificateParams{
		SidecarCertSerial: &serial, SidecarCertNotAfter: &until, ID: runtime.ID,
	}); err != nil {
		return err
	}
	if err := hit("after_sidecar_renew_db"); err != nil {
		return err
	}
	return l.observeRenew(ctx, op)
}

func (l *Loop) renewMaterial(runtime sqlcgen.RuntimeInstance, replacing string) (CertMaterial, bool, error) {
	seen, err := l.Issuer.Inspect(runtime.ID, runtime.Generation)
	if err != nil {
		if errors.Is(err, ErrPairUnusable) {
			return CertMaterial{}, false, nil
		}
		return CertMaterial{}, false, err
	}
	if !l.pairCurrent(seen) {
		return CertMaterial{}, false, nil
	}
	if runtime.SidecarCertSerial != nil && seen.Serial == *runtime.SidecarCertSerial {
		if seen.Serial != replacing {
			return seen, true, nil
		}
		return CertMaterial{}, false, nil
	}
	if seen.Serial != replacing {
		return seen, true, nil
	}
	return CertMaterial{}, false, nil
}

func (l *Loop) pairCurrent(seen CertMaterial) bool {
	now := l.Now()
	if seen.Serial == "" || seen.NotAfter.IsZero() {
		return false
	}
	if !seen.NotBefore.IsZero() && now.Before(seen.NotBefore) {
		return false
	}
	return seen.NotAfter.After(now)
}

func (l *Loop) observeRenew(ctx context.Context, op sqlcgen.Operation) error {
	fresh, err := l.DB.Queries().GetOperation(ctx, op.ID)
	if err != nil {
		return err
	}
	if fresh.State == string(lifecycle.OpSucceeded) {
		return nil
	}
	attempt, err := l.openRenewAttempt(ctx, fresh.ID)
	if err != nil {
		return err
	}
	_, err = Observe(ctx, dbTx(l.DB), fresh, lifecycle.OpVerified, attempt, l.Now().UTC().Format(time.RFC3339Nano), "succeeded")
	return err
}

func (l *Loop) markRenewUncertain(ctx context.Context, op sqlcgen.Operation) error {
	fresh, err := l.DB.Queries().GetOperation(ctx, op.ID)
	if err != nil {
		return err
	}
	if fresh.State != string(lifecycle.OpExecuting) {
		return nil
	}
	attempt, err := l.openRenewAttempt(ctx, fresh.ID)
	if err != nil {
		return err
	}
	_, err = Observe(ctx, dbTx(l.DB), fresh, lifecycle.OpAmbiguous, attempt, l.Now().UTC().Format(time.RFC3339Nano), "uncertain")
	return err
}

func (l *Loop) openRenewAttempt(ctx context.Context, operationID string) (int64, error) {
	var number int64
	err := l.DB.WithTx(ctx, func(q *sqlcgen.Queries) error {
		attempt, err := q.GetOpenOperationAttempt(ctx, operationID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		number = attempt.AttemptNumber
		return nil
	})
	return number, err
}

func renewRequest(env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance, serial string) *apiv1.OperationRequest {
	return &apiv1.OperationRequest{
		OperationType: opSidecarCertRenew, TargetId: runtime.ID, EnvironmentId: env.ID,
		ProjectId: env.ProjectID, ExpectedGeneration: runtime.Generation, SidecarCertSerial: serial,
	}
}

func decodeRenew(payload []byte) (*apiv1.OperationRequest, error) {
	var req apiv1.OperationRequest
	if err := proto.Unmarshal(payload, &req); err != nil {
		return nil, err
	}
	if req.GetOperationType() != opSidecarCertRenew || req.GetTargetId() == "" || req.GetSidecarCertSerial() == "" {
		return nil, fmt.Errorf("renewal payload is incomplete")
	}
	return &req, nil
}
