[CmdletBinding()]
param(
    [string]$EnvFile,
    [string]$OutputPath,
    [switch]$KeepStopped
)
$ErrorActionPreference = 'Stop'
if (-not $EnvFile) { $EnvFile = Join-Path $PSScriptRoot '.env' }
if (-not (Test-Path -LiteralPath $EnvFile -PathType Leaf)) { throw 'Environment file not found.' }
$composeFile = Join-Path $PSScriptRoot 'docker-compose.yml'
$composeArgs = @('--project-directory', $PSScriptRoot, '--env-file', $EnvFile, '-f', $composeFile)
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
$workspaceDirectory = $settings['WORKSPACE_DIRECTORY']
if ([string]::IsNullOrWhiteSpace($workspaceDirectory)) { $workspaceDirectory = '../workspaces' }
if (Test-Path 'Env:WORKSPACE_DIRECTORY') { $workspaceDirectory = $env:WORKSPACE_DIRECTORY }
if (-not [IO.Path]::IsPathRooted($workspaceDirectory)) { $workspaceDirectory = Join-Path $PSScriptRoot $workspaceDirectory }
if (-not (Test-Path -LiteralPath $workspaceDirectory -PathType Container)) { throw 'Configured WORKSPACE_DIRECTORY is missing or not a directory.' }
New-Item -ItemType Directory -Force -Path $backupDirectory | Out-Null
$stamp = [DateTime]::UtcNow.ToString('yyyyMMddTHHmmssZ')
if ([string]::IsNullOrWhiteSpace($OutputPath)) { $OutputPath = Join-Path $backupDirectory ('aicouncil-{0}.aicb' -f $stamp) }
$archivePath = [IO.Path]::GetFullPath($OutputPath)
if (-not $archivePath.StartsWith($backupDirectory + [IO.Path]::DirectorySeparatorChar, [StringComparison]::OrdinalIgnoreCase)) { throw 'Backup OutputPath must be inside BACKUP_DIRECTORY.' }
$archiveName = [IO.Path]::GetFileName($archivePath)
if ([IO.Path]::GetExtension($archiveName) -ne '.aicb' -or (Test-Path -LiteralPath $archivePath)) { throw 'Backup OutputPath must be a new .aicb file.' }
$containerArchive = '/backups/' + $archiveName
$wasRunning = @{ council = $false; runner = $false }
foreach ($service in @('council', 'runner')) {
    $ids = @(& docker compose @composeArgs ps --status running -q $service)
    if ($LASTEXITCODE -ne 0) { throw ('Could not inspect the {0} service state.' -f $service) }
    $wasRunning[$service] = $ids.Count -gt 0
}
& docker compose @composeArgs --profile maintenance pull backup
if ($LASTEXITCODE -ne 0) { throw 'Could not pull the backup utility image.' }
try {
    $stopServices = @('council', 'runner') | Where-Object { $wasRunning[$_] }
    if ($stopServices.Count -gt 0) {
        & docker compose @composeArgs stop -t 30 @stopServices
        if ($LASTEXITCODE -ne 0) { throw 'Could not stop Council and Runner for a consistent snapshot.' }
    }
    & docker compose @composeArgs --profile maintenance run --rm --no-deps backup backup --db /app/.data/council.db --artifacts /app/.data/artifacts --workspace /workspace --runner-db /runner-data/runner.db --out $containerArchive
    if ($LASTEXITCODE -ne 0) { throw 'Encrypted backup command failed.' }
    $archive = Get-Item -LiteralPath $archivePath -ErrorAction SilentlyContinue
    if (-not $archive -or $archive.Length -le 0) { throw 'Backup command did not create a non-empty host archive.' }
} finally {
    if (-not $KeepStopped) {
        foreach ($service in @('runner', 'council')) {
            if ($wasRunning[$service]) {
                & docker compose @composeArgs start $service
                if ($LASTEXITCODE -ne 0) { throw ('Backup completed or failed, but the original {0} state could not be restored.' -f $service) }
            }
        }
    }
}
Write-Output $archivePath
