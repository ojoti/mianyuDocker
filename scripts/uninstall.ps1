[CmdletBinding()]
param(
    [switch]$Purge
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

$RootDir = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
$EnvFile = Join-Path $RootDir ".env"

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

if (-not (Get-Command docker -ErrorAction SilentlyContinue)) {
    throw "docker is not installed or not in PATH"
}
& docker compose version *> $null
if ($LASTEXITCODE -ne 0) {
    throw "Docker Compose v2 is required (docker compose)"
}

$controlImage = Get-DotEnvValue -Key "CONTROL_PLANE_IMAGE"
$agentImage = Get-DotEnvValue -Key "NODE_AGENT_IMAGE"

Push-Location $RootDir
try {
    $compose = @("compose", "--profile", "agent")
    if (Test-Path -LiteralPath $EnvFile) {
        $compose = @("compose", "--env-file", $EnvFile, "--profile", "agent")
    }

    $downArguments = $compose + @("down", "--remove-orphans")
    if ($Purge) {
        Write-Warning "Removing PostgreSQL data, local backups, initial database passwords and .env."
        $downArguments += "--volumes"
    }
    & docker @downArguments
    if ($LASTEXITCODE -ne 0) {
        throw "docker compose down failed with exit code $LASTEXITCODE"
    }
}
finally {
    Pop-Location
}

if ($Purge) {
    foreach ($image in @($controlImage, $agentImage)) {
        if (-not [string]::IsNullOrWhiteSpace($image)) {
            & docker image rm $image *> $null
        }
    }
    if (Test-Path -LiteralPath $EnvFile) {
        Remove-Item -LiteralPath $EnvFile -Force
    }
    Write-Host "Purged containers, network, PostgreSQL and agent backup volumes, and .env. Requested application image removal."
}
else {
    Write-Host "Removed containers and network. PostgreSQL data, agent backups and .env were retained."
}
