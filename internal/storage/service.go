package storage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/protobuf/proto"
)

const (
	opCreate = "CREATE_RESOURCE"
	opDelete = "DELETE_RESOURCE"
	opBind   = "BIND_STORAGE"
	opUnbind = "UNBIND_STORAGE"
	opOwner  = "CHANGE_OWNER"
)

// Config is the daemon's storage configuration. Durations and ids have no compiled default.
type Config struct {
	Root       string
	ImportRoot string
	GitTimeout time.Duration
	JobUID     uint32
	JobGID     uint32
	Remap      Remap
	UIDBase    uint32
	GIDBase    uint32
	IDCount    uint32
}

// Service records storage operations and performs the filesystem effect.
type Service struct {
	DB     *store.DB
	Config Config
	Now    func() time.Time
	NewID  func() string
	// Clone overrides the git command in tests.
	Clone func(ctx context.Context, raw, dest string) error
	// Quotas applies the XFS project quota. Nil skips the quota step when the request has no quota.
	Quotas QuotaControl
	// Admission is the storage queue. Nil skips the queue.
	Admission QuotaAdmission

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// New returns a service with random ids and the current time.
func New(db *store.DB, cfg Config) *Service {
	return &Service{DB: db, Config: cfg, Now: time.Now, NewID: newID}
}

func (s *Service) tx() journal.Tx {
	return func(ctx context.Context, fn func(journal.Queries) error) error {
		return s.DB.WithTx(ctx, func(q *sqlcgen.Queries) error {
			if err := store.RequireOpen(ctx, q); err != nil {
				return err
			}
			return fn(q)
		})
	}
}

func (s *Service) hold(id string) func() {
	s.mu.Lock()
	if s.locks == nil {
		s.locks = map[string]*sync.Mutex{}
	}
	lock := s.locks[id]
	if lock == nil {
		lock = &sync.Mutex{}
		s.locks[id] = lock
	}
	s.mu.Unlock()
	lock.Lock()
	return lock.Unlock
}

func (s *Service) running(id string) bool {
	s.mu.Lock()
	lock := s.locks[id]
	s.mu.Unlock()
	if lock == nil {
		return false
	}
	if lock.TryLock() {
		lock.Unlock()
		return false
	}
	return true
}

func (s *Service) host() Host {
	return Host{Root: s.Config.Root, UID: int(s.Config.JobUID), GID: int(s.Config.JobGID)}
}

// CreateResource provisions a SOURCE_TREE or DATA resource.
func (s *Service) CreateResource(ctx context.Context, key, projectID, kind, importPath, gitURL string, bytes, inodes int64) (sqlcgen.StorageResource, error) {
	if err := s.validateCreate(kind, importPath, gitURL); err != nil {
		return sqlcgen.StorageResource{}, err
	}
	if (bytes != 0 || inodes != 0) && (bytes <= 0 || inodes <= 0) {
		return sqlcgen.StorageResource{}, fmt.Errorf("byte and inode quotas are set together: %w", ErrRejected)
	}
	if _, err := s.DB.Queries().GetProject(ctx, projectID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return sqlcgen.StorageResource{}, ErrNotFound
		}
		return sqlcgen.StorageResource{}, err
	}
	id := s.NewID()
	req := &apiv1.OperationRequest{
		OperationType: opCreate, ProjectId: projectID, TargetId: id,
		ResourceKind: kind, ImportPath: importPath, GitUrl: gitURL,
		StorageBytes: bytes, StorageInodes: inodes,
	}
	op, created, err := s.begin(ctx, "PROJECT", projectID, key, id, req)
	if err != nil {
		return sqlcgen.StorageResource{}, err
	}
	return s.finishCreate(ctx, op, created, kind)
}

func (s *Service) finishCreate(ctx context.Context, op sqlcgen.Operation, created bool, kind string) (sqlcgen.StorageResource, error) {
	if !created && terminal(op.State) {
		if op.State != string(journalStateSucceeded) {
			return sqlcgen.StorageResource{}, fmt.Errorf("create %s: %w", op.State, ErrRejected)
		}
		return s.DB.Queries().GetStorageResource(ctx, op.TargetID)
	}
	if err := s.ensureProvisioning(ctx, op, kind); err != nil {
		return sqlcgen.StorageResource{}, err
	}
	if op.State == string(journalStatePending) {
		next, err := journal.Authorize(ctx, s.tx(), op, s.NewID(), s.stamp())
		if err != nil {
			return sqlcgen.StorageResource{}, err
		}
		op = next
	}
	if err := journal.Hit("after_storage_intent_commit"); err != nil && created {
		return sqlcgen.StorageResource{}, err
	}
	next, err := journal.Run(ctx, s.tx(), op, createEffect{s}, 1, s.stamp())
	if err != nil {
		if errors.Is(err, ErrDefinitive) {
			_, _ = journal.Observe(ctx, s.tx(), op, lifecycle.OpDefinitiveFail, 1, s.stamp(), "provision failed")
		}
		return sqlcgen.StorageResource{}, err
	}
	_ = next
	return s.DB.Queries().GetStorageResource(ctx, op.TargetID)
}

func (s *Service) ensureProvisioning(ctx context.Context, op sqlcgen.Operation, kind string) error {
	_, err := s.DB.Queries().GetStorageResource(ctx, op.TargetID)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var req apiv1.OperationRequest
	if err := proto.Unmarshal(op.Payload, &req); err != nil {
		return err
	}
	if kind == "" {
		kind = req.GetResourceKind()
	}
	uid, gid, err := s.fileOwner(ctx, req.GetProjectId())
	if err != nil {
		return err
	}
	return s.DB.Queries().InsertStorageResource(ctx, sqlcgen.InsertStorageResourceParams{
		ID: op.TargetID, ProjectID: req.GetProjectId(), Kind: kind, State: string(ResProvisioning),
		Generation: 1, BackendObjectID: op.TargetID, OwnerUid: uid, OwnerGid: gid, CreatedAt: s.stamp(),
	})
}

func (s *Service) validateCreate(kind, importPath, gitURL string) error {
	switch {
	case kind == KindData && gitURL == "":
		return nil
	case kind == KindSource && importPath != "" && gitURL == "":
		return nil
	case kind == KindSource && importPath == "" && gitURL != "":
		return AllowedCloneURL(gitURL)
	default:
		return fmt.Errorf("resource source: %w", ErrRejected)
	}
}

// DeleteResource quarantines and purges one resource. A source tree requires discard.
func (s *Service) DeleteResource(ctx context.Context, key, projectID, resourceID string, generation int64, discard bool) (sqlcgen.StorageResource, error) {
	if key == "" || projectID == "" || resourceID == "" {
		return sqlcgen.StorageResource{}, fmt.Errorf("delete fields are required: %w", ErrRejected)
	}
	row, err := s.DB.Queries().GetStorageResource(ctx, resourceID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return sqlcgen.StorageResource{}, ErrNotFound
		}
		return sqlcgen.StorageResource{}, err
	}
	if row.ProjectID != projectID {
		return sqlcgen.StorageResource{}, fmt.Errorf("resource project: %w", ErrRejected)
	}
	if row.Kind == KindSource && !discard {
		return sqlcgen.StorageResource{}, fmt.Errorf("source deletion requires discard-local-history: %w", ErrRejected)
	}
	req := &apiv1.OperationRequest{
		OperationType: opDelete, ProjectId: projectID, TargetId: resourceID,
		ExpectedGeneration: generation, DiscardLocalHistory: discard, ResourceKind: row.Kind,
	}
	op, created, err := s.begin(ctx, "RESOURCE", resourceID, key, resourceID, req)
	if err != nil {
		return sqlcgen.StorageResource{}, err
	}
	if !created && terminal(op.State) {
		if op.State != string(journalStateSucceeded) {
			return sqlcgen.StorageResource{}, fmt.Errorf("delete %s: %w", op.State, ErrRejected)
		}
		return s.DB.Queries().GetStorageResource(ctx, resourceID)
	}
	if err := s.markDeleting(ctx, row, op.ID, generation); err != nil {
		return sqlcgen.StorageResource{}, err
	}
	if op.State == string(journalStatePending) {
		next, err := journal.Authorize(ctx, s.tx(), op, s.NewID(), s.stamp())
		if err != nil {
			return sqlcgen.StorageResource{}, err
		}
		op = next
	}
	if _, err := journal.Run(ctx, s.tx(), op, deleteEffect{s}, 1, s.stamp()); err != nil {
		return sqlcgen.StorageResource{}, err
	}
	return s.DB.Queries().GetStorageResource(ctx, resourceID)
}

func (s *Service) markDeleting(ctx context.Context, row sqlcgen.StorageResource, opID string, generation int64) error {
	if row.State != string(ResReady) && row.State != string(ResDeleteRequested) && row.State != string(ResQuarantined) && row.State != string(ResPurged) {
		return fmt.Errorf("resource state %s: %w", row.State, ErrRejected)
	}
	if row.State != string(ResReady) {
		return nil
	}
	if row.Generation != generation {
		return fmt.Errorf("resource generation: %w", journal.ErrStale)
	}
	return s.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		bindings, err := q.CountLiveBindings(ctx, row.ID)
		if err != nil {
			return err
		}
		if bindings > 0 {
			return fmt.Errorf("resource still has a binding: %w", ErrRejected)
		}
		access, err := q.CountLiveAccess(ctx, row.ID)
		if err != nil {
			return err
		}
		if access > 0 {
			return fmt.Errorf("resource still has runtime access: %w", ErrRejected)
		}
		rows, err := q.MarkStorageResourceDeleting(ctx, sqlcgen.MarkStorageResourceDeletingParams{
			DeletionOperationID: &opID, ID: row.ID, Generation: generation,
		})
		if err != nil {
			return err
		}
		if rows != 1 {
			return journal.ErrStale
		}
		return nil
	})
}

// ChangeOwner chowns a detached resource to the project's mapped host id.
func (s *Service) ChangeOwner(ctx context.Context, key, projectID, resourceID string, generation int64) (sqlcgen.StorageResource, error) {
	if !s.Config.Remap.Enabled {
		return sqlcgen.StorageResource{}, fmt.Errorf("remap user is none: %w", ErrRejected)
	}
	if key == "" || projectID == "" || resourceID == "" {
		return sqlcgen.StorageResource{}, fmt.Errorf("owner fields are required: %w", ErrRejected)
	}
	uid, gid, err := s.fileOwner(ctx, projectID)
	if err != nil {
		return sqlcgen.StorageResource{}, err
	}
	req := &apiv1.OperationRequest{
		OperationType: opOwner, ProjectId: projectID, TargetId: resourceID,
		ExpectedGeneration: generation, OwnerUid: uid, OwnerGid: gid,
	}
	op, created, err := s.begin(ctx, "RESOURCE", resourceID, key, resourceID, req)
	if err != nil {
		return sqlcgen.StorageResource{}, err
	}
	if !created && terminal(op.State) {
		return s.DB.Queries().GetStorageResource(ctx, resourceID)
	}
	access, err := s.DB.Queries().CountLiveAccess(ctx, resourceID)
	if err != nil {
		return sqlcgen.StorageResource{}, err
	}
	if access > 0 {
		return sqlcgen.StorageResource{}, fmt.Errorf("resource is still mounted: %w", journal.ErrFenced)
	}
	if op.State == string(journalStatePending) {
		next, err := journal.Authorize(ctx, s.tx(), op, s.NewID(), s.stamp())
		if err != nil {
			return sqlcgen.StorageResource{}, err
		}
		op = next
	}
	if _, err := journal.Run(ctx, s.tx(), op, ownerEffect{s}, 1, s.stamp()); err != nil {
		return sqlcgen.StorageResource{}, err
	}
	return s.DB.Queries().GetStorageResource(ctx, resourceID)
}

func (s *Service) fileOwner(ctx context.Context, projectID string) (int64, int64, error) {
	if !s.Config.Remap.Enabled {
		return int64(s.Config.JobUID), int64(s.Config.JobGID), nil
	}
	row, err := s.DB.Queries().GetProjectIdentity(ctx, projectID)
	if err != nil {
		return 0, 0, err
	}
	if row.ProjectUid == nil || row.ProjectGid == nil {
		return 0, 0, fmt.Errorf("project has no container identity: %w", ErrRejected)
	}
	if *row.ProjectUid < 0 || *row.ProjectGid < 0 {
		return 0, 0, fmt.Errorf("project identity: %w", ErrRejected)
	}
	uid, err := mapID(s.Config.Remap.SubuidStart, s.Config.Remap.SubuidCount, uint32(*row.ProjectUid))
	if err != nil {
		return 0, 0, fmt.Errorf("%w: %s", ErrRejected, err)
	}
	gid, err := mapID(s.Config.Remap.SubgidStart, s.Config.Remap.SubgidCount, uint32(*row.ProjectGid))
	if err != nil {
		return 0, 0, fmt.Errorf("%w: %s", ErrRejected, err)
	}
	return int64(uid), int64(gid), nil
}

func (s *Service) begin(ctx context.Context, scope, scopeID, key, target string, req *apiv1.OperationRequest) (sqlcgen.Operation, bool, error) {
	if key == "" {
		return sqlcgen.Operation{}, false, fmt.Errorf("idempotency key is required: %w", ErrRejected)
	}
	fp, err := journal.Fingerprint(req)
	if err != nil {
		return sqlcgen.Operation{}, false, err
	}
	payload, err := proto.Marshal(req)
	if err != nil {
		return sqlcgen.Operation{}, false, err
	}
	result, err := journal.Begin(ctx, s.tx(), sqlcgen.InsertOperationParams{
		ID: s.NewID(), ScopeType: scope, ScopeID: scopeID, IdempotencyKey: key,
		Fingerprint: fp, Payload: payload, OperationType: req.GetOperationType(),
		TargetID: target, CreatedAt: s.stamp(),
	})
	if err != nil {
		return sqlcgen.Operation{}, false, err
	}
	return result.Operation, result.Created, nil
}

func (s *Service) stamp() string {
	if s.Now == nil {
		s.Now = time.Now
	}
	return s.Now().UTC().Format(time.RFC3339Nano)
}

func (s *Service) fill(ctx context.Context, req *apiv1.OperationRequest) func(string) error {
	if req.GetGitUrl() != "" {
		return func(stage string) error {
			cfg := CloneConfig{Timeout: s.Config.GitTimeout, UID: s.Config.JobUID, GID: s.Config.JobGID, Run: s.Clone}
			return cfg.Clone(ctx, req.GetGitUrl(), filepath.Join(stage, "payload"))
		}
	}
	if req.GetImportPath() != "" {
		return func(stage string) error {
			return Import(s.Config.ImportRoot, req.GetImportPath(), filepath.Join(stage, "payload"))
		}
	}
	return nil
}

const journalStatePending = "PENDING"
const journalStateSucceeded = "SUCCEEDED"

func terminal(state string) bool {
	switch state {
	case "SUCCEEDED", "FAILED", "ABORTED":
		return true
	default:
		return false
	}
}

func newID() string {
	var buf [16]byte
	_, _ = rand.Read(buf[:])
	return hex.EncodeToString(buf[:])
}
