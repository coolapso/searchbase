---
title: "API Reference"
weight: 30
---

You can also build your own scripts or use LangChain / LlamaIndex by hitting the standard REST API.

**Note:** A fully interactive Swagger UI is available at `http://localhost:8080/docs` to test and explore the API.

## Web Search
**Endpoint:** `POST /api/v1/search`

**Request:**
```json
{
  "query": "kubernetes 1.30 release notes",
  "engine": "auto",
  "region": "wt-wt",
  "timelimit": "d",
  "safesearch": "moderate",
  "page": 1
}
```

**Additional Optional Parameters:**
- `limit`: Optional upper bound for returned search results. Omit it or set `0` to use the provider or search engine default. Some providers cap this value or apply it after receiving results.
- `engine`: The search engine to query (e.g., `"auto"`, `"google"`, `"duckduckgo"`). Defaults to `"auto"` (searches all engines and deduplicates). **Note:** Only applies if the server is configured to use the `ddgs` or `searxng` provider.
- `region`: Region or locale hint (e.g., `"wt-wt"`, `"us-en"`). Provider support differs. Brave maps supported country-language style values such as `"us-en"` to Brave `country=US` and `search_lang=en`; unsupported country or language parts are omitted.
- `timelimit`: Time limit for the search (`"d"`=day, `"w"`=week, `"m"`=month, `"y"`=year). Leave empty for no limit.
- `safesearch`: Safe search filtering (`"on"`, `"moderate"`, `"off"`). Defaults to `"moderate"`.
- `page`: The page number of results to fetch. Defaults to `1`.
- `provider`: Use only this one of the server's configured providers (e.g., `"mojeek"`), with no fallback to another.
- `mode`: How to use the configured providers for this search: `"fallback"`, `"round_robin"`, or `"aggregate"`. Defaults to the server's `SEARCHBASE_SEARCH_MODE`. Ignored when `provider` is set. See [Using Several Providers](/docs/self-hosting/#using-several-providers).

Staan supports `region` values `us-en`, `fr-fr`, and `de-de`; empty and other values use `us-en`, because Staan has no worldwide market and would otherwise default to `fr-fr`. It returns ten results per page and truncates smaller positive `limit` values locally. Pages above 4 cap at 4; nonpositive pages use page 1. Staan ignores `engine`, `timelimit`, and `safesearch`. Queries over 400 characters are rejected upstream (REST 502). These mappings also apply to MCP `web_search`.

**Response:**
```json
[
  {
    "title": "Kubernetes 1.30: ...",
    "url": "https://kubernetes.io/...",
    "snippet": "Short description from the search engine..."
  }
]
```

The `X-Searchbase-Providers` response header names the providers that answered, separated by commas (e.g., `staan,mojeek`). MCP `web_search` takes the same parameters and ends its results with a `Providers` line instead.

**Errors:**
- `400`: Invalid request payload, missing `query`, or a `provider` or `mode` this server does not have.
- `502`: The search provider, or every one asked when there are several, failed: its request failed, returned a non-success status, or returned an invalid response. Provider errors are safe public messages that do not include search queries, request bodies, tokens, or raw upstream URLs.
- `500`: Unexpected gateway failure.

## Fetch URL
**Endpoint:** `POST /api/v1/fetch`

**Request:**
```json
{
  "url": "https://kubernetes.io/blog/...",
  "js_render": false
}
```
*(With the default Crawl4AI worker, set `js_render: true` when JavaScript is needed. The optional Lightpanda worker always executes JavaScript and ignores this field.)*

**Response:**
```json
{
  "title": "",
  "url": "https://kubernetes.io/blog/...",
  "snippet": "",
  "markdown": "## Kubernetes 1.30\n\nThe new release features..."
}
```

### Fetch errors

Fetch failures retain the JSON shape `{"error":"not_found"}` and use these
fixed categories and HTTP statuses. These mappings are also described in the
generated Swagger UI at `/docs`:

| Category | REST status | Meaning |
| --- | --- | --- |
| `not_found` | 404 | Upstream returned 404 or 410. |
| `forbidden` | 403 | Upstream returned 401 or 403. |
| `robots_denied` | 403 | The page is disallowed by robots.txt. |
| `rate_limited` | 429 | Upstream returned 429. |
| `timeout` | 504 | Upstream timeout or extraction deadline expired. |
| `unreachable` | 502 | DNS/connect failure; also private-network blocking in Lightpanda 1.0.0. |
| `upstream_error` | 502 | Other upstream HTTP error. |
| `extraction_failed` | 500 | Unclassified failure, invalid browser output, or empty/oversized Markdown. |

Detailed upstream classification is available with the Lightpanda worker.
Legacy Crawl4AI messages and unknown worker errors become `extraction_failed`.
Malformed gateway requests still return 400. No raw upstream error, response
body, or fetched URL is included in fetch failure responses. Successful fetch
responses are unchanged. Clients that previously treated every extraction
failure as HTTP 500 must now handle the statuses above.
