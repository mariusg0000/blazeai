package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func withDDG(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(h)
	old, oldGap := duckduckgoURL, duckduckgoGap
	duckduckgoURL, duckduckgoGap = srv.URL, 0
	t.Cleanup(func() { srv.Close(); duckduckgoURL, duckduckgoGap = old, oldGap })
}

func TestSearchDuckDuckGo(t *testing.T) {
	withDDG(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		_ = r.ParseForm()
		if r.PostForm.Get("q") != "go lang" {
			t.Errorf("q = %q", r.PostForm.Get("q"))
		}
		io.WriteString(w, `<html><body>
<a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgo.dev%2F&rut=x">Go <b>Dev</b></a>
<a class="result__snippet" href="x">The Go site</a>
<a class="result__a" href="https://example.com/">Example</a>
<a class="result__snippet" href="x">Second</a></body></html>`)
	})
	got, err := Search(context.Background(), "duckduckgo", "", "go lang", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != (SearchResult{"Go Dev", "https://go.dev/", "The Go site"}) || got[1].URL != "https://example.com/" {
		t.Fatalf("results = %+v", got)
	}
}

func TestSearchDuckDuckGoBlocked(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"202": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(202) },
	} {
		t.Run(name, func(t *testing.T) {
			withDDG(t, h)
			_, err := Search(context.Background(), "duckduckgo", "", "q", 5)
			if err == nil || !strings.Contains(err.Error(), "/search") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestSearchDuckDuckGoNoResults(t *testing.T) {
	withDDG(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "<html><body><p>nothing here</p></body></html>")
	})
	got, err := Search(context.Background(), "duckduckgo", "", "q", 5)
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
	tool := NewWebSearchTool(func() (string, string) { return "duckduckgo", "" })
	if out := tool.Execute(context.Background(), json.RawMessage(`{"purpose":"p","query":"q"}`)); out != "no results" {
		t.Fatalf("tool out = %q, want no results", out)
	}
}

func TestSearchDuckDuckGoSpacing(t *testing.T) {
	withDDG(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "No results") })
	duckduckgoGap = 200 * time.Millisecond
	start := time.Now()
	for i := 0; i < 2; i++ {
		if _, err := Search(context.Background(), "duckduckgo", "", "q", 1); err != nil {
			t.Fatal(err)
		}
	}
	if time.Since(start) < 200*time.Millisecond {
		t.Fatal("calls not spaced")
	}
}

func TestSearchBrave(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("X-Subscription-Token") != "k" ||
			r.URL.Query().Get("q") != "x y" || r.URL.Query().Get("count") != "3" {
			t.Errorf("bad request: %s %v %s", r.Method, r.Header, r.URL.RawQuery)
		}
		io.WriteString(w, `{"web":{"results":[{"title":"T","url":"https://a.b/","description":"D"}]}}`)
	}))
	defer srv.Close()
	old := braveURL
	braveURL = srv.URL
	defer func() { braveURL = old }()
	got, err := Search(context.Background(), "brave", "k", "x y", 3)
	if err != nil || len(got) != 1 || got[0] != (SearchResult{"T", "https://a.b/", "D"}) {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestSearchSerper(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.Method != http.MethodPost || r.Header.Get("X-API-KEY") != "k" || body["q"] != "x" || body["num"] != float64(2) {
			t.Errorf("bad request: %s %v %v", r.Method, r.Header, body)
		}
		io.WriteString(w, `{"organic":[{"title":"T","link":"https://a.b/","snippet":"S"}]}`)
	}))
	defer srv.Close()
	old := serperURL
	serperURL = srv.URL
	defer func() { serperURL = old }()
	got, err := Search(context.Background(), "serper", "k", "x", 2)
	if err != nil || len(got) != 1 || got[0] != (SearchResult{"T", "https://a.b/", "S"}) {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestSearchHTTP401NamesBackend(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }))
	defer srv.Close()
	oldB, oldS := braveURL, serperURL
	braveURL, serperURL = srv.URL, srv.URL
	defer func() { braveURL, serperURL = oldB, oldS }()
	for _, b := range []string{"brave", "serper"} {
		_, err := Search(context.Background(), b, "bad", "q", 1)
		if err == nil || !strings.Contains(err.Error(), b) || !strings.Contains(err.Error(), "401") {
			t.Fatalf("%s err = %v", b, err)
		}
	}
}

func TestSearchOverCapBody(t *testing.T) {
	big := strings.Repeat("x", webSearchMaxBody+1)
	limit := fmt.Sprint(webSearchMaxBody)
	check := func(backend string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), backend) || !strings.Contains(err.Error(), limit) {
			t.Fatalf("%s err = %v, want backend %q and limit %s", backend, err, backend, limit)
		}
		if strings.Contains(err.Error(), "invalid response") || strings.Contains(err.Error(), "blocked") {
			t.Fatalf("%s err = %v, want explicit over-cap error, not generic parse/blocked", backend, err)
		}
	}
	t.Run("brave", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, big) }))
		defer srv.Close()
		old := braveURL
		braveURL = srv.URL
		defer func() { braveURL = old }()
		_, err := Search(context.Background(), "brave", "k", "q", 1)
		check("brave", err)
	})
	t.Run("duckduckgo", func(t *testing.T) {
		withDDG(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, big)
		})
		_, err := Search(context.Background(), "duckduckgo", "", "q", 1)
		check("duckduckgo", err)
	})
}

func serperTool(t *testing.T, body string) *WebSearchTool {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) }))
	old := serperURL
	serperURL = srv.URL
	t.Cleanup(func() { srv.Close(); serperURL = old })
	return NewWebSearchTool(func() (string, string) { return "serper", "k" })
}

func TestWebSearchNilContext(t *testing.T) {
	tool := NewWebSearchTool(func() (string, string) { return "duckduckgo", "" })
	//lint:ignore SA1012 intentional nil context, audit LOW 22 regression test
	if got := tool.Execute(nil, json.RawMessage(`{"purpose":"p","query":"q"}`)); got != "error: context is nil" {
		t.Fatalf("Execute(nil ctx) = %q, want context error", got)
	}
	//lint:ignore SA1012 intentional nil context, audit LOW 22 regression test
	if _, err := Search(nil, "duckduckgo", "", "q", 5); err == nil || !strings.Contains(err.Error(), "context is nil") {
		t.Fatalf("Search(nil ctx) err = %v, want context error", err)
	}
}

func TestSearchNegativeCountNoPanic(t *testing.T) {
	withDDG(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `<html><body><a class="result__a" href="https://example.com/">Example</a></body></html>`)
	})
	got, err := Search(context.Background(), "duckduckgo", "", "q", -1)
	if err != nil || len(got) != 0 {
		t.Fatalf("Search(count=-1) = %v, %v, want empty results without panic", got, err)
	}
}

func TestWebSearchToolCountOutOfRange(t *testing.T) {
	tool := NewWebSearchTool(func() (string, string) { return "duckduckgo", "" })
	for _, c := range []string{"0", "11", "-1"} {
		out := tool.Execute(context.Background(), json.RawMessage(`{"purpose":"p","query":"q","count":`+c+`}`))
		if !strings.HasPrefix(out, "error: ") {
			t.Fatalf("count %s: %q", c, out)
		}
	}
}

func TestWebSearchToolFormat(t *testing.T) {
	long := strings.Repeat("x", 400)
	tool := serperTool(t, `{"organic":[{"title":"A","link":"https://a/","snippet":"<b>Hi</b> &amp; bye"},{"title":"B","link":"https://b/","snippet":"`+long+`"}]}`)
	out := tool.Execute(context.Background(), json.RawMessage(`{"purpose":"p","query":"q"}`))
	want := "1. A\nhttps://a/\nHi & bye\n\n2. B\nhttps://b/\n" + strings.Repeat("x", 300)
	if out != want {
		t.Fatalf("out = %q", out)
	}
}

func TestWebSearchToolNoResults(t *testing.T) {
	tool := serperTool(t, `{"organic":[]}`)
	if out := tool.Execute(context.Background(), json.RawMessage(`{"purpose":"p","query":"q"}`)); out != "no results" {
		t.Fatalf("out = %q", out)
	}
}

func TestWebSearchDescriptionLoads(t *testing.T) {
	r := NewRegistry(realDocs(t))
	r.Register(NewWebSearchTool(func() (string, string) { return "duckduckgo", "" }))
	defs := AllToOpenAI(r)
	if len(defs) != 1 || defs[0].Function.Name != "web_search" || defs[0].Function.Description == "" {
		t.Fatalf("web_search definition = %+v", defs)
	}
}
