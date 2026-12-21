// Package pathguard provides pinned directory capabilities for workspace I/O.
package pathguard

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

var (
	ErrOutsideWorkspace = errors.New("path outside workspace or symlink refused")
	ErrSensitivePath    = errors.New("sensitive path")
	ErrFileTooLarge     = errors.New("file too large")
	ErrGitInternalPath  = errors.New("refusing to write inside .git")
	ErrUnsupportedOS    = errors.New("workspace capability access unsupported on this OS")
)

type Guard struct {
	root     string // Display/command path only; never used for workspace I/O.
	handle   *os.Root
	maxBytes int64
}

// Supported fails closed on platforms for which the Runner's capability
// implementation has not been reviewed. Windows is disabled because native
// short-name aliases can bypass lexical sensitive-path and .git filtering;
// native handle-name validation and testing are required before enabling it.
// In particular js and plan9 Roots also lack the required directory pinning.
func Supported() error {
	switch runtime.GOOS {
	case "linux", "darwin", "freebsd":
		return nil
	case "windows":
		return fmt.Errorf("%w: Windows requires native handle-name filtering for short aliases", ErrUnsupportedOS)
	default:
		return ErrUnsupportedOS
	}
}

func New(root string, maxBytes int64) (*Guard, error) {
	if err := Supported(); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	handle, err := os.OpenRoot(abs)
	if err != nil {
		return nil, err
	}
	// Verify the directory after opening; the path is never reopened for I/O.
	info, err := os.Lstat(abs)
	opened, statErr := handle.Stat(".")
	if err != nil || statErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || !os.SameFile(info, opened) {
		_ = handle.Close()
		return nil, ErrOutsideWorkspace
	}
	return &Guard{root: abs, handle: handle, maxBytes: maxBytes}, nil
}

// NewFromRoot duplicates root's pinned capability. The caller retains ownership
// of root; the returned Guard owns its duplicate until Close.
func NewFromRoot(root *os.Root, displayPath string, maxBytes int64) (*Guard, error) {
	handle, err := OpenDirectory(root, ".")
	if err != nil {
		return nil, err
	}
	return &Guard{root: displayPath, handle: handle, maxBytes: maxBytes}, nil
}

func (g *Guard) Close() error { return g.handle.Close() }

// Handle borrows the pinned workspace capability. Its lifetime is the Guard's.
func (g *Guard) Handle() *os.Root { return g.handle }
func (g *Guard) Root() string     { return g.root }
func (g *Guard) MaxBytes() int64  { return g.maxBytes }

// Relative accepts only portable, local paths. It never consults the filesystem.
func Relative(relative string) (string, error) {
	if relative == "" {
		relative = "."
	}
	if !filepath.IsLocal(relative) || strings.ContainsAny(relative, `\:`) {
		return "", ErrOutsideWorkspace
	}
	for _, part := range strings.Split(filepath.ToSlash(relative), "/") {
		if part == ".." {
			return "", ErrOutsideWorkspace
		}
	}
	return filepath.ToSlash(filepath.Clean(relative)), nil
}

// OpenDirectory opens and verifies every component relative to its pinned
// parent. The returned Root is owned by the caller and survives directory moves.
func OpenDirectory(root *os.Root, relative string) (*os.Root, error) {
	if err := Supported(); err != nil {
		return nil, err
	}
	clean, err := Relative(relative)
	if err != nil {
		return nil, err
	}
	current, err := root.OpenRoot(".")
	if err != nil {
		return nil, err
	}
	if clean == "." {
		return current, nil
	}
	for _, component := range strings.Split(clean, "/") {
		child, err := current.OpenRoot(component)
		if err != nil {
			_ = current.Close()
			if isRootEscapeError(err) || isRootNotDirectoryError(err) {
				return nil, ErrOutsideWorkspace
			}
			return nil, err
		}
		info, err := current.Lstat(component)
		opened, statErr := child.Stat(".")
		if err != nil || statErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || !os.SameFile(info, opened) {
			_ = child.Close()
			_ = current.Close()
			return nil, ErrOutsideWorkspace
		}
		_ = current.Close()
		current = child
	}
	return current, nil
}

// OpenFile opens one regular file in a pinned parent, then verifies that the
// directory entry still names the opened inode and is not a symlink. Reading
// happens only after verification. Nonblocking opens avoid planted Unix FIFOs.
func OpenFile(parent *os.Root, name string) (*os.File, error) {
	if err := Supported(); err != nil {
		return nil, err
	}
	clean, err := Relative(name)
	if err != nil || clean == "." || path.Base(clean) != clean {
		return nil, ErrOutsideWorkspace
	}
	// Reject known special entries before opening as well. The verification
	// below remains mandatory because this observation can immediately stale.
	before, err := parent.Lstat(clean)
	if err != nil {
		return nil, err
	}
	if before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() {
		return nil, ErrOutsideWorkspace
	}
	file, err := parent.OpenFile(clean, os.O_RDONLY|nonblockFlag, 0)
	if err != nil {
		return nil, err
	}
	info, err := parent.Lstat(clean)
	opened, statErr := file.Stat()
	if err != nil || statErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		_ = file.Close()
		return nil, ErrOutsideWorkspace
	}
	return file, nil
}

func (g *Guard) OpenDirectory(relative string) (*os.Root, error) {
	clean, err := g.check(relative, false)
	if err != nil {
		return nil, err
	}
	return OpenDirectory(g.handle, clean)
}

func (g *Guard) OpenRead(relative string) (*os.File, error) {
	clean, err := g.check(relative, false)
	if err != nil || clean == "." {
		if err == nil {
			err = ErrOutsideWorkspace
		}
		return nil, err
	}
	parent, err := OpenDirectory(g.handle, path.Dir(clean))
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	file, err := OpenFile(parent, path.Base(clean))
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || (g.maxBytes > 0 && info.Size() > g.maxBytes) {
		_ = file.Close()
		if err != nil {
			return nil, err
		}
		return nil, ErrFileTooLarge
	}
	return file, nil
}

func (g *Guard) ReadFile(relative string) ([]byte, error) {
	file, err := g.OpenRead(relative)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return ReadBounded(file, g.maxBytes)
}

func ReadBounded(file *os.File, maxBytes int64) ([]byte, error) {
	var reader io.Reader = file
	if maxBytes > 0 {
		reader = io.LimitReader(file, maxBytes+1)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	if maxBytes > 0 && int64(len(data)) > maxBytes {
		return nil, ErrFileTooLarge
	}
	return data, nil
}

// OpenWriteParent returns the pinned parent and a single-component target name.
// The caller owns the parent and must use it for reads, temp files, rename,
// cleanup and rollback, rather than resolving the workspace path again.
func (g *Guard) OpenWriteParent(relative string) (*os.Root, string, error) {
	clean, err := g.check(relative, true)
	if err != nil || clean == "." {
		if err == nil {
			err = ErrOutsideWorkspace
		}
		return nil, "", err
	}
	parent, err := OpenDirectory(g.handle, path.Dir(clean))
	if err != nil {
		return nil, "", err
	}
	name := path.Base(clean)
	if info, err := parent.Lstat(name); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			_ = parent.Close()
			return nil, "", ErrOutsideWorkspace
		}
	} else if !os.IsNotExist(err) {
		_ = parent.Close()
		return nil, "", err
	}
	return parent, name, nil
}

func (g *Guard) check(relative string, write bool) (string, error) {
	clean, err := Relative(relative)
	if err != nil {
		return "", err
	}
	if write && hasGitComponent(".", clean) {
		return "", ErrGitInternalPath
	}
	if isSensitive(clean) {
		return "", ErrSensitivePath
	}
	return clean, nil
}

// Resolve methods exist for legacy callers and unconfined command working
// directories only. Their strings must never be used to reopen workspace files.
func (g *Guard) ResolveRead(relative string) (string, error) {
	file, err := g.OpenRead(relative)
	if err != nil {
		return "", err
	}
	_ = file.Close()
	return filepath.Join(g.root, relative), nil
}
func (g *Guard) ResolveWrite(relative string) (string, error) {
	parent, _, err := g.OpenWriteParent(relative)
	if err != nil {
		return "", err
	}
	_ = parent.Close()
	return filepath.Join(g.root, relative), nil
}
func (g *Guard) ResolveDirectory(relative string) (string, error) {
	root, err := g.OpenDirectory(relative)
	if err != nil {
		return "", err
	}
	_ = root.Close()
	return filepath.Join(g.root, relative), nil
}

func isSensitive(path string) bool {
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		base := strings.ToLower(part)
		switch base {
		case ".aws", ".ssh", ".kube", ".gnupg", ".docker", ".netrc", "_netrc", ".npmrc", ".git-credentials", ".pypirc", ".pgpass", "kubeconfig", "credentials.json", ".dockercfg":
			return true
		}
		if strings.HasPrefix(base, ".env") || base == "id_rsa" || base == "id_dsa" || base == "id_ecdsa" || base == "id_ed25519" {
			return true
		}
		switch filepath.Ext(base) {
		case ".key", ".pem", ".p12", ".pfx", ".crt", ".cer", ".der", ".csr", ".jks", ".keystore", ".tfstate", ".kubeconfig", ".db", ".sqlite":
			return true
		}
	}
	return false
}

func hasGitComponent(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return false
	}
	for _, part := range strings.FieldsFunc(rel, func(r rune) bool { return r == '/' || r == '\\' }) {
		if strings.EqualFold(part, ".git") {
			return true
		}
	}
	return false
}
