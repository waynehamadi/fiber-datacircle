# fiber-datacircle

Find the best GTM APIs. We benchmark all the GTM APIs and we put the results on our website. GTM means go-to-market. GTM APIs are the APIs sales and marketing teams use.

Our website: https://datacircle.dev

This Go module is Fiber middleware. The middleware gives each request a Datacircle client. The client calls Datacircle's open API at https://api.datacircle.dev/v1. You need no key and no account.

| Method | What the method gives | Call |
| --- | --- | --- |
| `ListAPIs(ctx)` | Every GTM API on Datacircle, with the API's slug, number of plans, number of providers and best plan | `GET /apis` |
| `BestPlans(ctx, slug, &BestPlansOptions{Limit})` | One API's plans, best score out of 100 first. Each plan comes with a rank and a price per 1,000 calls | `GET /apis/{slug}/best` |
| `SearchPlans(ctx, &SearchOptions{API, Query, Sort, Limit, Offset})` | Plans that match a provider or plan name, on all APIs or on one API. You can sort them by score, provider or price | `GET /plans` |
| `Provider(ctx, slug, &ProviderOptions{Plans})` | The APIs a provider sells, and the provider's rank on each API | `GET /providers/{slug}` |

`Register` adds four routes to your app. The routes answer `GET /apis`, `GET /apis/{slug}/best`, `GET /plans` and `GET /providers/{slug}` from your app's own address. The module works on Fiber v3, with Go 1.25 or later.

## Install

```bash
go get github.com/waynehamadi/fiber-datacircle
```

## Add the middleware

```go
package main

import (
	"log"

	"github.com/gofiber/fiber/v3"
	datacircle "github.com/waynehamadi/fiber-datacircle"
)

func main() {
	app := fiber.New()
	app.Use(datacircle.Middleware(nil))

	app.Get("/best/:slug", func(c fiber.Ctx) error {
		best, err := datacircle.FromContext(c).BestPlans(c.Context(), c.Params("slug"),
			&datacircle.BestPlansOptions{Limit: 3})
		if err != nil {
			return c.Status(fiber.StatusBadGateway).JSON(fiber.Map{"error": err.Error()})
		}
		return c.JSON(best)
	})

	log.Fatal(app.Listen(":8080"))
}
```

`GET /best/email-finder` answers with the three best plans to find a person's work email. Each plan has a rank, a provider, a score, a price per 1,000 emails and a page on datacircle.dev.

Pass `c.Context()` to each method. Then the call stops at the request's deadline. Fiber's timeout middleware sets one such deadline.

## Add the routes

```go
datacircle.Register(app.Group("/datacircle"), nil)
```

| Path on your app | Datacircle API call |
| --- | --- |
| `GET /datacircle/apis` | `GET /apis` |
| `GET /datacircle/apis/:slug/best?limit=3` | `GET /apis/{slug}/best` |
| `GET /datacircle/plans?api=&query=&sort=&limit=&offset=` | `GET /plans` |
| `GET /datacircle/providers/:slug?plans=best` | `GET /providers/{slug}` |

The routes pass on the Datacircle API's JSON unchanged. The routes drop any query parameter unknown to the Datacircle API. Fiber adds a HEAD route to each GET route. `Register` takes a group or the app.

## Errors

A call that fails gives a `*datacircle.Error`. The routes answer with the error's status and the API's message. `GET /datacircle/apis/bright-data/best` answers with a 404 and the list of every API slug:

```json
{"error": "no API has the slug bright-data", "slugs": ["linkedin-profile", "people-enrichment", "..."]}
```

| Case | Status |
| --- | --- |
| The API refuses the call, like an unknown slug or a limit over 50 | The API's own 400 or 404 |
| More than 60 calls in a minute from your server | 429 with the API's `Retry-After`. The routes first wait the API's time and retry once |
| The API fails or can't be reached | 502 |
| No answer within `Timeout` | 504 |

The routes write the answers in this table themselves. Your error handler doesn't see those answers. Fiber's logger shows the status of each answer. On a request deadline, the routes give your error handler the context's error.

In your own routes, read the error with `errors.As`:

```go
app.Get("/plans/:slug", func(c fiber.Ctx) error {
	best, err := datacircle.FromContext(c).BestPlans(c.Context(), c.Params("slug"), nil)
	if err != nil {
		var e *datacircle.Error
		if errors.As(err, &e) {
			return c.Status(e.Status).JSON(fiber.Map{"error": e.Message})
		}
		return err // the request's deadline
	}
	return c.JSON(best.Plans)
})
```

`e.APIStatus` is the API's status. `e.Body` is the API's answer. On a 429, `e.RetryAfter` holds the API's `Retry-After`.

## Options

```go
client := datacircle.NewClient(&datacircle.Options{
	Timeout:    10 * time.Second,        // per call, the wait on a 429 too
	HTTPClient: &http.Client{},          // your own client, for a proxy or a test
	BaseURL:    "https://api.datacircle.dev/v1",
})
app.Use(datacircle.Middleware(client))
datacircle.Register(app.Group("/datacircle"), client)
```

Pass `nil` for the defaults: `http.DefaultClient` and no timeout. The client asks for gzip. Some responses are over 10 MB unzipped.

To call the API outside Fiber, use the client alone:

```go
client := datacircle.NewClient(nil)
apis, err := client.ListAPIs(context.Background())
```

Each `Plan` has the plan's main keys as fields. `plan.Raw` holds the whole plan, unchanged from the API.

## Ask for less

`Provider(ctx, slug, nil)` gives every plan of the provider on each API. For a big provider, the answer is many megabytes. Pass `&datacircle.ProviderOptions{Plans: "best"}` to get the provider's best plan on each API. Pass `Plans: "none"` to get the ranks alone. Over HTTP, add `?plans=best` or `?plans=none` to the URL.

## Links

- Datacircle: https://datacircle.dev
- The API's spec: https://api.datacircle.dev/v1/openapi.json
- The meaning of each key in a plan: https://datacircle.dev/fields

## License

MIT
