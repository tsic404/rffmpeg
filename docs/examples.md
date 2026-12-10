# 示例

完整工作流、多分辨率输出、重连、配置文件与 TLS 的配置示例。

## 完整转码工作流

下面三条命令在三个终端执行，均从最小示例生成的 `.demo-token` 读取同一令牌。

终端 1（Server）：

```bash
TOKEN=$(cat .demo-token)
./bin/rffmpeg-server --port 8080 --data-dir ./data --auth-token "$TOKEN"
```

终端 2（Worker）：等 Server 就绪后启动，日志出现 `Worker ... started` 再进入下一步。

```bash
TOKEN=$(cat .demo-token)
cat > worker.json << EOF
{
  "server_url": "http://localhost:8080",
  "name": "gpu-worker",
  "token": "$TOKEN",
  "auto_detect_codecs": false,
  "manual_encoders": ["libx264", "h264_nvenc", "hevc_nvenc"],
  "manual_decoders": ["h264"],
  "auto_detect_gpu": false,
  "manual_gpu_model": "NVIDIA RTX 3080",
  "max_concurrent": 2
}
EOF
./bin/rffmpeg-worker --config worker.json
```

终端 3（CLI）：Worker 注册并在线后提交。

```bash
TOKEN=$(cat .demo-token)
RFFMPEG_TOKEN="$TOKEN" ./bin/rffmpeg -i my_video.mp4 \
  -c:v h264_nvenc -preset fast -cq 20 \
  -c:a aac -b:a 128k \
  output.mp4
```

## 多分辨率输出

一个转码调用只承载一个输出：位置参数多于一个即拒绝。多分辨率版本按输出逐个提交：

```bash
for spec in "1920:1080" "1280:720" "640:360"; do
  ./bin/rffmpeg -i source.mp4 -vf "scale=${spec}" -c:v libx264 "output_${spec/:/x}.mp4"
done
```

## 重连已完成任务取回输出

```bash
# Server 重启期间原 CLI 放弃等待并以退出码 2 结束，任务随后由新 Worker 完成：
#   Error: gave up waiting for job 3f2a9c1e-...; the job keeps running server-side
# 服务端恢复后，用同一个 job id 重新附着并下载输出（-y 覆盖已存在的同名文件）
RFFMPEG_JOB_ID=3f2a9c1e-4b7d-4f6a-9c21-8d0e5b7a1234 ./bin/rffmpeg -y

# 任务仍在运行时先等待其完成，再把输出写到指定路径
RFFMPEG_JOB_ID=3f2a9c1e-4b7d-4f6a-9c21-8d0e5b7a1234 ./bin/rffmpeg /data/output.mp4
```

## 使用配置文件

`server_url` 可带或不带 `/api/v1` 后缀。配置文件必须是合法 JSON，注释不能写进文件。

```bash
# 创建 CLI 配置（当前目录层；须为常规文件、属主为运行用户且组/其他不可写）
cat > rffmpeg.json << EOF
{
  "server_url": "https://rffmpeg.example.com",
  "token": "your-api-token",
  "job_timeout": "30m"
}
EOF
chmod 644 rffmpeg.json

# 直接使用（自动读取配置）
./bin/rffmpeg -i video.mp4 -c:v libx264 output.mp4
```

## 启用 TLS

### 普通 HTTPS

Server 端：

```bash
TOKEN=$(cat .demo-token)
./bin/rffmpeg-server \
  --tls \
  --tls-cert /path/to/cert.pem \
  --tls-key /path/to/key.pem \
  --auth-token "$TOKEN"
```

Worker 与 CLI 所在主机必须信任该证书（系统信任库），且证书 SAN 覆盖连接使用的主机名（上例为 `localhost`）。Worker 在另一终端启动：

```bash
TOKEN=$(cat .demo-token)
./bin/rffmpeg-worker --server-url https://localhost:8080 --token "$TOKEN"
```

CLI 通过 `RFFMPEG_SERVER_URL=https://localhost:8080` 与 `RFFMPEG_TOKEN` 使用同一服务。

### mTLS

以下仅展示 Server 选项。mTLS 还要求客户端证书，而当前 Worker/CLI 没有客户端证书配置，因此不能作为端到端流程：

```bash
./bin/rffmpeg-server \
  --tls \
  --tls-cert /path/to/server-cert.pem \
  --tls-key /path/to/key.pem \
  --tls-client-ca /path/to/ca.pem \
  --mtls
```

