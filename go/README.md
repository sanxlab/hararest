# Hararest versi Go

Server yang sama dengan versi Node di folder induk: endpoint, jawaban, batas, dan
variabel environment-nya sama. **Produksi masih memakai versi Node**; Dockerfile
utama dan workflow GitHub tidak menyentuh folder ini.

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
docker build -f go/Dockerfile -t hararest-go .
docker run --rm -p 1337:1337 -e API_KEYS="$(openssl rand -hex 32)" hararest-go
```

## Memeriksa

```bash
cd go
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go test ./...   # tanpa internet; tes gambar kutipan butuh cgo
```

`parity.sh` mengirim permintaan yang sama ke server Go dan Node lalu
membandingkan status, header, isi jawaban, dan permintaan yang keluar ke
penyedia. Keduanya tidak bisa menjangkau internet:

```bash
podman build -t localhost/hararest-ref:node ..
./parity.sh                                  # semua skenario
./parity.sh cmd/parity/testdata/tiktok.json  # satu modul
```

Skenario `quote.json` perlu server yang dibuat dengan cgo, lewat
`HARAREST=/lokasi/biner ./parity.sh …`.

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
