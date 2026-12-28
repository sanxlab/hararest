# Hararest versi Go

Server produksi Hararest. Endpoint, jawaban, batas, dan variabel environment-nya
sama dengan versi Node yang digantikannya (`src/`, `Dockerfile.node`).

yt-dlp, FFmpeg, Tesseract, dan tiga skrip Python tetap dipakai seperti di versi Node.

## Menjalankan

Perlu Go 1.26. Jalankan dari root repositori, karena halaman RPG, skrip Python,
dan `.env` dibaca dari sana:

```bash
go -C go build -o ../bin/hararest ./cmd/hararest
./bin/hararest
```

Stiker kutipan digambar dengan Cairo dan Pango, jadi build-nya perlu cgo,
`libcairo2-dev`, `libpango1.0-dev`, dan `libwebp-dev`. Dengan `CGO_ENABLED=0`
server tetap jalan, tetapi `/api/quote/generate` menjawab dengan error.

Kutipan juga butuh `assets/emojis.zip` dan `assets/pattern.png` di folder kerja.
Cara termudah mendapat semuanya adalah lewat image:

```bash
docker build -t hararest .
docker run --rm -p 1337:1337 -e API_KEYS="$(openssl rand -hex 32)" hararest
```

## Memeriksa

```bash
cd go
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go test ./...   # tanpa internet

cd ..
docker build --target test .       # kutipan dan tag MP3, di dalam image produksi
docker build -t hararest . && scripts/image-smoke.sh hararest
```

`parity.sh` mengirim permintaan yang sama ke server Go dan Node lalu
membandingkan status, header, isi jawaban, dan permintaan yang keluar ke
penyedia. Keduanya tidak bisa menjangkau internet. Perbedaan yang disengaja
ditulis di `Ignore` pada berkas skenario, beserta alasannya:

```bash
podman build -f ../Dockerfile.node -t localhost/hararest-ref:node ..
./parity.sh                                  # semua skenario
./parity.sh cmd/parity/testdata/tiktok.json  # satu modul
```

Skenario `quote.json` perlu server yang dibuat dengan cgo, lewat
`HARAREST=/lokasi/biner ./parity.sh …`.

## Dibandingkan dengan versi Node

Diukur 25 Desember 2026 di VPS (AMD EPYC 7713): masing-masing server mendapat
2 CPU dan memori 512 MB, penyedia ditiru di mesin yang sama, 4 putaran dengan
urutan bergantian. Angkanya nilai tengah dari keempat putaran.

| Ukuran | Node | Go |
|---|---|---|
| Waktu sampai siap | 0,75 dtk | 0,07 dtk |
| Memori saat baru jalan / setelah semua beban | 39 / 193 MB | 6 / 35 MB |
| `/health`, 32 klien | 3.176/dtk | 33.276/dtk |
| Bilibili, 16 klien | 54 ms, 279/dtk | 22 ms, 713/dtk |
| Pencarian Pinterest, 16 klien | 39 ms, 396/dtk | 24 ms, 642/dtk |
| Pencarian Pinterest, 1 klien | 2,7 ms | 3,1 ms |
| Halaman Pinterest, 8 klien | 502 ms, 16/dtk | 66 ms, 118/dtk |
| Halaman Pinterest, 1 klien | 65 ms | 17 ms |
| Stiker kutipan, 1 klien | 624 ms | 51 ms |
| 16 kutipan dari 4 klien | 1 jadi, 15 ditolak | 16 jadi |
| Berkas jadi 64 MB, 2 klien | 301 ms | 23 ms |
| `/health` saat server sibuk, p99 | 58 ms | 1,0 ms |
| OCR | 490 ms | 484 ms |

Unduhan nyata ditentukan oleh yt-dlp, FFmpeg, dan penyedianya, jadi hampir
tidak berubah.

## Susunan

| Folder | Isi |
|---|---|
| `cmd/hararest` | Program server |
| `cmd/emojis` | Membuat `emojis.zip` dari gambar emoji versi Node |
| `cmd/parity` | Pembanding dengan versi Node; skenarionya di `testdata` |
| `internal/app` | Menyambung semua modul ke alamatnya |
| `internal/web` | Rute, kunci API, CORS, batas permintaan, bentuk jawaban |
| `internal/netguard` | Semua permintaan keluar; menolak alamat internal |
| `internal/jobs` | Antrean pekerjaan panjang dan pengiriman berkas |
| `internal/quote`, `internal/canvas`, `internal/emoji` | Stiker kutipan |
| `internal/picture` | Membaca gambar kiriman tanpa pustaka C |
| lainnya | Satu folder untuk tiap platform |
