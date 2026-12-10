# 运维与故障排查

健康探针与慢节点驱逐的单机复现步骤；迁移与驱逐审计事件见 [HTTP API 参考](api.md#迁移与淘汰审计事件)。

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
  可区分；该表无 HTTP 端点，只能直读 SQLite。

## 健康检查

健康探针挂在 `/health` 与 `/api/v1/health` 两条路径上，二者同实现、同形。应答面按请求是否携带凭据分层，判定只按「键是否存在」，不比较键值：

| 请求 | 状态码 | 响应体 |
|---|---|---|
| 不携带凭据 | 200 | `{"status":"healthy"}` |
| 携带有效凭据 | 200 | `{"status":"healthy","version":"1.0.0","auth_enabled":true}` |
| 携带无效凭据 | 401 | `{"code":"unauthorized","message":"..."}`（不含健康字段） |

- 未配置 `--auth-token` 时，不携带凭据的探针照常返回最小面；携带任何凭据的探针按无效凭据处理，返回 401。
- `version` 与 `auth_enabled` 是持凭据读者才可见的诊断信息。携带有效凭据时三键恒在——`--version` 为空也照常输出空的 `version` 键。
- 允许集合之外的键出现即违约，集合内的键缺失同样违约；两条路径在状态码、键集合与错误体上逐项同形。

**并发下的探活隔离**：该端点只读进程内状态（版本、鉴权是否启用），不查数据库、不碰存储，因此不与业务端点争用连接池——13 个客户端并发上传/提交不会通过共享资源把它挤掉。响应的写出路径同样不耦合日志目的地：access log 写入有界队列、由后台 goroutine 落盘，目的地阻塞（stdout 管道写满、文件系统压力）时丢弃并计数（目的地恢复后输出 `[accesslog] lost N access log line(s)`，分别报告队列满丢弃数与写入失败数），而不是让响应等待日志写完。这一点必须有：chi 默认的 access log 写在响应 flush 之前，一次阻塞的日志写会让**所有**在途响应一起等待，表现为「服务端日志里 200/µs、客户端却等了几十秒」的全端点延迟尖刺。

**CLI 启动探针的重试预算**：CLI 在每次命令开始时探测该端点，使用独立于业务请求的客户端与预算——单次尝试 20s、最多 3 次、退避 1s/2s，最坏 **63s** 后放弃（3×20s + 1s + 2s）。这比它所取代的单次 30s 尝试更长：最坏等待翻倍是有意的取舍——探针存在的意义是熬过短暂卡顿而不是立刻报错，且该最坏值只在每次尝试都挂起时才会付出；连接被拒与非 200 状态仍立即报错（重试不能让不存在的服务端应答，也不改变已给出的否定答复）。因此服务端因宿主机内存/IO 压力短暂卡顿时，后续尝试可以接管，而不是以 `server health check failed: context deadline exceeded` 直接放弃整条命令。

