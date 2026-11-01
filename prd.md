# Product Requirement Document (PRD)

## Project Name: ServerPulse CLI (Multi-Node Terminal Management Tool)

| Field | Value |
| --- | --- |
| Versi Dokumen | 2.4 (gRPC + Tailscale-only + fallback + container logs + configurable storage + single binary + self-installing agent) |
| Tanggal | 2026-10-31 |
| Status | Ready for implementation |

---

## 1. Executive Summary & Product Vision

**Vision:** Menyediakan CLI / TUI dashboard yang ultra-ringan, estetik, dan interaktif untuk memantau dan mengelola infrastruktur hybrid (**3 STB Home Server arm64** + **1 VPS**) langsung dari terminal tanpa overhead GUI desktop/browser.

Sistem menggunakan pendekatan **Master-Worker Aggregator** dengan **gRPC** di semua jalur, dan seluruh trafik berjalan di atas jaringan **Tailscale** yang sudah terpasang di semua perangkat. Semuanya didistribusikan sebagai **satu binary `serverpulse`** yang berperan sebagai agent maupun CLI:

* **Agent (`serverpulse agent run`):** Daemon yang berjalan di background tiap node (via systemd), dengan mode `master` atau `worker`. STB 1 bertindak sebagai **Master Aggregator** yang berlangganan (*subscribe*) stream data dari STB 2 & STB 3.
* **CLI Client (`serverpulse`, Go + Bubbletea):** Mode default binary yang sama. Bisa dijalankan di laptop **maupun langsung di node mana pun** (mis. lewat SSH dari HP). CLI membuka stream gRPC ke **Master STB** dan **VPS** (langsung), lalu menampilkannya sebagai dashboard interaktif ala `btop`/`k9s`. Jika Master mati, CLI otomatis beralih ke **mode direct** ke masing-masing worker.

### 1.1 Goals

1. Melihat kesehatan seluruh node (4 node) dalam satu layar, dengan latensi update ≤ 3 detik.
2. Melakukan aksi container dasar (start/stop/restart) dan **membaca log container** di node mana pun tanpa SSH manual.
3. Tetap bisa memantau STB 2 & STB 3 walaupun Master (STB 1) mati.
4. Agent cukup ringan untuk STB arm64 tanpa mengganggu workload utama.

### 1.2 Non-Goals

* Bukan pengganti Prometheus/Grafana — **tidak ada penyimpanan histori jangka panjang**.
* Bukan orchestrator (tidak ada deploy, scaling, compose management).
* Bukan multi-user/multi-tenant — pengguna tunggal (owner).
* **Tidak menargetkan HP/mobile.** Akses dari HP cukup lewat SSH ke salah satu host lalu menjalankan CLI di sana.

---

## 2. System Architecture

```text
+--------------------------------------------------------------------+
|                     ServerPulse CLI (TUI App)                      |
|               (Terminal Laptop / Station, any OS)                  |
+--------+-------------------------------+---------------------------+
         |  gRPC (HTTP/2) over Tailscale  |
         |  metadata: authorization: Bearer <token>
         |                                |
         | normal                         | normal (direct)
         v                                v
+-------------------------------+  +-------------------------------+
|  Home Server Master (STB 1)   |  |           VPS Agent           |
|  serverpulse agent (master)   |  |  serverpulse agent (worker)   |
|  100.x.x.11:7443              |  |  100.x.x.20:7443              |
|  collector lokal + aggregator |  |  collector lokal saja         |
+---------------+---------------+  +-------------------------------+
                |  gRPC over Tailscale
                |  Master = client, Worker = server
                |  WatchCluster / ContainerAction / StreamContainerLogs (proxy)
       +--------+---------+
       |                  |
       v                  v
+----------------+  +----------------+
| Worker STB 2   |  | Worker STB 3   |
| 100.x.x.12:7443|  | 100.x.x.13:7443|
+----------------+  +----------------+
       ^                  ^
       :                  :
       :..... fallback ...:........ CLI langsung ke worker saat Master down
```

### 2.1 Prinsip Desain

* **Satu binary, semua peran.** Node cukup memasang satu file `serverpulse`: systemd menjalankan `serverpulse agent run`, sementara user menjalankan `serverpulse` untuk TUI di node yang sama. Laptop memakai binary yang sama tanpa menjalankan agent.
* **Satu kontrak, semua node.** Setiap agent (master, worker, VPS) mengimplementasikan service gRPC yang **sama** (`PulseService`). Worker mengembalikan "cluster" berisi 1 node (dirinya sendiri); Master mengembalikan dirinya + seluruh worker. CLI memperlakukan Master, VPS, dan worker (saat fallback) secara seragam.
* **Push, bukan polling.** Data mengalir lewat **server-streaming RPC**. Polling hanya terjadi di dalam collector (sampling OS/Docker).
* **Routing berbasis `node_id`.** Aksi dan log stream dikirim ke endpoint yang "memiliki" node tersebut. Jika `node_id` milik worker, Master mem-*proxy* RPC ke worker.
* **Isolasi kegagalan.** Worker yang mati tidak boleh memblokir update node lain; Master yang mati tidak boleh menghilangkan visibilitas worker (fallback, §6.3).
* **Tailscale sebagai lapisan transport aman.** Enkripsi & autentikasi perangkat ditangani WireGuard/Tailscale; aplikasi menambahkan token ber-scope sebagai *defense in depth*.

### 2.2 Konektivitas Jaringan

Semua perangkat (3 STB, VPS, laptop) sudah tergabung di tailnet yang sama.

| Jalur | Mekanisme | Catatan |
| --- | --- | --- |
| CLI → Master STB | Tailscale IP / MagicDNS (`stb-1`) | Jalur utama untuk STB 1–3. |
| CLI → VPS | Tailscale IP / MagicDNS (`vps`), **langsung**, tidak lewat Master | VPS tidak bergantung pada internet rumah. |
| Master → Worker | Tailscale IP / MagicDNS | Di LAN yang sama Tailscale memakai koneksi peer-to-peer langsung, jadi overhead latensinya kecil, dan trafik tetap terenkripsi. |
| CLI → Worker (fallback) | Tailscale IP / MagicDNS | Alamat dipelajari dari `ListNodes` Master dan di-cache (§6.3). |

* Agent **hanya bind ke IP Tailscale** (`100.64.0.0/10` / `fd7a:115c:a1e0::/48`) atau loopback. Bind ke `0.0.0.0` atau IP publik ditolak kecuali `allow_non_tailscale_bind: true`.
* Port `7443` di VPS **tidak dibuka** di firewall publik.
* **Tailscale ACL** (direkomendasikan): hanya tag `tag:sp-client` (laptop) dan `tag:sp-master` (STB 1) yang boleh mengakses `tcp:7443` pada `tag:sp-node`.

---

## 3. Scope & Boundaries

* **In Scope:**
  1. **Single Binary `serverpulse`:** Satu executable berisi agent daemon (`serverpulse agent ...`, mode `master`/`worker`) dan CLI/TUI (`serverpulse` + subcommand lainnya).
  2. **gRPC API:** Kontrak Protobuf `serverpulse.v1` untuk telemetri, daftar container, aksi container, dan log container.
  3. **Metrics & Docker:** CPU, RAM, Swap, Disk, Network throughput, Load, Uptime, Suhu SoC (STB), serta list & status container Docker.
  4. **TUI Interactive Dashboard:** Navigasi penuh via keyboard.
  5. **Multi-Node Switching:** Navigasi cepat antar node; jumlah node dinamis.
  6. **Container Quick Actions:** Start / Stop / Restart dengan konfirmasi.
  7. **Container Log Viewer:** Tail + follow log container secara real-time, termasuk dari worker via Master.
  8. **Master Fallback:** CLI otomatis konek langsung ke worker saat Master tidak tersedia.
  9. **Security:** Bind Tailscale-only, token auth ber-scope, audit log aksi, sanitasi output log.
  10. **Packaging:** Satu binary per platform (`linux/arm64` STB, `linux/amd64` VPS, plus macOS/Windows untuk laptop). Binary **meng-install dirinya sendiri** (`serverpulse agent install`): user, config dari template, systemd unit, start, dan health check.
  11. **Configurable Storage:** Lokasi penyimpanan data aplikasi bisa dipindah dari eMMC internal ke storage eksternal, dengan kuota, rotasi, dan proteksi bila drive tidak ter-mount (§4.E).

* **Out of Scope:** Web UI, desktop GUI (Electron/Wails), aplikasi/target mobile, SSH terminal emulator bawaan, `docker exec`/shell ke container, manajemen image/volume/network, histori metrik persisten, alerting (lihat Future Work §14).

---

## 4. Detailed Feature Requirements

### A. Agent Feature (Go Daemon)

| Req ID | Module | Description | Priority |
| --- | --- | --- | --- |
| **AGT-01** | System Telemetry | CPU % (total & per-core), Load avg, Memory & Swap, Disk usage per mount (filter tmpfs/overlay/squashfs), Network throughput **rx/tx bytes/s** (dari delta counter antar sampel), Uptime via `gopsutil`. | P0 |
| **AGT-02** | Docker Inspection | Daftar container (ID, Name, Image, State, Status text, Health, Created, Ports) via Docker SDK, **termasuk container yang berhenti** (`All: true`). | P0 |
| **AGT-03** | Container Resource Stats | CPU % & memori per container dengan interval terpisah (default 10 s), di-cache, konkurensi maks 4. Bisa dimatikan via config. | P1 |
| **AGT-04** | Thermal Sensor | Suhu SoC dari `/sys/class/thermal/thermal_zone*/temp` (STB arm64). Field opsional; kosong jika tidak tersedia (mis. VPS). | P1 |
| **AGT-05** | Aggregator Mode | Master membuka stream `WatchCluster` ke tiap worker (goroutine independen), menyimpan snapshot terakhir per node, menggabungkannya menjadi satu `ClusterSnapshot`. | P0 |
| **AGT-06** | Node Health State | Master menandai node `ONLINE` / `STALE` / `OFFLINE` berdasarkan waktu terima update terakhir (§7). Snapshot terakhir tetap dikirim beserta `last_seen`. | P0 |
| **AGT-07** | gRPC Server | Mengekspos `PulseService` (§5) dan `grpc.health.v1.Health` di port configurable (default `7443`). gRPC reflection **mati** secara default. | P0 |
| **AGT-08** | Container Action | `start`/`stop`/`restart` dengan timeout (stop default 10 s). Master mem-proxy ke worker sesuai `node_id`. Container dalam `protected_containers` ditolak (`PERMISSION_DENIED`). | P0 |
| **AGT-09** | Security | Bind Tailscale-only, token di gRPC metadata dengan scope `read` / `admin`, cluster token terpisah untuk Master→Worker. Lihat §8. | P0 |
| **AGT-10** | Audit Log | Setiap aksi container dicatat (timestamp, nama token, node, container, aksi, hasil, `request_id`) ke `slog` → journald **dan** file `audit/` di `data_dir` (§4.E). | P1 |
| **AGT-11** | Config & Flags | Membaca `/etc/serverpulse/agent.yaml`; flag CLI meng-override config. Validasi saat start, gagal cepat dengan pesan jelas. | P0 |
| **AGT-12** | Graceful Degradation | Jika Docker daemon tidak tersedia/permission ditolak, agent tetap mengirim metrik sistem dan mengisi `docker_error`. | P0 |
| **AGT-13** | Graceful Shutdown | Tangani SIGTERM: `GracefulStop` dengan batas 5 s, lalu `Stop`. | P1 |
| **AGT-14** | Container Logs | `StreamContainerLogs`: tail N baris (default 200, maks 5000) + follow opsional, stdout/stderr dipisah (demux via `stdcopy` bila container non-TTY), dikirim dalam batch. Master mem-proxy stream ke worker. Detail di §6.4. | P0 |
| **AGT-15** | Node Directory | Master mengisi `NodeRef.direct_address` (alamat Tailscale tiap worker) di `ListNodes`, agar CLI bisa melakukan fallback tanpa konfigurasi tambahan. | P0 |
| **AGT-16** | Tailscale Readiness | Saat boot, jika IP Tailscale belum tersedia, agent retry bind dengan backoff (maks 2 menit) sebelum exit error. | P0 |

### B. CLI / TUI Client Feature (Terminal UI)

| Req ID | Module | Description | Priority |
| --- | --- | --- | --- |
| **CLI-01** | Multi-Node Selector | Sidebar daftar node dengan indikator status (● online, ◐ stale, ○ offline) dan sumber data (`via master` / `direct`). Pindah node dengan `1`–`9` atau `[` / `]`. Daftar node dinamis. | P0 |
| **CLI-02** | System Resource Panel | Gauge untuk CPU, RAM, Swap, Disk; teks rx/tx throughput, load, uptime, suhu. Warna threshold: hijau < 70 %, kuning 70–89 %, merah ≥ 90 % (suhu: < 60 °C / 60–74 °C / ≥ 75 °C). | P0 |
| **CLI-03** | Docker Container Table | Tabel interaktif (ID pendek, Name, Image, State, Status, CPU %, Mem) untuk node terpilih. Sort & filter `/`. | P0 |
| **CLI-04** | Container Quick Actions | `s` start, `x` stop, `r` restart. **Stop & restart wajib konfirmasi** (`y/n`). Spinner selama aksi, toast hasil. Tombol aksi disembunyikan bila token hanya `read`. | P0 |
| **CLI-05** | Config Loader | Urutan pencarian: `--config` → `SERVERPULSE_CONFIG` → `~/.config/serverpulse/config.yaml` (Windows: `%APPDATA%\serverpulse\config.yaml`) → **`/etc/serverpulse/cli.yaml`** (Linux; config bersama untuk semua user di node, `0640 root:serverpulse`). Peringatan jika file per-user lebih longgar dari `0600`. | P0 |
| **CLI-06** | Connection State UI | Status bar per endpoint: `connecting`, `connected`, `reconnecting (n)`, `auth failed`, `unreachable`. Node offline ditampilkan redup + "last seen 12s ago". | P0 |
| **CLI-07** | Auto Reconnect | Exponential backoff 1 s → 30 s + jitter; berhenti hanya pada `UNAUTHENTICATED`. `R` memaksa reconnect. | P0 |
| **CLI-08** | Sparkline History | Ring buffer in-memory (60 sampel) untuk CPU & network per node. Tidak dipersist. | P2 |
| **CLI-09** | Help Overlay | `?` menampilkan keybinding sesuai konteks (dashboard / log view). | P1 |
| **CLI-10** | Responsive Layout | ≥ 100 kolom: layout penuh. 80–99 kolom: sidebar jadi tab bar. **< 80 kolom (SSH dari HP, mis. Termux/JuiceSSH): layout ultra-ringkas**: satu panel per layar (node list / resource / container) berpindah dengan `Tab`, tabel container hanya Name + State, gauge jadi satu baris teks. Minimal 40×15. Menghormati `NO_COLOR`. | P1 |
| **CLI-11** | Non-interactive Commands | Subcommand untuk script & pemakaian cepat tanpa TUI (`status`, `nodes`, `ps`, `logs`, `start`/`stop`/`restart`, `doctor`). Lihat §4.D. | P1 |
| **CLI-12** | Master Fallback | Saat Master tidak terjangkau > `fallback_after` (default 10 s), CLI membuka stream langsung ke tiap worker; banner `MASTER DOWN — direct mode`. Kembali ke Master otomatis setelah Master sehat. Detail §6.3. | P0 |
| **CLI-13** | Container Log Viewer | `l` membuka log container terpilih dalam viewport layar penuh: auto-follow, pause saat scroll ke atas, search, wrap, toggle timestamp, filter stderr. Ring buffer 5000 baris. | P0 |

### C. Keybinding Map

**Dashboard**

| Key | Aksi |
| --- | --- |
| `1`–`9` | Pilih node ke-n |
| `[` / `]` | Node sebelumnya / berikutnya |
| `Tab` / `Shift+Tab` | Pindah fokus panel (sidebar ↔ resource ↔ tabel) |
| `↑` `↓` / `j` `k` | Navigasi baris |
| `/` | Filter container; `Esc` batal |
| `o` | Ganti kolom sort |
| `s` / `x` / `r` | Start / Stop / Restart container terpilih |
| `l` / `Enter` | Buka log container terpilih |
| `R` | Paksa reconnect semua endpoint |
| `?` | Help |
| `q` / `Ctrl+C` | Keluar |

**Log View**

| Key | Aksi |
| --- | --- |
| `f` | Toggle follow (auto-scroll) |
| `↑` `↓` `PgUp` `PgDn` / `j` `k` | Scroll (otomatis pause follow) |
| `g` / `G` | Ke awal / ke akhir (+ lanjut follow) |
| `/` lalu `n` / `N` | Cari (tidak peka huruf besar/kecil); hasil lebih lama / lebih baru |
| `w` | Toggle word wrap |
| `t` | Toggle timestamp |
| `e` | Tampilkan stderr saja / semua |
| `c` | Bersihkan buffer layar |
| `Esc` / `q` | Kembali ke dashboard (stream ditutup) |

> **Perubahan dari v1:** `Tab` tidak lagi dipakai untuk pindah node karena bentrok dengan perpindahan fokus panel.

### D. Command Reference

Semua command ada di **satu binary `serverpulse`** (cobra), sehingga `--help` dan `completion` tersedia otomatis:

* `serverpulse` tanpa subcommand → membuka TUI.
* `serverpulse agent ...` → daemon & tooling agent (dipakai di node).
* Subcommand lain (`status`, `logs`, `config`, …) → CLI client.

> `serverpulse config ...` mengelola config **CLI**, sedangkan `serverpulse agent config ...` mengelola config **agent**.

#### D.1 Agent — `serverpulse agent ...`

| Command | Fungsi | Priority |
| --- | --- | --- |
| `serverpulse agent run` | Menjalankan daemon (dipakai systemd). Paket TUI tidak diinisialisasi di mode ini. | P0 |
| `sudo serverpulse agent install` | **Instalasi & upgrade satu langkah** (lihat §12.1): salin binary ke `/usr/local/bin`, buat user `serverpulse` (+ grup `docker`), tulis `agent.yaml` dari template berkomentar, pasang unit systemd, `enable` + `restart`, lalu health check. Interaktif di terminal (node ID, mode, token); non-interaktif dengan flag + `--yes`. Config yang sudah ada **dipertahankan** kecuali `--force`, sehingga menjalankan ulang = upgrade. | P0 |
| `sudo serverpulse agent uninstall [--purge]` | Stop & hapus service; `--purge` juga menghapus config, data, binary, dan user. | P1 |
| `serverpulse agent token new --name <n> --scope read\|admin` | Generate token acak (`spk_` + 32 byte base62). Mencetak token plaintext **sekali** + snippet YAML berisi hash untuk `auth.tokens`. | P0 |
| `serverpulse agent token new --cluster` | Generate cluster token: plaintext untuk `cluster_client.token` di master + hash untuk `cluster_token_sha256` di worker. | P0 |
| `serverpulse agent token hash` | Membaca token dari stdin, mencetak SHA-256 (untuk memasang token yang sudah ada ke node baru). | P1 |
| `serverpulse agent config validate [--config <path>]` | Validasi config tanpa menjalankan server; exit ≠ 0 bila invalid. | P0 |
| `serverpulse agent config init [--node-id <id>] [--mode master\|worker] [--token-hash <h>] [--output <file>]` | Mencetak template config berkomentar (atau menulis ke `--output`, mode `600`). Tanpa `--token-hash` membuat token baru (dicetak ke stderr). Hasil divalidasi sebelum ditulis. | P0 |
| `serverpulse agent check` | Diagnostik lokal: IP Tailscale terdeteksi, akses Docker socket, sensor suhu, permission file config, status storage (mount, writable, ruang kosong), keterjangkauan worker (mode master). Output ✓/✗ per item. | P1 |
| `sudo serverpulse agent worker add NODE_ID=HOST[:PORT] [--display-name] [--no-restart]` | (Master) Tambah worker ke `agent.yaml` tanpa edit manual. Membuat `cluster_client.token` bila belum ada, menyimpan atomik (owner & mode file dipertahankan), restart + health check, lalu mencetak perintah `cluster join` siap-salin untuk worker. Menolak `${VAR}` yang tidak ter-set agar referensi env tidak tertimpa. | P0 |
| `sudo serverpulse agent worker remove NODE_ID` / `agent worker list` | (Master) Hapus / tampilkan worker. | P1 |
| `sudo serverpulse agent cluster join --cluster-token-hash <sha256>` | (Worker) Set `auth.cluster_token_sha256` agar master bisa menarik data; menolak token plaintext. | P0 |
| `serverpulse agent cluster show-hash` | (Master) Cetak hash cluster token (untuk join worker baru; stdout saja, cocok untuk script). | P1 |
| `serverpulse agent storage init --path <dir>` | Menyiapkan direktori data: membuat folder, marker `.serverpulse-storage`, owner `serverpulse` + mode `0700`, lalu mencetak drop-in systemd `ReadWritePaths=` yang perlu dipasang. | P0 |
| `serverpulse agent storage status` | Lokasi tiap kategori, pemakaian vs kuota, ruang kosong filesystem, state (`OK`/`LOW_SPACE`/`UNAVAILABLE`/…). | P0 |
| `serverpulse agent storage prune [--category <c>] [--older-than <durasi>] [--dry-run]` | Hapus file rotasi lama secara manual. | P1 |
| `serverpulse agent storage migrate --to <dir>` | Salin seluruh data ke lokasi baru + verifikasi checksum, lalu cetak perubahan config yang perlu dilakukan. Menolak jalan bila agent masih aktif (cek lock). | P1 |

**Flag `run`:** `--config` (default `/etc/serverpulse/agent.yaml`), `--listen`, `--log-level`, `--log-format`. Flag meng-override config.

#### D.2 CLI — `serverpulse ...`

| Command | Fungsi | Priority |
| --- | --- | --- |
| `serverpulse` | Membuka TUI dashboard. Flag: `--node <id>` (node awal), `--no-fallback`. | P0 |
| `serverpulse config init [--system]` | Membuat `config.yaml` template dengan permission `0600`; menanyakan alamat master, VPS, dan token secara interaktif. `--system` menulis `/etc/serverpulse/cli.yaml` (`0640 root:serverpulse`) untuk semua user di node. | P0 |
| `serverpulse config validate` | Validasi config CLI. | P0 |
| `serverpulse config add NAME=HOST[:PORT] [--token] [--force] [--no-test]` | Tambah endpoint ke config yang sudah ada **tanpa init ulang**: tes koneksi dulu (gagal → tidak disimpan kecuali `--force`), port default `7443`, tolak nama/alamat duplikat. Mengedit YAML di level node sehingga komentar & urutan buatan user tetap utuh. | P1 |
| `serverpulse config remove NAME` / `config list` | Hapus / tampilkan endpoint (endpoint terakhir tidak bisa dihapus). | P1 |
| `serverpulse config path` | Mencetak lokasi config & cache yang dipakai. | P1 |
| `serverpulse doctor` | Per endpoint: reachability, latensi, auth & scope token, versi agent vs CLI, status fallback cache. | P1 |
| `serverpulse version [--local]` | Versi binary (commit, build date, Go version, `api_version`) + versi agent di **tiap node** (dari `HostInfo.agent_version`, termasuk worker di belakang master; routing & fallback sama dengan `status`). Agent yang lebih tua dari CLI ditandai `⚠ older than this CLI`. `--local` hanya versi lokal. | P0 |
| `serverpulse status` | Ringkasan semua node (status, CPU, RAM, disk, suhu, jumlah container running/total). | P1 |
| `serverpulse nodes` | Daftar node, status, sumber data (`via master` / `direct`), alamat. | P1 |
| `serverpulse ps <node> [--all]` | Daftar container di node (default hanya yang running). | P1 |
| `serverpulse logs <node>/<container>` | Log container. Flag: `-f/--follow`, `-n/--tail <N>`, `--since <durasi\|RFC3339>`, `--stdout`, `--stderr`, `-t/--timestamps`. | P1 |
| `serverpulse start\|stop\|restart <node>/<container>` | Aksi container. Meminta konfirmasi untuk `stop`/`restart`; `-y/--yes` untuk melewati. | P2 |
| `serverpulse completion bash\|zsh\|fish\|powershell` | Script shell completion (bawaan cobra), termasuk completion `node_id` & nama container dari cache. | P2 |
| `serverpulse storage [<node>]` | Status storage agent per node (lokasi, pemakaian, kuota, state) dari `NodeSnapshot.storage`. | P1 |
| `serverpulse cache clear` | Hapus cache lokal CLI (node directory fallback). | P2 |

**Global flags:** `--config <path>`, `-e/--endpoint <name>` (batasi ke satu endpoint), `-o/--output table|json|wide`, `--timeout <durasi>` (default 5 s), `--no-color`, `-v/--verbose`.

**Environment variables:**

| Variable | Fungsi |
| --- | --- |
| `SERVERPULSE_CONFIG` | Lokasi config CLI (kalah dari `--config`). |
| `SERVERPULSE_DATA_DIR` | Override `storage.data_dir` (agent) / `data_dir` (CLI); kalah dari `--data-dir`. |
| `SERVERPULSE_TOKEN` | Override token CLI (berguna agar token tidak disimpan di file). |
| `SERVERPULSE_CLUSTER_TOKEN` | Cluster token di agent master (direferensikan dari config). |
| `NO_COLOR` | Matikan warna. |

**Aturan umum:**

* **Referensi container** `<node>/<container>`: `<container>` boleh nama atau prefix ID (≥ 4 karakter). Jika ambigu → error berisi daftar kandidat, exit `5`.
* Command non-interaktif memakai logika routing & **fallback yang sama** dengan TUI: jika master tidak terjangkau dalam `--timeout`, langsung coba direct ke worker dari cache, dengan pesan peringatan di stderr.
* Konfirmasi `stop`/`restart`: jika stdin bukan TTY dan `--yes` tidak diberikan → ditolak (exit `2`), agar tidak ada aksi tanpa sengaja dari script.
* Output data ke **stdout**, pesan/peringatan ke **stderr**; `-o json` menghasilkan JSON stabil (representasi `protojson` dari pesan proto) untuk dipakai `jq`.
* `logs -f` berhenti dengan `Ctrl+C` (exit `0`); bila container berhenti, stream selesai dan exit `0`.

**Exit codes (CLI & agent subcommand):**

| Code | Arti |
| --- | --- |
| `0` | Sukses |
| `1` | Error umum / internal |
| `2` | Usage salah, config invalid, konfirmasi ditolak |
| `3` | Auth gagal (`UNAUTHENTICATED`) |
| `4` | Endpoint/node tidak terjangkau (`UNAVAILABLE`, `DEADLINE_EXCEEDED`) |
| `5` | Node/container tidak ditemukan atau ambigu |
| `6` | Tidak diizinkan (`PERMISSION_DENIED`: scope, read_only, protected) |
| `7` | Storage bermasalah (tidak ter-mount, tidak writable, lock dipegang proses lain) |

### E. Storage & Data Management

**Latar belakang:** eMMC internal STB kecil (umumnya 8–16 GB) dan punya batas siklus tulis. Semua data yang ditulis ServerPulse harus bisa **dipindah ke storage lain** (HDD/SSD USB, partisi data, dsb.), **dibatasi ukurannya**, dan **tidak boleh diam-diam jatuh kembali ke eMMC** saat drive eksternal tidak ter-mount.

#### E.1 Data yang Disimpan

| Kategori | Isi | Pemilik | Default | Format |
| --- | --- | --- | --- | --- |
| `audit` | Catatan aksi container (AGT-10) | Agent | **on** | JSON Lines, dirotasi + gzip |
| `logs` | Log aplikasi agent ke file (tambahan/alternatif journald, `log.output: file\|both`) | Agent | off | JSON Lines (selalu JSON, apa pun `log.format`), dirotasi + gzip |
| `state` | Snapshot terakhir tiap worker (agar dashboard langsung terisi setelah master restart; ditampilkan `OFFLINE` sampai worker menjawab) | Agent | on | File kecil (< 1 MB), ditulis atomik (tmp + rename), disimpan tiap 15 menit + saat shutdown |
| `history` | Histori metrik ringan (lihat Future Work) | Agent | off | Segment file per jam | 
| `cache` | Node directory untuk fallback (`nodes.json`) | CLI | on | JSON |

Yang **tidak** disimpan: isi log container (hanya di-stream), token plaintext, snapshot metrik real-time (hanya di memori).

#### E.2 Struktur Direktori

```text
<data_dir>/                      # default /var/lib/serverpulse, mis. dipindah ke /mnt/hdd/serverpulse
├── .serverpulse-storage         # marker: node_id + created_at (bukti drive yang benar ter-mount)
├── .lock                        # flock, mencegah 2 agent memakai dir yang sama
├── audit/
│   ├── audit.jsonl
│   └── audit-20261031T120000.jsonl.gz
├── logs/
│   └── agent.jsonl
├── state/
│   └── workers.pb               # snapshot terakhir tiap worker (protobuf), disimpan tiap 15 menit
└── history/                     # P2
```

#### E.3 Requirements

| Req ID | Module | Description | Priority |
| --- | --- | --- | --- |
| **STOR-01** | Data Directory | `storage.data_dir` configurable (default `/var/lib/serverpulse`); override via `--data-dir` dan `SERVERPULSE_DATA_DIR`. Tiap kategori boleh punya path sendiri (`storage.paths.<kategori>`), mis. audit di SSD, logs di HDD. | P0 |
| **STOR-02** | Quota | Batas total `storage.max_size` (default 512 MB) dan per kategori. Bila terlampaui, file rotasi tertua dihapus lebih dulu; kuota **tidak pernah** dilewati. | P0 |
| **STOR-03** | Rotation & Retention | Rotasi berdasarkan ukuran (`rotate_size`, default 10 MB) dan umur (`retention`: audit 90 hari, logs 7 hari). File hasil rotasi dikompres gzip. | P0 |
| **STOR-04** | Mount Guard | Jika `require_mount: true`, agent hanya menulis bila marker `.serverpulse-storage` ada **dan** `data_dir` berada di device berbeda dari `/` (cek `st_dev`). Jika tidak terpenuhi → state `UNAVAILABLE` dan **tidak menulis apa pun ke folder tersebut**, karena itu berarti folder mount point kosong yang berada di eMMC. | P0 |
| **STOR-05** | Unavailable Behavior | `on_unavailable: memory` (default) menampung data di RAM hingga `memory_buffer` (default 8 MB, prioritas audit) lalu di-flush saat storage kembali; jika penuh, entri tertua dibuang dan dihitung. `drop` = tidak menampung. Monitoring, aksi, dan log stream **tetap berjalan normal**. | P0 |
| **STOR-06** | Low-Disk Guard | Bila ruang kosong filesystem target < `min_free` (default 1 GB) atau < `min_free_percent` (default 5 %), penulisan kategori non-kritis (`logs`, `history`) dihentikan; `audit` & `state` tetap ditulis selama masih dalam kuota. State `LOW_SPACE`. | P0 |
| **STOR-07** | Wear-Friendly Writes | Penulisan di-buffer dan di-flush tiap `flush_interval` (default 30 s) atau saat buffer 64 KB. Audit di-flush segera setelah tiap aksi (jarang terjadi). Tanpa `fsync` per baris untuk `logs`. | P1 |
| **STOR-08** | Auto Recovery | Ketersediaan storage dicek ulang tiap 30 s dan saat `SIGHUP`; begitu drive ter-mount kembali, agent melanjutkan penulisan dan mem-flush buffer RAM tanpa restart. | P1 |
| **STOR-09** | Visibility | Status storage dikirim di `NodeSnapshot.storage`. Panel resource TUI menampilkan `Storage /mnt/hdd/serverpulse 120 MB / 512 MB ● OK`; sidebar memberi badge ⚠ bila `LOW_SPACE`/`UNAVAILABLE`/`ERROR`. | P0 |
| **STOR-10** | Directory Lock | `flock` pada `.lock` mencegah dua agent memakai dir yang sama (mis. shared drive). Pada NFS/SMB, agent memberi peringatan bahwa lock tidak andal. | P1 |
| **STOR-11** | Migration | `storage migrate --to <dir>` untuk memindahkan data yang sudah ada (§4.D.1). | P1 |
| **STOR-12** | CLI Data Dir | CLI memakai `data_dir` (config) / `--data-dir` / env; default direktori cache OS. | P2 |

> **Catatan desain:** systemd unit **tidak** memakai `RequiresMountsFor=` pada `data_dir`. Jika drive USB gagal ter-mount, agent tetap jalan (monitoring tetap berguna) dan Mount Guard yang mencegah penulisan ke eMMC.

> **Di luar scope aplikasi:** konsumen terbesar eMMC biasanya image & log container Docker serta journald. Rekomendasi operasional ada di §12.

---

## 5. gRPC API Contract

### 5.1 Konvensi

* Package: `serverpulse.v1`. Perubahan **hanya additive** dalam v1. Breaking change → `v2`.
* Tooling: [`buf`](https://buf.build) untuk lint, breaking-change check, dan codegen (`protoc-gen-go`, `protoc-gen-go-grpc`).
* Satuan: byte, byte/detik, persen `0–100` (`double`), waktu `google.protobuf.Timestamp`.
* `node_id` adalah string stabil dari config (`stb-1`, `stb-2`, `stb-3`, `vps`), **bukan** hostname.
* Field `string` di proto3 wajib UTF-8 valid → output log disanitasi dengan `strings.ToValidUTF8` sebelum dikirim.

### 5.2 Proto Definition

**Source of truth:** [`proto/serverpulse/v1/pulse.proto`](proto/serverpulse/v1/pulse.proto). Definisi lengkap tidak diduplikasi di sini agar tidak *drift*.

Ringkasan RPC (nama request/response mengikuti aturan `buf lint` STANDARD, sehingga setiap RPC punya pesan `XxxRequest`/`XxxResponse` sendiri yang membungkus tipe domain):

```proto
service PulseService {
  rpc GetAgentInfo(GetAgentInfoRequest) returns (GetAgentInfoResponse);          // { AgentInfo info }
  rpc ListNodes(ListNodesRequest) returns (ListNodesResponse);                     // { repeated NodeRef nodes }
  rpc GetCluster(GetClusterRequest) returns (GetClusterResponse);                  // { ClusterSnapshot snapshot }
  rpc WatchCluster(WatchClusterRequest) returns (stream WatchClusterResponse);     // { ClusterSnapshot snapshot }
  rpc ContainerAction(ContainerActionRequest) returns (ContainerActionResponse);
  rpc StreamContainerLogs(StreamContainerLogsRequest) returns (stream StreamContainerLogsResponse); // batch log
}
```

Tipe domain utama: `AgentInfo`, `NodeRef`, `ClusterSnapshot`, `NodeSnapshot`, `HostInfo`, `SystemMetrics`, `DiskUsage`, `NetInterface`, `Container`, `StorageStatus`, `LogEntry`.

### 5.3 Error Mapping (gRPC Status Codes)

| Kondisi | Code |
| --- | --- |
| Token hilang/salah | `UNAUTHENTICATED` |
| Token `read` memanggil `ContainerAction`, agent `read_only`, container protected, logs dimatikan | `PERMISSION_DENIED` |
| `node_id` / `container_id` tidak dikenal | `NOT_FOUND` |
| Worker target offline saat proxy aksi/log | `UNAVAILABLE` |
| Aksi melewati timeout | `DEADLINE_EXCEEDED` |
| Request tidak valid (enum unspecified, field kosong) | `INVALID_ARGUMENT` |
| Batas log stream konkuren terlampaui, rate limit auth | `RESOURCE_EXHAUSTED` |
| Docker daemon error | `INTERNAL` (pesan asli Docker di `message`) |
| Log stream selesai normal (container berhenti saat follow / tail tanpa follow) | `OK` (stream ditutup) |

### 5.4 Pengaturan gRPC

* **Transport credentials:** `insecure.NewCredentials()` karena enkripsi ditangani Tailscale; token memakai `PerRPCCredentials` dengan `RequireTransportSecurity() == false`. Server **menolak** request yang peer address-nya bukan IP Tailscale (interceptor), sebagai pengaman bila bind salah konfigurasi.
* **Keepalive:** client ping tiap 20 s, timeout 10 s; server `EnforcementPolicy.MinTime = 10s`, `PermitWithoutStream = true`.
* **Deadline:** unary default 5 s; `ContainerAction` 20 s; proxy master→worker memakai deadline sisa request asal. Stream (`WatchCluster`, `StreamContainerLogs`) tanpa deadline, dibatalkan via context.
* **Kompresi:** `gzip` opsional per endpoint (berguna untuk log ke VPS); default off.
* **Interceptor (unary & stream):** recovery (panic → `INTERNAL`), peer check Tailscale, auth & scope, rate-limit auth gagal, logging.

---

## 6. Data Flow

### 6.1 Telemetri

1. **Collector** di tiap agent melakukan sampling:
   * Sistem: tiap `2 s`.
   * Docker list: tiap `5 s`, ditambah subscribe **Docker Events** agar perubahan state langsung memicu refresh.
   * Docker stats: tiap `10 s` (bisa `0` = off), konkurensi maks 4.
2. Hasil disimpan sebagai snapshot terakhir di memori (atomic pointer).
3. **Worker** melayani `WatchCluster`: kirim snapshot pada interval yang diminta.
4. **Master** menjalankan 1 goroutine per worker yang menjaga stream `WatchCluster` (reconnect dengan backoff) dan memperbarui map `node_id → NodeSnapshot`.
5. **Master** melayani `WatchCluster` ke CLI: snapshot lokal + seluruh worker, status kesehatan dihitung saat kirim.
6. **CLI** membuka 1 stream per endpoint, men-*merge* hasil ke model Bubbletea via `tea.Msg`, dengan kunci `node_id`.

### 6.2 Aksi Container

```text
CLI ──ContainerAction(node_id=stb-2)──▶ Master
                                       ├─ auth: scope admin? ──no──▶ PERMISSION_DENIED
                                       ├─ node_id == self? ──yes──▶ eksekusi lokal
                                       └─ node_id ∈ workers ──▶ proxy ke Worker STB 2 (cluster token)
                                                                 └─ eksekusi + audit log
CLI ◀── ContainerActionResponse / status error
```

* Setelah aksi sukses, agent memicu refresh Docker list segera.
* Master **juga** menulis audit log untuk aksi yang di-proxy (dua sisi tercatat).
* Dalam mode fallback, CLI mengirim aksi langsung ke worker.

### 6.3 Master Fallback (Direct Mode)

```text
           ┌──────────── master sehat ─────────────┐
           ▼                                        │
   ┌──────────────┐  master tak terjangkau   ┌──────┴───────┐
   │  VIA_MASTER  │ ───── > fallback_after ─▶│    DIRECT    │
   └──────────────┘                          └──────────────┘
                                             stream langsung ke stb-2, stb-3
                                             tetap retry master di background
```

1. **Penemuan alamat:** saat terhubung ke Master (dashboard) maupun setiap `serverpulse status` yang berhasil, CLI memanggil `ListNodes` dan menyimpan `direct_address` tiap worker ke cache `~/.cache/serverpulse/nodes.json` (Windows: `%LOCALAPPDATA%\serverpulse\nodes.json`). Config CLI boleh berisi `fallback` manual yang meng-override cache.
2. **Trigger:** stream ke Master putus **dan** reconnect gagal terus selama `fallback_after` (default 10 s). `UNAUTHENTICATED` **tidak** memicu fallback (masalah config, bukan ketersediaan).
3. **Direct mode:** CLI membuka `WatchCluster` ke tiap worker. Node STB 1 ditampilkan `OFFLINE` (data terakhir redup). Banner kuning `MASTER DOWN — direct mode`. Aksi & log dikirim langsung ke worker.
4. **Pemulihan:** CLI terus mencoba Master dengan backoff. Setelah Master mengirim **2 snapshot berturut-turut**, CLI menutup stream direct dan kembali ke `VIA_MASTER` (histeresis agar tidak bolak-balik). Log viewer yang sedang terbuka **tidak** diputus saat transisi; perpindahan berlaku untuk stream log berikutnya.
5. **Kasus parsial:** jika Master hidup tapi melaporkan worker `OFFLINE` dengan `error` koneksi, CLI menampilkan error tersebut apa adanya (tidak memicu fallback). Probe direct ke worker tersebut adalah P2.
6. **Prasyarat:** worker harus menerima **token CLI** (bukan hanya cluster token) dan bind ke IP Tailscale — sudah terpenuhi oleh config §9.1.

### 6.4 Container Logs

```text
CLI ──StreamContainerLogs(node_id=stb-3, follow=true)──▶ Master ──proxy stream──▶ Worker STB 3
                                                                                   └─ Docker ContainerLogs
CLI ◀──────── batch (≤100 baris / ≤100 ms) ◀──────── batch ◀────┘
```

* **Pembacaan:** Docker `ContainerLogs` dengan `Timestamps: true`, `Tail`, `Follow`, `Since`. Container non-TTY di-demux via `stdcopy` agar stdout/stderr terpisah; container TTY ditandai `tty = true`.
* **Batching:** kirim batch saat terkumpul 100 baris atau 100 ms, mana yang lebih dulu.
* **Batas ukuran:** baris > 16 KiB dipotong (`truncated = true`).
* **Backpressure:** buffer server dibatasi 1000 baris per stream. Jika klien lambat, baris tertua dibuang dan jumlahnya dilaporkan di `dropped_lines`; CLI menampilkan penanda `··· N lines dropped ···`. Yang boleh dibuang hanya baris *live*. Baris lama yang diminta (tail/`since`, atau semua baris bila tanpa follow) tidak pernah dibuang; pembaca Docker menunggu klien.
* **Pembuka:** respons pertama setiap stream adalah batch kosong yang membawa `tty`, sebagai tanda stream sudah terbuka.
* **Konkurensi:** maks 4 log stream aktif per agent (konfigurasi `logs.max_streams`), sisanya `RESOURCE_EXHAUSTED`.
* **Proxy:** Master tidak menyimpan log, hanya meneruskan; pembatalan oleh CLI (`Esc`) membatalkan context sampai ke worker dan Docker.
* **Akhir stream:** saat container berhenti, Docker menutup stream → server menutup dengan `OK`. CLI menampilkan `— container stopped, stream ended —`; menekan `f` membuka stream baru.
* **Privasi:** isi log tidak pernah ditulis ke log agent; hanya metadata (siapa, container apa, durasi) yang dicatat.
* **Sanitasi di CLI:** escape sequence ANSI selain SGR (warna/gaya) **dibuang** sebelum dirender, untuk mencegah *terminal injection* dari isi log (mis. mengubah judul terminal, memindahkan kursor, OSC 52 clipboard).

---

## 7. Node Health & Timing

| Parameter | Default | Keterangan |
| --- | --- | --- |
| `sample_interval` | 2 s | Sampling metrik sistem |
| `docker_list_interval` | 5 s | Plus trigger dari Docker events |
| `docker_stats_interval` | 10 s | `0` = nonaktif |
| `stream_interval` | 2 s | Interval push ke klien |
| `stale_after` | 3 × stream_interval (6 s) | Node → `STALE` |
| `offline_after` | 30 s | Node → `OFFLINE`, data terakhir tetap ditampilkan redup |
| `fallback_after` (CLI) | 10 s | Master tak terjangkau → direct mode |
| `fallback_recover_snapshots` (CLI) | 2 | Snapshot berturut-turut dari Master sebelum kembali |
| Reconnect backoff | 1 s → 30 s, jitter ±20 % | Master→worker & CLI→endpoint |

> Status kesehatan dihitung dari **waktu terima** (di Master, atau di CLI saat direct mode), bukan timestamp dari worker, untuk menghindari *clock skew* (STB tanpa RTC sering salah jam saat boot sebelum NTP sinkron).

---

## 8. Security Requirements

| ID | Requirement | Priority |
| --- | --- | --- |
| **SEC-01** | Agent **hanya bind ke IP Tailscale**. Bind ke alamat lain ditolak kecuali `allow_non_tailscale_bind: true` (dengan warning keras). Interceptor menolak peer di luar rentang Tailscale. **Pengecualian:** loopback (`127.0.0.1`, `::1`) selalu diizinkan, untuk development lokal dan `grpc_health_probe`. | P0 |
| **SEC-02** | Auth via metadata `authorization: Bearer <token>`; perbandingan pakai `crypto/subtle.ConstantTimeCompare` terhadap hash. | P0 |
| **SEC-03** | Token punya nama + scope (`read` / `admin`), disimpan di config agent sebagai **hash SHA-256**. Token CLI yang sama didistribusikan ke semua node agar fallback berfungsi. | P0 |
| **SEC-04** | Master→Worker memakai `cluster_token` terpisah (scope internal: watch + proxy action/log). Worker mencatat token mana yang dipakai di audit log. | P0 |
| **SEC-05** | **Tailscale ACL** membatasi `tcp:7443` hanya untuk laptop & Master. Contoh ACL disediakan di `deploy/tailscale-acl.hujson`. | P1 |
| **SEC-06** | Rate limit auth gagal: maks 10 kegagalan/menit per peer → `RESOURCE_EXHAUSTED` selama 5 menit. | P1 |
| **SEC-07** | Agent berjalan sebagai user `serverpulse` anggota grup `docker` (bukan root). Dokumentasikan bahwa akses Docker socket ≈ akses root. | P0 |
| **SEC-08** | Aksi dibatasi whitelist start/stop/restart. `read_only: true` mematikan aksi. `protected_containers` (mis. `tailscale`, atau `serverpulse` bila agent dijalankan sebagai container) tidak bisa di-stop/restart. | P0 |
| **SEC-09** | File config yang berisi token harus `0600`; agent menolak start jika lebih longgar (Linux). | P1 |
| **SEC-10** | Token, metadata, dan **isi log container** tidak pernah ditulis ke log agent. | P0 |
| **SEC-11** | Sanitasi escape sequence non-SGR pada output log di CLI (§6.4). | P0 |
| **SEC-12** | TLS/mTLS di atas Tailscale sebagai opsi *defense in depth* (`tls:` di config). | P2 |

---

## 9. Configuration

### 9.1 Agent — `/etc/serverpulse/agent.yaml`

**Master (STB 1):**

```yaml
node_id: stb-1
display_name: "STB 1 (Master)"
mode: master                       # master | worker

listen: "100.64.0.11:7443"         # IP Tailscale; boleh "tailscale:7443" = auto-detect dari interface tailscale0
allow_non_tailscale_bind: false
advertise_address: "stb-1:7443"    # MagicDNS, dikirim ke CLI lewat ListNodes

auth:
  tokens:                          # token CLI — salin ke semua node
    - name: laptop-admin
      sha256: "9f86d081884c7d65..."
      scope: admin
  cluster_token_sha256: "a665a45920422f9d..."

collector:
  sample_interval: 2s
  docker_list_interval: 5s
  docker_stats_interval: 10s
  disk_mount_include: []           # kosong = auto (filter fs virtual)
  net_interface_exclude: ["lo", "docker0", "veth*", "br-*", "sit*", "ip6tnl*", "tunl*", "ip6gre*", "gre*"]
  docker_socket: unix:///var/run/docker.sock   # kosong = DOCKER_HOST / default platform
  disable_docker: false            # true untuk node tanpa Docker (tidak terus-menerus melapor error)

stream:                            # timing §7
  interval: 2s                     # default push WatchCluster bila klien meminta 0
  stale_after: 6s
  offline_after: 30s

actions:
  read_only: false
  stop_timeout: 10s
  protected_containers: ["tailscale"]

logs:
  enabled: true
  max_streams: 4
  default_tail: 200
  max_tail: 5000

storage:
  data_dir: /mnt/hdd/serverpulse   # default /var/lib/serverpulse (eMMC)
  require_mount: true              # wajib true bila data_dir di drive eksternal
  max_size: 512MB
  min_free: 1GB
  min_free_percent: 5
  flush_interval: 30s
  on_unavailable: memory           # memory | drop
  memory_buffer: 8MB
  categories:
    audit:   { enabled: true,  max_size: 128MB, rotate_size: 10MB, retention: 90d }
    logs:    { enabled: false, max_size: 256MB, rotate_size: 10MB, retention: 7d }
    state:   { enabled: true }
    history: { enabled: false, max_size: 128MB, retention: 7d }   # P2
  paths: {}                        # override per kategori, mis. { audit: /mnt/ssd/sp-audit }

# Hanya untuk mode master
workers:
  - node_id: stb-2
    display_name: "STB 2"
    address: "stb-2:7443"          # MagicDNS atau IP Tailscale
  - node_id: stb-3
    display_name: "STB 3"
    address: "stb-3:7443"
cluster_client:
  token: "${SERVERPULSE_CLUSTER_TOKEN}"

log:
  level: info                      # debug | info | warn | error
  format: json                     # json | text
  output: journald                 # journald | file | both (file → kategori storage "logs")
```

**Worker (STB 2/3, VPS)** — sama, tanpa blok `workers` & `cluster_client`, dengan `mode: worker`, `node_id`/`listen`/`advertise_address` masing-masing. VPS memakai `node_id: vps`.

### 9.2 CLI — `~/.config/serverpulse/config.yaml` / `/etc/serverpulse/cli.yaml`

Isinya sama di laptop maupun di node: CLI di node tetap konek ke alamat Tailscale (`stb-1:7443`, `vps:7443`), bukan `localhost`, sehingga satu file config bisa disalin ke mana saja.


```yaml
token: "spk_xxxxxxxxxxxxxxxx"      # default untuk semua endpoint; bisa di-override per endpoint

endpoints:
  - name: home
    address: "stb-1:7443"          # Master
    fallback:                      # opsional; jika kosong pakai cache dari ListNodes
      - node_id: stb-2
        address: "stb-2:7443"
      - node_id: stb-3
        address: "stb-3:7443"
  - name: vps
    address: "vps:7443"
    compression: gzip

fallback:
  enabled: true
  after: 10s
  recover_snapshots: 2

data_dir: ""                       # kosong = default cache dir OS

ui:
  refresh_interval: 2s
  theme: auto                      # auto | dark | light
  node_order: ["stb-1", "stb-2", "stb-3", "vps"]
  confirm_actions: true
  log_buffer_lines: 5000
  log_default_tail: 200
```

### 9.3 Validasi

* `node_id` unik di seluruh cluster; CLI memberi peringatan bila dua endpoint melaporkan `node_id` sama.
* Storage: `data_dir` harus path absolut; total kuota kategori ≤ `max_size`; peringatan bila `require_mount: false` padahal `data_dir` di bawah `/mnt` atau `/media`; error bila marker berisi `node_id` lain (drive salah pasang).
* Agent gagal start dengan exit code ≠ 0 dan pesan jelas jika config tidak valid.
* Token dibuat dengan `serverpulse agent token new --name laptop-admin --scope admin` → mencetak token plaintext sekali + hash untuk config.

---

## 10. Non-Functional Requirements

| ID | Kategori | Target |
| --- | --- | --- |
| **NFR-01** | Resource agent (STB) | RSS ≤ 40 MB, CPU rata-rata ≤ 3 % (1 core) pada interval default dengan ≤ 30 container, tanpa log stream aktif. |
| **NFR-02** | Resource master | Tambahan overhead aggregator ≤ 10 MB RSS. |
| **NFR-03** | Log stream | Tiap log stream aktif menambah ≤ 5 MB RSS; throughput ≥ 2000 baris/s per stream. |
| **NFR-04** | Ukuran binary | Binary tunggal ≤ 35 MB (`-ldflags "-s -w"`). Mode agent tidak boleh terkena efek samping inisialisasi paket TUI (query terminal, goroutine), sehingga NFR-01 tetap berlaku. |
| **NFR-05** | Latensi | Metrik tampil di CLI ≤ 3 s; perubahan state container ≤ 2 s; baris log baru ≤ 500 ms (termasuk proxy Master). |
| **NFR-06** | Fallback | Dari Master mati sampai data worker tampil kembali ≤ 15 s. |
| **NFR-07** | Bandwidth | Stream snapshot ≤ 5 KB/s per endpoint pada kondisi normal. |
| **NFR-08** | Reliability | Agent tidak crash bila Docker mati, worker mati, atau Tailscale putus; systemd `Restart=on-failure`. |
| **NFR-09** | Isolasi | Satu worker hang tidak menunda update node lain > 1 interval. |
| **NFR-10** | Platform | Agent: `linux/arm64` (STB), `linux/amd64` (VPS), `CGO_ENABLED=0`. CLI: Linux, macOS, Windows (Windows Terminal). |
| **NFR-11** | TUI performance | Render ≤ 16 ms per frame di terminal 200×60; log view tetap responsif pada 2000 baris/s (render di-throttle ke ~30 FPS). |
| **NFR-12** | Kompatibilitas versi | CLI memanggil `GetAgentInfo` saat connect; peringatan bila `api_version` berbeda. Versi aplikasi memakai SemVer (tag `vX.Y.Z`; MINOR untuk fitur/RPC/key config baru, PATCH untuk perbaikan). Agent yang lebih tua dari CLI (`HostInfo.agent_version`) ditandai `⚠ outdated` di TUI dan di `serverpulse version`. Urutan upgrade: worker → master → CLI. |
| **NFR-13** | Write volume | Dengan config default (audit + state saja), agent menulis ≤ 5 MB/hari ke storage; dengan `logs` aktif level `info` ≤ 50 MB/hari. |
| **NFR-14** | Storage resilience | Mencabut/memasang ulang drive data tidak membuat agent crash, dan tidak ada satu byte pun tertulis ke eMMC selama drive terlepas (`require_mount: true`). |

---

## 11. Technical Stack

* **Agent (Go Backend):**
  * Language: **Go 1.26+** (dipaksa oleh `google.golang.org/grpc` & `buf` versi terbaru)
  * RPC: `google.golang.org/grpc` + `google.golang.org/protobuf`, health check `google.golang.org/grpc/health`
  * Codegen & lint: **`buf`**
  * Telemetry: `github.com/shirou/gopsutil/v4`
  * Docker: `github.com/docker/docker/client` (API version negotiation) + `github.com/docker/docker/pkg/stdcopy`
  * Config: `gopkg.in/yaml.v3` + `os.ExpandEnv`
  * Logging: `log/slog`

* **CLI Client (TUI Frontend):**
  * Architecture Pattern: **MVU (Model-View-Update)**
  * TUI Framework: `github.com/charmbracelet/bubbletea`
  * Styling: **Bubble Tea v2 + Lip Gloss v2** (`charm.land/bubbletea/v2`, `charm.land/lipgloss/v2`). Tabel & gauge dirender sendiri (tanpa `bubbles`) agar layout < 80 kolom & warna per state bisa dikontrol penuh dan binary tetap kecil; `bubbles/viewport` dipertimbangkan lagi untuk log viewer (M3).
  * ANSI handling: `github.com/charmbracelet/x/ansi` (parsing & stripping non-SGR)
  * gRPC client: stream dijalankan di goroutine dan dikirim ke program via `p.Send(msg)`.
  * CLI parsing: `github.com/spf13/cobra`, satu root command untuk agent & CLI (daftar command di §4.D)

### 11.1 Struktur Repository

```text
serverpulse/
├── proto/serverpulse/v1/pulse.proto
├── buf.yaml / buf.gen.yaml
├── gen/serverpulse/v1/            # hasil codegen (di-commit)
├── cmd/
│   └── serverpulse/main.go        # satu-satunya main: memanggil root command
├── internal/
│   ├── cli/                       # cobra root + command client (status, logs, config, …)
│   ├── agent/                     # wiring daemon + command `agent ...` (run, token, storage, …)
│   ├── collector/                 # system, docker, thermal
│   ├── aggregator/                # stream ke worker
│   ├── logs/                      # docker log reader, demux, batching, backpressure
│   ├── storage/                   # data dir, mount guard, quota, rotasi, buffer RAM, lock
│   ├── server/                    # PulseService + interceptor
│   ├── auth/                      # token, scope, rate limit, peer check
│   ├── netutil/                   # deteksi IP Tailscale
│   ├── config/                    # parsing & validasi
│   └── tui/                       # model, view, update, components, fallback state machine
├── internal/agent/templates/      # agent.yaml & unit systemd (go:embed, dipakai install/config init)
├── deploy/
│   └── tailscale-acl.hujson
└── Makefile / Taskfile.yml
```

---

## 12. Deployment & Operations

* **Build:** satu binary per platform: `linux/arm64` (STB), `linux/amd64` (VPS), `darwin/arm64` & `windows/amd64` (laptop). Semua `CGO_ENABLED=0`. Rilis via GoReleaser (P2).
* **Install di node:** `sudo ./serverpulse agent install` (§12.1). Tidak ada `install.sh`; template config & unit systemd tertanam di binary. Unit yang dipasang:
  ```ini
  [Unit]
  Description=ServerPulse Agent
  After=network-online.target tailscaled.service docker.service
  Wants=network-online.target tailscaled.service

  [Service]
  User=serverpulse
  Group=docker
  ExecStart=/usr/local/bin/serverpulse agent run --config /etc/serverpulse/agent.yaml
  Restart=on-failure
  RestartSec=5
  NoNewPrivileges=true
  ProtectSystem=strict
  ProtectHome=true
  StateDirectory=serverpulse       # /var/lib/serverpulse writable (default data_dir)
  MemoryMax=96M

  [Install]
  WantedBy=multi-user.target
  ```
* **Data dir eksternal:** karena `ProtectSystem=strict` membuat filesystem read-only bagi agent, `data_dir` di luar `/var/lib/serverpulse` wajib di-whitelist lewat drop-in yang dicetak oleh `serverpulse agent storage init`:
  ```ini
  # /etc/systemd/system/serverpulse-agent.service.d/storage.conf
  [Service]
  ReadWritePaths=-/mnt/hdd/serverpulse
  ```
  (Prefix `-` agar unit tetap start walau path belum ada; Mount Guard yang menangani kondisi itu.)
* **Rekomendasi menjaga eMMC (di luar aplikasi, didokumentasikan di README):** pindahkan Docker `data-root` ke drive eksternal, set `log-driver: local` / `max-size` di `daemon.json`, dan batasi journald (`SystemMaxUse=100M`). ServerPulse membantu memantau lewat panel disk, state `LOW_SPACE`, dan peringatan `serverpulse agent check` bila Docker `data-root` berada di filesystem root.
* **Upgrade:** salin binary baru ke node lalu jalankan lagi `sudo ./serverpulse agent install --yes`. Binary diganti (write + rename, aman walau sedang berjalan), config dipertahankan, service di-restart, lalu health check.
* **Install di laptop:** cukup salin binary ke PATH lalu `serverpulse config init`. Tidak ada agent yang berjalan.
* **Akses CLI dari node:** binary sudah ada di semua node, jadi cukup sediakan `/etc/serverpulse/cli.yaml` di node yang ingin dipakai sebagai "station". **Rekomendasi:** minimal 2 node selain STB 1 (mis. STB 2 dan VPS), agar saat STB 1 mati masih ada titik akses dengan fallback aktif.
* **Native, bukan container (rekomendasi):** agent di container butuh mount `/proc`, `/sys`, host network, dan Docker socket agar metrik host akurat. Image Docker opsional (P2).
* **Observability:** log `slog` ke journald; health gRPC untuk `grpc_health_probe`.
* **Upgrade:** urutan aman = worker (STB 2, STB 3, VPS) → master → CLI.

### 12.1 Alur Instalasi Node

```bash
# Laptop: build lalu kirim binary
task build:linux:arm64
scp bin/serverpulse-linux-arm64 user@stb-1:serverpulse

# STB 1 (pertama): membuat token baru, dicetak sekali
chmod +x serverpulse && sudo ./serverpulse agent install --node-id stb-1 --mode master

# Node berikutnya: salin perintah "Install the next node" dari output STB 1
sudo ./serverpulse agent install --node-id stb-2 --mode worker --token-hash <sha256>
```

Langkah `install`: (1) binary → `/usr/local/bin/serverpulse`; (2) user `serverpulse`, masuk grup `docker` bila ada (bila tidak: peringatan, unit memakai grup `serverpulse`); (3) `agent.yaml` dari template, `chown serverpulse`, mode `600`, divalidasi; (4) unit systemd + `daemon-reload`; (5) `enable` + `restart`; (6) health check gRPC ke alamat listen (maks 20 s, gagal → petunjuk `journalctl`, exit `4`); (7) ringkasan: alamat, token baru (sekali), perintah uji dari laptop, dan **perintah siap-salin untuk node berikutnya** (berisi `--token-hash`, dan `--cluster-token-hash` bila master punya worker).

Pengaman: hanya Linux + systemd + root; `--token-hash` menolak token plaintext (`spk_…`); semua side effect lewat satu `installer` yang bisa diuji dengan root sementara & command palsu.

### 12.2 Testing Strategy

| Lapisan | Pendekatan |
| --- | --- |
| Collector | Unit test dengan interface `SystemSource` / `DockerSource` yang di-fake. |
| gRPC server & interceptor | Integration test dengan `grpc/test/bufconn` (auth, scope, peer check, error mapping). |
| Aggregator | Worker fake: lambat, putus, kembali → verifikasi `ONLINE → STALE → OFFLINE → ONLINE`. |
| Logs | Fake Docker log stream: demux TTY/non-TTY, baris > 16 KiB, UTF-8 invalid, klien lambat (`dropped_lines`), pembatalan context sampai worker, batas `max_streams`. |
| Fallback | State machine CLI diuji terpisah: master mati → DIRECT dalam ≤ `after`; master flapping tidak menyebabkan bolak-balik; `UNAUTHENTICATED` tidak memicu fallback. |
| TUI | `teatest` golden snapshot untuk dashboard, banner direct mode, log view. |
| Sanitasi ANSI | Table test berisi OSC 0/52, CSI cursor movement, SGR valid. |
| Storage | `statfs`/`stat` di-fake: marker hilang, `st_dev` sama dengan root, ruang kosong < `min_free`, kuota penuh, I/O error, drive kembali (flush buffer RAM), lock dipegang proses lain. Test integrasi dengan loop device yang di-mount/unmount. |
| E2E | `docker compose` dengan 3 agent + Docker-in-Docker untuk smoke test aksi & log. |
| Proto | `buf lint` + `buf breaking --against main` di CI. |

---

## 13. Keputusan (Resolved Questions)

| # | Pertanyaan | Keputusan | Dampak di PRD |
| --- | --- | --- | --- |
| 1 | Arsitektur STB | **arm64** di semua STB | Build target `linux/arm64` + `linux/amd64` (VPS); armv7 dihapus. |
| 2 | Tailscale | **Sudah terpasang di semua perangkat** | Transport via Tailscale; TLS/mTLS & tooling sertifikat diturunkan ke P2; bind Tailscale-only. |
| 3 | VPS lewat Master? | **Tidak, CLI langsung ke VPS** | VPS = worker mandiri sebagai endpoint kedua CLI. |
| 4 | Fallback saat Master mati | **Ya** | CLI-12, AGT-15, §6.3; token CLI didistribusikan ke semua worker. |
| 5 | Akses dari HP | **Tidak** (pakai SSH dari HP) | Mobile masuk Non-Goals. |
| 6 | Container log viewer | **Masuk MVP** | AGT-14, CLI-13, `StreamContainerLogs`, §6.4. |
| 7 | CLI bisa dijalankan di node? | **Ya** (via SSH, termasuk dari HP) | Config bersama `/etc/serverpulse/cli.yaml`, layout < 80 kolom (CLI-10), rekomendasi station di §12. |
| 8 | Bentuk distribusi | **Satu binary `serverpulse`** | Agent = `serverpulse agent ...`; NFR-04 jadi ≤ 35 MB; satu `cmd/serverpulse`. |
| 9 | Instalasi node | **Binary meng-install dirinya sendiri** (setelah uji coba manual di STB 1 terbukti rawan salah) | `agent install/uninstall`, `config init` jadi P0, `install.sh` dihapus (§12.1). |

**Asumsi tersisa (konfirmasi bila salah):** VPS berarsitektur `amd64`; MagicDNS aktif di tailnet (jika tidak, gunakan IP `100.x` di config).

---

## 14. Future Work (Post-MVP)

| Fitur | Catatan |
| --- | --- |
| Alerting | Threshold CPU/disk/suhu/node offline → notifikasi Telegram/ntfy dari master. |
| Histori ringan | Histori metrik per node disimpan di kategori storage `history` (resolusi 10 s, retensi 7 hari) + `rpc GetHistory` untuk grafik di TUI. Fondasi storage sudah disiapkan di §4.E. |
| Systemd service status | Pantau unit non-Docker. |
| Docker Compose grouping | Kelompokkan container per label `com.docker.compose.project`. |
| Multi-container log | Gabungkan log beberapa container (mis. satu compose project) dalam satu view. |
| Probe direct worker | Saat Master hidup tapi link Master→Worker putus, CLI mencoba direct ke worker tersebut. |
| TLS/mTLS di atas Tailscale | SEC-12. |

---

## 15. Milestones

| Milestone | Deliverable | Exit Criteria |
| --- | --- | --- |
| **M1 — Contract & Single Node** | `pulse.proto`, codegen, collector sistem + Docker, `WatchCluster`, bind Tailscale + token auth, CLI read-only untuk 1 endpoint. Command: `serverpulse agent run`, `serverpulse agent install/uninstall`, `serverpulse agent config init/validate`, `serverpulse agent token new`, `serverpulse config init/validate`, `serverpulse version`. | Dashboard menampilkan metrik & container 1 STB secara real-time dari laptop via Tailscale. |
| **M2 — Aggregation & Fallback** | Mode master, stream ke 2 worker, status `ONLINE/STALE/OFFLINE`, endpoint VPS, auto-reconnect, `ListNodes` + cache, direct mode. | Matikan 1 worker → OFFLINE ≤ 30 s, node lain tetap update. Matikan Master → STB 2 & 3 tampil lagi ≤ 15 s; nyalakan Master → kembali via master. |
| **M3 — Actions & Logs** | `ContainerAction` + proxy, konfirmasi, audit log, protected containers, `StreamContainerLogs` + proxy, log viewer, sanitasi ANSI. Storage layer (STOR-01–09): data dir, mount guard, kuota, rotasi, buffer RAM, status di TUI; `storage init/status`. | Restart container di STB 3 dari laptop tercatat di log Master + worker; log `follow` dari STB 3 tampil ≤ 500 ms; token `read` ditolak untuk aksi. Audit tertulis di `/mnt/hdd/serverpulse`; cabut drive → state `UNAVAILABLE`, tidak ada file baru di eMMC, pasang lagi → buffer ter-flush. |
| **M4 — Polish & Packaging** | Help overlay, sort/filter, responsive layout, sparkline, systemd unit, install script, ACL contoh, command non-interaktif (`status`, `nodes`, `ps`, `logs`, `doctor`, `start/stop/restart`, `completion`), `serverpulse agent check`, layout < 80 kolom, `/etc/serverpulse/cli.yaml`. | Instalasi bersih di STB baru < 10 menit mengikuti README; NFR-01 & NFR-03 terpenuhi. |

---

## Appendix A — Gap Analysis terhadap PRD v1

| # | Gap di v1 | Dampak | Resolusi |
| --- | --- | --- | --- |
| 1 | Transport REST/JSON + polling | Latensi & overhead tidak efisien untuk data real-time | gRPC server-streaming end-to-end (§5, §6) |
| 2 | Tidak ada endpoint aksi container di Agent, padahal CLI-04 butuh | CLI-04 tidak bisa diimplementasikan | `ContainerAction` + AGT-08 |
| 3 | Aksi ke worker tidak dijelaskan | Arsitektur tidak lengkap | Routing `node_id`, master proxy (§6.2) |
| 4 | Konektivitas laptop → STB di balik NAT tidak dibahas | Tidak bisa dipakai dari luar rumah | Tailscale (sudah terpasang), bind Tailscale-only (§2.2) |
| 5 | Bearer token tanpa enkripsi transport | Token bocor | Enkripsi WireGuard via Tailscale, token ber-hash & ber-scope, peer check (§8) |
| 6 | Tidak ada penanganan node offline/stale | Data basi tanpa indikasi | `NodeStatus`, `last_seen`, §7, CLI-06 |
| 7 | Tidak ada NFR | Risiko agent terlalu berat untuk STB | §10 |
| 8 | Arsitektur CPU tidak disebut | Build/deploy gagal | `linux/arm64` + `linux/amd64` |
| 9 | Network bandwidth ambigu | Angka tidak berguna | Rate bytes/s dari delta + total counter |
| 10 | Docker stats per container mahal | CPU STB tinggi | AGT-03 dengan interval & cache sendiri |
| 11 | Aksi destruktif tanpa konfirmasi/audit/proteksi | Salah tekan bisa mematikan service kritis | Konfirmasi, audit log, `protected_containers`, `read_only` |
| 12 | `Tab` bentrok, `1-4` hardcoded | UX tabel tidak jalan; tidak skalabel | Keymap baru (§4.C), node dinamis |
| 13 | Config agent tidak dispesifikasikan | Implementasi menebak-nebak | §9.1 |
| 14 | Docker daemon mati / permission socket | Agent crash | AGT-12, SEC-07 |
| 15 | Clock skew antar STB tanpa RTC | Status kesehatan salah | Status dari waktu terima (§7) |
| 16 | Tidak ada versioning API | Upgrade parsial merusak kompatibilitas | `v1`, aturan additive, `buf breaking`, NFR-12 |
| 17 | Tidak ada deployment, testing, milestone | Sulit dieksekusi & diukur | §12, §12.1, §15 |
| 18 | Master = single point of failure | STB 2 & 3 hilang saat STB 1 mati | Fallback direct mode (§6.3, CLI-12) |
| 19 | Tidak ada cara melihat log container | Tetap harus SSH untuk debugging | `StreamContainerLogs` + log viewer (§6.4, CLI-13) |
| 20 | Agent start sebelum Tailscale siap | Gagal bind saat boot | AGT-16 + `After=tailscaled.service` |
| 21 | Log container bisa berisi escape sequence berbahaya & UTF-8 invalid | Terminal injection; error marshal proto | Sanitasi ANSI non-SGR (SEC-11), `ToValidUTF8` |
| 22 | Lokasi & ukuran data aplikasi tidak diatur | eMMC STB penuh/aus | Storage layer configurable + kuota + rotasi (§4.E) |
| 23 | Drive eksternal gagal mount → data tertulis ke folder mount point di eMMC | eMMC penuh diam-diam | Mount Guard: marker + cek `st_dev` (STOR-04), buffer RAM (STOR-05) |
| 24 | `ProtectSystem=strict` memblokir penulisan ke data dir | Agent gagal menulis audit | `StateDirectory=` + drop-in `ReadWritePaths=` dari `storage init` |
| 25 | Agent & CLI terpisah → dua artefak, CLI tidak tersedia di node | Instalasi & akses dari node merepotkan | Satu binary `serverpulse` (§4.D) + config CLI bersama |
| 26 | Layout minimal 80 kolom, padahal SSH dari HP umumnya 40–60 kolom | TUI tidak terbaca dari HP | Layout ultra-ringkas < 80 kolom (CLI-10) |
| 27 | Jika CLI hanya dipakai dari STB 1, tidak ada akses saat STB 1 mati | Kehilangan akses justru saat dibutuhkan | Rekomendasi ≥ 2 station node (§12) |
| 28 | Instalasi manual 8 langkah (user, YAML, chmod, unit, systemctl); pada uji coba nyata potongan token tertempel di luar `auth.tokens` | Setup gagal, pengguna bingung | `agent install` satu langkah + template berkomentar + pesan error yang menjelaskan (§12.1) |
| 29 | Docker lama tidak mengirim `Health` di daftar container | Status healthy/unhealthy hilang | Fallback parsing teks status `(healthy)` / `(unhealthy)` / `(health: starting)` |