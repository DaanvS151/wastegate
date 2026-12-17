# Installs Wastegate for the current user: no admin rights, and no SmartScreen
# warning, because PowerShell doesn't mark the files it downloads.
#
#   irm https://raw.githubusercontent.com/DaanvS151/wastegate/main/install.ps1 | iex
#
# Run it again to update. To remove Wastegate (settings and saved scans stay):
#
#   & ([scriptblock]::Create((irm https://raw.githubusercontent.com/DaanvS151/wastegate/main/install.ps1))) -Uninstall
#
# Options, as parameters or environment variables:
#   -Source       WASTEGATE_SOURCE        where Wastegate.exe, wastegate-cli.exe and SHA256SUMS are
#   -InstallDir   WASTEGATE_INSTALL_DIR   default %LOCALAPPDATA%\Programs\Wastegate
#   -NoShortcuts  WASTEGATE_NO_SHORTCUTS  no Start menu or desktop shortcut
#   -NoPath       WASTEGATE_NO_PATH       don't put wastegate-cli on your PATH
#   -NoLaunch     WASTEGATE_NO_LAUNCH     don't start Wastegate afterwards
param(
    [switch]$Uninstall,
    [string]$Source = $env:WASTEGATE_SOURCE,
    [string]$InstallDir = $env:WASTEGATE_INSTALL_DIR,
    [switch]$NoShortcuts = [bool]$env:WASTEGATE_NO_SHORTCUTS,
    [switch]$NoPath = [bool]$env:WASTEGATE_NO_PATH,
    [switch]$NoLaunch = [bool]$env:WASTEGATE_NO_LAUNCH
)

# A child scope: nothing below changes the settings of the session running it.
& {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue' # Windows PowerShell downloads far slower with a progress bar
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

    if (-not $Source) { $Source = 'https://github.com/DaanvS151/wastegate/releases/latest/download' }
    $Source = $Source.TrimEnd('/')
    if (-not $InstallDir) { $InstallDir = Join-Path $env:LOCALAPPDATA 'Programs\Wastegate' }
    $InstallDir = [IO.Path]::GetFullPath($InstallDir)
    $files = 'Wastegate.exe', 'wastegate-cli.exe'
    $links = @(
        (Join-Path ([Environment]::GetFolderPath('Programs')) 'Wastegate.lnk'),
        (Join-Path ([Environment]::GetFolderPath('Desktop')) 'Wastegate.lnk')
    )

    # The user's PATH, read and written raw so entries like %USERPROFILE%\bin stay as they are.
    function Set-UserPath([string]$Dir, [bool]$Add) {
        $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
        try {
            $cur = [string]$key.GetValue('Path', '', 'DoNotExpandEnvironmentNames')
            $parts = @($cur -split ';' | Where-Object { $_ -and $_.TrimEnd('\') -ne $Dir.TrimEnd('\') })
            if ($Add) { $parts += $Dir }
            $new = $parts -join ';'
            if ($new -eq $cur) { return }
            $key.SetValue('Path', $new, [Microsoft.Win32.RegistryValueKind]::ExpandString)
        } finally { $key.Close() }
        # Setting a variable through .NET tells open programs that the environment changed.
        [Environment]::SetEnvironmentVariable('WASTEGATE_INSTALLING', '1', 'User')
        [Environment]::SetEnvironmentVariable('WASTEGATE_INSTALLING', $null, 'User')
    }

    if ($Uninstall) {
        if ((Split-Path $InstallDir -Leaf) -ne 'Wastegate') { throw "Not removing ${InstallDir}: it isn't a Wastegate folder." }
        Get-Process -Name 'Wastegate', 'wastegate-cli' -ErrorAction SilentlyContinue |
            Where-Object { $_.Path -and $_.Path.StartsWith($InstallDir, [StringComparison]::OrdinalIgnoreCase) } |
            Stop-Process -Force
        if (-not $NoShortcuts) { foreach ($l in $links) { if (Test-Path $l) { Remove-Item $l } } }
        if (-not $NoPath) { Set-UserPath $InstallDir $false }
        # Only what the installer put there: anything else in the folder (a portable
        # wastegate.json, its scans and action log) stays, and so does the folder then.
        foreach ($f in $files) {
            foreach ($p in (Join-Path $InstallDir $f), (Join-Path $InstallDir "$f.old"), (Join-Path $InstallDir "$f.download")) {
                if (Test-Path -LiteralPath $p) { Remove-Item -LiteralPath $p -Force }
            }
        }
        if ((Test-Path -LiteralPath $InstallDir) -and -not (Get-ChildItem -LiteralPath $InstallDir -Force)) { Remove-Item -LiteralPath $InstallDir }
        $kept = if (Test-Path -LiteralPath $InstallDir) { " $InstallDir still holds files Wastegate didn't install, so it stays." } else { "" }
        Write-Host "Wastegate is removed.$kept Your settings and saved scans are still in $env:APPDATA\Wastegate and $env:LOCALAPPDATA\Wastegate."
        return
    }

    Write-Host "Installing Wastegate from $Source"
    $raw = (Invoke-WebRequest -UseBasicParsing "$Source/SHA256SUMS").RawContentStream.ToArray()
    $sums = @{}
    foreach ($line in [Text.Encoding]::UTF8.GetString($raw) -split "`n") {
        if ($line -match '^([0-9a-fA-F]{64})\s+\*?(\S+)\s*$') { $sums[$Matches[2]] = $Matches[1].ToLower() }
    }
    New-Item -ItemType Directory -Force $InstallDir | Out-Null
    # Download and check everything before replacing anything.
    foreach ($f in $files) {
        if (-not $sums[$f]) { throw "SHA256SUMS has no entry for ${f}: nothing was changed." }
        $tmp = Join-Path $InstallDir "$f.download"
        Invoke-WebRequest -UseBasicParsing "$Source/$f" -OutFile $tmp
        if ((Get-FileHash $tmp -Algorithm SHA256).Hash.ToLower() -ne $sums[$f]) {
            Remove-Item $tmp
            throw "${f} doesn't match its published SHA-256: nothing was changed."
        }
    }
    foreach ($f in $files) {
        $dest = Join-Path $InstallDir $f
        # A running exe can be renamed but not replaced: move the old one aside.
        if (Test-Path $dest) { Move-Item -Force $dest "$dest.old" }
        Move-Item "$dest.download" $dest
    }
    Get-ChildItem $InstallDir -Filter '*.old' | Remove-Item -ErrorAction SilentlyContinue

    $exe = Join-Path $InstallDir 'Wastegate.exe'
    if (-not $NoShortcuts) {
        $shell = New-Object -ComObject WScript.Shell
        foreach ($l in $links) {
            $s = $shell.CreateShortcut($l)
            $s.TargetPath = $exe
            $s.WorkingDirectory = $InstallDir
            $s.Description = 'Explore Azure Storage and Microsoft Fabric'
            $s.Save()
        }
    }
    if (-not $NoPath) {
        Set-UserPath $InstallDir $true
        if (($env:Path -split ';') -notcontains $InstallDir) { $env:Path += ";$InstallDir" }
    }
    $v = (Get-Item $exe).VersionInfo.ProductVersion
    Write-Host "Wastegate $v is installed in $InstallDir."
    # Start it as a double-click does, through Explorer: started from this window,
    # Wastegate would share its console and close when the window closes.
    if (-not $NoLaunch) { Start-Process explorer.exe -ArgumentList "`"$exe`"" }
}
