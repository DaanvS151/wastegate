# Builds Wastegate into dist\:
#   Wastegate.exe        the portable app: double-click to run, no console, no install
#   wastegate-cli.exe    the same program as a console app, for scripts ("report" mode)
#   -All                 also macOS (Apple silicon and Intel) and Linux builds, not released yet
# Needs Go. The icon and version info need rc.exe (Windows SDK) and cvtres.exe
# (MSVC build tools); without them the exe is built without an icon.
param([string]$Version = "0.6.0", [switch]$All)
$ErrorActionPreference = "Stop"
Set-Location $PSScriptRoot

# cvtres.exe marks two symbols (@comp.id, @feat.00) as absolute, which Go's
# linker rejects; pointing them at the resource section makes the .syso linkable.
function Repair-Syso([string]$Path) {
    $b = [IO.File]::ReadAllBytes($Path)
    $sections = [BitConverter]::ToUInt16($b, 2)
    $symbols = [BitConverter]::ToUInt32($b, 8)
    $count = [BitConverter]::ToUInt32($b, 12)
    $rsrc = 0
    for ($s = 0; $s -lt $sections; $s++) {
        if ([Text.Encoding]::ASCII.GetString($b, 20 + 40 * $s, 8).TrimEnd([char]0) -eq '.rsrc$01') { $rsrc = $s + 1 }
    }
    for ($i = 0; $i -lt $count; $i += 1 + $b[$symbols + 18 * $i + 17]) {
        $off = $symbols + 18 * $i
        if ([BitConverter]::ToInt16($b, $off + 12) -lt 0) {
            [BitConverter]::GetBytes([uint32]0).CopyTo($b, $off + 8)
            [BitConverter]::GetBytes([int16]$rsrc).CopyTo($b, $off + 12)
        }
    }
    [IO.File]::WriteAllBytes($Path, $b)
}

$rc = Get-ChildItem "${env:ProgramFiles(x86)}\Windows Kits\10\bin\*\x64\rc.exe" -ErrorAction SilentlyContinue | Sort-Object FullName | Select-Object -Last 1
# Visual Studio 2022 and later install under Program Files, Build Tools often under Program Files (x86).
$cvtres = foreach ($root in $env:ProgramFiles, ${env:ProgramFiles(x86)}) {
    Get-ChildItem "$root\Microsoft Visual Studio\*\*\VC\Tools\MSVC\*\bin\Hostx64\x64\cvtres.exe" -ErrorAction SilentlyContinue
}
$cvtres = $cvtres | Sort-Object FullName | Select-Object -Last 1
if ($rc -and $cvtres) {
    $parts = @($Version.Split('.') | ForEach-Object { [int]($_ -replace '\D', '') }) + @(0, 0, 0, 0)
    $commas = ($parts[0..3]) -join ','
    $text = (Get-Content winres\wastegate.rc.in -Raw).Replace('@VERSION_COMMAS@', $commas).Replace('@VERSION@', $Version)
    [IO.File]::WriteAllText("$PSScriptRoot\winres\wastegate.rc", $text, [Text.Encoding]::ASCII)
    & $rc.FullName /nologo /fo winres\wastegate.res winres\wastegate.rc
    if ($LASTEXITCODE) { throw "rc.exe failed" }
    & $cvtres.FullName /nologo /machine:x64 /out:rsrc_windows_amd64.syso winres\wastegate.res | Out-Null
    if ($LASTEXITCODE) { throw "cvtres.exe failed" }
    Repair-Syso "$PSScriptRoot\rsrc_windows_amd64.syso"
    Remove-Item winres\wastegate.rc, winres\wastegate.res
} elseif (Test-Path rsrc_windows_amd64.syso) {
    Write-Warning "rc.exe or cvtres.exe not found: using the committed rsrc_windows_amd64.syso, so the exe's file properties keep its version"
} else {
    Write-Warning "rc.exe or cvtres.exe not found: building without an icon"
}

New-Item -ItemType Directory -Force dist | Out-Null
$env:CGO_ENABLED = "0"
$ld = "-s -w -X main.version=$Version"
$built = [Collections.Generic.List[string]]::new() # what this run made, for SHA256SUMS
function Build($os, $arch, $out, $extra = "") {
    $env:GOOS = $os; $env:GOARCH = $arch
    go build -trimpath -ldflags "$ld $extra" -o "dist\$out" .
    if ($LASTEXITCODE) { throw "go build $os/$arch failed" }
    $built.Add($out)
    "{0,-34} {1,6:N1} MB" -f $out, ((Get-Item "dist\$out").Length / 1MB)
}
try {
    Build windows amd64 Wastegate.exe "-H=windowsgui"
    Build windows amd64 wastegate-cli.exe
    if ($All) {
        Build darwin arm64 wastegate-macos-arm64
        Build darwin amd64 wastegate-macos-x64
        Build linux amd64 wastegate-linux-x64
    }
} finally {
    Remove-Item env:GOOS, env:GOARCH, env:CGO_ENABLED -ErrorAction SilentlyContinue
}
Compress-Archive -Force dist\Wastegate.exe "dist\Wastegate-$Version-windows-x64.zip"
"dist\Wastegate-$Version-windows-x64.zip"

# SHA256SUMS: install.ps1 checks every download against it. Publish it with the release.
$built.Add("Wastegate-$Version-windows-x64.zip")
$sums = foreach ($n in $built) { "{0}  {1}" -f (Get-FileHash "dist\$n" -Algorithm SHA256).Hash.ToLower(), $n }
[IO.File]::WriteAllText("$PSScriptRoot\dist\SHA256SUMS", ($sums -join "`n") + "`n")
"dist\SHA256SUMS"
