# 运行验收入口

本目录承接 `tests/README.md` §3 中形态为「保留运行验收」的 34 行判据。编号和判据只在冻结设计中维护：

- `docs/03-acceptance.md`：TC 条目与场景。
- `docs/verification/contract-verification.md`、`module-verification.md`：每条 TC 的可观察判据。
- `docs/verification/criteria.md`：AC 定义；`docs/verification/uat.md`：用户可见场景。

这里提供独立部署的启动辅助、真实媒体工具和协议夹具，不提供按编号命名的逐用例脚本，也不代替设计判据。每轮由 QA 在隔离主机执行，命令、日志和结果附到验收报告（`qa_facts`）；仓库不保存媒体、日志或证书。

## 1. 主机前提

- 真实 `ffmpeg`/`ffprobe` ≥ 8（CI 固定 Ubuntu 24.04 + Jellyfin ffmpeg 8.1.2-4）。
- Go 工具链（`make build` 生成 `bin/rffmpeg{,-server,-worker}`）、`python3`、`curl`、`openssl`。
- 端口：Server 默认 `18999`，HTTP 媒体服务 `PORT+1000`；推送接收端使用随机空闲端口。
- 外网不是前提；Go 模块需已缓存或可访问代理。
- GPU 组（TC-encoder-10..12）需要可编码的 `/dev/dri`（VAAPI）拓扑；不满足时结论记为阻塞，不记为通过。
- 推送组（TC-security-15..18）需要允许 `unshare -Urnm`、`iproute2` 与 `openssl`；夹具在用户+挂载+网络命名空间内工作，不改宿主状态。SRT 场景还要求 `ffmpeg -protocols` 含 `srt`（libsrt 构建；可用 `ffmpeg -buildconf | grep -- --enable-libsrt` 复核），缺失时该行记阻塞。

## 2. 启动与取证

把下面的模板存成一个 bash 脚本执行。`source env.sh` 会设置 `set -euo pipefail` 与退出清理，不适合直接粘进交互式 shell。

```bash
#!/usr/bin/env bash
set -euo pipefail
RUNTIME=/path/to/rffmpeg/tests/runtime
source "$RUNTIME/env.sh"
RFFMPEG_KEEP_TMP=1          # 保留 run 目录作为证据；默认 0 时退出即清理
build_binaries
start_server
start_worker
wait_ready

MEDIA="$(make_media sample.mp4 20 640x480)"
"$RFFMPEG_BIN/rffmpeg" -i "$MEDIA" -c:v libx264 -preset ultrafast out.mp4 \
    2>"$TMP_ROOT/cli-sample.log"
JOB="$(job_id_from_log "$TMP_ROOT/cli-sample.log")"
job_field "$JOB" status     # completed
echo "run dir: $TMP_ROOT"
```

- `env.sh` 提供：`build_binaries`、`start_server`/`stop_server`、`start_worker`、`wait_server_ready`/`wait_ready`、`api_get`、`job_field`、`job_id_from_log`、`wait_job_status`、`make_media`/`make_media_av`/`make_audio`、`private_host_ip`、`media_url_base`、`start_http_fileserver`、`dri_nodes`、`ffmpeg_encodes_vaapi`、`ffmpeg_pids_in`、`job_ffmpeg_pids`、`wait_job_ffmpeg_pids`、`wait_job_ffmpeg_exit`、`attempt_starts`/`attempt_ends`、`expect_*`。
- 每次运行的目录是 `$TMP_ROOT`，含 `server.log`、`worker.log`、`workers.pids`、`media/`、`worker/` 和各场景自建的日志。
- 证据按「场景名/文件」附到验收报告：命令与 stdout/stderr、`server.log`、`worker.log`、`api_get /api/v1/jobs/$JOB` 的原文、`ffprobe` 输出、接收端日志/字节数。带 `RFFMPEG_KEEP_TMP=1` 运行保证这些文件在结束时仍在。

## 3. 场景组

下面是 34 行的分组入口。每行判据仍以设计为准；这里只给启动前提、操作路径和要留的证据。

| 组 | 判据行 | 需要的真实条件 | 夹具/入口 |
|---|---|---|---|
| A 转码与 CLI | TC-transcode-01..09 | 真实媒体、真实 ffmpeg/ffprobe | `env.sh` |
| B 时限、重启与并发 | TC-error-07、TC-error-10、TC-security-05、TC-security-06 | 真实壁钟、真实 Server/Worker 进程、1080p 编码 | `env.sh` |
| C 编码器选择 | TC-encoder-06..09 | 真实编码与 ffprobe | `env.sh` |
| D GPU 拓扑 | TC-encoder-10..12 | 多 `/dev/dri` 节点、可解码产物 | `env.sh` 的 `dri_nodes`/`ffmpeg_encodes_vaapi` |
| E 数据通道 | TC-datachan-01、03、07 | 真实 HTTP 源、>100MiB 媒体、真实流式输出 | `env.sh` 的 `start_http_fileserver` |
| F 进度与 ETA | TC-observability-03 | 真实编码日志；漂移剖面用替身 | `eta_drift_ffmpeg.sh` |
| G 地址与协议 | TC-security-09..18 | 带空格路径、私有地址监听端、协议接收端 | `env.sh`；15..18 用 `push_env.sh` + `push_fixtures.py` |

### A 转码与 CLI（TC-transcode-01..09）

用 `make_media`/`make_media_av`/`make_audio` 生成真实媒体，按设计条目提交对应参数，读回：

- TC-transcode-01/02/05/06：产物用 `ffprobe -show_streams -show_format` 检查流/时长/编码；TC-transcode-01 另按设计用 `cmp` 对照同参数原生产物。
- TC-transcode-03/04：滤镜链结果用 `ffprobe` 的宽高、像素格式和编码器参数核对。
- TC-transcode-07/08/09：保留真实 ffmpeg 的失败/成功行为与 banner/token 旁证；逐字对照见设计。
- 取证：CLI 日志、`job_field "$JOB" status`、`ffprobe` 输出、产物路径与校验和。

### B 时限、重启与并发（TC-error-07、TC-error-10、TC-security-05、TC-security-06）

- TC-error-07：启动 Server 与 Worker，提交后按设计的时间点杀掉 Worker，观察作业在 `(120s,150s]` 窗口进入带 `failure_type` 的终态；记录时间戳与 `api_get /api/v1/jobs/$JOB`。
- TC-error-10：作业进行中重启 Server，再重启 Worker；核对恢复后的作业终态与完整重编结果。
- TC-security-05：同时启动 13 个 CLI 进程并静默重投，核对各作业终态与重投记录；并发本身就是判据，不要串行重跑。
- TC-security-06（AC-31）：真实 1080p 编码 + 5s 超时预算，通过条件全部满足才判通过：
  1. CLI 退出码 `rc != 0`；
  2. 从提交到 CLI 返回的墙钟 `<= 15s`；
  3. 目标输出文件不存在（无部分输出）；
  4. 原 PID 退出后 `wait_job_ffmpeg_empty "$JOB" 15` 复扫同作业工作区为空。
  步骤：作业工作区是 `$WORK_DIR/<jobID>`（`pkg/worker/worker.go` 的 `filepath.Join(w.tempDir, job.ID)`），运行中用 `PIDS="$(wait_job_ffmpeg_pids "$JOB" 30)"` 识别 PID，并把 PID、`readlink -f /proc/<pid>/cwd`、`tr '\0' ' ' </proc/<pid>/cmdline` 写入 `sec6-pids-before.log`；不要对 `$WORK_DIR` 根做精确 cwd 匹配，那在作业存活时也返回空。随后测墙钟与 rc、查输出文件，再 `wait_job_ffmpeg_exit "$JOB" "$PIDS" 15` 与复扫，结果写入 `sec6-result.log`。30s 内识别不到进程，或上面任一条不满足（含墙钟超限），一律记**不通过**，不记阻塞或通过；记录实际 rc、墙钟、输出是否存在与复扫结果，便于 QA 直接判不通过。

### C 编码器选择（TC-encoder-06..09）

用真实 ffmpeg/ffprobe：无视频输出的三种形态、请求编码器与产物编码器一致、目标族不可判定时的默认完成、`=` 写法的原样执行与失败退出码。每条都留 `ffprobe` 与退出码。

### D GPU 拓扑（TC-encoder-10..12）

`dri_nodes` 列出可访问节点，`ffmpeg_encodes_vaapi <encoder> <node>` 验证节点实际可编码。只按既有拓扑执行：多节点字节序优先、全节点不可用时的回退。拓扑不足时报告阻塞，不能用「跳过」代替通过。

### E 数据通道（TC-datachan-01、03、07）

- TC-datachan-01：`start_http_fileserver` + `media_url_base` 提供私有地址上的源，CLI 用 URL 输入；核对 Server 日志中的拉取记录与产物 `ffprobe` 时长。
- TC-datachan-03（AC-34）：同一判据分两次观察，不能只跑中断。
  1. 正常输出：4s 媒体以 `-f mp4 -` 流式输出；CLI 运行中轮询输出文件，记录首个字节的时刻与当时的 `job_field "$JOB" status`（必须未终态），写 `stream-realtime.log`；随后核对 rc=0、stdout 非零、`ffprobe` 的 `format_name` 含 `mp4`、时长 4s±0.1。
  2. 中断：120s/720p 媒体流式输出到文件，后台起 CLI；输出出现字节后取 `JOB="$(job_id_from_log "$INT_LOG")"`，用 `PIDS="$(wait_job_ffmpeg_pids "$JOB" 30)"` 正向记录进程（`stream-pids-before.log`）。取 `INT_NS="$(now_ns)"` 后立即 `kill -INT` CLI，并立刻开始 `wait_job_ffmpeg_empty "$JOB" 15`；结束时取 `END_NS="$(now_ns)"`，把 `INT_NS`、`END_NS`、`elapsed_ms=(END_NS-INT_NS)/1000000` 与 PID 列表写入 `stream-pids-after.log`，要求 `elapsed_ms <= 15000` 且同作业工作区无 ffmpeg。15s 从发送 SIGINT 起算，不等 CLI 退出；CLI 退出码与终态随后记录。
- TC-datachan-07：生成 >100MiB 媒体，走分块上传 + 转码；核对分块记录、最终产物与完整性。

### F 进度与 ETA（TC-observability-03）

先跑真实 full / in-trim（300s 媒体，全片 600s），保留 CLI 日志中的每条 `Progress:` 行，按设计核对末条 100%、ETA 段恒在、误差与覆盖门限。漂移剖面用替身复放，不冒充真实吞吐：

```bash
DRIFT="$RUNTIME/eta_drift_ffmpeg.sh"
REAL_FFMPEG="$(command -v ffmpeg)"
start_worker eta-drift-warmup \
    RFFMPEG_FFMPEG_PATH="$DRIFT" \
    RFFMPEG_REAL_FFMPEG="$REAL_FFMPEG" \
    RFFMPEG_DRIFT_PROFILE=warmup \
    RFFMPEG_DRIFT_DURATION=300
wait_worker eta-drift-warmup
# 提交 300s 输入；warmup/dip/burst 各一轮
```

漂移行的判据与 full/in-trim 相同；真实 4K 吞吐不在替身证据范围内，结论以真实 full/in-trim 为准。

### G 地址与协议（TC-security-09..18）

- TC-security-09..12：在含空格的输入/输出路径上跑真实转码；被拒绝的形态核对 400、零作业行、哨兵与目录不变。执行阶段失败不计通过。
- TC-security-13：在被拒绝地址类（如 `127.0.0.1`）上起监听端，提交指向它的输入；确认监听端零请求，且失败分类正确。
- TC-security-14：在私有地址上起 `http-server` 接收端，提交协议输出；确认收到数据、工作区不落本地副本。
- TC-security-15..18：按下述命名空间与接收端流程执行。判定只取作业的 `push_connections` 清单和各接收端的实际接收记录，不看 ffmpeg 退出码或日志。

推送组共用设置（保存为 bash 脚本执行；`push_enter_namespace` 需要 `$BASH_SOURCE[1]`，不能粘进交互 shell）：

```bash
#!/usr/bin/env bash
set -euo pipefail
RUNTIME=/path/to/rffmpeg/tests/runtime
source "$RUNTIME/push_env.sh"
push_enter_namespace "$@"
source "$RUNTIME/env.sh"
RFFMPEG_KEEP_TMP=1
push_namespace_init
build_binaries
start_server
# Worker 必须运行替身协议客户端；接收端与 Worker 的 relay/proxy/rewriter 才是判定对象。
start_worker push-worker RFFMPEG_FFMPEG_PATH="$PUSH_FFMPEG" GODEBUG=netdns=go
wait_ready
MEDIA="$(make_media push.mp4 5 640x480)"
push_make_cert
# 判定地址 10.77.0.1/.2（同名主机），集合外 10.77.0.3，继承代理接收端 10.77.0.4。
OUT_LOG="$TMP_ROOT/outside.log"; : >"$OUT_LOG"
push_receiver tcp-counter "10.77.0.3:0" "$TMP_ROOT/outside.port" "$OUT_LOG"
push_wait_portfile "$TMP_ROOT/outside.port"
OUT_PORT="$(cat "$TMP_ROOT/outside.port")"
push_set_hosts '127.0.0.1 localhost' "10.77.0.1 push.test" "10.77.0.2 push.test"
push_settle_hosts   # resolver 刷新窗口，不可省略
```

证据约定：每个分支的接收端写 `$TMP_ROOT/<tag>.{port,log,bin}`；HTTP/RTMP(S) 的 TLS 接收端另写 `<tag>.sni`，RTSP(S) 的 SNI 写主日志的 `sni <host>` 行；作业清单用 `push_job_list "$JOB"` 保存为 `push-connections-<branch>.json`；集合外计数器 `$TMP_ROOT/<tag>.log` 的 `accept` 行或数据报字节数必须为 0。

#### AC-62：服务端指引到判定集合之外（TC-security-16）

| 分支 | 夹具与步骤 | 要留的证据 |
|---|---|---|
| HTTP 重定向到集合外 | `http-server 10.77.0.1:0 … --redirect "http://10.77.0.3:$OUT_PORT/next"`；第二个 `http-server 10.77.0.2:$P1`；`push_cli "http://push.test:$P1/out?follow=1" mpegts` | `http1.log` 有 `redirect`，`http2.bin` 非零，`outside.log` 零 accept；清单含 `server/blocked` 10.77.0.3 与 `request/connected` 两地址 |
| RTMPT 隧道重定向 | 同上接收端，目标 `rtmpt://push.test:$P1/open/1?follow=1`，格式 `flv`；隧道在清单里是 `rtmpt/session` | `http1.log`、`http2.bin`、`outside.log`、清单 `rtmpt/session` 与 `http/session blocked origin=server` |
| 重定向落在集合内 | `--redirect-self`，单个接收端 | 首次 `/out` 只发一次、`/next` 在其后、`body` 恰一次、`bin` 非零 |
| 已交付后收到指引 | `--redirect-after 1`，第二地址接收端 | 第一地址 `bin` 非零、第二地址零 accept、作业 `FFMPEG_ERROR` |
| RTSP SETUP 的 source 在集合外 | `rtsp-server 10.77.0.1:0 … --source 10.77.0.3 --server-port <rtp>`；第二个 `rtsp-server 10.77.0.2:$R1`；`udp-counter` 监听 10.77.0.3 的 RTP/RTCP 端口 | `rtsp1.log` 有 SETUP、`rtsp2.log` 有 `datagram rtp`、两个 udp 计数文件为 0；清单含 `rtp/rtcp derived blocked origin=server` 与第二地址 `sent` |
| FTP PASV 指引到集合外 | `ftp-server … --pasv-guidance 10.77.0.3:$OUT_PORT`；第二个 `ftp-server` | `ftp1.log` 有 PASV 响应、`ftp2.bin` 非零、`outside.log` 零 accept；清单含 `ftp derived blocked origin=server` |
| EPSV 只给端口（集合内） | `ftp-server … --epsv` | 作业在首个地址完成，第二地址零 accept |
| 单地址且指引在集合外 | 只用 10.77.0.1，指引到 10.77.0.3 | 作业 `FFMPEG_ERROR`，被指引接收端零 accept |

HTTP 输出重定向与 RTMPT 隧道必须由 `push_fixtures.py client` 发起（上游 ffmpeg 的 HTTP 输出不跟随重定向，RTMPT 本身也是 HTTP 会话）；接收端都是真实监听器，Worker 的 relay/proxy/rewriter 是判定对象。四条集合外指引（HTTP、RTMPT、RTSP SETUP、FTP PASV）逐条要求：被指引端零到达、清单含 `origin=server/result=blocked`、第二个判定地址收到数据、作业完成；单地址形态则作业 `FFMPEG_ERROR` 且被指引端零到达。

#### AC-63：各协议族的落点与主机名语义（TC-security-17）

每个族起一个真实接收端，再用 `push_cli` 提交对应协议；核对清单的 `family/purpose/target/origin/result` 与 C-141 表一致，确认集合外计数器为零，并保留接收端记录（`bin`/`log`/SNI）。覆盖 RTSP 的 UDP 与 interleaved、RTP 的 RTCP 与 Pro-MPEG FEC、UDP/RTP 的双监听、单地址无监听、无路由与失败换址。

| 族/分支 | 接收端/步骤 | 证据 |
|---|---|---|
| RTMP | `rtmp-server 10.77.0.1:0` | `rtmp.log`/`rtmp.bin`、清单 `rtmp/session connected` |
| RTMPS | `push_receiver_tls rtmps-server 10.77.0.1:0 …` | `rtmps.log` 的 `sni`/`tcurl`/`app` 行、`rtmps.bin`、清单 `rtmps/session` |
| HTTP | `http-server 10.77.0.1:0` | `http.log`/`http.bin` |
| HTTPS | `push_receiver_tls http-server … --tls --sni <file>` | `https.sni`、`https.log`、`https.bin` |
| RTSP UDP | `rtsp-server 10.77.0.1:0`，目标 `rtsp://…`（默认 UDP） | 接收端 `datagram rtp`、清单 `rtsp/session` + `rtp/rtcp derived sent` |
| RTSP interleaved | 真实 `ffmpeg -rtsp_flags listen -i rtsp://10.77.0.1:<p>/live -f null -`；用不带替身的 Worker，提交时带 `-rtsp_transport tcp` | listener 日志的帧/尺寸行；清单只有 `rtsp/session connected`，无 `rtp/rtcp` 元素 |
| RTSPS | `push_receiver_tls rtsp-server … --tls`；SNI 写主日志 | `rtsps.log` 的 `sni <host>` 行、清单 `rtsps/session connected` |
| RTMPT | `http-server`（隧道） | `rtmpt.bin`、清单 `rtmpt/session` |
| FTP | `ftp-server 10.77.0.1:0` | `ftp.bin`、清单 `ftp/session` + `ftp/derived` |
| UDP 双监听 | 在 .1 与 .2 各起一个 `udp-counter`（同端口）；提交 `udp://` | 清单一条 `udp/stream sent` @ .1；只有 .1 `bin` 非零，.2 `bin` 为 0 |
| RTP/RTCP/FEC 双监听 | 在 .1 与 .2 各起四个 `udp-counter`：RTP `port`、RTCP `port+1`、列 FEC `port+2`、行 FEC `port+4`；提交 `rtp://`，参数含 `-fec prompeg=l=4:d=4` | 清单恰好四条 `sent`、`origin=request`：`rtp/stream @ .1:port`、`rtcp/derived @ .1:port+1`、列 `fec/derived @ .1:port+2`、行 `fec/derived @ .1:port+4`；.1 的四个 `bin` 对应非零，.2 的四个 `bin` 全为 0 |
| UDP 单地址无监听 | 只用 .1，端口无人监听；提交 `udp://` | 清单 `udp/stream sent`，作业完成；无数据报、不换址（第二地址不出现） |
| RTP/RTCP/FEC 单地址无监听 | 只用 .1，`port`/`port+1`/`port+2`/`port+4` 均无人监听；提交 `rtp://` 含 `-fec prompeg=l=4:d=4` | 清单同样四条且全部 `sent`：`rtp/stream`、`rtcp/derived`、列 `fec/derived @ .1:port+2`、行 `fec/derived @ .1:port+4`；作业完成，无任何数据报、不换址（第二地址不出现） |
| UDP/RTP 无路由（单地址） | 主机名映射 `10.77.0.9`（不加地址与路由）；分别提交 `udp://` 与 `rtp://`（含 `-fec prompeg=l=4:d=4`） | 对应 family 每项 `result=failed`；RTP 逐项为 `rtp/stream`、`rtcp/derived`、列 `fec/derived @ .9:port+2`、行 `fec/derived @ .9:port+4`；作业 `FFMPEG_ERROR`，集合外零数据报 |
| 路由失败换址（UDP 与 RTP） | 给 .9 加 local 地址与路由；Worker 以 `PUSH_DROP_ROUTE=10.77.0.9 PUSH_DROP_ARM=…` 启动；在 .2 起 UDP `port` 与 RTP `port`/RTCP `port+1`/列 FEC `port+2`/行 FEC `port+4` 监听；`touch` arm 后分别提交 `udp://` 与 `rtp://`（含 `-fec prompeg=l=4:d=4`） | UDP：`udp/stream failed @ .9:port` → `sent @ .2:port`。RTP 逐项按序 `failed @ .9` → `sent @ .2`，四对为 `rtp/stream`(port)、`rtcp/derived`(+1)、列 `fec/derived`(+2)、行 `fec/derived`(+4)；只有 .2 的五个监听 `bin` 非零，两份清单与接收 `bin`/日志一起留证 |
| SRT 两地址回退 | 见下 | 清单按序 `.1 unreachable`、`.2 connected`，listener 日志留存 |
| 加密 RTSP 请求 UDP | 见下 | 按构建能力记一支 |
| 表外族 | 提交 C-141 表外的协议 | 作业 `INFRA`、清单 `[]`、接收端零连接 |

FEC 列流与行流是两个独立连接：列流 `port+2`、行流 `port+4`，各有一个 `fec/derived` 清单项和一个接收计数器。依据 C-141 与 `pkg/worker/pushkinds_e2e_test.go::TestPushConnectionsRecordProMPEGFECStreams`（该用例确认两个 FEC target）。

SRT 回退（真实两端，缺 libsrt 时停止本场景并记 `QA_BLOCKED`）：

```bash
if ! ffmpeg -hide_banner -protocols | grep -qw srt; then
    echo "BLOCKED: ffmpeg lacks libsrt; stop the SRT scenario" >&2
    exit 2
fi
SRT_PORT=$((24000 + RANDOM % 8000))
timeout 120 ffmpeg -hide_banner -loglevel info -stats \
    -i "srt://10.77.0.2:$SRT_PORT?mode=listener" -f null - \
    >/dev/null 2>"$TMP_ROOT/srt-listener.log" &
echo "$!" >>"$PIDFILE"
push_set_hosts '127.0.0.1 localhost' \
    "10.77.0.1 push-srt.test" "10.77.0.2 push-srt.test"
push_settle_hosts
rc=0
push_cli "srt://push-srt.test:$SRT_PORT/live?mode=caller&timeout=2000000" mpegts || rc=$?
push_expect_completed "srt fallback" "$rc"
LIST="$(push_job_list "$JOB")"   # 必须按序 .1 unreachable → .2 connected
grep -qE 'frame=|size=' "$TMP_ROOT/srt-listener.log"
```

第二端的 `srt-listener.log` 是必留证据；宿主 libsrt 未解出媒体时日志仍随报告保存，并以有序清单作为回退记录。SRT 是唯一由真实 ffmpeg 承担客户端的族；其余族的协议客户端由 `push_fixtures.py client` 扮演与 ffmpeg 相同的请求，接收端均为真实监听器。

加密 RTSP 请求 UDP（按构建能力各判其一，不得以实际走 TCP 替代）：

- **构建按请求执行**：作业完成；清单含 SETUP 应答地址上的 `rtp`/`rtcp` `derived`、`origin=server`（地址可在集合外，且不因集合外判失败）；该地址的接收端记录到数据报；控制连接在判定地址上。
- **构建不按请求执行**：作业在连接前失败 `INFRA`；清单 `[]`；目标端零连接。

先在同一部署上跑一次该请求，据 `failure_type`、清单与接收端记录判定属于哪一支并注明；证据保留 fixture 的 SETUP `transport`/`server_port` 行、接收端记录、`push_connections` 与 `failure_type`。

#### AC-64：代理、生命周期与判定依据（TC-security-18）

| 分支 | 步骤 | 证据 |
|---|---|---|
| 文件目标与直通目标无清单 | 文件目标：普通 `-i media out.mp4`；直通目标：Server/Worker 同一 `--shared-fs-roots`，CLI `RFFMPEG_SHARED_FS=1` 且输入/输出用根内绝对路径 | 两者 `push_job_has_list` 均为 `no` |
| Worker 环境代理不作用于推流 | Worker 以 `HTTP_PROXY=http://10.77.0.4:<envproxy-port>` 启动，推 10.77.0.1 | `envproxy.log` 零 accept、`http.bin` 非零 |
| 请求代理在集合内成功 | `http-proxy 10.77.0.1:0`；`push_cli … -http_proxy http://10.77.0.1:<p>` | 清单 `target=10.77.0.1:<代理端口>`、`origin=request`、`connected`；代理日志有转发请求；接收端 `bin` 非零 |
| 请求代理在集合外 | `push_cli … -http_proxy http://10.77.0.3:<p>` | 代理零 accept、清单一条 `blocked origin=request`、作业 `FFMPEG_ERROR` |
| 终态无残留连接 | 完成一次推流后等 2s | 接收端请求数不增、日志出现 `closed` |
| 终态后无作业数据报 | UDP 目标完成后等 2s | 数据报字节日志前后相同且非零 |
| 元数据/纯音频推流 | 带 `-metadata` 与纯音频各一次，两地址监听 | 首地址完成、第二地址零请求、首地址 `bin` 非零 |
| 负时间戳 RTSP | `ffmpeg -itsoffset -3 … -copyts -avoid_negative_ts disabled` 生成 `start_time<0` 的输入；推 RTSP，两地址监听 | 首地址 `datagram rtp`、第二地址无 SETUP、作业完成；记录 `start_time` |
| 已交付后断开 | `rtmp-server … 1000`（1s 后断开） | 首地址 `bin` 非零、第二地址零 accept、作业 `FFMPEG_ERROR` |
| TLS 握手失败换址 | `tcp-garbage 10.77.0.1:<p>` + `http-server 10.77.0.2:<p> --tls` | 清单 `.1 unreachable` → `.2 connected`，`.2 bin` 非零 |
| 集合内代理但目标 TLS 失败 | 两个 `http-proxy --upstream`（.1 对 tcp-garbage，.2 对 TLS 接收端） | 清单按序 `https/session .1 unreachable` → `.2 connected`，两代理各有 `CONNECT`，`.2 bin` 非零 |
| 已连接后协议层拒绝 | `http-server --tls --refuse-early` 在 .1，正常 TLS 在 .2 | 作业 `FFMPEG_ERROR`、第二地址零请求、首地址 `refuse-early` 先于媒体 |
| 编码器不可用 | `-c:v no_such_encoder` | `ENCODER_UNSUPPORTED`、清单 `[]`、接收端零请求 |
| 连接后预算到点 | `RFFMPEG_JOB_TIMEOUT=3s` 推 `--halt` 接收端 | `TIMEOUT`、清单含 `connected` |

夹具参考（`python3 push_fixtures.py <mode> ...`，由 `push_receiver`/`push_receiver_tls` 调用）：

| 模式 | 参数 | 用途 |
|---|---|---|
| `tcp-counter` | `bind portfile logfile` | 记录连接次数与来源，验证「未被访问」 |
| `udp-counter` | `bind portfile bytesfile` | 记录数据报字节数 |
| `tcp-garbage` | `bind portfile logfile` | TLS 失败回退的受控对端 |
| `http-server` | `bind portfile logfile bytesfile [--tls --sni file --redirect url --redirect-self --status n --halt --disconnect-after n --redirect-after n --refuse-early]` | HTTP(S) 落点与重定向 |
| `http-proxy` | `bind portfile logfile [--upstream host:port]` | 代理落点 |
| `rtsp-server` | `bind portfile logfile [--source url --server-port n --tls]`（SNI 写主日志，不写单独 `.sni` 文件） | RTSP SETUP 的 source 与 SNI |
| `ftp-server` | `bind portfile logfile bytesfile [--pasv-guidance url --epsv]` | FTP PASV/EPSV 指引 |
| `rtmp-server` / `rtmps-server` | `bind portfile logfile bytesfile [disconnect-after]` | RTMP(S) 实时落点 |
| `client` | 同 ffmpeg 参数 | 仅作 `RFFMPEG_FFMPEG_PATH` 替身，探测调用仍转发真实 ffmpeg；SRT 例外，按真实 ffmpeg 执行 |

## 4. 与 CI 的关系

这些场景不在 `go test` 或 CI 中执行：需要独立部署、真实媒体、GPU 或协议接收端。CI 只跑 `go test -race ./...` 与 `scripts/check-coverage.sh`；本目录是发布前独立运行验收的入口，不是单测的替代，也不由单测结果替代。
