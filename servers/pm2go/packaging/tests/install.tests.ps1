<#
  Tests for packaging/install.ps1 with fake downloads: a local directory with a
  SHA256SUMS file and a zip stands in for the GitHub release, the machine PATH is
  a file, and no service is touched. Plain PowerShell, no Pester. Run it with
  Windows PowerShell 5.1 and with pwsh on Windows:

    powershell -NoProfile -ExecutionPolicy Bypass -File servers\pm2go\packaging\tests\install.tests.ps1
    pwsh -NoProfile -File servers/pm2go/packaging/tests/install.tests.ps1

  Exit code 0 = every test passed.
#>
$ErrorActionPreference = 'Stop'
$here = Split-Path -Parent $MyInvocation.MyCommand.Path
$script:Installer = Join-Path (Split-Path -Parent $here) 'install.ps1'
$script:PsExe = (Get-Process -Id $PID).Path
$script:Root = Join-Path ([IO.Path]::GetTempPath()) ('pm2go-ps-tests-' + [Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $script:Root | Out-Null
$script:Passed = 0
$script:Failed = @()

function Assert([bool]$Cond, [string]$Message) { if (-not $Cond) { throw "assertion failed: $Message" } }
function Assert-Match([string]$Text, [string]$Pattern, [string]$What) { Assert ($Text -match $Pattern) "${What}: expected /$Pattern/ in:`n$Text" }
function Assert-NoMatch([string]$Text, [string]$Pattern, [string]$What) { Assert ($Text -notmatch $Pattern) "${What}: did not expect /$Pattern/ in:`n$Text" }

# New-Release builds a fake release directory: a zip with a real exe (a copy of
# whoami.exe, which exits 0 for any arguments) and a SHA256SUMS file.
function New-Release([string]$Name, [string]$Version = '1.2.3', [string]$Marker = 'a') {
    $dir = Join-Path $script:Root $Name
    $stage = Join-Path $dir 'stage'
    New-Item -ItemType Directory -Path $stage -Force | Out-Null
    Copy-Item (Join-Path $env:SystemRoot 'System32\whoami.exe') (Join-Path $stage 'pm2go.exe')
    Set-Content -LiteralPath (Join-Path $stage 'README.txt') -Value "release $Version $Marker"
    # Make every release's exe differ, so "same version" and "new version" are distinguishable.
    [IO.File]::AppendAllText((Join-Path $stage 'pm2go.exe'), $Marker)
    $zipName = "pm2go-$Version-windows-amd64.zip"
    $zip = Join-Path $dir $zipName
    Compress-Archive -Path (Join-Path $stage '*') -DestinationPath $zip -Force
    Remove-Item -LiteralPath $stage -Recurse -Force
    $hash = (Get-FileHash -LiteralPath $zip -Algorithm SHA256).Hash.ToLowerInvariant()
    Set-Content -LiteralPath (Join-Path $dir 'SHA256SUMS') -Value @("$hash  pm2go-linux-amd64", "$hash  $zipName") -Encoding ASCII
    return $dir
}

# Invoke-Installer runs install.ps1 in a child shell and returns exit code and output.
function Invoke-Installer([string[]]$Arguments, [hashtable]$Env = @{}) {
    $saved = @{}
    $defaults = @{ PM2GO_PS_SKIP_ADMIN_CHECK = '1'; PM2GO_PS_SKIP_SERVICE = '1'; PM2GO_PS_PATH_FILE = (Join-Path $script:Root 'machine-path.txt') }
    foreach ($kv in $defaults.GetEnumerator()) { if (-not $Env.ContainsKey($kv.Key)) { $Env[$kv.Key] = $kv.Value } }
    foreach ($k in $Env.Keys) { $saved[$k] = [Environment]::GetEnvironmentVariable($k); [Environment]::SetEnvironmentVariable($k, $Env[$k]) }
    $oldEap = $ErrorActionPreference
    $ErrorActionPreference = 'Continue' # 5.1 turns native stderr under 2>&1 into terminating errors otherwise
    try {
        $out = & $script:PsExe -NoProfile -NonInteractive -ExecutionPolicy Bypass -File $script:Installer @Arguments 2>&1 | Out-String
        return @{ Code = $LASTEXITCODE; Out = $out }
    } finally {
        $ErrorActionPreference = $oldEap
        foreach ($k in $saved.Keys) { [Environment]::SetEnvironmentVariable($k, $saved[$k]) }
    }
}

function Reset-PathFile([string]$Content = 'C:\Windows;%SystemRoot%\System32') {
    Set-Content -LiteralPath (Join-Path $script:Root 'machine-path.txt') -Value $Content -NoNewline
}
function Get-PathFile { return (Get-Content -LiteralPath (Join-Path $script:Root 'machine-path.txt') -Raw) }

function Test-Case([string]$Name, [scriptblock]$Body) {
    Reset-PathFile
    try { & $Body; $script:Passed++; Write-Host "ok   $Name" }
    catch { $script:Failed += $Name; Write-Host "FAIL $Name`n     $($_.Exception.Message)`n     at: $($_.InvocationInfo.PositionMessage)`n     $($_.ScriptStackTrace)" }
}

# ---------------------------------------------------------------------------

Test-Case 'installs, verifies the checksum and adds the directory to PATH' {
    $rel = New-Release 'rel1'
    $dir = Join-Path $script:Root 'inst1\Program Files test\pm2go'
    $r = Invoke-Installer @('-BaseUrl', $rel, '-Dir', $dir)
    Assert ($r.Code -eq 0) "exit code $($r.Code):`n$($r.Out)"
    Assert-Match $r.Out 'checksum ok' 'checksum line'
    Assert (Test-Path -LiteralPath (Join-Path $dir 'pm2go.exe')) 'pm2go.exe installed (path with spaces)'
    Assert (-not (Test-Path -LiteralPath (Join-Path $dir 'pm2go.exe.new'))) 'no staging file left'
    $p = Get-PathFile
    Assert ($p.Contains($dir)) "PATH has the directory: $p"
    Assert ($p.StartsWith('C:\Windows;%SystemRoot%\System32;')) "existing PATH entries stay unexpanded and in order: $p"
}

Test-Case 'a checksum mismatch is refused and nothing is installed' {
    $rel = New-Release 'rel2'
    Add-Content -LiteralPath (Join-Path $rel 'pm2go-1.2.3-windows-amd64.zip') -Value 'tampered'
    $dir = Join-Path $script:Root 'inst2\pm2go'
    $r = Invoke-Installer @('-BaseUrl', $rel, '-Dir', $dir)
    Assert ($r.Code -ne 0) 'must fail'
    Assert-Match $r.Out 'checksum mismatch' 'message'
    Assert (-not (Test-Path -LiteralPath $dir)) 'the target directory was not created'
    Assert ((Get-PathFile) -eq 'C:\Windows;%SystemRoot%\System32') 'PATH untouched'
}

Test-Case 'a mismatch leaves an existing install alone' {
    $good = New-Release 'rel3a' '1.2.3' 'a'
    $dir = Join-Path $script:Root 'inst3\pm2go'
    $r = Invoke-Installer @('-BaseUrl', $good, '-Dir', $dir)
    Assert ($r.Code -eq 0) $r.Out
    $before = (Get-FileHash -LiteralPath (Join-Path $dir 'pm2go.exe')).Hash
    $bad = New-Release 'rel3b' '1.2.4' 'b'
    Add-Content -LiteralPath (Join-Path $bad 'pm2go-1.2.4-windows-amd64.zip') -Value 'x'
    $r = Invoke-Installer @('-BaseUrl', $bad, '-Dir', $dir)
    Assert ($r.Code -ne 0) 'must fail'
    Assert ((Get-FileHash -LiteralPath (Join-Path $dir 'pm2go.exe')).Hash -eq $before) 'the installed exe is unchanged'
}

Test-Case 'a missing SHA256SUMS entry is refused' {
    $rel = New-Release 'rel4'
    Set-Content -LiteralPath (Join-Path $rel 'SHA256SUMS') -Value ('0' * 64 + '  something-else.zip') -Encoding ASCII
    $r = Invoke-Installer @('-BaseUrl', $rel, '-Dir', (Join-Path $script:Root 'inst4\pm2go'))
    Assert ($r.Code -ne 0) 'must fail'
    Assert-Match $r.Out 'no windows zip|lists no|no entry' 'message'
}

Test-Case 'running it twice is idempotent' {
    $rel = New-Release 'rel5'
    $dir = Join-Path $script:Root 'inst5\pm2go'
    $null = Invoke-Installer @('-BaseUrl', $rel, '-Dir', $dir)
    $h1 = (Get-FileHash -LiteralPath (Join-Path $dir 'pm2go.exe')).Hash
    $path1 = Get-PathFile
    $r = Invoke-Installer @('-BaseUrl', $rel, '-Dir', $dir)
    Assert ($r.Code -eq 0) $r.Out
    Assert-Match $r.Out 'already this version' 'same version noticed'
    Assert-Match $r.Out 'already on the machine PATH' 'PATH noticed'
    Assert ((Get-FileHash -LiteralPath (Join-Path $dir 'pm2go.exe')).Hash -eq $h1) 'exe unchanged'
    Assert ((Get-PathFile) -eq $path1) 'PATH has the directory once'
}

Test-Case 'a new version replaces the old one' {
    $dir = Join-Path $script:Root 'inst6\pm2go'
    $null = Invoke-Installer @('-BaseUrl', (New-Release 'rel6a' '1.0.0' 'a'), '-Dir', $dir)
    $h1 = (Get-FileHash -LiteralPath (Join-Path $dir 'pm2go.exe')).Hash
    $r = Invoke-Installer @('-BaseUrl', (New-Release 'rel6b' '1.1.0' 'b'), '-Dir', $dir)
    Assert ($r.Code -eq 0) $r.Out
    Assert ((Get-FileHash -LiteralPath (Join-Path $dir 'pm2go.exe')).Hash -ne $h1) 'exe replaced'
    Assert (-not (Test-Path -LiteralPath (Join-Path $dir 'pm2go.exe.old'))) 'no .old file left'
}

Test-Case '-WhatIf changes nothing' {
    $rel = New-Release 'rel7'
    $dir = Join-Path $script:Root 'inst7\pm2go'
    $r = Invoke-Installer @('-BaseUrl', $rel, '-Dir', $dir, '-WhatIf')
    Assert ($r.Code -eq 0) $r.Out
    Assert-Match $r.Out 'checksum ok' 'still verifies'
    Assert-Match $r.Out 'What if' 'says what it would do'
    Assert (-not (Test-Path -LiteralPath $dir)) 'nothing installed'
    Assert ((Get-PathFile) -eq 'C:\Windows;%SystemRoot%\System32') 'PATH untouched'
}

Test-Case '-Version is normalized and a wrong version is refused' {
    $rel = New-Release 'rel8' '1.2.3'
    foreach ($v in @('1.2.3', 'v1.2.3', 'pm2go-v1.2.3')) {
        $r = Invoke-Installer @('-BaseUrl', $rel, '-Version', $v, '-Dir', (Join-Path $script:Root "inst8-$v\pm2go"))
        Assert ($r.Code -eq 0) "$v : $($r.Out)"
    }
    $r = Invoke-Installer @('-BaseUrl', $rel, '-Version', '9.9.9', '-Dir', (Join-Path $script:Root 'inst8x\pm2go'))
    Assert ($r.Code -ne 0) 'a version that is not in SHA256SUMS must fail'
    Assert-Match $r.Out 'pm2go-9.9.9-windows-amd64.zip' 'names the missing file'
    $r = Invoke-Installer @('-BaseUrl', $rel, '-Version', 'banana')
    Assert ($r.Code -ne 0) 'a bad version must fail'
}

Test-Case 'the newest pm2go release is found across pages' {
    $api = Join-Path $script:Root 'api'
    New-Item -ItemType Directory -Path $api -Force | Out-Null
    Set-Content -LiteralPath (Join-Path $api 'releases.json') -Value '[{"tag_name":"other-v3.0.0"},{"tag_name":"builder-v1"}]'
    Set-Content -LiteralPath (Join-Path $api 'releases-p2.json') -Value '[{"tag_name":"pm2go-v1.4.0"},{"tag_name":"pm2go-v1.3.0"}]'
    # Without -BaseUrl the tag decides the download URL: only the lookup is checked here (-WhatIf, an unreachable host fails after the lookup).
    $r = Invoke-Installer @('-WhatIf', '-Dir', (Join-Path $script:Root 'inst9b\pm2go')) @{ PM2GO_API_URL = $api; PM2GO_REPO = 'nobody/nothing-invalid' }
    Assert-Match $r.Out 'releases/download/pm2go-v1.4.0|pm2go-v1.4.0' 'picked the newest pm2go-v* tag'
}

Test-Case 'no pm2go release in the list is an error' {
    $api = Join-Path $script:Root 'api2'
    New-Item -ItemType Directory -Path $api -Force | Out-Null
    Set-Content -LiteralPath (Join-Path $api 'releases.json') -Value '[{"tag_name":"other-v3.0.0"}]'
    $r = Invoke-Installer @('-WhatIf') @{ PM2GO_API_URL = $api }
    Assert ($r.Code -ne 0) 'must fail'
    Assert-Match $r.Out 'no pm2go-v\* release found' 'message'
}

Test-Case 'argument checks' {
    $r = Invoke-Installer @('-Hub', 'https://hub.example.com')
    Assert ($r.Code -ne 0 -and $r.Out -match '-Hub and -Key go together') 'hub without key'
    $r = Invoke-Installer @('-Hub', 'ftp://x', '-Key', 'k')
    Assert ($r.Code -ne 0 -and $r.Out -match 'http://') 'hub scheme'
    $r = Invoke-Installer @('-Name', 'x')
    Assert ($r.Code -ne 0 -and $r.Out -match '-Name needs') 'name without hub'
    $r = Invoke-Installer @('-BaseUrl', (New-Release 'rel11')) @{ PM2GO_PS_ARCH = 'ARM64' }
    Assert ($r.Code -ne 0 -and $r.Out -match 'unsupported CPU') 'arm64 refused'
}

Test-Case 'it refuses to run without administrator rights' {
    if (([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { return }
    $r = Invoke-Installer @('-BaseUrl', (New-Release 'rel12'), '-Dir', (Join-Path $script:Root 'inst12\pm2go')) @{ PM2GO_PS_SKIP_ADMIN_CHECK = '' }
    Assert ($r.Code -ne 0 -and $r.Out -match 'elevated') 'must ask for an elevated shell'
}

Test-Case 'PATH helpers: no duplicates, order and unexpanded entries kept' {
    . $script:Installer
    $env:PM2GO_PS_PATH_FILE = Join-Path $script:Root 'machine-path.txt'
    try {
        Reset-PathFile 'C:\A;%SystemRoot%\System32;C:\Program Files\pm2go\'
        Assert (-not (Add-ToMachinePath 'C:\PROGRAM FILES\PM2GO')) 'case and trailing backslash do not make a new entry'
        Assert ((Get-PathFile) -eq 'C:\A;%SystemRoot%\System32;C:\Program Files\pm2go\') 'unchanged'
        Assert (Add-ToMachinePath 'D:\tools\pm2go') 'new entry added'
        Assert ((Get-PathFile) -eq 'C:\A;%SystemRoot%\System32;C:\Program Files\pm2go\;D:\tools\pm2go') 'appended once'
        Reset-PathFile ''
        Assert (Add-ToMachinePath 'D:\x') 'empty PATH'
        Assert ((Get-PathFile) -eq 'D:\x') 'no leading separator'
    } finally { Remove-Item Env:PM2GO_PS_PATH_FILE -ErrorAction SilentlyContinue }
}

Test-Case 'checksum parsing accepts sha256sum output with a star' {
    . $script:Installer
    $f = Join-Path $script:Root 'sums.txt'
    $h = 'ab' * 32
    Set-Content -LiteralPath $f -Value @("$h  a.zip", "$($h.ToUpper()) *b.zip", 'garbage line') -Encoding ASCII
    $m = Read-Checksums $f
    Assert ($m['a.zip'] -eq $h -and $m['b.zip'] -eq $h -and $m.Count -eq 2) "parsed $($m.Count) entries"
}

# ---------------------------------------------------------------------------

Remove-Item -LiteralPath $script:Root -Recurse -Force -ErrorAction SilentlyContinue
Write-Host ''
Write-Host "$($script:Passed) passed, $($script:Failed.Count) failed ($($script:PsExe))"
if ($script:Failed.Count -gt 0) { Write-Host ('failed: ' + ($script:Failed -join ', ')); exit 1 }
exit 0
