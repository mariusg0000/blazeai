# Image input

WHAT: Images enter the model's context only through the `read_file` tool, resized so their token cost and session size stay bounded.
HOW: `read_file` detects image files by header, resizes them with `internal/images`, and returns structured parts; transports never attach images themselves.

## Scope
Image resizing, delivery to the model through `read_file`, provider lowering of image parts, Telegram photos.

## Requirements

### [X] Resize bound
Config `max_image_long_size` (default 1024; a value below 1 fails validation with `max_image_long_size must be at least 1`). `ResizeToJPEG` scales the longest side down to the bound proportionally, never upscales, and always outputs JPEG (quality 80). JPEG, PNG, and GIF decode via stdlib; anything else is an explicit error, never a pass-through.
Rationale: image token cost scales with pixel dimensions, and the base64 rides in `session.json` and is re-sent on every LLM iteration until compaction.
Sources: `internal/images/images.go`, `internal/config/config.go`

### [X] Tool-only delivery
`read_file` on a file whose header is JPEG/PNG/GIF (source cap 20 MB) returns an envelope text part (`<file_content path>` + `image WxH`) plus one `image_url` data-URI part; other files keep the text behavior. Tools implementing `tools.ContentExecutor` return structured content for the persisted tool message plus a short display string (`image: <path> (WxH)`); turn-budget suffixes append as a trailing text part. Re-read dedup recognizes the envelope inside parts and blanks the earlier copy. Provider lowering of tool-result images: Anthropic and both Responses dialects convert them; Google appends `inlineData` parts after the `functionResponse` in the same user turn. Compaction summaries ignore image parts.
Rationale: one path (a tool) means the model loads an image only when it judges it needed; the image hint lives only in the `read_file` description, costing no prompt paragraph. Typed or dragged paths in the console stay plain text.
Sources: `internal/tools/read_file.go`, `internal/provider/anthropic_messages.go`, `internal/provider/openai_responses.go`, `internal/provider/google_generate_content.go`

### [X] Telegram photos
A photo is downloaded (largest variant, 20 MB cap), saved as original bytes to `<session>/images/<file_unique_id>.jpg`, and delivered as a plain text turn naming the path (caption first when present), which the model loads via `read_file` ([telegram](../telegram/telegram.md)). Failures reply `error: ...` and start no turn. Worker children receive no images (task text only).
Sources: `internal/telegram/images.go`, `internal/telegram/telegram.go`
