# One command to start the dashboard, every time.
#
# Loads .env if present (via loadenv.ps1, internally), auto-switches to
# -route google when a key is configured, and runs the server in the
# foreground. From the project root, in a fresh terminal:
#   .\scripts\start.ps1

Set-Location (Split-Path $PSScriptRoot -Parent)
. (Join-Path $PSScriptRoot "loadenv.ps1")

if ($env:GOOGLE_MAPS_API_KEY -or $env:GOOGLE_MAPS_JS_KEY) {
    Write-Host "Google anahtari bulundu -- -route google ile baslatiliyor." -ForegroundColor Green
    go run ./cmd/api -route google
} else {
    Write-Host "Google anahtari yok -- varsayilan (analytic) modda baslatiliyor." -ForegroundColor Yellow
    Write-Host "Google anahtari eklemek icin once: .\scripts\setup-env.ps1" -ForegroundColor Yellow
    go run ./cmd/api
}
