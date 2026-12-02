[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)]
    [ValidatePattern('^v\d+\.\d+\.\d+$')]
    [string]$ReleaseTag,
    [string]$EnvFile
)
$ErrorActionPreference = 'Stop'
if (-not $EnvFile) { $EnvFile = Join-Path $PSScriptRoot '.env' }
$root = Split-Path $PSScriptRoot -Parent
$compose = Join-Path $PSScriptRoot 'docker-compose.yml'
$composeArgs = @('--project-directory', $PSScriptRoot, '--env-file', $EnvFile, '-f', $compose)
& (Join-Path $PSScriptRoot 'preflight.ps1') -EnvFile $EnvFile
$state = Join-Path $root '.data/deployments'
$current = Join-Path $state 'current.json'
New-Item -ItemType Directory -Force -Path $state | Out-Null
$previous = $null
if (Test-Path -LiteralPath $current -PathType Leaf) {
    $previous = (Get-Content -LiteralPath $current -Raw | ConvertFrom-Json).releaseTag
    if ($previous -notmatch '^v\d+\.\d+\.\d+$') { throw 'Current deployment state does not contain a stable release tag.' }
}
if ($previous -and $ReleaseTag -eq $previous) { throw 'Release tag is already active.' }
$activeServices = @()
foreach ($service in @('caddy', 'council', 'runner', 'web', 'prometheus')) {
    $ids = @(& docker compose @composeArgs ps -q $service)
    if ($LASTEXITCODE -ne 0) { throw 'Could not inspect the current deployment.' }
    if ($ids.Count -gt 0) { $activeServices += $service }
}
$env:AICOUNCIL_RELEASE_TAG = $ReleaseTag
$composeConfig = & docker compose @composeArgs config --format json
if ($LASTEXITCODE -ne 0) { throw 'Could not resolve the Compose deployment volumes.' }
$composeModel = ($composeConfig -join [Environment]::NewLine) | ConvertFrom-Json
$councilVolumeName = $composeModel.volumes.'council-data'.name
if (-not $councilVolumeName) { throw 'Could not resolve the Council data volume name.' }
& docker volume inspect $councilVolumeName *> $null
$hasCouncilVolume = $LASTEXITCODE -eq 0
if (($activeServices.Count -gt 0 -or $hasCouncilVolume) -and -not $previous) { throw 'An existing stack or Council data volume has no recorded release state; refusing an unrollbackable upgrade.' }
$needsBackup = $hasCouncilVolume
$settings = @{}
foreach ($line in Get-Content -LiteralPath $EnvFile) {
    if ($line -match '^\s*([A-Za-z_][A-Za-z0-9_]*)=(.*)$') { $settings[$Matches[1]] = $Matches[2].Trim().Trim([char]34).Trim([char]39) }
}
$backupDirectory = $settings['BACKUP_DIRECTORY']
if ([string]::IsNullOrWhiteSpace($backupDirectory)) { $backupDirectory = '../.data/backups' }
if (Test-Path 'Env:BACKUP_DIRECTORY') { $backupDirectory = $env:BACKUP_DIRECTORY }
if (-not [IO.Path]::IsPathRooted($backupDirectory)) { $backupDirectory = Join-Path $PSScriptRoot $backupDirectory }
$backupDirectory = [IO.Path]::GetFullPath($backupDirectory)
try {
    & docker compose @composeArgs pull web council runner
    if ($LASTEXITCODE -ne 0) { throw 'Could not pull the requested release images.' }
    $backupPath = $null
    if ($needsBackup) {
        $backupPath = Join-Path $backupDirectory ('aicouncil-upgrade-{0}.aicb' -f [DateTime]::UtcNow.ToString('yyyyMMddTHHmmssZ'))
        & (Join-Path $PSScriptRoot 'backup.ps1') -EnvFile $EnvFile -OutputPath $backupPath -KeepStopped
        if (-not (Test-Path -LiteralPath $backupPath -PathType Leaf)) { throw 'Pre-upgrade backup archive was not found.' }
        & (Join-Path $PSScriptRoot 'restore-verify.ps1') -EnvFile $EnvFile -Archive $backupPath
    }
    & docker compose @composeArgs up -d --no-build --remove-orphans
    if ($LASTEXITCODE -ne 0) { throw 'Compose activation failed.' }
    & (Join-Path $PSScriptRoot 'wait-health.ps1') -EnvFile $EnvFile
    $manifest = [ordered]@{
        releaseTag = $ReleaseTag
        deployedAt = [DateTime]::UtcNow.ToString('o')
        previousReleaseTag = $previous
        backupOutcome = if ($backupPath) { 'created' } else { 'not-needed' }
        backupPath = $backupPath
    }
    $manifest | ConvertTo-Json | Set-Content -Encoding utf8 -LiteralPath $current
    $manifest | ConvertTo-Json | Set-Content -Encoding utf8 -LiteralPath (Join-Path $state ([DateTime]::UtcNow.ToString('yyyyMMddTHHmmssZ') + '.json'))
} catch {
    if ($previous) {
        & (Join-Path $PSScriptRoot 'rollback.ps1') -ReleaseTag $previous -EnvFile $EnvFile -DuringDeploy
    } else {
        & docker compose @composeArgs stop -t 30
        if ($LASTEXITCODE -ne 0) { throw 'Deployment failed and stopping the stack also failed.' }
    }
    throw
}
