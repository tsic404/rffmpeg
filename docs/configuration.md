# 配置

Server 与 Worker 的优先级：命令行 > 环境变量 > 配置文件 > 默认值；Server 的 `port` / `data_dir` 在选用 JSON 配置文件时不读 `PORT` / `DATA_DIR`（见下文「Server 配置」）；Worker 加 `-strict-config` 时环境变量被跳过。CLI 不定义自有命令行选项，优先级：环境变量 > 当前目录/用户/系统配置文件 > 内置默认。

## 并发上限的两级语义（rate-limit 与 max_concurrent）

**「提交 N 个并发作业」不等于「N 路并行执行」**：并发提交只把作业送进服务端队列，实际并行路数由两道**互相独立**的上限共同决定。

| 层级 | 开关 | 默认值 | 作用对象 | 超出上限时 |
|------|------|--------|----------|------------|
| Server 准入（rate-limit） | `--max-concurrent-jobs-per-client`（环境变量 `MAX_CONCURRENT_JOBS_PER_CLIENT`） | 10 | 每个 client | 提交接口立即返回 HTTP 429 `rate_limit_exceeded`，作业**不创建、不排队** |
| Worker 执行（`max_concurrent`） | Worker 配置 `max_concurrent`（环境变量 `RFFMPEG_MAX_CONCURRENT`） | 1 | 每个 Worker 节点 | 作业留在服务端队列保持 `pending`，等该 Worker 空出槽位后按序执行 |

- **rate-limit 是准入闸门**：准入计数按 client 维护，只统计该 client 当前**活跃**（非终态，即 `pending`/`queued`/`running`）的作业数；设计上 `POST /api/v1/jobs` 与 `POST /api/v1/probe` 走同一套计数——probe 处理期间同样占用一个名额。正常情况下，被准入但仍在排队的作业照常占用名额，直到作业进入终态（`completed`/`failed`/`cancelled`/`timeout`）才释放——因此在 `max_concurrent=1` 的 Worker 上提交 10 个作业，会先填满准入名额、再一路串行执行，第 11 个提交收到 429，即使此刻只有一个作业在跑。以上是**准入语义描述**；计数按「准入即占用、失败即原样退回」维护——一个请求最多占用一个名额，失败路径只释放这条请求自己占用的那一个：probe 返回 400（如畸形 JSON）不会连带释放该 client 其它活跃作业的名额，因此客户端无法借失败请求提交超过 `--max-concurrent-jobs-per-client` 的作业。
- **`max_concurrent` 是执行槽位**：只决定单个 Worker 同时跑几个 ffmpeg。被容量挡下的作业不会被超配执行，也不会提升调度优先级；它由拥有该字段的 Worker 自行声明，Server 的 `MAX_JOBS_PER_WORKER`（配置文件 `max_jobs_per_worker`，默认 1）只是 Worker 未上报（≤ 0）时的回退值。
- **集群实际并行路数 ≤ Σ（各在线 Worker 的 `max_concurrent`）**，且每条并发作业都先受自己 client 的准入名额约束。全集群只有一台 `max_concurrent=1` 的 Worker 时，同一时刻最多执行 1 个作业——这就是「队列里排了一堆作业、却只有一个在跑」的原因，并发提交只让队列变长。
- 并发提交来自**同时运行的多个 CLI 进程**（单次 CLI 调用提交并等待一个作业）。要提高并行度必须**同时**放宽两级：Server 侧调大 `--max-concurrent-jobs-per-client`（或用 `RATE_LIMIT_ENABLED=false` / 配置文件 `rate_limit_enabled: false` 关闭准入限流），Worker 侧按节点 CPU/GPU 承载能力调大 `max_concurrent`。只放宽一级不会增加实际并行路数：只放宽 rate-limit 时多出的作业在队列里排队，只放宽 `max_concurrent` 时提交仍在第 N+1 个被 429 挡下。

## Server 配置

Server 支持通过配置文件、环境变量和命令行参数三种方式配置，优先级：命令行 > 环境变量 > 配置文件 > 默认值。`port` 和 `data_dir` 是例外：选用 JSON 配置文件（`--config`）时这两项不读 `PORT` / `DATA_DIR`——缺字段取默认值，显式 `""` 保留为空并在启动时以该字段失败，此时设置 `PORT` / `DATA_DIR` 不能挽救，应修改或删除对应字段，或用非空的 `--port` / `--data-dir` 启动选项覆盖；未选用 JSON 配置文件时，未设置或为空的环境变量走默认值（`8080` / `./data`）。

### 配置文件 (JSON)

```json
{
  "port": "8080",
  "data_dir": "./data",
  "version": "1.0.0",
  "busy_timeout_ms": 5000,
  "worker_heartbeat_timeout": "90s",
  "worker_offline_threshold": "10m",
  "worker_health_check_interval": "30s",
  "input_file_ttl": "24h",
  "input_file_cleanup_interval": "10m",
  "job_timeout": "30m",
  "schedule_interval": "5s",
  "timeout_check_interval": "30s",
  "max_jobs_per_worker": 1,
  "max_timeout_retries": 2,
  "max_retry_count": 3,
  "throughput_scale": "",
  "auth_token": "",
  "allowed_origins": ["http://localhost:3000"],
  "tls": {
    "enabled": false,
    "cert_file": "",
    "key_file": "",
    "client_ca_file": "",
    "mtls": false,
    "min_version": "TLS1.2",
    "expiration_warning_days": 30
  }
}
```

### 环境变量

| 变量名 | 说明 | 默认值 |
|--------|------|--------|
| `PORT` | Server 监听端口 | `8080` |
| `DATA_DIR` | 数据存储目录 | `./data` |
| `VERSION` | Server 版本标识 | `1.0.0` |
| `BUSY_TIMEOUT_MS` | SQLite 写锁等待超时（毫秒），超时即返回 `SQLITE_BUSY`（提交接口表现为 429 `submit_conflict`）；`0` 表示不等待、竞争立即失败，用于确定性触发该路径 | `5000` |
| `WORKER_HEARTBEAT_TIMEOUT` | Worker 心跳超时时间 | `90s` |
| `WORKER_OFFLINE_THRESHOLD` | Worker 离线阈值 | `10m` |
| `WORKER_HEALTH_CHECK_INTERVAL` | Worker 健康检查间隔 | `30s` |
| `INPUT_FILE_TTL` | 上传输入文件 blob 的保留时长，超过后由后台清扫删除；`0` 禁用清理 | `24h` |
| `INPUT_FILE_CLEANUP_INTERVAL` | 输入文件清扫间隔 | `10m` |
| `JOB_TIMEOUT` | 任务执行超时时间 | `30m` |
| `SCHEDULE_INTERVAL` | 任务调度间隔 | `5s` |
| `TIMEOUT_CHECK_INTERVAL` | 超时检查间隔 | `30s` |
| `MAX_JOBS_PER_WORKER` | 每个 Worker 最大并发任务数的**回退值**——仅在 Worker 未上报 `max_concurrent`（≤ 0）时生效；按 client 计数的准入限流是另一级独立上限（见「并发上限的两级语义」） | `1` |
| `NO_WORKER_JOB_TIMEOUT` | 无可调度 Worker 时 pending 任务的最长等待时间，超时判失败；`0` 禁用 | `2m` |
| `MAX_TIMEOUT_RETRIES` | 任务超时后重新调度的最大次数，超限判失败；`0` 禁用重试（首次超时即失败） | `2` |
| `MAX_RETRY_COUNT` | Worker 故障后任务迁移的最大次数，超限判失败；`0` 禁用迁移 | `3` |
| `RFFMPEG_THROUGHPUT_SCALE` | 慢节点驱逐故障注入：指定 worker 的心跳按倍率上报吞吐（`<worker>=<factor>[@<window>]`，逗号分隔，详见[慢节点驱逐单机复现](operations.md#慢节点驱逐单机复现)）；空值关闭注入，非法值启动即失败 | - |
| `ALLOWED_ORIGINS` | WebSocket 允许的源（逗号分隔） | - |
| `TLS_ENABLED` | 启用 TLS | `false` |
| `TLS_CERT_FILE` | TLS 证书文件路径 | - |
| `TLS_KEY_FILE` | TLS 私钥文件路径 | - |
| `TLS_CLIENT_CA_FILE` | 客户端 CA 证书路径 (mTLS) | - |
| `RFFMPEG_SERVER_TOKEN` | API 认证令牌 (PSK) | `""` (拒绝全部请求) |

### 命令行参数

```bash
./bin/rffmpeg-server --help
Usage of ./bin/rffmpeg-server:
  -auth-token string
    Authentication token (PSK) for API requests
  -busy-timeout-ms value
    SQLite busy timeout in ms before a concurrent write fails with SQLITE_BUSY; 0 disables the wait (default: 5000)
  -config string
    Path to configuration file (JSON)
  -data-dir string
    Data directory (default: ./data)
  -input-file-cleanup-interval string
    Interval for sweeping expired input blobs (default: 10m)
  -input-file-ttl string
    Evict uploaded input blobs unused for this long; 0 disables cleanup (default: 24h)
  -job-timeout string
    Timeout for running jobs before rescheduling (default: 30m)
  -max-concurrent-jobs-per-client int
    Maximum concurrent jobs per client (default: 10)
  -max-retry-count value
    Maximum times a job is migrated after worker failure before failing; 0 disables migration (default: 3)
  -max-timeout-retries value
    Maximum times a timed-out job is requeued before failing; 0 disables retries (default: 2)
  -mtls
    Enable mTLS (mutual TLS authentication)
  -multipart-tmp-dir string
    Directory for multipart upload temp files (default: --data-dir)
  -no-worker-job-timeout string
    Fail pending jobs waiting longer than this with no schedulable worker; 0 disables (default: 2m)
  -port string
    Server port (default: 8080)
  -rate-limit-enabled
    Enable per-client rate limiting (default true)
  -redis-addr string
    Redis address for distributed rate limiting (optional)
  -schedule-interval string
    Interval for job scheduling (default: 5s)
  -timeout-check-interval string
    Interval for checking job timeouts (default: 30s)
  -tls
    Enable TLS (HTTPS)
  -tls-cert string
    Path to TLS certificate file
  -tls-client-ca string
    Path to client CA certificate file (for mTLS)
  -tls-expiration-warning int
    Days before expiration to warn (default: 30)
  -tls-key string
    Path to TLS private key file
  -tls-min-version string
    Minimum TLS version (TLS1.0, TLS1.1, TLS1.2, TLS1.3)
  -version string
    Server version
  -worker-health-check-interval string
    Interval for checking worker health (default: 30s)
  -worker-heartbeat-timeout string
    Timeout before marking worker offline (default: 90s)
  -worker-offline-threshold string
    Duration after which offline workers are removed (default: 10m)
```

### 认证（重要）

认证采用 **fail closed** 策略：

- **未设置 `--auth-token` / `RFFMPEG_SERVER_TOKEN` 时，Server 拒绝全部 API 请求**（返回 401），包括 worker 注册（`/api/v1/workers/register`）和心跳（`/api/v1/workers/heartbeat`），仅日志输出 `WARNING: No auth token configured. All API requests will be rejected (401). Set --auth-token to enable access.`。
- 因此部署时**必须同时配置 server 与 worker 凭证**：Server 设置 `--auth-token <token>`，Worker 通过配置文件 `"token": "<token>"`、环境变量 `RFFMPEG_TOKEN` 或命令行 `--token <token>` 提供相同令牌；CLI 同样需要设置 `RFFMPEG_TOKEN`。
- **Worker 注册与心跳必须认证**：`/api/v1/workers/register` 与 `/api/v1/workers/heartbeat` 不再豁免鉴权，未携带正确 token 的请求返回 401。这防止未认证攻击者注入"幽灵 worker"并持续心跳保活、诱导调度器把任务派给其控制的节点。
- 例外路径：仅 `/health` 与 `/api/v1/health` 健康检查在不携带凭据时免认证（tokenless 部署同样可探活），便于负载均衡探活；一旦请求携带凭据，仍按 Bearer 校验，无效即 401。

## Worker 配置

Worker 的配置以 **JSON 配置文件 + 环境变量为主**，命令行仅提供少数覆盖项。优先级：命令行 flag > 环境变量 > 配置文件 > 默认值；追加 `-strict-config` 后环境变量整段被跳过，优先级变为命令行 flag > 配置文件 > 默认值（见下方「严格配置模式」）。其中 `max_concurrent` 声明该 Worker 的**并行执行槽位**，与 Server 按 client 计数的准入限流（rate-limit）是两级独立上限，详见「并发上限的两级语义」。

### 命令行参数

Worker 仅定义以下 8 个 flag（见 `cmd/worker/main.go`）：

```bash
./bin/rffmpeg-worker --help
Usage of ./bin/rffmpeg-worker:
  -cache-enabled
    	Enable job output cache (default true)
  -cache-max-size-mb int
    	Cache max size in MiB (default 10240)
  -cache-ttl duration
    	Cache entry TTL (default 24h0m0s)
  -config string
    	Path to worker config file (JSON)
  -input-auth-header string
    	Authorization header for remote input URLs (overrides config file and RFFMPEG_INPUT_AUTH_HEADER env)
  -server-url string
    	Server URL (overrides config file and RFFMPEG_SERVER_URL env)
  -strict-config
    	Config file is authoritative: ignore RFFMPEG_* environment overrides
  -token string
    	Worker authentication token (overrides config file and RFFMPEG_TOKEN env)
```

> **Usage 头部**：`Usage of` 头部由 Go `flag` 包按 `os.Args[0]` 生成，随调用路径变化——`./bin/rffmpeg-worker --help` 显示 `Usage of ./bin/rffmpeg-worker:`，经 PATH 调用显示 `Usage of rffmpeg-worker:`，绝对路径调用则显示该绝对路径。仅头部文本不同，flag 行为不受影响。

缓存 flag 语义与对应环境变量一致（`RFFMPEG_CACHE_ENABLED`/`RFFMPEG_CACHE_TTL`/`RFFMPEG_CACHE_MAX_SIZE_MB`），命令行优先级最高：例如 `./bin/rffmpeg-worker -cache-enabled=false` 可直接关闭缓存，无需编辑配置文件或设置环境变量。

### 配置文件 (JSON)

名称、编码器、GPU 等其余配置项均通过 JSON 配置文件（或对应环境变量）设置：

```json
{
  "server_url": "http://localhost:8080",
  "name": "worker-1",
  "token": "<与 Server --auth-token 一致的令牌>",
  "input_auth_header": "",
  "temp_dir": "",
  "ffmpeg_path": "ffmpeg",
  "rtsps_udp_supported": false,
  "timeout": "2h",
  "heartbeat_interval": "30s",
  "poll_interval": "1s",
  "streaming_cancel_poll_interval": "1s",
  "max_concurrent": 1,
  "auto_detect_gpu": true,
  "auto_detect_codecs": true,
  "manual_encoders": ["libx264"],
  "manual_decoders": [],
  "manual_gpu_model": "",
  "manual_ffmpeg_version": "",
  "encoder_priority": [],
  "encoder_blacklist": [],
  "cache_enabled": true,
  "cache_dir": "",
  "cache_ttl": "24h",
  "cache_max_size_mb": 10240,
  "retry_max_retries": 3,
  "retry_initial_interval": "1s",
  "retry_use_exponential_backoff": false,
  "retry_max_interval": "30s",
  "retry_enable_software_fallback": true
}
```

**加密 RTSP 的 UDP 构建能力（`rtsps_udp_supported` / `RFFMPEG_RTSPS_UDP_SUPPORTED`）**：默认 `false`，表示部署的 ffmpeg 不按请求执行加密 RTSP 的 UDP 传输——上游 ffmpeg 的 `rtsps` 协议把可用传输固定为 TCP，显式请求 `-rtsp_transport udp` 或 `udp_multicast`（含与其他方式组合的写法）的推流作业会在发起任何连接之前以 `INFRA` 失败，`push_connections` 为空、接收端零连接。只有换成确实按请求发送 UDP 媒体数据的构建时才设为 `true`；此时 worker 不增加也不改写传输参数，按请求原样交给 ffmpeg。未指定传输方式的请求不受该开关影响，仍按 ffmpeg 默认。

该构建还必须为每个显式 UDP 的 `rtsps` 作业写媒体发送证据：worker 在每次尝试前设置 `RFFMPEG_RTSPS_MEDIA_REPORT=<作业私有文件>`，构建在 SETUP 应答给出实际目的地址后逐次发送，并向该文件追加 JSON Lines：

```jsonl
{"family":"rtp","target":"192.0.2.10:5004","result":"sent"}
{"family":"rtcp","target":"192.0.2.10:5005","result":"failed"}
```

`target` 是实际目的 `地址:端口`，`family` 取 `rtp` / `rtcp`，`result` 取 `sent` / `failed`（本机发送失败）。worker 把这些记录写成 `derived` / `origin=server` 的数据报流，并据 `sent` / `failed` 判定可换址与已发送后不重投。支持的构建若成功完成推流却没有写任何媒体记录，作业以 `FFMPEG_ERROR` 失败，而不是返回不完整清单。

**`RFFMPEG_SERVER_URL` 优先于配置文件 `server_url`**：完整覆盖顺序为 `-server-url` > `RFFMPEG_SERVER_URL` > 配置文件 `server_url` > 默认 `http://localhost:8080`；环境变量为空串时等同未设置，不参与覆盖。因此从 shell、CI 或 systemd 继承到 `RFFMPEG_SERVER_URL` 时，本文件里的 `server_url` 会被静默压掉：同机多实例（各自独立端口 + 独立配置文件）会全部连向该变量指向的 Server，表现为注册/心跳/上传 401（`unauthorized: Invalid token`）或连接被拒，或目标 Server 上任务一直 pending、CLI 收到 503 `worker_unavailable`。启动日志打印的是合并后的生效 URL——注册成功时为 `Worker <id> started, polling <url>`，失败时 `Failed to register worker: ... Post "<url>/api/v1/workers/register"` 也带该 URL，可据此确认实例实际连向哪个 Server。

**环境变量覆盖不再静默**：环境变量在合并步骤中实际改写了配置文件取值时，Worker 启动（命令行 flag 应用完毕）后会在 stderr 打印一行 `Warning: RFFMPEG_SERVER_URL, RFFMPEG_TOKEN override config file <path>; pass -strict-config to keep the config file authoritative`，列出在合并步骤中被实际应用的变量名：与配置文件取值相同的变量不列（合并后取值不变），实际写入了取值的同名命令行 flag（`-server-url`/`-token`/`-input-auth-header`/`-cache-*`）所对应的变量也不列——命令行 flag 仍优先级最高（见上方覆盖顺序），此时列它会把决定权归错来源。注意连接类 flag 只在**非空**时才写入配置（`-server-url=` / `-token=` / `-input-auth-header=` 传空值与不传等价），因此 `-server-url "$OVERRIDE"` 变量为空时仍由环境变量决定、提示照常打印。默认优先级（env > 配置文件）保持不变，该行只是让覆盖关系可见。

**严格配置模式（`-strict-config`）**：给显式传入的 `-config` 配置文件加 `-strict-config` 后，配置文件成为唯一来源——**所有** `RFFMPEG_*` 覆盖一律忽略（不止 `RFFMPEG_SERVER_URL`/`RFFMPEG_TOKEN`），优先级变为命令行 flag（`-server-url`、`-token`、`-cache-*` 等）> 配置文件 > 默认值。`RFFMPEG_CONFIG` 仅用于选择文件路径，不属于覆盖项，仍然生效。该模式下：

- 启动时 stderr 固定打印 `Strict config mode: config file <path> is authoritative; RFFMPEG_* overrides ignored`，括号内追加被忽略、且本会改写取值的变量名（同值变量与被同名 flag 取代的变量不列），例如 `(... RFFMPEG_SERVER_URL, RFFMPEG_TOKEN)`。
- 未提供配置文件（`-config` 与 `RFFMPEG_CONFIG` 都为空）时直接以非零退出码终止并报 `-strict-config requires a config file: pass -config or set RFFMPEG_CONFIG`。
- 配置文件读取或解析失败同样终止（`Worker configuration error: -strict-config: failed to read config file: ...`），不再退回「默认值 + 环境变量」——否则严格模式仍会静默连到环境变量指定的 Server。

同机多实例、CI/验收测试等「配置文件即真源」的场景建议一律加 `-strict-config`；其余场景可保持默认优先级，覆盖关系靠上面的 Warning 行观察。

### 环境变量

| 变量名 | 说明 | 默认值 |
|--------|------|--------|
| `RFFMPEG_CONFIG` | JSON 配置文件路径（即 `-config`；`-strict-config` 下仍用于选择文件） | - |
| `RFFMPEG_SERVER_URL` | Server API URL（优先于配置文件 `server_url`，见上方覆盖顺序） | `http://localhost:8080` |
| `RFFMPEG_WORKER_NAME` | Worker 名称 | 自动生成 |
| `RFFMPEG_WORKER_ID` | Worker ID | 自动生成 |
| `RFFMPEG_TOKEN` | API 认证令牌（须与 Server 一致） | - |
| `RFFMPEG_INPUT_AUTH_HEADER` | 下载远程输入 URL 时注入的 `Authorization` 头原始值（可填 `Bearer xxx`/`Basic xxx`，不做格式校验） | - |
| `RFFMPEG_TEMP_DIR` | 临时文件目录 | `/var/tmp/rffmpeg-worker/<workerID>`（root 部署 FHS 主路径）<br>`~/.cache/rffmpeg-worker/<workerID>`（XDG 私有）<br>`$TMPDIR/rffmpeg-worker-<uid>/<workerID>`（XDG 不可用时的 fallback） |
| `RFFMPEG_FFMPEG_PATH` | FFmpeg 可执行文件路径 | `ffmpeg` |
| `RFFMPEG_TIMEOUT` | 任务执行超时时间 | `2h` |
| `RFFMPEG_MAX_CONCURRENT` | 该 Worker 的并行执行槽位数（超出部分留在服务端队列排队，不是拒绝提交；与准入限流是两级独立上限，见「并发上限的两级语义」） | `1` |
| `RFFMPEG_HEARTBEAT_INTERVAL` | Worker 心跳上报间隔 | `30s` |
| `RFFMPEG_POLL_INTERVAL` | Worker 任务轮询间隔 | `1s` |
| `RFFMPEG_STREAMING_CANCEL_POLL_INTERVAL` | 流式作业发现取消的状态查询间隔（仅配置文件或环境变量设置；须为正） | `1s` |
| `RFFMPEG_AUTO_DETECT_GPU` | 自动检测 GPU（布尔值：`1`/`true`/`yes`/`on` 启用，`0`/`false`/`no`/`off` 禁用，大小写不敏感；非法值不覆盖配置文件） | `true` |
| `RFFMPEG_AUTO_DETECT_CODECS` | 自动检测编解码器（同上布尔值语义） | `true` |
| `RFFMPEG_CACHE_ENABLED` | 启用任务文件缓存（布尔值：`1`/`true`/`yes`/`on` 启用，`0`/`false`/`no`/`off` 禁用，大小写不敏感；非法值不覆盖配置文件） | `true` |
| `RFFMPEG_CACHE_DIR` | 缓存目录 | 自动（`/var/cache/rffmpeg` 或 `~/.cache/rffmpeg`） |
| `RFFMPEG_CACHE_TTL` | 缓存 TTL | `24h` |
| `RFFMPEG_CACHE_MAX_SIZE_MB` | 缓存最大大小 (MiB) | `10240` |
| `RFFMPEG_RETRY_MAX_RETRIES` | 任务重试次数 | `3` |
| `RFFMPEG_RETRY_INITIAL_INTERVAL` | 重试初始间隔 | `1s` |
| `RFFMPEG_RETRY_EXPONENTIAL_BACKOFF` | 指数退避（同上布尔值语义） | `false` |
| `RFFMPEG_RETRY_MAX_INTERVAL` | 重试最大间隔 | `30s` |
| `RFFMPEG_RETRY_ENABLE_SOFTWARE_FALLBACK` | 软件编码回退（同上布尔值语义） | `true` |

编码器/GPU 等能力默认由 Worker 自动探测；如需手动指定，通过配置文件的 `manual_encoders`/`manual_decoders`/`manual_gpu_model`/`manual_ffmpeg_version` 字段（配合 `auto_detect_gpu: false`/`auto_detect_codecs: false`）设置，或使用 `encoder_priority`/`encoder_blacklist` 调整优先级与黑名单。

## CLI 配置

CLI **不定义任何自有命令行选项**，server 地址、令牌、静默、自动硬件升级、重试、作业与客户端
预算、能力查询输出格式与本地回退、重新附着标识全部由**配置面**承载——环境变量与分层配置文件
（两者合称配置面）。命令行只解释 ffprobe / ffmpeg 本来就有的名字（`-i`、`-y` / `-n`、`-f`、
编码器名、`-vn` / `-map`），其余 token 原样进入作业参数，由远端 ffmpeg 解释与报错。

配置解析顺序（优先级从高到低，高层只覆盖它自己设置的键）：
1. 环境变量
2. `./rffmpeg.json`（当前目录）
3. `~/.rffmpeg.json`（用户主目录）
4. `/etc/rffmpeg.json`（系统配置目录）
5. 内置默认

当前目录层只在文件是常规文件、属主为运行 CLI 的有效用户（effective UID）、且组与其他均不可写
时被采用；符号链接按解析后的目标文件判定。不满足即跳过该层并继续按序解析，同时在 stderr 打印
单行 `Warning: ignoring config file ./rffmpeg.json: <reason>`，原因词取 `not a regular file`、
`owner mismatch`、`writable by group or others` 之一；该告警不受静默开关抑制。banner（非静默时）
的 `Server: <url> (<来源>)` 中，来源指实际被采用的那一层：`env` / `current directory` /
`user home` / `system` / `built-in default`。

### 配置文件示例

`server_url` 可带或不带 `/api/v1` 后缀。配置文件必须是合法 JSON，注释不能写进文件。

```json
{
  "server_url": "http://localhost:8080",
  "token": "your-auth-token",
  "quiet": false,
  "auto_hw": false,
  "retry": false,
  "job_timeout": "30m",
  "poll_timeout": "10m",
  "max_retries": 14,
  "server_loss_timeout": "30s",
  "info_format": "text",
  "local_fallback": false,
  "shared_fs": false,
  "log_file": ""
}
```

### 环境变量

| 变量名 | 配置文件键 | 说明 | 默认值 |
|--------|-----------|------|--------|
| `RFFMPEG_SERVER_URL` | `server_url` | Server URL | `http://localhost:8080` |
| `RFFMPEG_TOKEN` | `token` | 认证令牌（server 启用认证时必填；只用于认证请求头） | - |
| `RFFMPEG_QUIET` | `quiet` | 静默：抑制 banner、上传进度与提交提示行（错误行照常） | 关闭 |
| `RFFMPEG_AUTO_HW` | `auto_hw` | 自动把软件编码升级为 Worker 的硬件编码 | 关闭 |
| `RFFMPEG_RETRY` | `retry` | 限流（429）时按退避重投，最多 5 次 | 关闭 |
| `RFFMPEG_JOB_TIMEOUT` | `job_timeout` | ffmpeg 执行预算（须 > 0；非法取值在提交前拒绝） | 未设置（取 Server 侧作业超时） |
| `RFFMPEG_POLL_TIMEOUT` | `poll_timeout` | 等待 Worker（pending）阶段的最长轮询时长（`0` = 不设上限） | `10m` |
| `RFFMPEG_MAX_RETRIES` | `max_retries` | WS/HTTP 重试次数上限（连接中断后） | `14`（约 5 分钟） |
| `RFFMPEG_SERVER_LOSS_TIMEOUT` | `server_loss_timeout` | 已提交任务等待期间 Server 断连的快速失败预算（`0` = 关闭该预算） | `30s` |
| `RFFMPEG_INFO_FORMAT` | `info_format` | 能力查询输出格式：`text` 或 `json` | `text` |
| `RFFMPEG_LOCAL_FALLBACK` | `local_fallback` | 允许能力查询（`-encoders`/`-decoders`/`-codecs`/`-hwaccels`/`-filters`/`-pix_fmts`/`-formats`）在 Server 无法应答时改列本地 ffmpeg 能力（并打印 `[rffmpeg] local fallback:` 告警行） | 关闭（Server 无法应答即失败退出） |
| `RFFMPEG_SHARED_FS` | `shared_fs` | 共享文件系统直通模式（跳过上传/下载） | 关闭 |
| `RFFMPEG_LOG_FILE` | `log_file` | 提交前失败诊断日志路径（追加写入） | - |
| `RFFMPEG_JOB_ID` | —（仅环境变量） | 重新附着到该作业并下载其输出，不提交新作业 | - |

布尔变量取 `1`/`true` 或 `0`/`false`；非法取值在启动时以单行错误拒绝。

### 原选项迁移对照

下表是**已移除**的旧命令行选项，仅用于从旧版本迁移；当前入口是环境变量或配置文件。

| 原命令行选项 | 环境变量 | 配置文件键 |
|--------------|----------|------------|
| `--server <url>` / `-server` | `RFFMPEG_SERVER_URL` | `server_url` |
| `--token <t>` / `-token` | `RFFMPEG_TOKEN` | `token` |
| `-q` / `--quiet` / `-quiet` | `RFFMPEG_QUIET` | `quiet` |
| `--auto-hw[=true\|false]` | `RFFMPEG_AUTO_HW` | `auto_hw` |
| `--retry` / `-retry` | `RFFMPEG_RETRY` | `retry` |
| `--timeout <d>` | `RFFMPEG_JOB_TIMEOUT` | `job_timeout` |
| `--poll-timeout <d>` | `RFFMPEG_POLL_TIMEOUT` | `poll_timeout` |
| `--max-retries <n>` | `RFFMPEG_MAX_RETRIES` | `max_retries` |
| `--server-loss-timeout <d>` | `RFFMPEG_SERVER_LOSS_TIMEOUT` | `server_loss_timeout` |
| `--json` | `RFFMPEG_INFO_FORMAT=json` | `info_format` |
| 本地回退开关（原 `RFFMPEG_LOCAL_FALLBACK`） | `RFFMPEG_LOCAL_FALLBACK` | `local_fallback` |
| `--resume <job-id>` | `RFFMPEG_JOB_ID` | 不支持（配置文件层不承载该标识） |
| `--encoders` / `--decoders` 等双横线别名 | — | —（只认原生单横线名） |
| `--help` / `--version` | — | —（改用 `-h` / `-help` / `-version`） |
| `-o <path>` | — | —（输出改用尾部位置参数。`-o` 不是原生名，`-o` 与其后的取值一起进作业参数，因此该路径不再充当输出位置；没有其他位置参数时按缺输出在提交前拒绝） |

`-q` 已回归 ffmpeg 的固定质量语义：`-c:v mjpeg -q 2` 的取值原样进入作业参数并生效，
不再被当作静默开关。

**能力查询在 Server 无法应答时失败退出**：`-encoders`/`-decoders`/`-codecs`/`-hwaccels`/`-filters`/`-pix_fmts`/`-formats` 回答的是**集群**（Worker）的能力，与 `-buildconf`/`-layouts` 等本地查询标志定位不同。因此当 Server 不可达、令牌错误或返回错误时，CLI 打印错误并以非零码退出，**不会静默改用本地 ffmpeg 的能力列表**——否则用户会把本机能力误当成集群能力（例如据此选定一个集群并不支持的编码器）。确需本机列表时：直接运行 `ffmpeg -encoders` 等本地命令，或设置 `RFFMPEG_LOCAL_FALLBACK=1` 显式开启回退（回退时会打印 `[rffmpeg] local fallback: …; listing LOCAL ffmpeg capabilities` 告警行）。

**未配置 Server URL 时的连接失败提示**：环境变量与配置文件都没有提供 Server URL 时，CLI 使用默认 `http://localhost:8080`；此时若健康检查失败，除错误信息外会额外打印一行提示（说明当前用的是默认 URL，并提示设置 `RFFMPEG_SERVER_URL` 或写配置文件），避免首次使用只看到 `connection refused` 而无从判断。配置面给出过 URL 时不打印该提示。

**提交前失败诊断日志（`RFFMPEG_LOG_FILE`）**：设置该变量指向一个可写文件后，CLI 会在「提交作业之前」以非零退出码退出时，把一条诊断记录追加写入该文件——包含时间戳、进程 PID、退出码、Server URL、命令行（令牌已脱敏）以及本次运行捕获的 stderr 内容。这用于诊断「CLI 在提交前即退出、Server 与 Worker 均无对应 job 记录」的偶发故障：此类故障无服务端线索，仅靠 CLI 侧的 stderr 才能定位。默认不设置（零开销、不改动 stderr 与文件系统），仅当需要诊断时按需开启。日志文件以 `0600` 权限创建，避免令牌（若未来扩展写入）被其他用户读取。

### 认证

- Server 未配置 token 时**拒绝一切请求**（401），并在启动日志打印 WARNING；因此 CLI 必须设置与 Server `--auth-token` 一致的令牌，只经配置面给出：环境变量 `RFFMPEG_TOKEN`，或配置文件 `"token": "<token>"`（命令行不承载 rffmpeg 自有配置）。
- 未设置凭证时，CLI 会在首个业务请求收到 401 错误并直接退出，**不会回退到本地 ffmpeg**。

