#Requires -Version 5.1
<#
.SYNOPSIS
    install.ps1 — build mom from source and set it up on Windows.

.DESCRIPTION
    The Windows equivalent of install.sh. Mom is written in pure Go
    (modernc.org/sqlite, a cgo-free SQLite driver), so the only
    prerequisite is a Go toolchain — no C compiler required.

    Usage (clone the repository first):
        git clone git@github.com:ygrip/mom.git
        cd mom
        powershell -ExecutionPolicy Bypass -File .\install.ps1

.PARAMETER InstallDir
    Where to put mom.exe. Defaults to $env:INSTALL_DIR when set, otherwise
    %LOCALAPPDATA%\Programs\mom.
#>
[CmdletBinding()]
param(
    [string]$InstallDir = $(
        if ($env:INSTALL_DIR) { $env:INSTALL_DIR }
        else { Join-Path $env:LOCALAPPDATA 'Programs\mom' }
    )
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

$RepoUrl = 'git@github.com:ygrip/mom.git'

function Write-Info { param([string]$Message) Write-Host "==> $Message" }
function Stop-WithError { param([string]$Message) [Console]::Error.WriteLine("error: $Message"); exit 1 }

Write-Info 'Checking for a Go toolchain...'
if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    Stop-WithError 'go is not installed. Install Go (https://go.dev/dl/) and re-run this script.'
}
go version

# If this script is run standalone rather than from a clone, fetch the
# source into a temp directory first.
$WorkDir = (Get-Location).Path
$CleanupRoot = $null
if (-not (Test-Path (Join-Path $WorkDir 'go.mod')) -or -not (Test-Path (Join-Path $WorkDir 'cmd\mom'))) {
    Write-Info "Not inside a mom checkout — cloning $RepoUrl..."
    if (-not (Get-Command git -ErrorAction SilentlyContinue)) {
        Stop-WithError 'git is not installed and is required to fetch the source.'
    }
    $CleanupRoot = Join-Path ([System.IO.Path]::GetTempPath()) ([System.IO.Path]::GetRandomFileName())
    New-Item -ItemType Directory -Path $CleanupRoot -Force | Out-Null
    git clone --depth 1 $RepoUrl (Join-Path $CleanupRoot 'mom')
    if ($LASTEXITCODE -ne 0) { Stop-WithError 'git clone failed.' }
    $WorkDir = Join-Path $CleanupRoot 'mom'
}

Write-Info 'Building mom (pure Go, no C compiler required)...'
Push-Location $WorkDir
try {
    $env:CGO_ENABLED = '0'
    go build -o mom.exe .\cmd\mom
    if ($LASTEXITCODE -ne 0) { Stop-WithError 'go build failed.' }
} finally {
    Pop-Location
}

# Windows refuses to overwrite a running executable, and a daemon started
# by an earlier install is exactly that. Stop it before copying; the
# "mom install" step below starts a fresh one from the new binary. This
# also avoids the stale-daemon trap where the binary is upgraded but the
# process still serving requests is the old one.
$Target = Join-Path $InstallDir 'mom.exe'
$running = @(Get-Process -Name 'mom' -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq $Target })
if ($running.Count -gt 0) {
    Write-Info "Stopping $($running.Count) running mom process(es) so the binary can be replaced..."
    $running | Stop-Process -Force
    Start-Sleep -Milliseconds 500
}

Write-Info "Installing to $InstallDir..."
New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
try {
    Move-Item -Path (Join-Path $WorkDir 'mom.exe') -Destination $Target -Force
} catch {
    Stop-WithError "could not write $Target ($($_.Exception.Message)). If mom is still running, close it and re-run."
}

if ($CleanupRoot) {
    Remove-Item -Recurse -Force $CleanupRoot -ErrorAction SilentlyContinue
}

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

Write-Info 'Running mom install (wires Claude Code / Codex hooks, MCP, and starts the daemon)...'
& $Target install
if ($LASTEXITCODE -ne 0) { Stop-WithError 'mom install failed.' }

Write-Info 'Done. Try: mom doctor'
