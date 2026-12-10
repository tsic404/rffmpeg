# HTTP API 参考

Server 提供 RESTful API，基础路径为 `/api/v1`；除健康检查外都需要 Bearer 令牌。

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
  "input_files": ["<file_id_from_upload>"],
  "args": ["-i", "<INPUT_FILE>", "-c:v", "libx264", "-c:a", "aac"],
  "output_filename": "output.mp4"
}

Response:
{
  "job_id": "<uuid>",
  "message": "Job submitted successfully"
}

# input_files 的数量必须与 args 中 <INPUT_FILE> 的数量一致；-i 的取值只能是该占位符，不能写本地文件名；输出名只放在 output_filename。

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

- CLI 会在 stderr 收到 `[rffmpeg] Cache hit: <key>`（`<key>` 为完整的 64 位十六进制缓存键）；该通知属于 `[rffmpeg]` 可观察性通道，即使 `RFFMPEG_QUIET=1`（静默模式）也照常打印——`RFFMPEG_QUIET=1` 只抑制 banner/进度/统计噪声与 ffmpeg 自身 stderr，不抑制 `[rffmpeg]` 通知行。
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

- **`ENCODER_UNSUPPORTED`**：需要 ffmpeg 输出 `Unknown encoder` / `No such encoder` 等才能命中 `isEncoderUnsupported` 的 13 个 pattern。但完全未知的编码器（拼写错误 / 不存在）在提交时即被服务端落库为 `ENCODER_UNAVAILABLE`（见上文「错误响应」），作业不会到达 worker、更不会执行 ffmpeg；`h264_v4l2m2m` 这类「已列出但设备缺失」的编码器会走 worker 多阶段重试 + 软编兜底，ffmpeg 实测 stderr 为 `Could not find a valid device` / `can't configure encoder`，不匹配上述任何 pattern，落入兜底分支归类为 `FFMPEG_ERROR`（实际归类随 FFmpeg 版本与 stderr 输出而异）。worker 侧的 `Unknown encoder` stderr 分类由 mock ffmpeg fixture 端到端覆盖（`pkg/worker/failure_matrix_e2e_test.go`）。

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
# 推流到 RTMP 服务器
rffmpeg -i input.mp4 -c:v libx264 -f flv rtmp://example.com:1935/live/stream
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

## 迁移与淘汰审计事件

`migration_events` 与 `worker_eviction_events` 是服务端审计表，记录的是**非正常的调度事件**，
不是每次 worker 退出都会写入。

- `migration_events` 仅在作业被从某个 worker **迁移回 pending** 时写入，两种触发路径：
  - `reason=heartbeat_timeout`：worker 心跳超时（`worker_heartbeat_timeout`，默认 `90s`）被标记
    为 offline，其上 running/queued 作业迁回 pending；这包括 worker 进程退出（优雅退出或崩溃）
    后未上报终态的作业——它们在服务端停留 `running`，直到心跳超时被迁移。
  - `reason=job_timeout`：scheduler 超时 sweep 发现作业运行超过 `job_timeout`（默认 `30m`）后
    将其重排回 pending；每次重排写一条 `job_timeout` 事件（受 `max_timeout_retries` 预算约束，
    默认 2）。
- 终态 TIMEOUT **不写迁移事件**：scheduler 在 `max_timeout_retries` 预算耗尽后 FAIL
  （`FailureTimeout`）、以及 CLI 任务预算（`RFFMPEG_JOB_TIMEOUT`）被 worker 按 ffmpeg 执行预算强制终止，两者都是
  终态 `failure_type=TIMEOUT`，不是迁移，故不写 `migration_events`、也不计入
  `GetJobTimeoutRetryCount`（该计数只统计重排次数，供 `max_timeout_retries` 预算使用）。
  终态超时的可观测入口是 `jobs.status=timeout` + `jobs.failure_type=TIMEOUT`。
- `worker_eviction_events` 仅在慢节点检测中写入：worker 的 EWMA 吞吐低于集群中位数 /
  `SlowNodeThreshold=3.0`（即低于中位数 1/3）被淘汰（`event_type=evicted`）；已 evicted 的 worker
  在吞吐恢复到中位数 / `RecoveryThreshold=1.5` 后重新入池（`event_type=recovered`）。单 worker
  集群、或完成作业数少于预热门槛（`MinJobsForEviction=5`）时不会产生淘汰事件。

**worker 优雅退出本身不写迁移事件，在飞作业经心跳超时迁移。** 当前 `cmd/worker/main.go` 收到
SIGTERM/SIGINT 后仅 `cancel()` 并退出主循环（不调用 `w.Stop()`），既不等待在飞作业结束，也无法上报
`cancelled`；进程退出后这些作业在服务端仍停留 `running`，直到健康监控在心跳超时
（`worker_heartbeat_timeout`，默认 `90s`）后把它们迁回 `pending`，并写入 `reason=heartbeat_timeout`
事件。因此迁移事件并非发生在退出瞬间，而是发生在随后的心跳超时；要让优雅退出后的作业尽快触发
迁移，应停发心跳超过 `worker_heartbeat_timeout`（或直接 `kill -9`）。

**kill → `migration_events` 可观测时延上限 ≈ `heartbeat_timeout` + `heartbeat_interval` +
`health_check_interval`。** 三个分量依次为：worker 被杀时距其最后一次心跳的时间（最坏为一个完整心跳
周期 `heartbeat_interval`，默认 30s）、服务端判定该心跳过期所需的 `worker_heartbeat_timeout`
（默认 90s）、以及健康监控的巡检周期 `worker_health_check_interval`（默认 30s）——offline 标记与迁移
事件只在巡检的 `checkWorkers` 中写入（`pkg/server/workerhealth/monitor.go`），心跳过期后还须等最多
一个巡检周期才落库。默认参数下该上限约 150s，轮询 `migration_events` 的脚本至少要等满该窗口再判定
事件缺失，短于此的轮询会把「尚未写入」误判为「不会写入」。

**验收短窗口需同步调低 worker 心跳周期。** 心跳超时迁移的观测窗由服务端 `--worker-heartbeat-timeout`
（默认 90s）决定，而 worker 心跳周期（配置文件 `heartbeat_interval` / 环境变量
`RFFMPEG_HEARTBEAT_INTERVAL`，默认 30s）必须低于该阈值——只调一端都不行：周期大于阈值时活 worker
会被反复误判 offline，阈值大于周期时观测窗仍受阈值约束。要把迁移观测压进约 2 分钟的验收窗，需把两端
一起降到 15–20s（如 `--worker-heartbeat-timeout 15s` + `RFFMPEG_HEARTBEAT_INTERVAL=15s`）。

**worker 会降低 ffmpeg 子进程的 CPU 调度优先级（nice 10）。** 高 CPU 编码（如 `-preset veryslow` 逼近
主机全部核心）时，ffmpeg 不再抢占 worker 自己的线程——心跳 goroutine 与 server 的控制面因此始终能拿到
CPU，避免「活 worker 因心跳延迟被误判 offline、其运行中作业被反复迁移直至重试预算耗尽」。nice 只在 CPU
争用时生效，独占节点上转码吞吐不受影响。

