# 运维与可观测性

本页覆盖非正常调度事件（作业迁移、慢节点驱逐）的审计口径、单机复现步骤与相关时延。健康探针的应答面见 [HTTP API 的健康检查](api.md#健康检查)。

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

## 慢节点驱逐单机复现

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

### A. 吞吐注入开关（确定性，推荐）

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

### B. 真实慢编码器（验证测量链路）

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

### C. 人工清除驱逐标记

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
