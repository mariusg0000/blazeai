// Package usage normalizes provider token usage.
//
// WHAT: Converts the raw usage objects of every supported provider protocol into
// one provider-neutral record (prompt, cached, uncached, cache-write,
// completion, and reasoning tokens plus a cache status).
// HOW:  Pure JSON decoding with no network or persistence; callers record the
// normalized values for context accounting and per-session token analytics.
package usage
