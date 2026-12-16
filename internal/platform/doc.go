// platform/doc.go — OS detection, shell selection, and platform-aware path handling.
// Linux only: detects linux at runtime and rejects any other OS. Selects the
// Linux shell chain (bash->sh). Provides platform-aware
// quoting, path separators, and environment variable syntax helpers.
// Layer: platform abstraction. Dependencies: none (standard library only).
package platform
