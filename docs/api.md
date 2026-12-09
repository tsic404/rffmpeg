# HTTP API

Server 提供 RESTful API，基础路径为 `/api/v1`。所有业务端点使用同一个 Bearer 令牌；未配置令牌时 Server 拒绝全部请求（fail closed），只有健康检查在不携带凭据时可用。

## 文件上传

### 简单上传
```
POST /api/v1/upload
Content-Type: multipart/form-data

Response:
{
  "file_id": "<sha256>",
  "message": "File uploaded successfully"
}
```

### 分块上传

```
# 初始化分块上传
POST /api/v1/upload/init
{
  "filename": "video.mp4",
  "file_size": 1073741824,
  "chunk_size": 10485760
}

Response:
{
  "upload_id": "uuid",
  "chunk_size": 10485760,
  "total_chunks": 103
}

# 上传分块
POST /api/v1/upload/chunk/{uploadId}/{chunkIndex}
Content-Type: application/octet-stream
[chunk data]

# 获取上传进度
GET /api/v1/upload/progress/{uploadId}

# 完成上传
POST /api/v1/upload/complete
{
  "upload_id": "uuid"
}

# 取消上传
POST /api/v1/upload/cancel/{uploadId}

# 恢复上传
GET /api/v1/upload/resume/{uploadId}
```

## 任务管理

```
# 提交任务
POST /api/v1/jobs
{
  "input_files": ["file_id_1", "file_id_2"],
  "args": ["-i", "input.mp4", "-c:v", "libx264", "output.mp4"],
  "output_filename": "output.mp4",
  "priority": 0
}

Response:
{
  "job_id": "uuid",
  "message": "Job submitted"
}

# 列出任务（分页，按创建时间倒序）
GET /api/v1/jobs?limit=50&offset=0

Response:
{
  "jobs": [
    {
      "id": "uuid",
      "status": "completed",
      "input_files": ["file_id"],
      "args": [...],
      "created_at": "2024-01-01T00:00:00Z"
    }
  ]
}

# 查询任务状态
GET /api/v1/jobs/{jobId}

Response:
{
  "job": {
    "id": "uuid",
    "status": "completed",
    "input_files": ["file_id"],
    "args": [...],
    "output_files": ["output_file_id"],
    "worker_id": "worker_uuid",
    "exit_code": 0,
    "cached": true,
    "created_at": "2024-01-01T00:00:00Z",
    "started_at": "2024-01-01T00:00:05Z",
    "finished_at": "2024-01-01T00:00:12Z"
}
```

> **访问模型**：`GET /api/v1/jobs`（列表）与 `GET /api/v1/jobs/{jobId}`（单查）采用同一单令牌访问模型——持有有效令牌的调用方可读取全部 job 的完整元数据（`input_files`、`args`、`output_filename`、`direct_paths` 等）。这是有意设计：本服务假定令牌持有者即为可信客户端；若需要按客户端隔离 job 可见性，请在接入层（如反向代理 / 独立令牌池）实现，而非依赖服务端字段裁剪。

## 缓存命中可观察性

当任务结果命中 Worker 本地缓存时：

- CLI 会在 stderr 收到 `[rffmpeg] Cache hit: <key>`（`<key>` 为完整的 64 位十六进制缓存键）；该通知属于 `[rffmpeg]` 可观察性通道，即使 `RFFMPEG_QUIET`（静默模式）也照常打印——静默只抑制 banner/进度/统计噪声与 ffmpeg 自身 stderr，不抑制 `[rffmpeg]` 通知行。
- 任务的 `GET /api/v1/jobs/{jobId}` 响应中 `cached` 字段为 `true`，底层 SQLite `jobs` 表新增 `cached` 列（`INTEGER DEFAULT 0`，`1` 表示命中缓存），可直接查询：`SELECT id FROM jobs WHERE cached = 1;`

## 缓存按内容寻址

`POST /api/v1/upload` 返回的 `file_id` 是上传文件内容的 SHA-256（`pkg/server/storage/storage.go` 的 `SaveFileByContent`；分块上传在 `complete` 时同样按最终内容哈希重命名）。缓存键 `GenerateCacheKey` 以 `inputSources`（即 `file_id` 列表）参与哈希。因此缓存是**按内容寻址**的：只要输入内容字节一致，无论它来自哪个本地路径、上传过多少次，都会得到相同的 `file_id`。就缓存键维度而言，只有内容变化（或参数/`auto_hw`/输出扩展名/编码器变化）才会改变缓存键并导致键维度的未命中；在缓存条目未过期、未被逐出、元数据完整的前提下，键相同的请求才会命中缓存——TTL 过期（默认 24h，`pkg/worker/cache.go:373`）、LRU 逐出、缓存禁用、元数据损坏或大小不符（`cache.go:386-390`）都会在键不变的情况下返回未命中。

最小可复现示例：

以下命令假定已配置认证令牌：先 `export RFFMPEG_TOKEN=<T>`，令牌须与 Server 的 `--auth-token <T>` 一致。

```bash
# 同一内容的两个 byte-identical 副本
cp input.mp4 copy.mp4

# 两次提交：不同的本地路径，相同的内容
./bin/rffmpeg -i input.mp4 -c:v libx264 out1.mp4
./bin/rffmpeg -i copy.mp4  -c:v libx264 out2.mp4
```

第二次提交时 CLI 的 stderr 会出现 `[rffmpeg] Cache hit: <key>`，且该任务 `GET /api/v1/jobs/{jobId}` 的 `cached` 字段为 `true`——两次上传得到相同 `file_id`，转码参数相同，缓存键相同，输出复用第一次的结果。

**为什么不把 canonicalized 本地路径放进缓存键。** 服务器拿不到可靠的原始路径：上传模式下 `file_id` 是内容哈希，本地路径只存在于 CLI 一侧，不随任务提交；唯一携带路径的是 `RFFMPEG_SHARED_FS=1` 直通模式，而 Worker 在该模式下显式跳过缓存读写（`pkg/worker/worker.go` 的 `directMode` 门控）——路径缓存既不生效也无法区分场景。若强行把路径纳入缓存键，还会把缓存从「同一内容只转码一次」退化为「每条路径转码一次」，放大存储与 CPU 成本。缓存以内容为边界是正确且可解释的：内容相同的输入本就应产生相同输出，路径只是读取位置，不应影响转码结果。

```
# 取消任务
DELETE /api/v1/jobs/{jobId}

# 更新任务（Worker 使用）
PATCH /api/v1/jobs/{jobId}
{
  "status": "completed",
  "exit_code": 0,
  "progress": 100
}

# 上传任务输出文件（Worker 使用）
POST /api/v1/jobs/{jobId}/output

# 实时日志（WebSocket）
GET /api/v1/jobs/{jobId}/log
Upgrade: websocket
```

## 任务状态

| 状态 | 说明 |
|------|------|
| `pending` | 等待调度 |
| `queued` | 已分配给 Worker，等待执行 |
| `running` | 正在执行 |
| `completed` | 执行成功 |
| `failed` | 执行失败 |
| `cancelled` | 已取消 |

## 错误响应

当提交任务时，如果服务端检测到没有可用的 Worker，会立即返回 503 Service Unavailable 错误，而不是让任务进入等待队列：

```
HTTP/1.1 503 Service Unavailable
Content-Type: application/json

{
  "code": "worker_unavailable",
  "message": "No workers available. Please ensure at least one worker is registered and online."
}
```

如果请求的编码器没有任何 Worker 支持（含同 codec family 的兼容编码器），服务端会落库该任务并标记 `failure_type=ENCODER_UNAVAILABLE`，返回 200 与 `job_id`；CLI 随后通过状态轮询观察到 `failed`（与 `INPUT_UNREACHABLE` / `NO_WORKER_AVAILABLE` 对称）：

```json
HTTP/1.1 200 OK
Content-Type: application/json

{
  "job_id": "<uuid>",
  "message": "No worker available with encoder: h264_nvenc (or compatible encoders)"
}
```

查询该任务时 `status=failed`、`failure_type=ENCODER_UNAVAILABLE`、`error` 含编码器名。

集群内完全没有任何 Worker、或 Worker 持有该编码器但心跳已过期时，仍走上面的 503 `worker_unavailable` 快速失败（不落库）。

## 失败类别（failure_type）

任务失败或超时后，`failure_type` 字段给出机器可读的失败类别，取值见 `api/openapi.yaml`（`INPUT_UNREACHABLE`、`ENCODER_UNSUPPORTED`、`ENCODER_UNAVAILABLE`、`DISK_FULL`、`TIMEOUT`、`WORKER_CRASH`、`FFMPEG_ERROR`、`NO_WORKER_AVAILABLE`、`INFRA`）。其中 `INFRA` 与 `ENCODER_UNSUPPORTED` 两个类别**无法通过 CLI 端到端触发**，由单元测试与 worker 端到端测试覆盖（`pkg/worker/failure_classify_test.go`、`pkg/worker/failure_matrix_e2e_test.go`）；全量回归验收不应将二者的「CLI 不可达」判定为缺陷。

- **`INFRA`**：worker 侧 ffmpeg 执行之外的基建故障，由 `reportInfraFailure` 直接写入 `INFRA` 桶。`pkg/worker/worker.go` 中共十余处写点，覆盖作业目录创建/清理、server 通信（`running` 状态更新、stdout 流式回传）、输出上传、探测通道（ffprobe 失败、结果编组/写回/上传）等；上传输入文件（server file ID）经 worker↔server 通道取回失败也经 `reportInputDownloadFailure` 归入 `INFRA`（远程 URL 输入取回失败则归 `INPUT_UNREACHABLE`）；但两者在写盘时遇到 `ENOSPC`/`No space left on device` 都优先归 `DISK_FULL`——这是 worker 本地磁盘满，不是通道或输入故障。这些故障由运行期环境条件驱动（worker temp 目录、worker↔server 通道、磁盘、探测通道），与用户提交的 ffmpeg 参数无关，因此无法由一次正常的 CLI 提交确定性地触发，端到端回归中不可达，仅能通过故障注入（如作业级 temp 目录覆写）稳定复现。

- **`ENCODER_UNSUPPORTED`**：需要 ffmpeg 输出 `Unknown encoder` / `No such encoder` 等才能命中 `isEncoderUnsupported` 的 13 个 pattern。但完全未知的编码器（拼写错误 / 不存在）在提交时即被服务端落库为 `ENCODER_UNAVAILABLE`（见上文[错误响应](#错误响应)），作业不会到达 worker、更不会执行 ffmpeg；`h264_v4l2m2m` 这类「已列出但设备缺失」的编码器会走 worker 多阶段重试 + 软编兜底，ffmpeg 实测 stderr 为 `Could not find a valid device` / `can't configure encoder`，不匹配上述任何 pattern，落入兜底分支归类为 `FFMPEG_ERROR`（实际归类随 FFmpeg 版本与 stderr 输出而异）。worker 侧的 `Unknown encoder` stderr 分类由 mock ffmpeg fixture 端到端覆盖（`pkg/worker/failure_matrix_e2e_test.go`）。

## 输出下载

```
GET /api/v1/output/{fileId}
```

## 网络输出（协议地址目标）

非直通模式下，输出名可以是带主机名的绝对协议地址（`rtmp://`、`rtmps://`、`srt://`、`udp://`、`http(s)://` 等；`file` scheme 不在此列）。这类目标由 Worker 交给 ffmpeg 直接写向该地址，不产生本地文件：作业不下载产物，缓存也不参与这类作业。

推流地址与远程输入共用同一套地址判据：回环、链路本地、共享地址空间、未指定、组播广播与保留段一律拒绝，RFC1918 与 IPv6 唯一本地地址放行，判定按解析后的地址（字面地址按自身、主机名按解析结果、多地址任一命中即拒）。

- 字面地址落在拒绝类别：提交即 400 `invalid_request`，作业不创建。字面地址的数值写法（`127.1`、`2130706433`、`0x7f000001`、`0xa9fea9fe` 等）按解析器归一化后的地址判定，与点分形式同一结论。
- 主机名解析落在拒绝类别：作业失败 `INFRA`，在 ffmpeg 启动前拒绝，目标端收不到连接。
- 目标地址判定不出（主机名解析失败，或写法无法归一为地址）：同样在连接前拒绝，作业失败 `INFRA`，不交给 ffmpeg 的解析器。
- 直通模式的输出名仍按共享文件系统空间判定，协议地址不是直通目标。

```bash
# 推流到内网 RTMP 服务器
rffmpeg -i input.mp4 -c:v libx264 -f flv rtmp://10.0.0.5:1935/live/stream
```

## Worker 接口

```
# 注册
POST /api/v1/workers/register
{
  "worker_id": "uuid",
  "name": "worker-1",
  "capabilities": {
    "gpu_model": "NVIDIA RTX 3080",
    "gpu_devices": [
      {"type": "nvenc", "name": "NVIDIA RTX 3080", "vendor": "NVIDIA", "accessible": true}
    ],
    "encoders": ["libx264", "h264_nvenc"],
    "decoders": ["h264"],
    "ffmpeg_version": "ffmpeg version 5.1",
    "max_concurrent": 2,
    "video_encoders": [
      {"name": "libx264", "type": "video", "is_hw": false},
      {"name": "h264_nvenc", "type": "video", "is_hw": true}
    ]
  }
}
```

`encoders` 是规范字段（必填）：注册校验、调度匹配（`json_each(w.encoders)`）与
worker 列表响应都只使用它。`video_encoders` 是**可选的请求侧增强元数据**，
只在 `GET /api/v1/encoders` 聚合端点为每个编码器提供 `description`/`is_hw`；
客户端只发 `encoders` 时，服务端会按名字自动派生 `video_encoders`。上例中的
`video_encoders` 为可选字段（仅展示富元数据形态），可整体省略。

`gpu_devices` 是 worker 探测到的全部 GPU 明细（`type`/`name`/`vendor`/`accessible`，
另有 `path`/`driver_version`/`qsv_healthy`/`qsv_error`），由服务端持久化并在
`GET /api/v1/workers` 响应中返回。`gpu_model` 是兼容旧客户端的单值字段，自动探测时默认等于
`gpu_devices[0].name`（首张卡）；但配置 `manual_gpu_model`（或 `auto_detect_gpu=false`）时
由 worker 独立设置，此时可能没有对应的 `gpu_devices`。多卡宿主机要看第二张及以后卡的
存在/型号/可用性，以 `gpu_devices` 为准。

### 多 Worker 同名部署（清理路径与新鲜窗口语义）

多个 Worker 进程可以共享同一个 `name`（例如 Deployment 的多个副本、或同一逻辑节点的重启），它们以各自独立的 `worker_id` 并存。同名行通过两条路径回收，二者互补：

1. **注册时清理（register-time DELETE）**：`POST /api/v1/workers/register` 写入新 `worker_id` 前，会删除同名且 `id` 不同的 stale 行——`status = 'offline'`，或 `last_heartbeat` 早于 `--worker-heartbeat-timeout`（新鲜窗口）的"活但已死"行（crash 后未等巡检就重启的场景）。逻辑见 `pkg/server/db/db.go` 的 `CreateOrUpdateWorker`。
2. **巡检清扫（monitor sweep）**：健康监控每 `--worker-health-check-interval`（默认 30s）运行一次：先把心跳超过 `--worker-heartbeat-timeout` 的 worker 标记为 `offline` 并迁移其任务，再把 `status = 'offline'` 且 `last_heartbeat` 早于 `now - --worker-offline-threshold`（默认 10m）的行从 `workers` 表删除并移出内存状态表。逻辑见 `pkg/server/workerhealth/monitor.go` 的 `checkWorkers`。

**新鲜窗口内的重启不会立即回收旧行**：worker crash 后若在心跳新鲜窗口内（如 <20s，默认窗口 90s）以新 `worker_id` 立即重启，旧行 `status` 仍是非 `offline` 且心跳尚未过期，注册时清理不会动它；该行会保留到巡检标记 `offline`，并在此后其 `last_heartbeat` 早于 `now - --worker-offline-threshold` 时由巡检删除。这是设计使然，不是泄漏的重复行——在此期间新行已正常注册并接管调度，旧行只是等待常规回收。

**并发同名 worker 不受影响**：心跳新鲜的多个同名 worker（各自持有不同 `worker_id`）在注册时互相保留，不会被清理——只有 offline 或心跳过期的同名行才会被删除。

```
# 心跳（含 GPU 利用率与显存指标，由 nvidia-smi 采样）
POST /api/v1/workers/heartbeat
{
  "worker_id": "uuid",
  "status": "busy",
  "active_jobs": ["job_id_1"],
  "jobs_per_sec": 1.2,
  "gpu_metrics_valid": true,
  "gpu_util_percent": 87,
  "gpu_mem_used_mb": 4096
}
```

字段说明：

- `jobs_per_sec`：自上次心跳以来的**每秒完成作业数**（jobs/sec）。
- `gpu_util_percent`：多卡机器上是所有 GPU 利用率的**求和**（两块卡各 50% 上报 100），
  因此多卡主机上超过 100 属于正常。
- `gpu_metrics_valid=false` 时 `gpu_util_percent` / `gpu_mem_used_mb` 为 0，
  含义是"本次无采样"（nvidia-smi / intel_gpu_top / amdgpu sysfs 均不可用或失败），
  而不是"利用率 0%"；服务端会保留上一次有效采样。合法的 0% 读数始终会上报。

```

# Worker 列表（含实时健康指标）
GET /api/v1/workers
GET /api/v1/workers?active_only=true
{
  "cluster_median_throughput": 0.4,
  "workers": [
    {
      "id": "uuid",
      "status": "busy",
      "gpu_model": "Intel UHD Graphics 630",
      "gpu_devices": [
        {"type": "qsv", "name": "Intel UHD Graphics 630", "vendor": "Intel", "accessible": true},
        {"type": "vaapi", "name": "AMD Radeon HD 8570", "vendor": "AMD", "accessible": false}
      ],
      "health": {
        "status": "busy",
        "gpu_metrics_valid": true,
        "gpu_util_percent": 87,
        "gpu_mem_used_mb": 4096,
        "active_jobs": ["job_id_1"],
        "jobs_per_sec": 0.4,
        "ewma_jobs_per_sec": 0.35,
        "completed_jobs": 12,
        "last_seen": "2024-01-01T00:00:00Z"
      }
    }
  ]
}

# 拉取任务
GET /api/v1/workers/{workerId}/jobs
```

默认返回全部记录（含 `--worker-offline-threshold` 窗口内尚未回收的 offline 行）；加 `?active_only=true` 只返回非 offline 的记录。

字段说明：

- `health.gpu_metrics_valid` / `health.gpu_util_percent` / `health.gpu_mem_used_mb`：三者**始终输出**
  （CPU-only 或无采样时为 0），由 `gpu_metrics_valid` 区分"GPU 空闲（合法 0%）"与"本次无采样"，
  面板无需靠字段缺失来判断；无采样时数值保留上一次有效采样。
- `health.ewma_jobs_per_sec`：该 worker 吞吐的 EWMA 平滑值（jobs/sec），慢节点检测直接用它与
  集群中位数比较；首次心跳样本前为 0。
- `health.completed_jobs`：本次注册以来该 worker 完成的作业累计数（失败/取消/probe 不计入）。
  驱逐判定的预热门槛（`MinJobsForEviction=5`）比对该值，**始终输出**（首次心跳前为 0），
  因此外部可直接判断某 worker 是否已通过预热、进入中位数样本池，无需靠字段缺失猜测。
- `cluster_median_throughput`：参与慢节点判定的集群 EWMA 中位数原值（offline / 预热中 / 持续空闲
  worker 排除在外，与驱逐判定同口径）；不足两个有效样本时为 0。E2E 断言慢节点判定可直接比较
  `health.ewma_jobs_per_sec` 与该值，无需等待真实驱逐事件。


## 健康检查

健康探针挂在 `/health` 与 `/api/v1/health` 两条路径上，二者同实现、同形。应答面按请求是否携带凭据分层，判定只按「键是否存在」，不比较键值：

| 请求 | 状态码 | 响应体 |
|---|---|---|
| 不携带凭据 | 200 | `{"status":"healthy"}` |
| 携带有效凭据 | 200 | `{"status":"healthy","version":"1.0.0","auth_enabled":true}` |
| 携带无效凭据 | 401 | `{"code":"unauthorized","message":"..."}`（C-52 错误体，不含健康字段） |

- 未配置 `--auth-token` 时，不携带凭据的探针照常返回最小面；携带任何凭据的探针按无效凭据处理，返回 401。
- `version` 与 `auth_enabled` 是持凭据读者才可见的诊断信息。携带有效凭据时三键恒在——`--version` 为空也照常输出空的 `version` 键。
- 允许集合之外的键出现即违约，集合内的键缺失同样违约；两条路径在状态码、键集合与错误体上逐项同形。

**并发下的探活隔离**：该端点只读进程内状态（版本、鉴权是否启用），不查数据库、不碰存储，因此不与业务端点争用连接池——13 个客户端并发上传/提交不会通过共享资源把它挤掉。响应的写出路径同样不耦合日志目的地：access log 写入有界队列、由后台 goroutine 落盘，目的地阻塞（stdout 管道写满、文件系统压力）时丢弃并计数（目的地恢复后输出 `[accesslog] lost N access log line(s)`，分别报告队列满丢弃数与写入失败数），而不是让响应等待日志写完。这一点必须有：chi 默认的 access log 写在响应 flush 之前，一次阻塞的日志写会让**所有**在途响应一起等待，表现为「服务端日志里 200/µs、客户端却等了几十秒」的全端点延迟尖刺。

**CLI 启动探针的重试预算**：CLI 在每次命令开始时探测该端点，使用独立于业务请求的客户端与预算——单次尝试 20s、最多 3 次、退避 1s/2s，最坏 **63s** 后放弃（3×20s + 1s + 2s）。这比它所取代的单次 30s 尝试更长：最坏等待翻倍是有意的取舍——探针存在的意义是熬过短暂卡顿而不是立刻报错，且该最坏值只在每次尝试都挂起时才会付出；连接被拒与非 200 状态仍立即报错（重试不能让不存在的服务端应答，也不改变已给出的否定答复）。因此服务端因宿主机内存/IO 压力短暂卡顿时，后续尝试可以接管，而不是以 `server health check failed: context deadline exceeded` 直接放弃整条命令。
