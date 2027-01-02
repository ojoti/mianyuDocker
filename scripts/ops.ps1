[CmdletBinding()]
param(
    [Parameter(Mandatory, Position=0)]
    [ValidateSet("diagnose", "backup", "upgrade", "restore", "rollback", "check-update", "upgrade-image")]
    [string]$Action,
    [Parameter(Position=1)]
    [string]$Snapshot = "",
    [switch]$ConfirmRestore,
    [switch]$DryRun
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"
$switchDB = $Action -in @("restore", "rollback")
if ($switchDB) {
    if ($Snapshot -cnotmatch '^\d{8}T\d{6}Z-[a-f0-9]{8}$') { throw "A snapshot ID is required." }
    if (-not $ConfirmRestore) { throw "Database switch requires -ConfirmRestore." }
} elseif ($Action -eq "upgrade-image") {
    if ($Snapshot -cnotmatch '^v[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}$') { throw "Expected a stable vX.Y.Z tag." }
} elseif ($Snapshot) {
    throw "Snapshot IDs apply only to restore or rollback."
}
if ($DryRun) {
    switch ($Action) {
        "diagnose" { Write-Host "DRY RUN: validate Compose and inspect service and database health." }
        "backup" { Write-Host "DRY RUN: take an online database snapshot." }
        "upgrade" { Write-Host "DRY RUN: pin images, stop services, back up, build local source and restart." }
        "check-update" { Write-Host "DRY RUN: query GitHub for the latest stable release." }
        "upgrade-image" { Write-Host "DRY RUN: verify and pull stable $Snapshot, pin current images, stop, back up and restart." }
        default { Write-Host "DRY RUN: validate $Snapshot, stage restore, back up current state, switch database, start services ($Action)." }
    }
    return
}

function Invoke-Engine {
    & docker @args
    if ($LASTEXITCODE -ne 0) { throw "Docker operation failed (exit $LASTEXITCODE)." }
}
function Invoke-Compose {
    Invoke-Engine compose --env-file .env -f docker-compose.yml --profile agent @args
}
function Invoke-Db {
    Invoke-Engine exec $pg @args
}
function Get-Digest([string]$File) {
    return (Get-FileHash -LiteralPath $File -Algorithm SHA256).Hash.ToLowerInvariant()
}
function Read-Metadata([string]$Name) {
    $file = Join-Path $src $Name
    $entry = Get-Item -Force -LiteralPath $file
    if ($entry.PSIsContainer -or ($entry.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
        throw "Invalid snapshot entry: $Name"
    }
    return [IO.File]::ReadAllText($file).Trim()
}
function Write-Metadata([string]$Name, [string]$Value) {
    [IO.File]::WriteAllText((Join-Path $dest $Name), $Value, [Text.Encoding]::ASCII)
}
function Save-Snapshot {
    New-Item -ItemType Directory -Path $dest | Out-Null
    if ($env:OS -eq "Windows_NT") {
        $acl = [Security.AccessControl.DirectorySecurity]::new()
        $user = [Security.Principal.WindowsIdentity]::GetCurrent().User
        $acl.SetAccessRuleProtection($true, $false)
        $acl.AddAccessRule([Security.AccessControl.FileSystemAccessRule]::new($user,"FullControl","ContainerInherit,ObjectInherit","None","Allow"))
        Set-Acl -LiteralPath $dest -AclObject $acl
    }
    if ($Action -ne "backup") {
        foreach ($service in @("control-plane", "node-agent")) {
            $id = Invoke-Compose ps --all --quiet $service
            if (@($id).Count -ne 1 -or $id -cnotmatch '^[a-f0-9]{12,64}$') { throw "Missing $service container." }
            $image = Invoke-Engine inspect --format '{{.Image}}' $id
            if ($image -cnotmatch '^sha256:[a-f0-9]{64}$') { throw "Unexpected $service image." }
            Invoke-Engine image tag $image "mianyu/rollback-${service}:$($stamp.ToLowerInvariant())"
            Write-Metadata "$service.id" $image
        }
        $script:restartPrevious = $true
        Invoke-Compose stop node-agent control-plane
    }
    Invoke-Db pg_dump -U $dbUser -d $dbName -Fc -f $transfer
    Invoke-Db pg_restore --list $transfer | Out-Null
    $dump = Join-Path $dest "database.dump"
    Invoke-Engine cp "${pg}:$transfer" $dump
    Write-Metadata "environment.sha256" $envHash
    Write-Metadata "database.name" $dbName
    Write-Metadata "database.sha256" (Get-Digest $dump)
    Write-Host "Snapshot: $dest"
}

$pg = $null
$transfer = $null
$restartPrevious = $false
$oldControl = $env:CONTROL_PLANE_IMAGE
$oldAgent = $env:NODE_AGENT_IMAGE
$root = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot "..")).Path
Push-Location $root
try {
    if (-not (Test-Path -LiteralPath .env -PathType Leaf) -or -not (Test-Path -LiteralPath docker-compose.yml -PathType Leaf)) {
        throw "Missing project .env or docker-compose.yml."
    }
    Invoke-Compose config --quiet
    if ($Action -eq "check-update") {
        Invoke-Compose exec -T control-plane /app/control-plane check-update
        return
    }
    if ($Action -eq "upgrade-image") {
        $check = Invoke-Compose exec -T control-plane /app/control-plane check-update
        if ($check -cnotcontains "Update: $Snapshot") { throw "Not the latest newer stable version." }
        $env:CONTROL_PLANE_IMAGE = "ghcr.io/ojoti/mianyudocker/control-plane:$Snapshot"
        $env:NODE_AGENT_IMAGE = "ghcr.io/ojoti/mianyudocker/node-agent:$Snapshot"
        Invoke-Compose pull control-plane node-agent
    }
    $pg = Invoke-Compose ps --quiet postgres
    if (@($pg).Count -ne 1 -or $pg -cnotmatch '^[a-f0-9]{12,64}$') { throw "Exactly one running PostgreSQL container is required." }
    $dbUser = Invoke-Db printenv POSTGRES_USER
    $dbName = Invoke-Db printenv POSTGRES_DB
    if ($dbName -cnotmatch '^[a-z_][a-z0-9_]{0,62}$' -or $dbUser -cnotmatch '^[a-zA-Z_][a-zA-Z_0-9]{0,62}$') {
        throw "Unsupported database or role name."
    }
    if ($dbName -in @("postgres","template0","template1")) { throw "Expected a dedicated application database." }
    Invoke-Db pg_isready -U $dbUser -d $dbName
    if ($Action -eq "diagnose") {
        Invoke-Engine version --format '{{.Server.Version}}'
        Invoke-Engine compose version
        foreach ($service in @("postgres","control-plane","node-agent")) {
            $id = Invoke-Compose ps --all --quiet $service
            Write-Host "${service}: " -NoNewline
            if ($id) {
                Invoke-Engine inspect --format '{{.State.Status}} {{if .State.Health}}{{.State.Health.Status}}{{end}}' $id
            } else { Write-Host "not installed" }
        }
        Invoke-Db psql -X -v ON_ERROR_STOP=1 -U $dbUser -d $dbName -Atc 'SELECT count(*) FROM public.projects'
        return
    }

    $backupParent = if ($env:MIANYU_BACKUP_PARENT) { $env:MIANYU_BACKUP_PARENT } else { $HOME }
    $base = Join-Path $backupParent ".mianyu-backups"
    if (-not (Test-Path -LiteralPath $base)) { New-Item -ItemType Directory -Path $base | Out-Null }
    $folder = Get-Item -Force -LiteralPath $base
    if (-not $folder.PSIsContainer -or ($folder.Attributes -band [IO.FileAttributes]::ReparsePoint)) { throw "Invalid backup directory." }
    $suffix = [Guid]::NewGuid().ToString("N").Substring(0,8)
    $stamp = [DateTime]::UtcNow.ToString("yyyyMMddTHHmmssZ",[Globalization.CultureInfo]::InvariantCulture) + "-$suffix"
    $dest = Join-Path $base $stamp
    $envHash = Get-Digest (Join-Path $root ".env")
    $transfer = "/tmp/mianyu-$stamp.dump"
    $previous = "mianyu_before_$suffix"
    $staging = "mianyu_stage_$suffix"
    if ($Action -eq "backup") { Save-Snapshot; return }
    if ($switchDB) {
        $src = Join-Path $base $Snapshot
        $folder = Get-Item -Force -LiteralPath $src
        if (-not $folder.PSIsContainer -or ($folder.Attributes -band [IO.FileAttributes]::ReparsePoint)) { throw "Invalid snapshot directory." }
        if ((Read-Metadata "database.name") -cne $dbName -or (Read-Metadata "environment.sha256") -cne $envHash) {
            throw "Database or .env differs from snapshot."
        }
        $dump = Join-Path $src "database.dump"
        $file = Get-Item -Force -LiteralPath $dump
        if ($file.PSIsContainer -or ($file.Attributes -band [IO.FileAttributes]::ReparsePoint)) { throw "Invalid snapshot data." }
        if ((Get-Digest $dump) -cne (Read-Metadata "database.sha256")) { throw "Snapshot checksum mismatch." }
        if ($Action -eq "rollback") {
            foreach ($service in @("control-plane","node-agent")) {
                $tag = "mianyu/rollback-${service}:$($Snapshot.ToLowerInvariant())"
                $expected = Read-Metadata "$service.id"
                if ((Invoke-Engine image inspect --format '{{.Id}}' $tag) -cne $expected) { throw "Rollback image differs: $service." }
            }
        }
        Invoke-Engine cp $dump "${pg}:$transfer"
        Invoke-Db createdb -U $dbUser -T template0 $staging
        Invoke-Db pg_restore --exit-on-error --single-transaction --no-owner --no-acl -U $dbUser -d $staging $transfer
        Invoke-Db psql -X -v ON_ERROR_STOP=1 -U $dbUser -d $staging -Atc 'SELECT count(*) FROM public.projects' | Out-Null
        Invoke-Db rm -f $transfer
    }
    Save-Snapshot
    if ($Action -eq "upgrade") {
        Invoke-Compose build control-plane node-agent
    } elseif ($switchDB) {
        # Check blockers before giving up safe automatic recovery of the old containers.
        $preflight = "SELECT NOT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname IN ('$dbName','$staging') AND backend_type = 'client backend')
            AND NOT EXISTS (SELECT 1 FROM pg_prepared_xacts WHERE database IN ('$dbName','$staging'))"
        $clear = Invoke-Db psql -X -v ON_ERROR_STOP=1 -U $dbUser -d postgres -Atc $preflight
        if ($clear -cne 't') { throw "Database switch blocked by an open connection or prepared transaction. No database was renamed." }
        $sql = "BEGIN; ALTER DATABASE $dbName RENAME TO $previous; ALTER DATABASE $staging RENAME TO $dbName; COMMIT;"
        $restartPrevious = $false
        Invoke-Db psql -X -v ON_ERROR_STOP=1 -U $dbUser -d postgres -c $sql
        Write-Host "Previous database retained as $previous"
        $imageId = if ($Action -eq "rollback") { $Snapshot } else { $stamp }
        $env:CONTROL_PLANE_IMAGE = "mianyu/rollback-control-plane:$($imageId.ToLowerInvariant())"
        $env:NODE_AGENT_IMAGE = "mianyu/rollback-node-agent:$($imageId.ToLowerInvariant())"
    }
    $restartPrevious = $false
    Invoke-Compose up -d --no-deps --no-build --pull never --force-recreate --wait --wait-timeout 150 control-plane node-agent
    if ($Action -in @("upgrade", "upgrade-image")) {
        Invoke-Compose exec -T control-plane /app/control-plane check-ready
    }
    Write-Host "$Action completed; recovery snapshot: $stamp"
} finally {
    try {
        if ($transfer) { & docker exec $pg rm -f $transfer | Out-Null }
        if ($restartPrevious) {
            Write-Warning "Database unchanged; starting previous containers."
            Invoke-Compose start control-plane node-agent
        }
    } finally {
        $env:CONTROL_PLANE_IMAGE = $oldControl
        $env:NODE_AGENT_IMAGE = $oldAgent
        Pop-Location
    }
}
