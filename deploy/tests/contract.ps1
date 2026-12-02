$ErrorActionPreference='Stop'
$root=Split-Path $PSScriptRoot -Parent
foreach ($file in @('preflight.ps1','deploy.ps1','rollback.ps1','wait-health.ps1','smoke-test.ps1','backup.ps1','workspace-backup.ps1','workspace-restore.ps1')) { if (-not (Test-Path (Join-Path $root $file))) { throw "Missing script: $file" }; $null=[scriptblock]::Create((Get-Content (Join-Path $root $file) -Raw)) }
$compose=Get-Content (Join-Path $root 'docker-compose.yml') -Raw
foreach ($svc in @('web','council','runner')) { if ($compose -notmatch "(?s)${svc}:.*?image:\s+aicouncil-${svc}:\$\{AICOUNCIL_RELEASE_TAG:-local\}") { throw "Missing immutable tag image for $svc" } }
if ($compose -notmatch '(?s)runner:.*?volumes:.*?\$\{WORKSPACE_DIRECTORY:-\.\./workspaces\}:/workspace') { throw 'Runner workspace must remain an external bind mount.' }
$docs=Get-Content (Join-Path (Split-Path $root -Parent) 'docs/deployment/compose-production.md') -Raw
if ($docs -match 'workspace-data') { throw 'Production documentation must not claim a workspace-data named volume.' }
foreach ($needle in @('workspace-backup.ps1','workspace-restore.ps1','does not cover that external workspace','file-level snapshot')) { if ($docs -notmatch [regex]::Escape($needle)) { throw "Missing workspace backup contract documentation: $needle" } }
$python=Get-Command python3 -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
if (-not $python) { $python=Get-Command python -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1 }
if (-not $python) { throw 'Python 3.8 or newer is required for workspace backup behavior tests' }
& $python.Path -B (Join-Path $PSScriptRoot 'workspace_archive_test.py')
if ($LASTEXITCODE -ne 0) { throw "Workspace backup behavior tests failed with exit code $LASTEXITCODE" }
Write-Output 'Deployment and workspace backup contracts passed.'
& (Join-Path $PSScriptRoot 'preflight-contract.ps1')
& (Join-Path $PSScriptRoot 'health-contract.ps1')
& (Join-Path $PSScriptRoot 'backup-contract.ps1')
