[CmdletBinding()]
param(
    [string]$EnvFile = (Join-Path $PSScriptRoot '.env'),
    [string]$BackupDirectory = (Join-Path (Split-Path $PSScriptRoot -Parent) '.data/backups'),
    [string]$ComposeFile = (Join-Path $PSScriptRoot 'docker-compose.yml')
)
$ErrorActionPreference = 'Stop'
if (-not (Test-Path -LiteralPath $EnvFile -PathType Leaf)) { throw "Environment file not found: $EnvFile" }
$backupKey = $null
Get-Content -LiteralPath $EnvFile | ForEach-Object {
    if ($_ -match '^\s*([^#\s][^=]*)=(.*)$' -and $Matches[1].Trim() -eq 'AICOUNCIL_BACKUP_KEY') { $backupKey = $Matches[2].Trim() }
}
if ($backupKey -notmatch '^[0-9a-fA-F]{64}$') { throw 'AICOUNCIL_BACKUP_KEY must be a 64-character hex key in the environment file' }
if (-not (Get-Command docker -ErrorAction SilentlyContinue)) { throw 'Docker CLI is required to back up the running Compose volume' }
New-Item -ItemType Directory -Force -Path $BackupDirectory | Out-Null
$stamp = [DateTime]::UtcNow.ToString('yyyyMMdd-HHmmss')
$id = [guid]::NewGuid().ToString('N')
$name = "aicouncil-$stamp-$id.aicb"
$containerArchive = "/app/.data/.aicouncil-backup-$id.aicb"
$hostArchive = Join-Path $BackupDirectory $name
$composeArgs = @('--env-file', $EnvFile, '-f', $ComposeFile)
$runnerSnapshot = "/app/.data/.aicouncil-backup-$id-runner.db"
$runnerCopy = "/app/.data/.aicouncil-backup-$id-runner.db"
$hostRunnerSnapshot = $null
$backupFailure = $null
$archiveCopyStarted = $false
$archiveCopied = $false
$cleanupErrors = [Collections.Generic.List[string]]::new()
try {
    # VACUUM INTO must run beside the original Runner DB and its live WAL.
    # Transfer the self-contained snapshot through the host: Compose cp does
    # not support a container-to-container source/destination pair.
    $hostRunnerSnapshot = [IO.Path]::GetTempFileName()
    & docker compose @composeArgs exec -T runner /aicouncil-admin snapshot --db /app/.data/runner.db --out $runnerSnapshot
    if ($LASTEXITCODE -ne 0) { throw "Runner SQLite snapshot failed with exit code $LASTEXITCODE" }
    & docker compose @composeArgs cp "runner:$runnerSnapshot" $hostRunnerSnapshot
    if ($LASTEXITCODE -ne 0) { throw "Copying Runner snapshot to host failed with exit code $LASTEXITCODE" }
    & docker compose @composeArgs cp $hostRunnerSnapshot "council:$runnerCopy"
    if ($LASTEXITCODE -ne 0) { throw "Copying Runner snapshot into Council volume failed with exit code $LASTEXITCODE" }
    & docker compose @composeArgs exec -T council /aicouncil-admin backup --db /app/.data/council.db --runner-db $runnerCopy --artifacts /app/.data/artifacts --out $containerArchive
    if ($LASTEXITCODE -ne 0) { throw "Backup creation in Council volume failed with exit code $LASTEXITCODE" }
    if (Test-Path -LiteralPath $hostArchive) { throw "Backup output already exists: $hostArchive" }
    $archiveCopyStarted = $true
    & docker compose @composeArgs cp "council:$containerArchive" $hostArchive
    if ($LASTEXITCODE -ne 0) { throw "Copying backup archive from Council volume failed with exit code $LASTEXITCODE" }
    $archiveCopied = $true
} catch {
    $backupFailure = $_
} finally {
    # Council is distroless. The admin cleanup command removes only generated
    # regular temporary files; it also succeeds when creation failed first.
    foreach ($temporary in @(
        @{ Service = 'runner'; Path = $runnerSnapshot },
        @{ Service = 'council'; Path = $runnerCopy },
        @{ Service = 'council'; Path = $containerArchive }
    )) {
        try {
            & docker compose @composeArgs exec -T $temporary.Service /aicouncil-admin cleanup --file $temporary.Path
            if ($LASTEXITCODE -ne 0) { $cleanupErrors.Add("$($temporary.Service) temporary-file cleanup failed for $($temporary.Path) with exit code $LASTEXITCODE") }
        } catch {
            $cleanupErrors.Add("$($temporary.Service) temporary-file cleanup failed for $($temporary.Path): $($_.Exception.Message)")
        }
    }
    if ($null -ne $hostRunnerSnapshot -and (Test-Path -LiteralPath $hostRunnerSnapshot)) {
        try { Remove-Item -LiteralPath $hostRunnerSnapshot -Force -ErrorAction Stop }
        catch { $cleanupErrors.Add("Host Runner snapshot cleanup failed: $($_.Exception.Message)") }
    }
    if ($archiveCopyStarted -and -not $archiveCopied -and (Test-Path -LiteralPath $hostArchive)) {
        try { Remove-Item -LiteralPath $hostArchive -Force -ErrorAction Stop }
        catch { $cleanupErrors.Add("Partial host archive cleanup failed: $($_.Exception.Message)") }
    }
}
if ($null -ne $backupFailure) {
    if ($cleanupErrors.Count -gt 0) { Write-Warning ($cleanupErrors -join '; ') }
    throw $backupFailure
}
if ($cleanupErrors.Count -gt 0) { throw ($cleanupErrors -join '; ') }
Write-Output "Encrypted backup created from Compose volume: $hostArchive"
