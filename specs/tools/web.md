# Web

WHAT: Two native tools give the model the web: `fetch` reads one URL as compact text, `search` queries one configured backend (DuckDuckGo, Brave, or Serper); the console command `/search` selects the backend and stores its API key.
HOW: Both tools run in-process over the Go HTTP client with no external program; HTML is reduced to readable text with `golang.org/x/net/html`; the search backend is an explicit config value and a failure is reported, never answered by another backend.

## Scope
The `fetch` and `search` tools (main agent and worker children, every transport), the `search` config section, and the console `/search` command. Not covered: JavaScript rendering, logins or cookies, PDF and image extraction, news/image/video search.

## Requirements

### [X] fetch
Args: `purpose`, `url` (http or https only). One GET with a 30 s timeout, at most 5 redirects, a 5 MiB body cap, and the `blazeai/<version>` User-Agent. Content by type: `text/html` is reduced to text (scripts, styles, navigation, header, footer, forms, and hidden elements dropped; headings, paragraphs, list items, table rows, preformatted text, and links as `text (url)` kept, whitespace collapsed); `text/*`, JSON, and XML are returned as is; any other type is an error naming it. Output: `url: <final url>`, `title: <title>` when present, then the whole text; large results are spilled by the runtime [output bound](../sessions/context-limits.md). A non-2xx status is `error: HTTP <code> for <url>`; a body over 5 MiB is an error.
Rationale: the raw HTML of a page is mostly markup; reduced text keeps the page useful at a fraction of the tokens.
Sources: `internal/tools/fetch.go`, `prompts/tools/fetch.md`, `internal/runtime/runtime.go`

### [X] search
Args: `purpose`, `query`, optional `count` (1–10, default 5). The backend comes from `search.backend`. Output, one block per result: `<n>. <title>`, `<url>`, `<snippet>` (snippet tags stripped, at most 300 characters); no results returns `no results`. Backends:
- `duckduckgo`: no key; POST `https://html.duckduckgo.com/html/` form `q`; results from the `result__a` links (`uddg` redirect URLs decoded to the target) and `result__snippet`; HTTP 202/403/429, or a page with no results and no "No results" text, is an error suggesting `/search` to switch to a keyed backend; consecutive calls in one process are spaced at least 5 s apart.
- `brave`: GET `https://api.search.brave.com/res/v1/web/search` (`q`, `count`), header `X-Subscription-Token`; `web.results[]` `title`, `url`, `description`.
- `serper`: POST `https://google.serper.dev/search` JSON `{q, num}`, header `X-API-KEY`; `organic[]` `title`, `link`, `snippet`.
Each request has a 20 s timeout. An HTTP or parse error is returned as the tool error with the backend name; no other backend is tried.
Rationale: the DuckDuckGo default works without an account; keyed backends exist because HTML scraping can be blocked at any time.
Sources: `internal/tools/search.go`, `prompts/tools/search.md`, `internal/runtime/runtime.go`

### [X] Search configuration
`config.json` holds `"search": {"backend": "duckduckgo", "keys": {"brave": "", "serper": ""}}`; `Default()` writes `duckduckgo`. Validation: `backend` is one of `duckduckgo`, `brave`, `serper` (missing or unknown is an error); a keyed backend requires its non-empty key. Keys are kept per backend so switching does not ask for them again. Keys never enter sessions or prompts.
Sources: `internal/config/config.go`

### [X] `/search` command
Console only, no arguments (any argument → `usage: /search`). Shows the `Search backend` picker ([console](../console/console.md#x-slash-commands-and-shortcuts)): `duckduckgo` (detail `no key`), `brave`, `serper`, the configured backend as current item; a cancel exits unchanged. For a keyed backend it reads the key as hidden input; with a saved key, an empty answer keeps it. Before saving it runs one test search (`blazeai`, count 1) through the chosen backend: success saves the backend (and key) and prints `Search backend: <name>`; failure prints the error and saves nothing.
Sources: `internal/console/console.go`, `internal/console/picker.go`

## Constraints
- DuckDuckGo has no public search API: the `duckduckgo` backend parses its HTML results page and breaks when that page changes or blocks the client.
- The search API terms and free tiers of Brave and Serper are set by those services.
