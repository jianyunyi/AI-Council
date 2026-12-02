[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)]
    [ValidatePattern('^v\d+\.\d+\.\d+$')]
    [string]$ReleaseTag,
    [string]$EnvFile,
    [switch]$DuringDeploy
)
$ErrorActionPreference = 'Stop'
if (-not $EnvFile) { $EnvFile = Join-Path $PSScriptRoot '.env' }
$root = Split-Path $PSScriptRoot -Parent
$compose = Join-Path $PSScriptRoot 'docker-compose.yml'
$composeArgs = @('--project-directory', $PSScriptRoot, '--env-file', $EnvFile, '-f', $compose)
$state = Join-Path $root '.data/deployments/current.json'
if (-not (Test-Path -LiteralPath $state -PathType Leaf)) { throw 'No deployment state exists for rollback.' }
$known = (Get-Content -LiteralPath $state -Raw | ConvertFrom-Json).releaseTag
if (-not $known) { throw 'Current deployment state does not contain a release tag.' }
$env:AICOUNCIL_RELEASE_TAG = $ReleaseTag
& docker compose @composeArgs pull council web runner
if ($LASTEXITCODE -ne 0) { throw 'Could not pull the requested rollback images.' }
& docker compose @composeArgs up -d --no-build --remove-orphans
if ($LASTEXITCODE -ne 0) { throw 'Rollback Compose activation failed.' }
& (Join-Path $PSScriptRoot 'wait-health.ps1') -EnvFile $EnvFile
if (-not $DuringDeploy) {
    $manifest = [ordered]@{
        releaseTag = $ReleaseTag
        deployedAt = [DateTime]::UtcNow.ToString('o')
        previousReleaseTag = $known
        rollback = $true
    }
    $manifest | ConvertTo-Json | Set-Content -Encoding utf8 -LiteralPath $state
    $manifest | ConvertTo-Json | Set-Content -Encoding utf8 -LiteralPath (Join-Path (Split-Path $state -Parent) ([DateTime]::UtcNow.ToString('yyyyMMddTHHmmssZ') + '.json'))
}
