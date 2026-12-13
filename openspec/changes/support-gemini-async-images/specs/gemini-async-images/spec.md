## ADDED Requirements

### Requirement: Precisely recognize Gemini image models
The gateway SHALL recognize gemini-nano-banana-3 through the existing Gemini image predicate, including the models/ prefix and case variants. Group permission and routing restrictions MUST remain enforced.

#### Scenario: A permitted group uses Banana 3
- **WHEN** a client submits a valid Banana 3 image request
- **THEN** the async endpoint accepts the request with 202 and returns a task ID and poll URL

#### Scenario: A similarly named model is not an image model
- **WHEN** a client submits gemini-nano-banana-30 or custom-gemini-nano-banana-3
- **THEN** the gateway rejects the model before task creation

### Requirement: Preserve Gemini native image requests
The adapter SHALL retain generateContent content and configuration including nested extensions, explicit false values, media parts, roles and signatures. Only gateway controls SHALL be consumed by the Images endpoint. The async task MUST use the existing native Gemini pipeline.

#### Scenario: Replay a native request
- **WHEN** a client supplies model, contents, generationConfig and optional Gemini fields
- **THEN** a mock API key upstream receives POST to the corresponding generateContent URL and the same native JSON after removal of gateway controls

#### Scenario: Keep compatibility for existing clients
- **WHEN** a client uses a prompt and pixel dimensions on a previously supported model
- **THEN** the current aspect ratio conversion and independent n calls are retained

#### Scenario: Simplified request includes native options
- **WHEN** a client supplies prompt and generationConfig with an image size and thinking configuration
- **THEN** the gateway constructs user content and preserves those options in the native request

#### Scenario: Image-only upscaling
- **WHEN** a client supplies a photo and task UPSCALE without prompt
- **THEN** the native parts contain the photo without fabricated text or aspect ratio

#### Scenario: Conflicting or unusable input
- **WHEN** the request has prompt plus contents, incompatible dimensions and ratio, duplicate controls, streaming enabled or no usable user input
- **THEN** the gateway returns an explicit validation error before creating a task

### Requirement: Enforce existing moderation and ownership
The gateway MUST audit native user text and images before submission, and MUST restrict polls to the submitting user and API key.

#### Scenario: Native input is blocked
- **WHEN** the last user turn triggers the configured input policy
- **THEN** no task is created and no upstream call occurs

#### Scenario: Another API key polls the task
- **WHEN** a different key belonging to the same user polls
- **THEN** the gateway returns the standard task-not-found response

### Requirement: Deliver outputs and report failures faithfully
The adapter SHALL preserve ordered image outputs, MIME types and associated user-visible metadata without duplicating image payloads. It MUST honor existing storage and forced transfer policies.

#### Scenario: SVG and raster preview
- **WHEN** the provider returns an editable SVG and PNG preview
- **THEN** both artifacts retain the correct type and bytes and are distinguishable in the task result

#### Scenario: Authorized Cloud output
- **WHEN** the caller requested Cloud Storage delivery and the returned reference is within the permitted destination
- **THEN** the task exposes the reference separately from public URLs under the applicable transfer policy

#### Scenario: Upstream rejects a resolution
- **WHEN** an upstream group rejects 8K with HTTP 400
- **THEN** the task reports failed with the error and HTTP status and does not retry at a lower resolution
