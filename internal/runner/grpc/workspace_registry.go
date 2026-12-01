package grpc

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/aicouncil/aicouncil/internal/runner/pathguard"
	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"gorm.io/gorm"
)

var (
	ErrWorkspacePathOutsideRoot       = errors.New("workspace path outside configured root")
	ErrWorkspacePathAlreadyRegistered = errors.New("workspace path already registered")
	ErrWorkspaceIDRebound             = errors.New("workspace ID already registered to another path")
	ErrWorkspaceNotRegistered         = errors.New("workspace is not registered")
)

type WorkspaceRegistry struct {
	root       string
	handle     *os.Root
	workspaces map[string]*pathguard.Guard
	lineages   map[string][]os.FileInfo
	closed     bool
	db         *gorm.DB
	mu         sync.Mutex
}

func NewWorkspaceRegistry(root string, db *gorm.DB) (*WorkspaceRegistry, error) {
	if err := pathguard.Supported(); err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("workspace registry database is required")
	}
	realRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if resolved, resolveErr := filepath.EvalSymlinks(realRoot); resolveErr == nil {
		realRoot = resolved
	}
	// Bootstrap from a volume root, then open and verify each canonical component.
	// All subsequent workspace I/O starts from this pinned capability.
	anchor, err := os.OpenRoot(filepath.VolumeName(realRoot) + string(filepath.Separator))
	if err != nil {
		return nil, err
	}
	defer anchor.Close()
	relative, err := filepath.Rel(anchor.Name(), realRoot)
	if err != nil {
		return nil, err
	}
	handle, err := pathguard.OpenDirectory(anchor, filepath.ToSlash(relative))
	if err != nil {
		return nil, err
	}
	return &WorkspaceRegistry{root: filepath.Clean(realRoot), handle: handle, workspaces: make(map[string]*pathguard.Guard), lineages: make(map[string][]os.FileInfo), db: db}, nil
}

// Close releases all pinned workspace capabilities. Service.Close excludes
// active RPCs before closing its registry; standalone callers must do likewise.
func (r *WorkspaceRegistry) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	var result error
	for _, guard := range r.workspaces {
		result = errors.Join(result, guard.Close())
	}
	return errors.Join(result, r.handle.Close())
}

func (r *WorkspaceRegistry) Register(id, relativePath string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return "", os.ErrClosed
	}

	if strings.TrimSpace(id) == "" {
		return "", ErrWorkspacePathOutsideRoot
	}
	var existing sqlite.RunnerWorkspaceRecord
	existingErr := r.db.Where("workspace_id = ?", id).First(&existing).Error
	if existingErr != nil && !errors.Is(existingErr, gorm.ErrRecordNotFound) {
		return "", existingErr
	}
	if strings.TrimSpace(relativePath) == "" || strings.HasPrefix(relativePath, "/") || filepath.IsAbs(relativePath) || filepath.VolumeName(relativePath) != "" || strings.Contains(relativePath, `\`) || strings.Contains(relativePath, ":") {
		if existingErr == nil {
			return "", ErrWorkspaceIDRebound
		}
		return "", ErrWorkspacePathOutsideRoot
	}
	// A workspace must be a named subdirectory, never the shared root itself.
	if clean := filepath.Clean(relativePath); clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		if existingErr == nil {
			return "", ErrWorkspaceIDRebound
		}
		return "", ErrWorkspacePathOutsideRoot
	}
	candidate := filepath.Join(r.root, filepath.Clean(relativePath))
	opened, lineage, err := r.openWorkspaceLineage(candidate)
	if err != nil {
		if existingErr == nil {
			return "", ErrWorkspaceIDRebound
		}
		return "", ErrWorkspacePathOutsideRoot
	}
	defer opened.Close()
	resolved := candidate
	if pinned := r.workspaces[id]; pinned != nil {
		if !sameRoot(pinned.Handle(), opened) {
			return "", ErrWorkspaceIDRebound
		}
	}

	if existingErr == nil && existing.CanonicalRoot != resolved {
		return "", ErrWorkspaceIDRebound
	}
	// Obtain the owned capability before inserting the durable registration.
	// Descriptor exhaustion must not leave a newly registered but unpinned ID.
	var prepared *pathguard.Guard
	if r.workspaces[id] == nil {
		prepared, err = pathguard.NewFromRoot(opened, resolved, 16<<20)
		if err != nil {
			return "", err
		}
		defer func() {
			if prepared != nil {
				_ = prepared.Close()
			}
		}()
	}
	row := sqlite.RunnerWorkspaceRecord{WorkspaceID: id, CanonicalRoot: resolved, CreatedAt: time.Now().UTC()}
	registeredRoot := ""
	// sqlite.Open configures BEGIN IMMEDIATE, so the overlap check and insert
	// are serialized across concurrent Registry instances sharing this DB.
	// The mutex also avoids redundant same-process waits for this Registry.
	err = r.db.Transaction(func(tx *gorm.DB) error {
		var byID sqlite.RunnerWorkspaceRecord
		existingID := false
		if err := tx.Where("workspace_id = ?", id).First(&byID).Error; err == nil {
			if byID.CanonicalRoot != resolved {
				return ErrWorkspaceIDRebound
			}
			registeredRoot = byID.CanonicalRoot
			existingID = true
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}

		var registered []sqlite.RunnerWorkspaceRecord
		if err := tx.Find(&registered).Error; err != nil {
			return err
		}
		for _, other := range registered {
			if err := r.validatePinned(other); err != nil {
				return err
			}
			if other.WorkspaceID == id {
				continue
			}
			if capabilityOverlap(lineage, r.lineages[other.WorkspaceID]) {
				return ErrWorkspacePathAlreadyRegistered
			}
			overlap, overlapErr := r.pathsOverlap(other.CanonicalRoot, resolved)
			if overlapErr != nil {
				return overlapErr
			}
			if overlap {
				return ErrWorkspacePathAlreadyRegistered
			}
		}
		if existingID {
			return nil
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		registeredRoot = resolved
		return nil
	})
	if err != nil {
		return "", err
	}
	if r.workspaces[id] == nil {
		r.workspaces[id] = prepared
		r.lineages[id] = lineage
		prepared = nil
	}
	return registeredRoot, nil
}

func (r *WorkspaceRegistry) Resolve(id string) (string, error) {
	guard, err := r.ResolveGuard(id)
	if err != nil {
		return "", err
	}
	return guard.Root(), nil
}

// ResolveGuard returns a borrowed capability, valid until registry Close.
// Namespace validation is handle-relative; a replaced directory never rebinds
// a workspace already pinned by this registry.
func (r *WorkspaceRegistry) ResolveGuard(id string) (*pathguard.Guard, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, os.ErrClosed
	}
	if strings.TrimSpace(id) == "" {
		return nil, ErrWorkspaceNotRegistered
	}
	var row sqlite.RunnerWorkspaceRecord
	err := r.db.Where("workspace_id = ?", id).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrWorkspaceNotRegistered
	}
	if err != nil {
		return nil, err
	}
	current, lineage, err := r.openWorkspaceLineage(row.CanonicalRoot)
	if err != nil {
		return nil, ErrWorkspacePathOutsideRoot
	}
	defer current.Close()
	pinned := r.workspaces[id]
	if pinned != nil && (pinned.Root() != row.CanonicalRoot || !sameRoot(pinned.Handle(), current)) {
		return nil, ErrWorkspacePathOutsideRoot
	}
	var registered []sqlite.RunnerWorkspaceRecord
	if err := r.db.Where("workspace_id <> ?", id).Find(&registered).Error; err != nil {
		return nil, err
	}
	for _, other := range registered {
		if err := r.validatePinned(other); err != nil {
			return nil, err
		}
		if capabilityOverlap(lineage, r.lineages[other.WorkspaceID]) {
			return nil, ErrWorkspacePathAlreadyRegistered
		}
		if pinned != nil && capabilityOverlap(r.lineages[id], r.lineages[other.WorkspaceID]) {
			return nil, ErrWorkspacePathAlreadyRegistered
		}
		overlap, overlapErr := r.pathsOverlap(other.CanonicalRoot, row.CanonicalRoot)
		if overlapErr != nil {
			return nil, overlapErr
		}
		if overlap {
			return nil, ErrWorkspacePathAlreadyRegistered
		}
	}
	if pinned == nil {
		pinned, err = pathguard.NewFromRoot(current, row.CanonicalRoot, 16<<20)
		if err != nil {
			return nil, err
		}
		r.workspaces[id] = pinned
		r.lineages[id] = lineage
	}
	return pinned, nil
}

// A moved workspace may still have issued capabilities in use. Until all such
// handles close, its replacement pathname cannot become another ID's authority.
func (r *WorkspaceRegistry) validatePinned(row sqlite.RunnerWorkspaceRecord) error {
	pinned := r.workspaces[row.WorkspaceID]
	current, lineage, err := r.openWorkspaceLineage(row.CanonicalRoot)
	if err != nil {
		// Missing unissued historical roots cannot alias a live capability.
		if pinned == nil && os.IsNotExist(err) {
			return nil
		}
		return ErrWorkspacePathOutsideRoot
	}
	defer current.Close()
	if pinned == nil {
		pinned, err = pathguard.NewFromRoot(current, row.CanonicalRoot, 16<<20)
		if err != nil {
			return err
		}
		r.workspaces[row.WorkspaceID] = pinned
		r.lineages[row.WorkspaceID] = lineage
		return nil
	}
	if pinned.Root() != row.CanonicalRoot || !sameRoot(pinned.Handle(), current) {
		return ErrWorkspacePathOutsideRoot
	}
	return nil
}

// A caller's namespace is encoded in the path beneath root. Even a symlink
// whose target stays inside root can cross that namespace, so none of these
// components may be links. The configured root itself was canonicalized when
// the registry was created; every workspace must be a strict descendant.
func (r *WorkspaceRegistry) openWorkspace(candidate string) (*os.Root, error) {
	root, _, err := r.openWorkspaceLineage(candidate)
	return root, err
}

// Capture verified component identities during the same walk that opens the
// capability. Comparing later pathnames alone could miss aliases after a move.
func (r *WorkspaceRegistry) openWorkspaceLineage(candidate string) (*os.Root, []os.FileInfo, error) {
	relative, err := filepath.Rel(r.root, candidate)
	if err != nil || relative == "." || !insideRoot(r.root, candidate) {
		return nil, nil, ErrWorkspacePathOutsideRoot
	}
	clean, err := pathguard.Relative(filepath.ToSlash(relative))
	if err != nil {
		return nil, nil, err
	}
	current, err := pathguard.OpenDirectory(r.handle, ".")
	if err != nil {
		return nil, nil, err
	}
	var lineage []os.FileInfo
	for _, component := range strings.Split(clean, "/") {
		child, err := pathguard.OpenDirectory(current, component)
		_ = current.Close()
		if err != nil {
			return nil, nil, err
		}
		current = child
		info, err := child.Stat(".")
		if err != nil {
			_ = child.Close()
			return nil, nil, err
		}
		lineage = append(lineage, info)
	}
	return current, lineage, nil
}

func capabilityOverlap(a, b []os.FileInfo) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	for _, ancestor := range a {
		if os.SameFile(ancestor, b[len(b)-1]) {
			return true
		}
	}
	for _, ancestor := range b {
		if os.SameFile(ancestor, a[len(a)-1]) {
			return true
		}
	}
	return false
}

func sameRoot(a, b *os.Root) bool {
	ai, ae := a.Stat(".")
	bi, be := b.Stat(".")
	return ae == nil && be == nil && os.SameFile(ai, bi)
}

func insideRoot(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (r *WorkspaceRegistry) pathsOverlap(a, b string) (bool, error) {
	if insideRoot(a, b) || insideRoot(b, a) {
		return true, nil
	}
	overlap, err := r.sameDirectoryAsAncestor(a, b)
	if err != nil || overlap {
		return overlap, err
	}
	return r.sameDirectoryAsAncestor(b, a)
}

func (r *WorkspaceRegistry) sameDirectoryAsAncestor(parent, child string) (bool, error) {
	parentRoot, err := r.openWorkspace(parent)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer parentRoot.Close()
	for current := filepath.Clean(child); current != r.root && insideRoot(r.root, current); current = filepath.Dir(current) {
		childRoot, err := r.openWorkspace(current)
		if err == nil {
			same := sameRoot(parentRoot, childRoot)
			_ = childRoot.Close()
			if same {
				return true, nil
			}
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	return false, nil
}
