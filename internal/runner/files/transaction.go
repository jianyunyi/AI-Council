package files

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"github.com/aicouncil/aicouncil/internal/council/schema"
	"github.com/aicouncil/aicouncil/internal/runner/pathguard"
)

var ErrBeforeHashMismatch = errors.New("before hash mismatch")

type RollbackError struct{ Cause error }

func (e *RollbackError) Error() string { return "rollback failed: " + e.Cause.Error() }
func (e *RollbackError) Unwrap() error { return e.Cause }

type Snapshot struct {
	Path    string
	Existed bool
	Mode    fs.FileMode
	Content []byte
	Hash    string
}

// A target retains exactly the parent capability used for the original read.
// Rollback never resolves its path through the workspace directory again.
type target struct {
	parent  *os.Root
	name    string
	applied bool
}

type Transaction struct {
	guard     *pathguard.Guard
	snapshots []Snapshot
	targets   []target
}

func NewTransaction(guard *pathguard.Guard) *Transaction { return &Transaction{guard: guard} }

// Close releases the parent capabilities retained for rollback. The service
// must call it after Apply and any command-triggered Restore have completed.
func (t *Transaction) Close() error {
	var first error
	for i := range t.targets {
		if t.targets[i].parent != nil {
			if err := t.targets[i].parent.Close(); err != nil && first == nil {
				first = err
			}
			t.targets[i].parent = nil
		}
	}
	return first
}

func (t *Transaction) Apply(ctx context.Context, patches []schema.Patch) ([]Snapshot, error) {
	if err := t.Close(); err != nil {
		return nil, err
	}
	t.snapshots = nil
	t.targets = nil
	prepared := make([][]byte, 0, len(patches))
	ready := false
	defer func() {
		if !ready {
			_ = t.Close()
		}
	}()
	for _, p := range patches {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		parent, name, err := t.guard.OpenWriteParent(p.Path)
		if err != nil {
			return nil, err
		}
		t.targets = append(t.targets, target{parent: parent, name: name})
		old, existed, mode, err := readCurrent(parent, name, t.guard.MaxBytes())
		if err != nil {
			return nil, err
		}
		if p.BeforeHash != "" && hashBytes(old) != p.BeforeHash {
			return nil, ErrBeforeHashMismatch
		}
		data, err := applyUnifiedDiff(old, p.UnifiedDiff)
		if err != nil {
			return nil, err
		}
		if t.guard.MaxBytes() > 0 && int64(len(data)) > t.guard.MaxBytes() {
			return nil, pathguard.ErrFileTooLarge
		}
		prepared = append(prepared, data)
		t.snapshots = append(t.snapshots, Snapshot{Path: p.Path, Existed: existed, Mode: mode, Content: append([]byte(nil), old...), Hash: hashBytes(old)})
	}
	for i, data := range prepared {
		err := ctx.Err()
		if err == nil {
			err = replaceFile(t.targets[i].parent, t.targets[i].name, data, t.snapshots[i].Mode)
		}
		if err != nil {
			if restoreErr := t.restore(); restoreErr != nil {
				return nil, &RollbackError{Cause: restoreErr}
			}
			return nil, err
		}
		t.targets[i].applied = true
	}
	ready = true
	return append([]Snapshot(nil), t.snapshots...), nil
}

func readCurrent(parent *os.Root, name string, maxBytes int64) ([]byte, bool, fs.FileMode, error) {
	file, err := pathguard.OpenFile(parent, name)
	if os.IsNotExist(err) {
		return nil, false, 0o600, nil
	}
	if err != nil {
		return nil, false, 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, false, 0, err
	}
	data, err := pathguard.ReadBounded(file, maxBytes)
	return data, true, info.Mode(), err
}

func (t *Transaction) Restore() error { return t.restore() }
func (t *Transaction) restore() error {
	var first error
	for i := len(t.snapshots) - 1; i >= 0; i-- {
		s, target := t.snapshots[i], &t.targets[i]
		if !target.applied {
			continue
		}
		var err error
		if target.parent == nil {
			err = os.ErrClosed
		} else if !s.Existed {
			err = target.parent.Remove(target.name)
			if os.IsNotExist(err) {
				err = nil
			}
		} else {
			err = replaceFile(target.parent, target.name, s.Content, s.Mode)
		}
		if err == nil {
			target.applied = false
		} else if first == nil {
			first = err
		}
	}
	return first
}

func replaceFile(parent *os.Root, name string, data []byte, mode fs.FileMode) error {
	var tmp *os.File
	var tempName string
	for attempts := 0; attempts < 10; attempts++ {
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			return err
		}
		tempName = ".aicouncil-" + hex.EncodeToString(random[:])
		var err error
		tmp, err = parent.OpenFile(tempName, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			break
		}
		if !os.IsExist(err) {
			return err
		}
	}
	if tmp == nil {
		return errors.New("cannot allocate workspace temporary file")
	}
	defer parent.Remove(tempName)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return parent.Rename(tempName, name)
}
func hashBytes(data []byte) string { s := sha256.Sum256(data); return hex.EncodeToString(s[:]) }
func applyUnifiedDiff(original []byte, diff string) ([]byte, error) {
	lines := strings.Split(strings.ReplaceAll(diff, "\r\n", "\n"), "\n")
	if len(lines) > 0 && strings.HasPrefix(lines[0], "---") {
		lines = lines[2:]
	}
	var out []string
	old := strings.Split(strings.TrimSuffix(string(original), "\n"), "\n")
	if len(old) == 1 && old[0] == "" {
		old = nil
	}
	oi := 0
	for i := 0; i < len(lines); {
		if lines[i] == "" {
			i++
			continue
		}
		if !strings.HasPrefix(lines[i], "@@") {
			i++
			continue
		}
		parts := strings.Fields(lines[i])
		if len(parts) < 3 {
			return nil, errors.New("invalid unified diff hunk")
		}
		startRaw := strings.TrimPrefix(parts[1], "-")
		startRaw = strings.Split(startRaw, ",")[0]
		start, _ := strconv.Atoi(startRaw)
		for oi < start-1 && oi < len(old) {
			out = append(out, old[oi])
			oi++
		}
		i++
		for i < len(lines) && !strings.HasPrefix(lines[i], "@@") {
			line := lines[i]
			if line == "\\ No newline at end of file" {
				i++
				continue
			}
			if line == "" {
				i++
				continue
			}
			switch line[0] {
			case ' ':
				if oi >= len(old) || old[oi] != line[1:] {
					return nil, errors.New("diff context mismatch")
				}
				out = append(out, old[oi])
				oi++
			case '-':
				if oi >= len(old) || old[oi] != line[1:] {
					return nil, errors.New("diff removal mismatch")
				}
				oi++
			case '+':
				out = append(out, line[1:])
			}
			i++
		}
	}
	for oi < len(old) {
		out = append(out, old[oi])
		oi++
	}
	return []byte(strings.Join(out, "\n") + "\n"), nil
}
