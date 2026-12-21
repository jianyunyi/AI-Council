// Package context collects a bounded, safe-to-return workspace snapshot.
package context

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/aicouncil/aicouncil/internal/runner/pathguard"
)

const (
	defaultMaxFiles      = 200
	defaultMaxFileBytes  = 64 << 10
	defaultMaxTotalBytes = 2 << 20
)

// Limits bounds the amount of workspace content returned by a Collector.
type Limits struct {
	MaxFiles      int
	MaxFileBytes  int64
	MaxTotalBytes int64
}

// File is a text file within a workspace snapshot.
type File struct {
	Path    string
	Content string
}

// Snapshot is the collected workspace content.
type Snapshot struct {
	Files []File
}

// Collector reads safe text files rooted at a supplied directory.
type Collector struct {
	limits Limits
}

// NewCollector creates a collector. Zero-valued limits use the defaults.
func NewCollector(limits Limits) *Collector {
	if limits.MaxFiles <= 0 {
		limits.MaxFiles = defaultMaxFiles
	}
	if limits.MaxFileBytes <= 0 {
		limits.MaxFileBytes = defaultMaxFileBytes
	}
	if limits.MaxTotalBytes <= 0 {
		limits.MaxTotalBytes = defaultMaxTotalBytes
	}
	return &Collector{limits: limits}
}

// Collect opens a root once for standalone callers. Registered workspaces must
// use CollectRoot with their existing pinned capability.
func (c *Collector) Collect(ctx context.Context, root string) (Snapshot, error) {
	guard, err := pathguard.New(root, c.limits.MaxFileBytes)
	if err != nil {
		return Snapshot{}, err
	}
	defer guard.Close()
	return c.CollectRoot(ctx, guard.Handle())
}

// CollectRoot reads sorted safe files using only directory-relative operations.
// Every traversed directory and read file is opened before its entry identity
// is verified, so a replacement cannot redirect later reads through a path.
func (c *Collector) CollectRoot(ctx context.Context, root *os.Root) (Snapshot, error) {
	pinned, err := pathguard.OpenDirectory(root, ".")
	if err != nil {
		return Snapshot{}, err
	}
	defer pinned.Close()
	var files []File
	var total int64
	var walk func(*os.Root, string) error
	walk = func(parent *os.Root, prefix string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		dir, err := parent.Open(".")
		if err != nil {
			return err
		}
		entries, err := dir.ReadDir(-1)
		closeErr := dir.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := entry.Name()
			rel := filepath.Join(prefix, name)
			if entry.Type()&os.ModeSymlink != 0 || strings.EqualFold(name, ".git") || refusedName(name) || refusedRelPath(rel) {
				continue
			}
			if entry.IsDir() {
				if skippedDir(name) {
					continue
				}
				child, err := pathguard.OpenDirectory(parent, name)
				if err != nil {
					return err
				}
				err = walk(child, rel)
				_ = child.Close()
				if err != nil {
					return err
				}
				continue
			}
			if !entry.Type().IsRegular() || len(files) >= c.limits.MaxFiles || total >= c.limits.MaxTotalBytes {
				continue
			}
			file, err := pathguard.OpenFile(parent, name)
			if err != nil {
				if errors.Is(err, pathguard.ErrOutsideWorkspace) || os.IsNotExist(err) {
					continue
				}
				return err
			}
			info, err := file.Stat()
			if err != nil {
				_ = file.Close()
				return err
			}
			if info.Size() > c.limits.MaxFileBytes || total+info.Size() > c.limits.MaxTotalBytes {
				_ = file.Close()
				continue
			}
			maxBytes := c.limits.MaxFileBytes
			if remaining := c.limits.MaxTotalBytes - total; remaining < maxBytes {
				maxBytes = remaining
			}
			content, err := pathguard.ReadBounded(file, maxBytes)
			_ = file.Close()
			if errors.Is(err, pathguard.ErrFileTooLarge) {
				continue
			}
			if err != nil {
				return err
			}
			if strings.IndexByte(string(content), 0) >= 0 || !utf8.Valid(content) {
				continue
			}
			files = append(files, File{Path: filepath.ToSlash(rel), Content: string(content)})
			total += int64(len(content))
		}
		return nil
	}
	if err := walk(pinned, ""); err != nil {
		return Snapshot{}, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return Snapshot{Files: files}, nil
}

// readAtMost is a standalone compatibility helper; workspace collection uses
// the already pinned parent and never reopens an absolute pathname.
func readAtMost(path string, maxBytes int64) ([]byte, error) {
	guard, err := pathguard.New(filepath.Dir(path), maxBytes)
	if err != nil {
		return nil, err
	}
	defer guard.Close()
	content, err := guard.ReadFile(filepath.Base(path))
	if errors.Is(err, pathguard.ErrFileTooLarge) {
		return nil, nil
	}
	return content, err
}

func refusedName(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, ".env") ||
		lower == ".netrc" || lower == "_netrc" || lower == ".npmrc" ||
		lower == "id_rsa" || lower == "id_dsa" || lower == "id_ecdsa" || lower == "id_ed25519" ||
		lower == ".git-credentials" || lower == ".pypirc" || lower == ".pgpass" ||
		lower == "kubeconfig" || lower == "credentials.json" || lower == ".dockercfg" {
		return true
	}
	switch filepath.Ext(lower) {
	case ".key", ".pem", ".p12", ".pfx", ".crt", ".cer", ".der", ".csr", ".jks", ".keystore", ".tfstate", ".kubeconfig":
		return true
	default:
		return false
	}
}

// skippedDir drops large or generated directories that would otherwise consume
// the file/byte budget without adding useful review context.
func skippedDir(name string) bool {
	switch strings.ToLower(name) {
	case "node_modules", "vendor", "dist", "build", "target", ".next", ".venv", "venv", "__pycache__", ".idea", ".vscode", ".terraform":
		return true
	default:
		return false
	}
}

// refusedRelPath rejects files living under sensitive credential directories
// (e.g. .aws/credentials, .ssh/id_rsa, .kube/config), aligning the snapshot
// filter with the Runner's write-side sensitivity rules.
func refusedRelPath(rel string) bool {
	for _, part := range strings.FieldsFunc(rel, func(r rune) bool { return r == '/' || r == '\\' }) {
		switch strings.ToLower(part) {
		case ".aws", ".ssh", ".kube", ".gnupg", ".docker":
			return true
		}
	}
	return false
}
