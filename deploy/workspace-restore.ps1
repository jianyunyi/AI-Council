[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Archive,
    [Parameter(Mandatory)][string]$Destination
)
$ErrorActionPreference = 'Stop'
$python = Get-Command python3 -CommandType Application -ErrorAction SilentlyContinue
if (-not $python) { $python = Get-Command python -CommandType Application -ErrorAction SilentlyContinue }
if (-not $python) { throw 'Python 3.8 or newer is required for workspace restore' }
& $python.Source (Join-Path $PSScriptRoot 'workspace_archive.py') restore --archive $Archive --destination $Destination
if ($LASTEXITCODE -ne 0) { throw "Workspace restore failed with exit code $LASTEXITCODE" }
