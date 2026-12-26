package search

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// DDGSProvider sends search requests to the internal DDGS microservice.
type DDGSProvider struct {
	client  *http.Client
	address string
	tracer  trace.Tracer
}

type ddgsSearchRequest struct {
	Query      string `json:"query"`
	Region     string `json:"region,omitempty"`
	Safesearch string `json:"safesearch,omitempty"`
	TimeLimit  string `json:"timelimit,omitempty"`
	MaxResults int    `json:"max_results,omitempty"`
	Page       int    `json:"page,omitempty"`
	Backend    string `json:"backend,omitempty"`
}

type ddgsResult struct {
	Title string `json:"title"`
	Href  string `json:"href"`
	Body  string `json:"body"`
}

type ddgsResponse struct {
	Results []ddgsResult `json:"results"`
}

// NewDDGSProvider creates a DDGS provider that targets the given service address.
func NewDDGSProvider(address string) *DDGSProvider {
	return &DDGSProvider{
		// TODO: Add any custom proxy/timeout configs here later
		client:  &http.Client{},
		address: address,
		tracer:  otel.Tracer("search-gateway"),
	}
}

// Search forwards the normalized request to DDGS and converts its results into
// the gateway's compact Result shape.
func (p *DDGSProvider) Search(ctx context.Context, req Request) (Results, error) {
	ctx, span := p.tracer.Start(ctx, "DDGSProvider.Search")
	defer span.End()

	span.SetAttributes(
		attribute.String("search.provider", "ddgs"),
	)

	httpReq, err := p.newRequest(ctx, req)
	if err != nil {
		errMsg := fmt.Errorf("failed to create ddgs search request")
		span.RecordError(errMsg)
		span.SetStatus(codes.Error, "failed to create new request")
		return nil, errMsg
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		errMsg := fmt.Errorf("ddgs search provider request failed")
		span.RecordError(errMsg)
		span.SetStatus(codes.Error, "http request failed")
		return nil, errMsg
	}
	//nolint:errcheck
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		errMsg := &statusError{provider: "ddgs", status: resp.StatusCode}
		span.RecordError(errMsg)
		span.SetStatus(codes.Error, "non-200 response")

		return nil, errMsg
	}

	var ddgsResults ddgsResponse
	if err := json.NewDecoder(resp.Body).Decode(&ddgsResults); err != nil {
		errMsg := fmt.Errorf("ddgs search provider returned an invalid response")
		span.RecordError(errMsg)
		span.SetStatus(codes.Error, "failed to decode response")
		return nil, errMsg
	}

	// Some of DDGS's engines return links relative to the engine's own site,
	// which lead nowhere for our callers.
	results := make(Results, 0, len(ddgsResults.Results))
	for _, r := range ddgsResults.Results {
		if !isWebURL(r.Href) {
			continue
		}
		results = append(results, Result{
			Title:   r.Title,
			URL:     r.Href,
			Snippet: r.Body,
		})
	}
	if len(results) == 0 && len(ddgsResults.Results) > 0 {
		errMsg := fmt.Errorf("ddgs search provider returned no usable links")
		span.RecordError(errMsg)
		span.SetStatus(codes.Error, "no usable links")
		return nil, errMsg
	}

	return results, nil
}

func isWebURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func (p *DDGSProvider) newRequest(ctx context.Context, req Request) (*http.Request, error) {
	searchUrl := fmt.Sprintf("%s/search/text", p.address)

	// DDGS owns backend-specific defaults and limits. Zero-value fields are
	// omitted so DDGS can use its configured defaults.
	r := ddgsSearchRequest{
		Query:      req.Query,
		Region:     req.Region,
		Safesearch: req.SafeSearch,
		TimeLimit:  req.TimeLimit,
		MaxResults: req.Limit,
		Page:       req.Page,
		Backend:    req.Engine,
	}

	jsonReq, err := json.Marshal(r)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	ddgsRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, searchUrl, bytes.NewBuffer(jsonReq))
	if err != nil {
		return nil, err
	}

	ddgsRequest.Header.Set("Content-Type", "application/json")

	return ddgsRequest, nil
}
