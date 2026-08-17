# Builds the LAN Camera Bridge Windows executable.
#
# Usage:  powershell -ExecutionPolicy Bypass -File scripts/build-windows.ps1
# Output: dist/lan-camera-bridge.exe (GUI, no console)
#         dist/lan-camera-bridge-debug.exe (console logging)

$ErrorActionPreference = "Stop"

$env:CGO_ENABLED = "0"
$env:GOOS = "windows"
$env:GOARCH = "amd64"

if (-not (Test-Path dist)) {
    New-Item -ItemType Directory -Path dist | Out-Null
}

Write-Host "Building lan-camera-bridge.exe (GUI)..."
go build -trimpath -ldflags="-s -w -H=windowsgui" -o dist/lan-camera-bridge.exe ./cmd/lan-camera-bridge

Write-Host "Building lan-camera-bridge-debug.exe (console)..."
go build -trimpath -ldflags="-s -w" -o dist/lan-camera-bridge-debug.exe ./cmd/lan-camera-bridge

Write-Host "Done. Outputs in dist/:" 
Get-ChildItem dist | Select-Object Name, Length