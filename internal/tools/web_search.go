// web_search.go — web_search tool: web search through one configured backend.
//
// WHAT: Search queries DuckDuckGo (HTML page, no key), Brave, or Serper and returns title/URL/snippet
// results; the web_search tool formats them compactly. Errors name the backend; no other backend is tried.
// HOW:  DuckDuckGo results are parsed from its HTML form response (redirect links decoded from "uddg"),
// calls spaced at least 5 s apart in-process. Integration boundary: the network (20 s timeout per request).
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/mariusg0000/blazeai/internal/buildinfo"
)

const (
	webSearchTimeout    = 20 * time.Second
	webSearchMaxBody    = 5 << 20
	webSearchSnippetMax = 300
	webSearchDefault    = 5
)

// Base URLs and spacing; variables only so tests can point them at a local server.
var (
	duckduckgoURL = "https://html.duckduckgo.com/html/"
	braveURL      = "https://api.search.brave.com/res/v1/web/search"
	serperURL     = "https://google.serper.dev/search"
	duckduckgoGap = 5 * time.Second

	duckduckgoMu   sync.Mutex
	duckduckgoLast time.Time
)

var errWebSearchBodyTooLarge = errors.New("response body exceeds limit")

// SearchResult is one search hit.
type SearchResult struct {
	Title, URL, Snippet string
}

// Search runs query on the named backend and returns at most count results.
func Search(ctx context.Context, backend, key, query string, count int) ([]SearchResult, error) {
	if ctx == nil {
		return nil, errors.New("search: context is nil")
	}
	if count < 0 {
		count = 0
	}
	var (
		results []SearchResult
		err     error
	)
	switch backend {
	case "duckduckgo":
		results, err = webSearchDuckDuckGo(ctx, query)
	case "brave":
		results, err = webSearchBrave(ctx, key, query, count)
	case "serper":
		results, err = webSearchSerper(ctx, key, query, count)
	default:
		return nil, fmt.Errorf("search: unknown backend %q", backend)
	}
	if err != nil {
		return nil, err
	}
	if len(results) > count {
		results = results[:count]
	}
	return results, nil
}

// webSearchDo sends req and returns the body; non-2xx statuses are errors naming the backend.
func webSearchDo(backend string, req *http.Request) ([]byte, int, error) {
	req.Header.Set("User-Agent", "blazeai/"+strings.TrimPrefix(buildinfo.Version, "v"))
	client := &http.Client{Timeout: webSearchTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("search %s: %w", backend, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, webSearchMaxBody+1))
	if err != nil {
		return nil, 0, fmt.Errorf("search %s: %w", backend, err)
	}
	if len(body) > webSearchMaxBody {
		return nil, resp.StatusCode, fmt.Errorf("search %s: %w: %d bytes", backend, errWebSearchBodyTooLarge, webSearchMaxBody)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, resp.StatusCode, fmt.Errorf("search %s: HTTP %d", backend, resp.StatusCode)
	}
	return body, resp.StatusCode, nil
}

func webSearchDuckDuckGo(ctx context.Context, query string) ([]SearchResult, error) {
	duckduckgoMu.Lock()
	if wait := duckduckgoGap - time.Since(duckduckgoLast); wait > 0 {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			duckduckgoMu.Unlock()
			return nil, ctx.Err()
		}
	}
	duckduckgoLast = time.Now()
	duckduckgoMu.Unlock()

	blocked := fmt.Errorf("search duckduckgo: blocked or challenged; use /search to switch to a keyed backend (brave or serper)")
	form := url.Values{"q": {query}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, duckduckgoURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("search duckduckgo: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	body, status, err := webSearchDo("duckduckgo", req)
	if errors.Is(err, errWebSearchBodyTooLarge) {
		return nil, err
	}
	if status == http.StatusAccepted || status == http.StatusForbidden || status == http.StatusTooManyRequests {
		return nil, blocked
	}
	if err != nil {
		return nil, err
	}
	doc, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return nil, fmt.Errorf("search duckduckgo: %w", err)
	}
	var results []SearchResult
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" {
			switch {
			case hasClass(n, "result__a"):
				results = append(results, SearchResult{Title: collapse(rawText(n)), URL: decodeDDGLink(attr(n, "href"))})
			case hasClass(n, "result__snippet") && len(results) > 0:
				results[len(results)-1].Snippet = collapse(rawText(n))
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	if len(results) == 0 && !strings.Contains(string(body), "No results") {
		return nil, blocked
	}
	return results, nil
}

func hasClass(n *html.Node, class string) bool {
	for _, c := range strings.Fields(attr(n, "class")) {
		if c == class {
			return true
		}
	}
	return false
}

// decodeDDGLink returns the target of a DuckDuckGo redirect link (uddg parameter), else the link itself.
func decodeDDGLink(href string) string {
	if strings.HasPrefix(href, "//") {
		href = "https:" + href
	}
	u, err := url.Parse(href)
	if err != nil {
		return href
	}
	if target := u.Query().Get("uddg"); target != "" {
		return target
	}
	return href
}

func webSearchBrave(ctx context.Context, key, query string, count int) ([]SearchResult, error) {
	q := url.Values{"q": {query}, "count": {fmt.Sprint(count)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, braveURL+"?"+q.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("search brave: %w", err)
	}
	req.Header.Set("X-Subscription-Token", key)
	req.Header.Set("Accept", "application/json")
	body, _, err := webSearchDo("brave", req)
	if err != nil {
		return nil, err
	}
	var data struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, fmt.Errorf("search brave: invalid response: %w", err)
	}
	var results []SearchResult
	for _, r := range data.Web.Results {
		results = append(results, SearchResult{r.Title, r.URL, r.Description})
	}
	return results, nil
}

func webSearchSerper(ctx context.Context, key, query string, count int) ([]SearchResult, error) {
	payload, _ := json.Marshal(map[string]any{"q": query, "num": count})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, serperURL, strings.NewReader(string(payload)))
	if err != nil {
		return nil, fmt.Errorf("search serper: %w", err)
	}
	req.Header.Set("X-API-KEY", key)
	req.Header.Set("Content-Type", "application/json")
	body, _, err := webSearchDo("serper", req)
	if err != nil {
		return nil, err
	}
	var data struct {
		Organic []struct {
			Title   string `json:"title"`
			Link    string `json:"link"`
			Snippet string `json:"snippet"`
		} `json:"organic"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, fmt.Errorf("search serper: invalid response: %w", err)
	}
	var results []SearchResult
	for _, r := range data.Organic {
		results = append(results, SearchResult{r.Title, r.Link, r.Snippet})
	}
	return results, nil
}

// WebSearchArgs are the arguments for the web_search tool.
type WebSearchArgs struct {
	Purpose string `json:"purpose,omitempty"`
	Query   string `json:"query"`
	Count   *int   `json:"count,omitempty"`
}

// WebSearchTool searches the web through the backend currently configured.
type WebSearchTool struct {
	config func() (backend, key string)
}

// NewWebSearchTool creates a WebSearchTool; config is read at each call so backend changes apply at once.
func NewWebSearchTool(config func() (backend, key string)) *WebSearchTool {
	return &WebSearchTool{config: config}
}

// Name returns the tool's unique identifier.
func (t *WebSearchTool) Name() string { return "web_search" }

// FormatArgs formats a concise UI label.
func (t *WebSearchTool) FormatArgs(args json.RawMessage) string {
	parsed, err := ParseToolCallArgs[WebSearchArgs](args)
	if err != nil {
		return "Searching the web"
	}
	if strings.TrimSpace(parsed.Purpose) != "" {
		return strings.TrimSpace(parsed.Purpose)
	}
	return truncateDisplay("Searching: "+parsed.Query, 100)
}

// Parameters returns the JSON schema for the tool's parameters.
func (t *WebSearchTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"purpose": {"type": "string"},
			"query": {"type": "string"},
			"count": {"type": "integer"}
		},
		"required": ["purpose", "query"]
	}`)
}

// Execute runs the search and returns numbered results or an "error: " string.
func (t *WebSearchTool) Execute(ctx context.Context, args json.RawMessage) string {
	if ctx == nil {
		return "error: context is nil"
	}
	parsed, err := ParseToolCallArgs[WebSearchArgs](args)
	if err != nil {
		return "error: " + err.Error()
	}
	if strings.TrimSpace(parsed.Query) == "" {
		return "error: query is empty"
	}
	count := webSearchDefault
	if parsed.Count != nil {
		count = *parsed.Count
	}
	if count < 1 || count > 10 {
		return "error: count must be between 1 and 10"
	}
	backend, key := t.config()
	results, err := Search(ctx, backend, key, parsed.Query, count)
	if err != nil {
		return "error: " + err.Error()
	}
	if len(results) == 0 {
		return "no results"
	}
	blocks := make([]string, len(results))
	for i, r := range results {
		blocks[i] = fmt.Sprintf("%d. %s\n%s\n%s", i+1, r.Title, r.URL, cleanSnippet(r.Snippet))
	}
	return strings.Join(blocks, "\n\n")
}

// cleanSnippet strips HTML tags, decodes entities, and cuts to 300 characters.
func cleanSnippet(s string) string {
	text := s
	if strings.ContainsAny(s, "<&") {
		if nodes, err := html.ParseFragment(strings.NewReader(s), &html.Node{Type: html.ElementNode, DataAtom: atom.Div, Data: "div"}); err == nil {
			var b strings.Builder
			for _, n := range nodes {
				b.WriteString(rawText(n))
			}
			text = b.String()
		}
	}
	text = collapse(text)
	if r := []rune(text); len(r) > webSearchSnippetMax {
		return string(r[:webSearchSnippetMax])
	}
	return text
}
