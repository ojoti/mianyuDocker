[CmdletBinding()]
param(
    [switch]$InstallDocker,
    [switch]$PrepareOnly,
    [switch]$SmokeTest,
    [switch]$NoBuild,
    [switch]$Check,
    [switch]$Offline,
    [ValidatePattern('^v[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$')]
    [string]$ImageVersion,
    [ValidateRange(1, 3600)]
    [int]$HealthTimeoutSeconds = 180
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

$RootDir = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
$EnvFile = Join-Path $RootDir ".env"
$EnvExample = Join-Path $RootDir ".env.example"
if ($Check -and $PrepareOnly) { throw "Choose -Check or -PrepareOnly." }
if ($Offline -and $ImageVersion) { throw "Choose -Offline or -ImageVersion." }
if ($Check -or $Offline) { $InstallDocker = $false }
if ($Offline) {
    $ImageVersion = "v" + [IO.File]::ReadAllText((Join-Path $RootDir "VERSION")).Trim()
    $archive = Join-Path $RootDir "offline-images.tar.gz"
    $expected = [IO.File]::ReadAllText((Join-Path $RootDir "offline-images.sha256")).Trim()
    if ($expected -cnotmatch '^[0-9a-f]{64}$' -or (Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash -ne $expected) {
        throw "Offline image archive checksum mismatch."
    }
}
if ($ImageVersion) {
    if ($ImageVersion -cnotmatch '^v[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$') { throw "Invalid release tag." }
    if ($env:CONTROL_PLANE_IMAGE -or $env:NODE_AGENT_IMAGE) { throw "Clear the image environment overrides first." }
    $NoBuild = $true
}

function New-HexSecret {
    param([Parameter(Mandatory)][int]$ByteCount)

    $bytes = New-Object byte[] $ByteCount
    $rng = [System.Security.Cryptography.RandomNumberGenerator]::Create()
    try {
        $rng.GetBytes($bytes)
    }
    finally {
        $rng.Dispose()
    }
    return ([System.BitConverter]::ToString($bytes)).Replace("-", "").ToLowerInvariant()
}

function Get-DotEnvValue {
    param([Parameter(Mandatory)][string]$Key)

    if (-not (Test-Path -LiteralPath $EnvFile)) {
        return ""
    }
    $prefix = "$Key="
    foreach ($line in [System.IO.File]::ReadAllLines($EnvFile)) {
        if ($line.StartsWith($prefix, [System.StringComparison]::Ordinal)) {
            return $line.Substring($prefix.Length).TrimEnd("`r")
        }
    }
    return ""
}

function Set-DotEnvValue {
    param(
        [Parameter(Mandatory)][string]$Key,
        [Parameter(Mandatory)][string]$Value
    )

    $prefix = "$Key="
    $lines = [System.Collections.Generic.List[string]]::new()
    $found = $false
    foreach ($line in [System.IO.File]::ReadAllLines($EnvFile)) {
        if ($line.StartsWith($prefix, [System.StringComparison]::Ordinal)) {
            $lines.Add("$Key=$Value")
            $found = $true
        }
        else {
            $lines.Add($line)
        }
    }
    if (-not $found) {
        $lines.Add("$Key=$Value")
    }
    $utf8WithoutBom = New-Object System.Text.UTF8Encoding($false)
    [System.IO.File]::WriteAllLines($EnvFile, $lines, $utf8WithoutBom)
}

function Test-Placeholder {
    param([AllowEmptyString()][string]$Value)
    return [string]::IsNullOrWhiteSpace($Value) -or
        $Value.StartsWith("change-me", [System.StringComparison]::OrdinalIgnoreCase) -or
        $Value.StartsWith("replace-", [System.StringComparison]::OrdinalIgnoreCase)
}

function Ensure-Secret {
    param(
        [Parameter(Mandatory)][string]$Key,
        [Parameter(Mandatory)][int]$ByteCount,
        [string]$Prefix = ""
    )

    $current = Get-DotEnvValue -Key $Key
    if (Test-Placeholder -Value $current) {
        Set-DotEnvValue -Key $Key -Value ($Prefix + (New-HexSecret -ByteCount $ByteCount))
    }
}

function Invoke-Docker {
    param([Parameter(Mandatory)][string[]]$Arguments)

    & docker @Arguments
    if ($LASTEXITCODE -ne 0) {
        throw "docker $($Arguments -join ' ') failed with exit code $LASTEXITCODE"
    }
}

function Test-DockerReady {
    # Windows PowerShell 5.1 can promote native stderr to a terminating error.
    $ErrorActionPreference = "Continue"
    & docker info *> $null
    return ($LASTEXITCODE -eq 0)
}

function Initialize-Docker {
    $locations = @("$env:ProgramFiles\Docker\Docker", "$env:LOCALAPPDATA\Programs\DockerDesktop")
    if (-not (Get-Command docker -ErrorAction SilentlyContinue)) {
        foreach ($dir in $locations) {
            if (Test-Path -LiteralPath "$dir\resources\bin\docker.exe") {
                $env:PATH = "$dir\resources\bin;$env:PATH"
                break
            }
        }
    }
    if (-not (Get-Command docker -ErrorAction SilentlyContinue)) {
        if (-not $InstallDocker) { throw "Docker Desktop not found. Use install.cmd to install it." }
        if (-not (Get-Command winget -ErrorAction SilentlyContinue)) {
            throw "Install Windows App Installer or Docker Desktop, then run install.cmd again."
        }
        Write-Host "Installing Docker Desktop via WinGet. Review any license or administrator prompts."
        & winget install --exact --id Docker.DockerDesktop --source winget
        if ($LASTEXITCODE -ne 0) { throw "Docker Desktop install did not finish. Check WinGet output; restart Windows if requested and rerun install.cmd." }
        foreach ($dir in $locations) {
            if (Test-Path -LiteralPath "$dir\resources\bin\docker.exe") {
                $env:PATH = "$dir\resources\bin;$env:PATH"
                break
            }
        }
    }
    if (-not (Get-Command docker -ErrorAction SilentlyContinue)) {
        throw "Restart Windows if required, start Docker Desktop, then rerun install.cmd."
    }
    Invoke-Docker -Arguments @("compose", "version")
    if (-not $NoBuild) { Invoke-Docker -Arguments @("buildx", "version") }
    $endpoint = (& docker context inspect --format "{{.Endpoints.docker.Host}}" | Select-Object -First 1)
    if ($LASTEXITCODE -ne 0 -or $endpoint -notlike "npipe://*" -or ($env:DOCKER_HOST -and $env:DOCKER_HOST -notlike "npipe://*")) {
        throw "Select the local Docker Desktop context and clear any remote DOCKER_HOST before installing."
    }
    $ready = Test-DockerReady
    if (-not $ready -and $InstallDocker) {
        foreach ($dir in $locations) {
            $desktop = Join-Path $dir "Docker Desktop.exe"
            if (Test-Path -LiteralPath $desktop) {
                Start-Process -FilePath $desktop -WindowStyle Hidden
                break
            }
        }
        Write-Host "Waiting for Docker Desktop. Complete first-run prompts in Docker Desktop."
        $deadline = [DateTime]::UtcNow.AddSeconds($HealthTimeoutSeconds)
        do {
            Start-Sleep -Seconds 3
            $ready = Test-DockerReady
        } while (-not $ready -and [DateTime]::UtcNow -lt $deadline)
    }
    if (-not $ready) { throw "Start Docker Desktop, check WSL 2 / virtualization, and restart Windows if requested. Then rerun install.cmd." }
    if ((& docker info --format "{{.OSType}}") -ne "linux") { throw "Switch Docker Desktop to Linux containers." }
}

function Test-Prerequisites {
    $api = Invoke-Docker -Arguments @("version", "--format", "{{.Server.APIVersion}}")
    if ([version]$api -lt [version]"1.43") { throw "Docker API 1.43 or later is required." }
    $drive = [IO.DriveInfo]::new([IO.Path]::GetPathRoot($RootDir))
    if ($drive.AvailableFreeSpace -lt 512MB) { throw "At least 512 MiB is required on the project filesystem." }
    if ($SmokeTest -and -not (Get-Command curl.exe -ErrorAction SilentlyContinue)) { throw "Install curl.exe for the host smoke test." }
    $portText = if ($env:CONTROL_PLANE_PORT) { $env:CONTROL_PLANE_PORT } else { Get-DotEnvValue -Key "CONTROL_PLANE_PORT" }
    if (-not $portText) { $portText = "8080" }
    if ($portText -notmatch '^[1-9][0-9]{0,4}$' -or [int]$portText -gt 65535) { throw "Invalid CONTROL_PLANE_PORT." }
    $listeners = [Net.NetworkInformation.IPGlobalProperties]::GetIPGlobalProperties().GetActiveTcpListeners()
    if ($listeners.Port -contains [int]$portText) {
        $project = if ($env:COMPOSE_PROJECT_NAME) { $env:COMPOSE_PROJECT_NAME } else { Get-DotEnvValue -Key "COMPOSE_PROJECT_NAME" }
        if (-not $project) { $project = "mianyu-docker" }
        $id = Invoke-Docker -Arguments @("ps","-q","--filter","label=com.docker.compose.project=$project","--filter","label=com.docker.compose.service=control-plane")
        if (-not $id -or -not ((Invoke-Docker -Arguments @("port",$id,"8080/tcp")) -match ":$portText$")) {
            throw "TCP port $portText in use. Set a free CONTROL_PLANE_PORT in .env."
        }
    }
    Write-Host "Preflight: Linux Docker API $api, $([Math]::Floor($drive.AvailableFreeSpace / 1MB)) MiB free, TCP port $portText."
}
if (-not (Test-Path -LiteralPath $EnvExample)) {
    throw ".env.example is missing"
}
if (-not $NoBuild) {
    foreach ($requiredPath in @("VERSION", "LICENSE", "Dockerfile", "docker-compose.yml", "go.mod", "go.sum", "cmd/control-plane", "cmd/node-agent",
            "api/openapi.yaml", "migrations/001_init.sql", "migrations/002_seed.sql", "migrations/003_runtime.sql", "migrations/004_operations.sql",
            "migrations/005_fleet.sql", "migrations/006_commerce.sql", "migrations/007_admin.sql", "migrations/008_tools.sql",
            "migrations/010_commerce_services.sql", "migrations/011_workspace.sql", "migrations/012_log_requests.sql",
            "migrations/013_transfers.sql", "migrations/014_backup_policy.sql", "migrations/019_updates.sql",
            "internal/api/web/workspace.js", "internal/api/web/workspace.css", "internal/api/web/xterm.js", "internal/api/web/xterm.css",
            "internal/api/web/addon-fit.js", "internal/api/web/highlight.min.js", "internal/api/web/github-dark.min.css",
            "internal/api/web/lucide.txt", "internal/api/web/xterm-license.txt", "internal/api/web/addon-fit-license.txt", "internal/api/web/highlight-license.txt",
            "internal/api/web/index.html", "internal/api/web/console.js", "internal/api/web/console.css", "scripts/registry.empty.json",
            "internal/api/web/admin.js", "internal/api/web/admin.css", "internal/api/web/tools.js", "internal/api/web/tools.css",
            "internal/api/web/fleet.js", "internal/api/web/fleet.css", "internal/api/web/commerce.js",
            "internal/api/web/portal.html", "internal/api/web/portal.js", "internal/api/web/portal.css")) {
        if (-not (Test-Path -LiteralPath (Join-Path $RootDir $requiredPath))) {
            throw "$requiredPath is missing"
        }
    }
}
if (-not $PrepareOnly) {
    Initialize-Docker
    Test-Prerequisites
    if ($Check) { return }
    if ($Offline) { Invoke-Docker -Arguments @("load", "--input", $archive) }
}

$createdEnv = $false
if (-not (Test-Path -LiteralPath $EnvFile)) {
    Copy-Item -LiteralPath $EnvExample -Destination $EnvFile
    $createdEnv = $true
    Write-Host "Created $EnvFile"
}

Ensure-Secret -Key "POSTGRES_PASSWORD" -ByteCount 32
Ensure-Secret -Key "JWT_SECRET" -ByteCount 64
Ensure-Secret -Key "AGENT_TOKEN" -ByteCount 48
Ensure-Secret -Key "API_CLIENT_ID" -ByteCount 12 -Prefix "cli_"
Ensure-Secret -Key "API_CLIENT_SECRET" -ByteCount 32
Ensure-Secret -Key "CONSOLE_PASSWORD" -ByteCount 16

if (-not $createdEnv) {
    $missing = foreach ($line in [IO.File]::ReadAllLines($EnvExample)) {
        if ($line -cmatch '^(CONSOLE_TOTP_SECRET|API_CLIENT_CIDRS|API_CLIENT_RPM|AGENT_WORKERS|AGENT_QUOTA_VOLUME_DRIVER|ALERT_[A-Z_]+|MIANYU_[A-Z0-9_]+)=') {
            if (-not (Select-String -LiteralPath $EnvFile -Pattern ("^" + $Matches[1] + "=") -CaseSensitive -Quiet)) { $line }
        }
    }
    if ($missing) {
        [IO.File]::AppendAllText($EnvFile, "`n" + ($missing -join "`n") + "`n", [Text.UTF8Encoding]::new($false))
    }
}
if ($ImageVersion) {
    Set-DotEnvValue -Key "CONTROL_PLANE_IMAGE" -Value "ghcr.io/ojoti/mianyudocker/control-plane:$ImageVersion"
    Set-DotEnvValue -Key "NODE_AGENT_IMAGE" -Value "ghcr.io/ojoti/mianyudocker/node-agent:$ImageVersion"
}

if ($PrepareOnly) {
    Write-Host "Prepared $EnvFile. No services started."
    return
}
$detect = $createdEnv -or (Get-DotEnvValue -Key "AGENT_AUTODETECT") -eq "true"
if ($detect) {
    $cpuText = (& docker info --format "{{.NCPU}}" 2>$null | Select-Object -First 1)
    $dockerCpu = 0
    if ($null -ne $cpuText -and [int]::TryParse(([string]$cpuText).Trim(), [ref]$dockerCpu)) {
        $allocatableCpu = [Math]::Max(500, $dockerCpu * 800)
        Set-DotEnvValue -Key "AGENT_CPU_MILLI" -Value ([string]$allocatableCpu)
    }

    $memoryText = (& docker info --format "{{.MemTotal}}" 2>$null | Select-Object -First 1)
    [long]$dockerMemory = 0
    if ($null -ne $memoryText -and [long]::TryParse(([string]$memoryText).Trim(), [ref]$dockerMemory)) {
        $memoryMiB = [Math]::Floor($dockerMemory / 1MB * 0.8)
        $allocatableMemory = [Math]::Max(512.0, $memoryMiB)
        Set-DotEnvValue -Key "AGENT_MEMORY_MIB" -Value ([string]$allocatableMemory)
    }
}

Push-Location $RootDir
try {
    $compose = @("compose", "--env-file", $EnvFile, "--profile", "agent")
    Invoke-Docker -Arguments ($compose + @("config", "--quiet"))

    if (-not $NoBuild) {
        Invoke-Docker -Arguments ($compose + @("build", "control-plane", "node-agent"))
    }
    if ($ImageVersion -and -not $Offline) {
        Invoke-Docker -Arguments ($compose + @("pull", "control-plane", "node-agent", "postgres"))
    }
    if ($detect) {
        # Check socket metadata inside Docker Desktop's Linux VM using our own image.
        $statArgs = $compose + @("run", "--rm", "--no-deps", "--pull", "never", "-T", "--entrypoint", "stat", "node-agent", "-c", "%g", "/var/run/docker.sock")
        $gid = (& docker @statArgs | Select-Object -Last 1)
        if ($LASTEXITCODE -ne 0 -or [string]$gid -notmatch '^[0-9]+$') {
            throw "Cannot read Docker socket group. Check Linux containers and Docker Desktop socket sharing."
        }
        Set-DotEnvValue -Key "DOCKER_GID" -Value ([string]$gid)
        Set-DotEnvValue -Key "AGENT_AUTODETECT" -Value "false"
    }
    $up = $compose + @("up", "-d", "--no-build")
    if ($ImageVersion) { $up += @("--pull","never") }
    Invoke-Docker -Arguments $up

    function Wait-ServiceHealthy {
        param([Parameter(Mandatory)][string]$Service)

        $deadline = [DateTime]::UtcNow.AddSeconds($HealthTimeoutSeconds)
        Write-Host -NoNewline "Waiting for $Service"
        while ([DateTime]::UtcNow -lt $deadline) {
            $containerId = (& docker @compose ps --all --quiet $Service 2>$null | Select-Object -First 1)
            if ($null -ne $containerId -and -not [string]::IsNullOrWhiteSpace([string]$containerId)) {
                $containerId = ([string]$containerId).Trim()
                $status = (& docker inspect --format "{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}" $containerId 2>$null | Select-Object -First 1)
                $status = ([string]$status).Trim()
                if ($status -in @("healthy", "running")) {
                    Write-Host " ready"
                    return
                }
                if ($status -in @("exited", "dead")) {
                    Write-Host " failed ($status)"
                    & docker @compose logs --tail 80 $Service
                    throw "$Service failed during startup"
                }
            }
            Write-Host -NoNewline "."
            Start-Sleep -Seconds 2
        }
        Write-Host " timed out"
        & docker @compose logs --tail 80 $Service
        throw "$Service did not become healthy within $HealthTimeoutSeconds seconds"
    }

    Wait-ServiceHealthy -Service "postgres"
    Wait-ServiceHealthy -Service "control-plane"
    Wait-ServiceHealthy -Service "node-agent"
    Invoke-Docker -Arguments ($compose + @("exec","-T","control-plane","/app/control-plane","check-ready"))
    if ($SmokeTest) {
        $probed = $false
        $smoke = $compose + @("exec","-T","control-plane","/app/control-plane","smoke-host")
        & docker @smoke | ForEach-Object {
            if ($_ -cmatch '^MIANYU_HTTP_PROBE ([0-9]{1,5}) (smoke-[a-f0-9]{32})$') {
                $target = "http://127.0.0.1:$($Matches[1])/?probe=$($Matches[2])"
                $status = & curl.exe -q --noproxy "*" --http1.1 --max-time 10 -s -o NUL -w "%{http_code}" $target
                $probed = $LASTEXITCODE -eq 0 -and $status -eq "200"
            } else {
                Write-Host $_
            }
        }
        if ($LASTEXITCODE -ne 0 -or -not $probed) { throw "Host HTTP smoke test failed." }
    }
}
finally {
    Pop-Location
}

$bindAddress = Get-DotEnvValue -Key "CONTROL_PLANE_BIND_ADDRESS"
if ($bindAddress -in @("", "0.0.0.0", "::", "[::]")) {
    $displayHost = "127.0.0.1"
}
else {
    $displayHost = $bindAddress
}
$port = Get-DotEnvValue -Key "CONTROL_PLANE_PORT"
if ([string]::IsNullOrWhiteSpace($port)) {
    $port = "8080"
}
$baseUrl = "http://${displayHost}:${port}"
$publicUrl = Get-DotEnvValue -Key "PUBLIC_BASE_URL"
if ($publicUrl -like "https://*") { $baseUrl = $publicUrl.TrimEnd("/") }
$clientId = Get-DotEnvValue -Key "API_CLIENT_ID"

Write-Host ""
Write-Host "mianyuDocker installation complete."
if ((Get-DotEnvValue -Key "CONSOLE_ENABLED") -notin @("false", "0", "f")) {
    Write-Host "Console: $baseUrl/"
    Write-Host "Administrator: admin (CONSOLE_PASSWORD in $EnvFile)"
}
Write-Host "API: $baseUrl/api/v1"
Write-Host "Customer portal: $baseUrl/portal/"
Write-Host "API client ID: $clientId"
Write-Host "Client secret: API_CLIENT_SECRET in $EnvFile (do not share this file)."
Write-Host "See DEPLOYMENT.md for the token endpoint and create request."
