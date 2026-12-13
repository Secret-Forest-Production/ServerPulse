# Arsitektur Kode ServerPulse

Dokumen ini menjelaskan **bagaimana file-file saling terhubung**, supaya kamu bisa membaca, mengubah, dan menambah fitur sendiri. Untuk *apa* yang harus dibangun (requirement), lihat [`prd.md`](../prd.md). Dokumen ini fokus ke *bagaimana* kodenya bekerja saat ini.

> Status saat ini: **M1, M2, M3, dan M4 (Fase 1–5 + Auto-Heal & Hardware Disk Guard) selesai**.

---

## 1. Peta Folder

```text
serverpulse/
├── cmd/serverpulse/main.go      ← satu-satunya `main`. Hanya memanggil cli.NewRoot()
├── proto/serverpulse/v1/        ← kontrak gRPC (sumber kebenaran API)
├── gen/serverpulse/v1/          ← kode Go HASIL GENERATE dari proto. Jangan diedit manual
└── internal/                    ← semua logika (tidak bisa di-import dari luar module)
    ├── cli/        root command cobra (`serverpulse ...`): dashboard, status, version, config
    ├── cliconfig/  baca + validasi config CLI (~/.config/serverpulse/config.yaml)
    ├── client/     koneksi gRPC ke agent + Watcher (stream + reconnect otomatis)
    ├── tui/        dashboard Bubble Tea v2 (model, view, format, logview, sparkline)
    ├── termsafe/   buang escape sequence berbahaya dari teks log (hanya warna/SGR yang lolos)
    ├── agent/      command `serverpulse agent ...` + merangkai daemon + installer
    │   └── templates/   agent.yaml & unit systemd (ditanam ke binary via go:embed)
    ├── aggregator/ (master) menarik stream dari tiap worker & menggabungkannya
    ├── nodecache/  cache alamat worker di laptop (untuk fallback)
    ├── collector/  mengambil metrik OS (gopsutil) & daftar container (Docker)
    ├── logs/       (agent) baca log Docker: demux, potong baris, batch, buffer
    ├── storage/    (agent) data_dir: audit, log file, state; kuota, rotasi, mount guard
    ├── healthcheck/(agent) auto-heal disk unmount & Docker + circuit breaker LATCHED_FAULT
    ├── server/     implementasi service gRPC PulseService
    ├── auth/       token, scope, interceptor gRPC, rate limit
    ├── config/     baca + validasi agent.yaml
    ├── netutil/    helper alamat Tailscale
    ├── exitcode/   kode exit proses (0–7)
    ├── upgrade/    self-upgrade CLI & agent dari GitHub Releases (verifikasi SHA-256)
    └── version/    info versi build
```

**Aturan arah dependensi:** paket di kiri boleh meng-import paket di kanan, tidak sebaliknya.

```mermaid
flowchart LR
    main[cmd/serverpulse] --> cli
    main --> exitcode
    cli --> agent
    cli --> version
    cli --> upgrade
    cli --> tui
    cli --> client
    cli --> cliconfig
    tui --> client
    client --> auth
    client --> gen
    cliconfig --> config
    agent --> server
    agent --> aggregator
    aggregator --> client
    aggregator --> config
    cli --> nodecache
    tui --> termsafe
    tui --> version
    agent --> collector
    agent --> storage
    storage --> config
    collector --> logs
    server --> logs
    server --> collector
    agent --> auth
    agent --> config
    agent --> netutil
    agent --> exitcode
    agent --> upgrade
    agent --> version
    agent --> gen
    upgrade --> exitcode
    upgrade --> version
    server --> auth
    server --> version
    server --> gen[gen/serverpulse/v1]
    collector --> gen
    auth --> netutil
    auth --> gen
    config --> netutil
```

`collector`, `logs`, `storage`, `auth`, `config`, dan `netutil` **tidak saling tahu tentang `agent`**. Hanya `agent` yang merangkai semuanya. Jadi kalau mau mengubah cara agent dinyalakan, cukup lihat `internal/agent/run.go`.

---

## 2. Dari `main` sampai Command Dijalankan

```text
cmd/serverpulse/main.go
  └─ cli.NewRoot()                         internal/cli/root.go
       ├─ (tanpa subcommand) → runDashboard()  internal/cli/dashboard.go  (lihat §8)
        ├─ status            → getCluster() per endpoint → tabel / -o json   (status.go)
       ├─ heal <node>       → TriggerHeal RPC ke node target               (heal_cmd.go, lihat §8h)
       ├─ config init|add|remove|list|validate|path → cliconfig + testEndpoints() (config.go, config_endpoints.go)
       ├─ version [--local]                → versi lokal + versi agent tiap node (version.go, lihat §8f)
       └─ agent.NewCommand()               internal/agent/cmd.go
            ├─ run        → newRunCmd()        → agent.Run()            (run.go)
            ├─ install    → newInstallCmd()    → installer.install()    (install.go)
            ├─ uninstall  → newUninstallCmd()  → installer.uninstall()  (install.go)
            ├─ token new|hash                  → auth.NewToken / auth.Hash
            ├─ worker add|remove|list          → config.AddWorker… (cluster_cmd.go)
            ├─ cluster join|show-hash          → config.SetClusterTokenHash… (cluster_cmd.go)
            ├─ storage init|status             → storage.Prepare / storage.Inspect (storage_cmd.go, lihat §8g)
            ├─ heal [--dry-run] [-o json]      → healthcheck.Engine.TriggerHeal (heal_cmd.go, lihat §8h)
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
    Cmd->>Cmd: storage.Open(data_dir) + logger (journald / file, §8g)
    Cmd->>Run: Run(ctx, cfg, log, store)  [ctx batal saat Ctrl+C/SIGTERM]
    Run->>Run: auth.NewVerifier + auth.NewGuard (dari cfg.Auth)
    Run->>Run: go store.Run (flush + cek storage), SIGHUP → store.Recheck
    Run->>Col: newCollector(cfg, store) → go col.Run(ctx)
    Run->>Run: listenWithRetry (tunggu IP Tailscale ≤ 2 menit)
    Run->>Srv: server.New(opts, LocalCluster{Local: col.Snapshot})
    Run->>Srv: server.NewGRPCServer(svc, guard) → Serve(lis)
    Note over Run: blok sampai ctx selesai
    Run->>Srv: GracefulStop (maks 5 dtk, lalu Stop paksa)
    Run->>Run: hentikan store terakhir → flush audit/state yang tersisa
```

Poin penting:
- **`server.Cluster`** adalah "lem" antara sumber data dan server. Server tidak tahu dari mana datanya; dia hanya memanggil `Nodes()` dan `Snapshot()`.
  - **Worker / VPS / master tanpa worker:** `server.LocalCluster{Local: col.Snapshot}`, hanya node sendiri.
  - **Master dengan worker:** `aggregator.Aggregator` (lihat §8b).
- **`ctx`** dibuat oleh `signal.NotifyContext` di `cmd.go`. Saat dibatalkan, collector berhenti dan server dimatikan. Store dihentikan **paling akhir**, supaya catatan audit dari request terakhir masih sempat ditulis.
- **`server.Options`** juga membawa `Actor` (aksi container), `Logs` (log stream), dan `Audit` (logger audit ke journald + file). Ketiganya diisi di `run.go`.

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
| `collector.go` | `Collector` = System + Docker + info host, dan `Snapshot()` | `Snapshot()` aman dipanggil dari goroutine mana pun (memakai atomic/mutex). Status storage diambil dari `Options.Storage` (= `store.Status`). |
| `actions.go` | `Docker.Resolve` (ID / nama / awalan ID ≥ 4) dan `Docker.Act` (start/stop/restart) | Lihat §8d |
| `logs.go` | `MobyDockerSource.ContainerLogs` dan `Docker.StreamLogs` | Jembatan ke paket `internal/logs` (§8e) |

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
- Kategori storage punya default sendiri (`defaultCategories`). `Storage.StorageCategories()` menggabungkan default dengan isi file, jadi `audit: { max_size: 64MB }` tetap aktif dan tetap punya retensi 90 hari. Karena itu `enabled` bertipe `*bool`.
- Untuk mengubah `agent.yaml` dari command (`worker add`, `cluster join`, `storage init`), pakai helper di `config/edit.go`. Helper itu mengedit pohon `yaml.Node` (komentar user tetap ada) dan memvalidasi hasilnya dengan `ParseAgent`.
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

newUninstallCmd → installer.uninstall()
        stop + disable, hapus unit DAN folder drop-in serverpulse-agent.service.d/
        --purge: juga /etc/serverpulse, /var/lib/serverpulse, binary, dan user
        (data_dir di drive eksternal TIDAK dihapus)
```

**Kenapa struct `installer` punya field `root`, `run`, `executable`, `health`?** Supaya bisa dites tanpa Linux dan tanpa root. Di test (`install_test.go`), `root` diisi folder sementara, dan `run` diganti fungsi palsu yang hanya mencatat command. Kalau kamu menambah langkah baru di installer, **jangan memanggil `exec.Command` atau path absolut secara langsung**. Selalu lewat `i.run(...)` dan `i.path(...)`.

---

## 8. Alur CLI Dashboard (TUI)

File: [`internal/cli/dashboard.go`](../internal/cli/dashboard.go), [`internal/client/client.go`](../internal/client/client.go), [`internal/tui/`](../internal/tui/)

```mermaid
flowchart LR
    cfg[cliconfig.Load] --> dash[runDashboard]
    dash -->|1 per endpoint| w1[client.Watcher home]
    dash -->|1 per endpoint| w2[client.Watcher vps]
    w1 -->|StateEvent / SnapshotEvent| ch[(events chan)]
    w2 --> ch
    ch -->|waitEvent cmd| upd[Model.Update → apply]
    upd --> view[Model.View → render]
    keys[keyboard] --> upd
    upd -->|R| rc[Watcher.Reconnect]
```

**Watcher** (`client.go`), satu per endpoint, jalan di goroutine sendiri:

```text
Run(ctx)
  loop:
    emit StateEvent{Connecting / Reconnecting(n)}
    session():  GetAgentInfo (timeout 5 dtk)
                WatchCluster stream → tiap pesan: emit SnapshotEvent
                (StateConnected dikirim saat snapshot PERTAMA tiba)
    stream putus →
      UNAUTHENTICATED → emit AuthFailed, TUNGGU Reconnect() (tidak retry sendiri)
      error lain      → attempt++, tunggu Backoff(attempt) = 1s,2s,4s…30s ±20%
                        (sesi sehat > 1 menit me-reset attempt)
```

**Model** (`tui/model.go`) menyimpan snapshot terakhir **per node_id** (`nodes map`). Itu sebabnya data dari endpoint `home` (master, berisi 3 STB) dan `vps` bisa digabung di satu sidebar.

| File | Isi |
| --- | --- |
| `model.go` | State (node terpilih, fokus panel, cursor, filter, sort, `history` sparkline), `Update` (event, tick 1 dtk, tombol), `status()` (ONLINE→STALE→OFFLINE berdasarkan umur data di sisi CLI), `containers()` (filter + sort) |
| `view.go` | `render()` memilih layout menurut lebar: **≥ 100** sidebar, **80–99** tab node, **< 80** satu panel per layar (HP). `box()` menggambar panel berukuran tepat w×h. Juga baris `STORE`, sparkline CPU/NET, tanda ⚠ (agent outdated / storage bermasalah), dan peringatan API di header. |
| `sparkline.go` | `ringBuffer` (60 sampel) & renderer sparkline Unicode (`▁▂▃▄▅▆▇█`) untuk tren CPU (skala tetap 0–100%) dan network (auto-scale) per node, dideduplikasi berdasarkan `LastSeen` |
| `actions.go` | Tombol `s`/`x`/`r`, konfirmasi y/N, toast hasil (§8d) | |
| `logview.go` | Log viewer layar penuh (`l` / Enter, §8e) | |
| `format.go` | Warna (palet ANSI 16 agar cocok di tema gelap/terang), `gauge`, `humanBytes`, `fit` (potong + pad, aman untuk ANSI) |

**Aturan render:** setiap frame harus **tepat** seukuran terminal. Kalau ada baris yang lebih lebar dari layar, terminal akan membungkusnya dan seluruh layout rusak. `TestRenderFitsTerminal` mengecek ini di 7 ukuran layar dan 3 fokus panel. Jalankan test itu setiap kali kamu mengubah `view.go`.

## 8b. Master: Aggregator (M2)

File: [`internal/aggregator/aggregator.go`](../internal/aggregator/aggregator.go)

```text
run.go (mode master + ada workers)
  └─ aggregator.New(Options{Local, Workers, ClusterToken, timing…})
       └─ Run(ctx): 1 goroutine + 1 client.Watcher PER WORKER (token = cluster_client.token)
             event SnapshotEvent → simpan {snapshot, receivedAt = jam MASTER}
             event StateEvent    → simpan status koneksi + teks error
             AuthFailed          → Reconnect() tiap 60 dtk (operator mungkin sedang memperbaiki config)
  Snapshot(): [node lokal] + [tiap worker, urutan config]
       status dihitung dari umur data: ≤ stale_after ONLINE, ≤ offline_after STALE, sisanya OFFLINE
       worker belum pernah terhubung → placeholder OFFLINE (tetap muncul di CLI)
  Nodes():    node lokal + tiap worker {mode WORKER, direct_address = alamat di config}
```

Kenapa memakai **jam master**? STB tanpa RTC sering salah jam saat boot, jadi timestamp dari worker tidak bisa dipercaya untuk menghitung "berapa lama sejak update terakhir".

Pengaturan cluster di sisi node: master menyimpan `workers:` + `cluster_client.token` (plaintext), sedangkan worker menyimpan `auth.cluster_token_sha256`. Command `agent worker add` (di master) dan `agent cluster join` (di worker) mengedit keduanya lewat `internal/config/edit.go` tanpa merusak komentar, lalu me-restart agent.

## 8c. CLI: Fallback ke Worker (M2)

File: [`internal/client/fallback.go`](../internal/client/fallback.go), [`internal/nodecache/`](../internal/nodecache/)

```mermaid
flowchart LR
    wm[Watcher home] -->|events| fb[client.Fallback]
    fb -->|semua event diteruskan + FallbackEvent| tui[TUI Model]
    wm -->|NodesEvent: daftar worker| cache[(nodecache nodes.json)]
    cache -->|seed saat start| fb
    fb -->|DIRECT: buat| wd1[Watcher home→stb-2]
    fb -->|DIRECT: buat| wd2[Watcher home→stb-3]
    wd1 --> fb
    wd2 --> fb
```

State machine per endpoint master:

```text
VIA_MASTER ── master tidak Connected > fallback.after (10 dtk), BUKAN AuthFailed, ada worker ──► DIRECT
DIRECT     ── master mengirim recover_snapshots (2) snapshot berturut-turut ──► VIA_MASTER
```

- Daftar worker diambil dari `endpoints[].fallback` di config kalau ada, dan dari cache kalau tidak.
- Cache diisi oleh dashboard **dan** oleh `serverpulse status` setiap kali master menjawab.
- Data di TUI disimpan per `node_id`, jadi snapshot dari watcher direct otomatis menggantikan data lama dari master. Model TUI tidak perlu tahu soal fallback, kecuali untuk banner `MASTER DOWN` dan tag `direct`.
- `serverpulse status` memakai logika yang sama dalam sekali jalan (`collectStatus`). Baris worker diberi label `home (direct)`, dan exit code tetap 4 supaya script tahu master sedang mati.

## 8d. Aksi Container (M3 bagian 1)

```text
TUI tombol s / x / r  (tui/actions.go)
  └─ requestAction: cek lokal dulu
       container protected? token read-only? agent read_only? sudah running?
     stop/restart → minta konfirmasi [y/N] (huruf lain = batal)
  └─ Options.Act = cli.actFunc(directory)          (cli/actions.go)
       directory.target(endpoint):  "home"        → alamat master
                                    "home→stb-2"  → alamat worker (mode direct)
  └─ gRPC ContainerAction ───────────────►  Server.ContainerAction  (server/actions.go)
                                              node_id == node ini → Actor = collector.Docker.Act
                                              node_id milik worker → Router.Route(node) → proxy (cluster token)
                                              audit log di setiap node yang dilewati
  collector.Docker.Act  (collector/actions.go)
       Resolve(ref): ID persis / nama / awalan ID ≥ 4 karakter
       Start/Stop/Restart lewat moby → inspect state baru → Refresh() daftar container
```

Satu `request_id` acak dibuat oleh CLI untuk setiap aksi, dan muncul di audit log master **dan** worker. Dengan begitu satu aksi bisa dilacak dari ujung ke ujung (`journalctl -u serverpulse-agent | grep <request_id>`).

## 8e. Log Container (M3 bagian 2)

```text
TUI tombol l / Enter  (tui/logview.go: openLogs)
  └─ Options.Logs = cli.logsFunc(directory)        (cli/logs.go)
       dial ke endpoint yang sama dengan aksi; koneksi ditutup saat ctx dibatalkan (Esc)
  └─ gRPC StreamContainerLogs ─────────►  Server.StreamContainerLogs  (server/logs.go)
                                           logs.enabled? slot logs.max_streams kosong? (proxy ikut dihitung)
                                           node_id milik worker → proxyLogs: teruskan batch apa adanya
                                           node_id == node ini  → collector.Docker.StreamLogs
                                           catat metadata saja (token, container, durasi, jumlah baris)
  collector.Docker.StreamLogs  (collector/logs.go)
       Resolve(ref) → logs.Stream(MobyDockerSource, id)
  logs.Stream  (logs/logs.go)
       inspect (TTY?) → ContainerLogs(Timestamps, Tail, Follow, Since)
       goroutine pembaca: stdcopy demux → lineWriter (potong 16 KiB, UTF-8 valid) → buffer (1000 baris)
       pump: kirim batch ≤ 100 baris / ≤ 100 ms
```

Hal yang perlu diingat:

- Batch **pertama selalu kosong**. Gunanya memberi tahu klien bahwa stream sudah terbuka dan apakah container memakai TTY (`tty = true`, stdout/stderr tidak terpisah).
- Buffer per stream dibatasi 1000 baris. Baris **lama** (tail/since, yang ditulis sebelum stream dibuka) tidak pernah dibuang: pembaca menunggu klien. Hanya baris **live** yang dibuang kalau klien lambat, dan jumlahnya dikirim di `dropped_lines`. TUI menampilkannya sebagai `··· N lines dropped ···`.
- Isi log **tidak pernah** masuk ke log agent. Test `TestStreamContainerLogsLocal` memastikan hal ini.
- Di TUI, setiap baris melewati `termsafe.Sanitize` sebelum disimpan. Hanya SGR (warna) yang lolos, dan di akhir setiap baris yang dirender ditambahkan reset supaya warna tidak bocor ke border.
- Setiap stream punya `gen` (generasi). Pesan dari stream lama yang masih datang setelah Esc atau buka ulang (`f` setelah stream selesai) diabaikan. Saat dibuka ulang, request memakai `Since` = timestamp baris terakhir + 1 ns supaya tidak ada baris dobel.
- Scroll dihitung sebagai `offset` dari bawah. Saat follow dijeda, baris baru menambah `offset`, jadi tampilan tidak bergeser.

## 8f. Versi (`internal/version`)

```text
task build*  ──-ldflags -X──►  version.Version = "v0.2.0-3-gabc1234"   (dari git describe)
                               version.APIVersion = "v1"                (konstanta)

agent:  collector → HostInfo.agent_version  (ikut di setiap NodeSnapshot, juga worker lewat master)
        GetAgentInfo → api_version

CLI:    version.Compare(agent, cli)  → TUI: "⚠ outdated" (tui/view.go), ⚠ di daftar node
                                     → `serverpulse version` (cli/version.go)
        api_version ≠ version.APIVersion → TUI header "⚠ api v2≠v1", warning di stderr
```

- `Compare` menghitung jumlah commit setelah tag (`-3-g…`), jadi agent yang dibuild dari commit lebih lama tetap ketahuan. `-dirty` diabaikan.
- `dev`, hash tanpa tag, dan string aneh **tidak bisa dibandingkan**, sehingga tidak pernah memunculkan peringatan (aman saat `go run`).
- `serverpulse version` memakai `collectStatus` yang sama dengan `status` (termasuk fallback ke worker), dengan getter yang memanggil `GetAgentInfo` lalu `GetCluster`.

## 8g. Storage (M3 bagian 3)

```text
agent run (agent/cmd.go)
  storage.Open(FromConfig(cfg.Storage))     cek lokasi sekali (mount guard, lock, ruang kosong)
  logger = agentLogger(...)                 log.output file/both → store.Writer("logs")
  Run(ctx, cfg, log, store)                 (agent/run.go)
    go store.Run(...)                       satu-satunya goroutine yang menulis ke disk
    audit logger = journald + store.Writer("audit")      (agent/loghandler.go: fanout)
    aggregator.State = store                worker snapshot → state/workers.pb tiap 15 menit
    collector.Storage = store.Status        → NodeSnapshot.storage → TUI baris STORE
    SIGHUP → store.Recheck()

store.Append(kategori, baris)               dari goroutine mana pun; tidak pernah blok ke disk
  kategori mati / LOW_SPACE untuk logs     → dibuang (dihitung di dropped_entries)
  storage tidak tersedia + on_unavailable: drop → dibuang
  selain itu → antrean RAM (maks memory_buffer; penuh → buang logs dulu, audit terakhir)
  audit, atau antrean ≥ 64 KB → flush sekarang; lainnya tiap flush_interval

store.Run
  flush:  rotasi bila file aktif > rotate_size (rename + gzip)
          makeRoom: hapus file rotasi tertua sampai muat di kuota kategori & total;
                    kalau tetap tidak muat → buang entri lama dari batch (kuota tidak pernah dilewati)
          append (+ fsync untuk audit/state)
  check (tiap 30 s / SIGHUP): mount guard → lock .lock → ruang kosong → buat folder kategori → retensi
```

Hal yang perlu diingat:

- **Mount guard** (`require_mount: true`): store hanya menulis kalau file `.serverpulse-storage` ada **dan** folder itu ada di device lain dari `/`. Dengan `require_mount`, store tidak pernah membuat folder apa pun, karena folder yang hilang artinya drive belum ter-mount.
- Store **tidak boleh logging sambil memegang mutex**: log agent sendiri bisa masuk lagi ke store (`log.output: file`), jadi itu akan deadlock.
- `agent storage status` memakai `storage.Inspect`: pemeriksaan yang sama tanpa membuat folder, lock, atau menulis apa pun.
- `agent storage init` mengikuti pola `worker add`: semua efek samping lewat `storageEnv` (turunan `editEnv`), jadi test memakai folder sementara.
- `agent storage prune` (`storage.Prune`) membersihkan file rotasi lama (mendukung `--category`, `--older-than`, `--dry-run`) dengan tetap mematuhi mount guard, tidak pernah menyentuh file aktif maupun kategori `state`.
- `agent storage migrate` (`storage.Migrate`) memindahkan data antar direktori (mendukung `--from`, `--to`, `--dry-run`), menolak jika agent masih memegang `.lock`, dan memverifikasi integritas salinan menggunakan SHA-256 sebelum selesai.
- Worker yang dipulihkan dari `state/workers.pb` selalu dilaporkan `OFFLINE` sampai worker itu menjawab lagi. Jam STB tidak punya RTC, jadi umur data dari file tidak bisa dipercaya setelah reboot.

## 8h. Auto-Heal & Hardware Disk Guard (`internal/healthcheck`)

File: [`internal/healthcheck/engine.go`](../internal/healthcheck/engine.go), [`check.go`](../internal/healthcheck/check.go), [`check_linux.go`](../internal/healthcheck/check_linux.go), [`status.go`](../internal/healthcheck/status.go)

```text
agent run (agent/run.go)
  cfg.HealthCheck.Enabled == true
    ├─ go hcEngine.Run(ctx)         loop pengecekan berkala (interval, startup_delay)
    ├─ collector.HealthCheck = hcEngine.Status → NodeSnapshot.health_check
    └─ server.Options.Healer = hcEngine        → RPC TriggerHeal (scope: admin)

State Machine:
  HEALTHY ──(unmount / docker inactive)──► DEGRADED
     ▲                                        │
     │ (mount + store.Recheck +               ├─ Hardware fault (ENODEV/EIO/ro) ──► LATCHED_FAULT
     │  docker restart + Refresh OK)          ├─ attempts >= max_attempts ────────► LATCHED_FAULT
     └────────────────────────────────────────┘
  LATCHED_FAULT ──(manual heal: `agent heal` / RPC `TriggerHeal`)──► reset attempts & probe ulang
```

Hal yang perlu diingat:

- **Anti-Flapping:** Counter `attempts` hanya di-reset ke `0` apabila engine bertahan `HEALTHY` terus-menerus selama `healthy_reset_after` (default `5m`).
- **Mode Pasif saat `LATCHED_FAULT`:** Engine menghentikan eksekusi `mount` dan `systemctl restart`, tetapi goroutine tetap berjalan untuk mempublikasikan `HealthCheckStatus` ke `NodeSnapshot`.
- **Cross-Platform Dev:** `LinuxProbe` menggunakan build tag `//go:build linux` (`check_linux.go`), sedangkan `check_other.go` (`//go:build !linux`) menyediakan stub no-op agar `go test ./...` dan kompilasi di Windows tetap berjalan.
- **Manual Heal:** Dapat dijalankan lokal (`sudo serverpulse agent heal [--dry-run] [-o json]`) maupun jarak jauh via gRPC (`serverpulse heal <node> [--dry-run]`, mendukung proxy Master → Worker).

## 8i. Shell Completion (`internal/cli/completion.go`)

- `serverpulse completion bash|zsh|fish|powershell` menghasilkan skrip autocomplete Cobra untuk masing-masing shell.
- Subcommand yang menerima nama node (`ps`, `storage`, `heal`) dan format `<node>/<container>` (`start`, `stop`, `restart`, `logs`) menggunakan `ValidArgsFunction` (`completeNodeIDs` dan `completeNodeContainer`) yang membaca daftar node secara lokal dari `nodecache` (`MasterNodeID` + `Nodes`) serta daftar fallback di konfigurasi CLI tanpa perlu membuka koneksi jaringan saat tab-complete.

## 9. Proto & Kode Generate

```text
proto/serverpulse/v1/pulse.proto  ──(task proto = buf lint + buf generate)──►  gen/serverpulse/v1/
                                                                                ├─ pulse.pb.go       (message)
                                                                                └─ pulse_grpc.pb.go  (interface server/client)
```

- Setiap RPC punya `XxxRequest` / `XxxResponse` sendiri (aturan `buf lint` STANDARD).
- `Server` di `internal/server/server.go` meng-embed `pulsev1.UnimplementedPulseServiceServer`, jadi RPC yang belum ditulis otomatis mengembalikan `Unimplemented`.
- **Jangan menghapus atau mengganti nomor field.** Hanya boleh menambah (cek dengan `task proto:breaking`).

---

## 10. Resep: Menambah Fitur Sendiri

### 10.1 Menambah metrik baru (contoh: jumlah proses)

1. **Proto:** tambahkan field di `message SystemMetrics`, misalnya `uint32 process_count = 15;` (pakai nomor baru, jangan memakai ulang nomor lama).
2. `task proto` untuk regenerate `gen/`.
3. **Source:** tambahkan method ke interface `SystemSource` (`collector/source.go`) dan implementasikan di `GopsutilSource`.
4. **Sample:** isi field baru di `System.Sample()` (`collector/system.go`). Kalau gagal, tambahkan ke `errs` dan jangan `return`.
5. **Test:** tambahkan method yang sama di `fakeSystem` (`collector/system_test.go`). Kalau tidak, test tidak akan compile. Lalu tulis test-nya.

### 10.2 Menambah RPC baru

1. **Proto:** `rpc NamaBaru(NamaBaruRequest) returns (NamaBaruResponse);` beserta kedua message-nya.
2. `task proto`.
3. **Implementasi:** tambahkan method `func (s *Server) NamaBaru(...)` di `internal/server/server.go`.
4. **⚠️ Wajib:** daftarkan di `methodScopes` (`internal/auth/interceptor.go`) dengan scope minimalnya. **Kalau lupa, RPC akan selalu ditolak `PermissionDenied`.** Ini disengaja, supaya RPC baru tidak terbuka tanpa sengaja.
5. **Test:** pakai `newHarness()` di `server/server_test.go`. Harness ini menjalankan server sungguhan di memori (`bufconn`) lengkap dengan auth.

### 10.3 Menambah key di `agent.yaml`

1. Tambahkan field ber-tag `yaml:"nama_key"` di struct yang sesuai (`config/agent.go`).
2. Isi nilai default di `DefaultAgent()`.
3. Tambahkan pengecekan di `Validate()` kalau perlu.
4. Kalau user perlu tahu, tambahkan ke `internal/agent/templates/agent.yaml.tmpl` beserta komentarnya.
5. Perbarui contoh config di `prd.md` §9.1.

Karena decoder memakai `KnownFields(true)`, key yang ada di file tapi **tidak ada di struct** akan membuat agent menolak start.

### 10.4 Menambah command CLI

- Command agent masuk ke `internal/agent/cmd.go` dan didaftarkan di `NewCommand()`.
- Command client (`status`, `version`, `config ...`; berikutnya `logs`, `ps`, ...) masuk ke `internal/cli/` dan didaftarkan di `NewRoot()`. Untuk routing ke master/worker dan fallback, pakai ulang `collectStatus` seperti `status` dan `version`.
- Tulis output ke `cmd.OutOrStdout()` / `cmd.ErrOrStderr()`, **bukan** `fmt.Println`, supaya bisa dites.
- Error yang butuh kode exit khusus dibungkus `exitcode.Wrap(...)`.

### 10.5 Menampilkan data baru di TUI

1. Pastikan datanya sudah ada di `NodeSnapshot` (lihat 10.1).
2. **Panel resource:** tambahkan baris di `resourceLines()` (`tui/view.go`). Pakai `row(label, persen, detail)` untuk gauge.
3. **Kolom tabel container:** tambahkan `column{judul, lebar, fungsi_sel}` di `columns()`, di cabang lebar yang sesuai. Lebar `0` berarti mengambil sisa ruang.
4. Tambahkan data contoh di `stbSnapshot()` (`tui/model_test.go`), lalu cek dengan `TestRenderShowsKeyData` dan `TestRenderFitsTerminal`.

### 10.6 Mengerjakan fitur yang belum ada

| Fitur | Mulai dari |
| --- | --- |
| Kategori `history` (P2) | Jalur `storage.Store.Append(storage.History, …)` dan nama file `history.jsonl` sudah ada; yang belum ada adalah sampler metrik yang memanggilnya. |
| `agent storage migrate` / `prune` (P1) | `internal/agent/storage_cmd.go`; pakai `storage.rotatedFiles` dan cek lock dengan `lockDir`. |
| `serverpulse logs <node>/<container>` (M4) | Command baru di `internal/cli` yang memakai routing + fallback dari `status`, lalu `StreamContainerLogs` dan `termsafe.Sanitize` untuk setiap baris. |

---

## 11. Pola Test yang Dipakai

| Yang dites | Caranya | Contoh file |
| --- | --- | --- |
| Logika murni (hitung CPU, rate network, filter disk) | Panggil fungsinya langsung | `collector/system_test.go` |
| Komponen yang butuh OS/Docker | Interface + implementasi palsu (`fakeSystem`, `fakeDocker`) | `collector/*_test.go` |
| Server gRPC + auth | `bufconn` (gRPC di memori) via `newHarness()` | `server/server_test.go` |
| Installer | Folder sementara + `fakeSystem.run` yang mencatat command | `agent/install_test.go` |
| Edit config agent (`worker add`, `cluster join`, `storage init`) | Config sementara + `editEnv` / `storageEnv` palsu (tanpa root/systemd) | `agent/cluster_cmd_test.go`, `agent/storage_cmd_test.go`, `config/edit_test.go` |
| Log stream & proxy (server) | Dua server sungguhan di `bufconn` (master → worker) dengan `fakeLogs` | `server/logs_test.go` |
| Sanitasi terminal | Tabel input → output yang diharapkan | `termsafe/termsafe_test.go` |
| Perbandingan versi | Tabel pasangan versi | `version/compare_test.go` |
| Aggregator | Worker sungguhan di `127.0.0.1:0` + jam palsu | `aggregator/aggregator_test.go` |
| Fallback | `handle`/`tick` dipanggil langsung dengan jam palsu; plus smoke test master + 2 worker via bufconn | `client/fallback_test.go`, `client/fallback_smoke_test.go` |
| Config | String YAML → `ParseAgent` | `config/agent_test.go` |
| Watcher (reconnect, auth gagal) | Server sungguhan + `bufconn`, backoff dipercepat | `client/client_test.go` |
| TUI | Kirim event & tombol ke `Model`, lalu cek hasil `render()` (tanpa terminal) | `tui/model_test.go` |
| Log stream (agent) | `fakeSource` mengembalikan byte stream Docker buatan (frame `stdcopy` dibuat manual); klien lambat disimulasikan dengan `send` yang diblokir | `logs/logs_test.go` |
| Log viewer TUI | `fakeStream` berisi antrean batch; `pump()` menjalankan `tea.Cmd` berulang seperti runtime Bubble Tea | `tui/logview_test.go` |
| Storage | Folder sementara + disk/jam/device palsu lewat `Options`; `flush()` dan `check()` dipanggil langsung | `storage/storage_test.go` |

```bash
task test                                            # semua test
go test ./internal/collector -run TestNetRates -v    # satu test saja
```

---

## 12. Siklus Kerja Sehari-hari

```bash
# ubah proto?            → task proto
# ubah kode?             → task test
# coba agent di laptop   → task dev:agent      (config + token dibuat otomatis di .dev/)
# coba dashboard         → task dev:tui        (terminal lain; juga dev:status, dev:cli -- <args>)
# token dev tidak cocok? → task dev:reset
# rilis                  → git tag vX.Y.Z (lihat README "Rilis & Upgrade")
# build untuk STB        → task build:linux:arm64
# deploy/upgrade di STB  → scp bin/serverpulse-linux-arm64 user@stb-1:serverpulse
#                          lalu: sudo ./serverpulse agent install --yes   (worker dulu, baru master)
# cek versi semua node   → serverpulse version
```
