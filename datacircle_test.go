package datacircle

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/timeout"
)

// stand is a stand-in for the API: each call is recorded, and answer says what it gives.
type stand struct {
	mu     sync.Mutex
	calls  []*http.Request
	answer func(w http.ResponseWriter, r *http.Request, n int)
	srv    *httptest.Server
}

func newStand(t *testing.T, answer func(w http.ResponseWriter, r *http.Request, n int)) *stand {
	s := &stand{answer: answer}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.calls = append(s.calls, r)
		n := len(s.calls)
		s.mu.Unlock()
		s.answer(w, r, n)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *stand) last() *http.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.calls) == 0 {
		return nil
	}
	return s.calls[len(s.calls)-1]
}

func (s *stand) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

// gzipped writes body packed when the call asks for gzip, as the API does.
func gzipped(w http.ResponseWriter, r *http.Request, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(status)
		zw := gzip.NewWriter(w)
		zw.Write([]byte(body))
		zw.Close()
		return
	}
	w.WriteHeader(status)
	w.Write([]byte(body))
}

const (
	apisBody     = `[{"api":"Employee email","slug":"email-finder","plans":5473,"providers":300,"sheetPage":"https://datacircle.dev/email-finder-api-pricing","bestPage":"https://datacircle.dev/best-email-finder-api","best":{"provider":"GetProspect","plan":"Growth 50k","score":84.2,"perThousand":7.98}},{"api":"Domain WHOIS","slug":"domain-whois","plans":3,"providers":2,"sheetPage":null,"bestPage":null,"best":null}]`
	planJSON     = `{"provider":"GetProspect","api":"Employee email","plan":"Growth 50k","rank":1,"score":84.2,"perThousand":7.98,"notFoundPerThousand":0,"billing":"monthly","pay":399,"currency":"USD","website":"https://getprospect.com","pricingPage":"https://getprospect.com/pricing","page":"https://datacircle.dev/getprospect-growth-50k","latencyMs":812}`
	bestBody     = `{"api":"Employee email","slug":"email-finder","sheetPage":"https://datacircle.dev/email-finder-api-pricing","bestPage":"https://datacircle.dev/best-email-finder-api","total":5473,"plans":[` + planJSON + `]}`
	plansBody    = `{"total":326,"offset":5,"plans":[` + planJSON + `]}`
	providerBody = `{"provider":"Bright Data","slug":"bright-data","website":"https://brightdata.com","apis":[{"api":"Employee profile","slug":"linkedin-profile","rank":87,"sheetPage":"https://datacircle.dev/linkedin-profile-api-pricing","bestPage":null,"planCount":3,"plans":[` + planJSON + `]}]}`
	notFound     = `{"error": "no API has the slug nope", "slugs": ["email-finder", "domain-whois"]}`
)

// api answers as the API does on each path.
func api(w http.ResponseWriter, r *http.Request, _ int) {
	switch {
	case r.URL.Path == "/apis":
		gzipped(w, r, 200, apisBody)
	case r.URL.Path == "/apis/email-finder/best":
		gzipped(w, r, 200, bestBody)
	case strings.HasPrefix(r.URL.Path, "/apis/") && strings.HasSuffix(r.URL.Path, "/best"):
		gzipped(w, r, 404, notFound)
	case r.URL.Path == "/plans" && r.URL.Query().Get("limit") == "abc":
		gzipped(w, r, 400, `{"error": "limit must be a whole number"}`)
	case r.URL.Path == "/plans":
		gzipped(w, r, 200, plansBody)
	case r.URL.Path == "/providers/bright-data":
		gzipped(w, r, 200, providerBody)
	default:
		gzipped(w, r, 404, `{"error": "no provider has this slug"}`)
	}
}

func TestClientCalls(t *testing.T) {
	s := newStand(t, api)
	c := NewClient(&Options{BaseURL: s.srv.URL + "/"})
	ctx := context.Background()

	apis, err := c.ListAPIs(ctx)
	if err != nil || len(apis) != 2 || apis[0].Slug != "email-finder" || apis[0].Best == nil || *apis[0].Best.Score != 84.2 ||
		apis[1].Best != nil || apis[1].SheetPage != "" {
		t.Fatalf("ListAPIs: %+v %v", apis, err)
	}
	r := s.last()
	if r.Header.Get("Accept-Encoding") != "gzip" || r.Header.Get("User-Agent") != "fiber-datacircle/"+Version ||
		r.Header.Get("Accept") != "application/json" || r.URL.RawQuery != "" {
		t.Fatalf("ListAPIs asked %v %q", r.Header, r.URL.RawQuery)
	}

	best, err := c.BestPlans(ctx, "email-finder", &BestPlansOptions{Limit: 3})
	if err != nil || best.Total != 5473 || len(best.Plans) != 1 || *best.Plans[0].Rank != 1 || best.Plans[0].Billing != "monthly" ||
		*best.Plans[0].Pay != 399 || best.Plans[0].Page == "" {
		t.Fatalf("BestPlans: %+v %v", best, err)
	}
	if !bytes.Contains(best.Plans[0].Raw, []byte(`"latencyMs":812`)) {
		t.Fatalf("Raw lost a key: %s", best.Plans[0].Raw)
	}
	if q := s.last().URL.RawQuery; q != "limit=3" {
		t.Fatalf("BestPlans asked %q", q)
	}
	if _, err := c.BestPlans(ctx, "email-finder", nil); err != nil || s.last().URL.RawQuery != "" {
		t.Fatalf("BestPlans with no options asked %q: %v", s.last().URL.RawQuery, err)
	}

	found, err := c.SearchPlans(ctx, &SearchOptions{API: "Employee email", Query: "get prospect", Sort: "price", Limit: 5, Offset: 5})
	if err != nil || found.Total != 326 || found.Offset != 5 || len(found.Plans) != 1 {
		t.Fatalf("SearchPlans: %+v %v", found, err)
	}
	if q := s.last().URL.Query(); q.Get("api") != "Employee email" || q.Get("query") != "get prospect" || q.Get("sort") != "price" ||
		q.Get("limit") != "5" || q.Get("offset") != "5" || len(q) != 5 {
		t.Fatalf("SearchPlans asked %v", q)
	}
	if _, err := c.SearchPlans(ctx, nil); err != nil || s.last().URL.RawQuery != "" {
		t.Fatalf("SearchPlans with no options asked %q: %v", s.last().URL.RawQuery, err)
	}

	p, err := c.Provider(ctx, "bright-data", &ProviderOptions{Plans: "best"})
	if err != nil || p.Provider != "Bright Data" || len(p.APIs) != 1 || *p.APIs[0].Rank != 87 || p.APIs[0].PlanCount != 3 ||
		p.APIs[0].BestPage != "" || len(p.APIs[0].Plans) != 1 {
		t.Fatalf("Provider: %+v %v", p, err)
	}
	if q := s.last().URL.RawQuery; q != "plans=best" {
		t.Fatalf("Provider asked %q", q)
	}

	// A slug is one segment of the path, whatever it holds.
	_, err = c.BestPlans(ctx, "a b/c?d", nil)
	if got := s.last().URL.EscapedPath(); got != "/apis/a%20b%2Fc%3Fd/best" {
		t.Fatalf("slug sent as %q", got)
	}
	var e *Error
	if !errors.As(err, &e) || e.Status != 404 || e.APIStatus != 404 || e.Message != "no API has the slug nope" ||
		!bytes.Contains(e.Body, []byte(`"slugs"`)) {
		t.Fatalf("404: %#v", err)
	}
	_, err = c.SearchPlans(ctx, &SearchOptions{Query: "x", Limit: -1})
	if q := s.last().URL.Query().Get("limit"); q != "-1" {
		t.Fatalf("a limit out of range is the API's to refuse, sent %q", q)
	}
}

func TestClientGzipWithAnyTransport(t *testing.T) {
	// A transport that unpacks nothing itself still gets the answer packed, and the client unpacks it.
	s := newStand(t, api)
	c := NewClient(&Options{BaseURL: s.srv.URL, HTTPClient: &http.Client{Transport: &http.Transport{DisableCompression: true}}})
	apis, err := c.ListAPIs(context.Background())
	if err != nil || len(apis) != 2 {
		t.Fatalf("%v %v", apis, err)
	}
	// And an answer that comes unpacked is read as it is.
	plain := newStand(t, func(w http.ResponseWriter, r *http.Request, _ int) { w.Write([]byte(apisBody)) })
	if apis, err := NewClient(&Options{BaseURL: plain.srv.URL}).ListAPIs(context.Background()); err != nil || len(apis) != 2 {
		t.Fatalf("%v %v", apis, err)
	}
}

func TestClientFailures(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name       string
		answer     func(w http.ResponseWriter, r *http.Request, n int)
		status     int
		apiStatus  int
		message    string
		retryAfter string
		calls      int
	}{
		{"429 once is waited for", func(w http.ResponseWriter, r *http.Request, n int) {
			if n == 1 {
				w.Header().Set("Retry-After", "1")
				gzipped(w, r, 429, `{"error": "more than 60 calls in a minute"}`)
				return
			}
			gzipped(w, r, 200, apisBody)
		}, 0, 0, "", "", 2},
		{"429 twice", func(w http.ResponseWriter, r *http.Request, n int) {
			w.Header().Set("Retry-After", "1")
			gzipped(w, r, 429, `{"error": "more than 60 calls in a minute"}`)
		}, 429, 429, "more than 60 calls in a minute", "1", 2},
		{"400 in its words", func(w http.ResponseWriter, r *http.Request, n int) {
			gzipped(w, r, 400, `{"error": "limit must be a whole number"}`)
		}, 400, 400, "limit must be a whole number", "", 1},
		{"4xx with no words", func(w http.ResponseWriter, r *http.Request, n int) {
			w.WriteHeader(403)
			w.Write([]byte("<html>no</html>"))
		}, 403, 403, "403 Forbidden", "", 1},
		{"500", func(w http.ResponseWriter, r *http.Request, n int) {
			gzipped(w, r, 500, `{"error": "boom"}`)
		}, 502, 500, "datacircle: 500 Internal Server Error", "", 1},
		{"HTML on 200", func(w http.ResponseWriter, r *http.Request, n int) {
			w.Write([]byte("<html>maintenance</html>"))
		}, 502, 200, "datacircle: 200 OK", "", 1},
		{"JSON of another shape", func(w http.ResponseWriter, r *http.Request, n int) {
			w.Write([]byte(`{"apis": 1}`))
		}, 502, 200, "datacircle: json: cannot unmarshal object into Go value of type []datacircle.API", "", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newStand(t, tc.answer)
			start := time.Now()
			apis, err := NewClient(&Options{BaseURL: s.srv.URL}).ListAPIs(ctx)
			if s.count() != tc.calls {
				t.Fatalf("%d calls, want %d", s.count(), tc.calls)
			}
			if tc.calls == 2 && time.Since(start) < time.Second {
				t.Fatalf("Retry-After not waited")
			}
			if tc.status == 0 {
				if err != nil || len(apis) != 2 {
					t.Fatalf("%v %v", apis, err)
				}
				return
			}
			var e *Error
			if !errors.As(err, &e) || e.Status != tc.status || e.APIStatus != tc.apiStatus || e.Message != tc.message ||
				e.RetryAfter != tc.retryAfter {
				t.Fatalf("got %#v", err)
			}
		})
	}
}

func TestClientNoAnswer(t *testing.T) {
	hang := newStand(t, func(w http.ResponseWriter, r *http.Request, n int) { <-r.Context().Done() })
	start := time.Now()
	_, err := NewClient(&Options{BaseURL: hang.srv.URL, Timeout: 300 * time.Millisecond}).ListAPIs(context.Background())
	var e *Error
	if !errors.As(err, &e) || e.Status != 504 || e.APIStatus != 0 || e.Message != "datacircle: no answer in 300ms" ||
		time.Since(start) > 2*time.Second {
		t.Fatalf("timeout: %#v", err)
	}

	// The timeout bounds a 429's wait too.
	slow := newStand(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Retry-After", "30")
		gzipped(w, r, 429, `{"error": "more than 60 calls in a minute"}`)
	})
	start = time.Now()
	_, err = NewClient(&Options{BaseURL: slow.srv.URL, Timeout: 500 * time.Millisecond}).ListAPIs(context.Background())
	if !errors.As(err, &e) || e.Status != 504 || time.Since(start) > 2*time.Second {
		t.Fatalf("timeout on a 429's wait: %#v", err)
	}

	// The caller's context ends the call with its own error.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err = NewClient(&Options{BaseURL: hang.srv.URL, Timeout: time.Minute}).ListAPIs(ctx)
	if !errors.Is(err, context.DeadlineExceeded) || errors.As(err, &e) {
		t.Fatalf("caller's context: %#v", err)
	}

	// A port nothing listens on.
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	l.Close()
	_, err = NewClient(&Options{BaseURL: "http://" + addr}).ListAPIs(context.Background())
	if !errors.As(err, &e) || e.Status != 502 || !strings.Contains(e.Message, "connection refused") || e.Unwrap() == nil {
		t.Fatalf("refused: %#v", err)
	}
}

// app is a Fiber app with the routes under /datacircle and a route of its own using the middleware's client.
func app(client *Client, config ...fiber.Config) *fiber.App {
	a := fiber.New(config...)
	a.Use(Middleware(client))
	a.Get("/own", func(c fiber.Ctx) error {
		best, err := FromContext(c).BestPlans(c.Context(), c.Query("slug"), &BestPlansOptions{Limit: 1})
		if err != nil {
			var e *Error
			if errors.As(err, &e) {
				return c.Status(e.Status).JSON(fiber.Map{"error": e.Message})
			}
			return err
		}
		return c.JSON(fiber.Map{"first": best.Plans[0].Provider, "of": best.Total})
	})
	Register(a.Group("/datacircle"), client)
	return a
}

type answer struct {
	status int
	header http.Header
	body   string
}

// call asks a through app.Test, as Fiber's own tests do.
func call(t *testing.T, a *fiber.App, method, target string) answer {
	t.Helper()
	res, err := a.Test(httptest.NewRequest(method, target, nil), fiber.TestConfig{Timeout: 10 * time.Second, FailOnTimeout: true})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return answer{res.StatusCode, res.Header, string(b)}
}

// serve starts a on 127.0.0.1, for the calls of a real client.
func serve(t *testing.T, a *fiber.App) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go a.Listener(l, fiber.ListenConfig{DisableStartupMessage: true})
	t.Cleanup(func() { a.Shutdown() })
	return "http://" + l.Addr().String()
}

func get(t *testing.T, method, url string) answer {
	t.Helper()
	req, _ := http.NewRequest(method, url, nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return answer{res.StatusCode, res.Header, string(b)}
}

func TestRoutes(t *testing.T) {
	s := newStand(t, api)
	a := app(NewClient(&Options{BaseURL: s.srv.URL}))

	cases := []struct {
		path, status, body, asked string
	}{
		{"/datacircle/apis?limit=3&x=1", "200", apisBody, "/apis?"},
		{"/datacircle/apis/email-finder/best?limit=2&sort=price", "200", bestBody, "/apis/email-finder/best?limit=2"},
		{"/datacircle/plans?api=email-finder&query=get+prospect&sort=price&limit=5&offset=5&plans=all&key=s",
			"200", plansBody, "/plans?api=email-finder&limit=5&offset=5&query=get+prospect&sort=price"},
		{"/datacircle/plans?limit=2&limit=3&query=", "200", plansBody, "/plans?limit=2"},
		{"/datacircle/providers/bright-data?plans=best&limit=4", "200", providerBody, "/providers/bright-data?plans=best"},
		{"/datacircle/apis/nope/best", "404", notFound, "/apis/nope/best?"},
		{"/datacircle/apis/a%20b%2Fc/best", "404", notFound, "/apis/a%20b%2Fc/best?"},
		{"/datacircle/plans?limit=abc", "400", `{"error": "limit must be a whole number"}`, "/plans?limit=abc"},
		{"/datacircle/providers/nobody", "404", `{"error": "no provider has this slug"}`, "/providers/nobody?"},
	}
	for _, tc := range cases {
		a := call(t, a, "GET", tc.path)
		if itoa(a.status) != tc.status || a.body != tc.body || a.header.Get("Content-Type") != "application/json; charset=utf-8" {
			t.Fatalf("%s: %d %q %v", tc.path, a.status, a.body, a.header)
		}
		r := s.last()
		if asked := r.URL.EscapedPath() + "?" + r.URL.RawQuery; asked != tc.asked {
			t.Fatalf("%s asked %q, want %q", tc.path, asked, tc.asked)
		}
	}

	// HEAD answers as GET does, with no body.
	if a := call(t, a, "HEAD", "/datacircle/apis"); a.status != 200 || a.body != "" ||
		a.header.Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("HEAD: %+v", a)
	}
	// Other paths and methods aren't the routes'.
	before := s.count()
	for m, status := range map[string]int{"GET /datacircle/apis/email-finder": 404, "POST /datacircle/apis": 405,
		"GET /datacircle/providers": 404} {
		parts := strings.SplitN(m, " ", 2)
		if a := call(t, a, parts[0], parts[1]); a.status != status {
			t.Fatalf("%s: %+v", m, a)
		}
	}
	if s.count() != before {
		t.Fatalf("other paths called the API")
	}
	// The app's own route, through the middleware's client.
	if a := call(t, a, "GET", "/own?slug=email-finder"); a.status != 200 || a.body != `{"first":"GetProspect","of":5473}` {
		t.Fatalf("own route: %+v", a)
	}
	if a := call(t, a, "GET", "/own?slug=nope"); a.status != 404 || a.body != `{"error":"no API has the slug nope"}` {
		t.Fatalf("own route 404: %+v", a)
	}

	// Over a real listener, as a visitor calls it.
	u := serve(t, app(NewClient(&Options{BaseURL: s.srv.URL})))
	if a := get(t, "GET", u+"/datacircle/apis/email-finder/best?limit=2"); a.status != 200 || a.body != bestBody {
		t.Fatalf("listener: %+v", a)
	}
	if a := get(t, "HEAD", u+"/datacircle/providers/bright-data"); a.status != 200 || a.body != "" {
		t.Fatalf("listener HEAD: %+v", a)
	}
}

func TestRoutesUnescapePath(t *testing.T) {
	// An app that unescapes paths gives the slug unescaped: it is escaped once, never unescaped again.
	s := newStand(t, api)
	a := app(NewClient(&Options{BaseURL: s.srv.URL}), fiber.Config{UnescapePath: true})
	for path, asked := range map[string]string{
		"/datacircle/apis/a%20b/best":  "/apis/a%20b/best",
		"/datacircle/apis/100%25/best": "/apis/100%25/best",
		"/datacircle/providers/x%3Fy":  "/providers/x%3Fy",
	} {
		if a := call(t, a, "GET", path); a.status != 404 {
			t.Fatalf("%s: %+v", path, a)
		}
		if got := s.last().URL.EscapedPath(); got != asked {
			t.Fatalf("%s asked %q, want %q", path, got, asked)
		}
	}
	// Without it, a stray % is sent escaped as it came.
	u := serve(t, app(NewClient(&Options{BaseURL: s.srv.URL})))
	conn, err := net.Dial("tcp", strings.TrimPrefix(u, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.Write([]byte("GET /datacircle/apis/100%zz/best HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"))
	if b, _ := io.ReadAll(conn); !bytes.HasPrefix(b, []byte("HTTP/1.1 404")) {
		t.Fatalf("a stray %%: %.200s", b)
	}
	if got := s.last().URL.EscapedPath(); got != "/apis/100%25zz/best" {
		t.Fatalf("a stray %% asked %q", got)
	}
	if got := s.last().URL.EscapedPath(); got != "/apis/100%25zz/best" {
		t.Fatalf("a stray %% asked %q", got)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestRouteFailures(t *testing.T) {
	cases := []struct {
		name       string
		answer     func(w http.ResponseWriter, r *http.Request, n int)
		timeout    time.Duration
		status     int
		body       string
		retryAfter string
	}{
		{"429 twice", func(w http.ResponseWriter, r *http.Request, n int) {
			w.Header().Set("Retry-After", "1")
			gzipped(w, r, 429, `{"error": "more than 60 calls in a minute"}`)
		}, 0, 429, `{"error": "more than 60 calls in a minute"}`, "1"},
		{"500", func(w http.ResponseWriter, r *http.Request, n int) { gzipped(w, r, 500, `{"error": "boom"}`) }, 0,
			502, `{"error":"datacircle: 500 Internal Server Error"}`, ""},
		{"HTML", func(w http.ResponseWriter, r *http.Request, n int) { w.Write([]byte("<html>")) }, 0,
			502, `{"error":"datacircle: 200 OK"}`, ""},
		{"4xx with no words", func(w http.ResponseWriter, r *http.Request, n int) {
			w.WriteHeader(403)
			w.Write([]byte("<html>no</html>"))
		}, 0, 403, `{"error":"403 Forbidden"}`, ""},
		{"no answer", func(w http.ResponseWriter, r *http.Request, n int) { <-r.Context().Done() }, 300 * time.Millisecond,
			504, `{"error":"datacircle: no answer in 300ms"}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newStand(t, tc.answer)
			var handled []error
			a := fiber.New(fiber.Config{ErrorHandler: func(c fiber.Ctx, err error) error {
				handled = append(handled, err)
				return fiber.DefaultErrorHandler(c, err)
			}})
			Register(a, NewClient(&Options{BaseURL: s.srv.URL, Timeout: tc.timeout}))
			got := call(t, a, "GET", "/apis")
			if got.status != tc.status || got.body != tc.body || got.header.Get("Retry-After") != tc.retryAfter ||
				got.header.Get("Content-Type") != "application/json; charset=utf-8" {
				t.Fatalf("%+v", got)
			}
			if len(handled) != 0 {
				t.Fatalf("the app's error handler got %v", handled)
			}
		})
	}

	// The API unreachable.
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	l.Close()
	if a := call(t, app(NewClient(&Options{BaseURL: "http://" + addr})), "GET", "/datacircle/plans"); a.status != 502 ||
		!strings.Contains(a.body, "connection refused") {
		t.Fatalf("refused: %+v", a)
	}
}

func TestRequestContext(t *testing.T) {
	stopped := make(chan struct{}, 2)
	s := newStand(t, func(w http.ResponseWriter, r *http.Request, n int) {
		select {
		case <-r.Context().Done():
			stopped <- struct{}{}
		case <-time.After(10 * time.Second):
		}
	})
	client := NewClient(&Options{BaseURL: s.srv.URL})

	// An own route under Fiber's timeout middleware: the call stops at its deadline, which answers 408 (503 from
	// Fiber v3.6).
	a := fiber.New()
	a.Use(Middleware(client))
	a.Get("/own", timeout.New(func(c fiber.Ctx) error {
		_, err := FromContext(c).ListAPIs(c.Context())
		return err
	}, timeout.Config{Timeout: 300 * time.Millisecond}))
	if got := call(t, a, "GET", "/own"); got.status != 408 && got.status != 503 {
		t.Fatalf("own route under timeout: %+v", got)
	}
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("the API's call went on past the deadline")
	}

	// The routes, on a request whose context has a deadline: the call stops and its error goes to the app's error
	// handler.
	var handled []error
	a = fiber.New(fiber.Config{ErrorHandler: func(c fiber.Ctx, err error) error {
		handled = append(handled, err)
		return c.Status(503).SendString("late")
	}})
	a.Use(func(c fiber.Ctx) error {
		ctx, cancel := context.WithTimeout(c.Context(), 300*time.Millisecond)
		defer cancel()
		c.SetContext(ctx)
		return c.Next()
	})
	Register(a, client)
	start := time.Now()
	if got := call(t, a, "GET", "/providers/bright-data"); got.status != 503 || time.Since(start) > 3*time.Second {
		t.Fatalf("routes under a deadline: %+v", got)
	}
	if len(handled) != 1 || !errors.Is(handled[0], context.DeadlineExceeded) {
		t.Fatalf("the app's error handler got %v", handled)
	}
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("the API's call went on past the deadline")
	}
}

func TestMiddlewareClients(t *testing.T) {
	mine := NewClient(&Options{BaseURL: "http://127.0.0.1:1"})
	var got []*Client
	a := fiber.New()
	note := func(c fiber.Ctx) error { got = append(got, FromContext(c)); return nil }
	a.Get("/none", note)
	a.Get("/mine", Middleware(mine), note)
	a.Get("/nil", Middleware(nil), note)
	for _, p := range []string{"/none", "/mine", "/nil"} {
		call(t, a, "GET", p)
	}
	if len(got) != 3 || got[0] != shared || got[1] != mine || got[2] != shared || shared.base != BaseURL {
		t.Fatalf("%v", got)
	}
}
