[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)]
    [string]$Archive,
    [string]$EnvFile
)
$ErrorActionPreference = 'Stop'
if (-not $EnvFile) { $EnvFile = Join-Path $PSScriptRoot '.env' }
if (-not (Test-Path -LiteralPath $Archive -PathType Leaf)) { throw 'Backup archive was not found.' }
if (-not (Test-Path -LiteralPath $EnvFile -PathType Leaf)) { throw 'Environment file was not found.' }
$settings = @{}
foreach ($line in Get-Content -LiteralPath $EnvFile) {
    if ($line -match '^\s*([A-Za-z_][A-Za-z0-9_]*)=(.*)$') { $settings[$Matches[1]] = $Matches[2].Trim().Trim([char]34).Trim([char]39) }
}
if (Test-Path 'Env:BACKUP_DIRECTORY') { $settings['BACKUP_DIRECTORY'] = $env:BACKUP_DIRECTORY }
$root = Split-Path $PSScriptRoot -Parent
$deploymentState = Join-Path $root '.data/deployments/current.json'
if (-not (Test-Path 'Env:AICOUNCIL_RELEASE_TAG') -and (Test-Path -LiteralPath $deploymentState -PathType Leaf)) {
    $activeTag = (Get-Content -LiteralPath $deploymentState -Raw | ConvertFrom-Json).releaseTag
    if ($activeTag -match '^v\d+\.\d+\.\d+$') { $env:AICOUNCIL_RELEASE_TAG = $activeTag }
}
$backupDirectory = $settings['BACKUP_DIRECTORY']
if ([string]::IsNullOrWhiteSpace($backupDirectory)) { $backupDirectory = '../.data/backups' }
if (-not [IO.Path]::IsPathRooted($backupDirectory)) { $backupDirectory = Join-Path $PSScriptRoot $backupDirectory }
$backupDirectory = [IO.Path]::GetFullPath($backupDirectory).TrimEnd([IO.Path]::DirectorySeparatorChar, [IO.Path]::AltDirectorySeparatorChar)
$archivePath = [IO.Path]::GetFullPath((Resolve-Path -LiteralPath $Archive).Path)
if (-not $archivePath.StartsWith($backupDirectory + [IO.Path]::DirectorySeparatorChar, [StringComparison]::OrdinalIgnoreCase)) { throw 'Restore verification archive must be stored in BACKUP_DIRECTORY.' }
$compose = Join-Path $PSScriptRoot 'docker-compose.yml'
$composeArgs = @('--project-directory', $PSScriptRoot, '--env-file', $EnvFile, '-f', $compose)
$containerArchive = '/backups/' + [IO.Path]::GetFileName($archivePath)
$destination = '/tmp/.restore-verify-' + [DateTime]::UtcNow.ToString('yyyyMMddTHHmmssZ')
& docker compose @composeArgs --profile maintenance run --rm --no-deps backup restore --in $containerArchive --dest $destination --require-workspace --require-runner-db
if ($LASTEXITCODE -ne 0) { throw 'Isolated restore verification failed.' }
Write-Output 'Encrypted backup restored and checked in a disposable container.'
