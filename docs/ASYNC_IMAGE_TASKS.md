# Asynchronous Image Tasks

Asynchronous image tasks let clients submit long-running OpenAI-compatible image requests without keeping one HTTP connection open. This avoids proxy/CDN response timeouts such as Cloudflare 524 while preserving the existing image routing, billing, moderation, concurrency, and failover behavior.

## Endpoints

The authenticated gateway exposes both `/v1` paths and their existing no-prefix aliases:

```text
POST /v1/images/generations/async
POST /v1/images/edits/async
GET  /v1/images/tasks/{task_id}
```

The aliases are `/images/generations/async`, `/images/edits/async`, and `/images/tasks/{task_id}`.

OpenAI, Gemini and Grok groups are supported. Requests use the same JSON or multipart payload as the corresponding synchronous endpoint. Streaming image requests are rejected because a polled task returns one final JSON result. For Gemini, unsupported optional fields from the OpenAI-compatible payload are ignored during native request conversion.

## Gemini image requests

Gemini groups accept both Images requests and native `generateContent` JSON with a top-level `model`. This includes `gemini-nano-banana-3`, `gemini-nano-banana-2.1`, `gemini-3.1-flash-image-preview` and `gemini-3-pro-image-preview` when available to the key. The model and account must support the requested options.

```json
{
  "model": "gemini-nano-banana-3",
  "contents": [{"role": "user", "parts": [{"text": "Draw three bananas."}]}],
  "generationConfig": {
    "responseModalities": ["TEXT", "IMAGE"],
    "imageConfig": {"imageSize": "8K", "aspectRatio": "1:1"},
    "thinkingConfig": {"thinkingLevel": "MEDIUM", "includeThoughts": false}
  }
}
```

- For full control use `contents`, including native roles, inline media, file references, masks and multi-turn signatures. Pass system instructions, tools, safety settings and generation options as on the native endpoint. Do not mix `contents` with `prompt` or Images fields. The final turn must contain user text or media.
- Alternatively, send `prompt` with `generationConfig` or use `{"model":"gemini-nano-banana-3","prompt":"Draw three bananas.","size":"8k","aspect_ratio":"1:1"}`. Tier sizes map to `imageSize`. For Banana 3, `size` can also specify exact pixel dimensions without `aspect_ratio`. Earlier models retain the existing pixel-to-ratio conversion. For exact control use native `generationConfig.imageConfig`. Conflicting options fail before submission.
- JSON `image` or `images` accepts image data URLs and permitted public image URLs. The gateway retrieves remote references under its public network and image size limits before submission. An inaccessible reference fails the request. For multipart edits use file fields `image` or `image[]` and optional `mask`. Pass `generationConfig` as a JSON form field. A pure-image `UPSCALE` request needs no prompt.
- `n` requests one to four separate calls. `stream: true` is invalid. A successful submission returns 202. Check the final task status for upstream errors, including unsupported sizes. The gateway never retries at a lower resolution.
- `result.data` contains final images in order. For native or extended requests `result.gemini` associates responses, visible text, citations and signatures with zero-based `data_index` values. Intermediate thought images are excluded. SVG files are served as attachments by managed storage. An explicitly requested, matching Cloud Storage URI is returned in `file_uri` only when media transfer is not mandatory. Cloud-only options require an authorized upstream.
- [Request examples](../backend/internal/handler/testdata/gemini-async/README.md) include transparency, exact dimensions, editing, upscaling, SVG layers, search and multi-turn requests. Replace media placeholders and example bucket names before use.

## Enabling the feature (object storage)

Asynchronous image tasks are **disabled by default** and gated on configured image storage. Select S3-compatible storage or a local directory. When the switch is off or the selected backend is incomplete, the async endpoints return `404` and never create a task or write to Redis. This keeps large `b64_json` results out of Redis.

### From the admin UI (recommended)

**Admin → Backup → Image storage and async tasks.** Select **Cloudflare R2 / S3** or **Local server directory**. Saving takes effect on new writes without a container restart. The selection also applies to existing synchronous image offloading and OpenAI/Grok input image URL proxying; database backup storage stays separate. Existing passthrough responses remain passthrough.

Local storage defaults to **20 GiB**, **12 hours** of retention/access, **2-hour** cleanup intervals and a **2 GiB remaining-quota email threshold**; all four values are editable. Set the local download origin to a public HTTPS origin, for example `https://direct.duomi.cloud`. Download links use `/v1/image-files/<existing-object-key>?expires=…&signature=…` and do not require an API key. The signature is required. Access stops at expiry; physical deletion can lag by one cleanup interval. Limit changes apply to future saves and do not extend issued links. Valid files are not evicted to make room: writes that would exceed the capacity fail.

The local directory is a deployment setting (`IMAGE_STORAGE_LOCAL_DIRECTORY` / `image_storage.local_directory`); by default it is `image-storage` below `DATA_DIR`, `/app/data` when available, or `./data`. Keep it on a persistent volume and do not serve it as a public static directory. The application serves signed GET/HEAD/Range requests with `no-store` headers. Its persisted JWT secret derives a separate signing key; keep that secret and the directory when replacing the container. Cleanup and unexpired local downloads continue after switching back to S3. One application process owns the directory; independent-disk replicas are unsupported.

Capacity emails reuse the existing system SMTP and operations alert template. Recipients are enabled operations alert addresses, falling back to verified, enabled account-quota notification addresses. A low-capacity episode is persisted locally and notified once; recovery rearms it. Failed delivery is retried in the background at most once every five minutes, and successful recipients are deduplicated by the existing notification service. Neither checks nor SMTP block image writes. Configure recipients and SMTP before relying on these alerts.

The input URL proxy isolates caches by storage target, checks local file validity and limits cached signed links to their remaining lifetime. Channel options that strip URL queries preserve managed storage signatures.

Because the async image storage and the database backup share one S3 client, the form defaults to **reusing the backup S3 configuration**: it borrows the endpoint, region and credentials already configured above and keeps only its own bucket and prefix, so backups stay under `backups/` while images go to `images/`. Leave the bucket empty to use the backup bucket as well. Untick the box to point images at a completely separate account.

Saving requires step-up 2FA when that gate is enabled, for the same reason the backup S3 form does: changing the target redirects generated content to another account.

Turning the switch off stops new submissions but keeps already-accepted tasks pollable, so nothing in flight is stranded.

### From the config file

The admin setting takes precedence. When nothing has ever been saved there, the `image_storage` block in `config.yaml` is used instead, so deployments that enabled the feature before the admin UI existed keep working untouched.

Configure an S3-compatible object store (AWS S3, Cloudflare R2, Aliyun OSS, MinIO, …) in `config.yaml` (all keys also accept the `IMAGE_STORAGE_*` environment overrides):

```yaml
image_storage:
  enabled: true
  endpoint: "https://<account_id>.r2.cloudflarestorage.com"  # AWS 官方可留空
  region: "auto"
  bucket: "my-images"
  access_key_id: "..."
  secret_access_key: "..."
  prefix: "images/"
  force_path_style: false          # MinIO/path-style buckets set true
  public_base_url: ""              # set to return public_base_url/key直链; empty → presigned URL
  presign_expiry_hours: 24         # presigned link TTL when public_base_url is empty
  max_download_bytes: 33554432     # cap when re-hosting an upstream image URL (32MB)

image_task_result_ttl_seconds: 86400 # terminal task result retention; also accepts IMAGE_TASK_RESULT_TTL_SECONDS
```

`image_task_result_ttl_seconds` controls how long a completed or failed task remains in Redis after it reaches a terminal state. It defaults to 24 hours; non-positive values use the default. It does not change the processing-task retention or the image execution timeout. The same duration is used for Redis expiration and the returned `expires_at`.

When a task completes, each generated image is uploaded to the bucket and the result is rewritten to a compact form: `data[].url` points at the stored object (a permanent `public_base_url/key` link, or a time-limited presigned URL) and `b64_json` is removed. Only this small JSON is stored in Redis. If an upload fails, the task is marked `failed` rather than persisting the raw base64.

To support a different vendor beyond the S3-compatible client, implement the `service.ImageStorage` interface (`Save(ctx, key, contentType, data) (url, error)`) and provide it in place of the S3 implementation.

### Troubleshooting: the endpoints return 404 after enabling

`404 async image tasks are not enabled` means `image_storage` did not resolve to a complete configuration, so the feature stayed off. The route exists either way — the 404 comes from the handler, not from an unregistered path, which makes it easy to mistake for a missing build.

Check the startup log for:

```text
WARN image_storage.enabled is true but object storage is not fully configured; async image tasks are disabled  missing_keys=[...]
```

`missing_keys` names exactly which credentials were empty when the config was loaded.

Note that releases **before v0.1.161 silently dropped `IMAGE_STORAGE_ENDPOINT`, `_BUCKET`, `_ACCESS_KEY_ID`, `_SECRET_ACCESS_KEY` and `_PUBLIC_BASE_URL`** when they were supplied only through the environment: those keys had no registered default, and viper cannot see an environment variable for a key it does not already know about. Deployments driven purely by `environment:` — which is what `deploy/docker-compose.yml` does by default — therefore reported `enabled: true` with empty credentials and 404'd on every async call. On an affected release the workaround is to also place the `image_storage` block in `/app/data/config.yaml` (copy it from `deploy/config.example.yaml`); once the keys exist in the file, the environment overrides apply normally.

Two further causes of a 404 that are unrelated to storage: the API key's group must be on the **OpenAI, Gemini or Grok** platform (any other platform, or a key with no group at all, yields `Images API is not supported for this platform`), and a task may only be polled with the **same API key that submitted it** — polling with a different key of the same user returns `image task not found` by design.

## Submit a task

```bash
curl -i https://api.example.com/v1/images/generations/async \
  -H 'Authorization: Bearer sk-...' \
  -H 'Content-Type: application/json' \
  -d '{
    "model": "gpt-image-1",
    "prompt": "A lighthouse during a winter storm",
    "size": "1536x1024"
  }'
```

The server stores the initial task in Redis and responds with `202 Accepted`:

```json
{
  "id": "imgtask_0123456789abcdef",
  "task_id": "imgtask_0123456789abcdef",
  "object": "image.generation.task",
  "status": "processing",
  "created_at": 1784092800,
  "expires_at": 1784179200,
  "poll_url": "/v1/images/tasks/imgtask_0123456789abcdef"
}
```

`Location` contains the polling path and `Retry-After: 3` provides the recommended polling interval.

For asynchronous image edits, send the source files as repeated `image[]` multipart
parts. `curl` generates the multipart boundary automatically; do not set it by hand:

```bash
curl -i https://api.example.com/v1/images/edits/async \
  -H 'Authorization: Bearer sk-...' \
  -F 'model=gpt-image-2' \
  -F 'prompt=Replace the background with a snowy mountain' \
  -F 'size=1024x1024' \
  -F 'image[]=@./input.png'
```

For multiple source images, repeat the `image[]` field. A mask can be uploaded with
`-F 'mask=@./mask.png'`. Poll the `poll_url` from the `202 Accepted` response with
the same API key.

## Poll a task

Use the same API key that submitted the task:

```bash
curl https://api.example.com/v1/images/tasks/imgtask_0123456789abcdef \
  -H 'Authorization: Bearer sk-...'
```

While work is in progress:

```json
{
  "id": "imgtask_0123456789abcdef",
  "task_id": "imgtask_0123456789abcdef",
  "object": "image.generation.task",
  "status": "processing",
  "created_at": 1784092800,
  "expires_at": 1784179200
}
```

On success, `result` mirrors the synchronous image API body, except each image has been offloaded to object storage: `data[].url` points at the stored object and `b64_json` is stripped (so both URL and base64 upstream formats end up as compact stored links):

```json
{
  "id": "imgtask_0123456789abcdef",
  "task_id": "imgtask_0123456789abcdef",
  "object": "image.generation.task",
  "status": "completed",
  "http_status": 200,
  "image_url": "https://...",
  "result": {
    "created": 1784092923,
    "data": [{"url": "https://..."}]
  },
  "created_at": 1784092800,
  "completed_at": 1784092923,
  "expires_at": 1784179323
}
```

For URL responses, `image_url` mirrors the first `data[].url` for simple clients. On failure, the task reaches `failed` and exposes the original OpenAI-compatible error object where available:

```json
{
  "id": "imgtask_0123456789abcdef",
  "task_id": "imgtask_0123456789abcdef",
  "object": "image.generation.task",
  "status": "failed",
  "http_status": 502,
  "error": {
    "type": "api_error",
    "message": "Upstream request failed"
  },
  "created_at": 1784092800,
  "completed_at": 1784092923,
  "expires_at": 1784179323
}
```

All submit and poll responses include `Cache-Control: no-store`, preventing a CDN from caching the `processing` state. Tasks and results expire 24 hours after their latest state update. A task executes for at most 30 minutes.

Task ownership is scoped to both user and API key. Unknown task IDs and IDs owned by another key both return `404`, avoiding task-existence disclosure. Polling remains available when the completed generation used the key's remaining balance; normal authentication, disabled-key, user, IP, and group checks still apply.
