# rffmpeg

rffmpeg 把 FFmpeg 转码任务交给远端 Worker 执行：CLI 保持与原生 `ffmpeg` 命令行兼容，Server 负责队列、调度与文件中转，Worker 在本机运行 `ffmpeg`。适合需要把编码负载从应用机转移到带 GPU 的机器、或在多台 Worker 间分摊任务的场景。

## 解决什么问题

- 应用机不再为一次转码占满 CPU/GPU：CLI 提交后等待结果，实际编码在 Worker 上完成。
- 多 Worker 之间按编码能力与空闲程度调度；Worker 故障后任务可迁移、可重试。
- 输入/输出可经 Server 中转，也可在共享文件系统上直通，避免大文件复制。

## 组件职责

| 组件 | 职责 | 何时需要 |
|------|------|----------|
| Server | 任务队列与调度、Worker 注册与心跳、文件存储、WebSocket 日志 | 总是需要；单机也跑一个 |
| Worker | 实际执行 `ffmpeg`，上报能力、心跳、进度与产物 | 至少一个；有 GPU 的机器上运行才有硬件加速 |
| CLI | 解析 ffmpeg 参数、提交任务、等待并取回输出 | 每次提交 |

## 当前能用什么

- 与原生 ffmpeg 兼容的提交方式（`-i`、`-y` / `-n`、`-f`、编码器名等）。CLI 不定义自有命令行选项：Server 地址、令牌、静默、硬件升级、重试与预算都由配置面（环境变量 + 分层配置文件）承载。
- 按编码器能力调度；Worker 自动探测 GPU 与编解码器；CLI 可选 `RFFMPEG_AUTO_HW` 把软件编码升级为 Worker 的硬件编码。
- 内容寻址的 Worker 输出缓存、分块上传与续传、WebSocket 实时日志、Worker 健康监控与慢节点驱逐。
- TLS / mTLS；共享文件系统直通模式。
- 一个调用只承载一个输出（设计约束 C-6）；多分辨率等多输出需按输出逐个提交。

**重要限制**

- Server 认证采用 fail-closed：未配置 `--auth-token` 时拒绝全部 API 请求（401）；Worker 与 CLI 必须配置同一令牌。
- 单令牌访问模型：持有有效令牌者可读取全部任务元数据，服务端不按客户端隔离任务可见性。
- 公开入口只依赖本仓：设计条目由项目维护者单独维护；能用什么、怎么用，以本仓当前版本的文档与代码为准。
- Server、Worker、CLI 当前版本必须同步升级：任务预算字段已由 RFC3339 绝对时间改为整数纳秒，不支持滚动混合部署。

## 快速开始（本地软件编码）

前置条件：Go 1.23+；Worker 所在机器安装 `ffmpeg`（含 `ffprobe`）。下面的示例用 `libx264` 软件编码，不需要 GPU。

```bash
git clone https://github.com/tsic404/rffmpeg.git
cd rffmpeg
make build
```

分别启动 Server 与 Worker（两个终端）：

```bash
# 终端 1：Server。dev 仅为本地演示令牌
./bin/rffmpeg-server --port 8080 --data-dir ./data --auth-token dev

# 终端 2：Worker
./bin/rffmpeg-worker --server-url http://localhost:8080 --token dev
```

生成 2 秒测试输入并提交转码（终端 3）：

```bash
ffmpeg -y -f lavfi -i testsrc=duration=2:size=320x240:rate=25 \
  -f lavfi -i sine=frequency=440:duration=2 \
  -c:v libx264 -preset ultrafast -c:a aac -shortest input.mp4

RFFMPEG_SERVER_URL=http://localhost:8080 RFFMPEG_TOKEN=dev \
  ./bin/rffmpeg -i input.mp4 -c:v libx264 -c:a aac output.mp4
```

可观察的成功结果：

- CLI 以退出码 `0` 结束，stderr 末尾出现 `Job submitted: <id>`、`Job status: completed`、`Output saved: output.mp4`；首次运行（Worker 未命中缓存）还会出现 `Progress: 100.0%`，命中缓存时改为 `[rffmpeg] Cache hit: <key>`。
- 当前目录生成 `output.mp4`；`ffprobe -v error -show_entries format=duration -of default=nw=1 output.mp4` 输出 `duration=2.000000`。
- `curl -sS http://localhost:8080/health` 返回 `{"status":"healthy"}`。

`dev` 只是本地演示令牌，不要用于生产，也不要写进仓库或文档。

## 真实硬件转码的前提

下面的快速开始只验证软件编码链路。要使用 GPU 编码，Worker 主机需要：

- 对应厂商的驱动与设备访问权限（如 NVIDIA 驱动，或 QSV/VAAPI 所需的 `/dev/dri`）；
- 一个实际包含目标编码器的 ffmpeg 构建（如 `h264_nvenc`、`hevc_nvenc`、`h264_qsv`、`h264_vaapi`）。可用 `ffmpeg -hide_banner -encoders | grep -E 'nvenc|qsv|vaapi'` 确认；
- 如使用 `RFFMPEG_AUTO_HW`，Worker 需能自动探测到该编码器；也可通过 Worker 配置的 `manual_encoders` 显式声明。

满足前提后，把提交命令的编码器换成硬件编码器即可，例如 `-c:v h264_nvenc -preset fast -cq 20`。完整 Worker 配置与多卡声明见 [Server 与 Worker 配置](docs/configuration.md)，可观察的升级/回退日志见 [CLI 运行与配置](docs/cli.md)。

## 文档

- [Server 与 Worker 配置](docs/configuration.md)：配置文件、环境变量、命令行参数、认证与两级并发上限。
- [CLI 运行与配置](docs/cli.md)：提交语义、覆盖/重试/超时/重连、静默与硬件升级日志。
- [HTTP API](docs/api.md)：上传、任务、Worker、缓存、失败类别与健康检查。
- [共享文件系统直通模式](docs/shared-filesystem.md)：跳过上传/下载的配置、安全边界与限制。
- [运维与可观测性](docs/operations.md)：迁移与驱逐审计事件、慢节点驱逐单机复现。
- [示例与进阶用法](docs/examples.md)：GPU Worker、多输出、重连、配置文件与 TLS。
- [测试与验收用例清单](tests/README.md)：单测与运行验收的入口和分工。

## 开发与测试

```bash
make build          # 编译三个二进制到 bin/
make test           # go test ./...
make test-race      # 竞态检测
make lint           # go vet ./...
```

仓库 CI（`.github/workflows/pr-check.yml`）在 Ubuntu 24.04 + Go 1.23 + 固定版本 ffmpeg 上执行 `go vet ./...`、`gofmt` 检查、`go test -race ./...` 与 `go build ./...`。`tests/acceptance/` 下的脚本是独立运行验收，不由 `go test` 或 CI 执行。

## 获取帮助

使用问题与缺陷请提交到 [GitHub Issues](https://github.com/tsic404/rffmpeg/issues)。安全问题不要在公开 issue 中粘贴凭据或生产数据。

## 许可证

本仓库目前没有 `LICENSE` 文件。此前 README 标注的 “MIT License” 没有对应许可证文件，授权范围以权利人正式补充的许可证为准。
