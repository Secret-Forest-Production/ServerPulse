# Arsitektur Kode ServerPulse

Dokumen ini menjelaskan **bagaimana file-file saling terhubung**, supaya kamu bisa membaca, mengubah, dan menambah fitur sendiri. Untuk *apa* yang harus dibangun (requirement), lihat [`prd.md`](../prd.md). Dokumen ini fokus ke *bagaimana* kodenya bekerja saat ini.

> Status saat ini (milestone M1): agent sudah jalan dan teruji di STB. **Belum ada:** TUI/CLI client, agregasi master→worker (M2), aksi container & log stream (M3), storage layer.

---

## 1. Peta Folder

```text
serverpulse/
├── cmd/serverpulse/main.go      ← satu-satunya `main`. Hanya memanggil cli.NewRoot()
├── proto/serverpulse/v1/        ← kontrak gRPC (sumber kebenaran API)
├── gen/serverpulse/v1/          ← kode Go HASIL GENERATE dari proto. Jangan diedit manual
└── internal/                    ← semua logika (tidak bisa di-import dari luar module)
    ├── cli/        root command cobra (`serverpulse ...`)
    ├── agent/      command `serverpulse agent ...` + merangkai daemon + installer
    │   └── templates/   agent.yaml & unit systemd (ditanam ke binary via go:embed)
    ├── collector/  mengambil metrik OS (gopsutil) & daftar container (Docker)
    ├── server/     implementasi service gRPC PulseService
    ├── auth/       token, scope, interceptor gRPC, rate limit
    ├── config/     baca + validasi agent.yaml
    ├── netutil/    helper alamat Tailscale
    ├── exitcode/   kode exit proses (0–7)
    └── version/    info versi build
```

**Aturan arah dependensi:** paket di kiri boleh meng-import paket di kanan, tidak sebaliknya.

```mermaid
flowchart LR
    main[cmd/serverpulse] --> cli
    main --> exitcode
    cli --> agent
    cli --> version
    agent --> server
    agent --> collector
    agent --> auth
    agent --> config
    agent --> netutil
    agent --> exitcode
    agent --> version
    agent --> gen
    server --> auth
    server --> version
    server --> gen[gen/serverpulse/v1]
    collector --> gen
    auth --> netutil
    auth --> gen
    config --> netutil
```

`collector`, `auth`, `config`, dan `netutil` **tidak saling tahu tentang `agent`**. Hanya `agent` yang merangkai semuanya. Jadi kalau mau mengubah cara agent dinyalakan, cukup lihat `internal/agent/run.go`.

---

## 2. Dari `main` sampai Command Dijalankan

```text
cmd/serverpulse/main.go
  └─ cli.NewRoot()                         internal/cli/root.go
       ├─ (tanpa subcommand) → TUI (belum ada, hanya cetak pesan)
       ├─ version                          → version.String()
       └─ agent.NewCommand()               internal/agent/cmd.go
            ├─ run        → newRunCmd()        → agent.Run()            (run.go)
            ├─ install    → newInstallCmd()    → installer.install()    (install.go)
            ├─ uninstall  → newUninstallCmd()  → installer.uninstall()  (install.go)
            ├─ token new|hash                  → auth.NewToken / auth.Hash
            └─ config validate|init            → config.LoadAgent / RenderConfig (template.go)
```

**Penanganan error:** setiap command mengembalikan `error`. Kalau error itu perlu kode exit khusus, bungkus dengan `exitcode.Wrap(exitcode.Usage, err)`. `main.go` lalu mencetak `error: ...` dan keluar dengan `exitcode.Of(err)`. Jangan memanggil `os.Exit` di dalam command.

---

## 3. Alur `serverpulse agent run` (daemon)

File utama: [`internal/agent/run.go`](../internal/agent/run.go)

```mermaid
sequenceDiagram
    participant Cmd as cmd.go newRunCmd
    participant Cfg as config.LoadAgent
    participant Run as run.go Run()
    participant Col as collector.Collector
    participant Srv as server + grpc.Server

    Cmd->>Cfg: baca /etc/serverpulse/agent.yaml
    Cfg-->>Cmd: *config.Agent (sudah divalidasi)
    Cmd->>Run: Run(ctx, cfg, log)  [ctx batal saat Ctrl+C/SIGTERM]
    Run->>Run: auth.NewVerifier + auth.NewGuard (dari cfg.Auth)
    Run->>Col: newCollector(cfg) → go col.Run(ctx)
    Run->>Run: listenWithRetry (tunggu IP Tailscale ≤ 2 menit)
    Run->>Srv: server.New(opts, LocalCluster{Local: col.Snapshot})
    Run->>Srv: server.NewGRPCServer(svc, guard) → Serve(lis)
    Note over Run: blok sampai ctx selesai
    Run->>Srv: GracefulStop (maks 5 dtk, lalu Stop paksa)
```

Poin penting:
- **`LocalCluster{Local: col.Snapshot}`** adalah "lem" antara collector dan server. Server tidak tahu apa itu collector. Dia hanya memanggil fungsi `Local()` setiap kali butuh snapshot. Di M2, master akan memakai implementasi `server.Cluster` lain yang menggabungkan data worker.
- **`ctx`** dibuat oleh `signal.NotifyContext` di `cmd.go`. Saat dibatalkan, collector berhenti dan server dimatikan.

---

## 4. Collector: Dari Mana Datanya

Folder: [`internal/collector/`](../internal/collector/)

```text
            ┌──────────────── Collector.Run(ctx) ───────────────┐
            │                                                    │
 gopsutil ──► SystemSource ──► System.Sample() ── tiap 2 dtk ──► latest (atomic)
 (OS)        (source.go)       (system.go)                        │
                                                                  ├─► Collector.Snapshot()
 Docker ────► DockerSource ──► Docker.Run() ── tiap 5 dtk ──────► state (mutex)   → *NodeSnapshot
 daemon      (docker.go)      + event Docker (debounce 300 ms)    │
            └────────────────────────────────────────────────────┘
```

| File | Isi | Hal yang perlu diingat |
| --- | --- | --- |
| `source.go` | Interface `SystemSource` + `GopsutilSource` (implementasi asli) | Semua akses OS lewat interface ini, supaya test bisa memakai data palsu |
| `system.go` | `System.Sample()` mengubah data mentah jadi `pulsev1.SystemMetrics` | CPU & network adalah **rate**, jadi `System` menyimpan sampel sebelumnya (`prevCPU`, `prevNet`). Hanya boleh dipanggil dari satu goroutine. |
| `docker.go` | `DockerSource` + `MobyDockerSource`, loop `Docker.Run()` | Kalau Docker error, **daftar terakhir tetap disimpan** dan `Err` diisi. `Refresh()` memaksa list ulang. |
| `collector.go` | `Collector` = System + Docker + info host, dan `Snapshot()` | `Snapshot()` aman dipanggil dari goroutine mana pun (memakai atomic/mutex) |

**Prinsip "jangan gagal total":** kalau satu probe gagal (misalnya disk tanpa izin), `Sample()` tetap mengembalikan metrik lain dan error-nya digabung. Collector hanya me-log error saat **teks error berubah**, supaya log tidak banjir.

---

## 5. Satu Request gRPC dari Awal sampai Akhir

Contoh: laptop memanggil `WatchCluster`.

```mermaid
sequenceDiagram
    participant C as Client (grpcurl/CLI)
    participant G as grpc.Server
    participant R as recoverStream (server.go)
    participant A as Guard.Stream (auth/interceptor.go)
    participant S as Server.WatchCluster (server.go)
    participant L as LocalCluster → Collector.Snapshot

    C->>G: WatchCluster + header "authorization: Bearer spk_..."
    G->>R: interceptor 1: tangkap panic
    R->>A: interceptor 2: authorize()
    A->>A: 1. AllowPeer? (IP Tailscale/loopback)
    A->>A: 2. Limiter.Blocked? (≥10 gagal/menit)
    A->>A: 3. Verifier.Verify(token) → Identity
    A->>A: 4. methodScopes[method] ≤ Identity.Scope?
    A->>S: ctx berisi Identity (auth.FromContext)
    loop tiap interval (default 2 dtk)
        S->>L: cluster.Snapshot()
        L-->>S: []*NodeSnapshot
        S-->>C: WatchClusterResponse
    end
```

Urutan interceptor diatur di `server.NewGRPCServer()`:
`grpc.ChainStreamInterceptor(recoverStream(log), guard.Stream())`.

Hasil dari tiap pemeriksaan di `authorize()`:

| Gagal di | Kode gRPC |
| --- | --- |
| Peer bukan Tailscale/loopback | `PermissionDenied` |
| Terlalu banyak gagal | `ResourceExhausted` |
| Token kosong / salah | `Unauthenticated` |
| Method tidak terdaftar di `methodScopes` | `PermissionDenied` |
| Scope kurang (mis. `read` memanggil `ContainerAction`) | `PermissionDenied` |

Health check (`/grpc.health.v1.Health/`) **melewati pengecekan token**, tapi tetap melalui pengecekan peer.

---

## 6. Config: dari File YAML ke Struct

File: [`internal/config/agent.go`](../internal/config/agent.go), [`types.go`](../internal/config/types.go)

```text
LoadAgent(path)
  ├─ os.ReadFile
  ├─ checkPermissions      (Linux: file harus 600, SEC-09)
  └─ ParseAgent(raw)
       ├─ os.ExpandEnv          ${VAR} diganti env
       ├─ checkTopLevel         pesan jelas kalau file kosong / diawali "- "
       ├─ DefaultAgent()        nilai default dulu…
       ├─ yaml Decode           …lalu ditimpa isi file (KnownFields = key salah ketik DITOLAK)
       └─ Validate()            kumpulkan SEMUA error sekaligus (errors.Join)
```

- `Duration` menerima `2s`, `5m`, juga `90d`. `ByteSize` menerima `512MB`, `1GB`.
- Template `agent.yaml` untuk user ada di `internal/agent/templates/agent.yaml.tmpl`. `RenderConfig()` **selalu memvalidasi hasil render**, jadi template yang menghasilkan config invalid akan langsung ketahuan oleh test.

---

## 7. Installer (`serverpulse agent install`)

File: [`internal/agent/install.go`](../internal/agent/install.go), [`template.go`](../internal/agent/template.go)

```text
newInstallCmd (cmd.go)
  └─ requireLinuxRoot()
  └─ newSystemInstaller().install(ctx, opts)
        1. installBinary     salin os.Executable() → /usr/local/bin/serverpulse (tulis .new lalu rename)
        2. ensureUser        id / useradd / getent group docker / usermod
        3. buildParams + RenderConfig → writeFile agent.yaml (600) → chown
           (dilewati kalau file sudah ada & tanpa --force → mode upgrade)
        4. renderUnit → writeFile unit systemd → systemctl daemon-reload
        5. systemctl enable + restart
        6. health(): gRPC health check ke alamat listen (≤ 20 dtk)
        7. summary(): token baru, perintah uji, perintah untuk node berikutnya
```

**Kenapa struct `installer` punya field `root`, `run`, `executable`, `health`?** Supaya bisa dites tanpa Linux dan tanpa root. Di test (`install_test.go`), `root` diisi folder sementara, dan `run` diganti fungsi palsu yang hanya mencatat command. Kalau kamu menambah langkah baru di installer, **jangan memanggil `exec.Command` atau path absolut secara langsung**. Selalu lewat `i.run(...)` dan `i.path(...)`.

---

## 8. Proto & Kode Generate

```text
proto/serverpulse/v1/pulse.proto  ──(task proto = buf lint + buf generate)──►  gen/serverpulse/v1/
                                                                                ├─ pulse.pb.go       (message)
                                                                                └─ pulse_grpc.pb.go  (interface server/client)
```

- Setiap RPC punya `XxxRequest` / `XxxResponse` sendiri (aturan `buf lint` STANDARD).
- `Server` di `internal/server/server.go` meng-embed `pulsev1.UnimplementedPulseServiceServer`, jadi RPC yang belum ditulis otomatis mengembalikan `Unimplemented`.
- **Jangan menghapus atau mengganti nomor field.** Hanya boleh menambah (cek dengan `task proto:breaking`).

---

## 9. Resep: Menambah Fitur Sendiri

### 9.1 Menambah metrik baru (contoh: jumlah proses)

1. **Proto:** tambahkan field di `message SystemMetrics`, misalnya `uint32 process_count = 15;` (pakai nomor baru, jangan memakai ulang nomor lama).
2. `task proto` untuk regenerate `gen/`.
3. **Source:** tambahkan method ke interface `SystemSource` (`collector/source.go`) dan implementasikan di `GopsutilSource`.
4. **Sample:** isi field baru di `System.Sample()` (`collector/system.go`). Kalau gagal, tambahkan ke `errs` dan jangan `return`.
5. **Test:** tambahkan method yang sama di `fakeSystem` (`collector/system_test.go`). Kalau tidak, test tidak akan compile. Lalu tulis test-nya.

### 9.2 Menambah RPC baru

1. **Proto:** `rpc NamaBaru(NamaBaruRequest) returns (NamaBaruResponse);` beserta kedua message-nya.
2. `task proto`.
3. **Implementasi:** tambahkan method `func (s *Server) NamaBaru(...)` di `internal/server/server.go`.
4. **⚠️ Wajib:** daftarkan di `methodScopes` (`internal/auth/interceptor.go`) dengan scope minimalnya. **Kalau lupa, RPC akan selalu ditolak `PermissionDenied`.** Ini disengaja, supaya RPC baru tidak terbuka tanpa sengaja.
5. **Test:** pakai `newHarness()` di `server/server_test.go`. Harness ini menjalankan server sungguhan di memori (`bufconn`) lengkap dengan auth.

### 9.3 Menambah key di `agent.yaml`

1. Tambahkan field ber-tag `yaml:"nama_key"` di struct yang sesuai (`config/agent.go`).
2. Isi nilai default di `DefaultAgent()`.
3. Tambahkan pengecekan di `Validate()` kalau perlu.
4. Kalau user perlu tahu, tambahkan ke `internal/agent/templates/agent.yaml.tmpl` beserta komentarnya.
5. Perbarui contoh config di `prd.md` §9.1.

Karena decoder memakai `KnownFields(true)`, key yang ada di file tapi **tidak ada di struct** akan membuat agent menolak start.

### 9.4 Menambah command CLI

- Command agent masuk ke `internal/agent/cmd.go` dan didaftarkan di `NewCommand()`.
- Command client (nanti: `status`, `logs`, ...) masuk ke `internal/cli/` dan didaftarkan di `NewRoot()`.
- Tulis output ke `cmd.OutOrStdout()` / `cmd.ErrOrStderr()`, **bukan** `fmt.Println`, supaya bisa dites.
- Error yang butuh kode exit khusus dibungkus `exitcode.Wrap(...)`.

### 9.5 Mengerjakan fitur yang belum ada

| Fitur | Mulai dari |
| --- | --- |
| `ContainerAction` (start/stop/restart) | Tambahkan method aksi di `collector.DockerSource` + `MobyDockerSource` (`ContainerStart/Stop/Restart` dari moby client), lalu `Server.ContainerAction`. Panggil `Docker.Refresh()` setelah sukses. Scope sudah terdaftar sebagai `admin`. |
| `StreamContainerLogs` | Paket baru `internal/logs` (demux `stdcopy`, batching, buffer). Lihat PRD §6.4. |
| Master agregasi (M2) | Paket baru `internal/aggregator` yang mengimplementasikan `server.Cluster`, lalu ganti `LocalCluster` di `run.go` saat `cfg.Mode == "master"`. |
| TUI | `internal/tui` (Bubbletea), dipanggil dari `RunE` root di `internal/cli/root.go`. |

---

## 10. Pola Test yang Dipakai

| Yang dites | Caranya | Contoh file |
| --- | --- | --- |
| Logika murni (hitung CPU, rate network, filter disk) | Panggil fungsinya langsung | `collector/system_test.go` |
| Komponen yang butuh OS/Docker | Interface + implementasi palsu (`fakeSystem`, `fakeDocker`) | `collector/*_test.go` |
| Server gRPC + auth | `bufconn` (gRPC di memori) via `newHarness()` | `server/server_test.go` |
| Installer | Folder sementara + `fakeSystem.run` yang mencatat command | `agent/install_test.go` |
| Config | String YAML → `ParseAgent` | `config/agent_test.go` |

```bash
task test                                            # semua test
go test ./internal/collector -run TestNetRates -v    # satu test saja
```

---

## 11. Siklus Kerja Sehari-hari

```bash
# ubah proto?            → task proto
# ubah kode?             → task test
# coba agent di laptop   → go run ./cmd/serverpulse agent run --config dev.yaml
#                          (pakai listen: "127.0.0.1:17443" atau "tailscale:17443")
# build untuk STB        → task build:linux:arm64
# deploy/upgrade di STB  → scp bin/serverpulse-linux-arm64 user@stb-1:serverpulse
#                          lalu: sudo ./serverpulse agent install --yes
```
