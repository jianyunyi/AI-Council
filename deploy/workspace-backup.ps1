[CmdletBinding()]
param(
    [string]$EnvFile = (Join-Path $PSScriptRoot '.env'),
    [string]$WorkspaceDirectory = '',
    [string]$BackupDirectory = (Join-Path (Split-Path $PSScriptRoot -Parent) '.data/backups'),
    [string]$ComposeFile = (Join-Path $PSScriptRoot 'docker-compose.yml'),
    [string]$Output = ''
)
$ErrorActionPreference = 'Stop'
# Output is a file name within BackupDirectory, never an alternate path.
$python = Get-Command python3 -CommandType Application -ErrorAction SilentlyContinue
if (-not $python) { $python = Get-Command python -CommandType Application -ErrorAction SilentlyContinue }
if (-not $python) { throw 'Python 3.8 or newer is required for workspace backup' }
$arguments = @((Join-Path $PSScriptRoot 'workspace_archive.py'), 'backup', '--env-file', $EnvFile, '--backup-directory', $BackupDirectory, '--quiesce-compose', '--compose-file', $ComposeFile)
if ($WorkspaceDirectory -ne '') { $arguments += @('--workspace-directory', $WorkspaceDirectory) }
if ($Output -ne '') { $arguments += @('--output', $Output) }
& $python.Source @arguments
if ($LASTEXITCODE -ne 0) { throw "Workspace backup failed with exit code $LASTEXITCODE" }
