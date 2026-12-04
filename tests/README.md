# 测试与验收用例清单

本文件是 `rffmpeg` 现有 TC 的盘点与命名口径，判据以已合入设计
`tsic/rffmpeg-design@613a4df8d61af5650aa83b6333be45fe652892d0`
的 `docs/03-acceptance.md` 为准。AC / TC 编号在该设计中冻结；本仓
不重排、不改写，只在 `tests/acceptance/<TC-id>.sh` 保留旧编号作为兼容入口。

## 1. 两类用例

| 类别 | 入口 | 隔离性 | 执行者 |
|---|---|---|---|
| 开发单测（可隔离逻辑） | `go test ./...`，`*_test.go` 的 `TestXxx` | 进程内；`httptest` loopback、内存 SQLite、临时目录 | 仓库 CI（`.github/workflows/pr-check.yml`） |
| 开发单测（依赖真实外部进程） | 同上 | 进程内测试，但会执行 `ffmpeg` / `ffprobe` / `sh` / `go` 等真实可执行文件；缺工具时按各自断言跳过 | 仓库 CI（固定 ffmpeg 8.1.2-4）与开发自测 |
| 运行验收（真实媒体、进程与环境） | `tests/acceptance/<TC-id>.sh` | 独立 Server + Worker 进程、真实媒体文件、真实端口；由 `_env.sh` 拉起并清理 | QA 独立运行；**不由 `go test` / CI 执行** |

运行验收脚本是设计 TC 的可执行形态，不是单测。其退出码、单条样本或冒烟结果
不能替代设计判据；`docs/03-acceptance.md` 的判据仍逐条生效。

## 2. Go 测试（`go test ./...`）

30 个包、237 个 `*_test.go`，共 1682 个 `TestXxx`。下表按包给出文件数、
用例数和外部依赖；除注明外均为进程内逻辑测试。

| 包 | 测试文件 | Test 数 | 外部依赖 |
|---|---:|---:|---|
| `cmd/cli` | 4 | 108 | ffmpeg/ffprobe |
| `cmd/server` | 5 | 6 | 无 |
| `cmd/worker` | 1 | 15 | 无 |
| `pkg/addrpolicy` | 1 | 3 | 无 |
| `pkg/audit` | 3 | 34 | 无 |
| `pkg/cli/args` | 4 | 29 | 无 |
| `pkg/cli/client` | 20 | 98 | 无 |
| `pkg/cli/config` | 1 | 8 | 无 |
| `pkg/config` | 2 | 36 | 无 |
| `pkg/encoder` | 10 | 181 | 无 |
| `pkg/encoder/rewrite` | 11 | 79 | 无 |
| `pkg/ffmpegopts` | 3 | 9 | ffmpeg/ffprobe |
| `pkg/jobargs` | 1 | 3 | 无 |
| `pkg/pathutil` | 2 | 8 | 无 |
| `pkg/protocol` | 1 | 10 | 无 |
| `pkg/server/accesslog` | 1 | 5 | 无 |
| `pkg/server/auth` | 2 | 19 | 无 |
| `pkg/server/db` | 19 | 131 | 无 |
| `pkg/server/handlers` | 25 | 166 | 无 |
| `pkg/server/ratelimit` | 2 | 8 | 无 |
| `pkg/server/scheduler` | 11 | 50 | 无 |
| `pkg/server/storage` | 3 | 28 | 无 |
| `pkg/server/transport` | 1 | 8 | 无 |
| `pkg/server/websocket` | 7 | 18 | 无 |
| `pkg/server/workerhealth` | 13 | 73 | 无 |
| `pkg/tls` | 1 | 7 | 无 |
| `pkg/worker` | 77 | 460 | ffmpeg/ffprobe、POSIX sh、go 工具链、sudo/loop 设备（缺失时跳过） |
| `pkg/worker/capabilities` | 1 | 23 | 无 |
| `pkg/worker/gpu` | 4 | 32 | POSIX sh；`nvidia-smi` 存在与否改变分支 |
| `pkg/worker/workerconfig` | 1 | 27 | 无 |

### 2.1 会执行真实外部进程的 Go 测试文件

这些仍是 CI 内单测，但测试输入包含宿主可执行文件。CI 固定
Ubuntu 24.04 + Jellyfin ffmpeg 8.1.2-4；缺工具时测试按自身 `Skip`
处理，跳过不等于通过。

| 文件 | 外部进程 |
|---|---|
| `cmd/cli/main_test.go` | 真实 `ffmpeg`（`-encoders` / `-hwaccels` / `-filters` / `-pix_fmts` / `-formats` / `-buildconf`）；缺 ffmpeg 时相关用例 Skip |
| `pkg/ffmpegopts/consensus_test.go` | 真实 `ffmpeg`，与原生输出逐项对照 |
| `pkg/worker/overwrite_test.go` | 真实 `ffmpeg` 生成测试媒体 |
| `pkg/worker/redispatch_cleanup_test.go` | 真实 `ffmpeg` 生成 / 校验媒体（非 root 分支跳过） |
| `pkg/worker/streaming_mp4_real_e2e_test.go` | 真实 `ffmpeg` + `ffprobe` |
| `pkg/worker/ffmpeg_probe_test.go` | 真实 `ffmpeg` 探测；不可用则跳过 |
| `pkg/worker/probe_direct_e2e_test.go` | `/usr/bin/ffprobe` 直接探测 |
| `pkg/worker/disk_full_e2e_test.go` | `sudo`、loop 设备、挂载；环境不满足则跳过 |
| `pkg/worker/lifecycle_test.go` | `go run` 子进程 |
| `pkg/worker/pushrtsps_udp_e2e_test.go` | `go build` 子进程 |
| `pkg/worker/hostguard_test.go` | POSIX `sh` |
| `pkg/worker/testfixtures_test.go` | POSIX `sh -n` 校验脚本夹具 |
| `pkg/worker/pushconnections_e2e_test.go` | `sh -n` 校验脚本夹具 |
| `pkg/worker/pushkinds_e2e_test.go` | `sh -n` 校验脚本夹具 |
| `pkg/worker/gpu/metrics_test.go` | POSIX `sh`；有 `nvidia-smi` 时走真机分支 |

其余 `pkg/worker` 测试使用 shell / Go 生成的 mock ffmpeg（例如
`hw_codec_check_test.go`、`failure_matrix_e2e_test.go`、`streaming_mp4_e2e_test.go`），
不需要真实媒体工具。

## 3. 运行验收（`tests/acceptance/<TC-id>.sh`）

74 条设计 TC 各有一个脚本，编号与 `docs/03-acceptance.md` 一致。每个脚本
source `_env.sh`：构建三个二进制、在任务私有端口启动 Server + Worker、
等待就绪，结束时只清理自己记录的 PID。公共依赖为真实 `ffmpeg`/`ffprobe`、
可写临时目录和空闲端口。

另有 `_push_env.sh` / `push_fixtures.py`（协议接收端夹具，供
TC-security-16/17/18 使用）与 `_eta_drift_ffmpeg.sh`（ETA 漂移夹具）。
TC-encoder-10 ~ 15 需要多 `/dev/dri` 节点或可编码的 VAAPI 拓扑；拓扑
不满足时脚本以 `NOTE: ... topology skipped` 退出，这种退出**不是通过**。

| TC | AC | 场景 | 判据（首句） |
|---|---|---|---|
| TC-datachan-01 | AC-32 | HTTP 远程输入 | CLI 无上传进度，输出正确；输入由 Worker 侧拉取 |
| TC-datachan-02 | AC-33 | 不可达 URL | 终态分类为 `INPUT_UNREACHABLE` |
| TC-datachan-03 | AC-34 | 可流式容器输出到 stdout | rc=0、输出为有效 MP4 且非零字节、数据实时流回、中断后 15s 内 Worker 无该作业的 ffmpeg 子进程 |
| TC-datachan-04 | AC-35 | 流式输出拒绝路径两侧 | 裸管道与不可写管道 muxer 提交前被拒（文案子串匹配）；可流式容器不得误拒 |
| TC-datachan-05 | AC-36 | 缓存命中与参数隔离 | 二次同参数出现命中行；不同参数无命中行 |
| TC-datachan-06 | AC-37 | TTL / LRU 驱逐 | 过期 / 超限条目被清除，缓存体积受上限约束；驱逐后在预算内保留的最新条目仍可命中 |
| TC-datachan-07 | AC-46 | > 100 MiB 输入端到端转码 | rc=0、输出可 ffprobe 且时长与输入一致、无上传失败类错误 |
| TC-encoder-01 | AC-21 | 未指定编码器 → 自动硬件加速 | webm 用例：出现自动选择行与能力行，目标不属 h264 族；编码器名不硬编码。 |
| TC-encoder-02 | AC-22 | 不可用编码器 → 同族降级；跨格式拒绝 | 含 `unavailable, fallback to` 行；跨格式请求被拒绝 |
| TC-encoder-03 | AC-23 | 自动升级开关开 / 关对比 | 开启时输出升级行；关闭时输出直通行且编码器不变 |
| TC-encoder-04 | AC-24 | crf / preset 语义映射与参数去向行 | `params:` 行存在，`-crf` 与 `-preset` 各有 `→` 映射记录，不支持者被标注，不做画质计算；未指定编码器时去向行不含容器推出的目标族 |
| TC-encoder-05 | AC-25 | Worker 能力上报与调度匹配 | 查询注册和心跳后的 Worker 对象，仅通过者列为可用硬件编码器；其作业的能力行带 `[HW]`，API 不带该标记。 |
| TC-encoder-06 | AC-21 | 未指定编码器 + 不产生视频输出 | 三种均作业成功，输出可 `ffprobe` 且不含视频流。 |
| TC-encoder-07 | AC-23 | 显式编码器写法识别 | 使用可用的软件编码器时，每种写法均无自动选择行、无硬件注入，输出编码器为请求值（直通行按 C-74）；`copy` 见下条。 |
| TC-encoder-08 | AC-21 | 目标族不可判定时不改写 | 作业按 ffmpeg 默认结果完成，rc=0 且输出可 `ffprobe`。 |
| TC-encoder-09 | AC-23 | `=` 写法与多选项 | `-c:v=…` 与 `-vcodec=…`：无自动选择行、改写链行 `Rewritten` 不含视频编码器；命令原样执行，ffmpeg 因该选项报错，rc≠0。 |
| TC-encoder-10 | AC-65 | 两个可访问节点仅一个能编码 | 首轮只在通过探测的节点用目标硬件编码器完成，且产物可解码。 |
| TC-encoder-11 | AC-65 | VAAPI 路径选择 | 两个可访问节点均能编码：未指定设备时，首轮注入路径按字节升序靠前的节点。 |
| TC-encoder-12 | AC-66 | 节点可访问但目标 VAAPI 编码器在所有节点均未通过 | 提交目标编码器作业，分别在首轮使用同族硬件、同族软件成功；日志为首轮前回退，不能出现失败的 VAAPI 尝试。 |
| TC-encoder-13 | AC-67 | 启动编码探测用完预算仍继续上报能力 | 让单次探测达到其等待上限，核对超时记录；另让一个组合按时返回错误，核对失败记录。 |
| TC-encoder-14 | AC-68 | 显式编码器仍可用时保留用户选择 | 若重试，只允许调整自动补入的参数；不得改用该候选或改写用户参数。 |
| TC-encoder-15 | AC-68 | 同族重试仅用于允许的场景 | 若换编码器重试，核对新编码器同族且通知在首轮失败之后。 |
| TC-error-01 | AC-11 | 输入文件不存在 | 提示含文件名，无 panic / 堆栈，不卡死 |
| TC-error-02 | AC-12 | 参数不完整 | ffmpeg 风格错误提示，无 panic，不卡死 |
| TC-error-03 | AC-13 | 请求不存在的编码器 | 提交 200 + 作业标识并落库 `ENCODER_UNAVAILABLE`；CLI 终态 failed、rc≠0、stderr 逐字匹配 |
| TC-error-04 | AC-14 | 空命令调用 | 显示帮助，无 panic |
| TC-error-05 | AC-15 | Server 宕机 | 3s 内返回连接错误，不挂死 |
| TC-error-06 | AC-16 | 提交时即无存活 worker | 秒级 rc≠0，stderr 逐字匹配，作业列表无新增行 |
| TC-error-07 | AC-17 | 提交时有 worker、随后崩溃 | 迁回 pending 后 `(120s, 150s]` 内 rc≠0，分类 `WORKER_CRASH`，壁钟 ≤ 300s |
| TC-error-08 | AC-18 | Worker 执行中崩溃 | CLI 报失败；输出文件不存在或可被 ffprobe 正常读取，无半成品 |
| TC-error-09 | AC-19 | 10 路并发提交 | 全部完成或全部报错，无部分丢失 |
| TC-error-10 | AC-20 | Server / Worker 重启恢复 | rc=0 且输出可 ffprobe；stderr 有进度输出且无缓存命中行（完整重编） |
| TC-error-11 | AC-51 | 位置参数作输出 | 成功 rc=0 且有输出；被拒 rc≠0、无作业与输出、stderr 一行 |
| TC-error-12 | AC-51 | 缺 `-i` 的解析期拒绝 | rc≠0；stderr 一行且含 `-i` 修复指引；无终态行；作业列表无新增行 |
| TC-observability-01 | AC-38 | probe 注入 _rffmpeg 且不污染原始字段 | 响应含注入键与建议；原始 streams 字段不变；同步返回 |
| TC-observability-02 | AC-39 | probe 拒绝路径 | rc=1、stderr 单行且与提交拒绝同形；该分支作业列表无新增行 |
| TC-observability-03 | AC-40 | 进度单调与 ETA 段 | 单调不回退，首帧不判；末条 100%（缺口不判）；缺口照常；每行恒在。 |
| TC-observability-04 | AC-41 | Worker 心跳面板字段契约 | 恒在字段全部出现（真 0 也在）；仅活跃作业可省略；最后心跳在顶层 |
| TC-observability-05 | AC-42 | 9 种失败分类与 retryable | 可触发分类逐项正确、`retryable` 与契约全表一致；`WORKER_CRASH` 两条分支均覆盖；E2E 不可达项注明 |
| TC-observability-06 | AC-50 | probe 输入拒绝的两条分支 | 含 `..`、相对路径、根外绝对路径、非 `http(s)` scheme：HTTP 400 `invalid_request`、作业列表无新增行；缺失直传路径：HTTP 500、`probe_failed`、新增一条失败行，该分支在已声明空间的部署上判 |
| TC-security-01 | AC-26 | 未提供 token | rc≠0、HTTP 401、不回退本地执行 |
| TC-security-02 | AC-27 | 错误 token | HTTP 401 且提示明确 |
| TC-security-03 | AC-28 | 正确 token | 正常转码，输出可播放；该次运行的 banner / stderr / 作业参数与作业对象不含令牌取值；指定日志文件后一次提交前失败的调用，该文件同样不含令牌取值 |
| TC-security-04 | AC-29 | 超限默认行为 | 至少一个提交 rc=1 且 stderr 为单行限流行；超限作业不排队不创建 |
| TC-security-05 | AC-30 | 超限 + 重试开关 | 13 个并发提交最终全部 rc=0，重投静默进行 |
| TC-security-06 | AC-31 | 作业执行预算生效与清理 | rc≠0、壁钟 ≤ 预算 + 10s、无部分输出、Worker 无残留 ffmpeg 进程 |
| TC-security-07 | AC-49 | 健康探针应答字段面 | 无凭据时两路径键集合均等于 `status`；有效凭据时键集合等于 `status` / `version` / `auth_enabled`；无效凭据时 401 且不含健康字段；空值字段按无凭据处理且与字段缺失同形；两路径逐项同形 |
| TC-security-08 | AC-53 | 当前目录配置按来源信任采用 | 组/其他可写被跳过：常规与静默两次运行 stderr 各含路径与 `writable by group or others`，静默那次无 banner；可信配置被采用并优先于主目录层；符号链接按目标判定；目录或 FIFO 以 `not a regular file` 跳过 |
| TC-security-09 | AC-55 | 输入标识的形态分类 | 启用并声明根的部署上三形态各完成一次转码；未启用与启用但未声明根的部署上绝对路径 400 且无新增行；根外绝对路径、非法与歧义标识 400 且无新增行、文件系统无变更；两侧归类一致按 AC-55 由实现侧断言 |
| TC-security-10 | AC-56 | 输出名与直通目标的形态 | 非法文件输出名与直通路径字段 → 400 且无作业、零写入；合法输出名产物在工作区可 `ffprobe`；直通目标为空串、相对路径、含上溯段或根外 → 400 且零写入；未声明根时直通请求 → 400 且零写入；合法直通产物落在目标；执行期工作区外除目标外无变更 |
| TC-security-11 | AC-57 | 作业工作区的写入边界 | 穿越构件提交 400 且无新增行；哨兵不变、文件系统无新建删除；执行阶段失败不计为通过 |
| TC-security-12 | AC-58 | 参数的可达资源边界 | 提交阶段可判者 400 且无作业；执行侧启动 ffmpeg 前可判者失败为 `INFRA` 且无产物；清单之外的本机路径内容不进产物；工作区之外除直通目标外无新建 / 覆盖 / 删除 |
| TC-security-13 | AC-59 | 远程拉取的目标限制 | 回环、链路本地、共享地址空间、未指定（`0.0.0.0`、`::`）、组播广播、保留段：含解析后命中、多地址命中与重定向命中 → `INPUT_UNREACHABLE` 且监听端未收请求；私有地址（RFC1918、IPv6 ULA）源正常完成；未列类别放行按 AC-59 边界由分类器断言 |
| TC-security-14 | AC-60 | 协议地址输出目标的形态与地址限制 | 协议地址目标提交接受且产物不落本地工作区、不命中缓存；私有地址接收端收到数据。 |
| TC-security-15 | AC-61 | 判定地址即连接地址：改指向与多地址落点 | 判定后改指向拒绝类接收端 → 放行侧收到数据、拒绝类侧零连接、作业结果与不改指向相同。 |
| TC-security-16 | AC-62 | 服务端指引到判定集合之外 | HTTP 重定向、RTMPT 隧道重定向、RTSP SETUP 的 `source`、FTP PASV 各一次 → 被指引接收端零连接，清单记 `blocked`，第二个地址完成。 |
| TC-security-17 | AC-63 | 各协议族的连接落点与主机名语义 | 逐族推流 → 清单中全部连接与数据报流落在判定集合内，`family` / `purpose` 取 C-141 表中的组合，集合外接收端零连接、零数据报。 |
| TC-security-18 | AC-64 | 代理、生命周期与判定依据 | 协议地址目标的作业带清单，覆盖接收端连接与数据报流；`connected` 按握手记录判定，送达按 AC-63 判定，不由 `sent` 推断；文件目标与直通目标的作业无该键。 |
| TC-selfheal-01 | AC-43 | kill 执行中的 Worker → 迁移重跑 | 检测段：kill 后 ≤ 心跳超时窗口加一个巡检 tick，被 kill 的 Worker 翻 offline；有挂起作业，迁移事件写入，含原 worker 标识与名称、原因 `heartbeat_timeout`、该作业的重试次数。 |
| TC-selfheal-02 | AC-44 | 迁移事件 API 字段契约 | 列表外层键为 `events`；每事件 `targets[]` 为每作业粒度；缺键按「键是否存在」判定；迁移事件表无 target 列 |
| TC-selfheal-03 | AC-45 | 慢 Worker 驱逐 | 比值口径命中后标记驱逐且不再分配新作业。 |
| TC-selfheal-04 | AC-45 | 慢 Worker 窗口外自动恢复不可达 | 经过至少两个巡检 tick 与一个心跳周期，面板驱逐标记保持为真，该 Worker 不被派单，标记不因 Server 重启或记录保留时长而消失。 |
| TC-selfheal-05 | AC-47 | 被驱逐 Worker 的人工清除端到端 | 清除后面板标记消失；该 Worker 在下一个心跳周期内收到新作业。 |
| TC-selfheal-06 | AC-48 | 人工清除接口的鉴权与错误语义 | 无 token 与错 token 的清除请求均被拒，事后标记仍为真。 |
| TC-transcode-01 | AC-01,AC-02,AC-03,AC-04 | 单输入基础转码 | 四项全满足：无报错、进度可解析、输出可 ffprobe、与原生输出 diff 一致 |
| TC-transcode-02 | AC-05 | 多输入合并 | 不报错；输出同时含正确视频与音频流、时长由 shortest 决定 |
| TC-transcode-03 | AC-06 | 滤镜链不被截断 | 输出分辨率变为 640x480，drawtext 生效 |
| TC-transcode-04 | AC-07 | 编码器与质量选项正确传递 | 不报错，输出可播放且参数按请求生效 |
| TC-transcode-05 | AC-08 | 时间裁剪 -ss / -t | 输出时长落在 3s ± 0.1s |
| TC-transcode-06 | AC-07 | 从含音频流的源提取音频并转码 | 不报错，音频输出可播放 |
| TC-transcode-07 | AC-09 | 非原生选项名混入转码调用 | `--quiet` 未被消费：banner 照常、token 在作业参数中、作业按未知选项失败；`--server <url>` 成为多余输出候选被提交前拒绝 |
| TC-transcode-08 | AC-10 | 特殊字符 | 参数完整传递未被截断，输出可播放 |
| TC-transcode-09 | AC-52,AC-04 | 与 ffmpeg 同名的单横线选项 | 输出与原生 ffmpeg 同参数一致；banner 照常出现；静默配置对照抑制 banner；无解析错误 |
| TC-transcode-10 | AC-54 | 重新附着由配置面给出作业标识 | 不提交新作业、作业列表无新增行、输出下载成功且 rc=0；参数越界时提交前拒绝并指出 token；标识只在配置文件层时不触发附着；目标已存在时默认拒绝覆盖、`-y` 覆盖、`-n` 立即失败；期限耗尽且作业仍在运行时 rc=2 且作业不被取消 |

## 4. 单测命名规范

开发单测名称使用 `<场景>__<可观察的预期结果>`（`__` 分隔场景与结果），
不带设计 / 优先级 / 工单编号，也不使用 `Acceptance`、`Integration`、
`EndToEnd`、`E2E` 这类测试类型词充当场景。其余已能表达
「场景 + 可观察结果」的既有名称保持不动，避免无审阅价值的全量改名。

本轮规范了 75 个名称：名称里带测试类型词或编号的用例，以及文件名带工单号的
`pkg/encoder/tsi2364_acceptance_test.go`（已改为
`pkg/encoder/translator_contract_test.go`）。这些用例全部是进程内单测，
原名中的 `Acceptance` / `Integration` / `EndToEnd` / `E2E` 让读者误以为它们是
运行验收或跨进程联调。

| 文件 | 原名 | 现名 |
|---|---|---|
| `pkg/encoder/tsi2364_acceptance_test.go` | `TestAcceptance_FailedCRFKeepsOriginalParam` | `TestFailedCRFConversion__keepsOriginalParamAndWarns` |
| `pkg/encoder/tsi2364_acceptance_test.go` | `TestAcceptance_EmptyCRFDoesNotProduceQuality100` | `TestEmptyCRF__producesNoQualityAndWarns` |
| `pkg/encoder/tsi2364_acceptance_test.go` | `TestAcceptance_DeclaredUnsupportedParamDropped` | `TestDeclaredUnsupportedParam__droppedWithWarning` |
| `pkg/encoder/tsi2364_acceptance_test.go` | `TestAcceptance_SVTAV1PresetOutOfRangeRejected` | `TestSVTAV1OutOfRangePreset__rejected` |
| `pkg/encoder/tsi2364_acceptance_test.go` | `TestAcceptance_SVTAV1PresetAndSpeedToNVENC` | `TestSVTAV1NumericPreset__becomesLegalNVENCPreset` |
| `pkg/encoder/tsi2364_acceptance_test.go` | `TestAcceptance_ChainPreservesSkippedParams` | `TestChainedTranslation__preservesIntermediateSkippedParam` |
| `pkg/encoder/tsi2364_acceptance_test.go` | `TestAcceptance_CrossCodecProfileNotPassedThrough` | `TestCrossCodecProfile__notPassedThrough` |
| `pkg/encoder/tsi2364_acceptance_test.go` | `TestAcceptance_SameCodecProfilePassesThrough` | `TestSameCodecProfile__passesThrough` |
| `pkg/encoder/tsi2364_acceptance_test.go` | `TestAcceptance_BadConverterRefReturnsError` | `TestUnknownConverterRef__returnsError` |
| `pkg/encoder/tsi2364_acceptance_test.go` | `TestAcceptance_RcNotInjectedWithUserQualityCarrier` | `TestUserQualityCarrier__suppressesRCInjection` |
| `pkg/encoder/translator_integration_test.go` | `TestIntegration_FullH264Translation` | `TestH264Translation__mapsAllParametersAndSuppressesRC` |
| `pkg/encoder/translator_integration_test.go` | `TestIntegration_FullHEVCTranslation` | `TestHEVCTranslation__mapsCRFPresetAndProfile` |
| `pkg/encoder/translator_integration_test.go` | `TestIntegration_VP9Translation` | `TestVP9Translation__scalesCRFToQuality` |
| `pkg/encoder/translator_integration_test.go` | `TestIntegration_AV1Translation` | `TestAV1Translation__mapsCRFPresetToNVENC` |
| `pkg/encoder/translator_integration_test.go` | `TestIntegration_ChainedTranslation` | `TestChainedTranslation__landsOnFinalTargetEncoder` |
| `pkg/encoder/translator_integration_test.go` | `TestIntegration_ValidationAndNormalization` | `TestParameterValidation__rejectsOutOfRangeAndNormalizesNames` |
| `pkg/encoder/translator_integration_test.go` | `TestIntegration_AllEncoderPairs` | `TestEveryEncoderPair__translatesToExpectedParams` |
| `pkg/encoder/translator_integration_test.go` | `TestIntegration_ErrorHandling` | `TestUnknownSourceOrShortChain__returnsError` |
| `pkg/encoder/translator_integration_test.go` | `TestIntegration_AuditTrail` | `TestTranslation__recordsAuditForEachParameter` |
| `pkg/encoder/translator_integration_test.go` | `TestIntegration_HardwareParamInjection` | `TestHardwareParamInjection__followsUserQualityCarrier` |
| `pkg/encoder/translator_integration_test.go` | `TestIntegration_SupportedTranslations` | `TestSupportedTranslations__includesLibx264AsSource` |
| `pkg/encoder/translator_integration_test.go` | `TestIntegration_StrictMode` | `TestUnknownParameter__preservedWithWarningInBothModes` |
| `pkg/encoder/rewrite/engine_integration_test.go` | `TestEndToEnd_AllScenarios` | `TestRewriteScenarios__produceExpectedEncoderAndArgs` |
| `pkg/encoder/rewrite/engine_integration_test.go` | `TestEndToEnd_Performance` | `TestRewrite__completesWithinTenMilliseconds` |
| `pkg/encoder/rewrite/engine_integration_test.go` | `TestEndToEnd_ContextCancellation` | `TestCancelledRewriteContext__returnsError` |
| `pkg/encoder/rewrite/engine_integration_test.go` | `TestEndToEnd_ConcurrentRewrites` | `TestConcurrentRewrites__succeedWithoutError` |
| `pkg/encoder/rewrite/engine_integration_test.go` | `TestEndToEnd_ComplexScenario` | `TestQSVRequestOnNVENCHost__translatesAndRewritesToNVENC` |
| `pkg/encoder/rewrite/engine_integration_test.go` | `TestEndToEnd_ParamsToFilter` | `TestVAAPIAutoHW__filtersTranslatedParamsAndKeepsUnsupported` |
| `pkg/encoder/rewrite/engine_integration_test.go` | `TestEndToEnd_ParamsToFilter_NVENC` | `TestNVENCAutoHW__filtersAllTranslatedParams` |
| `pkg/encoder/rewrite/engine_integration_test.go` | `TestRewrite_ParamFateNotification` | `TestParamFateLine__reportsEachUserParam` |
| `pkg/encoder/rewrite/engine_integration_test.go` | `TestRewrite_NoParamFateReportWithoutUserParams` | `TestNoUserParams__noParamFateLine` |
| `pkg/audit/integration_test.go` | `TestIntegrationMultipleOperations` | `TestMultipleOperationsForOneJob__allRecordedAndNotified` |
| `pkg/audit/integration_test.go` | `TestIntegrationFallback` | `TestFallbackOperation__recordsWarnAndSummary` |
| `pkg/audit/integration_test.go` | `TestIntegrationRewriteChain` | `TestRewriteChainNotification__printsExactChainLine` |
| `pkg/audit/integration_test.go` | `TestIntegrationSilentMode` | `TestSilentNotifier__suppressesOutputButKeepsRecord` |
| `pkg/audit/integration_test.go` | `TestIntegrationConcurrent` | `TestConcurrentAuditOperations__allRecorded` |
| `pkg/audit/integration_test.go` | `TestIntegrationRingBufferOverflow` | `TestRingBufferOverflow__keepsNewestRecords` |
| `pkg/audit/integration_test.go` | `TestIntegrationTimeRangeQuery` | `TestTimeRangeQuery__returnsOnlyRecordsInRange` |
| `pkg/audit/integration_test.go` | `TestIntegration` | `TestRecordAndNotify__storesAndEmitsOperation` |
| `pkg/server/auth/auth_integration_test.go` | `TestIntegration_AuthFlow` | `TestAuthMiddleware__allowsHealthButRequiresTokenElsewhere` |
| `pkg/server/auth/auth_integration_test.go` | `TestIntegration_NoAuthToken` | `TestEmptyConfiguredToken__rejectsEveryRequest` |
| `pkg/server/handlers/ratelimit_timeout_integration_test.go` | `TestIntegration_RateLimit_BasicExceeded` | `TestRateLimit__rejectsSubmissionBeyondLimit` |
| `pkg/server/handlers/ratelimit_timeout_integration_test.go` | `TestIntegration_RateLimit_ConcurrentSubmissions` | `TestConcurrentSubmissions__admitAtMostLimit` |
| `pkg/server/handlers/ratelimit_timeout_integration_test.go` | `TestIntegration_RateLimit_ReleaseSlotOnCompletion` | `TestCompletedJob__releasesRateLimitSlot` |
| `pkg/server/handlers/ratelimit_timeout_integration_test.go` | `TestIntegration_RateLimit_ReleaseSlotOnCancel` | `TestCancelledJob__releasesRateLimitSlot` |
| `pkg/server/handlers/ratelimit_timeout_integration_test.go` | `TestIntegration_RateLimit_RollbackOnFailure` | `TestRejectedSubmission__releasesRateLimitSlot` |
| `pkg/server/handlers/ratelimit_timeout_integration_test.go` | `TestIntegration_RateLimit_ProbeFailureReleasesOnlyItsOwnSlot` | `TestRejectedProbe__releasesOnlyItsOwnSlot` |
| `pkg/server/handlers/ratelimit_timeout_integration_test.go` | `TestIntegration_RateLimit_ThrottleResponse` | `TestRateLimitedSubmit__returns429WithRetryIn` |
| `pkg/server/handlers/ratelimit_timeout_integration_test.go` | `TestIntegration_Timeout_BasicDetection` | `TestTimedOutJob__rescheduledToPending` |
| `pkg/server/handlers/ratelimit_timeout_integration_test.go` | `TestIntegration_Timeout_ConcurrentTimeouts` | `TestConcurrentTimedOutJobs__allRescheduled` |
| `pkg/server/handlers/ratelimit_timeout_integration_test.go` | `TestIntegration_Timeout_NonTimedOutJobsUntouched` | `TestNonTimedOutJobs__notSelected` |
| `pkg/server/handlers/ratelimit_timeout_integration_test.go` | `TestIntegration_Timeout_MixedJobsInPool` | `TestMixedJobPool__reschedulesOnlyExpiredJob` |
| `pkg/server/handlers/ratelimit_timeout_integration_test.go` | `TestIntegration_Timeout_SchedulerDetectionAndReschedule` | `TestSchedulerTimeoutSweep__requeuesJobToWorker` |
| `pkg/server/handlers/ratelimit_timeout_integration_test.go` | `TestIntegration_Timeout_PendingJobsIgnored` | `TestPendingJob__notTimedOut` |
| `pkg/server/handlers/ratelimit_timeout_integration_test.go` | `TestIntegration_Timeout_CompletedJobsIgnored` | `TestCompletedJob__notTimedOut` |
| `pkg/server/handlers/ratelimit_timeout_integration_test.go` | `TestIntegration_Timeout_ConcurrentSchedulerAccess` | `TestConcurrentSchedulerAccess__requeuesTimedOutJobs` |
| `pkg/worker/cache_integration_test.go` | `TestCacheIntegration_MissThenHit` | `TestCache__secondRunHitsWithoutRedownload` |
| `pkg/worker/cache_integration_test.go` | `TestCacheIntegration_TTLEviction` | `TestCacheEntry__expiredAfterTTLAndReexecuted` |
| `pkg/worker/cache_integration_test.go` | `TestCacheIntegration_MultipleDifferentJobs` | `TestDifferentJobs__cacheUnderDistinctKeys` |
| `pkg/worker/cache_integration_test.go` | `TestCacheIntegration_OrderSensitivity` | `TestReorderedFlags__produceDistinctCacheKeys` |
| `pkg/worker/cache_integration_test.go` | `TestCacheIntegration_AutoHWMissThenHit` | `TestAutoHWJob__cachesUnderRewrittenEncoderKey` |
| `pkg/server/workerhealth/slow_worker_eviction_e2e_test.go` | `TestSlowWorkerEvictionE2E_ThroughputDriven` | `TestThroughputDrivenSlowWorker__evictedAndNotScheduled` |
| `pkg/server/workerhealth/slow_worker_eviction_e2e_test.go` | `TestSlowWorkerEvictionE2E_RecoveryAfterSpeedup` | `TestRecoveredThroughput__clearsEvictionAndReschedules` |
| `pkg/server/workerhealth/slow_worker_eviction_e2e_test.go` | `TestSlowWorkerEvictionE2E_IdleClusterKeepsHealthyWorker` | `TestIdleWorker__notSeededIntoMedianOrEvicted` |
| `pkg/server/workerhealth/slow_worker_eviction_e2e_test.go` | `TestSlowWorkerEvictionE2E_PoolCollapseKeepsEviction` | `TestCollapsedSamplePool__keepsExistingEviction` |
| `pkg/server/workerhealth/monitor_test.go` | `TestWorkerFailoverE2E` | `TestWorkerHeartbeatTimeout__migratesJobToLiveWorker` |
| `pkg/worker/capabilities/detector_test.go` | `TestDetector_Detect_P0P1Fields` | `TestDetectorReport__carriesRawFFmpegCapabilityText` |
| `cmd/cli/main_test.go` | `TestOutputFormat_P2Buildconf` | `TestBuildconf__printsConfigurationLines` |
| `pkg/server/handlers/security_hardening_test.go` | `TestAuthMiddlewareIntegration_RegisterRequiresToken` | `TestWorkerRegistration__requiresValidToken` |
| `pkg/worker/ffmpeg_probe_test.go` | `TestFFmpegProbe_Integration` | `TestFFmpegProbe__reportsVersionEncodersAndDecoders` |
| `pkg/cli/client/client_test.go` | `TestLargeFileUploadIntegration` | `TestChunkedUpload__acceptsLargeFile` |
| `pkg/encoder/h264_common_test.go` | `TestH264CommonMapping_Integration_WithEncoderMapping` | `TestH264CommonMapping__coversDefaultMappingEncoders` |
| `pkg/worker/progress_parser_test.go` | `TestProgressParser_ETAAvailabilityOnAcceptanceJob` | `TestProgressParser__rendersAccurateETASamplesForAcceptanceTimeline` |
| `pkg/server/handlers/ownership_guard_test.go` | `TestStaleOwnerTerminalUpdateRejectedEndToEnd` | `TestStaleWorkerTerminalUpdate__returns409AndKeepsOwner` |
| `pkg/server/handlers/starvation_sweep_e2e_test.go` | `TestStarvationSweep_SubmitThenKillWorker_EndToEnd` | `TestStarvationSweep__killedWorkerJobFailsAsWorkerCrash` |

## 5. 执行方式

```bash
# 开发单测（与 CI 同口径；CI 另跑 -race）
go vet ./...
test -z "$(gofmt -l .)"
go test -race ./...

# 运行验收：在隔离主机上逐条执行；脚本自行拉起 Server + Worker
tests/acceptance/TC-transcode-01.sh
```

`tests/acceptance` 不在 CI 中执行：它需要独占端口与进程、真实媒体文件、
以及（部分用例）GPU 节点或协议接收端，属于发布前的独立运行验收。
