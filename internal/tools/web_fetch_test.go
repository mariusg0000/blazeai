package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func runWebFetch(t *testing.T, url string) string {
	t.Helper()
	args, _ := json.Marshal(map[string]string{"purpose": "test", "url": url})
	return NewWebFetchTool().Execute(context.Background(), args)
}

func TestWebFetchNilContext(t *testing.T) {
	args, _ := json.Marshal(map[string]string{"purpose": "test", "url": "https://example.com/"})
	//lint:ignore SA1012 intentional nil context, audit LOW 22 regression test
	if got := NewWebFetchTool().Execute(nil, args); got != "error: context is nil" {
		t.Fatalf("Execute(nil ctx) = %q, want context error", got)
	}
}

func TestWebFetchHTML(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<html><head><title>My Title</title><style>.x{color:red}</style></head><body>
<nav>NAVTEXT</nav><script>var SCRIPTTEXT=1;</script>
<h2>Heading</h2><p>Some   paragraph <a href="/rel">link</a>.</p>
<ul><li>item one</li></ul>
<table><tr><td>a</td><td>b</td></tr></table>
<div hidden>HIDDENTEXT</div></body></html>`)
	}))
	defer srv.Close()
	out := runWebFetch(t, srv.URL+"/page")
	for _, want := range []string{"url: " + srv.URL + "/page", "title: My Title", "## Heading", "Some paragraph link (" + srv.URL + "/rel).", "- item one", "a | b"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	for _, bad := range []string{"NAVTEXT", "SCRIPTTEXT", "color:red", "HIDDENTEXT"} {
		if strings.Contains(out, bad) {
			t.Errorf("output contains %q:\n%s", bad, out)
		}
	}
}

func TestWebFetchHiddenElements(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<html><body>
<div style="DISPLAY : none">DISPLAYNONE</div>
<div style="color:red; visibility : hidden">VISIBILITYHIDDEN</div>
<input type="hidden" value="INPUTHIDDENVALUE">
<input type="HIDDEN" value="INPUTHIDDENVALUE2">
<p>Visible <span style="display:none">INLINEHIDDEN</span> tail</p>
<div style="display:block">VISIBLEBLOCK</div>
<p style="color:red; visibility:visible">REDVISIBLE</p>
<input type="text" value="x">AFTERINPUT
</body></html>`)
	}))
	defer srv.Close()
	out := runWebFetch(t, srv.URL+"/page")
	for _, want := range []string{"Visible tail", "VISIBLEBLOCK", "REDVISIBLE", "AFTERINPUT"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	for _, bad := range []string{"DISPLAYNONE", "VISIBILITYHIDDEN", "INPUTHIDDENVALUE", "INPUTHIDDENVALUE2", "INLINEHIDDEN"} {
		if strings.Contains(out, bad) {
			t.Errorf("output contains %q:\n%s", bad, out)
		}
	}
}

func TestWebFetchPreSkipsDroppedSubtrees(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<html><body><pre><script>SCRIPT-PRE-PAYLOAD</script>visible-script</pre><pre><span style="display:none">HIDDEN-PRE-PAYLOAD</span>visible-hidden</pre></body></html>`)
	}))
	defer srv.Close()
	out := runWebFetch(t, srv.URL+"/page")
	for _, want := range []string{"visible-script", "visible-hidden"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	for _, bad := range []string{"SCRIPT-PRE-PAYLOAD", "HIDDEN-PRE-PAYLOAD"} {
		if strings.Contains(out, bad) {
			t.Errorf("output contains %q:\n%s", bad, out)
		}
	}
}

func TestWebFetchMissingContentType(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bad" {
			w.Header().Set("Content-Type", "%%%")
		} else {
			w.Header()["Content-Type"] = nil
		}
		fmt.Fprint(w, "body")
	}))
	defer srv.Close()
	for _, path := range []string{"/missing", "/bad"} {
		if out := runWebFetch(t, srv.URL+path); out != "error: missing Content-Type header" {
			t.Errorf("%s = %q, want missing Content-Type error", path, out)
		}
	}
}

func TestWebFetchTypesAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/txt":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "plain  body")
		case "/pdf":
			w.Header().Set("Content-Type", "application/pdf")
			fmt.Fprint(w, "%PDF")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	if out := runWebFetch(t, srv.URL+"/txt"); !strings.HasSuffix(out, "\n\nplain  body") {
		t.Errorf("text/plain = %q", out)
	}
	if out := runWebFetch(t, srv.URL+"/pdf"); out != "error: unsupported content type application/pdf" {
		t.Errorf("pdf = %q", out)
	}
	if out := runWebFetch(t, srv.URL+"/missing"); out != "error: HTTP 404 for "+srv.URL+"/missing" {
		t.Errorf("404 = %q", out)
	}
	if out := runWebFetch(t, "ftp://example.com/x"); !strings.HasPrefix(out, "error: ") {
		t.Errorf("ftp = %q", out)
	}
}

func TestWebFetchLongBodyCompleteAndRedirects(t *testing.T) {
	body := strings.Repeat("é", 20000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/big", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<html><body><p>"+body+"</p></body></html>")
	}))
	defer srv.Close()
	out := runWebFetch(t, srv.URL+"/start")
	if !strings.HasPrefix(out, "url: "+srv.URL+"/big\n") {
		t.Errorf("final url missing: %.80q", out)
	}
	if !strings.HasSuffix(out, "\n\n"+body) {
		t.Errorf("long body not returned complete: len %d", len(out))
	}
	if strings.Contains(out, "[truncated:") {
		t.Errorf("truncation line present")
	}
}

func TestWebFetchFormContentNotDropped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<html><body><form><p>FORMONLYTEXT</p></form></body></html>`)
	}))
	defer srv.Close()
	out := runWebFetch(t, srv.URL+"/page")
	if !strings.Contains(out, "FORMONLYTEXT") {
		t.Errorf("output missing form text:\n%s", out)
	}
}

func TestWebFetchHeaderContentNotDropped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<html><body><article><header><h1>HeadTitle</h1></header><p>body text</p></article></body></html>`)
	}))
	defer srv.Close()
	out := runWebFetch(t, srv.URL+"/page")
	if !strings.Contains(out, "HeadTitle") {
		t.Errorf("output missing header title text:\n%s", out)
	}
}

func TestWebFetchCharsetISO88591(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=iso-8859-1")
		fmt.Fprint(w, "<html><body><p>caf\xe9</p></body></html>")
	}))
	defer srv.Close()
	out := runWebFetch(t, srv.URL+"/page")
	if !strings.Contains(out, "caf\u00e9") {
		t.Errorf("output missing caf\u00e9:\n%s", out)
	}
}
