# gtfsrt-delays

[![CI](https://github.com/bozsikarmand/gtfsrt-delays/actions/workflows/ci.yml/badge.svg)](https://github.com/bozsikarmand/gtfsrt-delays/actions/workflows/ci.yml)

[English version](README.md)

Go-szolgáltatás, amely percenként letölti a GTFS Realtime feedeket, és vonalanként rögzíti a
késéseket. A perces és órás statisztikákat SQLite-ban tárolja, HTTP-n szolgálja ki, és
Prometheus-metrikákat ad. A
[budapest-transit-delays-v3](https://gitlab.com/bozsikarmand/budapest-transit-delays-v3)
gyűjtőjének portja; az eredeti Cloudflare Workerként fut. A tesztek ellenőrzik, hogy ugyanazokon
a feedeken a kettő ugyanazokat a számokat adja.

```bash
docker build -t gtfsrt-delays .
docker run -p 8080:8080 -v gtfsrt:/data -e GTFSRT_API_KEY=... \
  -e GTFSRT_TRIP_UPDATES_URL='https://go.bkk.hu/api/query/v1/ws/gtfs-rt/full/TripUpdates.pb?key={key}' \
  -e GTFSRT_STATIC_URL=https://go.bkk.hu/api/static/v1/public-gtfs/budapest_gtfs.zip \
  gtfsrt-delays
```

## Követelmények

- Go 1.27.5 vagy újabb (lásd `go.mod`)
- Python 3, a lenti demó fixture-szerveréhez
- Node.js 22+, csak a `tools/parity` egyezésvizsgálatához

## Kipróbálás API-kulcs nélkül

A repóban lévő fixture-ök (négy budapesti vonal) kiválthatják az élő feedeket:

```bash
go build -o gtfsrt-delays ./cmd/gtfsrt-delays
python3 -m http.server 8765 --directory testdata/rt &
./gtfsrt-delays -db demo.db -static testdata/gtfs-mini \
  -trip-updates http://localhost:8765/trip_updates.pb \
  -vehicle-positions http://localhost:8765/vehicle_positions.pb \
  -alerts http://localhost:8765/alerts.pb
```

Az első percet a következő percfordulón tárolja; utána a `curl localhost:8080/api/v1/now` kiírja
a négy vonalat, mindegyiknél két, a menetrendből kiszámolt késéssel. A későbbi percek ugyanazt
a feed-időbélyeget látják, ezért ismétlésként kerülnek a naplóba.

## Miért port

A Worker a Cloudflare ingyenes csomagján fut: futásonként 10 ms CPU, nincs memória két futás
között, és napi írási keret van. Ezek a korlátok alakították a felépítését: a nagy feedekből
mintát vesz, a menetrendi feloldást külön lépésre bontja, az órás percentiliseket pedig a perces
értékekből közelíti. Egy folyamatosan futó szolgáltatásnak ezek a korlátai nincsenek, ezért a
Go-változat:

- minden feed minden entitását dekódolja, mintavétel nélkül;
- a menetrendi idő nélküli járatok késését ugyanabban a percben számolja ki, közvetlenül a GTFS
  zipből, előre épített bináris artifact nélkül;
- az aktuális óra megfigyeléseit memóriában tartja, így az órás medián és p90 pontos;
- a szolgáltatási nap kezdetét a GTFS meghatározása szerint számolja (dél mínusz 12 óra), ami az
  óraátállítás két napján eltér az éjféltől.

## Hogyan működik

Minden perc elején:

1. Párhuzamosan letölti a három feedet (TripUpdates, VehiclePositions, Alerts). Ha egy feed
   fejlécének időbélyege nem újabb az előzőnél, ismétlésként naplózza és kihagyja.
2. Egy egymenetes dekóder csak a statisztikához szükséges mezőket olvassa. Egy jármű késése a
   megállóin vett (becsült − menetrendi indulás) értékek mediánja. Budapest a menetrendi időt a
   realcity kiterjesztésben (1006-os mező) küldi, nem a `delay` mezőben.
3. A menetrendi idő nélküli járatokat (Budapesten ezek vannak többségben) a statikus
   menetrendben keresi meg járat és megállósorszám alapján. A −5 perc és +3 óra közötti
   sávon kívüli késéseket elveti.
4. A vonalankénti statisztikát (darabszám, átlag, medián, p90, maximum, legalább 5 percet késő
   járművek, látott járművek) és a letöltési naplót egy tranzakcióban írja.
5. Óraváltáskor kiírja az óra statisztikáit és vonalanként a 30 legnagyobb összesített késésű
   megállót. A folyamatban lévő órát 5 percenként is kiírja.

A statikus menetrendet minden nap helyi idő szerint 03:00-kor tölti újra, a tegnapi, a mai és a
holnapi napra (az éjfél utáni járatok az előző szolgáltatási naphoz tartoznak). A perces sorokat
48 óráig, a letöltési naplót 30 napig, az órás sorokat korlátlanul őrzi.

## Beállítások

Minden kapcsolónak van környezeti változója.

| Kapcsoló | Változó | Alapérték | |
|---|---|---|---|
| `-trip-updates` | `GTFSRT_TRIP_UPDATES_URL` | | feed URL; a `{key}` helyére a `GTFSRT_API_KEY` kerül |
| `-vehicle-positions` | `GTFSRT_VEHICLE_POSITIONS_URL` | | |
| `-alerts` | `GTFSRT_ALERTS_URL` | | |
| `-static` | `GTFSRT_STATIC_URL` | | GTFS zip URL, helyi zip vagy könyvtár; nélküle a menetrendi idő nélküli járatok kimaradnak |
| `-db` | `GTFSRT_DB` | `gtfsrt.db` | |
| `-listen` | `GTFSRT_LISTEN` | `:8080` | üresen az API ki van kapcsolva |
| `-tz` | `GTFSRT_TZ` | `Europe/Budapest` | a szolgáltató időzónája |
| `-lang` | `GTFSRT_LANG` | `hu` | a riasztások előnyben részesített nyelve |
| `-once` | | | egy percet dolgoz fel, majd kilép |

Az API-kulcs sosem kerül naplóba: a hálózati hibákból kikerül az URL, és a kulcsot minden
hibaszövegből eltávolítja.

## API

| Végpont | |
|---|---|
| `GET /api/v1/now` | az utolsó tárolt perc vonalanként |
| `GET /api/v1/routes/{route}/hours?date=YYYY-MM-DD` | egy vonal órái egy helyi napon (vagy `from` és `to` RFC 3339 szerint, legfeljebb 31 nap) |
| `GET /api/v1/network/hours?date=YYYY-MM-DD` | a teljes hálózat órái, mindegyiknél a mögötte álló percek számával |
| `GET /api/v1/alerts` | az utolsó perc riasztásai |
| `GET /healthz` | 503, ha az adatbázis nem érhető el, vagy az utolsó perc 5 percnél régebbi |
| `GET /metrics` | Prometheus: letöltések kimenet szerint, letöltési és perc-feldolgozási idők, feedméretek, megfigyelések forrás szerint, menetrendi keresések, kihagyott entitások |

A késések másodpercben értendők.

## Tesztek

- **Egyezés a TypeScript-gyűjtővel.** A [`tools/parity/golden.mts`](tools/parity/golden.mts)
  ugyanazokon a feedeken futtatja a Worker dekóderét, aggregátorát és menetrendi feloldóját, és
  kiírja az eredményüket. A Go-teszt összeveti vonalanként a statisztikákat, a megállólistákat,
  a menetrendre váró járatokat és azok feloldott késését, valamint a riasztásokat. A teszt
  átmegy a repóban lévő fixture-ökön és egy teljes budapesti pillanatképen is (4,9 MB, 5252
  TripUpdate, 251 vonal, 2980 menetrendből feloldott járat). A feloldás összevetése a GTFS
  szövegfájlokat olvasó Go-keresést is ellenőrzi a Worker ugyanezekből a fájlokból épített
  bináris artifactja ellen.
- **A hivatalos bindingok ellen.** A fixture-öket (és `GTFSRT_PARITY_DIR` esetén a teljes
  pillanatképet) a generált GTFS Realtime Go-bindingokkal is dekódolja, és minden mezőt
  összevet, amit a dekóder olvas; a késéseket a kiterjesztés nyers bájtjaiból újraszámolva.
- **Fuzz-teszt** a dekóderre (a CI-ban 30 másodperc), race detector, staticcheck, govulncheck.
- A végponttól végpontig tartó tesztek a percciklust egy helyi, a fixture-öket kiszolgáló
  HTTP-szerver ellen futtatják, majd lekérdezik az API-t.

Az `internal/...` lefedettsége kb. 82%.

## Teljesítmény

A teljes, 4,9 MB-os TripUpdates-pillanatkép dekódolása (`go test -bench`, egy asztali CPU egy
magján):

| | Idő | Memória | Allokáció |
|---|---|---|---|
| ez a dekóder | 20–23 ms | 1,3 MB | 43 000 |
| generált bindingok (`proto.Unmarshal`) | 69 ms | 46,7 MB | 1 380 000 |

A dekóder helyben olvassa a mezőket, és csak a megtartott szövegeket másolja. Egy élő perc a
budapesti feedekkel (letöltés, dekódolás, menetrendi keresés, írás) 240 ms volt, ennek nagy része
a letöltés. A memóriahasználat a 69 MB-os menetrend-zip betöltése alatt kb. 200 MB-on tetőzik.

## Korlátok

- Egy folyamat és egy SQLite-fájl; nincs fürtözés.
- Újraindítás után a folyamatban lévő óra az azóta látott percekből épül újra; a hálózati órák
  `minutes` mezője mutatja, hány percen alapul egy óra.
- Egy járat késése percenként egyetlen szám (a megállóin vett medián), ahogy a Workerben is.
- A megállólisták vonalanként minden perc 15 legnagyobb értékéből épülnek, így az órás lista
  csak azokra a megállókra pontos, amelyek valamelyik percben bekerülnek a 15 közé.

## Fejlesztés

```bash
go test -race ./...
GTFSRT_PARITY_DIR=/út/a/pillanatképhez go test ./internal/...   # teljes méretű egyezés- és binding-ellenőrzés
go test ./internal/gtfsrt/ -run '^$' -bench .
```

## Licenc

Kód: MIT. A [`testdata/`](testdata) feedjei és menetrendje a BKK nyílt adatai (CC BY 4.0),
négy vonalra szűkítve.

Claude Code-dal készült. A portot én terveztem, és minden változtatást átnéztem.
