# Rancangan Fitur: Otomasi Health Check, Self-Healing & Hardware Disk Guard

Dokumen ini berisi spesifikasi teknis dan rancangan arsitektur untuk fitur **Auto-Heal & Hardware Disk Guard** pada **ServerPulse**. Fitur ini dirancang khusus untuk menyelesaikan kasus pada node STB Armbian saat mengalami reboot/mati listrik (disk eksternal gagal auto-mount sehingga Docker gagal berjalan), sekaligus melindungi sistem agar tidak masuk ke dalam *infinite loop* saat perangkat keras disk (USB/SSD/HDD) mengalami kerusakan fisik (*hardware failure*).

---

## 1. Masalah & Tujuan

### Masalah di Lapangan
1. **Unmounted External Disk pasca-Boot:** Setelah STB mati listrik lalu menyala kembali, disk eksternal sering kali terlambat terinisialisasi oleh kernel sehingga `/etc/fstab` gagal melakukan auto-mount.
2. **Docker Gagal Berjalan:** Karena direktori data Docker (`data-root`) atau volume container berada di disk eksternal, daemon Docker gagal start atau berjalan dalam kondisi rusak, sehingga membutuhkan intervensi manual (`mount -a` lalu `systemctl restart docker`).
3. **Risiko Hardware Disk Rusak (I/O Error / Dead Drive):** Jika disk eksternal benar-benar mati secara fisik (kabel putus, controller mati, bad sector berat/read-only I/O error), percobaan `mount` dan `systemctl restart docker` yang berulang tanpa batas akan membebani CPU, memenuhi log, dan mempercepat keausan eMMC internal STB.

### Tujuan Solusi
* **Otomatisasi Remediasi Terukur:** Agent secara otomatis mendeteksi kondisi *unmounted disk* dan *inactive/unhealthy Docker*, lalu menjalankan urutan pemulihan (`mount` $\rightarrow$ `store.Recheck()` $\rightarrow$ `systemctl restart docker` $\rightarrow$ `docker.Refresh()`).
* **Hardware Disk Protection (Circuit Breaker):** Membatasi percobaan auto-heal secara ketat dan mendeteksi gejala kerusakan hardware (*missing block device*, *I/O error*, *read-only remount*). Jika batas terlampaui atau hardware terindikasi rusak, agent otomatis masuk ke status **`LATCHED_FAULT`** dan **menghentikan auto-heal**.
* **Manual Heal Trigger:** Menyediakan perintah CLI lokal (`serverpulse agent heal`) dan RPC gRPC jarak jauh (`TriggerHeal`) agar operator dapat memicu pengecekan ulang, mereset *circuit breaker*, dan menjalankan pemulihan setelah kabel/disk fisik diperbaiki.

---

## 2. Arsitektur & State Machine

Modul baru akan ditempatkan di `internal/healthcheck` dengan mengikuti prinsip desain ServerPulse (abstraksi interface untuk OS/Systemd/Mount agar mudah di-unit-test tanpa root/Linux).

```text
                       ┌─────────────────────────┐
                       │     HEALTHY (Normal)    │
                       └────────────┬────────────┘
                                    │ Probe gagal (Disk unmount / Docker mati)
                                    ▼
                       ┌─────────────────────────┐
        ┌─────────────►│   DEGRADED (Recovering) │
        │              └────────────┬────────────┘
        │                           │
   Cooldown selesai                 ├─► Cek Block Device & I/O Probe
   & Retry < Max                    │     ├─ Hardware Fault / EIO / Device Hilang ──┐
        │                           │     └─ Device Ada ──► Eksekusi Remediasi:       │
        │                           │          1. mount target / mount -a             │
        │                           │          2. store.Recheck()                     │
        │                           │          3. systemctl restart docker            │
        │                           │          4. collector.Docker.Refresh()          │
        │                           │                 │                               │
        │                           │                 ├─ Sukses ──► HEALTHY           │
        └───────────────────────────┴─────────────────┴─ Gagal (Attempt++)           │
                                                                 │                    │
                                                      Attempt >= MaxRetries           │
                                                                 │                    │
                                                                 ▼                    ▼
                                                       ┌───────────────────────────────┐
                                                       │    LATCHED_FAULT (Locked)     │
                                                       │  Auto-heal DIHENTIKAN TOTAL   │
                                                       └───────────────┬───────────────┘
                                                                       │
                                              Manual Heal (`agent heal` / RPC `TriggerHeal`)
                                                                       │
                                                                       ▼
                                                       Reset Counter & Jalankan Probe
```

---

## 3. Mekanisme Proteksi Disk Mati secara Hardware

Untuk mencegah *restart storm* ketika disk eksternal rusak secara fisik, engine menerapkan **3 lapis proteksi**:

### Lapis 1: Pre-Flight Hardware & Block Device Check
Sebelum menjalankan perintah `mount` atau `systemctl restart docker`, agent melakukan pemeriksaan ringan:
1. **Device Presence Check:** Jika konfigurasi menentukan UUID/LABEL/device path (atau membaca sumber device dari `/etc/fstab` untuk mount point terkait), cek apakah node perangkat di `/dev/disk/by-uuid/...` atau `/dev/...` benar-benar dikenali kernel. Jika device tidak ada sama sekali di bus USB/SATA, percobaan `mount` tidak akan dipaksakan secara agresif.
2. **Kernel/Mount I/O Health Check:**
   * Memeriksa opsi mount di `/proc/mounts` untuk mendeteksi apakah filesystem dipaksa masuk mode `ro` (*read-only*) oleh kernel akibat error disk.
   * Melakukan probe metadata ringan (`stat` / cek direktori marker tanpa menulis data baru ke disk) dan menangkap error sistem spesifik seperti `syscall.EIO` (*Input/output error*), `syscall.ENODEV` (*No such device*), atau `syscall.EROFS` (*Read-only file system*).
   * Jika terdeteksi error hardware eksplisit (`EIO` / `ENODEV` / `EROFS`), sistem dapat langsung melompat ke status **`LATCHED_FAULT`** tanpa menghabiskan sisa kuota retry.

### Lapis 2: Retry Budget & Exponential Cooldown
* **Max Attempts (`max_attempts`, default: `3`):** Jumlah maksimal siklus auto-heal yang diizinkan dalam satu jendela waktu atau sebelum sukses penuh.
* **Cooldown (`cooldown`, default: `60s`):** Jeda minimum antar-percobaan auto-heal agar daemon Docker dan bus USB memiliki waktu stabilisasi.
* **Sustain Healthy Window (`healthy_reset_after`, default: `5m`):** Counter kegagalan **hanya di-reset ke `0`** apabila sistem bertahan dalam status `HEALTHY` terus-menerus selama minimal 5 menit. Ini mencegah kasus *flapping* (disk ter-mount 10 detik lalu diskonek lagi) mengulang auto-heal tanpa henti.

### Lapis 3: Circuit Breaker (`LATCHED_FAULT`)
* Begitu `attempt >= max_attempts` atau terdeteksi error hardware fatal (`EIO`/`ENODEV`), state berubah menjadi **`LATCHED_FAULT`**.
* Dalam state `LATCHED_FAULT`:
  * **Seluruh eksekusi `mount` dan `systemctl restart docker` dihentikan total.**
  * Goroutine health check tetap berjalan dalam mode **passive-only** (hanya membaca status mount & Docker tanpa menjalankan aksi remediasi) untuk memperbarui status monitoring ke TUI/CLI.
  * Status node di TUI menampilkan peringatan eksplisit (misal: `⚠ HEAL LATCHED (Disk Fault)`).
  * State `LATCHED_FAULT` hanya dapat dibuka melalui **Manual Heal** (atau restart daemon `serverpulse-agent`).

---

## 4. Fitur Manual Heal (CLI & gRPC)

Operator dapat memicu ulang pengecekan dan remediasi kapan saja setelah memeriksa kabel USB, adaptor daya, atau mengganti disk.

### A. Perintah CLI Lokal (di Node STB)
```bash
# Menjalankan health check & remediasi sekali jalan secara manual
sudo serverpulse agent heal

# Mode dry-run: hanya diagnosa kondisi mount, device, & Docker tanpa eksekusi aksi
sudo serverpulse agent heal --dry-run

# Output JSON untuk kebutuhan scripting
sudo serverpulse agent heal -o json
```

### B. Perintah CLI Jarak Jauh (dari Laptop / HP via Master/Worker)
```bash
# Memicu manual heal pada node tertentu melalui gRPC
serverpulse heal stb-2
```

### Alur Eksekusi Manual Heal
1. Menerima permintaan dengan `request_id` unik (dicatat ke audit log `component=audit` dan `component=healthcheck`).
2. Me-reset status `LATCHED_FAULT` dan mengatur ulang `attempt = 0`.
3. Menjalankan siklus pengecekan & remediasi secara sinkron dengan batas waktu (`timeout`, misal `30s`).
4. Mengembalikan laporan terstruktur berisi:
   * Status sebelum & sesudah (`HEALTHY`, `DEGRADED`, `LATCHED_FAULT`).
   * Daftar aksi yang dijalankan (misal: `mount /mnt/data: ok`, `storage.recheck: ok`, `docker.restart: ok`).
   * Pesan error hardware/OS jika remediasi kembali gagal (dan jika kembali gagal karena hardware error, state otomatis kembali terkunci ke `LATCHED_FAULT`).

---

## 5. Rancangan Perubahan Kode & Konfigurasi

### 5.1 Konfigurasi `agent.yaml` (`internal/config`)
Tambahan field pada struct `config.Agent` (dengan validasi `KnownFields(true)`):

```yaml
healthcheck:
  enabled: true
  interval: 20s                 # Interval pengecekan rutin di background
  startup_delay: 5s             # Jeda awal saat daemon baru menyala
  mounts:
    - path: /mnt/external       # Mount point disk eksternal yang wajib aktif
      device_hint: ""           # Opsional: /dev/disk/by-uuid/... untuk cek eksistensi hardware
      marker_file: .serverpulse-storage # Opsional: file penanda validitas mount
  auto_mount: true              # Jalankan mount <path> / mount -a jika unmount
  auto_restart_docker: true     # Restart systemd docker.service setelah mount pulih atau docker mati
  docker_service: docker.service
  max_attempts: 3               # Batas percobaan auto-heal sebelum LATCHED_FAULT
  cooldown: 60s                 # Jeda antar percobaan auto-heal
  healthy_reset_after: 5m       # Durasi sehat untuk mereset counter kegagalan
  command_timeout: 25s          # Timeout per eksekusi mount / systemctl
```

### 5.2 Kontrak Protobuf (`proto/serverpulse/v1/pulse.proto`)
Penambahan aditif pada API `v1`:

1. **Enum & Message Status di `NodeSnapshot`:**
   ```protobuf
   enum HealState {
     HEAL_STATE_UNSPECIFIED = 0;
     HEAL_STATE_HEALTHY = 1;
     HEAL_STATE_DEGRADED = 2;
     HEAL_STATE_LATCHED_FAULT = 3;
   }

   message HealthCheckStatus {
     HealState state = 1;
     uint32 attempts = 2;
     uint32 max_attempts = 3;
     string last_issue = 4;          // Contoh: "mount /mnt/external: device not found (ENODEV)"
     string last_action = 5;         // Contoh: "mount + docker_restart"
     int64 last_heal_unix_ms = 6;
     bool hardware_fault = 7;        // True jika terdeteksi EIO / ENODEV / EROFS
   }
   ```
   Tambahkan field `optional HealthCheckStatus health_check = <next_id>;` pada `NodeSnapshot`.

2. **RPC Baru untuk Manual Heal:**
   ```protobuf
   message TriggerHealRequest {
     string node_id = 1;
     bool dry_run = 2;
     string request_id = 3;
   }

   message TriggerHealResponse {
     HealthCheckStatus status = 1;
     repeated string actions_taken = 2;
     string message = 3;
   }

   // Di dalam service PulseService:
   rpc TriggerHeal(TriggerHealRequest) returns (TriggerHealResponse);
   ```
   *Catatan Wajib:* Daftarkan `/serverpulse.v1.PulseService/TriggerHeal` ke `methodScopes` di `internal/auth/interceptor.go` dengan scope minimal `admin` (setara `ContainerAction`), serta dukung proxying Master $\rightarrow$ Worker di `internal/server`.

### 5.3 Struktur Paket `internal/healthcheck`
```text
internal/healthcheck/
├── check.go        # Interface OS/Systemd/Mount (SystemProbe) & implementasi Linux asli
├── engine.go       # State machine, circuit breaker, hardware fault detector, & loop Run(ctx)
├── engine_test.go  # Unit test lengkap dengan fakeProbe & fakeClock (uji reboot, EIO, latch, manual heal)
└── status.go       # Thread-safe snapshot status untuk collector & gRPC server
```

**Interface Utama (`check.go`) untuk Kemudahan Unit Testing:**
```go
type SystemProbe interface {
    // Cek apakah path ter-mount pada device berbeda dari root, opsi mount (rw/ro), & error I/O
    CheckMount(ctx context.Context, path string, marker string) (MountInfo, error)
    // Cek keberadaan block device fisik (misal /dev/disk/by-uuid/...)
    DeviceExists(deviceHint string) (bool, error)
    // Jalankan mount spesifik atau fallback mount -a
    Mount(ctx context.Context, path string) error
    // Cek apakah systemd unit docker aktif dan socket merespons
    IsDockerActive(ctx context.Context, unit string) (bool, error)
    // Restart layanan docker via systemd
    RestartDocker(ctx context.Context, unit string) error
}
```

### 5.4 Wiring di `internal/agent/run.go`
1. Inisialisasi `hcEngine := healthcheck.New(cfg.HealthCheck, probe, store.Recheck, col.Docker.Refresh, auditLog)`.
2. Jalankan `go hcEngine.Run(ctx)` bersamaan dengan `col.Run(ctx)` dan `store.Run(...)`.
3. Hubungkan `col.HealthCheck = hcEngine.Status` agar setiap `NodeSnapshot` otomatis membawa status health check terbaru.
4. Hubungkan `server.Options.Healer = hcEngine` untuk melayani RPC `TriggerHeal`.

---

## 6. Skenario Pengujian (Test Plan)

Sebelum fitur dinyatakan selesai, pengujian otomatis di `internal/healthcheck/engine_test.go` wajib mencakup skenario berikut:

1. **Skenario Reboot Normal (Disk Unmount $\rightarrow$ Auto-Heal Sukses):**
   * Awal: `CheckMount` mengembalikan `mounted=false`, `DeviceExists=true`.
   * Ekspektasi: Engine memanggil `Mount()`, `store.Recheck()`, `RestartDocker()`, dan `Docker.Refresh()`. State kembali ke `HEALTHY`.
2. **Skenario Kabel Disk Putus / Mati Total (`ENODEV` / `DeviceExists=false`):**
   * Awal: `DeviceExists` mengembalikan `false` atau `CheckMount` mengembalikan `syscall.ENODEV`.
   * Ekspektasi: Engine **tidak** memanggil `RestartDocker()` berulang kali; state langsung masuk ke `LATCHED_FAULT` dengan `hardware_fault = true`.
3. **Skenario Disk Bad Sector / Read-Only (`syscall.EIO` / `ro`):**
   * Awal: `CheckMount` mendeteksi opsi `ro` atau `syscall.EIO`.
   * Ekspektasi: Auto-heal dihentikan dan masuk ke `LATCHED_FAULT`.
4. **Skenario Flapping (Disk Mount lalu Putus Lagi < 5 Menit):**
   * Ekspektasi: Counter `attempts` tidak di-reset sebelum `healthy_reset_after` tercapai. Setelah 3x gagal, engine masuk `LATCHED_FAULT`.
5. **Skenario Manual Heal (`TriggerHeal`):**
   * Awal: Engine dalam state `LATCHED_FAULT`, kemudian operator memperbaiki disk (`DeviceExists=true`) dan memanggil `TriggerHeal(dryRun=false)`.
   * Ekspektasi: Latch terbuka, `Mount()` dan `RestartDocker()` dijalankan, dan state kembali `HEALTHY`.