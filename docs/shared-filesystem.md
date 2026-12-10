# 共享文件系统直通

CLI 与 Worker 位于同一台机器或共享挂载（NFS、NAS、Kubernetes 共享 PV）时，可以跳过上传/下载，由 Worker 直接读写同一路径空间。

用 `RFFMPEG_SHARED_FS` 开启直通，用 `RFFMPEG_SHARED_FS_ROOTS`（Server 端同名 `--shared-fs-roots`）声明合法的路径空间。

## 环境变量

| 变量名 | 说明 | 默认值 |
|--------|------|--------|
| `RFFMPEG_SHARED_FS` | 启用共享文件系统直通模式 | 未设置（禁用） |
| `RFFMPEG_SHARED_FS_ROOTS` | 共享文件系统的空间声明（逗号分隔的根路径）；Server 端同名 flag `--shared-fs-roots` | 空（无任何合法路径） |

### `RFFMPEG_SHARED_FS`

- **取值**：`1`、`true`、`yes`（不区分大小写）视为启用；`0`、`false`、`no` 或未设置视为禁用。
- **作用范围**：需同时在 CLI 端和 Worker 端设置。CLI 端控制是否跳过上传和结果下载，Worker 端控制是否跳过输入下载和输出上传。
- **优先级**：环境变量 > 默认行为。如果环境变量已设置，配置文件中的相关字段会被忽略。

### `RFFMPEG_SHARED_FS_ROOTS`（Server 与 Worker 端）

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

## 行为变化对比

| 环节 | 标准模式 | 直通模式 (`RFFMPEG_SHARED_FS=1`) |
|------|---------|----------------------------------|
| CLI 输入处理 | 上传 `-i /path/to/input.mp4` 到 Server | 跳过上传，在 job 请求中传递原始路径 (`direct_path`) |
| Server 调度 | 存储文件、分发下载链接给 Worker | 透传原始路径给 Worker |
| Worker 输入 | 从 Server 下载到临时目录 | 直接使用路径调用 `ffmpeg -i /path/to/input.mp4` |
| Worker 输出 | 上传输出文件到 Server | 直接将输出写入指定路径 |
| CLI 结果获取 | 从 Server 下载输出文件 | 直接读取本地输出路径（文件已在本地） |

## 使用场景

### 场景 1：同一台机器

CLI、Worker 与 Server 在同一台机器。Server 与 Worker 必须声明相同的路径根；没有声明就没有合法直通路径。确保 `/data/videos` 存在且对两端可读写。下面三个终端都从同一份 `.demo-token` 读取令牌。

终端 1（Server）：

```bash
TOKEN=$(cat .demo-token)
./bin/rffmpeg-server --port 8080 --data-dir ./data \
  --auth-token "$TOKEN" --shared-fs-roots "/data/videos"
```

终端 2（Worker）：等 Server 就绪后启动，并在日志看到 `Worker ... started` 后再提交。

```bash
TOKEN=$(cat .demo-token)
export RFFMPEG_SHARED_FS=1
export RFFMPEG_SHARED_FS_ROOTS="/data/videos"
./bin/rffmpeg-worker --server-url http://localhost:8080 --token "$TOKEN"
```

终端 3（CLI）：

```bash
TOKEN=$(cat .demo-token)
export RFFMPEG_SHARED_FS=1
RFFMPEG_SERVER_URL=http://localhost:8080 RFFMPEG_TOKEN="$TOKEN" \
  ./bin/rffmpeg -i /data/videos/input.mp4 -c:v libx264 /data/videos/output.mp4
```

此模式下，CLI 不进行文件上传，Worker 直接读取 `/data/videos/input.mp4` 进行处理，输出直接写入 `/data/videos/output.mp4`，CLI 完成后直接读取本地输出文件。

### 场景 2：NFS 共享挂载

CLI 在机器 A，Worker 在机器 B，Server 在 `server-host`。三处使用同一令牌：在 `server-host` 生成一次并安全复制到 A、B 的 `.demo-token`（0600）。机器 A 与 B 都执行 `mount -t nfs nfs-server:/exports/media /mnt/media`，Server 只需声明同一个路径根，不需要挂载该目录。

Server（server-host）：

```bash
TOKEN=$(cat .demo-token)
./bin/rffmpeg-server --auth-token "$TOKEN" --shared-fs-roots "/mnt/media"
```

Worker（机器 B）：先启动并等待注册成功。

```bash
TOKEN=$(cat .demo-token)
export RFFMPEG_SHARED_FS=1
export RFFMPEG_SHARED_FS_ROOTS="/mnt/media"
./bin/rffmpeg-worker --server-url http://server-host:8080 --token "$TOKEN"
```

CLI（机器 A）：Worker 注册并在线后提交。

```bash
TOKEN=$(cat .demo-token)
export RFFMPEG_SHARED_FS=1
RFFMPEG_SERVER_URL=http://server-host:8080 RFFMPEG_TOKEN="$TOKEN" \
  ./bin/rffmpeg -i /mnt/media/videos/input.mp4 -c:v libx264 /mnt/media/output.mp4
```

### 场景 3：Kubernetes 共享 PV

多个 Pod 共享同一个 PersistentVolume（例如 ReadWriteMany PV）。Server 与 Worker 必须收到相同的 `RFFMPEG_SHARED_FS_ROOTS` 和令牌；下面的 Worker 从 Secret 读取令牌，Server 需配置同一值。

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
        - name: RFFMPEG_SERVER_URL
          value: "http://rffmpeg-server:8080"
        - name: RFFMPEG_TOKEN
          valueFrom:
            secretKeyRef:
              name: rffmpeg-token
              key: token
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

## 安全性

Worker 在直通模式下会对传入路径进行验证：
- 要求 `direct_path` 与输出路径为绝对路径
- 拒绝包含 `..` 路径遍历的请求
- 解析符号链接后仅允许真实路径落在 `RFFMPEG_SHARED_FS_ROOTS` 声明的根之下；未声明根时没有任何合法路径
- Worker 执行前通过 `stat` 检查输入文件是否存在，不存在则返回明确错误

### 运行时验证

Worker 在启动 ffmpeg 前会执行以下检查：
1. 要求 `direct_path` 与输出路径为绝对路径
2. 验证路径没有 `..` 遍历
3. 解析符号链接后验证真实路径位于声明的根之下
4. `stat` 检查输入文件是否可读
5. 输出路径解析父目录符号链接后校验仍在声明的根之内

任一检查失败，Worker 返回明确错误信息（包含失败原因），不会静默失败。

### 信任模式说明

`RFFMPEG_SHARED_FS=1` 本质上是信任模式——用户需确保 CLI 和 Worker 之间的路径一致且可达，并且提交任务的一方（CLI）可信。建议：
- 仅对受信任的网络环境启用（如内网、Kubernetes 集群内部）
- 在生产环境中始终配置 `RFFMPEG_SHARED_FS_ROOTS`，将直通输入路径（`direct_path` / `DirectPaths`）与输出目标（`OutputFilename`）限制在声明的根之内

作业参数不受信任：`Args` 里的输入只能来自输入清单的占位替换（`<INPUT_FILE>`），引入清单之外的输入项、合成输入（如 `-f lavfi`）、滤镜文件源（`movie=` / `subtitles=` 等）或在工作区之外写入的参数（`-progress`、`-passlogfile`、`-filter_script` 等）都会被拒绝——提交侧可判的返回 400 `invalid_request`，仅执行侧可判的在启动 ffmpeg 之前判为 `INFRA`。不在豁免范围内的本机路径，解析后只能落在该作业的工作区内；直通目标是该作业在工作区之外唯一允许写入的路径。

## 错误处理

当 Worker 无法访问指定路径时，会返回包含以下字段的错误信息：

```json
{
  "error": "PATH_INACCESSIBLE",
  "detail": "Input file not accessible: /data/input.mp4 (stat: no such file or directory)",
  "retryable": false
}
```

此时任务标记为失败，CLI 端会收到错误提示。如需回退到上传模式，请取消设置 `RFFMPEG_SHARED_FS` 环境变量后重新提交任务。

## 限制说明

- **路径一致性要求**：CLI 端传入的路径必须是 Worker 端可以访问的绝对路径。不支持相对路径自动转换。
- **跨平台兼容性**：路径分隔符使用操作系统原生格式（Linux/macOS 使用 `/`）。Windows 路径支持取决于 Worker 运行环境。
- **不支持混合模式**：同一任务中不能部分文件使用直通路径、部分使用上传。设置 `RFFMPEG_SHARED_FS=1` 后，所有 `-i` 输入和输出文件均走直通路径。
- **安全性**：不声明 `RFFMPEG_SHARED_FS_ROOTS` 时没有任何合法直通路径，直通模式不可用；不要靠省略声明来放行任意路径。

