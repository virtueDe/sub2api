## Context

`AsyncImageHandler.Submit` 先校验和审核，再创建任务并脱离客户端连接。后台 `executeWithGateway` 调用 `GeminiImages`，后者组装子请求并进入 `GeminiV1BetaModels`。原生 API Key 分支在 `GeminiMessagesCompatService.ForwardNative` 发出 HTTP 请求。适配层需保证与同账号、同内容的原生调用等价，保留现有缓存绑定、工具签名补齐、账号权限和安全策略。

## Goals / Non-Goals

覆盖四个目标图片模型，以 Banana 3 的 generateContent 为完整验收基线。上游能力取决于实际账号和分组。客户端继续通过 202 与 poll_url 取回结果。无需把上游切换为 Interactions，也不自建模型服务或价格档位。

## Decisions

### 1. 识别与路由

在 `antigravity_gateway_streaming.go` 的 isImageGenerationModel 复用大小写与 models/ 前缀处理，精确加入 gemini-nano-banana-3。回归 gemini-nano-banana-2.1、gemini-3.1-flash-image-preview、gemini-3-pro-image-preview。拒绝 30、3-preview 等未声明近似名。目录展示依旧服从账号和分组映射。

### 2. 客户端输入

同一 Gemini 解析入口完成校验、审核视图和请求组装。JSON 支持下面两种内容来源。

| 来源 | 内容 | 配置 |
| --- | --- | --- |
| 兼容请求 | prompt 与可选上传、受限公网图片或 data URL 组装 user.parts，保留已有 multipart 编辑 | 旧模型保留 size=宽x高 推导比例，Banana 3 保留精确尺寸。新增 size=8k 等档位映射为 imageSize=8K。支持直接附加原生 generationConfig 等配置 |
| 原生请求 | model + contents，支持 user/model 多轮、inlineData、fileData、视频、多图、imageMetadata 与 thoughtSignature | 沿用 generateContent 的原生字段和嵌套结构。只移除本地 model、n、stream 等已声明的任务控制字段 |

模型只从路由字段选择，子请求固定 POST 到模型的 generateContent。不得把客户端提供的 URL、凭据或方法当作上游路由。原生对象保留显式 false、数值 0、空数组及后续扩展，避免经过精简 SDK 结构体丢字段。保持已存在的 Gemini 网关语义。顶层兼容参数不得误发给 Gemini。

同一内容出现 prompt 与 contents，或原生 contents 又带简写输入图，返回字段明确的 400。简写与原生值等价时合并，不一致时 400。原生自定义尺寸不推导比例。拒绝流式、无有效输入、非图片模型、重复控制键、只要求 TEXT 的请求。其余上游模型限制保留真实错误。n 限 1 到 4，沿用独立调用次数，不映射为 candidateCount。原生 JSON 可直接提交，不要求额外 prompt。

### 3. 原生能力矩阵

| 参数路径 | 语义与验收 |
| --- | --- |
| generationConfig.imageConfig.imageSize | 1K、2K、4K、8K 及支持的 WIDTHxHEIGHT。512 档按具体模型处理。自定义像素与 aspectRatio 互斥 |
| generationConfig.imageConfig.aspectRatio | 保留客户端指定值，包括宽屏与竖幅，不按旧 size 阈值重算原生比例 |
| generationConfig.imageConfig.background | AUTO、OPAQUE、TRANSPARENT。透明示例单独验证 PNG Alpha，拒绝明确要求透明 JPEG 的冲突 |
| generationConfig.imageConfig.imageOutputOptions | 支持相应 Cloud 渠道的 mimeType 和 compressionQuality。示例见 backend/internal/handler/testdata/gemini-async，不把 response_format 当图片编码 |
| generationConfig.responseModalities / thinkingConfig | IMAGE 或 TEXT + IMAGE，thinkingLevel 支持 MINIMAL、MEDIUM、HIGH，保留 includeThoughts 的显式布尔值 |
| contents[].parts[] | 保留顺序、role、多轮签名、图文交错、视频、文件引用、分割与光栅分层提示。遮罩用同尺寸底图与二值 PNG 的 imageMetadata.referenceType=BASE_IMAGE / MASK |
| generationConfig.imageConfig.task | UPSCALE 用纯图片输入，目标 2K、4K、8K，省略比例。SVG_LAYERING 单轮、无 tools，分别交付 SVG 和 PNG 预览 |
| systemInstruction、tools、toolConfig、safetySettings | 按原生结构提交，Google 网页和图片搜索的配置与引用元数据保留，权限及审核照常执行 |
| outputConfig.outputUriPrefix | 仅支持有权写入相应桶的 Cloud 渠道。保留 gs:// 前缀，按下面的结果规则处理 |

对 Banana 3 不主动添加 temperature、topP、topK、seed、logprobs、responseLogprobs、函数调用或 URL context。模型特有限制由明确的参数错误或真实上游错误体现。其他 Gemini 生图模型不套用 Banana 3 专属校验。

### 4. 审核与执行

原生请求在任务创建前走 ContentModerationProtocolGemini，复用最后一轮用户文本和图片提取，保持关键词与图片审核。兼容格式继续走 Images 审核。校验末轮为用户输入，避免以空提示词或无效 role 绕过审核。不得拿审核摘要重建上游正文。校验失败不得创建任务，审核通过后沿用现有完成标记，避免二次扫描。保持请求体内存预算、超时、资源释放和跨 Key 隔离。子请求使用 JSON Content-Type 与正确长度，避免沿用 multipart 头。

### 5. 轮询结果

所有正常图片按 candidate、part 顺序写入 result.data。原生扩展结果保留实际 MIME 与索引，文本、来源、签名按请求和 part 关联。思考中间图与最终图分开，避免将草稿当成成品。避免把原始 Base64 复制到结果元数据。延用按账号透传、强制转存和存储失败策略。SVG 不得误标成 PNG，要通过安全下载路径交付，避免同源可执行内容。保留现有网络地址校验和单图大小上限。

Cloud Storage 仅在明确请求该目的地、返回 URI 属于对应桶和路径且符合强制转存策略时允许以独立 file_uri 引用返回。不得将 gs:// 伪装为公开 URL 或主动借站点凭据下载。未授权引用、缺图、无效 URI、部分转存失败时整任务失败，保留原始上游状态与脱敏原因。不允许在强制转存分组用 Cloud 输出绕开策略。

### 6. 计费、限制和验证

上游 imageSize 与计费档位分开处理。现有 ClassifyImageBillingTier 对 8K 字符串无匹配，仅有该输入时 NormalizeImageBillingTierOrDefault 回落 2K。对 8192x8192 等实际像素按长边归 4K。不得为配合档位将真实请求降为 4K。增加独立价格档或改动已有价格需另行确认。存储默认单张 32 MiB，8K PNG 可能超过该限制，不能承诺超限保存或擅自改线上阈值。

测试分三层。先检查提交和参数合并，再通过模拟 HTTP 上游比较最终 URL 与 JSON，最后检查轮询、权限、上传字节和错误。真实验收分别报告请求被接受、上游是否成功、输出像素和格式是否达标。不同分组的 8K 支持可能不同。不可自动降低尺寸或将该错误改成成功。

## Risks / Trade-offs

- 原生参数和简写字段冲突时拒绝请求，防止用户得到意料之外的图。旧模型的历史兼容参数保持原语义。
- Cloud 与 AI Studio 的参数集不同。Cloud 示例能证明请求格式，无法证明当前网关支持指定能力。
- 上传尺寸、账号级结果透传和搜索费用仍按现有配置执行。需独立评估 8K 档位再做正式发布决策。

## Migration Plan

本次接口扩展预期不需要数据迁移。开发后先用模拟网关验收，再对授权环境做小范围验证。回滚时保持旧任务可轮询，回退适配器版本即可。未授权不推送或部署。

## References

- [Google Gemini Nano Banana 3](https://ai.google.dev/gemini-api/docs/models/gemini-nano-banana-3)
- [原生 generateContent 图像指南](https://aistudio.google.com/docs/image-generation.md?generate-content=true)
- [Google Cloud 自定义尺寸、编码和 GCS 示例](https://docs.cloud.google.com/gemini/platform/models/guides/gemini-nano-banana-3?hl=en)
