# Exercise the deployment scripts in isolation without a Docker daemon.
$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
$tempRoot = (Resolve-Path -LiteralPath $env:TEMP).ProviderPath
$stage = Join-Path $tempRoot ("mianyu-ops-" + [Guid]::NewGuid().ToString("N"))
$calls = [Collections.Generic.List[string]]::new()
function docker {
    $global:LASTEXITCODE = 0
    $command = $args -join ' '
    $calls.Add($command)
    switch -Wildcard ($command) {
        "context inspect *" { return "npipe://test" }
        "ps -q *" { return "abcdefabcdef" }
        "port *" { return "127.0.0.1:60549" }
        "info --format *OSType*" { return "linux" }
        "info --format *NCPU*" { return "4" }
        "info --format *MemTotal*" { return "4294967296" }
        "version --format *APIVersion*" { return "1.45" }
        "compose * run *stat*" { return "100" }
        "compose * ps *" { return "abcdefabcdef" }
        "inspect *State.Health*" { return "healthy" }
        "inspect *Image*" { return ("sha256:" + "a" * 64) }
        "image inspect *" { return ("sha256:" + "a" * 64) }
        "exec * printenv POSTGRES_*" { return "mianyu" }
        "cp *:/tmp/*" {
            if ($args[1] -like "*:/tmp/*") {
                Copy-Item -LiteralPath "$stage\docker-compose.yml" -Destination $args[2]
            }
            return
        }
        "* /app/control-plane check-update" { return "Update: v2.0.0" }
        "* /app/control-plane check" { throw "Unexpected business call" }
        "*pg_stat_activity*" { if ($scenario -eq "blocked") { return "f" }; return "t" }
        "*ALTER DATABASE*" { if ($scenario -eq "lost") { $global:LASTEXITCODE = 1 }; return }
    }
}
if ((Get-Command docker).CommandType -ne "Function") { throw "Docker stub not active." }
$saved = @{}
foreach ($name in "MIANYU_BACKUP_PARENT", "API_CLIENT_CIDRS", "API_CLIENT_RPM", "CONTROL_PLANE_PORT", "DOCKER_HOST") {
    $saved[$name] = [Environment]::GetEnvironmentVariable($name)
}
$null = New-Item -ItemType Directory -Path "$stage\scripts"
try {
    Copy-Item -LiteralPath "$root\scripts\ops.ps1","$root\scripts\install.ps1" -Destination "$stage\scripts"
    Copy-Item -LiteralPath "$root\docker-compose.yml","$root\.env.example" -Destination $stage
    $env:MIANYU_BACKUP_PARENT = $stage
    $env:API_CLIENT_CIDRS = "192.0.2.0/24"
    $env:API_CLIENT_RPM = "1"
    $env:CONTROL_PLANE_PORT = "60549"
    $env:DOCKER_HOST = "npipe://test"
    $scenario = "clean"
    & "$stage\scripts\install.ps1" -NoBuild | Out-Null
    & "$stage\scripts\ops.ps1" upgrade
    & "$stage\scripts\ops.ps1" upgrade-image v2.0.0
    if (@($calls -like "* /app/control-plane check-ready").Count -ne 3) { throw "missing readiness checks" }
    $snapshot = (Get-ChildItem -LiteralPath "$stage\.mianyu-backups" -Directory | Select-Object -First 1).Name
    foreach ($scenario in @("blocked", "lost", "clean")) {
        $calls.Clear()
        $ok = $true
        try { & "$stage\scripts\ops.ps1" rollback $snapshot -ConfirmRestore }
        catch {
            $ok = $false
            if ($_.Exception.Message -notmatch "Database switch blocked|Docker operation failed") { throw }
        }
        if (($scenario -eq "clean") -ne $ok) { throw "wrong outcome for $scenario" }
        if (($scenario -eq "blocked") -ne [bool]($calls -like "* start control-plane node-agent")) { throw "wrong restart for $scenario" }
        if (($scenario -ne "blocked") -ne [bool]($calls -like "*ALTER DATABASE*")) { throw "wrong switch for $scenario" }
        if (($scenario -eq "clean") -ne [bool]($calls -like "compose * up *")) { throw "wrong deployment for $scenario" }
    }
} finally {
    foreach ($name in $saved.Keys) { [Environment]::SetEnvironmentVariable($name, $saved[$name]) }
    $resolved = (Resolve-Path -LiteralPath $stage).ProviderPath
    if ($resolved -ne $stage -or (Split-Path -Parent $resolved) -ne $tempRoot -or
        ((Get-Item -LiteralPath $resolved).Attributes -band [IO.FileAttributes]::ReparsePoint)) {
        throw "Unexpected test directory."
    }
    Remove-Item -LiteralPath $resolved -Force -Recurse
}
Write-Host "PASS: PowerShell install, upgrade, upgrade-image, preflight rejection, uncertain switch, successful rollback."
