## Why

当前构建 611f5c74 的 Gemini 图片识别函数未包含 `gemini-nano-banana-3`。即使模型已在账号映射中声明，异步 Images 也会在创建任务前拒绝请求。已有模型同样存在参数丢失。兼容层仅构造单轮内容、IMAGE 和比例，省略了原生尺寸、思考、编辑、工具等配置。

## What Changes

- 精确识别 Banana 3，复用既有分组权限、账号选择、模型映射和计费链路。
- 在 Gemini 的 /v1/images/generations/async 与 /v1/images/edits/async 接受带 model 的 generateContent JSON。允许继续使用 prompt 以及原有 multipart 编辑。支持简写 prompt 配合原生 generationConfig。
- 在入队前校验输入并审核本轮用户内容。保留原生内容顺序和配置，执行时在实际上游请求边界验证。
- 将图片和预览按顺序交付。保留 MIME、署名来源和多轮重建所需索引与签名，单独处理 Cloud Storage 引用。
- 提供按模型和能力拆分的验收样例。区分网关传参、上游接受和文件实测。

## Capabilities

### New Capabilities

- `gemini-async-images` 负责 Gemini 图片模型识别、原生请求转换、提交审核及结果交付。

### Modified Capabilities

现有 openspec/specs 没有对应的已归档规格。

## Impact

涉及 Go 图片适配器、任务提交审核、图片结果转存、定向测试和 Images 文档。客户端延用现有 URL、任务 ID、鉴权和轮询状态。原生模式新增可选字段。无需修改任务表、Redis 结构或客户端认证方式。

## Non-goals

不增加 Google Interactions、Batch 或流式接口。不改变已有分组能力、价格、数据库和 CI。8K 定价是单独决策。
