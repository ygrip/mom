#Requires -Version 5.1
<#
.SYNOPSIS
    install.ps1 - install the mom single binary and set it up on Windows.

.DESCRIPTION
    Downloads the released mom.exe for this machine, verifies its SHA-256
    checksum, installs it, and runs "mom install". No Go toolchain is needed.

        irm https://raw.githubusercontent.com/ygrip/mom/main/install.ps1 | iex

.PARAMETER InstallDir
    Where to put mom.exe. Defaults to $env:INSTALL_DIR when set, otherwise
    %LOCALAPPDATA%\Programs\mom.

.PARAMETER Version
    Release tag to install. Defaults to $env:MOM_VERSION, otherwise latest.
#>
# The script block keeps StrictMode and the preference variables out of the
# caller's session when this is run with "irm ... | iex".
& {
    param(
        [string]$InstallDir = $(
            if ($env:INSTALL_DIR) { $env:INSTALL_DIR }
            else { Join-Path $env:LOCALAPPDATA 'Programs\mom' }
        ),
        [string]$Version = $(
            if ($env:MOM_VERSION) { $env:MOM_VERSION }
            else { 'latest' }
        )
    )

    Set-StrictMode -Version Latest
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue'

    $Repo = 'ygrip/mom'

    function Write-Info { param([string]$Message) Write-Host "==> $Message" }

    $arch = 'amd64'
    if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { $arch = 'arm64' }
    $asset = "mom_windows_$arch.exe"

    $baseUrl = "https://github.com/$Repo/releases/download/$Version"
    if ($Version -eq 'latest') { $baseUrl = "https://github.com/$Repo/releases/latest/download" }

    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

    $WorkDir = Join-Path ([System.IO.Path]::GetTempPath()) ([System.IO.Path]::GetRandomFileName())
    New-Item -ItemType Directory -Path $WorkDir -Force | Out-Null
    try {
        Write-Info "Downloading $asset ($Version)..."
        $downloaded = Join-Path $WorkDir $asset
        $checksums = Join-Path $WorkDir 'checksums.txt'
        Invoke-WebRequest -UseBasicParsing -Uri "$baseUrl/$asset" -OutFile $downloaded
        Invoke-WebRequest -UseBasicParsing -Uri "$baseUrl/checksums.txt" -OutFile $checksums

        $line = Get-Content $checksums | Where-Object { ($_ -split '\s+')[1] -eq $asset }
        if (-not $line) { throw "no checksum published for $asset" }
        $expected = ($line -split '\s+')[0]
        if ((Get-FileHash -Algorithm SHA256 $downloaded).Hash -ne $expected) { throw "checksum mismatch for $asset" }

        # Windows refuses to overwrite a running executable, and a daemon started
        # by an earlier install is exactly that. Stop it before copying; the
        # "mom install" step below starts a fresh one from the new binary.
        $Target = Join-Path $InstallDir 'mom.exe'
        $running = @(Get-Process -Name 'mom' -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq $Target })
        if ($running.Count -gt 0) {
            Write-Info "Stopping $($running.Count) running mom process(es) so the binary can be replaced..."
            $running | Stop-Process -Force
            Start-Sleep -Milliseconds 500
        }

        Write-Info "Installing to $Target..."
        New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
        Move-Item -Path $downloaded -Destination $Target -Force
    } finally {
        Remove-Item -Recurse -Force $WorkDir -ErrorAction SilentlyContinue
    }

    # Other mom.exe files on PATH would run an older version from some shells.
    # Report them; deleting files this script did not install is the user's call.
    @(Get-Command -Name 'mom' -CommandType Application -All -ErrorAction SilentlyContinue) |
        Where-Object { $_.Source -ne $Target } |
        ForEach-Object { Write-Warning "another mom is on PATH: $($_.Source) (remove it to avoid running the wrong one)" }

    # Report rather than edit PATH: a persisted PATH change is a per-user
    # environment write that outlives this script, and install.sh does not
    # make it either.
    $onPath = ($env:Path -split ';') -contains $InstallDir
    if (-not $onPath) {
        Write-Host ''
        Write-Host "Note: $InstallDir is not on your PATH."
        Write-Host 'Add it for this session with:'
        Write-Host "    `$env:Path = `"$InstallDir;`$env:Path`""
        Write-Host 'Or persistently with:'
        Write-Host "    [Environment]::SetEnvironmentVariable('Path', `"$InstallDir;`" + [Environment]::GetEnvironmentVariable('Path','User'), 'User')"
        Write-Host ''
    }

    if ($env:MOM_SKIP_SETUP -ne '1') {
        Write-Info 'Running mom install (hooks, MCP, daemon)...'
        & $Target install
        if ($LASTEXITCODE -ne 0) { throw 'mom install failed.' }
    }

    Write-Info 'Done. Try: mom doctor'
} @args
