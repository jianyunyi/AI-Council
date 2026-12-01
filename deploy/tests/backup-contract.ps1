$ErrorActionPreference = 'Stop'
$deploy = Split-Path $PSScriptRoot -Parent
$temporary = Join-Path ([IO.Path]::GetTempPath()) ('aicouncil-backup-contract-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $temporary | Out-Null

# Exercise the orchestration and all failure paths without Docker or real DBs.
function docker {
    param([Parameter(ValueFromRemainingArguments = $true)][string[]]$Args)
    $stage = ''
    if ($Args -contains 'cleanup') {
        $service = $Args[[Array]::IndexOf($Args, '-T') + 1]
        $stage = if ($service -eq 'runner') { 'cleanup-runner' } elseif ($Args[-1].EndsWith('.aicb')) { 'cleanup-archive' } else { 'cleanup-runner-copy' }
    } elseif ($Args -contains 'snapshot') {
        $stage = 'snapshot'
        $global:BackupSnapshotNames.Add($Args[-1])
    } elseif ($Args -contains 'backup') {
        $stage = 'archive'
    } elseif ($Args -contains 'cp') {
        $source = $Args[-2]
        $destination = $Args[-1]
        if ($source.StartsWith('runner:')) {
            if ($destination.StartsWith('council:')) { throw 'Container-to-container cp is unsupported.' }
            $stage = 'runner-to-host'
            $global:BackupHostSnapshot = $destination
            [IO.File]::WriteAllText($destination, 'self-contained snapshot')
        } elseif ($destination.StartsWith('council:')) {
            $stage = 'host-to-council'
            if (-not (Test-Path -LiteralPath $source -PathType Leaf)) { throw 'Host snapshot was not transferred.' }
        } elseif ($source.StartsWith('council:')) {
            $stage = 'archive-to-host'
            # Leave a partial output even on failure, so its cleanup is tested.
            [IO.File]::WriteAllText($destination, 'encrypted archive')
        }
    }
    if (-not $stage) { throw "Unexpected Docker invocation: $($Args -join ' ')" }
    $global:BackupCalls.Add($stage)
    $global:LASTEXITCODE = if ($global:BackupFailures -contains $stage) { 51 } else { 0 }
}

try {
    $envFile = Join-Path $temporary 'test.env'
    Set-Content -LiteralPath $envFile -Value ('AICOUNCIL_BACKUP_KEY=' + ('a' * 64))
    $global:BackupSnapshotNames = [Collections.Generic.List[string]]::new()
    $cases = @(
        @{ Name = 'success'; Failures = @(); Error = ''; KeepArchive = $true },
        @{ Name = 'snapshot'; Failures = @('snapshot'); Error = 'Runner SQLite snapshot failed'; KeepArchive = $false },
        @{ Name = 'runner-copy'; Failures = @('runner-to-host'); Error = 'Copying Runner snapshot to host failed'; KeepArchive = $false },
        @{ Name = 'council-copy'; Failures = @('host-to-council'); Error = 'Copying Runner snapshot into Council volume failed'; KeepArchive = $false },
        @{ Name = 'archive'; Failures = @('archive'); Error = 'Backup creation in Council volume failed'; KeepArchive = $false },
        @{ Name = 'host-copy'; Failures = @('archive-to-host'); Error = 'Copying backup archive from Council volume failed'; KeepArchive = $false },
        @{ Name = 'cleanup-runner'; Failures = @('cleanup-runner'); Error = 'runner temporary-file cleanup failed'; KeepArchive = $true },
        @{ Name = 'cleanup-runner-copy'; Failures = @('cleanup-runner-copy'); Error = 'council temporary-file cleanup failed'; KeepArchive = $true },
        @{ Name = 'cleanup-archive'; Failures = @('cleanup-archive'); Error = 'council temporary-file cleanup failed'; KeepArchive = $true },
        @{ Name = 'primary-and-cleanup'; Failures = @('archive', 'cleanup-runner'); Error = 'Backup creation in Council volume failed'; KeepArchive = $false }
    )
    foreach ($case in $cases) {
        $directory = Join-Path $temporary $case.Name
        $global:BackupFailures = $case.Failures
        $global:BackupCalls = [Collections.Generic.List[string]]::new()
        $global:BackupHostSnapshot = $null
        $failure = $null
        try { $null = & (Join-Path $deploy 'backup.ps1') -EnvFile $envFile -BackupDirectory $directory 3>&1 }
        catch { $failure = $_ }
        if ($case.Error) {
            if ($null -eq $failure -or $failure.Exception.Message -notmatch [regex]::Escape($case.Error)) { throw "Unexpected failure for $($case.Name): $failure" }
        } elseif ($null -ne $failure) { throw $failure }
        $cleanup = @($global:BackupCalls | Where-Object { $_.StartsWith('cleanup-') })
        if (($cleanup -join ',') -ne 'cleanup-runner,cleanup-runner-copy,cleanup-archive') { throw "Incomplete cleanup after $($case.Name): $($cleanup -join ',')" }
        if ($global:BackupHostSnapshot -and (Test-Path -LiteralPath $global:BackupHostSnapshot)) { throw "Host snapshot remained after $($case.Name)." }
        $archives = @(Get-ChildItem -LiteralPath $directory -Filter '*.aicb')
        $expected = if ($case.KeepArchive) { 1 } else { 0 }
        if ($archives.Count -ne $expected) { throw "Unexpected host archive count after $($case.Name): $($archives.Count)" }
        if ($case.Name -eq 'success' -and ($global:BackupCalls -join ',') -ne 'snapshot,runner-to-host,host-to-council,archive,archive-to-host,cleanup-runner,cleanup-runner-copy,cleanup-archive') { throw 'Unexpected successful backup order.' }
    }
    if (@($global:BackupSnapshotNames | Select-Object -Unique).Count -ne $cases.Count) { throw 'Temporary snapshot names were reused.' }
    Write-Output 'Backup orchestration and cleanup contract cases passed.'
} finally {
    Remove-Item -LiteralPath $temporary -Recurse -Force
    Remove-Item Function:docker
    Remove-Variable BackupSnapshotNames, BackupCalls, BackupHostSnapshot, BackupFailures -Scope Global -ErrorAction SilentlyContinue
}
