# Özdilek Bursa — Sipariş/Kurye Atama Optimizasyon Simülatörü

Bursa'daki Özdilek şubelerinden yapılan hızlı teslimatta "hangi şube, hangi
kurye" kararını ölçülebilir bir optimizasyon problemi haline getiren bir
simülatör. Amaç tek bir soruya sayısal cevap vermek: **sipariş biriktirip toplu
atamak (batching), anlık atamaktan (greedy) ne zaman ve ne kadar daha iyi?**

Tam plan (gün-gün, tasarım gerekçeleri, kesme çizgisi):
`C:\Users\senas\.claude\plans\dreamy-stirring-truffle.md`

> **Bu depodaki hiçbir sayı ölçüm değildir.** Şube koordinatları gerçek, ama
> trafik parametrik bir model; talep, müşteri konumları ve stok sentetik; servis
> yarıçapları, toplayıcı sayıları ve soğuk zincir yetenekleri kaynak veride
> olmadığı için burada atandı (her biri `data/*.json` içinde gerekçesiyle
> belgeli). Bu sınırlar her raporun başında otomatik olarak basılır — bkz.
> [Veri ve model sınırları](#veri-ve-model-sınırları).

## Hızlı başlangıç

```bash
go test ./...                              # tüm birim/entegrasyon testleri
go run ./cmd/sim -policy greedy -hours 4   # tek politika, okunabilir rapor
go run ./cmd/sim -ab -hours 4              # greedy vs batched, aynı seed
go run ./cmd/sim -sweep 8,12,16,20,24 -hours 4   # manşet bulgu: yük taraması
```

Veritabanı, Docker, harita API'si **gerekmez**. Bir senaryo tamamen `-seed`
ile belirlenir; `internal/store` seed verisini `data/*.json`'dan okur,
`internal/sim` bunu bellekte simüle eder.

**Canlı dashboard** (harita üzerinde çalışan görsel simülasyon):

```powershell
go run ./cmd/api                # anahtarsız, sıfır kurulum (OpenFreeMap harita)
# --- veya Google Maps ile (bir kere kurulum, sonra tek komut) ---
.\scripts\setup-env.ps1         # bir kere: anahtarlarını sorar, .env'ye yazar
.\scripts\start.ps1             # her seferinde: bunu çalıştır, gerisini o halleder
```

`http://localhost:8080` adresini aç. Harita üzerinde 7 gerçek Bursa şubesi,
hareket eden kuryeler ve siparişler canlı olarak görünür; oynat/duraklat, hız
(1x–300x), politika (greedy/batched) ve kurye sayısı kontrol edilebilir,
haritaya tıklayarak yeni sipariş enjekte edilebilir. Sağ panelde canlı KPI'lar
ve her kararın ("neden bu kurye/şube") gerekçesi akar. Ayrıntılar: [Canlı
dashboard](#canlı-dashboard) bölümü.

## Manşet bulgu

```
go run ./cmd/sim -sweep 6,8,12,16,20,24,28,32 -hours 4
```

| Kurye | Doluluk | greedy zamanında | batched zamanında | fark | greedy p90 | batched p90 |
|---:|---:|---:|---:|---:|---:|---:|
| 6  | 86% | 3.9% | 28.4% | **+24.5** | 134.7 dk | 43.1 dk |
| 8  | 86% | 7.1% | 38.7% | **+31.6** | 114.7 dk | 40.9 dk |
| 12 | 85% | 9.7% | 47.7% | **+38.1** | 114.9 dk | 45.3 dk |
| 16 | 81% | 18.1% | 58.7% | **+40.6** | 104.5 dk | 45.3 dk |
| 20 | 76% | 32.3% | 61.9% | **+29.7** | 79.1 dk | 49.7 dk |
| 24 | 69% | 63.9% | 70.3% | +6.5 | 52.0 dk | 47.2 dk |
| 28 | 60% | 81.3% | 80.0% | -1.3 | 42.1 dk | 42.8 dk |
| 32 | 53% | 83.2% | 76.8% | -6.5 | 41.6 dk | 44.3 dk |

**Batching sabit olarak "daha iyi" değil — filo doluluğuna göre yön değiştiren
bir etki.** Kesişim noktası ~%63 doluluk civarında:

- **Doluluk düşükken (filo boşken) greedy kazanır.** 90 saniyelik toplu pencere
  saf gecikme maliyeti; çözülecek bir çekişme yoksa karşılığı da yok.
- **Doluluk yükseldikçe batching'in kazancı hızla büyür.** Kuryeler kıt
  kaynağa dönüştüğünde, greedy'nin "ilk gelen kuryeyi kapar" davranışı sonraki
  siparişi kilitliyor; Hungarian algoritması ile global atama bunu önlüyor.
- **En çarpıcı fark ortalamada değil, kuyrukta (p90'da).** Taranan aralıkta
  greedy'nin p90'ı 93 dakika oynarken (42→135 dk) batched'in p90'ı sadece 9
  dakika oynuyor (41→50 dk) — yüke duyarlılıkta ~10 kat fark. Batching bir hız
  değil, bir **istikrar** mekanizması: müşterinin fark ettiği en kötü durum
  performansı.

> Bu sayılar üç kez **yeniden ölçüldü**: önce gerçek şube koordinatları
> geldikten sonra talep bölgeleri düzeltildiğinde, sonra soğuk zincir kısıtı
> eklendiğinde, sonra 2026-08-24'te iki şubenin (BR-04, BR-07) koordinatı
> OpenStreetMap geocoding'e karşı doğrulanıp gerçek konumuna taşındığında
> (BR-04 2.1km, BR-07 3.9km hatalıydı — ikincisi kendi 4km servis
> yarıçapından bile büyük bir hataydı). Kesişim sırasıyla ~%68 → ~%59 → ~%67 →
> **~%63** olarak raporlandı; bulgunun yönü ve büyüklük mertebesi her
> seferinde korundu. İlk düzeltmenin sebebi: talep bölgeleri eski placeholder
> koordinatlara göre yazılmıştı ve gerçek coğrafyada 7 şubenin 4'ü hiçbir
> bölgeye ulaşamıyordu. Detay: `data/demand_zones.json` içindeki
> `_rewriteReason`, `data/branches.json` içindeki `_verifiedNote`.

Operasyonel sonuç: sabit bir batching penceresi yerine **yük-uyarlamalı bir
pencere** (doluluk düşükken ~0, yükseldikçe genişleyen) doğru tasarım.

Bu bulgu `internal/sim/scenario_test.go` içinde iki testle sabitlenmiş
(`TestBatchedWinsUnderContention`, `TestGreedyWinsWhenFleetIsIdle`) — biri
kazanma, biri kaybetme koşulunu doğruluyor. Sadece "kazandığını" test etmek bir
ölçüm aracını değil, bir iddiayı doğrular; ikisi birden gerçek bir bulgu olur.

> **Güncelleme bekleyen tablolar:** Aşağıdaki OSRM/Google karşılaştırması ve
> "Çok duraklı tur" ölçüm tabloları, 2026-08-24'teki şube koordinatı
> düzeltmesinden (BR-04/BR-07) **önce** ölçüldü. Docker'daki OSRM konteyneri şu
> an ayakta değil ve Google anahtarı bu oturumda yok, o yüzden şimdilik
> yeniden koşturamadım. Manşet bulgunun yönü (batching kazanıyor, kesişim var,
> istikrar farkı büyük) OSRM/analytic arasında zaten %2 farkla aynı çıkmıştı,
> bu yeni coğrafyada da öyle kalması beklenir — ama sayılar tazelenene kadar
> **tahmini**, ölçülmüş değil olarak okunmalı.

## Gerçek yol geometrisi (OSRM) — bulguyu doğruladı, değiştirmedi

```bash
# Bkz. docker-compose.osrm.yml basindaki yorum: extract/partition/customize/routed
go run ./cmd/sim -route osrm -sweep 6,8,12,16,20,24,28,32 -hours 4
```

Varsayılan yönlendirici hâlâ `analytic` (kuş uçuşu × 1.35) — OSRM'e bağımlı
kurulmaz, `go run ./cmd/sim` sıfır altyapıyla çalışmaya devam eder. Ama gerçek
Bursa yol ağına (Geofabrik'in 612 MB Türkiye özütü, Docker'da MLD pipeline)
karşı ölçüm asıl soruyu cevaplıyor: **bulgu kuş uçuşu×1.35 varsayımının bir
artefaktı mıydı?**

| Kaynak | Kesişim | Tepe fark | greedy p90 aralığı | batched p90 aralığı | İstikrar oranı |
|---|---:|---:|---:|---:|---:|
| Analytic (kuş uçuşu×1.35) | ~%67 | +40.6 | 37–138 dk (101) | 38–56 dk (18) | ~5.6x |
| **OSRM (gerçek yol)** | **~%65** | **+39.4** | 43–149 dk (106) | 41–59 dk (18) | **~5.9x** |

**Hayır — bulgu her iki kaynakta da neredeyse aynı.** Kesişim noktası 2 puan
kayıyor, tepe fark 1.2 puan farkla aynı mertebede, istikrar oranı aynı
büyüklükte. Bu, projenin başındaki en büyük belirsizlik kaynağını kapatıyor:
manşet bulgu bir mesafe modeli varsayımının ürünü değil, gerçek Bursa
coğrafyasında da geçerli.

**Gerçek yol ağını doğrularken bir model hatası bulundu, koda girmeden önce
düzeltildi:** Nilüfer Merkez → Osmangazi Merkez rotası için OSRM'in `car.lua`
profili 6.44 km'yi 9.2 dakikada (**~42 km/h**) veriyor — ama kuryelerimiz 30
km/h'lik bir moped/scooter olarak modellenmiş. OSRM'in kendi süresini olduğu
gibi almak, `-route osrm` seçildiği an aracın türünü sessizce değiştirirdi ve
kurye bekleme süresi / ETA / toplama-sürüş çakışması gibi o hız varsayımına
dayanan her hesap bozulurdu. Çözüm: OSRM'den sadece gerçek mesafe ve geometri
alınıyor, süre kendi hız varsayımımızla hesaplanıyor
(`mesafe / SpeedKmh × saat-dilimi çarpanı`) — `Analytic`'in yaptığının aynısı,
sadece kuş uçuşu×1.35 yerine gerçek mesafe kullanarak. "Yol ne kadar uzun" ile
"kuryemiz ne kadar hızlı gidiyor" ayrı, bağımsız değiştirilebilir kalıyor —
zaten mesafe/trafik ayrımında uygulanan tasarım kararının aynısı.

Ayrıca gerçek OSRM'e karşı doğrularken (mock değil) iki küçük ama gerçek hata
daha bulundu: trafik çarpanı saniyeye yuvarlandıktan **sonra** uygulanıyordu
(her bacakta alt-saniye hassasiyeti sessizce kayboluyordu), ve koordinat
yolunu `url.QueryEscape` ile kaçırmak virgülü `%2C`'ye çeviriyordu — OSRM
virgülü/noktalı virgülü yapısal ayraç olarak bekliyor, kaçışlanmış haliyle her
istek başarısız olurdu. İkisi de gerçek sunucuya karşı test edilirken
yakalandı; sahte (`httptest`) sunucuyla yazılan birim testleri her ikisini de
şimdi regresyon olarak sabitliyor.

### Üçüncü seçenek: Google Routes API (gerçek canlı trafik)

```bash
export GOOGLE_MAPS_API_KEY="kendi-anahtarın"   # ASLA bir dosyaya yazma, ASLA commit'leme
go run ./cmd/sim -route google -sweep 6,8,12,16,20,24,28,32 -hours 4
go run ./cmd/api -route google
```

Anahtar **yalnızca** ortam değişkeninden okunur (`routing.GoogleAPIKeyEnv`) —
kodda hiçbir varsayılan değer, config alanı veya CLI bayrağı yok. Bu depo
public; bir anahtarı dosyaya yazmak, push'tan saniyeler sonra dünyaya açık
etmek demektir. Anahtar yoksa süreç net bir hatayla başlamayı reddeder.

**Her terminalde elle `export`/`$env:` yazmak istemiyorsan** (PowerShell), en
kolay yol tek seferlik kurulum + her seferinde tek komut:

```powershell
.\scripts\setup-env.ps1   # BİR KERE: anahtarlarını sorar, .env'ye yazar (editör açmana gerek yok)
.\scripts\start.ps1       # HER SEFERİNDE: .env'i otomatik yükler, anahtar varsa -route google ile başlar
```

`.env` `.gitignore`'da — asla commit edilmez, asla push'lanmaz, `setup-env.ps1`
yazdığın hiçbir şeyi ekrana geri basmaz. `start.ps1` sadece `cmd/api`'yi
başlatır; `cmd/sim` ile tek seferlik ölçüm/sweep komutları çalıştıracaksan
önce `. .\scripts\loadenv.ps1` ile anahtarları o terminale yükleyip normal
`go run ./cmd/sim -route google ...` komutlarını kullan.

OSRM'den farkı: OSRM'in kendi trafik verisi yok, biz üstüne kendi saat-dilimi
tablomuzu uyguluyoruz. Google'ın `computeRoutes` (TRAFFIC_AWARE) çağrısı aynı
rota için hem `duration` (trafikli) hem `staticDuration` (serbest akış) döner —
bu ikisinin **oranı gerçek, ölçülmüş bir tıkanıklık katsayısı**, elle ayarlanmış
tahmin değil. Bu oran kendi hız varsayımımızın üzerine uygulanıyor, Google'ın
kendi (otomobil hızını varsayan) süresi değil — OSRM'de aynı sebeple aynı
şeyi yaptık.

Bir noktayı örnekle doğruladık (Nilüfer Merkez → Osmangazi Merkez, 18:00):
Google'ın gerçek gecikme oranı bu rota için **~1.13x** çıktı, bizim elle
ayarladığımız tablo ise aynı saat için **×1.65** varsayıyor — tablomuz bu rota
için olduğundan belirgin şekilde kötümser. Tek nokta, genelleme yapılamaz, ama
kendi varsayımımızı sorgulamak için değerli bir veri noktası.

**Dürüstlük notu:** "Canlı" trafik, yakın zamanlı kalkışlar için gerçekten
canlıdır; günler/haftalar sonrasına düşen kalkışlar için Google'ın kendi
**tahminî** (geçmiş desen bazlı) modeline döner — bu da `Provenance.Warnings()`
çıktısında ayrıca etiketlenmiş durumda.

## Canlı dashboard

```bash
go run ./cmd/api
```

`cmd/api` seçilen politikayı gerçek zamanlı çalıştıran küçük bir HTTP sunucusu;
`web/index.html` ise tek dosyalık, build adımı gerektirmeyen bir arayüz
(vanilla JS + MapLibre GL, CDN üzerinden). Bu, plandaki "React + TS + Vite +
WebSocket" seçiminden **bilinçli bir sapma**:

- **WebSocket yerine HTTP polling** (`GET /api/state`, 400ms'de bir). Jüri
  önünde bir demo için websocket ile aradaki fark görsel olarak fark edilmez;
  buna karşılık polling sıfır ek bağımlılık ve çok daha az hata yüzeyi
  demektir. `internal/branchops.Queue`'ya bunun için gerçek bir mutex eklendi
  (aşağıya bak) — polling da olsa, dashboard'un okuduğu state artık gerçekten
  eşzamanlı erişilebiliyor.
- **React yerine vanilla JS + tek HTML dosyası.** npm/Vite build zincirine
  bağımlılık yok; `go run ./cmd/api` tek başına yeterli.

**Neler var:** harita üzerinde 7 gerçek Bursa şubesi (yoğunluğa göre
yeşil/sarı/kırmızı, kuyruk derinliği rozetiyle), kurye durumuna göre renkli
noktalar (boşta/şubeye gidiyor/şubede bekliyor/müşteriye gidiyor/dönüyor),
sipariş durumuna göre renkli işaretler — kurye ve sipariş renkleri **kasıtlı
olarak aynı paleti paylaşır** (mavi=şubeye doğru, sarı=bekliyor, yeşil=yolda),
böylece kullanıcı tek bir renk diliyle tüm akışı okuyabilir. Sağ panelde canlı
KPI'lar, politika/kurye-sayısı/hız kontrolleri, ve `Decision.Summary`'den
gelen son kararların gerekçe akışı (İngilizce — `internal/optimizer/explain.go`
zaten test edilmiş bu metni üretiyor; Türkçe çeviri istenirse ayrı, düşük
riskli bir iş olarak yapılabilir). Haritaya tıklamak `Demand.OrderAt` üzerinden
gerçek dağıtım fonksiyonundan bir sepetle yeni sipariş enjekte eder.

**Kurye vardiyası 7 gün** olarak ayarlı (`cmd/api`'ye özgü, `cmd/sim`'in
gerçekçi 8 saatlik vardiyasından farklı) — amaç, canlı bir demo oturumunun
kurye vardiyası bitişiyle donup kalmaması. Ölçüm bu dosyadan değil `cmd/sim`
'den gelir; `cmd/api` sadece görselleştirme yüzeyidir.

**Dashboard geliştirirken bulunan gerçek hatalar** (hepsi düzeltildi):
- `internal/branchops.Queue` hiç kilitsizdi — tek goroutine varsayımıyla
  yazılmıştı. Dashboard aynı state'i eşzamanlı okuyunca gerçek bir data race
  ortaya çıkardı; `Queue`'ya kendi mutex'i eklendi.
- Boş bir sipariş listesi Go'da `nil` slice olarak JSON'a `null` serileşiyordu;
  tarayıcıda `for...of null` patlıyordu. `boundedOrders` artık her zaman boş
  slice (`[]`) döner.
- Politika seçici her 400ms'lik pollde sunucudaki *çalışan* politikaya
  zorla senkronize ediliyordu — kullanıcı yeni bir seçim yapıp "Yeniden
  Başlat"a basmadan önce bir poll araya girip seçimi sessizce geri alıyordu.
  Artık sadece ilk yüklemede senkronize ediliyor, sonra kullanıcı seçimine
  dokunulmuyor.
- Hız butonlarının "aktif" vurgusu tam tersi bir hataya sahipti: sadece tıklamaları
  takip ediyordu, sunucudan hiç senkronize edilmiyordu — sayfa yenilendiğinde
  gerçek hız 150x olsa bile "30x" vurgulu görünüyordu. Bu kontrol anlık
  uygulandığı (restart gerekmiyor) için tam tersi çözüm doğru: her pollde
  sunucudan senkronize edilir hale getirildi.

### Haritanın kendisi: Google Maps (opsiyonel), yoksa OpenFreeMap

Dashboard'un temel harita katmanı (`MapLibre GL + OpenFreeMap`) hâlâ **varsayılan
ve anahtar gerektirmez**. İstenirse haritanın kendisi de Google Maps'in gerçek
görsel stiliyle çizilebilir:

```bash
export GOOGLE_MAPS_JS_KEY="tarayıcıda-görünecek-ikinci-anahtar"
go run ./cmd/api -route google
```

`GOOGLE_MAPS_JS_KEY` **`GOOGLE_MAPS_API_KEY`'den bilerek ayrı bir değişken.**
Sunucu tarafındaki Routes API anahtarı hiçbir zaman tarayıcıya çıkmaz; bu
anahtar ise `GET /api/config` üzerinden bilerek tarayıcıya veriliyor, çünkü
Google Maps JavaScript API'nin kendi güvenlik modeli anahtarı **gizli tutmak
değil**, Cloud Console'da **HTTP-referrer kısıtlaması** koymaktır (örn.
`http://localhost:8080/*`). İki farklı kullanım biçimi ("sunucudan çağır,
kimseye gösterme" vs "tarayıcıya göm, ama sadece bu origin'den çalışsın") aynı
anahtarda TEK bir "application restriction" ayarıyla birlikte doğru
karşılanamıyor — bu yüzden iki ayrı anahtar, iki ayrı kısıtlama.

Frontend `/api/config`'ten anahtar gelirse Google Maps'i, gelmezse (varsayılan)
OpenFreeMap'i yükler — `web/index.html` içindeki `MAP` adaptörü ikisini de aynı
arayüzün arkasında uygular (`createMarker`, `setRouteLine`, `flyTo`, ...), böyle
kurye/şube/sipariş işaretleri ve seçili kuryenin rota çizgisi hangi sağlayıcı
seçilirse seçilsin aynı kodla çiziliyor. Google tarafı Advanced Markers +
`mapId: 'DEMO_MAP_ID'` kullanıyor — Google'ın kendi genel geliştirme kimliği,
Cloud Console'da ayrı bir Map ID oluşturmadan çalışır, tek bedeli haritanın
köşesinde küçük bir "for development purposes only" filigranı. Kalıcı/gerçek
kullanımda Cloud Console → Map Management → Create Map ID ile ücretsiz gerçek
bir kimlik alıp filigranı kaldırmak mümkün.

## Çok duraklı tur (`bundled`) — ölçülen ödünç ve SLA bağımlılığı

> Bu bölümdeki tablolar da 2026-08-24'teki şube koordinatı düzeltmesinden
> önce ölçüldü, yukarıdaki notla aynı sebepten henüz yeniden koşturulmadı.
> Aşağıdaki komutları çalıştırmak güncel sayıları verir; ödünç ilişkisinin
> yönü (demetleme mesafeyi düşürür, geç teslimatı artırır, SLA'ya bağlıdır)
> değişmesi beklenmez, sayılar değişir.

```bash
go run ./cmd/sim -policy bundled -hours 4 -couriers 6
go run ./cmd/sim -policy bundled -stops 4 -handover 3m -hours 4 -couriers 6

# Tekrarlanabilir ölçüm: üç politika × iki söz, tek komut, tek tabloda:
go run ./cmd/sim -sweep 6,8,12,16,24,32 -hours 4 \
  -policies greedy,batched,bundled -promise-sweep 45m,90m
```

Üçüncü politika: kurye tek şubeden birden fazla sepet alıp **optimal sırayla**
dağıtıyor. Sıralama tam optimal — k durak için k! dizilimin hepsi deneniyor
(`MaxStops=3` → 6 dizilim), sezgisel yok. Amaç fonksiyonu **mesafe değil**,
projenin mevcut maliyet fonksiyonu; minimum mesafe sıralaması zincirin son
durağını sistematik olarak yakıyor.

`Greedy` ve `Batched` **hiç değişmedi** — regresyon çıpası birebir tutuyor
(kesişim ~%67, p90 hareketi 101/18 dk). `bundled` yanlarına eklendi.

### Ölçüm 1: demetleme ne kazandırıyor (4 saat, aynı tohum, söz 45 dk)

| Kurye | Servis oranı (batched → bundled) | km/sipariş | Zamanında | p90 | Sipariş/tur |
|---|---|---|---|---|---|
| 6 | %31.0 → **%39.4** (+8.4) | 9.09 → **6.24** (−%31) | %29.7 → %9.0 | 40m → 84m | 2.36 |
| 8 | %40.0 → **%52.3** (+12.3) | 9.17 → **5.99** (−%35) | %38.1 → %21.3 | 43m → 72m | 2.02 |
| 12 | %56.1 → **%64.5** (+8.4) | 9.61 → **7.53** (−%22) | %52.3 → %36.1 | 44m → 83m | 1.74 |
| 16 | %67.7 → **%70.3** (+2.6) | 10.44 → 9.38 | %58.1 → %51.6 | 51m → 63m | 1.33 |
| 24 | %85.2 → %81.9 (−3.3) | 11.82 → 11.50 | %76.1 → %68.4 | 45m → 48m | 1.05 |
| 32 | %87.1 → %82.6 (−4.5) | 12.63 → 13.13 | %83.9 → %80.0 | 38m → 43m | **1.00** |

**Bulgu:** demetleme punktüaliteyi throughput'a takas ediyor. 8 kuryede
**%12.3 daha fazla müşteriye hizmet** veriyor ve **%35 daha az yol** yapıyor,
ama teslim ettiklerini çok daha geç teslim ediyor (p90 neredeyse iki katına
çıkıyor), bu yüzden 45 dakikalık sözü çok daha sık kaçırıyor (%38.1 → %21.3).

**Sipariş/tur sütunu, kendi kendini kalibre eden erteleme kredisinin çalıştığının
kanıtı:** filo yetişmeye başladıkça 2.36'dan **tam 1.00'e** düşüyor. 32 kuryede
politika demetlemeyi kendiliğinden kapatıyor, çünkü orada demetlemek yanlış
olurdu. Bunun için bir eşik elle yazılmadı — kredi turun kendi durumundan
türetiliyor (`ortalama tek-sipariş maliyeti × clamp(bekleyen/kurye − 1, 0, 3)`),
filo pariteye geldiğinde tam sıfır oluyor.

### Ölçüm 2: verdict SLA'ya bağlı — ve tersine dönüyor

| Söz | Kurye | Zamanında (batched → bundled) | Servis oranı |
|---|---|---|---|
| 45 dk | 6 | %29.7 → %9.0 (**−20.7**) | %31.0 → %39.4 |
| 45 dk | 12 | %52.3 → %36.1 (**−16.2**) | %56.1 → %64.5 |
| **90 dk** | 6 | %31.0 → **%37.4** (**+6.4**) | %31.0 → %40.0 |
| **90 dk** | 12 | %56.8 → **%61.3** (**+4.5**) | %56.8 → %63.9 |

**Asıl bulgu bu.** Demetleme batching'den iyi ya da kötü değil — **teklif ettiğin
söze bağlı.** 45 dakikalık ekspres sözde demetleme sözü ağır şekilde kırıyor
(6 kuryede zamanında oranı üçte birine düşürüyor). 90 dakikalık sözde ise hem
daha fazla müşteriye hizmet veriyor **hem de** sözü daha sık tutuyor.

Dikkat çekici ikinci satır: 90 dakikada `batched`'ın zamanında oranı servis
oranına **neredeyse eşit** (%31.0/%31.0, %56.8/%56.8) — teslim ettiği her şey
zamanında, yani masada throughput bırakıyor. `bundled` o boşluğun bir kısmını
topluyor, ama artık ücretsiz değil: her durak gerçek bir kapı teslim süresi
(handover) ödüyor.

Bu iki ölçüm ilk başta elle yazılmış PowerShell döngüleriyle üretildi;
artık CLI'nin kendi özelliği (`-policies`, `-promise-sweep`) — yukarıdaki tek
komut, üç politikayı iki söz süresinde tarayıp bu tabloların ikisini de tek
seferde, aynı şube/kurye/tohum üzerinde üretiyor. `metrics.MultiSweep`
(`internal/metrics/multisweep.go`), mevcut iki-politikalı `metrics.Sweep`'e
(regresyon çıpası) hiç dokunmadan **ayrı bir tip** olarak eklendi — `-policies`
ve `-promise-sweep` boş bırakılırsa çıktı eskisiyle birebir aynı kalıyor.

**Bu sayılar, handover'ın simülatörde gerçekten yürütüldüğü düzeltmeden
sonraki hâli** (bkz. aşağıdaki "sessizce yutulan gerçek hata"). Düzeltmeden
önceki sürüm handover'ı maliyet modelinde fiyatlıyor ama simülatörde hiç
beklemiyordu — her teslimat gerçekte olduğundan ~2 dakika daha erken
bitiyordu ve demetleme olduğundan daha iyi görünüyordu. `etaErrorSec`
(modelin kendi tutarlılık kontrolü) bunu yakaladı: düzeltmeden önce
`bundled` çalışmalarında sistematik olarak ~-120 saniyeydi, artık tek
saniyelik tick yuvarlamasına düştü.

**Operasyonel sonuç:** demetlemenin kendi SLA katmanı olmalı. Gerçek market
teslimatının "ekspres" ve "planlı slot" ayrımı yapmasının sebebi tam olarak bu;
tek bir söz süresiyle iki politikayı aynı kefeye koymak yanlış soru.

### Sessizce yutulan gerçek hata: handover fiyatlanıyor ama hiç beklenmiyordu

Bağımsız bir kod incelemesi (agent) `internal/optimizer/tour.go`'nun handover'ı
her durağın ETA'sına eklediğini (`done := arrive.Add(e.Tours.Handover)`), ama
`internal/sim/runner.go`'nun kurye şubeye vardığı anda siparişi **anında**
teslim edilmiş sayıp bir sonraki durağa geçtiğini buldu — `Handover` kelimesi
simülatör kodunda hiç geçmiyordu. Sonuç: her `bundled` teslimatı, modelin
kendi öngördüğünden sistematik olarak ~2 dakika (varsayılan handover süresi)
erken bitiyordu, bunu doğrulayan ölçüm zaten kod içinde vardı ama okunmamıştı:
`etaErrorSec` alanı (bkz. `finalizeDelivery`), "analytic sağlayıcıyla by
construction sıfıra yakın olmalı" diye belgelenmiş bir tutarlılık kontrolü.

Düzeltme: kuryeye şubedeki beklemeyi ayna eden yeni bir durum eklendi
(`CourierAtCustomer`), kurye varışta hemen değil, handover süresi dolunca
teslim ediyor (`waitForHandover`/`finalizeDelivery`). `Handover=0` olan
Greedy/Batched için davranış birebir korunuyor (`if r.Engine.Tours.Handover
<= 0` erken çıkışı) — yayınlanmış sayıları etkilemiyor. `bundled`'ın tüm
ölçüm tabloları bu düzeltmeden sonraki değerlerle güncellendi.

**Ders:** bir maliyet terimi eklemek onu simülatörde yürütmek değildir; ikisi
ayrı yerlerde yaşıyor ve aralarındaki tutarlılık ancak `etaErrorSec` gibi bir
çapraz kontrolle yakalanabiliyor — statik okuma ile fark edilmesi zor.

### Tasarımda test yazarken bulunan iki gerçek hata

- **`CostPerOrder` gerekçesi tersti.** "Demetleme sipariş başına maliyeti düşürür"
  diye yazmıştım; test çürüttü. Demetleme sipariş başına maliyeti **artırıyor**
  (2. ve 3. müşteri önceki tüm sürüş ve teslimatları bekliyor). Kazanç müşteri
  tarafında değil, filo tarafında. Doğrudan sonucu: Hungarian matrisine
  sipariş-başına-maliyet konsa politika **açık görünüp hiç demetlemezdi**.
  Erteleme kredisi bu yüzden var, ve dokümante edilmiş cebirsel gerekçesi de o.
- **`BusyTotal` üç kere sayıyordu.** Tek turdaki 3 sipariş, aynı commit anından
  başlayan 3 örtüşen aralık ekliyordu — kurye doluluğu %100'ü aşıyor, yani
  demetleme ne kadar iyi çalışırsa filo o kadar meşgul görünüyordu. Artık tur
  başına bir kez, `Tour.CreatedAt`'ten ölçülüyor. Tek sipariş yolu aynı formülün
  tek duraklı hâli, o yüzden yayınlanmış Greedy/Batched sayıları kımıldamadı.

### Bilinen ve ölçülen sınır: Hungarian küme-bölme yapmaz

Matris satırları demet, kolonları kurye. Hungarian bir **eşleme** döndürüyor,
küme bölümü değil — yani seçilen iki satır aynı siparişi içerebilir. Çözüm:
ayarlanmış maliyete göre en ucuzdan başlanıp, siparişleri zaten kapılmış demetler
atlanıyor. Bu, tam bir eşlemenin üstüne konmuş bir **sezgisel**, ve kaç demetin
bu yüzden düştüğü sayılıyor (`caps hit: ... bundles dropped by overlap`) —
varsayımla geçiştirilmiyor. Aynı şekilde demet **üretimi** de sezgisel
(tohum-ve-genişlet, alt küme sayımı değil); **sıralama** ise tam optimal kalıyor.

## Soğuk zincir zaman sınırı — ölçüldü, ertelenmedi

```bash
go run ./cmd/sim -coldfrozen 25m -hours 4 -couriers 24   # varsayılan: kapalı
```

Bu kısıt daha önce "servis oranını öngörülemez şekilde çökertebilir" gerekçesiyle
roadmap'e bırakılmıştı. Harness varken spekülasyon yapmak gereksiz — ölçtüm, ve
**sonuç beklentinin tersi**:

| Frozen sınırı | Zamanında/verilen | Servis | Tavan | Ulaşılamaz |
|---|---|---|---|---|
| kapalı | 76.1% | 80.6% | 100.0% | 0 |
| 30 dk | 76.1% | 80.6% | 100.0% | 0 |
| **25 dk** | **76.1%** | **80.6%** | **100.0%** | **0** |
| 20 dk | 69.7% | 77.4% | 100.0% | 0 |
| 15 dk | 71.0% | 76.1% | 98.7% | 2 |
| 10 dk | 63.9% | 71.0% | 93.5% | 10 |

**25 dakikalık sınır bu coğrafyada tamamen bedava** — her metrikte kapalı haliyle
birebir aynı. Sebebi ölçülebilir: teslimat bacağı (şubeden kapıya) p50 ≈ 10 dk,
p90 ≈ 18 dk, ve 125 teslimatın sadece **2'si** 25 dakikayı aşıyor — motor onları da
daha yakın şubeye yönlendirebiliyor. Kısıt ancak **20 dakikanın altında** gerçek
maliyet üretmeye, **15 dakikanın altında** siparişleri yapısal olarak ulaşılamaz
kılmaya başlıyor.

Tabloda 15 dk'nın 20 dk'dan iyi görünmesi **gürültü**: üç seed'de +1.3 / +1.1 /
−2.9 puan, işaret tutarsız. Tek seed'e bakıp "imkânsız siparişi erken düşürmek
diğerlerine kapasite açıyor" diye bir mekanizma anlatmak mümkündü — kontrol
edilmeden yazılsa uydurma bir bulgu olurdu.

**Sınır varsayılan olarak kapalı.** Açmak feasible aday kümesini değiştirir, yani
her ölçülmüş sayıyı; bu yüzden sessiz bir varsayılan değil, açık bir tercih olması
gerekiyor. İki test bunu iki yönden bağlıyor:
`TestColdChainLimitOf25MinutesIsCurrentlyFree` (25 dk hâlâ bedava mı) ve
`TestTightColdChainLimitDoesBite` (kısıt gerçekten maliyet üretebiliyor mu — yoksa
ilk test sadece etkisiz bir kodu doğrulamış olurdu).

Birincisi aynı zamanda bir **tripwire**: OSRM devreye girip gerçek yol süreleri
uzadığında 25 dk bağlamaya başlarsa, bu test kırmızı olur — servis oranında
açıklanamayan bir düşüş olarak değil.

**Sınır teslim alma anından sayılıyor**, sipariş verilme anından değil. Dondurma
dolaptan çıkınca erimeye başlar; sınırı sipariş anından saymak, uzun bir toplama
kuyruğunu yaratmadığı bir risk için cezalandırırdı. Test bunu da sabitliyor
(`TestColdChainTimeLimitBoundsTheDeliveryLegOnly`): 57 dakikalık toplam bekleme
varken 10 dakikalık sınır, 2m48s'lik sürüşü kabul ediyor.

## Loglama ve monitoring

```bash
go run ./cmd/api -log info -logformat json     # yapılandırılmış log
curl localhost:8080/metrics                    # Prometheus formatında canlı metrik
go run ./cmd/sim -log info -hours 4 2>life.log # bir koşunun tüm yaşam döngüsü
```

Hepsi `log/slog` ve elle yazılmış Prometheus exposition ile — **projenin sıfır
bağımlılık özelliği korundu**, `client_golang` dahil hiçbir kütüphane eklenmedi.

**Siparişin uçtan uca izi.** Korelasyon anahtarı `orderId`; tek bir grep bir
siparişin tüm geçmişini veriyor:

```
order.placed     sim=17:31:06  lines=4 units=8 coldTier=chilled promiseBy=18:16:06
order.assigned   sim=17:31:07  branchId=BR-02 courierId=CR-11 projectedEta=18:03:06 queueWaitSec=62
order.picking    sim=17:45:49  basketReadyAt=17:46:23 courierWaitSec=34
order.picked_up  sim=17:46:23  atBranchSec=34
order.delivered  sim=18:03:08  totalSec=1921 onTime=true slackSec=778 etaErrorSec=1
```

İki tasarım kararı burada önemli:

- **Olay bazlı, değerlendirme bazlı değil.** Bekleyen siparişler *her tick'te*
  yeniden skorlanıyor, yani karar değerlendirmesi koşu başına yüz binlerce.
  Yaşam döngüsü olayı ise sipariş başına ~4.5 (155 sipariş → 698 satır).
  Değerlendirmeleri loglamak logu boğar, sweep'i yavaşlatır, karşılığında
  hiçbir şey kazandırmaz.
- **Her satırda `simTime` var.** slog'un kendi zaman damgası gerçek zaman; 300x
  hızda sekiz simüle saat doksan gerçek saniyede geçtiği için gerçek zaman
  damgası olayın senaryoda *nerede* olduğunu söylemez.

**Ölçümü etkilemiyor — kanıtlandı.** `cmd/sim`'de loglama varsayılan olarak
kapalı, ve `-log off` ile `-log info` koşuları **byte-identical** rapor üretiyor.
Bir ölçüm aracı, ölçümü değiştirebilen bir yan etkiye sahip olamaz.

**HTTP istek logu.** Her çağrı: metot, yol, durum, süre, `requestId`. Seviye
duruma göre yönlendiriliyor — 5xx error, 4xx warn, normal info. Dashboard'un
saniyede birkaç kez vurduğu `/api/state` ve `/metrics` **debug** seviyesinde,
yoksa info seviyesinde her şeyi boğarlardı. `X-Request-Id` cevap başlığıyla
dönüyor, böylece bir istek log satırıyla eşleştirilebiliyor:

```
INFO POST /api/orders  status=201  req=25cdef9146cb65df
WARN POST /api/control status=400  req=dbc55814fbc658f1
```

**Denetim izi.** Durumu değiştiren her çağrı ayrıca kendi olayını yazıyor
(`api.order_injected`, `api.control`, `scenario.reset`) ve aynı `requestId`'yi
taşıyor. `scenario.reset` özellikle önemli: çalışan bir senaryoyu ve ondan
türetilen tüm sayıları yok ediyor, o yüzden tam konfigürasyonuyla loglanıyor —
şaşırtıcı bir metrik zıplaması her zaman onu yapan restart'a kadar izlenebiliyor.

**Canlı metrikler** (`/metrics`, 21 metrik çeşidi): sipariş hunisi, iptal
kırılımı (`reason="dispatch_timeout"` vs `"unservable"`), zamanında oran (hem
`basis="placed"` hem `basis="delivered"`), servis tavanı, teslim süresi
(mean/p50/p90), kurye doluluğu, **şube bazlı toplayıcı meşguliyeti ve kuyruk
derinliği** — tıkanıklığın, zamanında-oran daha kıpırdamadan göründüğü seri.
Gauge'lar scrape anında canlı senaryodan okunuyor, saklanan değerden değil:
dashboard senaryoyu sıfırlayabiliyor ve reset'ten sağ kalmış bir sayaç iki farklı
simülasyonu kapsayan bir toplam raporlardı.

**`/metrics` için bulunan gerçek hata:** etiket değerleri çifte kaçışa uğruyordu
(`escapeLabel` bir kez, `%q` bir kez daha) ve `%q` ASCII dışını Unicode kaçış
dizilerine çeviriyordu. İkincisi kritik: **her şube adı Türkçe** (Soğanlı,
Kaplıkaya, Nilüfer, Özlüce, Geçit), yani her şube metriği bozulacaktı. Testle
yakalandı (`TestTurkishBranchNamesSurviveIntact`), çünkü Prometheus bozuk bir
satırda **tüm scrape'i** reddeder — bir biçimlendirme hatası tek bir metriği
değil monitoring'in tamamını götürür.

**Güvenlik notu:** `cmd/api` artık varsayılan olarak `127.0.0.1:8080`'e
bağlanıyor, `:8080`'e değil. Sebep: `POST /api/reset` tüm simülasyonu yok edip
yeniden kuruyor, `/api/control` durdurup başlatıyor, `/api/orders` sipariş
enjekte ediyor — üçü de **hâlâ kimlik doğrulamasız**. Loopback varsayılanı,
kimlik doğrulama gelene kadar bunları şirket ağından uzak tutuyor. Rol bazlı
login sıradaki iş.

## Mimari

```
cmd/api/main.go          — canlı dashboard sunucusu: HTTP + polling state, oynat/duraklat/hız, sipariş enjeksiyonu
cmd/sim/main.go          — headless CLI: tek koşu, A/B, yük taraması, JSON çıktısı
internal/domain/         — struct'lar (Order, Branch, Courier, CostBreakdown...), sıfır bağımlılık
internal/store/          — seed yükleme + katı doğrulama (data/*.json)
internal/routing/        — RouteProvider arayüzü, analitik model, trafik tablosu, cache
internal/inventory/      — StockProvider arayüzü, sentetik assortment tablosu
internal/branchops/      — toplama süresi modeli + şube toplayıcı kuyruğu
internal/optimizer/      — Engine (skorlama), Greedy, Batched, Hungarian, açıklama üreteci
internal/sim/            — sanal saat, talep üreteci, kurye hareketi, World, Runner
internal/metrics/        — Report, Compare, Sweep (yük taraması + kesişim tespiti)
data/                    — şube/SKU/talep-bölgesi seed verisi (JSON)
```

Üç kritik tasarım kararı — neden sonradan eklenemeyeceği plan dosyasında
detaylı anlatılıyor, özet:

1. **Sanal saat + seed'li rastgelelik, her yerde.** `time.Now()` ve global
   `rand` hiçbir yerde kullanılmıyor. Bu olmadan iki politika farklı sipariş
   akışlarında karşılaştırılırdı ve tablo hiçbir şey kanıtlamazdı.
2. **`CostBreakdown` = isimli, toplanabilir maliyet terimleri.** Motor "en iyi
   skoru" değil, skorun dökümünü döner — seçilen *ve* elenen her aday için.
   Açıklanabilirlik (`internal/optimizer/explain.go`) bu yüzden ek bir özellik
   değil, veri yapısının doğal sonucu.
3. **Go map iterasyonu kasten rastgele.** `internal/sim/world.go` bu yüzden
   her koleksiyon için ayrı bir sıralı slice tutuyor; motor hiçbir yerde map
   üzerinde dönmüyor. Aksi halde determinizm testleri bazen geçer bazen
   geçmezdi — en tehlikeli hata sınıfı.

## Veri ve model sınırları

Her CLI çıktısının başında otomatik basılır (`internal/metrics.Provenance`):

- **Şube koordinatları gerçek** (7 Bursa şubesi, `"placeholder": false`). Ama
  aynı dosyadaki `serviceRadiusM`, `pickers`, `basePrepMinutes` ve
  `coldCapability` kaynak veride yoktu; şube formatına ve konumuna göre burada
  atandı. Her birinin gerekçesi `data/branches.json` içindeki `_`-önekli
  anahtarlarda yazılı. Gerçek değerler geldiğinde değişecek tek dosya budur —
  motor, testler ve CLI hiçbir değişiklik gerektirmez.
- **Talep bölgeleri sentetik ve şube ayak izine göre yerleştirilmiş.**
  `data/demand_zones.json`. Gerçek sipariş yoğunluğu verisi geldiğinde bu dosya
  değişir; `_rewriteReason` neden bir kez baştan yazıldığını anlatıyor.
- **Trafik, ölçüm değil parametrik model.** `internal/routing/traffic.go`
  içinde elle ayarlanmış saat-dilimi çarpan tablosu. Google/OSRM ile
  kalibrasyon roadmap'te.
- **Talep ve müşteri konumları sentetik.** Gerçek müşteri adresi hiçbir zaman
  repoya girmiyor; ilçe ağırlıklı disk örneklemesi kullanılıyor
  (`internal/sim/demand.go`).
- **Stok, ERP değil sentetik assortment tablosu.** `assortmentGap` şubenin
  SKU'yu hiç satıp satmadığını modelliyor (~%2-5), anlık raf durumunu değil —
  ikisini karıştırmak servis oranına yapay bir tavan koyuyordu (bkz. commit
  geçmişi / `TestServiceCeilingIsNotBindingByDefault`).

`Report.ServiceCeiling` her koşuda hesaplanır: hiçbir politikanın aşamayacağı
üst sınır (kaç sipariş hiçbir şubece karşılanamaz). Bu sınıra yakın bir servis
oranı görürseniz sorun dağıtımda değil, coğrafya/stok verisindedir —
`dropped (unservable)` ile `dropped (timeout)` ayrımı tam bunun için var.

## Test kapsamı

```bash
go test ./... -v
```

Öne çıkanlar:
- `internal/optimizer/hungarian_test.go` — Hungarian algoritması brute-force
  referansa karşı (kare, dikdörtgen, %40 infeasible matrisler), klasik
  greedy-tuzağı senaryosu.
- `internal/optimizer/engine_test.go` — projenin ana iddiası
  (`TestIdleBranchBeatsCongestedNearerBranch`): boş kuyrukta yakın şube kazanır,
  dolu kuyrukta uzak-ama-boş şube kazanır. Ayrıca picking/sürüş paralelliği
  (`max`, toplama değil) ve tüm hard constraint'ler.
- `internal/branchops/branchops_test.go` — kuyruk modelindeki backlog
  regresyonu: bir siparişin, zaten kuyruğa girmiş başka bir siparişin slotunu
  "çalmaması" gerektiği.
- `internal/sim/scenario_test.go` — determinizm, politikanın talep akışını
  bozmadığı, ve yukarıdaki manşet bulgunun iki yönü.
- `internal/store/seed_test.go` — coğrafyanın optimizasyona gerçekten seçenek
  bıraktığı: şube alanlarının kasıtlı çakışması (`TestBranchServiceAreasOverlap`),
  hiçbir şubenin talebe ulaşamaz durumda olmaması (`TestNoBranchIsStranded`), ve
  talep ağırlığının en az %80'inin 2+ şubeden erişilebilir olması
  (`TestMostDemandHasBranchChoice`).

  Son ikisi sonradan eklendi, çünkü ilk ikisi gerçek bir hatayı kaçırdı: gerçek
  şube koordinatları gelince 4 şube talebin dışında kaldı ama test paketi yeşil
  kaldı — kimse *şube tarafından* bakmıyordu. Bölge→şube kapsamı ve şube→şube
  çakışması ikisi de sağlıklı görünürken şubelerin yarısı ölü olabiliyor.

## Kapsam dışı (bilinçli, roadmap)

Öncelik sırasıyla: multi-drop VRP (insertion + 2-opt + simulated annealing) ·
sipariş bölme (split) · slot bazlı teslimat (VRPTW) · stock risk skoru (ML) ·
dynamic rerouting + hysteresis · offline-first katman (bkz. `arastir.txt`) ·
Prometheus/Grafana.

**OSRM (gerçek yol geometrisi) yapıldı** — bkz. [Gerçek yol geometrisi
(OSRM)](#gerçek-yol-geometrisi-osrm---bulguyu-doğruladı-değiştirmedi) bölümü.
Bulgu her iki kaynakta da (analytic ve OSRM) neredeyse aynı çıktı; kesişim
noktası bir mesafe modeli varsayımının ürünü değilmiş.

**Soğuk zincirin zaman sınırı da yapıldı** (`-coldfrozen`, `-coldchilled`) —
bkz. [Soğuk zincir zaman sınırı](#soğuk-zincir-zaman-sınırı--ölçüldü-ertelenmedi)
bölümü. Kasıtlı olarak **yapılmayan** tek kısım, teslim alma anından değil
sipariş verilme anından sayılan bir varyant — o da mevcut mimaride kolayca
eklenebilir ama şu anki tasarım (teslim alma anından sayma) doğru olanı zaten
yapıyor, ek bir mod eklemek gereksiz karmaşıklık olurdu.

**Dashboard'da bilinçli sadeleştirmeler** (istenirse eklenebilir, düşük risk):
karar açıklama metninin Türkçeye çevrilmesi · gerçek WebSocket (`coder/websocket`)
· React/TS'e geçiş · kimlik doğrulama/rol yönetimi (şu an herkes tam kontrole
sahip, tek kullanıcılı demo amaçlı).

Detaylı gerekçeler ve gün-gün plan: yukarıdaki plan dosyasında.
