# Interactive .env setup -- asks for your two Google keys and writes .env for
# you, so you never have to hand-edit a file. Run this ONCE (or again any time
# you want to change a key). Nothing you type here is ever printed back,
# logged, or sent anywhere -- it goes straight into your local, gitignored
# .env file.
#
# Usage: just run it, no dot-sourcing needed for this one --
#   .\scripts\setup-env.ps1
# (Afterwards, to actually USE the keys in a session, you still need
#   . .\scripts\loadenv.ps1
# every new terminal -- see README.)

$envPath = Join-Path (Split-Path $PSScriptRoot -Parent) ".env"

Write-Host "Bu script iki anahtar isteyecek. Hiçbiri zorunlu degil -- bos birakip Enter'a basarsan o satir bos kalir." -ForegroundColor Cyan
Write-Host ""

$routesKey = Read-Host "1) GOOGLE_MAPS_API_KEY (sunucu tarafi, rota/mesafe icin)"
$jsKey     = Read-Host "2) GOOGLE_MAPS_JS_KEY  (tarayicida haritayi gostermek icin, ayri anahtar)"

$lines = @(
    "# Bu dosyayi elle duzenleyebilirsin, veya bu scripti tekrar calistirabilirsin.",
    "# .gitignore'da -- asla commit edilmez, asla push'lanmaz.",
    "GOOGLE_MAPS_API_KEY=$routesKey",
    "GOOGLE_MAPS_JS_KEY=$jsKey"
)
$lines | Set-Content -Path $envPath -Encoding UTF8

Write-Host ""
Write-Host ".env yazildi: $envPath" -ForegroundColor Green
Write-Host "Simdi her yeni terminalde sunu calistir:" -ForegroundColor Green
Write-Host "  . .\scripts\loadenv.ps1" -ForegroundColor Yellow
