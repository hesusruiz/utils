# htc

`htc` is a Go HTTP client wrapper scoped to a single downstream service. It provides fluent request building, configurable retries with exponential backoff, client-side rate limiting, `Retry-After` handling, and response decoding helpers.

A `*Client` is safe for concurrent use by multiple goroutines.

`htc` does not try to be a general purpose library. It is meant to be used for a single downstream service and provides the most common features needed for HTTP requests from a client-side perspective. It has the features that I find myself needing over and over again in my projects. Its code is a single Go file and should be easy to understand and follow (and amend if needed).

## Installation

```sh
go get github.com/hesusruiz/utils/htc
```

## Quick Start

```go
package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/hesusruiz/utils/htc"
)

func main() {
	client, err := htc.New("https://api.example.com/v1", &htc.Config{
		Timeout:     5 * time.Second,
		BearerToken: "my-token",
	})
	if err != nil {
		log.Fatal(err)
	}

	resp, err := client.R(context.Background()).
		PathParam("id", "42").
		QueryParam("filter", "active").
		Get("/users/{id}")
	if err != nil {
		log.Fatal(err)
	}
	if err := resp.StatusError(); err != nil {
		log.Fatal(err)
	}

	var user map[string]any
	if err := resp.JSON(&user); err != nil {
		log.Fatal(err)
	}
	fmt.Println(user)
}
```

## Creating a Client

```go
client, err := htc.New(baseURL, cfg)
```

### `baseURL` rules

- May be empty (`""`) if every request passes a full `http://` or `https://` URL as its path.
- If non-empty, must be a valid URL with an `http` or `https` scheme and a non-empty host. Surrounding whitespace and trailing slashes are trimmed.

### `Config` options

Passing `nil` uses all defaults (retries enabled for `GET`, no client-side rate limiting).

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `Timeout` | `time.Duration` | `10s` (`DefaultTimeout`) | Maximum duration for a single HTTP attempt. |
| `Headers` | `map[string]string` | `nil` | Default headers sent with every request (copied on construction). |
| `BearerToken` | `string` | `""` | Static Bearer token for the `Authorization` header. |
| `TokenProvider` | `func(context.Context) (string, error)` | `nil` | Called before each attempt (including retries) to obtain a Bearer token. |
| `MaxRetries` | `int` | `3` (`DefaultMaxRetries`) | Retries after the initial attempt. Set `< 0` (or `DisableRetries: true`) to disable retries. |
| `DisableRetries` | `bool` | `false` | Disables all retries. |
| `RetryPost` | `bool` | `false` | Enables retries for `POST` requests. |
| `RetryPut` | `bool` | `false` | Enables retries for `PUT` requests. |
| `RetryPatch` | `bool` | `false` | Enables retries for `PATCH` requests. |
| `RetryDelete` | `bool` | `false` | Enables retries for `DELETE` requests. |
| `InitialWait` | `time.Duration` | `200ms` (`DefaultInitialWait`) | Base backoff duration before the first retry. |
| `MaxWait` | `time.Duration` | `5s` (`DefaultMaxWait`) | Upper bound for exponential backoff (a larger `Retry-After` header still takes precedence). |
| `RateLimitMode` | `RateLimitMode` | `RateLimitNone` | Client-side rate limiting mode: `RateLimitNone`, `RateLimitSerial`, or `RateLimitTokenBucket`. |
| `MinInterval` | `time.Duration` | `100ms` (`DefaultMinInterval`) | Post-completion wait between requests when `RateLimitMode == RateLimitSerial`. |
| `RequestsPerSecond` | `float64` | `10.0` (`DefaultRequestsPerSecond`) | Refill rate when `RateLimitMode == RateLimitTokenBucket`. |
| `Burst` | `int` | `1` (`DefaultBurst`) | Burst capacity when `RateLimitMode == RateLimitTokenBucket`. |
| `MaxResponseBodySize` | `int64` | `10 MB` (`DefaultMaxResponseBodySize`) | Maximum response body size read into memory; larger responses return an error. |

## Making Requests

### Shorthand methods

```go
resp, err := client.Get(ctx, "/items")
resp, err := client.Post(ctx, "/items", payload)
resp, err := client.Put(ctx, "/items/1", payload)
resp, err := client.Patch(ctx, "/items/1", payload)
resp, err := client.Delete(ctx, "/items/1")
```

### Fluent builder

Use `client.R(ctx)` (passing `nil` defaults to `context.Background()`) to attach parameters, headers, tokens, or bodies before executing with `.Get(path)`, `.Post(path)`, `.Put(path)`, `.Patch(path)`, or `.Delete(path)`:

- `PathParam(key, value)` / `PathParams(map[string]string)`: replaces `{key}` placeholders in `path` using `url.PathEscape(value)`.
- `QueryParam(key, value)`: sets (replaces) a single query parameter.
- `QueryParams(url.Values)`: appends all key/value pairs to the request's query parameters.
- `Header(key, value)` / `Headers(map[string]string)`: sets per-request headers.
- `BearerToken(token)`: sets the Bearer token for this request.
- `Body(any)`: sets the request payload.
- `Form(url.Values)`: sets a form-encoded payload (`application/x-www-form-urlencoded`).

`client.BuildURL(path, pathParams, queryParams)` is also exported for resolving URLs using the same rules. If `path` starts with `http://` or `https://`, it is used as-is instead of joining with `baseURL`.

### Body serialization

The request body is serialized once before the first attempt so it can be replayed on retries:

| Body type | Wire format | Inferred `Content-Type` |
| --- | --- | --- |
| `nil` | Empty | None |
| `[]byte`, `string` | Raw bytes | None |
| `io.Reader` | Read into memory once as raw bytes | None |
| `url.Values` | URL-encoded form | `application/x-www-form-urlencoded` |
| Any other value (struct, map, slice, etc.) | `encoding/json` marshaled | `application/json` |

### Header and token precedence

1. `Config.Headers` are applied first.
2. Inferred `Content-Type` is applied only if `Content-Type` is not already set by `Config.Headers`.
3. Per-request `Header`/`Headers` are applied next and override both `Config.Headers` and the inferred `Content-Type`.
4. `Authorization: Bearer <token>` is set only if no `Authorization` header was explicitly provided. Token resolution order is:
   1. Per-request `Request.BearerToken`
   2. `Config.TokenProvider(ctx)`
   3. `Config.BearerToken`

## Responses

HTTP `4xx` and `5xx` responses do **not** return a Go `error`. A non-nil `error` is returned only when the request cannot be completed (invalid URL, body serialization failure, `TokenProvider` error, transport/timeout failure, context cancellation, or response body exceeding `MaxResponseBodySize`).

### Fields

- `StatusCode int`: HTTP status code (e.g., `200`).
- `Status string`: HTTP status text (e.g., `"200 OK"`).
- `Headers http.Header`: Cloned response headers.
- `Body []byte`: Raw response body bytes.
- `Attempts int`: Total number of attempts made.
- `Duration time.Duration`: Total elapsed time across all attempts, rate-limit waits, and retry backoffs.

### Methods

- `IsSuccess() bool`: `200 <= StatusCode <= 299`.
- `IsError() bool`: `StatusCode >= 400`.
- `IsCallerError() bool`: `400 <= StatusCode <= 499`.
- `IsServerError() bool`: `500 <= StatusCode <= 599`.
- `StatusError() error`: Returns `nil` for `2xx`, otherwise an error with the status code, status text, and response body.
- `String() string`: Returns `Body` as a string.
- `JSON(dest any) error`: Unmarshals `Body` into `dest` (returns an error if the body is empty or invalid JSON).
- `Map() (map[string]any, error)`: Unmarshals `Body` into a `map[string]any`.
- `List() ([]map[string]any, error)`: Unmarshals `Body` into a `[]map[string]any`.
- `Errorf(format string, a ...any) error`: Formats an error using `errl.Errorf`.

## Retries and Backoff

- By default, `GET` requests are retried up to `MaxRetries` (default `3`, for up to 4 total attempts).
- `POST`, `PUT`, `PATCH`, and `DELETE` are not retried unless `RetryPost`, `RetryPut`, `RetryPatch`, or `RetryDelete` is set to `true`.
- Retries are triggered on attempt errors or HTTP status codes `429`, `502`, `503`, and `504`.
- Retries stop immediately if the caller's context is canceled or its deadline expires.
- Backoff is calculated as `InitialWait * 2^(attempt-1)`, capped at `MaxWait`, then multiplied by a random jitter factor in `[0.75, 1.0]`.
- If the server returns a `Retry-After` header (delay-seconds or HTTP-date) larger than the computed backoff, `Retry-After` is used even if it exceeds `MaxWait`.
- Each retry is logged at `WARN` level via `log/slog`.

## Rate Limiting

Client-side rate limiting is disabled by default (`RateLimitNone`). `New` validates that parameters match the selected `RateLimitMode` and returns an error if parameters belonging to another mode are non-zero.

### `RateLimitNone` (default)

No client-side throttling. Concurrent requests run in parallel. Server `Retry-After` headers are still tracked on the `Client` and honored before subsequent attempts.

### `RateLimitSerial`

Serializes all requests on the `Client` so at most one request is in flight at a time, and waits until at least `MinInterval` (default `100ms`) after the previous request completes before starting the next. Useful for downstream servers that cannot handle concurrent calls or rapid back-to-back requests.

```go
client, err := htc.New("https://legacy.example.com", &htc.Config{
	RateLimitMode: htc.RateLimitSerial,
	MinInterval:   200 * time.Millisecond,
})
```

### `RateLimitTokenBucket`

Uses `golang.org/x/time/rate` with `RequestsPerSecond` (default `10.0`) and `Burst` (default `1`). Requests may run concurrently in flight up to the available burst tokens.

```go
client, err := htc.New("https://api.example.com", &htc.Config{
	RateLimitMode:     htc.RateLimitTokenBucket,
	RequestsPerSecond: 20,
	Burst:             5,
})
```

In all modes, when a server responds with a `Retry-After` header, the resulting cooldown deadline is recorded on the `Client` so other goroutines sharing the same `Client` also wait until the deadline passes.
