// web_fetch.go — web_fetch tool: one HTTP GET returned as compact text.
//
// WHAT: Fetches an http/https URL and returns "url:", optional "title:", then the content
// (HTML reduced to text, text/JSON/XML as is), complete. Errors start with "error: ".
// HOW:  HTML is parsed with golang.org/x/net/html and rendered block by block; non-content
// elements are dropped. Integration boundary: the network (30 s timeout, 5 redirects, 5 MiB cap).
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"

	"github.com/mariusg0000/blazeai/internal/buildinfo"
)

const (
	webFetchTimeout      = 30 * time.Second
	webFetchMaxRedirects = 5
	webFetchMaxBody      = 5 << 20
)

// WebFetchArgs are the arguments for the web_fetch tool.
type WebFetchArgs struct {
	Purpose string `json:"purpose,omitempty"`
	URL     string `json:"url"`
}

// WebFetchTool fetches one URL as compact text.
type WebFetchTool struct{}

// NewWebFetchTool creates a WebFetchTool.
func NewWebFetchTool() *WebFetchTool { return &WebFetchTool{} }

// Name returns the tool's unique identifier.
func (t *WebFetchTool) Name() string { return "web_fetch" }

// FormatArgs formats a concise UI label.
func (t *WebFetchTool) FormatArgs(args json.RawMessage) string {
	parsed, err := ParseToolCallArgs[WebFetchArgs](args)
	if err != nil {
		return "Fetching URL"
	}
	if strings.TrimSpace(parsed.Purpose) != "" {
		return strings.TrimSpace(parsed.Purpose)
	}
	return truncateDisplay("Fetching: "+parsed.URL, 100)
}

// Parameters returns the JSON schema for the tool's parameters.
func (t *WebFetchTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"purpose": {"type": "string"},
			"url": {"type": "string"}
		},
		"required": ["purpose", "url"]
	}`)
}

// Execute fetches the URL and returns the formatted text or an "error: " string.
func (t *WebFetchTool) Execute(ctx context.Context, args json.RawMessage) string {
	if ctx == nil {
		return "error: context is nil"
	}
	parsed, err := ParseToolCallArgs[WebFetchArgs](args)
	if err != nil {
		return "error: " + err.Error()
	}
	u, err := url.Parse(parsed.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "error: url must be an absolute http or https URL"
	}

	client := &http.Client{
		Timeout: webFetchTimeout,
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) > webFetchMaxRedirects {
				return fmt.Errorf("stopped after %d redirects", webFetchMaxRedirects)
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "error: " + err.Error()
	}
	req.Header.Set("User-Agent", "blazeai/"+strings.TrimPrefix(buildinfo.Version, "v"))
	resp, err := client.Do(req)
	if err != nil {
		return "error: " + err.Error()
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Sprintf("error: HTTP %d for %s", resp.StatusCode, parsed.URL)
	}
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || mediaType == "" || !strings.Contains(mediaType, "/") {
		return "error: missing Content-Type header"
	}
	isHTML := mediaType == "text/html"
	if !isHTML && !isPlainTextType(mediaType) {
		return "error: unsupported content type " + mediaType
	}
	converted, err := charset.NewReader(resp.Body, resp.Header.Get("Content-Type"))
	if err != nil {
		return "error: " + err.Error()
	}
	body, err := io.ReadAll(io.LimitReader(converted, webFetchMaxBody+1))
	if err != nil {
		return "error: " + err.Error()
	}
	if len(body) > webFetchMaxBody {
		return "error: response body exceeds 5 MiB"
	}

	title, text := "", string(body)
	if isHTML {
		doc, err := html.Parse(strings.NewReader(text))
		if err != nil {
			return "error: " + err.Error()
		}
		title, text = renderHTML(doc, resp.Request.URL)
	}

	var out strings.Builder
	out.WriteString("url: " + resp.Request.URL.String() + "\n")
	if title != "" {
		out.WriteString("title: " + title + "\n")
	}
	out.WriteString("\n")
	out.WriteString(text)
	return out.String()
}

func isPlainTextType(mt string) bool {
	return strings.HasPrefix(mt, "text/") || mt == "application/json" || mt == "application/xml" ||
		strings.HasSuffix(mt, "+json") || strings.HasSuffix(mt, "+xml")
}

var webFetchDropped = map[string]bool{
	"script": true, "style": true, "noscript": true, "nav": true,
	"footer": true, "svg": true, "iframe": true, "head": true,
}

var webFetchBlocks = map[string]bool{
	"p": true, "div": true, "section": true, "article": true, "main": true, "aside": true,
	"ul": true, "ol": true, "table": true, "blockquote": true, "br": true, "hr": true,
	"dl": true, "dt": true, "dd": true, "figure": true, "figcaption": true, "tbody": true,
	"thead": true, "tfoot": true, "body": true, "html": true,
}

// htmlRenderer accumulates blocks; cur holds the inline text of the block being built.
type htmlRenderer struct {
	base   *url.URL
	blocks []string
	cur    strings.Builder
	prefix string
}

// renderHTML returns the document title and its text rendering.
func renderHTML(doc *html.Node, base *url.URL) (string, string) {
	r := &htmlRenderer{base: base}
	r.walk(doc)
	r.flush()
	return findTitle(doc), strings.Join(r.blocks, "\n\n")
}

func findTitle(n *html.Node) string {
	if n.Type == html.ElementNode && n.Data == "title" {
		return collapse(rawText(n))
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if t := findTitle(c); t != "" {
			return t
		}
	}
	return ""
}

// visibleRawText is rawText skipping subtrees the main walk drops (webFetchDropped or hidden).
func visibleRawText(n *html.Node) string {
	if n.Type == html.TextNode {
		return n.Data
	}
	if n.Type == html.ElementNode && (webFetchDropped[n.Data] || isHidden(n)) {
		return ""
	}
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		b.WriteString(visibleRawText(c))
	}
	return b.String()
}

func rawText(n *html.Node) string {
	if n.Type == html.TextNode {
		return n.Data
	}
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		b.WriteString(rawText(c))
	}
	return b.String()
}

func collapse(s string) string { return strings.Join(strings.Fields(s), " ") }

func isHidden(n *html.Node) bool {
	if n.Data == "input" && strings.EqualFold(attr(n, "type"), "hidden") {
		return true
	}
	for _, a := range n.Attr {
		switch {
		case a.Key == "hidden":
			return true
		case a.Key == "aria-hidden" && a.Val == "true":
			return true
		case a.Key == "style":
			style := strings.ToLower(strings.Join(strings.Fields(a.Val), ""))
			if strings.Contains(style, "display:none") || strings.Contains(style, "visibility:hidden") {
				return true
			}
		}
	}
	return false
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func (r *htmlRenderer) flush() {
	text := collapse(r.cur.String())
	r.cur.Reset()
	if text == "" {
		return
	}
	r.blocks = append(r.blocks, r.prefix+text)
	r.prefix = ""
}

func (r *htmlRenderer) walk(n *html.Node) {
	switch n.Type {
	case html.TextNode:
		r.cur.WriteString(n.Data)
		return
	case html.ElementNode:
	default:
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			r.walk(c)
		}
		return
	}
	if webFetchDropped[n.Data] || isHidden(n) {
		return
	}
	switch {
	case n.Data == "pre":
		r.flush()
		if text := strings.Trim(visibleRawText(n), "\n"); strings.TrimSpace(text) != "" {
			r.blocks = append(r.blocks, text)
		}
	case len(n.Data) == 2 && n.Data[0] == 'h' && n.Data[1] >= '1' && n.Data[1] <= '6':
		r.flush()
		r.prefix = strings.Repeat("#", int(n.Data[1]-'0')) + " "
		r.walkChildren(n)
		r.flush()
		r.prefix = ""
	case n.Data == "li":
		r.flush()
		r.prefix = "- "
		r.walkChildren(n)
		r.flush()
		r.prefix = ""
	case n.Data == "tr":
		r.flush()
		var cells []string
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.ElementNode && (c.Data == "td" || c.Data == "th") && !isHidden(c) {
				cells = append(cells, collapse(r.inline(c)))
			}
		}
		if row := strings.Join(cells, " | "); strings.TrimSpace(strings.ReplaceAll(row, "|", "")) != "" {
			r.blocks = append(r.blocks, row)
		}
	case n.Data == "a":
		r.cur.WriteString(r.inlineLink(n))
	case webFetchBlocks[n.Data]:
		r.flush()
		r.walkChildren(n)
		r.flush()
	default:
		r.walkChildren(n)
	}
}

func (r *htmlRenderer) walkChildren(n *html.Node) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		r.walk(c)
	}
}

// inline returns the text of n with links rendered, without block structure.
func (r *htmlRenderer) inline(n *html.Node) string {
	if n.Type == html.TextNode {
		return n.Data
	}
	if n.Type == html.ElementNode {
		if webFetchDropped[n.Data] || isHidden(n) {
			return ""
		}
		if n.Data == "a" {
			return r.inlineLink(n)
		}
	}
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		b.WriteString(r.inline(c))
	}
	return b.String()
}

// inlineLink renders "text (absolute url)" for http/https hrefs that differ from the text.
func (r *htmlRenderer) inlineLink(n *html.Node) string {
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		b.WriteString(r.inline(c))
	}
	text := collapse(b.String())
	href := attr(n, "href")
	if href == "" {
		return text
	}
	ref, err := url.Parse(strings.TrimSpace(href))
	if err != nil {
		return text
	}
	abs := r.base.ResolveReference(ref)
	if abs.Scheme != "http" && abs.Scheme != "https" {
		return text
	}
	if text == "" || text == href || text == abs.String() {
		return text
	}
	return text + " (" + abs.String() + ")"
}
