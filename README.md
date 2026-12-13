# ServerPulse

**Pantau dan kelola semua server rumahan & VPS-mu dari satu layar terminal.**

ServerPulse adalah dashboard terminal ringan (ala `btop` / `k9s`) untuk infrastruktur kecil, misalnya beberapa STB Armbian ditambah satu VPS. Kamu bisa melihat CPU, RAM, disk, jaringan, suhu, dan container Docker di semua node secara real-time, cukup dengan mengetik `serverpulse` dari laptop, atau dari HP lewat SSH.

```text
ServerPulse  ● home connected  ● vps connected                                     22:30:00
╭Nodes───────────────╮╭STB 1 · ubuntu 22.04 arm64 · up 1d 8h · 50°C─────────────────────╮
│▶● 1 STB 1         ││CPU     █░░░░░░░░░░░░░░░░░░░░░░░   1.4%  load 0.22 0.21 0.24 ▁▂▁│
│   cpu  1%  mem 56% ││RAM     ███████████████░░░░░░░░░░  55.8%  1004M / 1.8G            │
│ ● 2 STB 2          ││/       ███████████████████████░░  76.7%  5.0G / 6.5G             │
│ ● 3 STB 3          │╰──────────────────────────────────────────────────────────────────╯
│ ● 4 vps            │╭Containers  6/9 running · sort: name──────────────────────────────╮
│                    ││  NAME                 STATE     HEALTH     STATUS                 │
│                    ││▶ immich-postgres      running   unhealthy  Up 27 hours            │
│                    ││  immich-server        running   healthy    Up 27 hours            │
╰────────────────────╯╰──────────────────────────────────────────────────────────────────╯
1-9/[ ] node · tab panel · ↑↓ move · / filter · o sort · R reconnect · ? help · q quit
```

---

## Daftar Isi

1. [Fitur](#fitur)
2. [Cara Kerja](#cara-kerja)
3. [Kebutuhan](#kebutuhan)
4. [Instalasi Cepat](#instalasi-cepat)
5. [Memakai Dashboard](#memakai-dashboard)
6. [Contekan Perintah](#contekan-perintah)
7. [Shell Completion](#shell-completion)
8. [Rilis & Upgrade](#rilis--upgrade)
9. [Penyimpanan Data](#penyimpanan-data)
10. [Lokasi File](#lokasi-file)
11. [Troubleshooting](#troubleshooting)
12. [Keamanan](#keamanan)
13. [Untuk Developer](#untuk-developer)
14. [Roadmap](#roadmap)

---

## Fitur

- 📊 **Metrik real-time** tiap node: CPU (total & per core), load, RAM, swap, semua disk, kecepatan jaringan, uptime, dan suhu SoC — dilengkapi **sparkline** tren CPU & network 60 sampel terakhir.
- 🐳 **Daftar container Docker**: status, health (`healthy` / `unhealthy`), image, dan port. Bisa difilter dan diurutkan.
- ▶️ **Start / stop / restart container** langsung dari dashboard, dengan konfirmasi. Semua aksi tercatat di log audit server.
- 📜 **Log container real-time** (`l` di dashboard): follow, cari, filter stderr, termasuk container di worker lewat master.
- 🔍 **Perintah inspeksi CLI** (`ps`, `nodes`, `storage`, `logs`, `doctor`, `agent check`) untuk debugging cepat tanpa membuka dashboard.
- 💾 **Penyimpanan data yang ramah eMMC**: audit dan log agent bisa dipindah ke HDD/SSD USB, dibatasi ukurannya, dan tidak pernah jatuh ke eMMC saat drive tidak ter-mount. Tools `storage prune` & `storage migrate` untuk perawatan rutin.
- 🛠️ **Auto-Heal & Hardware Disk Guard**: agent mendeteksi dan memulihkan otomatis drive USB yang terlepas saat boot (mount → restart Docker), dengan circuit breaker `LATCHED_FAULT` untuk situasi kritis.
- 🖥️ **Satu dashboard untuk semua node**, dengan status ● online / ◐ stale / ○ offline.
- 🔁 **Tahan gangguan**:
  - Koneksi yang putus tersambung lagi sendiri.
  - Kalau server utama (master) mati, dashboard otomatis membaca node lain secara langsung.
- 📱 **Bisa dipakai dari HP**: tampilan menyesuaikan lebar layar, sampai 40 kolom.
- ⚙️ **Instalasi satu perintah**: binary memasang dirinya sendiri, termasuk user, config, dan service systemd.
- 🔒 **Aman**: hanya bisa diakses lewat Tailscale, memakai token, dan token disimpan dalam bentuk hash.
- 💡 **Shell completion**: dukungan tab-complete untuk bash, zsh, fish, dan PowerShell — nama node dan format `node/container` terisi otomatis dari cache lokal.

---

## Cara Kerja

```text
          Laptop / HP (via SSH)
          ┌──────────────────┐
          │   serverpulse   │  ← dashboard
          └───┬──────────┬───┘
              │          │        semua lewat Tailscale (terenkripsi)
              ▼          ▼
     ┌──────────────┐  ┌──────────────┐
     │ STB 1       │  │ VPS          │
     │ (master)    │  │ (worker)     │
     └──┬────────┬──┘  └──────────────┘
        │        │  master mengumpulkan data dari worker
        ▼        ▼
   ┌────────┐ ┌────────┐
   │ STB 2  │ │ STB 3  │
   │(worker)│ │(worker)│
   └────────┘ └────────┘
```

- **Satu program saja: `serverpulse`.** Di server, program ini berjalan di latar belakang sebagai **agent** yang mengumpulkan data. Di laptop, program yang sama dipakai untuk membuka **dashboard**.
- **Master** (misalnya STB 1) mengumpulkan data dari **worker** di rumah (STB 2 dan STB 3), jadi laptop cukup terhubung ke satu alamat.
- **VPS** berdiri sendiri. Dashboard terhubung langsung ke VPS, supaya VPS tetap terpantau walaupun internet rumah putus.
- Kalau master mati, dashboard menampilkan banner kuning **`MASTER DOWN — direct mode`** dan membaca STB 2/3 secara langsung. Setelah master hidup lagi, semuanya kembali normal dengan sendirinya.

---

## Kebutuhan

| | Server (STB / VPS) | Laptop |
| --- | --- | --- |
| OS | Linux dengan **systemd** (Armbian, Ubuntu, Debian, …) | Windows, macOS, atau Linux |
| Arsitektur | `arm64` (STB) atau `amd64` (VPS) | apa saja |
| Jaringan | **Tailscale** terpasang dan login | **Tailscale** terpasang dan login |
| Docker | Opsional; tanpa Docker, panel container kosong | Tidak perlu |

Untuk membangun binary dari source, kamu butuh [Go 1.26+](https://go.dev/dl/) dan [Task](https://taskfile.dev):
`go install github.com/go-task/task/v3/cmd/task@latest`

---

## Instalasi Cepat

Contoh di bawah memakai **STB 1 sebagai master**, **STB 2 dan STB 3 sebagai worker**, dan **satu VPS**. Ganti alamat node sesuai perangkatmu. Nama seperti `stb-1` adalah nama Tailscale (MagicDNS); cek dengan `tailscale status`. Kalau MagicDNS mati, pakai IP `100.x.x.x`.

> 💡 **Cara termudah (langsung dari GitHub Releases):** cukup jalankan satu perintah di Armbian / VPS tanpa perlu build atau `scp` dari laptop. Kalau ingin build sendiri dari source, buka bagian [Untuk Developer](#untuk-developer).

### Langkah 1: Pasang master (STB 1 - Armbian `arm64`)

Di **STB 1**, jalankan installer otomatis (deteksi arsitektur, verifikasi SHA-256, lalu menjalankan `agent install`):

```bash
curl -fsSL https://raw.githubusercontent.com/Secret-Forest-Production/ServerPulse/main/scripts/install.sh | \
  sudo bash -s -- --agent --node-id stb-1 --mode master
```

Installer akan memasang binary ke `/usr/local/bin/serverpulse`, membuat config + unit systemd, menyalakan service, lalu mencetak:

- 🔑 **Token akses** (`spk_…`). **Simpan baik-baik**, misalnya di password manager. Token ini **hanya ditampilkan sekali** dan dipakai laptop untuk masuk.
- Perintah siap-salin untuk memasang node berikutnya.

### Langkah 2: Tambahkan worker (STB 2 dan STB 3)

Di **STB 1**, daftarkan worker-nya:

```bash
sudo serverpulse agent worker add stb-2=stb-2:7443
```

Perintah ini mencetak **token hash** & **cluster token hash**. Lalu di **STB 2**, jalankan installer satu baris dengan hash tersebut:

```bash
curl -fsSL https://raw.githubusercontent.com/Secret-Forest-Production/ServerPulse/main/scripts/install.sh | \
  sudo bash -s -- --agent --node-id stb-2 --mode worker \
  --token-name admin --token-scope admin --token-hash <hash> \
  --cluster-token-hash <hash> --yes
```

Ulangi untuk STB 3 (`worker add stb-3=stb-3:7443`).

> 💡 Kalau worker **sudah terpasang sebelumnya**, cukup jalankan perintah `sudo serverpulse agent cluster join --cluster-token-hash <hash>` yang juga dicetak oleh `worker add`.

### Langkah 3: Pasang VPS (opsional - `amd64`)

VPS dipasang sebagai worker yang **berdiri sendiri**, tidak didaftarkan ke master. Script installer otomatis mendeteksi `amd64`. Isi `--token-hash` dengan hash yang sama seperti di STB, supaya token akses yang sama bisa dipakai:

```bash
curl -fsSL https://raw.githubusercontent.com/Secret-Forest-Production/ServerPulse/main/scripts/install.sh | \
  sudo bash -s -- --agent --node-id vps --mode worker --token-hash <hash> --yes
```

Hash tokenmu bisa dilihat di STB 1 dengan `sudo grep sha256 /etc/serverpulse/agent.yaml`.

### Langkah 4: Pasang CLI & buka dashboard (di laptop)

- **Linux / macOS:**
  ```bash
  curl -fsSL https://raw.githubusercontent.com/Secret-Forest-Production/ServerPulse/main/scripts/install.sh | bash
  serverpulse config init
  ```
- **Windows:** unduh arsip `serverpulse_<versi>_windows_amd64.zip` dari [GitHub Releases](https://github.com/Secret-Forest-Production/ServerPulse/releases/latest) (atau build via `task build`), ekstrak `serverpulse.exe` ke folder di `PATH`, lalu jalankan:
  ```powershell
  serverpulse config init
  ```

Jawab pertanyaannya:

| Pertanyaan | Contoh jawaban |
| --- | --- |
| Master address | `stb-1:7443` |
| VPS address | `vps:7443` (atau Enter untuk lewati) |
| Access token | tempel token `spk_…` (tidak terlihat saat diketik, memang disengaja) |

Kalau semuanya ✓, buka dashboard:

```powershell
serverpulse
```

🎉 Selesai. STB 1, 2, 3 (lewat master) dan VPS akan tampil di sidebar.

### Membuka dashboard langsung dari server (misalnya lewat SSH dari HP)

Binary-nya sudah ada di setiap node, jadi cukup buat config CLI bersama di node itu:

```bash
sudo serverpulse config init --system     # config bersama: /etc/serverpulse/cli.yaml
sudo usermod -aG serverpulse $USER        # izinkan user-mu membacanya (lalu logout & login lagi)
serverpulse
```

Sebaiknya lakukan ini di **minimal 2 node selain STB 1** (misalnya STB 2 dan VPS), supaya kamu tetap punya akses saat STB 1 mati.

---

## Memakai Dashboard

### Tombol

| Tombol | Fungsi |
| --- | --- |
| `1` – `9` | Pilih node |
| `[` / `]` | Node sebelumnya / berikutnya |
| `Tab` / `Shift+Tab` | Pindah panel (node → resource → container) |
| `↑` `↓` atau `j` `k` | Gerak di panel yang aktif |
| `PgUp` `PgDn` / `g` `G` | Lompat di daftar container |
| `/` | Filter container berdasarkan nama atau image (`Esc` untuk hapus filter) |
| `o` | Ganti urutan: nama → state (bermasalah di atas) → image |
| `s` / `x` / `r` | **Start** / **stop** / **restart** container terpilih (stop & restart minta konfirmasi `y`) |
| `l` / `Enter` | Buka **log** container terpilih (lihat tabel di bawah) |
| `R` | Sambungkan ulang semua koneksi sekarang |
| `?` | Bantuan |
| `q` | Keluar |

Di dalam log viewer:

| Tombol | Fungsi |
| --- | --- |
| `f` | Follow on/off. Setelah stream selesai, `f` membuka stream baru |
| `↑` `↓` / `j` `k`, `PgUp` `PgDn` | Scroll (follow dijeda; kembali ke bawah = follow lagi) |
| `g` / `G` | Baris terlama / baris terbaru + follow |
| `/` lalu `n` / `N` | Cari; hasil lebih lama / lebih baru |
| `w` / `t` / `e` / `c` | Wrap / timestamp / stderr saja / bersihkan layar |
| `Esc` / `q` | Kembali ke dashboard |

### Arti tanda

| Tanda | Arti |
| --- | --- |
| ● hijau | Online, data segar |
| ◐ kuning | Stale: tidak ada data baru lebih dari ~6 detik |
| ○ merah | Offline: tidak ada data lebih dari 30 detik, atau koneksi putus |
| `direct` di samping node | Data diambil langsung dari node itu karena master sedang mati |
| ⚠ di samping node, `⚠ outdated` di judul | Agent di node itu lebih tua dari CLI-mu. Fitur baru (mis. log) bisa gagal di sana; update node tersebut |
| `⚠ api v2≠v1` di baris atas | Endpoint memakai versi API berbeda dari CLI. Samakan versinya |
| `STORE` di panel resource | Penyimpanan data agent: pemakaian / kuota dan state (`OK`, `LOW SPACE`, `QUOTA`, `UNAVAILABLE`, `ERROR`) |
| ⚠ merah di samping node | Penyimpanan data node itu bermasalah (drive tidak ter-mount, disk hampir penuh, tidak bisa ditulis) |
| Bar hijau / kuning / merah | Pemakaian < 70 % / 70–89 % / ≥ 90 % |
| Suhu hijau / kuning / merah | < 60 °C / 60–74 °C / ≥ 75 °C |

### Tampilan menyesuaikan layar

| Lebar terminal | Tampilan |
| --- | --- |
| ≥ 100 kolom | Sidebar node di kiri, resource dan container di kanan |
| 80–99 kolom | Node jadi tab di atas |
| < 80 kolom (HP) | Satu panel per layar; pindah panel dengan `Tab` |

---

## Contekan Perintah

### Di laptop (atau node mana pun): dashboard & client

| Perintah | Fungsi |
| --- | --- |
| `serverpulse` | Buka dashboard |
| `serverpulse status` | Ringkasan semua node, sekali tampil (`-o json` untuk script) |
| `serverpulse nodes` | Daftar node dan status koneksi |
| `serverpulse ps NODE [--all]` | Daftar container di node tertentu |
| `serverpulse logs NODE/CONTAINER` | Stream log container (`--follow`, `--tail`, `--since`) |
| `serverpulse start\|stop\|restart NODE/CONTAINER` | Aksi container dari CLI (bukan TUI) |
| `serverpulse doctor` | Periksa reachability, latensi, auth scope, dan versi semua node |
| `serverpulse heal NODE` | Picu heal manual di node tertentu (bisa di-proxy Master → Worker) |
| `serverpulse config init` | Buat config baru (tanya alamat dan token, lalu tes koneksi) |
| `serverpulse config add NAMA=HOST[:PORT]` | Tambah endpoint (koneksi dites dulu; port default 7443) |
| `serverpulse config remove NAMA` | Hapus endpoint |
| `serverpulse config list` | Lihat daftar endpoint |
| `serverpulse config validate` | Cek apakah config valid |
| `serverpulse config path` | Lihat file config mana yang dipakai |
| `serverpulse version` | Versi CLI dan versi agent di setiap node (`--local` = versi CLI saja) |
| `serverpulse upgrade [--check] [--version vX.Y.Z]` | Update binary CLI dari GitHub Releases (`--check` = cek versi saja) |
| `serverpulse completion bash\|zsh\|fish\|powershell` | Cetak skrip shell completion (lihat bagian [Shell Completion](#shell-completion)) |

### Di server: agent

| Perintah | Fungsi |
| --- | --- |
| `sudo ./serverpulse agent install` | Pasang atau **update** agent (config lama tetap dipakai) |
| `sudo serverpulse agent upgrade [--check] [--dry-run]` | Unduh release terbaru dari GitHub, verifikasi SHA-256, dan upgrade agent otomatis |
| `sudo serverpulse agent uninstall [--purge]` | Copot agent (`--purge` juga menghapus config, data, dan binary) |
| `sudo serverpulse agent worker add ID=HOST[:PORT]` | (master) Tambah worker |
| `sudo serverpulse agent worker remove ID` | (master) Hapus worker |
| `sudo serverpulse agent worker list` | (master) Daftar worker |
| `sudo serverpulse agent cluster join --cluster-token-hash H` | (worker) Izinkan master mengambil data dari node ini |
| `sudo serverpulse agent cluster show-hash` | (master) Tampilkan hash untuk join worker baru |
| `serverpulse agent token new --name X --scope read\|admin` | Buat token akses baru |
| `sudo serverpulse agent storage init --path DIR` | Pindahkan data agent ke DIR (mis. HDD USB), lalu restart |
| `sudo serverpulse agent storage status` | Lokasi, pemakaian, kuota, dan state penyimpanan |
| `sudo serverpulse agent storage prune [--category C] [--older-than 30d] [--dry-run]` | Bersihkan file log rotasi lama |
| `sudo serverpulse agent storage migrate --from DIR --to DIR [--dry-run]` | Pindahkan isi data_dir ke lokasi baru |
| `sudo serverpulse agent heal [--dry-run] [-o json]` | Picu remediasi disk secara manual di node ini |
| `sudo serverpulse agent check` | Cek lokal: config, Tailscale, Docker socket, storage, suhu |
| `sudo -u serverpulse serverpulse agent config validate` | Cek config agent |
| `systemctl status serverpulse-agent` | Status service |
| `journalctl -u serverpulse-agent -f` | Lihat log agent |

### Kode keluar (untuk script)

| Kode | Arti |
| --- | --- |
| `0` | Sukses |
| `1` | Error umum |
| `2` | Cara pakai salah / config tidak valid |
| `3` | Token ditolak |
| `4` | Server tidak bisa dihubungi |
| `5` | Node / container tidak ditemukan |
| `6` | Tidak diizinkan (scope token kurang) |
| `7` | Penyimpanan bermasalah (drive tidak ter-mount, tidak bisa ditulis) |

---

## Shell Completion

Aktifkan tab-complete nama node dan format `node/container` di shell-mu:

```bash
# Bash (~/.bashrc)
source <(serverpulse completion bash)

# Zsh (~/.zshrc)
source <(serverpulse completion zsh)

# Fish (~/.config/fish/config.fish)
serverpulse completion fish | source
```

```powershell
# PowerShell (profile.ps1)
serverpulse completion powershell | Out-String | Invoke-Expression
```

Setelah diaktifkan, perintah seperti `serverpulse ps <TAB>`, `serverpulse logs <TAB>`, dan `serverpulse restart <TAB>` akan menampilkan saran dari cache node lokal — tanpa membuka koneksi ke server.

---

## Rilis & Upgrade

### Nomor versi

ServerPulse memakai [SemVer](https://semver.org/lang/id/), dengan tag git `vMAYOR.MINOR.PATCH`:

| Naik | Kapan | Contoh |
| --- | --- | --- |
| MINOR | Ada fitur baru, RPC baru, atau key config baru | `v0.2.0` → `v0.3.0` |
| PATCH | Hanya perbaikan bug | `v0.3.0` → `v0.3.1` |
| MAYOR | `v1.0.0` saat M4 selesai; setelah itu hanya untuk perubahan yang tidak kompatibel | |

Versi tertanam otomatis saat build lewat `task build*` (dari `git describe`):

| Versi | Artinya |
| --- | --- |
| `v0.2.0` | Tepat di tag `v0.2.0` |
| `v0.2.0-3-gabc1234` | 3 commit setelah `v0.2.0` (commit `abc1234`) |
| `…-dirty` | Ada perubahan yang belum di-commit |
| `dev` | Build lewat `go run` / `go build` biasa. Tidak pernah dianggap "outdated" |

Versi API (`api v1`) terpisah dari versi aplikasi. Proto hanya boleh *bertambah* di dalam `v1`, jadi agent lama dan CLI baru tetap bisa bicara; hanya fitur yang belum dikenal agent lama yang gagal, dengan pesan *"the agent is too old for this feature"*.

### Membuat rilis

Rilis ke GitHub Releases berjalan otomatis lewat GitHub Actions + GoReleaser saat tag `v*` di-push:

```powershell
# Setelah semua perubahan di-commit & push ke main
git tag v0.4.0
git push origin v0.4.0
```

GitHub Actions akan menjalankan test, membangun binary untuk `linux/arm64`, `linux/amd64`, `darwin/arm64`, `darwin/amd64`, dan `windows/amd64` beserta `checksums.txt`, lalu mempublikasikannya ke GitHub Releases.

Untuk uji coba build GoReleaser di lokal sebelum push tag:

```powershell
task release:dry-run
```

### Upgrade node

Urutannya: **worker dulu, lalu master, lalu VPS dan CLI.** Master baru akan meneruskan fitur baru ke worker; kalau worker masih lama, fitur itu gagal di sana.

**Cara otomatis (dari GitHub Releases):**

```bash
# Di setiap node server (worker dulu, baru master)
sudo serverpulse agent upgrade --check   # opsional: cek apakah ada versi baru
sudo serverpulse agent upgrade           # unduh, verifikasi SHA-256, install & restart service
```

```powershell
# Di laptop / workstation (CLI)
serverpulse upgrade
```

`agent upgrade` mengunduh release terbaru sesuai arsitektur node, memverifikasi SHA-256 terhadap `checksums.txt`, lalu menjalankan installer binary baru dengan `--yes` sehingga **config `/etc/serverpulse/agent.yaml` tetap dipertahankan**.

**Cara manual (lewat `scp` / script):**

Jika server belum punya binary dengan fitur `upgrade` atau ingin upgrade lewat `scripts/install.sh`:

```bash
curl -fsSL https://raw.githubusercontent.com/Secret-Forest-Production/ServerPulse/main/scripts/install.sh | \
  sudo bash -s -- --agent --yes
```

Ulangi untuk setiap node. Setelah selesai, cek dari laptop:

```text
$ serverpulse version
serverpulse v0.2.0 (commit abc1234, built 2026-11-01T20:00:00+07:00, go1.26.0, windows/amd64, api v1)

NODE   AGENT   VIA
stb-1  v0.2.0  home
stb-2  v0.2.0  home
stb-3  v0.1.0  home  ⚠ older than this CLI
vps    v0.2.0  vps
```

Node yang ditandai `⚠` belum di-upgrade. Tanda yang sama muncul di dashboard.

---

## Penyimpanan Data

Agent menyimpan beberapa hal ke disk:

| Kategori | Isi | Default |
| --- | --- | --- |
| `audit` | Catatan setiap start/stop/restart dan setiap pembukaan log container (siapa, kapan, container apa) | aktif, maks 128 MB, disimpan 90 hari |
| `logs` | Log agent sendiri ke file (selain journald), kalau `log.output: file` atau `both` | mati |
| `state` | Data terakhir tiap worker, supaya dashboard langsung terisi setelah master restart | aktif |

Semuanya ada di `/var/lib/serverpulse` (eMMC). File dirotasi tiap 10 MB lalu dikompres gzip, dan total ukurannya tidak pernah melewati `max_size` (default 512 MB).

### Memindahkan ke HDD/SSD USB (disarankan untuk STB)

eMMC STB kecil dan bisa aus. Pindahkan data ke drive eksternal dengan satu perintah. Pakai **folder di dalam drive**, bukan titik mount-nya langsung:

```bash
sudo serverpulse agent storage init --path /mnt/hdd/serverpulse
sudo serverpulse agent storage status
```

Perintah itu:
1. membuat folder dan file penanda `.serverpulse-storage`;
2. mengizinkan service menulis ke sana (drop-in systemd);
3. mengubah `storage.data_dir` di `agent.yaml`, dan menyalakan `require_mount` kalau folder itu ada di drive lain;
4. me-restart agent.

Data lama di `/var/lib/serverpulse` tidak dipindahkan. Perintah itu mencetak cara menyalinnya kalau ada.

### Membersihkan dan memindahkan data

```bash
# Hapus file log rotasi yang lebih tua dari 30 hari (dry-run dulu)
sudo serverpulse agent storage prune --older-than 30d --dry-run
sudo serverpulse agent storage prune --older-than 30d

# Pindahkan seluruh data ke drive baru (misalnya SSD baru)
sudo serverpulse agent storage migrate --from /mnt/hdd/serverpulse --to /mnt/ssd/serverpulse --dry-run
sudo serverpulse agent storage migrate --from /mnt/hdd/serverpulse --to /mnt/ssd/serverpulse
```

`prune` menghapus file log rotasi lama; file aktif dan kategori `state` tidak pernah disentuh. `migrate` menyalin data dengan verifikasi SHA-256 dan menolak jika agent masih aktif menulis ke direktori tersebut.

**Kalau drive tidak ter-mount** (dicabut, gagal mount saat boot), agent tetap jalan normal: monitoring, aksi, dan log container tetap bisa dipakai. Agent **tidak menulis apa pun** ke folder mount yang kosong di eMMC. Data ditahan di RAM (maks 8 MB) dan ditulis begitu drive kembali. Agent mengecek ulang tiap 30 detik; `sudo systemctl kill -s HUP serverpulse-agent` memaksa cek sekarang. Di dashboard, node itu ditandai ⚠ merah dan baris `STORE` menampilkan `UNAVAILABLE`.

Pengaturan lain (kuota, retensi, lokasi per kategori) ada di bagian `storage:` pada `agent.yaml`; lihat `prd.md` §9.1.

---

## Lokasi File

| File | Isi |
| --- | --- |
| `/usr/local/bin/serverpulse` | Program (di server) |
| `/etc/serverpulse/agent.yaml` | Config agent. Ada komentar penjelasan di dalamnya. |
| `/etc/systemd/system/serverpulse-agent.service` | Service systemd |
| `/etc/systemd/system/serverpulse-agent.service.d/storage.conf` | Izin menulis ke folder data di luar `/var/lib/serverpulse` (dibuat oleh `storage init`) |
| `/var/lib/serverpulse/` | Data agent: `audit/`, `logs/`, `state/` (atau folder yang diset dengan `storage init`) |
| `/etc/serverpulse/cli.yaml` | Config dashboard bersama di server (kalau dibuat dengan `--system`) |
| `~/.config/serverpulse/config.yaml` | Config dashboard (Linux/macOS) |
| `%APPDATA%\serverpulse\config.yaml` | Config dashboard (Windows) |
| `…/serverpulse/nodes.json` di folder cache | Daftar alamat worker untuk fallback (dibuat otomatis) |

---

## Troubleshooting

<details>
<summary><b>Dashboard: <code>token rejected</code></b></summary>

Token di config laptop tidak cocok dengan hash di `agent.yaml` server. Cek token di `serverpulse config path`. Kalau token hilang, buat yang baru di server:

```bash
serverpulse agent token new --name laptop --scope admin
```

Tambahkan potongan YAML yang dicetak ke `auth.tokens` di `/etc/serverpulse/agent.yaml` **semua node**, lalu `sudo systemctl restart serverpulse-agent`.
</details>

<details>
<summary><b>Dashboard: <code>connection refused</code></b></summary>

Agent tidak berjalan, atau port-nya salah. Di server, cek:

```bash
systemctl status serverpulse-agent
journalctl -u serverpulse-agent -n 30 --no-pager
```
</details>

<details>
<summary><b>Dashboard: <code>unknown host</code> atau <code>no route to host</code></b></summary>

- Pastikan Tailscale aktif di laptop **dan** di server (`tailscale status`).
- Kalau MagicDNS mati, pakai IP Tailscale (`100.x.x.x:7443`) sebagai pengganti nama.
</details>

<details>
<summary><b>Config agent: <code>the file starts with a list item</code></b></summary>

Potongan token (`- name: … sha256: …`) tertempel di paling atas file. Potongan itu harus berada **di bawah** `auth:` → `tokens:`. Cara termudah: jalankan ulang installer dengan `--force` untuk membuat config baru. Token baru akan dibuat kecuali kamu memberi `--token-hash`.
</details>

<details>
<summary><b>Disk eksternal tidak muncul, log berisi <code>permission denied</code></b></summary>

Drive yang di-mount otomatis (misalnya oleh `devmon` di `/media/devmon/…`) sering tidak bisa dibaca user lain. Beri izin "lewat" ke folder induknya:

```bash
sudo apt install -y acl
sudo setfacl -m u:serverpulse:x /media/devmon
```
</details>

<details>
<summary><b>Panel container kosong atau berisi <code>Docker: …</code></b></summary>

User `serverpulse` harus masuk grup `docker`. Installer sudah mengaturnya kalau grup `docker` ada saat instalasi. Kalau Docker baru dipasang setelahnya:

```bash
sudo usermod -aG docker serverpulse
sudo systemctl restart serverpulse-agent
```
</details>

<details>
<summary><b>Agent gagal start setelah reboot</b></summary>

Agent menunggu sampai 2 menit sampai Tailscale siap. Kalau lebih lama dari itu, cek `systemctl status tailscaled`.
</details>

<details>
<summary><b>Worker muncul OFFLINE dengan <code>cluster token rejected</code></b></summary>

Worker belum mengizinkan master. Di master jalankan `sudo serverpulse agent cluster show-hash`, lalu di worker jalankan `sudo serverpulse agent cluster join --cluster-token-hash <hash>`.
</details>

---

## Keamanan

- **Hanya lewat Tailscale.** Agent hanya mendengarkan di IP Tailscale dan menolak koneksi dari jaringan lain. Port `7443` **tidak perlu** dibuka di router maupun firewall VPS.
- **Token.**
  - Server hanya menyimpan **hash** token, bukan token aslinya.
  - Ada dua level akses: `read` hanya bisa melihat, `admin` juga bisa start/stop/restart container.
  - Container yang tidak boleh dimatikan dari dashboard (misalnya `tailscale`) didaftarkan di `actions.protected_containers` pada `agent.yaml`. Untuk mematikan semua aksi di satu node, set `actions.read_only: true`.
  - Setiap aksi tercatat di log server: `journalctl -u serverpulse-agent | grep audit`.
  - Jangan menyimpan token di folder proyek atau menaruhnya di git.
- **Agent tidak berjalan sebagai root.** Agent memakai user khusus `serverpulse`. Perlu diingat bahwa akses ke Docker setara dengan akses root, jadi jaga token `admin` dengan baik.
- **Tambahan opsional:** batasi akses port `7443` lewat **Tailscale ACL**, supaya hanya laptopmu dan STB 1 yang boleh terhubung.

---

## Untuk Developer

| Dokumen | Isi |
| --- | --- |
| [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) | Cara kode saling terhubung, plus resep menambah metrik, RPC, config, dan command |
| [`prd.md`](prd.md) | Kebutuhan produk lengkap (sumber kebenaran) |
| [`proto/serverpulse/v1/pulse.proto`](proto/serverpulse/v1/pulse.proto) | Kontrak API gRPC |
| [`CLAUDE.md`](CLAUDE.md) | Konvensi proyek |

```powershell
task test          # jalankan semua test
task proto         # generate ulang kode dari proto
task build         # build untuk laptop (versi diambil otomatis dari git)
task dev:agent     # coba agent di laptop (127.0.0.1:17443, config dibuat otomatis di .dev/)
task dev:tui       # dashboard ke agent itu (terminal lain)
task dev:reset     # buat ulang config & token dev
```

---

## Roadmap

| Milestone | Isi | Status |
| --- | --- | --- |
| **M1** | Agent, dashboard, instalasi satu perintah | ✅ Selesai |
| **M2** | Master mengumpulkan data worker, fallback otomatis saat master mati | ✅ Selesai |
| **M3** | Start / stop / restart container, log viewer real-time, pengaturan lokasi penyimpanan data | ✅ Selesai |
| **M4** | Inspeksi CLI (`ps`, `nodes`, `storage`), container lifecycle CLI, diagnostik (`doctor`, `agent check`), Auto-Heal & Hardware Disk Guard, storage tooling (`prune`, `migrate`), shell completion, sparkline history di TUI | ✅ Selesai |
