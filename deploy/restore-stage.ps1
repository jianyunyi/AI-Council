[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)]
    [string]$Archive,
    [Parameter(Mandatory = $true)]
    [string]$Destination,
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
foreach ($name in @('BACKUP_DIRECTORY', 'AICOUNCIL_RELEASE_TAG')) {
    if (Test-Path ('Env:' + $name)) { $settings[$name] = (Get-Item ('Env:' + $name)).Value }
}
$root = Split-Path $PSScriptRoot -Parent
$deploymentState = Join-Path $root '.data/deployments/current.json'
if (-not (Test-Path 'Env:AICOUNCIL_RELEASE_TAG') -and (Test-Path -LiteralPath $deploymentState -PathType Leaf)) {
    $activeTag = (Get-Content -LiteralPath $deploymentState -Raw | ConvertFrom-Json).releaseTag
    if ($activeTag -match '^v\d+\.\d+\.\d+$') { $env:AICOUNCIL_RELEASE_TAG = $activeTag }
}
$backupDirectory = $settings['BACKUP_DIRECTORY']
if ([string]::IsNullOrWhiteSpace($backupDirectory)) { $backupDirectory = '../.data/backups' }
if (-not [IO.Path]::IsPathRooted($backupDirectory)) { $backupDirectory = Join-Path $PSScriptRoot $backupDirectory }
$backupDirectory = [IO.Path]::GetFullPath($backupDirectory)
$archivePath = [IO.Path]::GetFullPath((Resolve-Path -LiteralPath $Archive).Path)
if (-not [string]::Equals([IO.Path]::GetDirectoryName($archivePath), $backupDirectory, [StringComparison]::OrdinalIgnoreCase)) { throw 'Restore archive must be stored directly in BACKUP_DIRECTORY.' }
$destination = [IO.Path]::GetFullPath($Destination)
if (Test-Path -LiteralPath $destination) { throw 'Restore destination must not already exist.' }
New-Item -ItemType Directory -Force -Path $destination | Out-Null
if ($env:OS -eq 'Windows_NT') {
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent().Name
    & icacls $destination /inheritance:r /grant:r ($identity + ':(OI)(CI)F') | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Could not restrict restore staging directory permissions.' }
} else {
    & chmod 700 $destination
    if ($LASTEXITCODE -ne 0) { throw 'Could not restrict restore staging directory permissions.' }
}
$compose = Join-Path $PSScriptRoot 'docker-compose.yml'
$composeArgs = @('--project-directory', $PSScriptRoot, '--env-file', $EnvFile, '-f', $compose)
& docker compose @composeArgs --profile maintenance pull backup
if ($LASTEXITCODE -ne 0) { throw 'Could not pull the backup utility image.' }
$volume = $destination + ':/restore'
$containerArchive = '/backups/' + [IO.Path]::GetFileName($archivePath)
& docker compose @composeArgs --profile maintenance run --rm --no-deps -v $volume backup restore --in $containerArchive --dest /restore/payload --require-workspace --require-runner-db
if ($LASTEXITCODE -ne 0) { throw 'Snapshot restore to the isolated staging directory failed.' }
Write-Output (Join-Path $destination 'payload')
