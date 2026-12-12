# 测试与验收用例清单

本文件是 `rffmpeg` 现有 TC 的盘点与命名口径，判据以已合入且冻结的设计
`tsic/rffmpeg-design@8fdb5e016d3b3e457d65227f4a4572ac093ff258` 的
`docs/verification/contract-verification.md` 与 `module-verification.md` 为准。
AC / TC 编号在该设计中冻结；本仓不重排、不改写，TC 编号只在 §3 映射表里
作设计追溯，不再对应仓库脚本。

## 1. 两类用例

| 类别 | 入口 | 隔离性 | 执行者 |
|---|---|---|---|
| 开发单测（可隔离逻辑） | `go test ./...`，`*_test.go` 的 `TestXxx` | 进程内；`httptest` loopback、内存 SQLite、临时目录 | 仓库 CI（`.github/workflows/pr-check.yml`） |
| Go 集成旁证（依赖真实外部进程） | 同上 | 进程内测试，但会执行 `ffmpeg` / `ffprobe` / `sh` / `go` 等真实可执行文件；只作旁证，不替代运行验收 | 仓库 CI（固定 ffmpeg 8.1.2-4）与开发自测 |
| 运行验收（真实媒体、进程与环境） | `tests/runtime/README.md` 的操作入口（承接位置见 §3） | 独立部署的 Server + Worker、真实媒体文件、真实端口；在隔离主机按判据手工执行 | QA 独立运行；**不由 `go test` / CI 执行** |

运行验收不是单测，也不是仓库里的脚本。其单条样本或冒烟结果不能替代设计判据；
`docs/verification/` 的判据仍逐条生效。

## 2. Go 测试（`go test ./...`）

30 个包、266 个 `*_test.go`，共 1941 个 `TestXxx`。下表按包给出文件数、
用例数和外部依赖；除注明外均为进程内逻辑测试。覆盖率口径见 §2.2。

| 包 | 测试文件 | Test 数 | 外部依赖 |
|---|---:|---:|---|
| `cmd/cli` | 9 | 125 | ffmpeg/ffprobe |
| `cmd/server` | 7 | 23 | 无 |
| `cmd/worker` | 2 | 23 | 无 |
| `pkg/addrpolicy` | 1 | 6 | 无 |
| `pkg/audit` | 3 | 34 | 无 |
| `pkg/cli/args` | 4 | 30 | 无 |
| `pkg/cli/client` | 23 | 125 | 无 |
| `pkg/cli/config` | 1 | 8 | 无 |
| `pkg/config` | 2 | 36 | 无 |
| `pkg/encoder` | 10 | 181 | 无 |
| `pkg/encoder/rewrite` | 11 | 79 | 无 |
| `pkg/ffmpegopts` | 3 | 9 | ffmpeg/ffprobe |
| `pkg/jobargs` | 1 | 4 | 无 |
| `pkg/pathutil` | 2 | 8 | 无 |
| `pkg/protocol` | 2 | 39 | 无 |
| `pkg/server/accesslog` | 1 | 5 | 无 |
| `pkg/server/auth` | 3 | 20 | 无 |
| `pkg/server/db` | 21 | 163 | 无 |
| `pkg/server/handlers` | 35 | 213 | 无 |
| `pkg/server/ratelimit` | 2 | 8 | 无 |
| `pkg/server/scheduler` | 11 | 50 | 无 |
| `pkg/server/storage` | 3 | 28 | 无 |
| `pkg/server/transport` | 1 | 8 | 无 |
| `pkg/server/websocket` | 7 | 18 | 无 |
| `pkg/server/workerhealth` | 13 | 73 | 无 |
| `pkg/tls` | 4 | 64 | 无 |
| `pkg/worker` | 77 | 460 | ffmpeg/ffprobe、POSIX sh、go 工具链、sudo/loop 设备（缺失时跳过） |
| `pkg/worker/capabilities` | 1 | 23 | 无 |
| `pkg/worker/gpu` | 5 | 53 | POSIX sh；`nvidia-smi` 存在与否改变分支 |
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

§2.1 的文件是可执行的集成旁证，不等于单测覆盖率口径内的用例：口径由
`scripts/unit-profile-skip.txt` 逐项列出（见 §2.2），只排除真正调用真实
ffmpeg/ffprobe、真实媒体、宿主硬件或编译型辅助二进制的用例；只做夹具语法校验
（`sh -n`）或用脚本夹具冒充外部进程的用例仍算单测，外部行为已由替身替换。

### 2.2 单测覆盖率口径（冻结）

父单要求每个实现仓单测覆盖率 ≥80%。本仓的口径只计**隔离单测**，同时保留全模块
生产分母；本地与 CI 共用唯一入口：

```bash
./scripts/check-coverage.sh   # 本地与 CI 的 coverage job，唯一正式入口
```

脚本内部：按 `scripts/unit-profile-skip.txt` 生成 `-skip` 正则，用
`-coverpkg=./...` 对全模块做一次插桩运行、固定写 `coverage.out`，再按原始语句数
裁决。筛选和插桩都封装在脚本里，不提供可复制的不完整“等价命令”。

- **单测筛选**：`scripts/unit-profile-skip.txt` 逐项列出依赖真实 ffmpeg/ffprobe、
  真实媒体、宿主硬件（`/dev/dri`、`nvidia-smi`、真实 `/sys`）、`/proc` 与内核调度、
  sudo/loop 或编译型辅助二进制的用例（含 §2.1 的集成旁证与少量外调真实探测的
  cache 用例）。覆盖率运行按名单跳过，这些用例仍在 `check` job 的
  `go test -race ./...` 中独立执行。名单在运行前用 `go test -list` 校验：用例被
  改名或删除而名单未同步时门禁直接失败，不会静默放宽口径。
- **替身守卫**：脚本把 `ffmpeg`/`ffprobe` 换成会记录调用并固定失败的默认桩，并设置
  `RFFMPEG_UNIT_PROFILE=1`；`pkg/worker` 的共用测试夹具在该标记下给输入时长探测
  装上固定 `ffprobe`、给 GPU 指标采样（含作业收尾的隐式心跳）装上固定
  `nvidia-smi`，采样在 NVIDIA 分支即返回，不解析宿主工具也不读
  `/sys/class/drm`；超时专测再用 `intel_gpu_top` 桩隔离回退。能力探测同样不碰宿主：
  `pkg/worker/capabilities` 的用例通过 `GPUDetector` 注入固定设备列表，`cmd/worker`
  的 `detectCapabilities` 接受显式 GPU 源（生产路径仍传 `gpu.NewDetector()`），测试
  传固定空列表。其余用例若意外落到默认桩，门禁以 2 退出并打印调用参数——即使
  `go test` 本身为绿。
- **隔离验证**：`RFFMPEG_UNIT_PROFILE=1 strace -f -e trace=execve,openat go test
  -skip "$(paste -sd'|' scripts/unit-profile-skip.txt ...)" ./cmd/worker
  ./pkg/worker/capabilities ./pkg/worker/gpu` 与全 profile 的同一 `strace` 运行中，
  宿主 `/dev/dri`、`/dev/nvidia*`、`/sys/class/drm` 的打开次数均为 0，`nvidia-smi`
  只执行夹具目录下的替身。
- **分母**：一次 `-coverpkg=./...` 运行插桩全模块；跳过用例只减少命中，不删除
  语句，零命中的生产语句仍计入。除此之外无手工排除：`_test.go` 由 Go 工具链排除，
  第三方依赖不在 `./...` 内，生成代码 `pkg/ffmpegopts/muxers_gen.go` 与测试支撑包
  `pkg/server/db/dbtest` 计入。
- **裁决**：用原始语句数比较（`covered*100 >= floor*total`），不用 `%.2f` 舍入值；
  `COVERAGE_MIN` 覆盖阈值（默认 80），非数字直接拒绝。`--compare COVERED TOTAL`
  用同一比较复现边界：恰好 80% 通过；显示为 `80.00%` 但原始比例不足时失败。
- **报告**：profile 固定写 `coverage.out`，`make test-coverage` 用同一个 `$(GO)`
  读取该文件并渲染 HTML，不会渲染上一次运行的旧 profile。
- **基线**（迁移①合入后 `ffb2828`，同一夹具/名单/工具链/命令；基线代码不含本单新增
  单测，按同一隔离规则重测）：12828/16832 = 76.21%，低于门槛。
- **整改后**（同一夹具/名单/工具链/命令）：13771/16832 = 81.81%。分母为全模块
  16832，零命中语句计入；比原 82% 低的部分来自能力探测改走注入后不再命中宿主分支，
  以及并发分支（`wait.go`、`pushrelay.go`、`stdout_batcher.go`）的少量时序浮动。

## 3. 验收用例：旧项 → AC/C → 单测映射

74 条设计 TC 的旧运行验收脚本已在 TSI-5130 清理：`tests/acceptance/` 整目录
（74 个 `TC*.sh`、`_env.sh`、`_push_env.sh`、`push_fixtures.py`、
`_eta_drift_ffmpeg.sh`、testdata）已删除，仓库不再提供按 TC 编号命名的脚本入口。
本表是这些 TC 在实现仓的唯一映射：能在进程内判定的判据落到 `go test`；需要真实
媒体、GPU 拓扑、真实协议族或真实壁钟的判据保留独立运行验收，形态列为
`保留运行验收`，由 `tests/runtime/README.md` 提供可执行的手工入口与夹具。

保留运行验收的承接位置：

- **判据**：冻结设计 `docs/03-acceptance.md` 的 TC 条目，以及该 TC 在
  `docs/verification/contract-verification.md` / `module-verification.md` 的
  可观察判据和 `docs/verification/criteria.md` 的 AC。编号只在设计中维护。
- **入口**：`tests/runtime/README.md` 按场景组给出启动前提、操作步骤、所需夹具和
  取证位置；共享启动与媒体辅助在 `tests/runtime/env.sh`，推送协议接收端在
  `tests/runtime/push_env.sh` 与 `push_fixtures.py`，ETA 漂移替身在
  `tests/runtime/eta_drift_ffmpeg.sh`。仓库不再有按编号命名的逐用例脚本。
- **执行**：QA 在隔离主机按入口操作；每行末列写明该行需要的真实条件（真实媒体、
  可编码 `/dev/dri` 拓扑、真实接收端或真实计时）。用户可见的端到端部分另按
  `docs/verification/uat.md` 的场景复验。
- **取证**：命令、Server/Worker 日志、job JSON、`ffprobe` 输出与接收端日志附到
  QA 验收报告；运行时设 `RFFMPEG_KEEP_TMP=1` 保留当轮目录。不能用单测或
  Go 旁证代替该行。

- **形态**：`等价单测` / `新增单测` = 该行全部冻结判据由进程内具名单测承载；
  `保留运行验收` = 至少一条判据需真实媒体/GPU 拓扑/真实协议/真实壁钟才能判定，
  其可隔离分支仍列单测，保留运行验收的原因与真实进程旁证写在最后一列。
- **Go 集成旁证** = 会执行真实 `ffmpeg`/`ffprobe`/外部进程的 Go 测试（§2.1）。
  它只证明真实工具面上的旁支行为，不能替代该行的保留运行验收。
- 单测名遵循 §4 的 `<场景>__<可观察的预期结果>`；表内定位为
  `文件::TestName`，路径相对实现仓根。
- 旧项到 AC/C 的对应沿用同一冻结锚点 `8fdb5e01` 的
  `docs/verification/contract-verification.md` 与 `module-verification.md`；不改编号。
- TSI-5066 边界：TC-error-11/12 的 AC-51 分支由 `pkg/cli/args` 与 `cmd/cli` 的
  具名单测承载；旧脚本 helper 的修复不再进入本仓。

| 旧项 | AC / C | 形态 | 可隔离单测（文件::测试名） | Go 集成旁证 / 保留运行验收原因 |
|---|---|---|---|---|
| TC-transcode-01 | AC-01..04 | 保留运行验收 | `pkg/cli/client/client_test.go::TestUploadFile`<br>`pkg/cli/client/progress_line_test.go::TestRenderProgressLine`<br>`pkg/worker/progress_parser_test.go::TestProgressParser_ParseLine` | Go 集成旁证：`pkg/ffmpegopts/consensus_test.go::TestConsensusWithNativeFFmpeg`（选项元数对照）、`pkg/worker/streaming_mp4_real_e2e_test.go::TestProcessJob_StreamingMp4RealFFmpeg`（真实媒体转码）。保留运行验收：同参数产物按 `cmp` 与原生产物对照（非逐像素） |
| TC-transcode-02 | AC-05 | 保留运行验收 | `pkg/cli/args/parser_test.go::TestParseBasicInput`<br>`pkg/jobargs/jobargs_test.go::TestCheckSubmission` | 双输入流合并与 shortest 时长需真实媒体 |
| TC-transcode-03 | AC-06 | 保留运行验收 | `pkg/cli/args/parser_test.go::TestParseAllArgsPreserved`<br>`pkg/jobargs/jobargs_test.go::TestCheckStructuredBoundaries`<br>`pkg/encoder/rewrite/engine_vaapi_test.go::TestRewriteVAAPIExtendsUserFilter` | 滤镜链分辨率与 drawtext 像素结果需真实媒体 |
| TC-transcode-04 | AC-07 | 保留运行验收 | `pkg/cli/args/parser_test.go::TestParseAllArgsPreserved`<br>`pkg/encoder/translator_integration_test.go::TestHEVCTranslation__mapsCRFPresetAndProfile`<br>`pkg/worker/rewrite_adapter_test.go::TestRewriteAdapter_ParseEncoderParamsFromArgs` | 编码器与质量选项按请求生效需真实编码 |
| TC-transcode-05 | AC-08 | 保留运行验收 | `pkg/cli/args/parser_test.go::TestParseNegativeOptionValue`<br>`pkg/worker/progress_parser_test.go::TestParseSeekWindow` | `-ss`/`-t` 输出时长 3s±0.1s 需真实裁剪 |
| TC-transcode-06 | AC-07 | 保留运行验收 | `pkg/encoder/rewrite/videoencoder_test.go::TestHasNoVideoOutput`<br>`pkg/encoder/rewrite/outputformat_test.go::TestEngineContainerTarget`<br>`pkg/worker/rewrite_adapter_test.go::TestRewriteAdapter_RewriteArgs` | 音频输出可播放需真实媒体 |
| TC-transcode-07 | AC-09、F2 | 保留运行验收 | `pkg/cli/args/parser_test.go::TestParsePrivateOptionNamesStayInArgs`<br>`pkg/cli/args/parser_test.go::TestParseRejectsMultipleOutputs`<br>`cmd/cli/parseargs_test.go::TestParseArgs_FormerPrivateOptionsPassThrough`<br>`pkg/jobargs/jobargs_test.go::TestDoubleDashToken__doesNotConsumeFollowingOption` | 保留运行验收：让 ffmpeg 按未知选项失败，并核对 banner 与 token 旁证 |
| TC-transcode-08 | AC-10 | 保留运行验收 | `pkg/cli/args/parser_test.go::TestParseSpecialCharacterArgs__preserveEveryTokenVerbatim` | 参数向量完整传递由单测承载；保留运行验收：真实产物可播放 |
| TC-transcode-09 | AC-52、AC-04 | 保留运行验收 | `cmd/cli/parseargs_test.go::TestParseArgs_CapabilityNames`<br>`cmd/cli/main_test.go::TestRun_QuietSuppressesBannerOnRateLimit` | Go 集成旁证：`pkg/ffmpegopts/consensus_test.go::TestConsensusWithNativeFFmpeg`（真实 ffmpeg 选项面）。保留运行验收：同参数产物与原生一致 |
| TC-transcode-10 | AC-54 | 等价单测 | `cmd/cli/main_test.go::TestRunResume_DownloadsCompletedJob`<br>`cmd/cli/main_test.go::TestRunResume_WaitsForRunningJob`<br>`cmd/cli/main_test.go::TestRunResume_OverwriteRefusalPrecedesWait`<br>`cmd/cli/main_test.go::TestEnforceOverwritePolicy`<br>`cmd/cli/parseargs_test.go::TestParseArgs_JobIDFromEnvironmentOnly` | rc=2 期限分支见 `cmd/cli/main_test.go::TestRunResume_GiveUpDetaches`；job id 只从环境变量进入，配置层无该字段、不触发附着 |
| TC-error-01 | AC-11 | 等价单测 | `pkg/cli/args/parser_test.go::TestValidateFileExists` | 错误文本含文件名；无 panic/卡死由解析期退出承载 |
| TC-error-02 | AC-12 | 等价单测 | `pkg/cli/args/parser_test.go::TestParseMissingValue`<br>`cmd/cli/main_test.go::TestRun_NoArgsReturnsError` | ffmpeg 风格提示，无 panic |
| TC-error-03 | AC-13 | 等价单测 | `pkg/server/handlers/submit_failure_copy_test.go::TestSubmitFailureCopy_EncoderUnavailable`<br>`pkg/server/handlers/handlers_test.go::TestSubmitJobUnknownEncoderPersistedAsUnavailable`<br>`cmd/cli/main_test.go::TestReportTerminalJob_FailedOther` | 200 + 作业行落 `ENCODER_UNAVAILABLE`；CLI 终态失败 |
| TC-error-04 | AC-14 | 等价单测 | `cmd/cli/main_test.go::TestRun_NoArgsReturnsError`<br>`cmd/cli/parseargs_test.go::TestParseArgs_NoArgs` | 空调用打印与 `-h` 相同的帮助 |
| TC-error-05 | AC-15 | 等价单测 | `pkg/cli/client/health_probe_test.go::TestHealthCheckDoesNotRetryRefusedConnection`<br>`pkg/cli/client/health_probe_test.go::TestHealthCheckGivesUpAfterRetryBudget`<br>`pkg/cli/client/health_probe_test.go::TestHealthCheckRetriesStalledProbe` | 3s 壁钟是预算参数的运行口径；单测断言有界失败而非挂死 |
| TC-error-06 | AC-16 | 等价单测 | `pkg/server/handlers/submit_failure_copy_test.go::TestSubmitFailureCopy_NoWorkerAvailable`<br>`pkg/server/handlers/handlers_test.go::TestSubmitJobNoWorkerAvailable`<br>`cmd/cli/main_test.go::TestExtendWaitForNoWorkerDeadline` | 秒级失败、逐字文案、无新增作业行 |
| TC-error-07 | AC-17 | 保留运行验收 | `pkg/server/handlers/starvation_sweep_e2e_test.go::TestStarvationSweep__killedWorkerJobFailsAsWorkerCrash`<br>`pkg/server/workerhealth/monitor_test.go::TestMonitorHeartbeatTimeout`<br>`cmd/cli/main_test.go::TestWaitForJobLoop_ExtendsOnceAfterWorkerRevert` | 保留运行验收：`(120s,150s]` 边界与 300s 壁钟需真实计时 |
| TC-error-08 | AC-18、F7 | 等价单测 | `pkg/worker/lifecycle_test.go::TestProcessJob_PanicReportedWorkerSurvives`<br>`pkg/worker/failure_classify_test.go::TestClassifyFailureSignalDeath`<br>`pkg/worker/direct_output_atomic_test.go::TestProcessJob_DirectOutputFailureLeavesNoPartialOutput`<br>`pkg/cli/client/download_test.go::TestDownloadOutput_AbortedTransferLeavesNoPartialTarget` | 进程崩溃注入；不留下半成品 |
| TC-error-09 | AC-19 | 等价单测 | `pkg/server/handlers/ac19_submissions_test.go::TestTenConcurrentSubmissions__eachAcceptedJobReachesCompleted`<br>`pkg/server/handlers/ratelimit_timeout_integration_test.go::TestConcurrentSubmissions__admitAtMostLimit` | 逐项追踪十个接受的 job id 到各自 completed；限流计数只作并发旁证 |
| TC-error-10 | AC-20 | 保留运行验收 | `pkg/server/db/recovery_integration_test.go::TestServerRestartRecovery_FullFlow`<br>`pkg/server/db/recovery_integration_test.go::TestServerRestartRecovery_WithStreamingJobs`<br>`pkg/worker/cache_hit_stream_test.go::TestCacheHitStreamsStderrNotice`<br>`pkg/worker/progress_parser_test.go::TestProgressParser_ParseLine` | 真实 Server/Worker 重启与完整重编需运行验收 |
| TC-error-11 | AC-51 | 新增单测 | `pkg/cli/args/parser_test.go::TestParseBasicInput`<br>`pkg/cli/args/parser_test.go::TestParseOutputBeforeExplicitInput`<br>`pkg/cli/args/parser_test.go::TestParseRejectsInvocationWithoutInput`<br>`pkg/cli/args/parser_test.go::TestParseRejectsMultipleOutputs`<br>`cmd/cli/transcode_result_test.go::TestRunSingleOutput__downloadsToSelectedTarget`<br>`cmd/cli/main_test.go::TestRunExtraPositional__refusesBeforeContactingServer`<br>`cmd/cli/main_test.go::TestRunMissingInput__refusesBeforeContactingServer` | 成功分支断言选定目标收到产物；拒绝分支同次断言单行 stderr、零请求、不写文件 |
| TC-error-12 | AC-51 | 新增单测 | `pkg/cli/args/parser_test.go::TestParseRejectsInvocationWithoutInput`<br>`cmd/cli/main_test.go::TestRunMissingInput__refusesBeforeContactingServer` | 拒绝分支含裸位置参数与 `-c:v` 无 `-i` 两种调用；stderr 含 `-i` 修复指引、零请求、不写文件 |
| TC-encoder-01 | AC-21、F3 | 等价单测 | `pkg/worker/rewrite_adapter_test.go::TestRewriteAdapter_CapabilitiesSummaryMarksReportedHardware`<br>`pkg/worker/rewrite_chain_stream_test.go::TestStderrBatcherCarriesRewriteChainLine`<br>`pkg/encoder/rewrite/outputformat_test.go::TestEngineContainerTarget` | 自动选择行与能力行；目标族由容器判定 |
| TC-encoder-02 | AC-22、F6 | 等价单测 | `pkg/worker/encoder_fallback_test.go::TestEncoderFallback_IsCrossFormatFallback`<br>`pkg/worker/encoder_fallback_test.go::TestEncoderFallback_CrossFormatChainEntryRefused`<br>`pkg/server/scheduler/scheduler_test.go::TestSchedulerEncoderFallbackDifferentCodecFamily`<br>`pkg/worker/rewrite_adapter_test.go::TestRewriteAdapter_EncoderSpellingFallback` | 同族降级、跨格式拒绝 |
| TC-encoder-03 | AC-23、F4 | 等价单测 | `pkg/worker/rewrite_adapter_test.go::TestRewriteAdapter_AutoHWUpgradeReportsParamFate`<br>`pkg/worker/rewrite_adapter_test.go::TestRewriteAdapter_ShouldRewrite`<br>`pkg/encoder/rewrite/classifier_test.go::TestScenarioClassifier_SelectTargetEncoder` | 升级开关两侧 |
| TC-encoder-04 | AC-24 | 等价单测 | `pkg/encoder/rewrite/engine_integration_test.go::TestParamFateLine__reportsEachUserParam`<br>`pkg/encoder/rewrite/engine_integration_test.go::TestNoUserParams__noParamFateLine`<br>`pkg/worker/rewrite_adapter_test.go::TestRewriteAdapter_ParamFateNamesUserParams`<br>`pkg/encoder/translator_integration_test.go::TestH264Translation__mapsAllParametersAndSuppressesRC` | `-crf`/`-preset` 映射与参数去向行 |
| TC-encoder-05 | AC-25 | 等价单测 | `pkg/worker/capabilities/detector_test.go::TestDetector_Detect_DropsUnprovenHardware`<br>`pkg/worker/capabilities/detector_test.go::TestFilterProvenEncoders`<br>`pkg/worker/rewrite_adapter_test.go::TestRewriteAdapter_CapabilitiesSummaryMarksReportedHardware`<br>`pkg/server/handlers/handlers_test.go::TestRegisterWorker_DerivesVideoEncoders` | 仅通过者列为可用；`[HW]` 只在能力摘要 |
| TC-encoder-06 | AC-21 | 保留运行验收 | `pkg/encoder/rewrite/videoencoder_test.go::TestHasNoVideoOutput`<br>`pkg/encoder/rewrite/outputformat_test.go::TestEngineContainerTarget`<br>`pkg/worker/rewrite_adapter_test.go::TestRewriteAdapter_RewriteArgs` | 三种无视频输出需真实 ffprobe 确认无视频流 |
| TC-encoder-07 | AC-23 | 保留运行验收 | `pkg/worker/rewrite_adapter_test.go::TestRewriteAdapter_ExplicitEncoderSpellings`<br>`pkg/worker/rewrite_adapter_test.go::TestRewriteAdapter_ParseEncoderFromArgs`<br>`pkg/encoder/rewrite/videoencoder_test.go::TestParseVideoEncoderFlags`<br>`pkg/encoder/rewrite/videoencoder_test.go::TestReplacePrimaryVideoEncoderCopyGuard` | 输出编码器为请求值需真实 ffprobe |
| TC-encoder-08 | AC-21 | 保留运行验收 | `pkg/encoder/rewrite/outputformat_test.go::TestEngineContainerTarget`<br>`pkg/encoder/rewrite/outputformat_test.go::TestOutputFormat` | 目标族不可判定时按 ffmpeg 默认完成需真实执行 |
| TC-encoder-09 | AC-23 | 保留运行验收 | `pkg/worker/rewrite_adapter_test.go::TestRewriteAdapter_RewriteArgs_InlineCodecForm`<br>`pkg/encoder/rewrite/videoencoder_test.go::TestHasInlineVideoEncoderSyntax`<br>`pkg/encoder/rewrite/engine_test.go::TestEngineCoordinator_BuildRewrittenArgs` | `=` 写法原样执行、ffmpeg 报错 rc≠0 需真实执行 |
| TC-encoder-10 | AC-65、C-143 | 保留运行验收 | `pkg/worker/capabilities/detector_test.go::TestDetector_Detect_ReportsOnlyProvenVAAPINode`<br>`pkg/worker/capabilities/detector_test.go::TestProbeEncodersOrdersAndBindsProof`<br>`pkg/encoder/rewrite/injector_test.go::TestDefaultDeviceSelectorUsesProvenPath` | 多 `/dev/dri` 拓扑与真实产物解码 |
| TC-encoder-11 | AC-65、C-143 | 保留运行验收 | `pkg/worker/capabilities/detector_test.go::TestProbeCandidatesVAAPICoversEveryAccessibleDRMNode`<br>`pkg/worker/capabilities/detector_test.go::TestProbeEncodersOrdersAndBindsProof`<br>`pkg/encoder/rewrite/injector_test.go::TestHardwareInjectorUsesProvenVAAPIPath` | 双节点均可用时的字节序优先路径需真实 VAAPI |
| TC-encoder-12 | AC-66、C-145 | 保留运行验收 | `pkg/encoder/rewrite/classifier_test.go::TestUnavailableVulkanFallsBackToSoftware`<br>`pkg/worker/retry_executor_test.go::TestPlanEncodingRetry_ConfirmedUnavailableSwitchesFamily`<br>`pkg/worker/attempt_notify_test.go::TestAttemptNotifierRecordsEveryAttempt` | 全节点 VAAPI 不可用与首轮前回退需真实拓扑 |
| TC-encoder-13 | AC-67、C-144 | 等价单测 | `pkg/worker/capabilities/detector_test.go::TestProbeEncodersExpiredBudgetStartsNothing`<br>`pkg/worker/capabilities/detector_test.go::TestProbeResultClassification`<br>`pkg/worker/capabilities/detector_test.go::TestProbeEncodersLogsEveryEvent` | 预算耗尽/失败记录由替身探测断言 |
| TC-encoder-14 | AC-68、C-146、F4 | 等价单测 | `pkg/worker/retry_executor_test.go::TestPlanEncodingRetry_UserSelectedEncoderIsKept`<br>`pkg/worker/retry_executor_test.go::TestPlanEncodingRetry_KeepsUserDevice`<br>`pkg/worker/encoding_retry_test.go::TestEncodingRetry_NoPlanStartsNoProcess`<br>`pkg/worker/failure_classify_test.go::TestClassifyFailureDiskFull` | 保留用户选择；DISK_FULL 不重试 |
| TC-encoder-15 | AC-68、C-146 | 等价单测 | `pkg/worker/retry_executor_test.go::TestPlanEncodingRetry_AutoSelectedInitFailureUsesSameFamily`<br>`pkg/worker/encoding_retry_test.go::TestEncodingRetry_SwitchesFamilyExactlyOnce`<br>`pkg/worker/attempt_notify_test.go::TestAttemptNotifierRecordsEveryAttempt` | 同族重试仅一次、通知在首轮失败后 |
| TC-datachan-01 | AC-32 | 保留运行验收 | `cmd/cli/remote_input_test.go::TestRunRemoteInput__skipsUploadAndKeepsTokenOutOfStderr`<br>`pkg/worker/data_channel_test.go::TestClient_DownloadInput_HTTPRemote`<br>`pkg/worker/data_channel_test.go::TestClient_DownloadInput_RemoteURL_InputAuthHeader`<br>`pkg/worker/trust_boundary_test.go::TestDownloadedInputLandingNameIsPositional` | 保留运行验收：真实拉取与 ffprobe 时长 |
| TC-datachan-02 | AC-33 | 等价单测 | `pkg/worker/report_input_unreachable_test.go::TestReportInputDownloadFailureFriendlyMessage`<br>`pkg/worker/report_input_unreachable_test.go::TestReportInputDownloadFailureServerFileKeepsRawMessage`<br>`pkg/worker/failure_classify_test.go::TestClassifyInputDownloadFailure` | 终态分类 `INPUT_UNREACHABLE` |
| TC-datachan-03 | AC-34 | 保留运行验收 | `pkg/worker/streaming_mp4_e2e_test.go::TestProcessJob_StreamingMp4SingleOutputDash`<br>`pkg/worker/streaming_mp4_real_e2e_test.go::TestProcessJob_StreamingMp4RealFFmpeg`<br>`pkg/worker/data_channel_test.go::TestClient_SendStdoutChunk_BinaryIntegrity`<br>`pkg/worker/streaming_cancel_test.go::TestStreamingCancelWatch_CancelsOnServerCancel`<br>`pkg/worker/lifecycle_test.go::TestExecutor_ProcessGroupKill` | 实时回流与中断后 15s 内无子进程需运行验收 |
| TC-datachan-04 | AC-35 | 等价单测 | `pkg/cli/args/streaming_test.go::TestStreamingOutputError`<br>`pkg/cli/args/streaming_test.go::TestValidateStreamingOutputFormat`<br>`pkg/cli/args/streaming_test.go::TestStreamingOutputErrorOffersOnlyPositionalOutput` | 提交前拒绝两侧；可流式容器不误拒 |
| TC-datachan-05 | AC-36 | 等价单测 | `pkg/worker/cache_integration_test.go::TestCache__secondRunHitsWithoutRedownload`<br>`pkg/worker/cache_integration_test.go::TestDifferentJobs__cacheUnderDistinctKeys`<br>`pkg/worker/cache_integration_test.go::TestReorderedFlags__produceDistinctCacheKeys`<br>`pkg/worker/cache_hit_stream_test.go::TestCacheHitStreamsStderrNotice` | 二次命中行与参数隔离 |
| TC-datachan-06 | AC-37 | 等价单测 | `pkg/worker/cache_test.go::TestCacheTTLExpiration`<br>`pkg/worker/cache_hardening_test.go::TestEvictExpiredUsesPerEntryTTL`<br>`pkg/worker/cache_test.go::TestCachePutTriggersLRUEviction`<br>`pkg/worker/cache_test.go::TestCacheLRUEviction` | TTL/LRU 与体积上限 |
| TC-datachan-07 | AC-46 | 保留运行验收 | `pkg/server/handlers/chunk_upload_test.go::TestCompleteChunkUpload_ConcurrentAssemblesOnce`<br>`pkg/server/handlers/chunk_upload_test.go::TestCompleteChunkUpload_ChecksumMismatchLeavesNoFile`<br>`pkg/server/storage/chunk_storage_test.go::TestAssembleChunks`<br>`pkg/cli/client/client_test.go::TestUploadFileChunked` | >100MiB 上传+转码 E2E 需运行验收 |
| TC-observability-01 | AC-38 | 新增单测 | `pkg/server/handlers/probe_contract_test.go::TestProbeResponse__injectsRffmpegMetadataAndKeepsStreams` | 完整比较 `format`/`streams`；产物已上传但未终态时不得返回；终态后 1s 内返回 |
| TC-observability-02 | AC-39 | 新增单测 | `pkg/cli/client/client_test.go::TestProbeRejectionKeepsClassificationCode`<br>`cmd/cli/probe_rejection_test.go::TestRunProbeRejection__workerUnavailablePrintsOneVerbatimLine`<br>`pkg/server/handlers/probe_contract_test.go::TestProbeNoLiveWorker__returns503WithoutJobRow`<br>`pkg/server/handlers/probe_contract_test.go::TestProbeInvalidInput__returns400WithoutCreatingJobRow` | 合法输入 + 无存活 Worker：503、rc≠0、逐字单行、Server 无 probe 行；400 分支只作 AC-50 旁证 |
| TC-observability-03 | AC-40 | 保留运行验收 | `pkg/server/handlers/progress_monotonic_test.go::TestJobProgressNeverRegresses`<br>`pkg/worker/progress_parser_test.go::TestProgressRouter_ProgressNeverRegresses`<br>`pkg/worker/progress_parser_test.go::TestProgressParser_ETACertifiedWithinTolerance`<br>`pkg/worker/progress_parser_test.go::TestProgressParser_StepBetweenRenderedRowsRendersNa`<br>`pkg/worker/progress_parser_test.go::TestProgressParser_SparseSamplesNotCertified`<br>`pkg/worker/progress_parser_test.go::TestProgressParser__rendersAccurateETASamplesForAcceptanceTimeline`<br>`pkg/worker/progress_parser_test.go::TestProgressRouter_SendFinal`<br>`pkg/cli/client/progress_line_test.go::TestRenderProgressLine` | 保留运行验收：真实日志的末条 100%、缺口行与每行恒在；ETA 误差/阶跃/样本不足已由模拟时间线单测承载 |
| TC-observability-04 | AC-41 | 新增单测 | `pkg/server/handlers/worker_health_contract_test.go::TestWorkerHealth__emitsEveryFixedKeyAndTopLevelLastHeartbeat`<br>`pkg/server/handlers/handlers_test.go::TestWorkerHealthInListResponse` | 注册态与活跃心跳应答各自独立解码；两次都断言完整键集合与顶层 `last_heartbeat` |
| TC-observability-05 | AC-42 | 等价单测 | `pkg/worker/failure_classify_test.go::TestClassifyFailure`<br>`pkg/worker/failure_classify_test.go::TestFailureType_Retryable`<br>`pkg/worker/failure_matrix_e2e_test.go::TestFailureClassificationMatrixCoversAllTypes`<br>`pkg/server/handlers/handlers_test.go::TestUpdateJobFailureTypeAllEnumsAccepted`<br>`pkg/server/handlers/starvation_sweep_e2e_test.go::TestStarvationSweep__killedWorkerJobFailsAsWorkerCrash`<br>`pkg/server/db/db_test.go::TestFailureTypeRetryablePersisted` | 9 类分类与 retryable 全表；`WORKER_CRASH` 两分支 |
| TC-observability-06 | AC-50 | 新增单测 | `pkg/server/handlers/input_exists_test.go::TestClassifyProbeInput`<br>`pkg/server/handlers/input_exists_test.go::TestClassifyProbeInputUndeclaredSpace`<br>`pkg/server/handlers/probe_contract_test.go::TestProbeInvalidInput__returns400WithoutCreatingJobRow`<br>`pkg/server/handlers/probe_contract_test.go::TestProbeFailure__reportsProbeFailedAndKeepsOneFailedRow`<br>`pkg/server/handlers/handlers_test.go::TestProbeURLWithDotDotPassesValidation` | 根内本地 `..`、相对、根外、非 http(s) 均 400 且行数不变；URL 的 `..` 为应放行对照；缺失直传路径 500 `probe_failed` 一条失败行 |
| TC-security-01 | AC-26 | 等价单测 | `pkg/server/auth/auth_test.go::TestMiddleware_NoToken`<br>`pkg/server/auth/auth_test.go::TestMiddleware_MissingAuthHeader`<br>`pkg/server/auth/auth_integration_test.go::TestEmptyConfiguredToken__rejectsEveryRequest`<br>`pkg/server/handlers/auth_handler_test.go::TestSubmitJob_RejectsUnauthenticated` | 401 且不回退本地执行 |
| TC-security-02 | AC-27 | 等价单测 | `pkg/server/auth/auth_test.go::TestMiddleware_InvalidToken`<br>`pkg/server/auth/auth_test.go::TestMiddleware_HealthInvalidCredential`<br>`pkg/cli/client/client_test.go::TestUploadFileAuthRejected` | 401 且提示明确 |
| TC-security-03 | AC-28 | 新增单测 | `cmd/cli/diaglog_test.go::TestRedactSecrets`<br>`cmd/cli/diaglog_token_test.go::TestPreSubmitFailureLog__existsWithoutToken`<br>`cmd/cli/remote_input_test.go::TestRunRemoteInput__skipsUploadAndKeepsTokenOutOfStderr`<br>`pkg/cli/client/token_scope_test.go::TestSubmitJob__sendsTokenOnlyInAuthorizationHeader`<br>`pkg/server/handlers/token_job_object_test.go::TestSubmitJob__persistedJobObjectCarriesNoToken` | 实际作业行与 API 不含令牌；提交前失败生成诊断文件且脱敏；banner/stderr/请求体不含令牌 |
| TC-security-04 | AC-29 | 新增单测 | `pkg/server/handlers/ratelimit_timeout_integration_test.go::TestRateLimit__rejectsSubmissionBeyondLimit`<br>`pkg/server/handlers/ratelimit_timeout_integration_test.go::TestRateLimitedSubmit__returns429WithRetryIn`<br>`pkg/server/handlers/rate_limit_no_row_test.go::TestRateLimitedSubmit__createsNoJobRow`<br>`pkg/server/handlers/submit_failure_copy_test.go::TestSubmitFailureCopy_RateLimitExceeded`<br>`pkg/cli/client/submit_retry_test.go::TestSubmitJobWithOptions_NoRetryByDefault` | 超限不排队、不创建 |
| TC-security-05 | AC-30 | 保留运行验收 | `pkg/cli/client/submit_retry_test.go::TestSubmitJobWithOptions_RetriesRateLimit`<br>`pkg/cli/client/submit_retry_test.go::TestSubmitJobWithOptions_RetriesSubmitConflict`<br>`pkg/cli/client/submit_retry_test.go::TestSubmitJobWithOptions_RetryExhausted` | 13 个并发 CLI 进程与静默重投需运行验收 |
| TC-security-06 | AC-31 | 保留运行验收 | `pkg/worker/timeout_budget_test.go::TestProcessJob_ShortTimeoutReachesFFmpegAndClassifiesTimeout`<br>`pkg/worker/timeout_budget_test.go::TestProcessJob_RetryTimeoutClassifiedAsTimeout`<br>`pkg/worker/direct_output_atomic_test.go::TestProcessJob_DirectOutputTimeoutLeavesNoPartialOutput`<br>`pkg/cli/client/client_test.go::TestSubmitJobTimeoutSentAsDuration` | 真实 1080p 编码壁钟与进程树需运行验收 |
| TC-security-07 | AC-49 | 新增单测 | `pkg/server/auth/auth_test.go::TestMiddleware_HealthValidCredential`<br>`pkg/server/auth/auth_test.go::TestMiddleware_HealthEmptyCredentialField`<br>`pkg/server/auth/auth_test.go::TestMiddleware_TokenlessHealthCredential`<br>`pkg/server/auth/health_rejection_test.go::TestHealthInvalidCredential__responseCarriesNoHealthFields`<br>`pkg/server/handlers/handlers_test.go::TestHealthEndpoint`<br>`pkg/server/handlers/handlers_test.go::TestHealthEndpointEmptyVersionKeepsDiagnosticKeys`<br>`pkg/server/handlers/health_probe_credential_test.go::TestHealthProbeCredentialOnWire__returnsAnonymousBodyForEmptyShapes` | 三态键集合；401 不含健康字段；两条探针路径在缺失/显式空/仅空白下同为 200 且精确 `{status}` |
| TC-security-08 | AC-53 | 等价单测 | `pkg/cli/config/config_test.go::TestCurrentDirTrust`<br>`pkg/cli/config/config_test.go::TestCurrentDirOwnerMismatch`<br>`pkg/cli/config/config_test.go::TestLoadLayerPrecedence` | 组/其他可写、目录、FIFO、符号链接跳过；可信层优先 |
| TC-security-09 | AC-55 | 保留运行验收 | `pkg/pathutil/space_classify_test.go::TestClassifyInput`<br>`pkg/pathutil/space_classify_test.go::TestClassifyInputWithoutSpace`<br>`pkg/server/handlers/input_exists_test.go::TestClassifyProbeInput`<br>`pkg/server/handlers/submit_rejections_test.go::TestSubmitRejections__return400WithoutCreatingJobRowOrWriting` | 保留运行验收：三形态真实转码；拒绝分支 400、零作业行、空间不变由单测承载 |
| TC-security-10 | AC-56 | 保留运行验收 | `pkg/pathutil/space_classify_test.go::TestClassifyOutputTarget`<br>`pkg/server/handlers/submit_rejections_test.go::TestSubmitRejections__return400WithoutCreatingJobRowOrWriting`<br>`pkg/server/handlers/handlers_test.go::TestSubmitJobOutputFilenameTraversalRejected`<br>`pkg/worker/direct_output_atomic_test.go::TestProcessJob_DirectOutputStagesInsideWorkspace`<br>`pkg/worker/direct_output_atomic_test.go::TestProcessJob_DirectOutputSuccessRenamesIntoPlace` | 拒绝：直通字段/输出名各自独立触发，400、零作业、哨兵与目录不变；保留运行验收：合法产物 ffprobe 与执行期工作区外无变更 |
| TC-security-11 | AC-57 | 保留运行验收 | `pkg/server/handlers/submit_rejections_test.go::TestSubmitRejections__return400WithoutCreatingJobRowOrWriting`<br>`pkg/server/handlers/handlers_test.go::TestSubmitJobDirectPathTraversalRejected`<br>`pkg/worker/sharedfs_test.go::TestProcessJob_DirectOutputTraversalRejected`<br>`pkg/worker/stale_output_cleanup_test.go::TestProcessJob_RejectsTraversalJobID` | 提交期穿越输入/输出 400、零作业、哨兵与目录不变；保留运行验收：执行阶段失败不计通过 |
| TC-security-12 | AC-58 | 保留运行验收 | `pkg/jobargs/jobargs_test.go::TestCheckSubmission`<br>`pkg/jobargs/jobargs_test.go::TestCheckStructuredBoundaries`<br>`pkg/jobargs/jobargs_test.go::TestCheckExecution`<br>`pkg/worker/trust_boundary_test.go::TestJobArgumentsOutsideTheManifestFailBeforeFFmpeg`<br>`pkg/server/handlers/submit_rejections_test.go::TestSubmitRejections__return400WithoutCreatingJobRowOrWriting` | 清单外输入单独触发（与合法对照只差待判输入）；保留运行验收：清单外本机内容不进真实产物 |
| TC-security-13 | AC-59 | 保留运行验收 | `pkg/addrpolicy/addrpolicy_test.go::TestDeniedClass__namesEveryAddressClass`<br>`pkg/addrpolicy/addrpolicy_test.go::TestResolve__refusesLiteralAddressInDeniedClass`<br>`pkg/addrpolicy/addrpolicy_test.go::TestCheckInputURL__rejectsNonHTTPAndHostlessTargets`<br>`pkg/addrpolicy/addrpolicy_test.go::TestLiteralAddrCoversNumericSpellings`<br>`pkg/worker/trust_boundary_test.go::TestRemoteInputClientJudgesRedirectHops`<br>`pkg/worker/trust_boundary_test.go::TestRemoteInputClientRefusesDeniedTargetBeforeConnect` | 保留运行验收：真实监听端零请求与私有地址来源；分类/重定向再判定由单测承载 |
| TC-security-14 | AC-60 | 保留运行验收 | `pkg/encoder/rewrite/outputformat_test.go::TestEngineContainerTarget`<br>`pkg/worker/protocol_target_test.go::TestProcessJobProtocolTargetIsHandedToFFmpeg`<br>`pkg/worker/protocol_target_test.go::TestProcessJobDeniedProtocolTargetFailsBeforeFFmpeg`<br>`pkg/server/handlers/handlers_test.go::TestSubmitJobOutputFilenameProtocolAddressAccepted`<br>`pkg/server/handlers/handlers_test.go::TestSubmitJobOutputFilenameProtocolAddressDenied` | 私有地址接收端收到数据、不落本地工作区需运行验收 |
| TC-security-15 | AC-61 | 保留运行验收 | `pkg/worker/pushrelay_test.go::TestJudgedTCPRelayPublishesEstablishedBeforeObserved`<br>`pkg/worker/pushrelay_test.go::TestJudgedTCPRelayForwardsAfterEstablishedDial`<br>`pkg/worker/pushproxy_test.go::TestJudgedHTTPProxyPinsAttemptTarget`<br>`pkg/worker/pushproxy_test.go::TestJudgedHTTPProxyTracksUpstreamDial`<br>`pkg/worker/pushrtsps_udp_e2e_test.go::TestTLSHalfHandshakeFallsBackToSecondJudgedAddress` | 真实改指向/多地址落点需运行验收 |
| TC-security-16 | AC-62 | 保留运行验收 | `pkg/worker/pushkinds_e2e_test.go::TestPushFTPPassiveGuidanceOutsideJudgedSetIsBlocked`<br>`pkg/worker/pushkinds_e2e_test.go::TestPushGuidedSourceOutsideJudgedSetIsBlocked`<br>`pkg/worker/pushkinds_e2e_test.go::TestPushRequestProxyOutsideJudgedSetIsBlocked`<br>`pkg/worker/pushproxy_test.go::TestJudgedHTTPProxyBlocksRedirectTarget`<br>`pkg/worker/pushrtsp_test.go::TestRTSPRewriterRefusesGuidedSourceOutsideSet` | 各协议指引到判定集合外需真实夹具 |
| TC-security-17 | AC-63 | 保留运行验收 | `pkg/worker/pushkinds_e2e_test.go::TestPushConnectionsRecordProMPEGFECStreams`<br>`pkg/worker/pushkinds_e2e_test.go::TestPushConnectionsRecordFTPDataConnection`<br>`pkg/worker/pushkinds_e2e_test.go::TestPushConnectionsRecordRTSPUDPMediaAsDerived`<br>`pkg/worker/pushconnections_e2e_test.go::TestPushConnectionsRecordRealDatagramFlow`<br>`pkg/worker/pushconnections_e2e_test.go::TestPushFamilyOutsideTableFailsInfraWithEmptyList` | 逐族真实监听与 `family`/`purpose` 组合需运行验收 |
| TC-security-18 | AC-64 | 保留运行验收 | `pkg/protocol/types_test.go::TestJobStatusResponsePushConnectionsArrayOnTheWire`<br>`pkg/server/handlers/push_connections_test.go::TestPushConnectionsRoundTripThroughAPI`<br>`pkg/server/handlers/push_connections_test.go::TestPushConnectionsPreservedWhenReportOmitsList`<br>`pkg/worker/pushproxy_test.go::TestClearedPushProxyEnvNeutralisesEveryInheritedProxyName`<br>`pkg/worker/pushretry_e2e_test.go::TestPushFailureAfterDeliveryIsNotRetried` | 真实代理/生命周期与 TLS 回退需运行验收 |
| TC-selfheal-01 | AC-43 | 等价单测 | `pkg/server/workerhealth/monitor_test.go::TestWorkerHeartbeatTimeout__migratesJobToLiveWorker`<br>`pkg/server/workerhealth/monitor_test.go::TestMonitorHeartbeatTimeout`<br>`pkg/server/workerhealth/migration_observability_test.go::TestMigrationEventObservableViaMonitorLoop`<br>`pkg/server/workerhealth/migration_observability_test.go::TestMigrationEventRetryCountIsCumulative`<br>`pkg/server/db/migration_test.go::TestMigrateJobsFromWorker` | 宕机检测、迁移事件、重试计数 |
| TC-selfheal-02 | AC-44 | 新增单测 | `pkg/server/handlers/migration_events_test.go::TestListMigrationEvents`<br>`pkg/server/handlers/migration_events_test.go::TestGetMigrationEventTargets`<br>`pkg/server/handlers/migration_target_contract_test.go::TestMigrationTargets__unresolvedTargetOmitsOnlyTheTargetKeys`<br>`pkg/server/db/migration_schema_test.go::TestMigrationEventsTable__hasNoTargetColumn` | 外层 `events`、每作业 `targets[]`、按键存在判定、无 target 列 |
| TC-selfheal-03 | AC-45 | 等价单测 | `pkg/server/workerhealth/statetable_test.go::TestDetectSlowWorkers_SlowNodeDetected`<br>`pkg/server/workerhealth/slow_worker_eviction_e2e_test.go::TestThroughputDrivenSlowWorker__evictedAndNotScheduled`<br>`pkg/server/workerhealth/monitor_test.go::TestSlowNodeEvictionViaMonitor`<br>`pkg/server/handlers/handlers_test.go::TestPullWorkerJobs_EvictedPrecedesOffline` | 比值驱逐后不再派单 |
| TC-selfheal-04 | AC-45 | 等价单测 | `pkg/server/workerhealth/statetable_test.go::TestDetectSlowWorkers_PoolCollapseKeepsEviction`<br>`pkg/server/workerhealth/statetable_test.go::TestDetectSlowWorkers_NoRecoveryWithoutThroughputSample`<br>`pkg/server/workerhealth/slow_worker_eviction_e2e_test.go::TestCollapsedSamplePool__keepsExistingEviction`<br>`pkg/server/db/eviction_restart_test.go::TestEvictionMarkSurvivesRestartRecovery` | 窗口外不自动恢复、重启保持 |
| TC-selfheal-05 | AC-47 | 等价单测 | `pkg/server/handlers/admin_clear_eviction_test.go::TestAdminClearWorkerEvictionReleasesMark`<br>`pkg/server/db/eviction_clear_test.go::TestClearWorkerEvictionRecordsRecovery`<br>`pkg/server/workerhealth/manual_clear_test.go::TestManualClearLeavesWorkerReEvictable` | 清除后标记消失并恢复派单 |
| TC-selfheal-06 | AC-48 | 等价单测 | `pkg/server/handlers/admin_clear_eviction_test.go::TestAdminClearWorkerEvictionRequiresAuth`<br>`pkg/server/handlers/admin_clear_eviction_test.go::TestAdminClearWorkerEvictionErrorSemantics` | 无/错 token 均拒，标记保持 |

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

# 运行验收：按 tests/runtime/README.md 的场景组执行；仓库不提供按编号命名的脚本
```

运行验收不在 CI 中执行：它需要独立部署的 Server + Worker、真实媒体文件、
以及（部分用例）GPU 节点或协议接收端，属于发布前的独立运行验收。执行与取证
按 `tests/runtime/README.md`，判据按 §3 的设计条目。
