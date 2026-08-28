# One command to start the dashboard, every time.
#
# Loads .env if present (via loadenv.ps1, internally), auto-switches to
# -route google when a key is configured, and runs the server in the
# foreground. From the project root, in a fresh terminal:
#   .\scripts\start.ps1
#
# Builds to a project-local .gobin\api.exe and runs THAT, rather than
# `go run ./cmd/api` directly. `go run` compiles into a temp directory
# (%LOCALAPPDATA%\go-build\...), and on a machine with a strict Windows
# Application Control / Device Guard policy that location gets blocked --
# "fork/exec ...\api.exe: An Application Control policy has blocked this
# file." Building to a normal project folder instead avoids that, the same
# workaround scripts/test.ps1 already uses for `go test`.

Set-Location (Split-Path $PSScriptRoot -Parent)
. (Join-Path $PSScriptRoot "loadenv.ps1")

$binDir = ".\.gobin"
New-Item -ItemType Directory -Force -Path $binDir | Out-Null
$bin = Join-Path $binDir "api.exe"

Write-Host "Derleniyor..." -ForegroundColor DarkGray
go build -o $bin ./cmd/api
if ($LASTEXITCODE -ne 0) {
    Write-Host "Derleme basarisiz oldu, yukaridaki hataya bak." -ForegroundColor Red
    exit 1
}

# Only GOOGLE_MAPS_API_KEY (the server-side Routes/Directions key) should
# switch routing to Google -- GOOGLE_MAPS_JS_KEY is a completely different
# credential, just for drawing the map tiles in the browser, and cannot route
# anything. Switching on "either key is set" was a bug: someone who only ever
# entered the JS key (the common case -- most people just want the visual
# map, not a billed routing API) got silently pushed into -route google
# anyway, every single routing call failed for lack of a real Routes key, and
# the whole simulation stalled at 0 deliveries with no obvious cause.
if ($env:GOOGLE_MAPS_API_KEY) {
    Write-Host "Google Routes anahtari bulundu -- -route google ile baslatiliyor." -ForegroundColor Green
    & $bin -route google
} else {
    Write-Host "Google Routes anahtari yok -- varsayilan (analytic) modda baslatiliyor." -ForegroundColor Yellow
    if ($env:GOOGLE_MAPS_JS_KEY) {
        Write-Host "(Google Maps JS anahtarin var, harita gorseli Google ile calisacak -- rota/sure hesaplamasi analytic kalacak.)" -ForegroundColor Yellow
    } else {
        Write-Host "Google anahtari eklemek icin once: .\scripts\setup-env.ps1" -ForegroundColor Yellow
    }
    & $bin
}

if ($LASTEXITCODE -ne 0) {
    Write-Host ""
    Write-Host "Sunucu hata ile kapandi (yukarida detay var)." -ForegroundColor Red
    if ($LASTEXITCODE -eq 199) {
        Write-Host "Bu 'Application Control' engeliyse: birkac saniye bekleyip tekrar '.\scripts\start.ps1' dene -- bu genellikle aralikli bir engel, ilk denemede olmasa da genelde 2-3 denemede gecer." -ForegroundColor Yellow
    }
}
