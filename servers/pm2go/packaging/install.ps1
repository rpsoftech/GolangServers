<#
.SYNOPSIS
  pm2go installer for Windows (PowerShell 5.1 or later).

.DESCRIPTION
  Downloads the pm2go release zip, verifies it against the release's SHA256SUMS
  and installs pm2go.exe to C:\Program Files\pm2go, then adds that directory to
  the machine PATH. Optionally registers the Windows service ("pm2go startup")
  and links the host to a hub. Run it in an elevated PowerShell. Running it
  again is safe: the same version is left alone, a new version replaces the old
  one (the service is stopped for the swap and started again).

  The checksum file and the zip come from the same release: the check protects
  against a damaged or half-served download, not against a compromised release.

.PARAMETER Version
  pm2go-v1.2.3, v1.2.3 or 1.2.3. Default: the newest pm2go-v* release.

.PARAMETER Dir
  Install directory. Default: $env:ProgramFiles\pm2go.

.PARAMETER BaseUrl
  Directory (URL or local path) that holds SHA256SUMS and the zip. Default: the
  GitHub release of -Version.

.PARAMETER Startup
  Run "pm2go startup" afterwards: registers and starts the Windows service.

.PARAMETER Hub
  With -Key (and optional -Name): register the service and link this host to the
  hub, as the add-server dialog of the dashboard does. Implies the service.

.PARAMETER WhatIf
  Download and verify, then show what would change without changing anything.

.EXAMPLE
  .\install.ps1 -Startup

.EXAMPLE
  .\install.ps1 -Hub https://hub.example.com -Key <key> -Name build-01
#>
[CmdletBinding(SupportsShouldProcess = $true)]
param(
    [string]$Version = $env:PM2GO_VERSION,
    [string]$Dir = $env:PM2GO_DIR,
    [string]$BaseUrl = $env:PM2GO_BASE_URL,
    [switch]$Startup,
    [string]$Hub,
    [string]$Key,
    [string]$Name
)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

# Test and mirror hooks (environment): PM2GO_REPO, PM2GO_API_URL (a GitHub API
# base URL or a local directory with releases.json), PM2GO_SERVICE_NAME,
# PM2GO_PS_PATH_FILE (store the machine PATH in this file instead of the
# registry), PM2GO_PS_SKIP_ADMIN_CHECK, PM2GO_PS_SKIP_SERVICE, PM2GO_PS_ARCH.

function Fail([string]$Message) { throw "install.ps1: $Message" }

# Step prints what -WhatIf would do and says whether to really do it.
function Step([bool]$DryRun, [string]$What) {
    if ($DryRun) { Write-Host "What if: $What"; return $false }
    return $true
}

function Test-Admin {
    $id = [Security.Principal.WindowsIdentity]::GetCurrent()
    return ([Security.Principal.WindowsPrincipal]$id).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

function Get-Arch {
    if ($env:PM2GO_PS_ARCH) { return $env:PM2GO_PS_ARCH }
    $a = $env:PROCESSOR_ARCHITEW6432
    if (-not $a) { $a = $env:PROCESSOR_ARCHITECTURE }
    return $a
}

function Test-LocalSource([string]$Source) {
    return ($Source -match '^file:' -or $Source -match '^[A-Za-z]:[\\/]' -or $Source.StartsWith('\\') -or $Source.StartsWith('/'))
}

function ConvertTo-LocalPath([string]$Source) {
    if ($Source -match '^file:') { return ([Uri]$Source).LocalPath }
    return $Source
}

# Fetch downloads Source (URL or local path) to Dest.
function Fetch([string]$Source, [string]$Dest) {
    $WhatIfPreference = $false # downloading to a temp file is not a change of the machine
    try {
        if (Test-LocalSource $Source) {
            Copy-Item -LiteralPath (ConvertTo-LocalPath $Source) -Destination $Dest -Force -WhatIf:$false
        } else {
            Invoke-WebRequest -UseBasicParsing -Uri $Source -OutFile $Dest
        }
    } catch {
        Fail "download failed: $Source ($($_.Exception.Message))"
    }
}

function Join-Source([string]$Base, [string]$Leaf) {
    if (Test-LocalSource $Base) { return (Join-Path (ConvertTo-LocalPath $Base) $Leaf) }
    return ($Base.TrimEnd('/') + '/' + $Leaf)
}

# Resolve-Tag turns 1.2.3, v1.2.3 and pm2go-v1.2.3 into pm2go-v1.2.3.
function Resolve-Tag([string]$V) {
    if ($V -match '^pm2go-v\d') { return $V }
    if ($V -match '^v\d') { return "pm2go-$V" }
    if ($V -match '^\d') { return "pm2go-v$V" }
    Fail "version '$V' is not like pm2go-v1.2.3"
}

# Get-LatestTag walks the release list, newest first, until it finds a pm2go-v*
# tag: the repository shares its releases with other components.
function Get-LatestTag([string]$Repo) {
    $api = $env:PM2GO_API_URL
    if (-not $api) { $api = 'https://api.github.com' }
    $maxPages = 10
    for ($page = 1; $page -le $maxPages; $page++) {
        $tmp = [IO.Path]::GetTempFileName()
        try {
            if (Test-LocalSource $api) {
                $leaf = 'releases.json'
                if ($page -gt 1) { $leaf = "releases-p$page.json" }
                $file = Join-Path (ConvertTo-LocalPath $api) $leaf
                if (-not (Test-Path -LiteralPath $file)) { break }
                Copy-Item -LiteralPath $file -Destination $tmp -Force -WhatIf:$false
            } else {
                Fetch "$api/repos/$Repo/releases?per_page=100&page=$page" $tmp
            }
            $text = Get-Content -LiteralPath $tmp -Raw
            if ($text -notmatch '"tag_name"') { break }
            $releases = $text | ConvertFrom-Json
        } finally {
            Remove-Item -LiteralPath $tmp -Force -ErrorAction SilentlyContinue -WhatIf:$false
        }
        foreach ($r in @($releases)) {
            if ($r.tag_name -like 'pm2go-v*') { return $r.tag_name }
        }
    }
    Fail "no pm2go-v* release found in the newest $maxPages page(s) of releases of $Repo (pass -Version)"
}

# Read-Checksums parses SHA256SUMS ("<hash>  <file>" or "<hash> *<file>") into a hashtable.
function Read-Checksums([string]$Path) {
    $map = @{}
    foreach ($line in Get-Content -LiteralPath $Path) {
        $m = [regex]::Match($line, '^\s*([0-9A-Fa-f]{64})\s+\*?(\S.*?)\s*$')
        if ($m.Success) { $map[$m.Groups[2].Value] = $m.Groups[1].Value.ToLowerInvariant() }
    }
    return $map
}

# Select-Asset returns the zip name: the exact name for a known version, else
# the only windows-amd64 zip listed in SHA256SUMS.
function Select-Asset($Sums, [string]$Tag) {
    if ($Tag) {
        $name = 'pm2go-' + $Tag.Substring('pm2go-v'.Length) + '-windows-amd64.zip'
        if (-not $Sums.ContainsKey($name)) { Fail "SHA256SUMS has no entry for $name" }
        return $name
    }
    $found = @($Sums.Keys | Where-Object { $_ -match '^pm2go-.+-windows-amd64\.zip$' })
    if ($found.Count -eq 0) { Fail 'SHA256SUMS lists no pm2go-<version>-windows-amd64.zip' }
    if ($found.Count -gt 1) { Fail "SHA256SUMS lists several windows zips ($($found -join ', ')): pass -Version" }
    return $found[0]
}

function Get-Sha256([string]$Path) { return (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash.ToLowerInvariant() }

# ---- machine PATH ----

$script:EnvKeyPath = 'SYSTEM\CurrentControlSet\Control\Session Manager\Environment'

function Get-MachinePath {
    if ($env:PM2GO_PS_PATH_FILE) {
        if (Test-Path -LiteralPath $env:PM2GO_PS_PATH_FILE) {
            $c = Get-Content -LiteralPath $env:PM2GO_PS_PATH_FILE -Raw
            if ($null -eq $c) { return '' } # an empty file gives no output in 5.1
            return ([string]$c).TrimEnd("`r", "`n")
        }
        return ''
    }
    $k = [Microsoft.Win32.Registry]::LocalMachine.OpenSubKey($script:EnvKeyPath)
    try { return [string]$k.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames) } finally { $k.Close() }
}

function Set-MachinePath([string]$Value) {
    if ($env:PM2GO_PS_PATH_FILE) { Set-Content -LiteralPath $env:PM2GO_PS_PATH_FILE -Value $Value -NoNewline; return }
    # Write the registry value directly: [Environment]::SetEnvironmentVariable would
    # expand %SystemRoot% and friends and turn the value into a plain string.
    $k = [Microsoft.Win32.Registry]::LocalMachine.OpenSubKey($script:EnvKeyPath, $true)
    try { $k.SetValue('Path', $Value, [Microsoft.Win32.RegistryValueKind]::ExpandString) } finally { $k.Close() }
    # Setting and clearing a machine variable broadcasts WM_SETTINGCHANGE, so new shells see the change.
    [Environment]::SetEnvironmentVariable('PM2GO_PATH_REFRESH', '1', 'Machine')
    [Environment]::SetEnvironmentVariable('PM2GO_PATH_REFRESH', $null, 'Machine')
}

function Test-PathEntry([string]$PathValue, [string]$Entry) {
    $want = $Entry.TrimEnd('\', '/')
    foreach ($e in $PathValue.Split(';')) {
        if ($e.Trim().TrimEnd('\', '/') -ieq $want) { return $true }
    }
    return $false
}

function Add-ToMachinePath([string]$Entry) {
    $cur = Get-MachinePath
    if (Test-PathEntry $cur $Entry) { return $false }
    $new = $Entry
    if ($cur) { $new = $cur.TrimEnd(';') + ';' + $Entry }
    Set-MachinePath $new
    return $true
}

# ---- service ----

function Get-Pm2goService {
    if ($env:PM2GO_PS_SKIP_SERVICE) { return $null }
    $n = 'pm2go'
    if ($env:PM2GO_SERVICE_NAME) { $n = $env:PM2GO_SERVICE_NAME }
    return Get-Service -Name $n -ErrorAction SilentlyContinue
}

function Wait-ServiceState($Service, [string]$State) {
    try { $Service.WaitForStatus($State, [TimeSpan]::FromSeconds(60)) } catch { Fail "service $($Service.Name) did not reach $State within 60 s" }
}

# ---- main ----

function Install-Pm2go {
    [CmdletBinding(SupportsShouldProcess = $true)]
    param()
    if ([Environment]::OSVersion.Platform -ne 'Win32NT') { Fail 'this installer is for Windows' }
    if ($Hub -or $Key) {
        if (-not $Hub -or -not $Key) { Fail '-Hub and -Key go together' }
        if ($Hub -notmatch '^https?://') { Fail '-Hub must be an http:// or https:// address' }
    }
    if ($Name -and -not $Hub) { Fail '-Name needs -Hub and -Key' }
    $arch = Get-Arch
    if ($arch -ne 'AMD64') { Fail "unsupported CPU: $arch (only windows/amd64 is released)" }
    $wantService = $Startup -or [bool]$Hub
    # -WhatIf is handled here, not by the common preference: with it set, the
    # cmdlets used for the temp download and the unpacking would not run either.
    $dry = [bool]$WhatIfPreference
    $WhatIfPreference = $false
    if (-not $dry -and -not $env:PM2GO_PS_SKIP_ADMIN_CHECK -and -not (Test-Admin)) {
        Fail 'run this in an elevated PowerShell ("Run as administrator"): it writes to Program Files and the machine PATH'
    }
    if (-not $Dir) { $Dir = Join-Path $env:ProgramFiles 'pm2go' }
    $repo = $env:PM2GO_REPO
    if (-not $repo) { $repo = 'rpsoftech/GolangServers' }

    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

    $tag = ''
    if ($Version) { $tag = Resolve-Tag $Version }
    if (-not $BaseUrl) {
        if (-not $tag) { $tag = Get-LatestTag $repo }
        $BaseUrl = "https://github.com/$repo/releases/download/$tag"
    }

    $tmp = Join-Path ([IO.Path]::GetTempPath()) ('pm2go-install-' + [Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $tmp -WhatIf:$false | Out-Null
    try {
        Write-Host "installing pm2go from $BaseUrl"
        $sumsFile = Join-Path $tmp 'SHA256SUMS'
        Fetch (Join-Source $BaseUrl 'SHA256SUMS') $sumsFile
        $sums = Read-Checksums $sumsFile
        $asset = Select-Asset $sums $tag
        $zip = Join-Path $tmp $asset
        Fetch (Join-Source $BaseUrl $asset) $zip
        $got = Get-Sha256 $zip
        if ($got -ne $sums[$asset]) { Fail "checksum mismatch for ${asset}: expected $($sums[$asset]), got $got; nothing installed" }
        Write-Host "checksum ok ($got)"

        $unpacked = Join-Path $tmp 'unpacked'
        Expand-Archive -LiteralPath $zip -DestinationPath $unpacked -Force -WhatIf:$false
        $newExe = Join-Path $unpacked 'pm2go.exe'
        if (-not (Test-Path -LiteralPath $newExe)) { Fail "$asset does not contain pm2go.exe; nothing installed" }
        $newHash = Get-Sha256 $newExe

        $target = Join-Path $Dir 'pm2go.exe'
        $same = (Test-Path -LiteralPath $target) -and ((Get-Sha256 $target) -eq $newHash)
        $svc = Get-Pm2goService

        if ($same) {
            Write-Host "pm2go.exe in $Dir is already this version, nothing to copy"
        } elseif (Step $dry "install $target") {
            $restart = $false
            if ($svc -and $svc.Status -ne 'Stopped') {
                Write-Host "stopping service $($svc.Name) for the update"
                Stop-Service -Name $svc.Name
                Wait-ServiceState $svc 'Stopped'
                $restart = $true
            }
            New-Item -ItemType Directory -Path $Dir -Force | Out-Null
            $staged = Join-Path $Dir 'pm2go.exe.new'
            Copy-Item -LiteralPath $newExe -Destination $staged -Force
            $old = Join-Path $Dir 'pm2go.exe.old'
            if (Test-Path -LiteralPath $target) {
                # A running exe can be renamed but not overwritten.
                Remove-Item -LiteralPath $old -Force -ErrorAction SilentlyContinue
                Move-Item -LiteralPath $target -Destination $old -Force
            }
            Move-Item -LiteralPath $staged -Destination $target -Force
            Remove-Item -LiteralPath $old -Force -ErrorAction SilentlyContinue
            Write-Host "installed $target"
            if ($restart -and -not $wantService) {
                Write-Host "starting service $($svc.Name)"
                Start-Service -Name $svc.Name
            }
        }

        if (Step $dry "add $Dir to the machine PATH") {
            if (Add-ToMachinePath $Dir) { Write-Host "added $Dir to the machine PATH (open a new shell to use it)" }
            else { Write-Host "$Dir is already on the machine PATH" }
            if (-not (Test-PathEntry $env:Path $Dir)) { $env:Path = $env:Path.TrimEnd(';') + ';' + $Dir }
        }

        if (-not $dry -and (Test-Path -LiteralPath $target)) {
            try { & $target version } catch { Write-Warning "$target did not report a version: $($_.Exception.Message)" }
        }

        if ($wantService -and (Step $dry 'run "pm2go startup" (register and start the Windows service)')) {
            & $target startup
            if ($LASTEXITCODE -ne 0) { Fail "pm2go startup failed (exit code $LASTEXITCODE)" }
        }
        if ($Hub -and (Step $dry "link this host to the hub $Hub")) {
            $linkArgs = @('link', '--hub', $Hub, '--key-stdin')
            if ($Name) { $linkArgs += @('--name', $Name) }
            $linked = $false
            for ($i = 0; $i -lt 20 -and -not $linked; $i++) {
                # The key goes to link on standard input, never on its command line.
                $Key | & $target @linkArgs
                if ($LASTEXITCODE -eq 0) { $linked = $true } else { Start-Sleep -Seconds 1 }
            }
            if (-not $linked) { Fail 'pm2go link failed; pm2go is installed, run pm2go link yourself' }
        }
    } finally {
        Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue -WhatIf:$false
    }
}

# Dot-sourcing the file (the tests do) only defines the functions.
if ($MyInvocation.InvocationName -ne '.') { Install-Pm2go }
