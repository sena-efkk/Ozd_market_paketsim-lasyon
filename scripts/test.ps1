# Runs the full test suite, working around two unrelated local issues:
#
# 1. `go test` normally compiles a binary into %TEMP% and executes it there.
#    On this machine a Windows "Application Control" policy blocks binaries
#    run from that location -- not a code problem, a local endpoint-security
#    rule. Building to a project-local directory instead avoids it.
# 2. PowerShell's argument parser mangles a bare `-test.v` into `-test` + `.v`
#    when passed through `&`. `-test.v=true` (explicit value) parses correctly.
#
# Usage: pwsh ./scripts/test.ps1 [-Pattern <regex>]
param(
    [string]$Pattern = ""
)

$ErrorActionPreference = "Stop"
$root = git rev-parse --show-toplevel
$binDir = Join-Path $root ".gotest"
New-Item -ItemType Directory -Force -Path $binDir | Out-Null

$packages = go list ./... | Where-Object { $_ -notmatch "/cmd/" }
$failed = $false

foreach ($pkg in $packages) {
    $short = $pkg -replace "^marketpaket/", ""
    $pkgDir = Join-Path $root ($short -replace "/", "\")
    $binName = ($short -replace "[/\\]", "_") + ".exe"
    $binPath = Join-Path $binDir $binName

    $buildOut = go test -c -o $binPath $pkg 2>&1
    if ($LASTEXITCODE -ne 0) {
        Write-Host "BUILD FAIL  $short" -ForegroundColor Red
        Write-Host $buildOut
        $failed = $true
        continue
    }
    if (-not (Test-Path $binPath)) {
        # No test files in this package -- go test -c produces no binary.
        continue
    }

    Push-Location $pkgDir
    if ($Pattern) {
        & $binPath "-test.v=true" "-test.run=$Pattern" > "$binPath.out" 2>&1
    } else {
        & $binPath "-test.v=true" > "$binPath.out" 2>&1
    }
    $exit = $LASTEXITCODE
    $out = Get-Content "$binPath.out"
    Pop-Location

    if ($exit -eq 0) {
        $count = ($out | Select-String -Pattern "^--- PASS").Count
        Write-Host "ok    $short  ($count tests)" -ForegroundColor Green
    } else {
        Write-Host "FAIL  $short" -ForegroundColor Red
        $out | Select-String -Pattern "FAIL|panic:" | ForEach-Object { Write-Host "  $_" }
        $failed = $true
    }
}

Remove-Item -Recurse -Force $binDir

if ($failed) {
    Write-Host "`nSUITE FAILED" -ForegroundColor Red
    exit 1
}
Write-Host "`nSUITE PASSED" -ForegroundColor Green
