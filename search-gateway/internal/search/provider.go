package search

import (
	"context"
	"fmt"
	"strings"

	"github.com/coolapso/searchbase/search-gateway/internal/settings"
)

// Request contains the normalized search parameters accepted by the REST API,
// MCP tool, and provider implementations.
type Request struct {
	Query      string `json:"query" binding:"required" example:"who is the president" description:"The search query to look for"`
	Limit      int    `json:"limit,omitempty" example:"3" description:"Optional upper bound for returned search results. Omit or set to 0 to use the provider or search engine default."`
	Engine     string `json:"engine,omitempty" example:"auto" description:"The search engine to query (e.g., 'google', 'duckduckgo'). Defaults to 'auto' (all engines). Note: Only applies if the server uses the 'ddgs' or 'searxng' provider."`
	Region     string `json:"region,omitempty" example:"wt-wt" description:"The region to search in (e.g., 'wt-wt', 'us-en'). Staan supports us-en, fr-fr, de-de; other values use us-en."`
	TimeLimit  string `json:"timelimit,omitempty" example:"d" description:"Time limit for the search ('d' for day, 'w' for week, 'm' for month, 'y' for year). Leave empty for no limit. Ignored by Staan."`
	SafeSearch string `json:"safesearch,omitempty" example:"moderate" description:"Safe search filtering ('on', 'moderate', 'off'). Ignored by Staan."`
	Provider   string `json:"provider,omitempty" example:"staan" description:"Use only this configured provider, with no fallback to another. Omit to use the server's search mode."`
	Mode       string `json:"mode,omitempty" enums:"fallback,round_robin,aggregate" example:"fallback" description:"How to use the configured providers, for this search: 'fallback', 'round_robin' or 'aggregate'. Omit to use the server's search mode. Ignored when provider is set."`
	Page       int    `json:"page,omitempty" example:"1" description:"The page number of results to fetch. Staan uses pages 1-4, caps higher values at 4, and treats omitted or nonpositive values as page 1."`
}

// Result represents a single search hit returned by a provider.
type Result struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
}

// Results is the compact, provider-neutral list returned to API and MCP clients.
type Results []Result

// SearchProvider defines the interface for different search engines.
type SearchProvider interface {
	Search(ctx context.Context, request Request) (Results, error)
}

// statusError is a provider's non-success HTTP status. Its message is safe to
// return to clients.
type statusError struct {
	provider string
	status   int
}

func (e *statusError) Error() string {
	return fmt.Sprintf("%s search provider returned status %d", e.provider, e.status)
}

// RequestError reports a search request that cannot be served as asked. Its
// message is safe to return to clients.
type RequestError struct {
	message string
}

func (e *RequestError) Error() string { return e.message }

// Normalize applies gateway-wide defaults that are independent of any provider.
// Provider-specific bounds and translations should stay in provider code.
func (r *Request) Normalize() {
	if r.SafeSearch == "" {
		r.SafeSearch = "moderate"
	}

	if r.TimeLimit != "" {
		switch strings.ToLower(r.TimeLimit) {
		case "d", "day":
			r.TimeLimit = "d"
		case "w", "week":
			r.TimeLimit = "w"
		case "m", "month":
			r.TimeLimit = "m"
		case "y", "year":
			r.TimeLimit = "y"
		default:
			r.TimeLimit = ""
		}
	}
}

// NewProvider builds the configured search backend from validated settings.
func NewProvider(provider *settings.SearchProvider) (SearchProvider, error) {
	switch provider.Name() {
	case "ddgs":
		return NewDDGSProvider(provider.Address()), nil
	case "searxng":
		return NewSearxngProvider(provider.Address()), nil
	case "searchbase_ddg":
		return NewDuckDuckGoProvider(), nil
	case "brave":
		return NewBraveProvider(provider.Token()), nil
	case "staan":
		return NewStaanProvider(provider.Token()), nil
	case "mojeek":
		return NewMojeekProvider(provider.Token()), nil
	}

	return nil, fmt.Errorf("unsupported provider: %s", provider.Name())
}
