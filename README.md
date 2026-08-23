# Özdilek Bursa — Sipariş/Kurye Atama Optimizasyon Simülatörü

Bursa'daki Özdilek şubelerinden yapılan hızlı teslimatta "hangi şube, hangi
kurye" kararını ölçülebilir bir optimizasyon problemi haline getiren bir
simülatör. Amaç tek bir soruya sayısal cevap vermek: **sipariş biriktirip toplu
atamak (batching), anlık atamaktan (greedy) ne zaman ve ne kadar daha iyi?**

Tam plan (gün-gün, tasarım gerekçeleri, kesme çizgisi):
`C:\Users\senas\.claude\plans\dreamy-stirring-truffle.md`

> **Bu depodaki hiçbir sayı ölçüm değildir.** Şube koordinatları placeholder,
> trafik parametrik bir model, talep ve stok sentetik. Bu sınırlar her raporun
> başında otomatik olarak basılır — bkz. [Veri ve model sınırları](#veri-ve-model-sınırları).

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

```bash
go run ./cmd/api
```

`http://localhost:8080` adresini aç. Harita üzerinde 7 gerçek Bursa şubesi,
hareket eden kuryeler ve siparişler canlı olarak görünür; oynat/duraklat, hız
(1x–300x), politika (greedy/batched) ve kurye sayısı kontrol edilebilir,
haritaya tıklayarak yeni sipariş enjekte edilebilir. Sağ panelde canlı KPI'lar
ve her kararın ("neden bu kurye/şube") gerekçesi akar. Ayrıntılar: [Canlı
dashboard](#canlı-dashboard) bölümü.

## Manşet bulgu

```
go run ./cmd/sim -sweep 6,8,10,12,16,20,24,28,32 -hours 4
```

| Kurye | Doluluk | greedy zamanında | batched zamanında | fark | greedy p90 | batched p90 |
|---:|---:|---:|---:|---:|---:|---:|
| 6  | 87% | 4.5% | 31.6% | **+27.1** | 145.0 dk | 37.0 dk |
| 8  | 88% | 7.1% | 40.0% | **+32.9** | 118.0 dk | 40.4 dk |
| 12 | 86% | 11.6% | 54.8% | **+43.2** | 115.0 dk | 42.1 dk |
| 16 | 82% | 18.1% | 54.2% | **+36.1** | 91.9 dk | 50.1 dk |
| 20 | 78% | 37.4% | 66.5% | +29.0 | 69.8 dk | 52.1 dk |
| 24 | 63% | 74.2% | 78.1% | +3.9 | 40.9 dk | 42.5 dk |
| 28 | 57% | 83.9% | 83.2% | -0.6 | 40.0 dk | 38.6 dk |
| 32 | 50% | 86.5% | 85.8% | -0.6 | 36.6 dk | 37.8 dk |

**Batching sabit olarak "daha iyi" değil — filo doluluğuna göre yön değiştiren
bir etki.** Kesişim noktası ~%59 doluluk civarında:

- **Doluluk düşükken (filo boşken) greedy kazanır.** 90 saniyelik toplu pencere
  saf gecikme maliyeti; çözülecek bir çekişme yoksa karşılığı da yok.
- **Doluluk yükseldikçe batching'in kazancı hızla büyür.** Kuryeler kıt
  kaynağa dönüştüğünde, greedy'nin "ilk gelen kuryeyi kapar" davranışı sonraki
  siparişi kilitliyor; Hungarian algoritması ile global atama bunu önlüyor.
- **En çarpıcı fark ortalamada değil, kuyrukta (p90'da).** Taranan aralıkta
  greedy'nin p90'ı 108 dakika oynarken (37→145 dk) batched'in p90'ı sadece 15
  dakika oynuyor (37→52 dk) — yüke duyarlılıkta ~7 kat fark. Batching bir hız
  değil, bir **istikrar** mekanizması: müşterinin fark ettiği en kötü durum
  performansı.

> Bu sayılar, gerçek şube koordinatları geldikten sonra talep bölgelerinin
> düzeltilmesiyle **yeniden ölçüldü** (kesişim önce ~%68 raporlanmıştı). Sebep:
> talep bölgeleri eski placeholder koordinatlara göre yazılmıştı ve gerçek
> coğrafyada 7 şubenin 4'ü hiçbir bölgeye ulaşamıyordu — BR-01 tek başına
> neredeyse tüm siparişleri kazanıyor, motorun seçeceği bir şey kalmıyordu.
> Bulgunun yönü ve büyüklüğü korundu, hatta mutlak fark büyüdü. Detay:
> `data/demand_zones.json` içindeki `_rewriteReason`.

Operasyonel sonuç: sabit bir batching penceresi yerine **yük-uyarlamalı bir
pencere** (doluluk düşükken ~0, yükseldikçe genişleyen) doğru tasarım.

Bu bulgu `internal/sim/scenario_test.go` içinde iki testle sabitlenmiş
(`TestBatchedWinsUnderContention`, `TestGreedyWinsWhenFleetIsIdle`) — biri
kazanma, biri kaybetme koşulunu doğruluyor. Sadece "kazandığını" test etmek bir
ölçüm aracını değil, bir iddiayı doğrular; ikisi birden gerçek bir bulgu olur.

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

- **Şube koordinatları placeholder.** `data/branches.json` içinde ilçe
  seviyesinde yaklaşık değerler, `"placeholder": true` ile işaretli. Gerçek
  koordinatlar geldiğinde değişecek tek dosya budur — motor, testler ve CLI
  hiçbir değişiklik gerektirmez.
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
soğuk zincir hard constraint'i · sipariş bölme (split) · OSRM/Google ile
kalibre trafik · stock risk skoru (ML) · dynamic rerouting + hysteresis ·
offline-first katman (bkz. `arastir.txt`) · Prometheus/Grafana.

**Dashboard'da bilinçli sadeleştirmeler** (istenirse eklenebilir, düşük risk):
karar açıklama metninin Türkçeye çevrilmesi · gerçek WebSocket (`coder/websocket`)
· React/TS'e geçiş · kimlik doğrulama/rol yönetimi (şu an herkes tam kontrole
sahip, tek kullanıcılı demo amaçlı).

Detaylı gerekçeler ve gün-gün plan: yukarıdaki plan dosyasında.
