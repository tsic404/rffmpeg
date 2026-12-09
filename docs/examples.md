# 示例

最小本地示例见根目录 README 的「快速开始」；本页给出带 GPU Worker、多输出、重连、配置文件和 TLS 的完整用法。

本页的 GPU 示例要求 Worker 主机具备可用的 NVIDIA 驱动与含 `h264_nvenc` 的 ffmpeg；没有 GPU 时按 README 的「快速开始」使用 `libx264`。示例中的 `dev` 令牌仅用于本地演示。

## 完整转码工作流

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

## 多分辨率输出

一个转码调用只承载一个输出（C-6）：位置参数多于一个即拒绝。多分辨率版本按输出逐个提交：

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

## 启用 TLS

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
