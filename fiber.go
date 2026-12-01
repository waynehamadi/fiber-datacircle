package datacircle

import (
	"errors"
	"net/url"

	"github.com/gofiber/fiber/v3"
)

// localsKey is the key Middleware sets its Client under, in each request's Locals.
type localsKey struct{}

var shared = NewClient(nil)

// Middleware sets client on each request, read back by FromContext, then goes on. A nil client is one calling
// BaseURL with http.DefaultClient.
func Middleware(client *Client) fiber.Handler {
	if client == nil {
		client = shared
	}
	return func(c fiber.Ctx) error {
		c.Locals(localsKey{}, client)
		return c.Next()
	}
}

// FromContext gives the Client Middleware set on the request, or one calling BaseURL with http.DefaultClient where
// none did. Pass its methods c.Context(), so a deadline set on it (Fiber's timeout middleware) bounds the call.
func FromContext(c fiber.Ctx) *Client {
	if client, ok := c.Locals(localsKey{}).(*Client); ok {
		return client
	}
	return shared
}

// Register adds four routes to r (an app or a group), each answering one call of the API with its JSON from the
// app's own address: GET /apis, /apis/:slug/best, /plans and /providers/:slug, and HEAD as Fiber adds it to each GET
// route. Only the API's own query parameters are passed on. A call that fails answers in the API's status and words,
// as 404 {"error": "no API has the slug ...", "slugs": [...]}, a 429 with its Retry-After, an API down 502, past the
// Timeout 504. A nil client is one calling BaseURL with http.DefaultClient.
func Register(r fiber.Router, client *Client) {
	if client == nil {
		client = shared
	}
	routes := []struct {
		path string
		api  func(c fiber.Ctx) string
		keys []string
	}{
		{"/apis", func(fiber.Ctx) string { return "/apis" }, nil},
		{"/apis/:slug/best", func(c fiber.Ctx) string { return "/apis/" + segment(c, "slug") + "/best" }, []string{"limit"}},
		{"/plans", func(fiber.Ctx) string { return "/plans" }, []string{"api", "query", "sort", "limit", "offset"}},
		{"/providers/:slug", func(c fiber.Ctx) string { return "/providers/" + segment(c, "slug") }, []string{"plans"}},
	}
	for _, route := range routes {
		r.Get(route.path, handler(client, route.api, route.keys))
	}
}

// segment gives a path parameter escaped as one segment of the API's path. Fiber gives it as the visitor sent it,
// escapes and all, unless the app unescapes paths.
func segment(c fiber.Ctx, key string) string {
	value := c.Params(key)
	if !c.App().Config().UnescapePath {
		if unescaped, err := url.PathUnescape(value); err == nil {
			value = unescaped
		}
	}
	return url.PathEscape(value)
}

func handler(client *Client, path func(fiber.Ctx) string, keys []string) fiber.Handler {
	return func(c fiber.Ctx) error {
		q := url.Values{}
		for _, key := range keys {
			set(q, key, c.Query(key))
		}
		body, err := client.get(c.Context(), path(c), q)
		if err == nil {
			c.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSONCharsetUTF8)
			return c.Status(fiber.StatusOK).Send(body)
		}
		var e *Error
		if !errors.As(err, &e) {
			// The request's context ended (a deadline of Fiber's timeout middleware): its error, for it to answer.
			return err
		}
		if e.RetryAfter != "" {
			c.Set(fiber.HeaderRetryAfter, e.RetryAfter)
		}
		if e.Body != nil && isObject(e.Body) {
			c.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSONCharsetUTF8)
			return c.Status(e.Status).Send(e.Body)
		}
		return c.Status(e.Status).JSON(fiber.Map{"error": e.Message})
	}
}

// isObject says whether b is a JSON object, as the API's refusals are.
func isObject(b []byte) bool {
	for _, ch := range b {
		switch ch {
		case ' ', '\t', '\r', '\n':
			continue
		}
		return ch == '{'
	}
	return false
}
