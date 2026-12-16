// Package images bounds image input for model context.
//
// WHAT: Decodes JPEG, PNG, and GIF data and re-encodes it as JPEG whose longest
// side is at most the configured bound; other formats are an explicit error.
// HOW:  Scales down proportionally and never upscales, so image token cost and
// session size stay bounded regardless of the source image.
package images
