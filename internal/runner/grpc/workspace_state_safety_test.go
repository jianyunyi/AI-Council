package grpc

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/aicouncil/aicouncil/internal/runner/pathguard"
	runnerv1 "github.com/aicouncil/aicouncil/internal/runner/rpc/generated"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestSharedWorkspaceContextAndMetadataFailClosed(t *testing.T) {
	for _, allowCommands := range []bool{false, true} {
		t.Run(fmt.Sprintf("allow-commands-%t", allowCommands), func(t *testing.T) {
			root := t.TempDir()
			workspace := filepath.Join(root, "ws")
			require.NoError(t, os.MkdirAll(filepath.Join(workspace, ".git"), 0o700))
			for _, name := range []string{"go.mod", "package.json", "private.txt"} {
				require.NoError(t, os.WriteFile(filepath.Join(workspace, name), []byte("private workspace bytes\n"), 0o600))
			}
			svc, err := NewService(root)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, svc.Close()) })
			svc.WithCommandExecutionEnabled(allowCommands)
			registered, err := svc.RegisterWorkspace(context.Background(), &runnerv1.RegisterWorkspaceRequest{WorkspaceId: "ws", RelativePath: "ws"})
			require.NoError(t, err)
			require.True(t, registered.Dirty, "shared mode must not claim a clean workspace")
			require.False(t, registered.IsGit, "shared mode must not detect .git metadata")
			require.Empty(t, registered.DetectedStacks, "shared mode must not detect manifest metadata")
			described, err := svc.DescribeWorkspace(context.Background(), &runnerv1.DescribeWorkspaceRequest{WorkspaceId: "ws"})
			require.NoError(t, err)
			require.Equal(t, registered.Root, described.Root)
			require.True(t, described.Dirty)
			require.False(t, described.IsGit)
			require.Empty(t, described.DetectedStacks)
			for _, id := range []string{"ws", "unknown"} {
				read, err := svc.ReadWorkspaceContext(context.Background(), &runnerv1.ReadWorkspaceContextRequest{WorkspaceId: id})
				require.Equal(t, codes.FailedPrecondition, status.Code(err), "must deny before workspace resolution")
				require.Contains(t, status.Convert(err).Message(), "shared mode")
				require.Nil(t, read, "shared mode must not return workspace bytes")
			}
		})
	}
}

func TestWorkspaceStateDoesNotExecuteRepositoryFSMonitor(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "ws")
	gitDir := filepath.Join(workspace, ".git")
	require.NoError(t, os.MkdirAll(filepath.Join(gitDir, "objects"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(gitDir, "refs", "heads"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o600))
	marker := filepath.Join(root, "fsmonitor-executed")
	hook := filepath.Join(root, "fsmonitor-hook.sh")
	script := fmt.Sprintf("#!/bin/sh\nprintf executed > '%s'\n", strings.ReplaceAll(filepath.ToSlash(marker), "'", "'\"'\"'"))
	require.NoError(t, os.WriteFile(hook, []byte(script), 0o700))
	config := "[core]\nrepositoryformatversion = 0\nbare = false\nfsmonitor = " + strconv.Quote(filepath.ToSlash(hook)) + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(gitDir, "config"), []byte(config), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "file.txt"), []byte("untracked\n"), 0o600))

	svc, err := NewService(root)
	require.NoError(t, err)
	svc.WithTrustedSingleUser(true)
	registered, err := svc.RegisterWorkspace(context.Background(), &runnerv1.RegisterWorkspaceRequest{WorkspaceId: "ws", RelativePath: "ws"})
	require.NoError(t, err)
	require.True(t, registered.IsGit)
	require.True(t, registered.Dirty, "Git dirty state is conservatively unknown")
	described, err := svc.DescribeWorkspace(context.Background(), &runnerv1.DescribeWorkspaceRequest{WorkspaceId: "ws"})
	require.NoError(t, err)
	require.Equal(t, registered.Root, described.Root)
	require.True(t, described.Dirty)
	read, err := svc.ReadWorkspaceContext(context.Background(), &runnerv1.ReadWorkspaceContextRequest{WorkspaceId: "ws"})
	require.NoError(t, err)
	require.True(t, read.IsGit)
	require.True(t, read.Dirty)
	_, err = os.Stat(marker)
	require.ErrorIs(t, err, os.ErrNotExist, "workspace metadata reads must never invoke the configured fsmonitor")
}

func TestWorkspaceStateWithoutGitMetadata(t *testing.T) {
	root := t.TempDir()
	guard, err := pathguard.New(root, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = guard.Close() })
	gotRoot, isGit, dirty := workspaceState(context.Background(), guard)
	require.Equal(t, root, gotRoot)
	require.False(t, isGit)
	require.False(t, dirty)
}
