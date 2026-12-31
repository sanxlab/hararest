# Deploy Hararest ke Heroku lewat GitHub Actions

Produksi memakai server Go di folder `go/`. Workflow `.github/workflows/main.yml`
menjalankan `go vet`, tes Go, dan tes skrip Python pada push ke `main`. Setelah
lolos, workflow menjalankan tes yang butuh font, yt-dlp, dan FFmpeg di dalam image
produksi, lalu membuat image `linux/amd64` dan mencobanya dengan
`scripts/image-smoke.sh`: user non-root, port dinamis, memori 512 MB, cookie dummy,
stiker kutipan, OCR, dan berhenti tanpa memotong pekerjaan. Hanya push ke `main` yang kemudian mengirim **image yang
sama** ke `registry.heroku.com/<app>/web` dan menjalankan
`heroku container:release web`. `workflow_dispatch` hanya menjalankan pemeriksaan,
tanpa deploy.

## Kembali ke versi sebelumnya

Kalau rilis baru bermasalah, kembalikan rilis lama. Config Vars ikut kembali ke
isi pada rilis itu:

```bash
heroku releases --app NAMA_APP
heroku releases:rollback v102 --app NAMA_APP
```

`v102` adalah rilis terakhir yang memakai Node. Heroku menghapus image rilis yang
umurnya lebih dari 30 hari dan bukan termasuk 20 rilis terbaru. Setelah itu,
server Node masih bisa dibuat dengan `docker build -f Dockerfile.node .`, selama
kodenya di `src/` belum dihapus.

Rollback hanya sementara: push berikutnya ke `main` merilis versi Go lagi.

## Konfigurasi satu kali

1. Buat aplikasi Heroku **Cedar** untuk dyno Basic. Workflow otomatis mengatur
   stack menjadi `container` sebelum push dan release image. Jika mengaturnya
   secara manual, gunakan:

   ```bash
   heroku stack:set container --app NAMA_APP
   ```

2. Di repo GitHub, buka **Settings → Secrets and variables → Actions**. Tambahkan
   repository secrets `HEROKU_API_KEY` (token Heroku) dan `HEROKU_APP_NAME` (nama
   aplikasi Hararest, bukan aplikasi bot). Workflow mengikuti pola Kotonehara,
   tetapi merilis proses `web`, bukan `worker`.

3. Di **Heroku → Settings → Config Vars**, isi konfigurasi runtime yang diperlukan:

   | Config Var | Nilai |
   | --- | --- |
   | `BILIBILI_SESSDATA` | Nilai SESSDATA saja, tanpa `SESSDATA=` atau header Cookie |
   | `YTDLP_COOKIES_BASE64` | Isi file cookies YouTube format Netscape yang di-base64 |
   | `YTDLP_POT_PROVIDER_URL` | Opsional: URL server PO token yang bisa diakses dari Heroku |
   | `YTDLP_STALL_RESTART_AFTER` | Opsional: jumlah download YouTube berturut-turut yang macet atau terputus sebelum Hararest restart sendiri, dari minimal dua video berbeda. Default `3`, `0` untuk mematikan |
   | `BRAVE_SEARCH_API_KEY` | API key Brave bila memakai fitur pencarian |
   | `TRUST_PROXY_HOPS` | `1`, untuk membaca IP client melalui router Heroku. Jika domain diproksikan Cloudflare, tetap `1`: rate limit otomatis memakai `CF-Connecting-IP` hanya bila hop tersebut berasal dari rentang IP Cloudflare. Jangan pakai `2`, karena domain herokuapp.com masih bisa diakses langsung dan `X-Forwarded-For` dapat dipalsukan |
   | `REQUIRE_CLOUDFLARE` | `1` agar hanya trafik dari IP Cloudflare yang dilayani; akses langsung ke `*.herokuapp.com` ditolak kecuali `/health`. Bot dan player sudah memakai domain publik. Kosongkan untuk menonaktifkan seluruh kunci origin tanpa redeploy |
   | `CLOUDFLARE_ORIGIN_SECRET` | Rahasia acak (`openssl rand -hex 32`) yang ditambahkan zona Cloudflare kita sebagai header `X-Origin-Secret`. Tanpa ini, pelanggan Cloudflare lain masih bisa meneruskan trafik ke origin. Hanya diperiksa bila `REQUIRE_CLOUDFLARE=1`. Pisahkan dengan koma untuk rotasi. **Pasang aturan Cloudflare dulu**, lihat [Rahasia origin Cloudflare](#rahasia-origin-cloudflare) |
   | `PLAYER_PUBLIC_URL` | Origin HTTPS publik untuk link player, misalnya `https://api.example.com`. Jika kosong, client wajib mengirim `baseUrl` (Kotonehara sudah melakukannya); header `Host` tidak pernah dipakai |
   | `API_KEYS` | Key acak (`openssl rand -hex 32`) yang wajib dikirim bot sebagai header `X-API-Key` ke `/api/*`. Isi nilai yang sama di `HARAREST_API_KEY` Kotonehara. Pisahkan dengan koma untuk rotasi. Wajib diisi sebelum deploy karena server produksi menolak konfigurasi kosong. |
   | `CAI_TOKEN` | Token sesi akun Character.AI **terpisah** untuk `/api/cai` (ambil dengan `node cai.js login` di repo Scrape). Semua user bot chat lewat akun ini, jadi jangan pakai akun pribadi. Kosong berarti `/api/cai` membalas 503 |

   Jangan salin seluruh `.env` lokal. Image sudah menentukan `YTDLP_PATH`,
   `PYTHON_BIN`, dan `TMP_DIR=/tmp/hararest`. Jangan override
   dengan path komputer lokal. Biarkan Heroku menentukan `PORT`.

4. Push ke `main`. Setelah release pertama berhasil, aktifkan satu dyno Basic:

   ```bash
   heroku ps:scale web=1:basic --app NAMA_APP
   ```

5. Cek `https://<domain-heroku>/health`, lalu ubah `BASEAPI_URL` pada Kotonehara
   ke domain Hararest yang baru. Cookie dan SESSDATA tetap berada di Hararest.

## Rahasia origin Cloudflare

`REQUIRE_CLOUDFLARE=1` hanya memeriksa IP Cloudflare, dan IP itu dipakai bersama
semua pelanggan Cloudflare. Rahasia ini membuktikan request datang dari zona kita.

**Urutannya penting.** Jika `CLOUDFLARE_ORIGIN_SECRET` diisi sebelum aturan
Cloudflare aktif, semua request selain `/health` ditolak dengan `403`.

1. Buat rahasia: `openssl rand -hex 32`.
2. Di dashboard Cloudflare, buka zona domain lalu **Rules**, dan buat
   **Request Header Transform Rule**:
   - Cocokkan dengan *Custom filter expression*: `http.host eq "api.oohara.dev"`.
   - Pilih **Set static**, nama header `X-Origin-Secret`, nilai dari langkah 1.
     *Set static* menimpa header yang dikirim client.
3. Setelah aturan aktif, isi `CLOUDFLARE_ORIGIN_SECRET` di Config Vars Heroku.
4. Periksa `https://api.oohara.dev/`: harus `200`. Jika `403`, hapus Config Var
   tersebut lalu periksa aturannya. Log server mencatat
   `Cloudflare request without a valid origin secret`.

Rotasi: isi `lama,baru` di Heroku, ganti nilai di Cloudflare, lalu sisakan `baru`.
Rahasia ini sama sensitifnya dengan `API_KEYS`; jangan simpan di Git.

## Migrasi cookies

### Opsi A (disarankan): home helper

Satu URL home helper (`deploy/home-helper/`) melayani lirik dan cookies YouTube
lewat Tailscale. Isi Config Vars `HOME_HELPER_URL`, `HOME_HELPER_TOKEN`, dan
`TAILSCALE_AUTHKEY` (lihat `deploy/home-helper/heroku.env.example`); kosongkan
`YTDLP_COOKIES_BASE64`.

Hararest mengambil `GET /cookies` saat startup, setiap 30 menit, dan langsung
ketika yt-dlp mendapat "confirm you're not a bot"/HTTP 403 (maksimal sekali per
menit, lalu mencoba ulang satu kali). Cookie disimpan di `/tmp` dengan izin
`0600` dan tidak pernah dicatat di log. Jika helper offline, yt-dlp tetap
berjalan dengan cookie terakhir atau tanpa cookie.

Ketika `yt-dlp` memperbarui isi cookie, Hararest mengirim balik (`PUT /cookies`)
setelah jeda 15 detik (dan saat shutdown `SIGTERM`/`SIGINT`) memakai `If-Match`
ETag selama sesi login YouTube (`LOGIN_INFO` dan `__Secure-3PAPISID`) masih
aktif. Salinan yang sudah kehilangan login tidak dikirim balik; Hararest
mengambil lagi salinan dari rumah pada pengambilan berikutnya. Jika ada cookie
baru yang diunggah manual di home server, helper menolak dengan `412` dan
Hararest mengambil salinan terbaru tersebut alih-alih menimpanya. Jedanya pendek
karena Heroku menghentikan Tailscale bersamaan dengan Hararest, sehingga kiriman
saat shutdown di sana tidak sampai ke rumah.

Untuk mengganti cookie cukup unggah ke home server, tanpa restart dyno:

```bash
deploy/home-helper/push-cookies.sh cookies/yt-dlp_cookies.txt
```

### Video dan foto Facebook yang butuh login

Video yang dibatasi umur dan sebagian postingan tidak bisa dibuka tanpa akun.
Hararest membaca halaman publik dulu. Kalau itu tidak cukup (termasuk album lebih
dari lima foto), home helper (`POST /facebook`) mengulang pencarian dengan akun
Facebook yang cookies-nya **hanya tersimpan di home server**. Yang kembali ke
Heroku hanya link media. Tidak ada Config Var tambahan; `HOME_HELPER_URL` dan
`HOME_HELPER_TOKEN` cukup. Jika helper mati, user mendapat pesan bahwa video
dibatasi, dan media publik tetap berjalan.

Halaman Facebook juga memuat postingan lain dan komentar. Hanya media milik
postingan pada link yang dikembalikan; aturannya ada di `go/internal/facebook` dan
`server.py`, dan keduanya harus tetap sama.

Pakai akun **terpisah** yang sudah terverifikasi dewasa: semua video dan foto yang bisa
dilihat akun itu bisa diunduh lewat bot. Pasang sekali di home server:

```bash
dir=.local/share/hararest-home-helper
scp deploy/home-helper/server.py ihsan@192.168.0.5:$dir/
scp deploy/home-helper/*.service deploy/home-helper/*.timer ihsan@192.168.0.5:.config/systemd/user/
deploy/home-helper/push-cookies.sh --facebook www.facebook.com_cookies.txt
ssh ihsan@192.168.0.5 "curl -fsSL -o $dir/yt-dlp https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp &&
  systemctl --user daemon-reload && systemctl --user enable --now hararest-yt-dlp-update.timer &&
  systemctl --user restart hararest-home-helper"
```

`hararest-yt-dlp-update.timer` memperbarui yt-dlp tiap minggu; versi lama sering
gagal membaca Facebook. Jika log Hararest menulis `Facebook home lookup failed`
dengan `cookies_unavailable` atau pesan login, ekspor ulang cookies lalu jalankan
`push-cookies.sh --facebook` lagi, tanpa restart.

### Bilibili

Bilibili menolak sebagian besar API dan halamannya (HTTP 412) untuk alamat pusat data
seperti Heroku, dengan atau tanpa cookie. Karena itu Hararest memintanya lewat home helper
(`POST /bilibili`). File video dan gambar tetap diunduh langsung, karena servernya
terbuka untuk semua alamat. `BILIBILI_SESSDATA` tetap disimpan di Config Vars;
helper hanya meneruskannya dan tidak menyimpan atau mencatatnya. Tidak ada Config Var
tambahan, tetapi helper versi lama belum mengenal endpoint ini:

```bash
scp deploy/home-helper/server.py ihsan@192.168.0.5:.local/share/hararest-home-helper/
ssh ihsan@192.168.0.5 systemctl --user restart hararest-home-helper
```

Jika helper mati atau belum diperbarui, Hararest bertanya langsung ke Bilibili dan
menulis `Bilibili home lookup failed` di log.

### Instagram

Instagram menolak alamat Heroku. Hararest mencoba skrip SnapInsta dulu, lalu home helper
(`POST /instagram`) membuka postingan publik itu dengan yt-dlp, **tanpa akun dan tanpa
cookies**. Yang kembali hanya link media di server Instagram; filenya diunduh langsung.
Tidak ada Config Var tambahan, tetapi helper versi lama belum mengenal endpoint ini.
Pasang dengan perintah yang sama seperti untuk Bilibili di atas.

Tautan dari tombol bagikan (`instagram.com/share/...`) punya kode sendiri. Helper mencari
postingan di baliknya, jadi tautan seperti itu hanya berfungsi selama helper hidup dan
versinya sudah mengenalnya. Profil dan story dijawab HTTP 400.

Satu pencarian berjalan dalam satu waktu dan makan sekitar 10 detik. Dua permintaan lain
boleh menunggu paling lama 15 detik; sisanya langsung dijawab "sedang sibuk".

Jika helper mati atau belum diperbarui, Hararest menjalankan yt-dlp sendiri dan menulis
`Instagram home lookup failed` di log. Cara itu biasanya ditolak. Pesan `redirected to
the login page` di log berarti Instagram meminta login: alamat rumah sedang dibatasi,
atau postingannya tidak publik.

### Opsi B: Config Var base64
File lokal dyno bersifat sementara. Mengunggah cookie ke satu dyno lewat terminal
tidak membuatnya tersedia setelah restart/deploy atau pada dyno lain. Cookie
tidak dimasukkan ke Git, build arguments, image Docker, atau GitHub Actions.

Untuk menyiapkan nilai Config Var tanpa mencetak cookie di log, jalankan di mesin
lokal (Linux):

```bash
umask 077
base64 -w 0 cookies/yt-dlp_cookies.txt > youtube.cookies.base64
```

Salin isi file tersebut melalui editor lokal ke `YTDLP_COOKIES_BASE64` di dashboard
Heroku. File `*.cookies.base64` sudah diabaikan Git dan konteks build Docker.
Hapus salinan sementara setelah selesai. Base64 adalah encoding, bukan enkripsi.
Gunakan ekspor cookies YouTube yang diperlukan saja, bukan seluruh cookie browser.
Total semua Config Vars Heroku dibatasi **64 KB**, termasuk nilai base64.

Saat aplikasi mulai, cookie divalidasi lalu ditulis ulang ke direktori privat
di `/tmp` dengan izin file `0600`. `YTDLP_COOKIES_BASE64` mengalahkan
`YTDLP_COOKIES_PATH`; jika kosong, metode file/mount Docker Compose tetap bekerja.
Nilai yang rusak membuat startup gagal dengan pesan tanpa isi cookie.

Saat cookie kedaluwarsa, ekspor ulang dan ganti Config Var. Heroku merestart dyno
setelah perubahan Config Vars, sehingga cookie baru dimuat tanpa build image.
Perubahan cookie yang dibuat yt-dlp selama runtime tidak disimpan kembali ke
Config Vars. Migrasi IP juga dapat memicu verifikasi upstream; cookie tidak
menjamin akses dari jaringan Heroku.

`BILIBILI_SESSDATA` tidak perlu base64 atau file; konfigurasi yang sama tetap
tersedia di setiap release. `INSTAGRAM_COOKIE_FILE` pada contoh `.env` lama
belum dibaca scraper Instagram saat ini, sehingga menyalinnya tidak mengaktifkan
login Instagram.

## Perbedaan dengan Docker Compose

- Heroku menjalankan image Hararest saja, bukan `compose.yml`. Layanan
  `bgutil-provider` perlu tetap dijalankan terpisah bila YouTube memerlukannya.
  Isi `YTDLP_POT_PROVIDER_URL` dengan alamat yang dapat dijangkau Heroku.
  Tanpa konfigurasi ini, tidak ada server PO token yang disediakan deployment.
- Log produksi dikirim ke stdout/stderr dan dibaca melalui `heroku logs --tail`.
- Kegagalan layanan sumber (`502`/`504`) dikirim ke klien sebagai `503`, karena
  Cloudflare mengganti isi `502` dan `504` dengan halamannya sendiri sehingga pesan
  kita hilang. Status aslinya ada di log aplikasi, di field `status`.
- Job, file hasil unduhan, dan sesi player masih lokal pada proses/dyno. Gunakan
  **satu dyno web**; restart/deploy menghilangkan job dan file yang belum diambil.
- Untuk ekstraksi YouTube yang lama, gunakan endpoint job agar tidak menunggu
  ekstraksi selesai dalam satu request HTTP Heroku.

Referensi: [Container Registry & Runtime](https://devcenter.heroku.com/articles/container-registry-and-runtime),
[Config Vars](https://devcenter.heroku.com/articles/config-vars).
