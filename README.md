# rffmpeg

**rffmpeg** 是一个分布式 FFmpeg 转码系统，允许将 FFmpeg 转码任务分发到多个 Worker 节点执行，实现负载均衡和资源利用最大化。

## 项目简介

rffmpeg 提供了一个与原生 FFmpeg 命令行兼容的客户端工具，用户可以像使用本地 FFmpeg 一样提交转码任务，任务会被自动分发到集群中的 Worker 节点执行。系统支持：

- **分布式转码**：将转码任务分发到多个 Worker 节点
- **负载均衡**：自动调度任务到空闲 Worker
- **实时日志**：通过 WebSocket 实时获取转码进度
- **断点续传**：支持大文件分块上传和断点续传
- **安全通信**：支持 TLS/HTTPS 和双向 TLS 认证 (mTLS)
- **Worker 健康监控**：自动检测和处理离线 Worker

## 系统架构

```
┌─────────────┐     ┌─────────────────────────────────────┐     ┌─────────────┐
│   CLI       │────▶│              Server                 │◀────│   Worker    │
│  (rffmpeg)  │     │  ┌─────────┐  ┌─────────┐  ┌──────┐│     │  (ffmpeg)   │
└─────────────┘     │  │  API    │  │Scheduler│  │  DB  ││     └─────────────┘
                    │  │ Handler │  │         │  │SQLite││
                    │  └─────────┘  └─────────┘  └──────┘│
                    │  ┌─────────┐  ┌─────────┐          │
                    │  │Storage  │  │WebSocket│          │
                    │  └─────────┘  └─────────┘          │
                    └─────────────────────────────────────┘
```

### 组件说明

| 组件 | 说明 |
|------|------|
| **Server** | 中央协调服务器，管理任务队列、Worker 注册、文件存储和任务调度 |
| **Worker** | 执行节点，运行 FFmpeg 转码任务，定期向 Server 发送心跳 |
| **CLI** | 命令行客户端，兼容原生 FFmpeg 命令参数，将任务提交到 Server |

## 快速开始

### 前置要求

- Go 1.23+
- FFmpeg（Worker 节点需要）

### 编译

```bash
# 克隆仓库
git clone https://github.com/tsic404/rffmpeg.git
cd rffmpeg

# 编译所有组件
go build -o bin/rffmpeg-server ./cmd/server
go build -o bin/rffmpeg-worker ./cmd/worker
go build -o bin/rffmpeg ./cmd/cli
```

### 启动 Server

```bash
# 使用默认配置启动
./bin/rffmpeg-server

# 指定端口和数据目录
./bin/rffmpeg-server --port 8080 --data-dir ./data

# 使用配置文件
./bin/rffmpeg-server --config server.json
```

**启动时序与就绪探测**：Server 在完成配置校验后立即 `bind` 监听端口（日志 `Listening on :<port> (socket bound; initialization in progress)`），随后才初始化数据库、存储、健康监控与调度器，最后开始 `accept` 请求（日志 `Starting HTTP server on :<port>`）。因此端口在进程启动后几毫秒内即进入 LISTEN，不再出现"进程已启动但端口拒绝连接"的数秒窗口。两种探测信号含义不同：

- **端口可达**（TCP connect / `nc -z` / 编排端口检查）= 进程已启动、socket 已 `bind`；
- **`GET /health`（或 `/api/v1/health`）返回 200** = 处理栈初始化完成、真正可服务。

部署脚本（docker healthcheck、编排探活）若只做端口探测，将在 `bind` 瞬间即通过；若需要"可服务"语义，应探测 `/health` 的 200 响应。

### 启动 Worker

**认证前置**：Server 采用 fail-closed 设计，未配置 `--auth-token` 时拒绝全部 API 请求。启动 Worker 前请先 `export RFFMPEG_TOKEN=<T>`（或为命令追加 `--token <T>`），令牌须与 Server 的 `--auth-token <T>` 一致。

**鉴权作用范围**：`--auth-token` / Worker 的 `--token`（`RFFMPEG_TOKEN`）仅保护 rffmpeg API 通道（worker↔server：注册、心跳、任务拉取、状态上报、文件上传/下载）。用户通过 CLI 提交的**远程输入 URL** 不属于该通道——Worker 直接向该 URL 下载输入时不会携带 rffmpeg PSK，避免把内部令牌泄露给任意外部服务器。需要鉴权的远程输入 URL（私有 CDN、带签名 URL 的对象存储等）请为 Worker 配置 `--input-auth-header`（配置文件 `"input_auth_header"`、环境变量 `RFFMPEG_INPUT_AUTH_HEADER` 或命令行 `--input-auth-header`），其值会**原样**注入下载请求的 `Authorization` 头（可填 `Bearer xxx`、`Basic xxx` 等任意格式，不做格式校验）。

```bash
# 连接到本地 Server
./bin/rffmpeg-worker --server-url http://localhost:8080

# 通过 JSON 配置文件指定完整配置（名称、编码器、GPU 等）；令牌写在配置文件 "token" 字段或用 --token/RFFMPEG_TOKEN 提供，缺失时注册与心跳均返回 401
./bin/rffmpeg-worker --config worker.json --token <T>

# 通过环境变量覆盖配置项（如名称、最大并发）
RFFMPEG_WORKER_NAME=worker-1 RFFMPEG_MAX_CONCURRENT=2 ./bin/rffmpeg-worker
```

### 使用 CLI 提交任务

**认证前置**：CLI 提交任务前请先 `export RFFMPEG_TOKEN=<T>`（令牌只经配置面给出，命令行不承载），令牌须与 Server 的 `--auth-token <T>` 一致；未设置凭证时会在首个业务请求收到 401 并直接退出。

```bash
# 基本转码（与原生 ffmpeg 命令兼容）
./bin/rffmpeg -i input.mp4 -c:v libx264 -c:a aac output.mp4

# 指定远程 Server（配置面，不是命令行选项）
RFFMPEG_SERVER_URL=http://your-server:8080 ./bin/rffmpeg -i video.mkv output.mp4

# 静默模式
RFFMPEG_QUIET=1 ./bin/rffmpeg -i input.mp4 -vf scale=1280:720 output.mp4

# 指定任务执行预算
RFFMPEG_JOB_TIMEOUT=30m ./bin/rffmpeg -i input.mp4 -c:v libx264 output.mp4

# 指定等待 Worker 的轮询上限（默认 10m）
RFFMPEG_POLL_TIMEOUT=20m ./bin/rffmpeg -i input.mp4 -c:v libx264 output.mp4

# 调整连接中断后的重试次数（默认 14 次，约 5 分钟）
RFFMPEG_MAX_RETRIES=5 ./bin/rffmpeg -i input.mp4 -c:v libx264 output.mp4

# 调整「已提交任务等待期间」Server 断连的快速失败预算（默认 30s；0 = 关闭该预算）
RFFMPEG_SERVER_LOSS_TIMEOUT=15s ./bin/rffmpeg -i input.mp4 -c:v libx264 output.mp4

# 提交被限流（429）时自动退避重投（指数退避，默认关闭）
RFFMPEG_RETRY=1 ./bin/rffmpeg -i input.mp4 -c:v libx264 output.mp4

# 重新附着到此前放弃等待的任务（退出码 2）并取回其输出
RFFMPEG_JOB_ID=3f2a9c1e-4b7d-4f6a-9c21-8d0e5b7a1234 ./bin/rffmpeg -y
```

**静默模式（`RFFMPEG_QUIET`）**：配置面开启静默后抑制进度类输出——banner、上传/下载进度（`Uploading`/`Uploaded`/`Downloading`/`Output saved` 等）、`Job status:` 状态轮询、`Progress: …% | ETA: …` 转码进度行，以及 Worker 实时 stderr 中 ffmpeg 自身的输出（输入头/编码器信息、错误与警告行）。`[rffmpeg]` 前缀的通知行（如 `[rffmpeg] Cache hit: <key>`、编码器改写/回退）不属于进度输出，静默下仍写入 stderr；任务终态失败报告（`Job failed:` / `Job timed out:` 等）始终打印、不受静默影响。需要查看 ffmpeg 原始错误/警告时，去掉 `RFFMPEG_QUIET` 重新运行即可。`-q` 是 ffmpeg 自己的固定质量选项，rffmpeg 原样透传、不再把它当静默开关。

**进度行单调不回退**：`Progress: …% | ETA: …` 只增不减，且作业级同样成立。Worker 在 ffmpeg 中途崩溃（OOM、SIGABRT 等）后走多阶段重试、从零重跑时，重试的早期帧被丢弃而不是把已显示的百分比拉回去——stderr 里先出现的 `[RETRY] Initial attempt failed (…)` 行就是这个重跑的信号，进度停在崩溃点直到重试追平。作业被迁移到另一 Worker 重新执行时，Server 按 jobID 拒绝回退的进度上报（既不存储也不广播），因此新 Worker 从 0 重跑的低百分比不会让已显示的进度回退：进度停在迁移前的高点，待新 Worker 追平后继续推进（此时 stderr 中会再次出现 ffmpeg 头与改写通知行）。

**硬件编码升级（`RFFMPEG_AUTO_HW`）与参数去向**：配置面开启 `RFFMPEG_AUTO_HW` 后，Worker 把软件编码升级为本地硬件编码（如 `libx264 → h264_qsv`），改写结果通过 `[rffmpeg]` 行输出：升级/回退行之后紧跟一行「参数去向」，逐个列出用户传入的编码参数在目标编码器上的形态——改名的显示映射关系（`-crf 23 → -global_quality 23`），值被转换的显示新值（`-preset slow → -preset p7`），名字与值都不变的原样列出（`-profile high`）：

```bash
$ RFFMPEG_AUTO_HW=1 rffmpeg -i input.mp4 -c:v libx264 -crf 23 -preset fast output.mp4
[rffmpeg] upgraded libx264 → h264_qsv
[rffmpeg] h264_qsv params: -crf 23 → -global_quality 23, -preset fast → -preset 6
```

目标编码器不支持的参数（如 h264_qsv 上的 `-tune`）标注为 `(not supported by h264_qsv)`——它们对硬件编码器不生效，日志给出显式提示而不是随升级静默忽略。该行与静默开关无关（`[rffmpeg]` 行始终打印）；未传编码参数时不输出该行。

内联写法（`-preset=fast`）不是合法的 ffmpeg 参数——编码器选项只能写成 `-preset fast`，写成等号形式会被 ffmpeg 硬拒（`Unrecognized option 'preset=fast'`）。rffmpeg 不「修复」这类参数：内联形式的值保持用户原样，交由 ffmpeg 报错，错误信息里出现的是用户自己写的字符串。

**QSV 的 `-preset` 用数值 TargetUsage 表达**：`h264_qsv`/`hevc_qsv` 的 `-preset` 是 TargetUsage 整数（1 = 最重质量，7 = 最快），不是 x264 的档位名。rffmpeg 把 x264 档位名换算成该数值——`ultrafast`/`superfast`/`veryfast` → `7`，`faster`/`fast` → `6`，`medium` → `4`，`slow` → `3`，`slower` → `2`，`veryslow`/`placebo` → `1`；已经是数值的输入原样透传。`fast` 落到 6 而不是 5，是因为 Intel 驱动把 TargetUsage 5 与默认档位 4 渲染成完全相同的码流（实测 `-preset fast` 与不传 preset 的 h264_qsv 输出 md5 一致），映射到 5 等于用户的提速请求被静默忽略；6 是编码器实际会执行的第一档「比默认更快」。

**任务执行预算（`RFFMPEG_JOB_TIMEOUT` / 配置文件 `job_timeout`）**：该值为每个转码任务的 **ffmpeg 执行预算**（Go duration 格式，如 `30s`/`5m`/`2h`），只约束 ffmpeg 进程本身的运行时长——上传、调度、输入下载、时长探测等执行前阶段不占用该预算。Worker 在 ffmpeg 执行起点开始计时，用完预算即终止进程，作业判为 `timeout`（`failure_type=TIMEOUT`）。短输入（如 <5s 的测试片段）或命中 Worker 缓存的作业会在超时前正常完成（rc=0），**不会触发超时路径**——这是预期行为，不是超时失效。要真正验证超时路径，需用足够大、编码足够慢的输入把执行时长拉到超过预算，例如：

```bash
RFFMPEG_JOB_TIMEOUT=5s ./bin/rffmpeg -i test-large.mp4 -c:v libx264 -preset veryslow output.mp4
```

取值必须大于 0；非法取值（如 `0`、`-5m`、非 duration 字符串）在提交前拒绝。未给出时不下发该字段，生效值取 Server 侧作业超时。

`-preset veryslow` 使软件编码耗时远超 5s，作业才会被 Worker 终止并返回 `timeout`。

**覆盖语义（`-y` / `-n`）**：输出文件已存在时，CLI 在**提交任务之前**（上传与调度都未发生，与 ffmpeg 一致）按 ffmpeg 语义处理本地目标路径，默认上传/下载模式与共享文件系统直通模式行为一致：

| 参数 | 行为 | stderr |
|------|------|--------|
| `-y` | 无提示覆盖已存在的目标文件（下载阶段截断重写；直通模式由 Worker 侧 ffmpeg 原生覆盖） | 无 |
| `-n` | 直接失败，不提交任务、不触碰既有文件 | `File '<path>' already exists. Exiting.` |
| `-y` 与 `-n` 同时传入 | 参数自相矛盾，直接失败（与 ffmpeg 一致：不检查目标文件是否存在，也不提交任务） | `Error, both -y and -n supplied. Exiting.` |
| 未传（默认） | 与 ffmpeg 非交互行为一致：拒绝覆盖并失败，不提交任务 | `File '<path>' already exists. Overwrite? [y/N] Not overwriting - exiting` |

除 `-y` 外均以退出码 `1` 结束。`-y -n` 是**标志冲突**而非覆盖冲突：即使目标文件不存在也按上表报错，不再被误报为「文件已存在」。多输出（`_N` 后缀展开）同样在提交前检查，命中任一残留副本即按上表处理。流式输出（`-`）与网络 URL 输出（`rtmp://`、`srt://` 等）没有本地目标路径，不受覆盖语义约束。`-y`/`-n` 同时透传给 Worker 侧 ffmpeg，因此远端执行与本地上传/下载两端的覆盖判定一致。

作业超时（或失败/取消、客户端放弃等待）后，CLI 在默认上传/下载模式下会清理输出路径上残留的陈旧产物，避免上一次运行留下的同名文件被误认为本次转码成功。清理遵循覆盖语义：仅当传了 `-y` 时才删除陈旧产物；未传 `-y`（或传 `-n`）时保留既有文件并提示。多输出（`_N` 后缀展开的副本）同样按下载阶段同一套展开逻辑清理。流式输出（`-`）、共享文件系统直写、以及网络 URL 输出没有本地下载路径，不受此清理影响。

> **兼容性说明（破坏性变更）**：本版本的任务预算语义与线上格式均有变更——job 的 `timeout` 字段由 RFC3339 绝对截止时间改为整数纳秒的执行预算。server、worker、CLI 三个二进制**必须同步升级**，不支持滚动混合部署：旧版 worker/CLI 读取新版 server 下发的整数字段（或新版 server 读取旧版 CLI 上报的 RFC3339 字符串）会在 JSON 解码处直接失败。

**轮询超时（`RFFMPEG_POLL_TIMEOUT` / 配置文件 `poll_timeout`）**：该值（Go duration 格式）限制 CLI 对「等待 Worker」阶段（作业 `pending`、尚未被任何 Worker 认领）的最长轮询时长，默认 `10m`。当集群 Worker **在线但全部忙碌**时，服务端的无 Worker 判定（NO_WORKER_AVAILABLE）不会触发（饿死扫描的活 Worker 守卫会短路），且未配置任务预算时，旧版 CLI 会无限轮询挂起；现在达到该上限后 CLI 会显式取消作业并以退出码 `1` 报错（stderr 提示「still waiting for a worker」）。该上限只约束 pending 阶段——作业一旦被认领（`queued`/`running`），改由 Worker 自身超时（及任务预算，若配置）约束，不受该轮询上限影响。三个配置通道（命令行 `--poll-timeout` / 环境变量 `RFFMPEG_POLL_TIMEOUT` / 配置文件 `"poll_timeout"`）优先级：命令行 > 环境变量 > 配置文件 > 默认值；三者均支持 `0` 表示**不设上限**（显式关闭轮询超时，长队列场景按需启用，需自行承担无限挂起风险）。

**连接中断与重试**：任务提交成功后，若传输中 Server 或 Worker 断连，CLI 会在 WebSocket 与 HTTP 轮询两条路径上重试。**Server 断连检测预算**（`RFFMPEG_SERVER_LOSS_TIMEOUT` / 配置文件 `"server_loss_timeout"`，默认 `30s`）约束「已提交任务等待期间」**连续失去联系**的最长时间：只有「服务器完全没有响应」的失败（拨号失败、连接被拒、握手无响应）才计入该预算——任何 HTTP 响应（含 4xx/5xx）都说明服务器可达，会重置该预算，这类失败仍由重试预算（`RFFMPEG_MAX_RETRIES`）约束。预算耗尽即快速失败，以独立退出码 `2` 结束，并在 stderr 提示作业已提交、可通过 `GET /api/v1/jobs/{id}` 查询最终状态——此时**作业仍在服务端运行**，不是永久卡死，也不同于提交阶段失败（退出码 `1`，作业未创建）。取回该作业的输出无需手工查询 API：`rffmpeg --resume <job-id>` 会重新附着并在任务完成后下载输出（见「任务重连（`--resume`）」）。默认 30s 覆盖完整的前段重连退避爬坡（尝试点 0s→1s→3s→7s→15s），Server 在预算内恢复即自动重连、继续等待，常规重启（含容器编排下重启慢于数秒的场景）不会中断等待——默认值短于重启间隔时，CLI 会对一次正常运行中的重启误报退出码 `2`。取舍是 Server 真死时放弃得更晚（30s，而非数秒），且该等待有界、仍远低于重试次数上限的约 5 分钟；重启更慢的 Server 可调大该值，设为 `0` 则关闭该预算，退回由重试次数上限（`--max-retries` / `RFFMPEG_MAX_RETRIES` / `"max_retries"`，默认 14 次、约 5 分钟）决定何时放弃。两个上限都支持 `0` 且不会被静默回落为默认值：`--max-retries 0` 表示**不重试、首次失败即退出**。

**限流（429）与重试开关（`RFFMPEG_RETRY`）**：Server 对每个 client 限制并发活跃作业数（`--max-concurrent-jobs-per-client`，默认 10），超出时提交接口立即返回 HTTP 429（`rate_limit_exceeded`），作业**不会被创建、也不会排队**。并发提交突发时，作业写入还可能因数据库写冲突（SQLITE_BUSY）未落库，此时提交接口返回 HTTP 429（`submit_conflict`，同样不创建作业、同样可被重试开关退避重投；该响应不带 `retry_in`，CLI 以默认 1s 起步）。默认情况下 CLI 收到 429 直接以退出码 `1` 失败。开启 `RFFMPEG_RETRY` 后，CLI 会对 429 响应自动退避重投：以服务端返回的 `retry_in`（当前 5s）为初始间隔、逐次翻倍（上限 60s），最多重投 5 次；预算耗尽仍 429 时以退出码 `1` 结束并打印限流详情。429 之外的错误（网络、认证、参数）不受 `--retry` 影响、立即失败。若不使用 `--retry`，调用方需自行处理 429 重试。`submit_conflict` 依赖真实的写锁竞争：默认 5s busy timeout 下并发提交多数会排队成功，该路径难以稳定复现。需要确定性验证它（如 E2E）时用 `--busy-timeout-ms <ms>`（环境变量 `BUSY_TIMEOUT_MS`，配置文件 `"busy_timeout_ms"`）缩短写锁等待窗口——设为 `0` 表示完全不等待，任何写锁竞争立即以 429 `submit_conflict` 失败，而非排队 5s 后成功。该上限只控制**准入**：通过限流不代表作业立刻并行执行，它与 Worker 的 `max_concurrent` 是两级独立上限，分工与叠加效果见「并发上限的两级语义」。

**提交失败的错误包装**：提交类端点（`POST /api/v1/jobs`、`POST /api/v1/probe`）的服务端拒绝统一打印为单行 `<操作> failed [<分类码>]: <消息>`，分类码取自响应体的 `code` 字段、与消息同一行：job 提交为 `Error submitting job: job submission failed [worker_unavailable]: No workers available. …`、`… [rate_limit_exceeded]: rate limit exceeded: 10/10 concurrent jobs`、`… [submit_conflict]: concurrent submission conflict`；probe 提交为 `Error probing file: probe failed [worker_unavailable]: No workers available. …`。服务端未给出分类码（响应体不可解码、或只有一条无 `code` 的消息）时退回 `<操作> failed with status <HTTP 状态码>` 或 `<操作> failed: <消息>`，不会输出空的 `[]`。

**任务重连（`RFFMPEG_JOB_ID`）**：环境变量给出作业标识时，CLI 重新附着到此前某个 CLI 进程已提交的任务并取回其输出，无需重新上传输入、重新提交或手工 `curl`。典型场景是 Server 中途重启：原 CLI 在等待期间以退出码 `2` 放弃（`gave up waiting for job …`），任务随后被新 Worker 接管并完成，此时用 `RFFMPEG_JOB_ID=<job-id> rffmpeg` 即可拿到输出文件。该标识只由环境变量给出，配置文件层不承载它。行为约定：

- **只读附着，不取消任务**：重连不会取消服务端任务。本次等待若再次达到上限（任务预算 / 轮询上限，语义与提交路径一致），CLI 以退出码 `2` 结束并提示任务仍在服务端运行、可再次附着，任务侧的工作不会被这次放弃毁掉（提交路径的客户端放弃才会取消任务）。
- **已完成立即取回，未完成先等待**：任务已处于终态时直接进入下载阶段，不再等待；仍处于 `pending`/`queued`/`running` 时先等待（含 WebSocket 实时日志），到达终态后再下载。失败/超时/取消的任务按提交路径同一套格式报告（`Job failed:` / `Job timed out:` 等，退出码 `1`），不下载任何文件。
- **输出路径**：默认写入任务记录的 `output_filename`——上传/下载模式下是提交时送出的文件名（basename，落在当前目录），共享文件系统模式下是该绝对路径；命令行给出的可选 `output-path` 覆盖它。目标为本地路径时 CLI 会解析为绝对路径，`Downloading output to …` / `Output saved: …` 与覆盖拒绝提示都打印该绝对路径，默认落盘位置无需猜测。下载遵循与提交路径相同的 `-y` / `-n` 覆盖语义（默认拒绝覆盖已存在文件），且该判定发生在等待之前，不会等完再报错。
- **无可下载产物的情况**：流式输出（`-`）任务的字节流已随原进程的 stdout 输出，无法重放，CLI 报错退出（退出码 `1`）；共享文件系统直通任务与网络 URL 输出任务的产物不在服务端（Worker 跳过输出上传），CLI 提示产物所在路径并以退出码 `0` 结束；已完成但服务端没有输出文件记录的任务报错退出（退出码 `1`），不会以「成功」掩盖空结果。
- **不重跑 ffmpeg**：重连只接受一个可选输出路径与 `-y` / `-n`，其余 ffmpeg 参数（如 `-i`）一律报错，避免让人误以为任务被重新执行；也不能与 `probe` 子命令或 `-encoders` 等信息查询标志组合。stdout 语义的目标（`-`、`pipe:` 与 `pipe:1`，与提交路径同一个判定函数）同样被拒绝——重连无法重放字节流，也不应落成一个名为 `pipe:1` 的文件。输出路径位置上的裸 `probe` token（如 `RFFMPEG_JOB_ID=<id> rffmpeg -y probe`）同样报错并提示它是子命令，不会被当成名为 `probe` 的文件下载；确需该文件名时写 `./probe`。

流式输出到 stdout（`-f <fmt> -`、`-`、`pipe:` 或 `pipe:1`——后两者是 ffmpeg 的 stdout 管道别名，CLI 会将其归一化为 `-`；`pipe:0` / `pipe:2` 分别指向 stdin / stderr，不归一）仅支持可流式写入的容器（如 `mpegts`、`matroska`、`flv`；`mp4`/`mov` 由 Worker 自动分片支持，但用户显式指定非碎片化 `-movflags`（如 `+faststart`）时 Worker 不覆盖，管道输出仍会失败；`-f mp4 -`（不加 `-movflags`）可正常流式）。`avif`、`f4v`、`ipod`、`psp`、`3gp`/`3g2`/`tg2` 及纯音频 `m4a` 等需可寻址文件的 muxer，以及未指定 `-f` 的裸 `-`，CLI 会在提交前报错并提示改用 server 可写输出路径（如 `output.mp4`）。

## 配置说明

### 并发上限的两级语义（rate-limit 与 max_concurrent）

**「提交 N 个并发作业」不等于「N 路并行执行」**：并发提交只把作业送进服务端队列，实际并行路数由两道**互相独立**的上限共同决定。

| 层级 | 开关 | 默认值 | 作用对象 | 超出上限时 |
|------|------|--------|----------|------------|
| Server 准入（rate-limit） | `--max-concurrent-jobs-per-client`（环境变量 `MAX_CONCURRENT_JOBS_PER_CLIENT`） | 10 | 每个 client | 提交接口立即返回 HTTP 429 `rate_limit_exceeded`，作业**不创建、不排队** |
| Worker 执行（`max_concurrent`） | Worker 配置 `max_concurrent`（环境变量 `RFFMPEG_MAX_CONCURRENT`） | 1 | 每个 Worker 节点 | 作业留在服务端队列保持 `pending`，等该 Worker 空出槽位后按序执行 |

- **rate-limit 是准入闸门**：准入计数按 client 维护，只统计该 client 当前**活跃**（非终态，即 `pending`/`queued`/`running`）的作业数；设计上 `POST /api/v1/jobs` 与 `POST /api/v1/probe` 走同一套计数——probe 处理期间同样占用一个名额。正常情况下，被准入但仍在排队的作业照常占用名额，直到作业进入终态（`completed`/`failed`/`cancelled`/`timeout`）才释放——因此在 `max_concurrent=1` 的 Worker 上提交 10 个作业，会先填满准入名额、再一路串行执行，第 11 个提交收到 429，即使此刻只有一个作业在跑。以上是**准入语义描述**；计数按「准入即占用、失败即原样退回」维护——一个请求最多占用一个名额，失败路径只释放这条请求自己占用的那一个：probe 返回 400（如畸形 JSON）不会连带释放该 client 其它活跃作业的名额，因此客户端无法借失败请求提交超过 `--max-concurrent-jobs-per-client` 的作业。
- **`max_concurrent` 是执行槽位**：只决定单个 Worker 同时跑几个 ffmpeg。被容量挡下的作业不会被超配执行，也不会提升调度优先级；它由拥有该字段的 Worker 自行声明，Server 的 `MAX_JOBS_PER_WORKER`（配置文件 `max_jobs_per_worker`，默认 1）只是 Worker 未上报（≤ 0）时的回退值。
- **集群实际并行路数 ≤ Σ（各在线 Worker 的 `max_concurrent`）**，且每条并发作业都先受自己 client 的准入名额约束。全集群只有一台 `max_concurrent=1` 的 Worker 时，同一时刻最多执行 1 个作业——这就是「队列里排了一堆作业、却只有一个在跑」的原因，并发提交只让队列变长。
- 并发提交来自**同时运行的多个 CLI 进程**（单次 CLI 调用提交并等待一个作业）。要提高并行度必须**同时**放宽两级：Server 侧调大 `--max-concurrent-jobs-per-client`（或用 `RATE_LIMIT_ENABLED=false` / 配置文件 `rate_limit_enabled: false` 关闭准入限流），Worker 侧按节点 CPU/GPU 承载能力调大 `max_concurrent`。只放宽一级不会增加实际并行路数：只放宽 rate-limit 时多出的作业在队列里排队，只放宽 `max_concurrent` 时提交仍在第 N+1 个被 429 挡下。

### Server 配置

Server 支持通过配置文件、环境变量和命令行参数三种方式配置，优先级：命令行 > 环境变量 > 配置文件。

#### 配置文件 (JSON)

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

#### 环境变量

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
| `RFFMPEG_THROUGHPUT_SCALE` | 慢节点驱逐故障注入：指定 worker 的心跳按倍率上报吞吐（`<worker>=<factor>[@<window>]`，逗号分隔，详见「慢节点驱逐单机复现」）；空值关闭注入，非法值启动即失败 | - |
| `ALLOWED_ORIGINS` | WebSocket 允许的源（逗号分隔） | - |
| `TLS_ENABLED` | 启用 TLS | `false` |
| `TLS_CERT_FILE` | TLS 证书文件路径 | - |
| `TLS_KEY_FILE` | TLS 私钥文件路径 | - |
| `TLS_CLIENT_CA_FILE` | 客户端 CA 证书路径 (mTLS) | - |
| `RFFMPEG_SERVER_TOKEN` | API 认证令牌 (PSK) | `""` (拒绝全部请求) |

#### 命令行参数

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

#### 认证（重要）

认证采用 **fail closed** 策略：

- **未设置 `--auth-token` / `RFFMPEG_SERVER_TOKEN` 时，Server 拒绝全部 API 请求**（返回 401），包括 worker 注册（`/api/v1/workers/register`）和心跳（`/api/v1/workers/heartbeat`），仅日志输出 `WARNING: No auth token configured. All API requests will be rejected (401). Set --auth-token to enable access.`。
- 因此部署时**必须同时配置 server 与 worker 凭证**：Server 设置 `--auth-token <token>`，Worker 通过配置文件 `"token": "<token>"`、环境变量 `RFFMPEG_TOKEN` 或命令行 `--token <token>` 提供相同令牌；CLI 同样需要设置 `RFFMPEG_TOKEN`。
- **Worker 注册与心跳必须认证**：`/api/v1/workers/register` 与 `/api/v1/workers/heartbeat` 不再豁免鉴权，未携带正确 token 的请求返回 401。这防止未认证攻击者注入"幽灵 worker"并持续心跳保活、诱导调度器把任务派给其控制的节点。
- 例外路径：仅 `/health` 与 `/api/v1/health` 健康检查在不携带凭据时免认证（tokenless 部署同样可探活），便于负载均衡探活；一旦请求携带凭据，仍按 Bearer 校验，无效即 401。

### Worker 配置

Worker 的配置以 **JSON 配置文件 + 环境变量为主**，命令行仅提供少数覆盖项。优先级：命令行 flag > 环境变量 > 配置文件 > 默认值；追加 `-strict-config` 后环境变量整段被跳过，优先级变为命令行 flag > 配置文件 > 默认值（见下方「严格配置模式」）。其中 `max_concurrent` 声明该 Worker 的**并行执行槽位**，与 Server 按 client 计数的准入限流（rate-limit）是两级独立上限，详见「并发上限的两级语义」。

#### 命令行参数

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

#### 配置文件 (JSON)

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

```json
{"family":"rtp","target":"192.0.2.10:5004","result":"sent"}
{"family":"rtcp","target":"192.0.2.10:5005","result":"failed"}
```

`target` 是实际目的 `地址:端口`，`family` 取 `rtp` / `rtcp`，`result` 取 `sent` / `failed`（本机发送失败）。worker 把这些记录写成 `derived` / `origin=server` 的数据报流，并据 `sent` / `failed` 判定可换址与已发送后不重投（C-134、C-137、C-138、C-139）。支持的构建若成功完成推流却没有写任何媒体记录，作业以 `FFMPEG_ERROR` 失败，而不是返回不完整清单。

**`RFFMPEG_SERVER_URL` 优先于配置文件 `server_url`**：完整覆盖顺序为 `-server-url` > `RFFMPEG_SERVER_URL` > 配置文件 `server_url` > 默认 `http://localhost:8080`；环境变量为空串时等同未设置，不参与覆盖。因此从 shell、CI 或 systemd 继承到 `RFFMPEG_SERVER_URL` 时，本文件里的 `server_url` 会被静默压掉：同机多实例（各自独立端口 + 独立配置文件）会全部连向该变量指向的 Server，表现为注册/心跳/上传 401（`unauthorized: Invalid token`）或连接被拒，或目标 Server 上任务一直 pending、CLI 收到 503 `worker_unavailable`。启动日志打印的是合并后的生效 URL——注册成功时为 `Worker <id> started, polling <url>`，失败时 `Failed to register worker: ... Post "<url>/api/v1/workers/register"` 也带该 URL，可据此确认实例实际连向哪个 Server。

**环境变量覆盖不再静默**：环境变量在合并步骤中实际改写了配置文件取值时，Worker 启动（命令行 flag 应用完毕）后会在 stderr 打印一行 `Warning: RFFMPEG_SERVER_URL, RFFMPEG_TOKEN override config file <path>; pass -strict-config to keep the config file authoritative`，列出在合并步骤中被实际应用的变量名：与配置文件取值相同的变量不列（合并后取值不变），实际写入了取值的同名命令行 flag（`-server-url`/`-token`/`-input-auth-header`/`-cache-*`）所对应的变量也不列——命令行 flag 仍优先级最高（见上方覆盖顺序），此时列它会把决定权归错来源。注意连接类 flag 只在**非空**时才写入配置（`-server-url=` / `-token=` / `-input-auth-header=` 传空值与不传等价），因此 `-server-url "$OVERRIDE"` 变量为空时仍由环境变量决定、提示照常打印。默认优先级（env > 配置文件）保持不变，该行只是让覆盖关系可见。

**严格配置模式（`-strict-config`）**：给显式传入的 `-config` 配置文件加 `-strict-config` 后，配置文件成为唯一来源——**所有** `RFFMPEG_*` 覆盖一律忽略（不止 `RFFMPEG_SERVER_URL`/`RFFMPEG_TOKEN`），优先级变为命令行 flag（`-server-url`、`-token`、`-cache-*` 等）> 配置文件 > 默认值。`RFFMPEG_CONFIG` 仅用于选择文件路径，不属于覆盖项，仍然生效。该模式下：

- 启动时 stderr 固定打印 `Strict config mode: config file <path> is authoritative; RFFMPEG_* overrides ignored`，括号内追加被忽略、且本会改写取值的变量名（同值变量与被同名 flag 取代的变量不列），例如 `(... RFFMPEG_SERVER_URL, RFFMPEG_TOKEN)`。
- 未提供配置文件（`-config` 与 `RFFMPEG_CONFIG` 都为空）时直接以非零退出码终止并报 `-strict-config requires a config file: pass -config or set RFFMPEG_CONFIG`。
- 配置文件读取或解析失败同样终止（`Worker configuration error: -strict-config: failed to read config file: ...`），不再退回「默认值 + 环境变量」——否则严格模式仍会静默连到环境变量指定的 Server。

同机多实例、CI/验收测试等「配置文件即真源」的场景建议一律加 `-strict-config`；其余场景可保持默认优先级，覆盖关系靠上面的 Warning 行观察。

#### 环境变量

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

### CLI 配置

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

#### 配置文件示例

```json
{
  "server_url": "http://localhost:8080", // /api/v1 suffix is optional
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

#### 环境变量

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

#### 原选项迁移对照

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

#### 认证

- Server 未配置 token 时**拒绝一切请求**（401），并在启动日志打印 WARNING；因此 CLI 必须设置与 Server `--auth-token` 一致的令牌，只经配置面给出：环境变量 `RFFMPEG_TOKEN`，或配置文件 `"token": "<token>"`（命令行不承载 rffmpeg 自有配置）。
- 未设置凭证时，CLI 会在首个业务请求收到 401 错误并直接退出，**不会回退到本地 ffmpeg**。

### 共享文件系统直通模式

当 CLI 和 Worker 位于同一台机器或共享文件系统（NFS、NAS、Kubernetes 共享 PV）上时，可以通过 `RFFMPEG_SHARED_FS` 环境变量启用「共享文件系统直通」模式，跳过不必要的文件上传/下载步骤，Worker 直接使用本地路径读写文件。

#### 环境变量

| 变量名 | 说明 | 默认值 |
|--------|------|--------|
| `RFFMPEG_SHARED_FS` | 启用共享文件系统直通模式 | 未设置（禁用） |
| `RFFMPEG_SHARED_FS_ROOTS` | 共享文件系统的空间声明（逗号分隔的根路径）；Server 端同名 flag `--shared-fs-roots` | 空（无任何合法路径） |

##### `RFFMPEG_SHARED_FS`

- **取值**：`1`、`true`、`yes`（不区分大小写）视为启用；`0`、`false`、`no` 或未设置视为禁用。
- **作用范围**：需同时在 CLI 端和 Worker 端设置。CLI 端控制是否跳过上传和结果下载，Worker 端控制是否跳过输入下载和输出上传。
- **优先级**：环境变量 > 默认行为。如果环境变量已设置，配置文件中的相关字段会被忽略。

##### `RFFMPEG_SHARED_FS_ROOTS`（Server 与 Worker 端）

声明共享文件系统的空间：逗号分隔的根路径列表。Server 通过 `--shared-fs-roots`（或同名环境变量）接收同一份声明，Worker 通过环境变量接收。两侧必须声明相同的值。

- **成员判定**：候选路径解析符号链接后位于任一已声明的根之下才算合法；只比较路径前缀字符串不算。
- **未声明即无合法路径**：空声明下没有任何合法路径，直通请求一律 400 `invalid_request`，不会退化成「任意绝对路径」。
- **归类唯一依据**：输入标识按整串归类为上传标识 / http(s) 远程 URL / 根内绝对路径三者之一，含 URL 样式子串但不成形、或同时像两种形态的标识一律 400 `invalid_request`。归类实现提交侧与执行侧共用一份（`pkg/pathutil`）。

示例：
```bash
# 允许访问 /data/media 和 /mnt/nfs 下的所有文件
export RFFMPEG_SHARED_FS_ROOTS="/data/media,/mnt/nfs"
./bin/rffmpeg-server --shared-fs-roots "/data/media,/mnt/nfs"
```

#### 行为变化对比

| 环节 | 标准模式 | 直通模式 (`RFFMPEG_SHARED_FS=1`) |
|------|---------|----------------------------------|
| CLI 输入处理 | 上传 `-i /path/to/input.mp4` 到 Server | 跳过上传，在 job 请求中传递原始路径 (`direct_path`) |
| Server 调度 | 存储文件、分发下载链接给 Worker | 透传原始路径给 Worker |
| Worker 输入 | 从 Server 下载到临时目录 | 直接使用路径调用 `ffmpeg -i /path/to/input.mp4` |
| Worker 输出 | 上传输出文件到 Server | 直接将输出写入指定路径 |
| CLI 结果获取 | 从 Server 下载输出文件 | 直接读取本地输出路径（文件已在本地） |

#### 使用场景

##### 场景 1：同一台机器

CLI 和 Worker 在同一台机器上运行，文件存储在本地磁盘。

```bash
# 在 CLI 端和 Worker 端均设置环境变量
export RFFMPEG_SHARED_FS=1

# 启动 Worker（同一台机器）
export RFFMPEG_WORKER_NAME=local-worker
./bin/rffmpeg-worker --server-url http://localhost:8080

# CLI 提交任务，输入/输出均为本地路径
./bin/rffmpeg -i /data/videos/input.mp4 -c:v libx264 /data/videos/output.mp4
```

此模式下，CLI 不进行文件上传，Worker 直接读取 `/data/videos/input.mp4` 进行处理，输出直接写入 `/data/videos/output.mp4`，CLI 完成后直接读取本地输出文件。

##### 场景 2：NFS 共享挂载

CLI 在机器 A，Worker 在机器 B，两者通过 NFS 共享 `/mnt/media` 目录。

```bash
# 两台机器均挂载 NFS：
#   mount -t nfs nfs-server:/exports/media /mnt/media

# 机器 A (CLI 端)
export RFFMPEG_SHARED_FS=1
RFFMPEG_SERVER_URL=http://worker-host:8080 ./bin/rffmpeg \
  -i /mnt/media/videos/input.mp4 \
  -c:v libx264 \
  /mnt/media/output.mp4

# 机器 B (Worker 端)
export RFFMPEG_SHARED_FS=1
export RFFMPEG_SHARED_FS_ROOTS="/mnt/media"
export RFFMPEG_WORKER_NAME=nfs-worker
./bin/rffmpeg-worker --server-url http://localhost:8080
```

##### 场景 3：Kubernetes 共享 PV

多个 Pod 共享同一个 PersistentVolume（例如 ReadWriteMany PV）。

```yaml
# Worker Deployment
apiVersion: apps/v1
kind: Deployment
spec:
  template:
    spec:
      containers:
      - name: worker
        image: rffmpeg-worker:latest
        env:
        - name: RFFMPEG_SHARED_FS
          value: "1"
        - name: RFFMPEG_SHARED_FS_ROOTS
          value: "/shared/media"
        volumeMounts:
        - name: media
          mountPath: /shared/media
      volumes:
      - name: media
        persistentVolumeClaim:
          claimName: media-pvc
```

#### 安全性

Worker 在直通模式下会对传入路径进行验证：
- 要求 `direct_path` 与输出路径为绝对路径
- 拒绝包含 `..` 路径遍历的请求
- 解析符号链接后仅允许真实路径落在 `RFFMPEG_SHARED_FS_ROOTS` 声明的根之下；未声明根时没有任何合法路径
- Worker 执行前通过 `stat` 检查输入文件是否存在，不存在则返回明确错误

##### 运行时验证

Worker 在启动 ffmpeg 前会执行以下检查：
1. 要求 `direct_path` 与输出路径为绝对路径
2. 验证路径没有 `..` 遍历
3. 解析符号链接后验证真实路径位于声明的根之下
4. `stat` 检查输入文件是否可读
5. 输出路径解析父目录符号链接后校验仍在声明的根之内

任一检查失败，Worker 返回明确错误信息（包含失败原因），不会静默失败。

##### 信任模式说明

`RFFMPEG_SHARED_FS=1` 本质上是信任模式——用户需确保 CLI 和 Worker 之间的路径一致且可达，并且提交任务的一方（CLI）可信。建议：
- 仅对受信任的网络环境启用（如内网、Kubernetes 集群内部）
- 在生产环境中始终配置 `RFFMPEG_SHARED_FS_ROOTS`，将直通输入路径（`direct_path` / `DirectPaths`）与输出目标（`OutputFilename`）限制在声明的根之内

作业参数不受信任：`Args` 里的输入只能来自输入清单的占位替换（`<INPUT_FILE>`），引入清单之外的输入项、合成输入（如 `-f lavfi`）、滤镜文件源（`movie=` / `subtitles=` 等）或在工作区之外写入的参数（`-progress`、`-passlogfile`、`-filter_script` 等）都会被拒绝——提交侧可判的返回 400 `invalid_request`，仅执行侧可判的在启动 ffmpeg 之前判为 `INFRA`。不在豁免范围内的本机路径，解析后只能落在该作业的工作区内；直通目标是该作业在工作区之外唯一允许写入的路径。

#### 错误处理

当 Worker 无法访问指定路径时，会返回包含以下字段的错误信息：

```json
{
  "error": "PATH_INACCESSIBLE",
  "detail": "Input file not accessible: /data/input.mp4 (stat: no such file or directory)",
  "retryable": false
}
```

此时任务标记为失败，CLI 端会收到错误提示。如需回退到上传模式，请取消设置 `RFFMPEG_SHARED_FS` 环境变量后重新提交任务。

#### 限制说明

- **路径一致性要求**：CLI 端传入的路径必须是 Worker 端可以访问的绝对路径。不支持相对路径自动转换。
- **跨平台兼容性**：路径分隔符使用操作系统原生格式（Linux/macOS 使用 `/`）。Windows 路径支持取决于 Worker 运行环境。
- **不支持混合模式**：同一任务中不能部分文件使用直通路径、部分使用上传。设置 `RFFMPEG_SHARED_FS=1` 后，所有 `-i` 输入和输出文件均走直通路径。
- **安全性**：不声明 `RFFMPEG_SHARED_FS_ROOTS` 时没有任何合法直通路径，直通模式不可用；不要靠省略声明来放行任意路径。

## API 文档

Server 提供 RESTful API，基础路径为 `/api/v1`。

### 文件上传

#### 简单上传
```
POST /api/v1/upload
Content-Type: multipart/form-data

Response:
{
  "file_id": "<sha256>",
  "message": "File uploaded successfully"
}
```

#### 分块上传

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

### 任务管理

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

### 缓存命中可观察性

当任务结果命中 Worker 本地缓存时（TSI-2519）：

- CLI 会在 stderr 收到 `[rffmpeg] Cache hit: <key>`（`<key>` 为完整的 64 位十六进制缓存键）；该通知属于 `[rffmpeg]` 可观察性通道，即使 `--quiet`（静默模式）也照常打印——`--quiet` 只抑制 banner/进度/统计噪声与 ffmpeg 自身 stderr，不抑制 `[rffmpeg]` 通知行。
- 任务的 `GET /api/v1/jobs/{jobId}` 响应中 `cached` 字段为 `true`，底层 SQLite `jobs` 表新增 `cached` 列（`INTEGER DEFAULT 0`，`1` 表示命中缓存），可直接查询：`SELECT id FROM jobs WHERE cached = 1;`

### 缓存按内容寻址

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

### 任务状态

| 状态 | 说明 |
|------|------|
| `pending` | 等待调度 |
| `queued` | 已分配给 Worker，等待执行 |
| `running` | 正在执行 |
| `completed` | 执行成功 |
| `failed` | 执行失败 |
| `cancelled` | 已取消 |

### 错误响应

当提交任务时，如果服务端检测到没有可用的 Worker，会立即返回 503 Service Unavailable 错误，而不是让任务进入等待队列：

```
HTTP/1.1 503 Service Unavailable
Content-Type: application/json

{
  "code": "worker_unavailable",
  "message": "No workers available. Please ensure at least one worker is registered and online."
}
```

如果请求的编码器没有任何 Worker 支持（含同 codec family 的兼容编码器），服务端会落库该任务并标记 `failure_type=ENCODER_UNAVAILABLE`，返回 200 与 `job_id`；CLI 随后通过状态轮询观察到 `failed`（与 `INPUT_UNREACHABLE` / `NO_WORKER_AVAILABLE` 对称，TSI-2846）：

```json
HTTP/1.1 200 OK
Content-Type: application/json

{
  "job_id": "<uuid>",
  "message": "No worker available with encoder: h264_nvenc (or compatible encoders)"
}
```

查询该任务时 `status=failed`、`failure_type=ENCODER_UNAVAILABLE`、`error` 含编码器名。

集群内完全没有任何 Worker、或 Worker 持有该编码器但心跳已过期时，仍走上面的 503 `worker_unavailable` 快速失败（不落库，TSI-2419）。

### 失败类别（failure_type）

任务失败或超时后，`failure_type` 字段给出机器可读的失败类别，取值见 `api/openapi.yaml`（`INPUT_UNREACHABLE`、`ENCODER_UNSUPPORTED`、`ENCODER_UNAVAILABLE`、`DISK_FULL`、`TIMEOUT`、`WORKER_CRASH`、`FFMPEG_ERROR`、`NO_WORKER_AVAILABLE`、`INFRA`）。其中 `INFRA` 与 `ENCODER_UNSUPPORTED` 两个类别**无法通过 CLI 端到端触发**，由单元测试与 worker 端到端测试覆盖（`pkg/worker/failure_classify_test.go`、`pkg/worker/failure_matrix_e2e_test.go`）；全量回归验收不应将二者的「CLI 不可达」判定为缺陷。

- **`INFRA`**：worker 侧 ffmpeg 执行之外的基建故障，由 `reportInfraFailure` 直接写入 `INFRA` 桶。`pkg/worker/worker.go` 中共十余处写点，覆盖作业目录创建/清理、server 通信（`running` 状态更新、stdout 流式回传）、输出上传、探测通道（ffprobe 失败、结果编组/写回/上传）等；上传输入文件（server file ID）经 worker↔server 通道取回失败也经 `reportInputDownloadFailure` 归入 `INFRA`（远程 URL 输入取回失败则归 `INPUT_UNREACHABLE`）；但两者在写盘时遇到 `ENOSPC`/`No space left on device` 都优先归 `DISK_FULL`——这是 worker 本地磁盘满，不是通道或输入故障。这些故障由运行期环境条件驱动（worker temp 目录、worker↔server 通道、磁盘、探测通道），与用户提交的 ffmpeg 参数无关，因此无法由一次正常的 CLI 提交确定性地触发，端到端回归中不可达，仅能通过故障注入（如作业级 temp 目录覆写）稳定复现。

- **`ENCODER_UNSUPPORTED`**：需要 ffmpeg 输出 `Unknown encoder` / `No such encoder` 等才能命中 `isEncoderUnsupported` 的 13 个 pattern。但完全未知的编码器（拼写错误 / 不存在）在提交时即被服务端落库为 `ENCODER_UNAVAILABLE`（见上文「错误响应」），作业不会到达 worker、更不会执行 ffmpeg；`h264_v4l2m2m` 这类「已列出但设备缺失」的编码器会走 worker 多阶段重试 + 软编兜底，ffmpeg 实测 stderr 为 `Could not find a valid device` / `can't configure encoder`，不匹配上述任何 pattern，落入兜底分支归类为 `FFMPEG_ERROR`（实际归类随 FFmpeg 版本与 stderr 输出而异）。worker 侧的 `Unknown encoder` stderr 分类由 mock ffmpeg fixture 端到端覆盖（`pkg/worker/failure_matrix_e2e_test.go`）。

### 输出下载

```
GET /api/v1/output/{fileId}
```

### 网络输出（协议地址目标）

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

### Worker 接口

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

#### 多 Worker 同名部署（清理路径与新鲜窗口语义）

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

### 迁移与淘汰审计事件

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

### 慢节点驱逐单机复现

慢节点驱逐（EWMA 吞吐低于集群中位数 / `SlowNodeThreshold=3.0`，即低于中位数 1/3）纯由吞吐驱动，不需要
GPU——两个软件编码（libx264）worker 即可单机复现。驱逐判定不依赖心跳超时，无需调
`--worker-heartbeat-timeout`；两个 worker 各自完成 ≥ `MinJobsForEviction=5` 个作业后，健康监控在下一个
巡检周期（`--worker-health-check-interval`）做出判定。

空闲 worker（无运行中作业，且连续两次及以上心跳上报 0 吞吐；从未产出过非零样本的 worker 同属此类）不进入
中位数样本池：它的 EWMA 只是衰减尾而非当前吞吐样本——负载整体转空闲时健康 worker 因此不会被误判驱逐。
样本池成员资格与判定豁免是两件事：无运行中作业且本次心跳上报 0 吞吐的 worker 一律不参与驱逐判定。单次 0
样本因此仍留在样本池内：吞吐上报的是「自上次心跳以来完成的作业数」，作业成批完成、随后等待拉取间隔的
worker 会在相邻心跳上交替上报非零与 0，按单次样本剔除会让样本池随采样相位塌缩到只剩一个成员，中位数随之
归零、判定静默失效。

**前置**：编译三个二进制，并生成一个极小的测试输入（1s 即可，让快 worker 的吞吐尽量高）：

```bash
go build -o bin/rffmpeg-server ./cmd/server
go build -o bin/rffmpeg-worker ./cmd/worker
go build -o bin/rffmpeg ./cmd/cli
ffmpeg -y -f lavfi -i testsrc=duration=1:size=320x240:rate=25 -c:v libx264 -pix_fmt yuv420p test.mp4
```

#### A. 吞吐注入开关（确定性，推荐）

`RFFMPEG_THROUGHPUT_SCALE` 让指定 worker 的心跳按倍率上报吞吐：无需真的拖慢它，也不必等 EWMA 收敛。
语法 `<worker>=<factor>[@<window>]`，逗号分隔多条；`<worker>` 为 worker ID 或注册名。

```bash
# 让名为 slow 的 worker 按真实吞吐的 5% 上报；窗口 60s 后恢复真实吞吐
RFFMPEG_THROUGHPUT_SCALE="slow=0.05@60s" \
  ./bin/rffmpeg-server --auth-token dev --worker-health-check-interval 5s
```

- `factor`：上报吞吐的乘数（`0.05` = 按真实值的 5% 上报）。两 worker 集群下 `factor < 0.2` 必定越过
  3× 阈值（中位数 ≈ 两者均值，慢者需低于其 1/3），且与主机编码速度无关。
- `window`：可选，从该 worker **首次上报非零吞吐**（即开始干活）起计时，到期后恢复真实吞吐——这是触发
  **恢复**路径（`RecoveryThreshold=1.5`）的开关；不写则整个 server 生命周期内一直生效。
- 注入只作用于**服务端记录的吞吐**（`health.jobs_per_sec` 与 `ewma_jobs_per_sec` 都被缩放），worker
  进程、编码速度、其自身日志均不受影响；空闲 worker 上报 0，缩放后仍是 0。
- 值非法（因子/窗口格式错误、同一 worker 重复列出）时 server 启动即失败，不会静默忽略。

**1. 启动两个 worker**（禁用缓存避免缓存命中绕过编码；缩短心跳周期加快 EWMA 采样）：

```bash
RFFMPEG_CACHE_ENABLED=false RFFMPEG_HEARTBEAT_INTERVAL=2s RFFMPEG_WORKER_NAME=fast \
  ./bin/rffmpeg-worker --server-url http://localhost:8080 --token dev

RFFMPEG_CACHE_ENABLED=false RFFMPEG_HEARTBEAT_INTERVAL=2s RFFMPEG_WORKER_NAME=slow \
  ./bin/rffmpeg-worker --server-url http://localhost:8080 --token dev
```

**2. 持续提交小作业**：两个 worker 都要保持忙碌——空闲 worker 上报 0 吞吐、EWMA 随之衰减，判定用的中位数
样本池会因此少一个样本。窗口计时从慢 worker 首次上报非零吞吐开始，因此提交作业的时刻即窗口起点：

```bash
export RFFMPEG_TOKEN=dev
seq 1 200 | xargs -P 4 -I{} env RFFMPEG_SERVER_URL=http://localhost:8080 ./bin/rffmpeg -y -i test.mp4 -c:v libx264 out-{}.mp4
```

**3. 观察驱逐与恢复**：

```bash
# 注入开关的日志锚点：生效（首次非零样本）与到期
grep -E 'Throughput scale injection' data/rffmpeg-server.log

# worker 列表：slow 的 evicted=true，health.ewma_jobs_per_sec 低于 cluster_median_throughput/3
curl -s -H 'Authorization: Bearer dev' http://localhost:8080/api/v1/workers \
  | jq '{median: .cluster_median_throughput, workers: [.workers[] | {name, evicted, ewma: .health.ewma_jobs_per_sec}]}'

# 审计事件：worker_eviction_events 无 HTTP 端点，直接读 SQLite
sqlite3 data/rffmpeg.db "SELECT timestamp, worker_id, event_type, round(current_throughput,3), round(cluster_median,3) FROM worker_eviction_events ORDER BY timestamp;"
```

预期：注入生效后一个巡检周期内，slow 的 `evicted=true` 且 `health.ewma_jobs_per_sec <
cluster_median_throughput/3`，`worker_eviction_events` 新增 `event_type=evicted` 且
`current_throughput < cluster_median`；窗口到期后再新增 `event_type=recovered`，`evicted` 清空。

驱逐期间 slow 从可调度池（`GetSchedulableWorkers`，过滤 `evicted=1`）移除：调度不再选中它，其 pull 返回
409 `worker_evicted`（`GET /api/v1/workers` 仍列出该行，`active_only` 只过滤 offline）。正在执行的作业
正常跑完——驱逐不强制迁移运行中作业（那是心跳超时迁移的职责）。worker 自身对连续 409 有**有界回退**：
约 61s（7 次退避）后会 re-register 一次，但重注册不再改变驱逐标记；标记只由吞吐恢复或人工清除
（见下节）释放，因此「不再收到新作业」在整段时间内成立；判定门槛的断言应以审计事件与
`health.ewma_jobs_per_sec` 为准。

#### B. 真实慢编码器（验证测量链路）

若要验证 worker **真实上报**的吞吐（而非注入值），用 `sleep` 包装慢 worker 的 ffmpeg：每个作业耗时远高于
快 worker，吞吐差 3× 以上即触发同样的驱逐判定。

```bash
cat > slow-ffmpeg <<'EOF'
#!/usr/bin/env bash
for a in "$@"; do
  if [[ "$a" == "-i" ]]; then sleep 10; break; fi
done
exec ffmpeg "$@"
EOF
chmod +x slow-ffmpeg
```

启动慢 worker 时加 `RFFMPEG_FFMPEG_PATH="$PWD/slow-ffmpeg"`，其余步骤同 A（无需注入开关）。慢 worker 因
`max_concurrent=1` 串行执行、每个作业被 `sleep 10` 拉到 ≥10s，吞吐上限约 0.1 jobs/s，与快 worker 差一个
数量级；代价是它完成 `MinJobsForEviction=5` 个作业需要更久，EWMA 也要多个采样周期才收敛。

#### C. 人工清除驱逐标记

吞吐恢复只在「worker 仍是中位数样本池成员」时可达成：作业跑完上报吞吐归零、worker 空闲或 Server 重启
之后，标记不再自动清除。运维面因此提供单对象清除操作，沿用同一 Bearer 令牌：

```bash
curl -sS -X POST http://localhost:8080/admin/workers/eviction/clear \
  -H "Authorization: Bearer dev" -H 'Content-Type: application/json' \
  -d '{"worker":"slow"}'
```

- `worker` 按注册名或 worker 标识定位；省略或为空 → 400 `invalid_request`；未知对象 → 404 `not_found`；
  令牌缺失或错误 → 401。被拒绝的调用不改变任何标记。
- 成功响应 `{"worker_id":"...","worker_name":"slow","evicted":false,"cleared":true}`；`cleared=false`
  表示该对象本来就没有标记（成功且状态不变，不写审计行）。
- 解除后该对象的下一次心跳回到可调度池，新作业可落在其上；累计完成数不重置，吞吐仍低于门槛者在下一次
  有效判定被重新驱逐。
- 人工清除在 `worker_eviction_events` 写一条 `event_type=recovered`，`decision_reason` 与自动吞吐恢复
  可区分；该表无 HTTP 端点（C-91），只能直读 SQLite。

### 健康检查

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

## 示例

### 完整转码工作流

```bash
# 1. 启动 Server
./bin/rffmpeg-server --port 8080 --data-dir ./data --auth-token dev

# 2. 启动 Worker（另一个终端）
cat > worker.json << EOF
{
  "server_url": "http://localhost:8080",
  "name": "gpu-worker",
  "token": "dev",
  "auto_detect_codecs": false,
  "manual_encoders": ["libx264", "h264_nvenc", "hevc_nvenc"],
  "manual_decoders": ["h264"],
  "auto_detect_gpu": false,
  "manual_gpu_model": "NVIDIA RTX 3080",
  "max_concurrent": 2
}
EOF
./bin/rffmpeg-worker --config worker.json

# 3. 提交转码任务（客户端）
RFFMPEG_TOKEN=dev ./bin/rffmpeg -i my_video.mp4 \
  -c:v h264_nvenc -preset fast -cq 20 \
  -c:a aac -b:a 128k \
  output.mp4
```

### 多分辨率输出

一个转码调用只承载一个输出（C-6）：位置参数多于一个即拒绝。多分辨率版本按输出逐个提交：

```bash
for spec in "1920:1080" "1280:720" "640:360"; do
  ./bin/rffmpeg -i source.mp4 -vf "scale=${spec}" -c:v libx264 "output_${spec/:/x}.mp4"
done
```

### 重连已完成任务取回输出

```bash
# Server 重启期间原 CLI 放弃等待并以退出码 2 结束，任务随后由新 Worker 完成：
#   Error: gave up waiting for job 3f2a9c1e-...; the job keeps running server-side
# 服务端恢复后，用同一个 job id 重新附着并下载输出（-y 覆盖已存在的同名文件）
RFFMPEG_JOB_ID=3f2a9c1e-4b7d-4f6a-9c21-8d0e5b7a1234 ./bin/rffmpeg -y

# 任务仍在运行时先等待其完成，再把输出写到指定路径
RFFMPEG_JOB_ID=3f2a9c1e-4b7d-4f6a-9c21-8d0e5b7a1234 ./bin/rffmpeg /data/output.mp4
```

### 使用配置文件

```bash
# 创建 CLI 配置（当前目录层；须为常规文件、属主为运行用户且组/其他不可写）
cat > rffmpeg.json << EOF
{
  "server_url": "https://rffmpeg.example.com", // /api/v1 suffix is optional
  "token": "your-api-token",
  "job_timeout": "30m"
}
EOF
chmod 644 rffmpeg.json

# 直接使用（自动读取配置）
./bin/rffmpeg -i video.mp4 -c:v libx264 output.mp4
```

### 启用 TLS

```bash
# Server 端启用 HTTPS
./bin/rffmpeg-server \
  --tls \
  --tls-cert /path/to/cert.pem \
  --tls-key /path/to/key.pem

# 启用 mTLS（双向认证）
./bin/rffmpeg-server \
  --tls \
  --tls-cert /path/to/server-cert.pem \
  --tls-key /path/to/server-key.pem \
  --tls-client-ca /path/to/ca.pem \
  --mtls

# Worker 连接 HTTPS Server
./bin/rffmpeg-worker --server-url https://localhost:8080
```

## 许可证

MIT License
