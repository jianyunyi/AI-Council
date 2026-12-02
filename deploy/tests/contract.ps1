$ErrorActionPreference='Stop'
$root=Split-Path $PSScriptRoot -Parent
foreach($file in @('preflight.ps1','backup.ps1','deploy.ps1','rollback.ps1','restore-verify.ps1','restore-stage.ps1','wait-health.ps1')){if(!(Test-Path (Join-Path $root $file))){throw 'Missing script'};$null=[scriptblock]::Create((Get-Content (Join-Path $root $file) -Raw))}
$backup=Get-Content (Join-Path $root 'backup.ps1') -Raw
foreach($item in @('$KeepStopped','--workspace','--runner-db','OutputPath')){if(!$backup.Contains($item)){throw 'Missing backup contract'}}
$deploy=Get-Content (Join-Path $root 'deploy.ps1') -Raw
if(!$deploy.Contains('Mandatory = $true') -or !$deploy.Contains('v\d+\.\d+\.\d+') -or !$deploy.Contains('pull web council runner') -or !$deploy.Contains('-KeepStopped') -or !$deploy.Contains('docker volume inspect')){throw 'Deployment must require a release tag, detect persistent state, back it up, and pull release images before upgrading.'}
if($deploy -match 'docker compose[^\r\n]*\sbuild(\s|$)'){throw 'Production deployment must not build on the host.'}
$rollback=Get-Content (Join-Path $root 'rollback.ps1') -Raw
if(!$rollback.Contains('pull council web runner')){throw 'Rollback must pull images from the registry.'}
$restore=Get-Content (Join-Path $root 'restore-verify.ps1') -Raw
foreach($item in @('--require-workspace','--require-runner-db','/tmp/.restore-verify-')){if(!$restore.Contains($item)){throw 'Restore verification must require both snapshots and use a disposable destination.'}}
$restoreStage=Get-Content (Join-Path $root 'restore-stage.ps1') -Raw
foreach($item in @('--require-workspace','--require-runner-db','/restore/payload','/inheritance:r')){if(!$restoreStage.Contains($item)){throw 'Recovery staging must require complete snapshots and protect the isolated output.'}}
$compose=Get-Content (Join-Path $root 'docker-compose.yml') -Raw
if([regex]::Matches($compose,'image:\s+\$\{AICOUNCIL_IMAGE_NAMESPACE:-aicouncil\}/aicouncil-(web|council|runner):\$\{AICOUNCIL_RELEASE_TAG:-local\}').Count -ne 4){throw 'Application and maintenance images must use a namespace and immutable release tag.'}
$workflow=Get-Content (Join-Path (Split-Path $root -Parent) '.github/workflows/release.yml') -Raw
if(!$workflow.Contains('github.ref_name') -or !$workflow.Contains('github.sha') -or $workflow.Contains('workflow_dispatch') -or !$workflow.Contains('uses: ./.github/workflows/ci.yml')){throw 'Release workflow must validate, then publish version and commit tags only from release tags.'}
$smoke=Get-Content (Join-Path $root 'smoke-test.ps1') -Raw
$moduleImport=$smoke.IndexOf('Import-Module Microsoft.PowerShell.Utility')
$sessionType=$smoke.IndexOf('[Microsoft.PowerShell.Commands.WebRequestSession]')
if($moduleImport -lt 0 -or $sessionType -lt 0 -or $moduleImport -gt $sessionType){throw 'Smoke tests must load PowerShell utility commands before creating a web request session.'}
Import-Module Microsoft.PowerShell.Utility -ErrorAction Stop
$session=[Microsoft.PowerShell.Commands.WebRequestSession]::new()
if($null -eq $session){throw 'PowerShell utility module did not create a web request session.'}
Write-Output 'Deployment script contracts passed.'
& (Join-Path $PSScriptRoot 'preflight-contract.ps1')
& (Join-Path $PSScriptRoot 'health-contract.ps1')
