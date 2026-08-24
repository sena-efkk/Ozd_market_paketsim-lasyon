# Loads .env (KEY=VALUE per line) into THIS PowerShell session's environment.
#
# Must be dot-sourced, not run directly:
#   . .\scripts\loadenv.ps1
# A plain `.\scripts\loadenv.ps1` runs in a child process; child-process
# environment variables die with the child and never reach your shell. The
# leading ". " is what makes the variables persist in the terminal you're
# typing in.
#
# .env itself is gitignored (see .gitignore) -- this script never prints its
# contents, only reports which variable names were set, so a value never ends
# up in your terminal scrollback or any log this session writes.

$envFile = Join-Path (Split-Path $PSScriptRoot -Parent) ".env"

if (-not (Test-Path $envFile)) {
    Write-Host "No .env found at $envFile" -ForegroundColor Yellow
    Write-Host "Copy .env.example to .env and fill in your own key(s) first:" -ForegroundColor Yellow
    Write-Host "  Copy-Item .env.example .env" -ForegroundColor Yellow
    return
}

$loaded = @()
Get-Content $envFile | ForEach-Object {
    $line = $_.Trim()
    if ($line -eq "" -or $line.StartsWith("#")) { return }
    $idx = $line.IndexOf("=")
    if ($idx -lt 1) { return }
    $key = $line.Substring(0, $idx).Trim()
    $value = $line.Substring($idx + 1).Trim()
    if ($value -eq "") { return } # blank template entries in .env.example-style files are skipped, not set empty
    Set-Item -Path "env:$key" -Value $value
    $loaded += $key
}

if ($loaded.Count -eq 0) {
    Write-Host "Found .env but no non-empty KEY=VALUE lines in it." -ForegroundColor Yellow
} else {
    Write-Host "Loaded into this session: $($loaded -join ', ')" -ForegroundColor Green
}
