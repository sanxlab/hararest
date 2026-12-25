# Hararest

Hararest adalah aplikasi backend API untuk mengunduh media dari berbagai platform sosial media seperti YouTube, Instagram, Facebook, TikTok, Threads, Xiaohongshu, dan Bilibili. Proyek ini dibangun menggunakan Node.js (Express), TypeScript, serta memiliki fallback *scraper* menggunakan skrip Python.

> **Server produksi ada di [`go/`](go/README.md)** dan ditulis dengan Go. `docker compose up`
> dan deploy ke Heroku memakai server itu. Langkah Node.js di halaman ini berlaku untuk
> server lama di `src/`, yang disimpan sebagai acuan dan jalan mundur (`Dockerfile.node`).

## Persyaratan Sistem

Sebelum melakukan instalasi, pastikan sistem Anda telah terpasang perangkat lunak berikut:

- **Node.js 22.12+**
- **npm** (biasanya sudah termasuk dengan instalasi Node.js)
- **Python** (versi 3.10+ untuk menjalankan skrip *scraper* fallback)
- **yt-dlp** dan **FFmpeg** (unduhan dan konversi YouTube; yt-dlp juga digunakan sebagai fallback Facebook)
- **Tesseract OCR** dengan data bahasa `ind` dan `eng` (fitur OCR)

## Cara Instalasi (Pengembangan Lokal)

1. **Clone repositori ini:**
   ```bash
   git clone git@github.com:sanxlab/hararest.git
   cd hararest
   ```

2. **Instal dependensi Node.js:**
   ```bash
   npm ci
   ```

3. **Persiapkan dependensi Python:**
   Aplikasi membutuhkan library Python tertentu untuk fungsi *scraper* fallback (Instagram dan AVScan). Anda disarankan untuk membuat *virtual environment*:
   ```bash
   python -m venv venv
   source venv/bin/activate  # Untuk Linux/macOS
   # atau venv\Scripts\activate untuk Windows

   pip install cloudscraper "yt-dlp[default]"
   ```

4. **Persiapkan berkas *environment*:**
   Salin berkas `.env.example` menjadi `.env`:
   ```bash
   cp .env.example .env
   ```
   Buka berkas `.env` dan sesuaikan konfigurasi layanan yang dipakai. Server tidak memerlukan Chrome/Chromium.

5. **Jalankan *server* pada mode *development*:**
   ```bash
   npm run dev
   ```
   *Server* akan otomatis ter-*restart* jika ada perubahan berkas sumber (berkat `ts-node-dev`).

## Menjalankan dengan Docker (Disarankan untuk Produksi)

Jika Anda ingin menjalankan aplikasi dengan menggunakan Docker tanpa harus mengonfigurasi dependensi secara manual:

1. Pastikan Anda telah memasang **Docker** dan **Docker Compose** (atau **Podman**).
2. Salin berkas konfigurasi `.env.example` ke `.env`:
   ```bash
   cp .env.example .env
   ```
   Isi `API_KEYS` di `.env` dengan hasil `openssl rand -hex 32`. Gunakan nilai yang sama untuk `HARAREST_API_KEY` di Kotonehara. Dalam mode produksi, server tidak akan berjalan tanpa kunci yang valid.
3. Lakukan proses *build* dan jalankan kontainer:
   ```bash
   docker compose up -d --build
   ```
   Server akan mulai beroperasi di dalam kontainer Docker.

## Skrip Tersedia

Panduan CI/CD container, GitHub Secrets, dan migrasi cookies tersedia di
[Deploy ke Heroku](docs/heroku.md).
Deployment branch dev langsung ke Docker di VPS dijelaskan di
[Dev deployment on the VPS](docs/dev-vps.md). Push ke `main` akan deploy setelah
semua pemeriksaan dan smoke test container lulus jika secrets Heroku sudah diisi.

- `npm run dev` : Menjalankan server dalam mode pengembangan.
- `npm run build` : Melakukan kompilasi kode TypeScript ke dalam folder `dist`.
- `npm run start` : Menjalankan server Node hasil kompilasi dari folder `dist`.
- `npm test` : Menjalankan semua *unit testing* dan integrasi menggunakan Jest.
- `npm run typecheck` : Memeriksa tipe kode aplikasi dan tes.
- `npm run lint` : Melakukan pengecekan kode (Linting) dengan ESLint.
- `npm run format` : Melakukan pemformatan kode dengan Prettier.

## Tag musik MP3 YouTube

Unduhan audio MP3 menyertakan tag ID3 dan thumbnail sebagai cover JPEG bila tersedia.
Pemilihan thumbnail mengikuti bawaan yt-dlp, lalu formatnya dikonversi ke JPEG.
Judul memakai nama track, dengan judul video sebagai fallback; artis memakai
metadata artis, dengan nama channel sebagai fallback. Album, album artist,
nomor track/disc, composer, genre, deskripsi dan URL sumber disimpan sesuai
metadata yang disediakan YouTube/yt-dlp. Tahun memakai tanggal rilis, tahun
rilis, lalu tanggal unggah sebagai fallback. Data musik yang tidak tersedia
tidak ditebak. Ini berlaku pada endpoint audio, job audio, serta command
`.yta` dan `.play` Kotonehara yang menggunakan unduhan tersebut.

Tes offline tag dan cover: `npm test -- --runInBand src/__tests__/youtube-metadata.test.ts`.
Tes memerlukan `bin/yt-dlp`, FFmpeg dan FFprobe; jika tool tidak ada, tes dilewati.
Fixture lokal tidak menghubungi YouTube.

## Lirik pada link YouTube Music

Unduhan audio dari `https://music.youtube.com/watch?...` otomatis mencari lirik
melalui [LRCLIB](https://lrclib.net/docs), memakai judul, artis, album (bila tersedia),
dan durasi dari MP3. Hasil harus cocok dengan metadata dan selisih durasinya tidak
lebih dari dua detik. Jika tersedia LRC bertimestamp yang valid, timestamp tetap
disimpan dalam `USLT` (Lyrics) dan timeline juga ditulis sebagai `SYLT` dengan
satuan milidetik, untuk pemutar yang mendukung ID3 sinkron. Dengan begitu pemutar
bisa membaca LRC dari tag Lyrics atau memakai timeline SYLT. Jika provider hanya
menyediakan lirik biasa, `USLT` tetap berupa teks tanpa sinkronisasi.
Dukungan menampilkan lirik berjalan bergantung pada aplikasi pemutar musik.

Jika lagu instrumental, lirik tidak ditemukan, tidak cocok, atau layanan gagal,
MP3 tetap dikirim dengan tag dan cover yang sudah ada. Link YouTube biasa tidak
memicu pencarian lirik. Tidak memerlukan API key tambahan. Respons provider dibatasi,
hasil dicache, dan `Retry-After` dihormati jika provider membatasi request.

## RPG Kotonehara

Hararest menyajikan game di `/rpg/` dan meneruskan API ke service Go Kotonehara. Lihat [konfigurasi RPG, alur pemain, dan pengujian](https://github.com/MapIHS/kotonehara/blob/dev/docs/rpg.md). Fitur memerlukan konfigurasi di kedua repo; tidak memakai Redis.

Untuk dev lewat Tailscale, set `RPG_PUBLIC_URL=http://100.89.85.96:1338` di env **Kotonehara**. Di env Hararest, gunakan `TAILSCALE_IP=100.89.85.96`, `RPG_UPSTREAM_URL=http://kotonehara-dev:8089`, dan `RPG_GATEWAY_SECRET` yang sama dengan bot. Pemain membuka `/rpg/` lewat port Hararest1338 dari perangkat yang terhubung ke tailnet; port8089 hanya untuk API internal bot. Alamat publik di luar tailnet tetap memakai HTTPS.

Tes browser pada HTTP Tailscale: `RPG_E2E_HOST=IP-TAILSCALE-MESIN-INI npm run test:rpg-browser`. Tes memakai database sementara dan tidak menyentuh akun bot.

Pembaruan `arunika-v3` melengkapi level permanen, latihan XP/koin, bengkel tiga slot, dan 60 skill aktif dengan passive untuk semua karakter, awakening A0–A5, serta upgrade equipment +0–+5. Awakening memakai koin/Debu dari duplikat; upgrade berlaku untuk semua salinan jenis equipment yang sama. Buka tab Karakter lalu pilih kartu untuk latihan, awakening dan perlengkapan. Battle lama tetap memakai aturan awal sampai selesai. Gambar 60 karakter, 100 spesies musuh, dan 10 arena dipetakan melalui `public/rpg/assets/index.json`. Berkas gambar di `v1` dan `v2` memakai cache immutable agar tidak diunduh ulang setiap aksi; koleksi dan peta memakai lazy loading. Detail generasi dan prompt ada di [catatan aset](public/rpg/assets/README.md).

Deployment RPG production: lihat [panduan Heroku dan koneksi ke bot](docs/heroku-rpg.md).
