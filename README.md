# rffmpeg

rffmpeg 把 ffmpeg 转码提交到远端 Worker 执行：本地命令行仍按 ffmpeg 的方式调用，Server 负责任务排队、调度和迁移，Worker 在装有 ffmpeg 的机器上真正执行。适合本机没有 GPU、或想把批量转码集中到少数几台带 GPU 的机器上的用户。

- 要用 GPU 或集中算力、并让多台机器按需提交转码：使用 CLI + Server + Worker。
- 只在本机转码：直接用 ffmpeg。rffmpeg 不提供本地静默回退。
- 只需要 HTTP 接口提交作业：见 [HTTP API 参考](docs/api.md)。

## 组件职责

| 组件 | 运行位置 | 职责 |
|---|---|---|
| CLI `rffmpeg` | 提交任务的机器 | 解释 ffmpeg 参数，上传输入、提交作业、显示进度并取回输出；不直接连接 Worker。 |
| Server `rffmpeg-server` | 一台常驻主机 | 持久化作业（SQLite）、调度与迁移、文件存储、鉴权、健康检查与慢节点驱逐判定。 |
| Worker `rffmpeg-worker` | 执行转码的机器 | 从 Server 取作业，调用本机 ffmpeg，回传进度与输出，并上报自身编码能力。 |

一次调用只产生一个输出：`-i` 输入 + 转码参数 + 一个输出位置；多分辨率或多个输出请分多次提交。

## 当前能力与限制

可用的能力：

- 与 ffmpeg 相同的参数入口；输入经 Server 上传/下载，或在共享挂载上用[共享文件系统直通](docs/shared-filesystem.md)跳过传输。
- 多 Worker 调度、按 client 的准入限流、Worker 并发槽位两级控制。
- Worker 心跳超时后的作业迁移；慢节点驱逐与人工清除。
- Worker 本地内容寻址缓存（按输入内容与参数复用输出）。
- 远程输入 URL、流式输出到 stdout、网络输出（RTMP/SRT/UDP/HTTP）。
- 令牌鉴权、TLS/mTLS 与健康检查。

重要限制：

- 需要可用的 Server 和至少一个 Worker；没有可调度 Worker 时提交直接失败（503），不会转本地执行。
- Server 使用单个 SQLite 实例，水平扩展 Server 不在当前范围。
- 一个作业只接受一个输出；`-f`、`-movflags` 等封装选项需满足流式输出约束，见 [CLI 行为与边界](docs/cli-usage.md)。
- 任务预算字段在早期版本间有过格式变更；Server、Worker、CLI 三个二进制必须同版本部署，不支持滚动混布。
- 硬件编码取决于 Worker 节点的 GPU、驱动和 ffmpeg 构建；不满足时按配置回退软件编码或明确失败。

## 前置条件

- Go 1.23+、`make`、`git`（构建）。
- C 编译器（如 gcc）且 `CGO_ENABLED=1`：Server 的 SQLite 驱动 `mattn/go-sqlite3` 需要 CGO；`CGO_ENABLED=0` 时 `make build` 会在 `pkg/server/db` 编译失败（`undefined: sqlite3.Error`）。
- FFmpeg 与 ffprobe 在 Worker（及本机验证环境）的 `PATH` 中；ffmpeg 构建需包含示例用到的 lavfi、`libx264` 与 AAC 编码。
- `curl`（检查健康端点）与 `openssl`（生成演示令牌）。
- 可写的本地目录：Server 的 `--data-dir`，以及 Worker 的临时与缓存目录。
- 真实 GPU 转码另需见下方[硬件前提](#真实硬件转码的前提)。

## 最小本地示例（软件编码、单机）

前提：一台已安装上述全部工具（Go、`make`、`git`、CGO/C 编译器、ffmpeg/ffprobe、curl、openssl）的机器；使用软件编码 `libx264`，不需要 GPU。以下命令在同一目录执行，分三个终端。

### 1. 构建并生成测试输入

```bash
git clone https://github.com/tsic404/rffmpeg.git
cd rffmpeg
make build
ffmpeg -y -f lavfi -i testsrc=duration=2:size=320x240:rate=15 \
  -f lavfi -i sine=frequency=440:duration=2 \
  -c:v libx264 -preset ultrafast -crf 28 -c:a aac -b:a 64k -shortest input.mp4
```

### 2. 生成演示令牌并启动 Server（终端 1）

演示令牌每次随机生成，三个终端共用同一份。`.demo-token` 含凭据，已被 `.gitignore` 忽略，不要提交或外发。

```bash
openssl rand -hex 16 > .demo-token && chmod 600 .demo-token
TOKEN=$(cat .demo-token)
./bin/rffmpeg-server --port 8080 --data-dir ./data --auth-token "$TOKEN"
```

看到 `Starting HTTP server on :8080` 后，另开终端确认可服务：

```bash
curl -fsS http://localhost:8080/health
# {"status":"healthy"}
```

`--auth-token` 必须配置：没有令牌时 Server 拒绝所有 API 请求（401）。

Server 监听 `:8080`，即所有网络接口，且没有绑定地址参数。本示例只用于本机：确保 8080 不对其他主机开放（主机防火墙或隔离网络），不要在共享网络上使用演示令牌。

### 3. 启动 Worker（终端 2）

```bash
TOKEN=$(cat .demo-token)
./bin/rffmpeg-worker --server-url http://localhost:8080 --token "$TOKEN"
```

看到 `Worker <id> started, polling http://localhost:8080` 即注册成功。

### 4. 提交转码（终端 3）

```bash
TOKEN=$(cat .demo-token)
RFFMPEG_SERVER_URL=http://localhost:8080 RFFMPEG_TOKEN="$TOKEN" \
  ./bin/rffmpeg -i input.mp4 -c:v libx264 -c:a aac -y output.mp4
```

成功时最后几行应为：

```text
Job status: completed
Downloading output to output.mp4...
Output saved: output.mp4
Done!
```

检查产物：

```bash
ffprobe -v error -show_entries stream=codec_name,width,height -of csv=p=0 output.mp4
# h264,320,240
# aac
```

若提交返回 503 `worker_unavailable`，先确认 Worker 已注册，且 `--token` 与 Server 的 `--auth-token` 一致。

## 真实硬件转码的前提

上面的最小示例在 Worker 上执行 ffmpeg，但没有使用硬件编码。使用 GPU 还需要：

- Worker 节点有对应厂商的 GPU 与驱动，本机 ffmpeg 已编译目标编码器（如 `h264_nvenc`、`hevc_nvenc`、`h264_qsv`、`h264_vaapi`、`h264_amf`）。
- Worker 启动时会探测本机编码器与设备并写入日志；以探测结果为准，不要假设 GPU 型号等于可用编码器。
- 提交时可以直接指定硬件编码器；也可以通过 CLI 配置面设置 `RFFMPEG_AUTO_HW=1`，让 Worker 把软件编码升级为本机可用的硬件编码，并在 stderr 打印 `[rffmpeg]` 改写行。
- 编码器不存在或设备不可用时，作业按失败类别报错；可在 Worker 配置中控制软件回退（`retry_enable_software_fallback`）。

可观察的成功结果：作业 stderr 出现编码器改写行（如 `[rffmpeg] upgraded libx264 → h264_nvenc`），随后 `Job status: completed`，输出文件可被 ffprobe 读取。若看到 `ENCODER_UNAVAILABLE` 或 `ENCODER_UNSUPPORTED`，说明集群内没有 Worker 提供该编码器，或本机 ffmpeg 不支持它。

## 文档

- [配置：Server / Worker / CLI](docs/configuration.md)
- [CLI 行为与边界](docs/cli-usage.md)
- [HTTP API 参考](docs/api.md)
- [共享文件系统直通](docs/shared-filesystem.md)
- [运维与故障排查](docs/operations.md)（健康检查、迁移审计、慢节点驱逐复现）
- [示例](docs/examples.md)（多分辨率、重连、配置文件、TLS）
- [架构与部署形态](docs/architecture.md)
- [测试说明](tests/README.md)

## 参与开发与反馈

```bash
make build
make test
make lint
make test-coverage   # 运行单元测试覆盖率门禁并生成 coverage.html
```

测试资产与运行方式见 [tests/README.md](tests/README.md)。问题与建议提交到 <https://github.com/tsic404/rffmpeg/issues>；安全敏感信息（令牌、证书、私钥）不要贴进公开 issue。维护者为仓库所有者 tsic404。

## 许可证

本仓当前没有 `LICENSE` 文件，因此在补充前不声明具体许可证；使用或分发前请与维护者确认。
