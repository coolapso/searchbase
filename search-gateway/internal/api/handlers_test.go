package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coolapso/searchbase/search-gateway/internal/scraper"
	"github.com/coolapso/searchbase/search-gateway/internal/search"
	"github.com/gin-gonic/gin"
)

// MockSearchProvider implements search.SearchProvider for testing
type MockSearchProvider struct {
	Err error
}

func (m *MockSearchProvider) Search(ctx context.Context, req search.Request) (search.Results, error) {
	if m.Err != nil {
		return nil, m.Err
	}

	return search.Results{
		{
			Title:   "Test Result",
			URL:     "http://example.com",
			Snippet: "Test snippet",
		},
	}, nil
}

func TestHandleSearchProviderError(t *testing.T) {
	gin.SetMode(gin.TestMode)

	scraperClient := scraper.NewScraperClient("http://example.com")
	apiServer := NewAPIServer(&MockSearchProvider{Err: errors.New("searxng search provider request failed")}, scraperClient, slog.Default())

	router := gin.New()
	apiServer.RegisterRoutes(router.Group("/api/v1"))

	bodyBytes, _ := json.Marshal(search.Request{Query: "secret private query"})
	req, _ := http.NewRequest(http.MethodPost, "/api/v1/search", bytes.NewBuffer(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusBadGateway {
		t.Fatalf("Expected status code 502, got %d", w.Code)
	}

	var resp ErrorResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("Failed to parse response: %v", err)
	}

	if resp.Error != "searxng search provider request failed" {
		t.Fatalf("Expected provider error message, got %s", resp.Error)
	}

	if bytes.Contains(w.Body.Bytes(), []byte("secret private query")) {
		t.Fatalf("Response leaked query: %s", w.Body.String())
	}
}

func TestHandleSearch(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// Create a mock scraper server
	mockScraperServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/extract" {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(scraper.ExtractResponse{
				Success: true,
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mockScraperServer.Close()

	scraperClient := scraper.NewScraperClient(mockScraperServer.URL)
	logger := slog.Default()
	apiServer := NewAPIServer(&MockSearchProvider{}, scraperClient, logger)

	router := gin.New()
	apiServer.RegisterRoutes(router.Group("/api/v1"))

	// Perform the test request
	reqBody := search.Request{
		Query: "test query",
		Limit: 1,
	}
	bodyBytes, _ := json.Marshal(reqBody)

	req, _ := http.NewRequest(http.MethodPost, "/api/v1/search", bytes.NewBuffer(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("Expected status code 200, got %d", w.Code)
	}

	var resp search.Results
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("Failed to parse response: %v", err)
	}

	if len(resp) != 1 {
		t.Fatalf("Expected 1 result, got %d", len(resp))
	}
}

func TestHandleFetch(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// Create a mock scraper server
	mockScraperServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/extract" {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(scraper.ExtractResponse{
				Markdown: "# Fetched Markdown",
				Success:  true,
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mockScraperServer.Close()

	scraperClient := scraper.NewScraperClient(mockScraperServer.URL)
	logger := slog.Default()
	apiServer := NewAPIServer(&MockSearchProvider{}, scraperClient, logger)

	router := gin.New()
	apiServer.RegisterRoutes(router.Group("/api/v1"))

	// Perform the test request
	reqBody := FetchRequest{
		URL: "http://example.com",
	}
	bodyBytes, _ := json.Marshal(reqBody)

	req, _ := http.NewRequest(http.MethodPost, "/api/v1/fetch", bytes.NewBuffer(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("Expected status code 200, got %d", w.Code)
	}

	var resp FetchResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("Failed to parse response: %v", err)
	}

	if resp.Markdown != "# Fetched Markdown" {
		t.Errorf("Expected fetched markdown, got %s", resp.Markdown)
	}
}

func TestHandleFetchFailureDoesNotLogURL(t *testing.T) {
	gin.SetMode(gin.TestMode)

	mockScraperServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer mockScraperServer.Close()

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	apiServer := NewAPIServer(&MockSearchProvider{}, scraper.NewScraperClient(mockScraperServer.URL), logger)

	router := gin.New()
	apiServer.RegisterRoutes(router.Group("/api/v1"))

	const targetURL = "https://private.example/secret-path"
	bodyBytes, _ := json.Marshal(FetchRequest{URL: targetURL})
	req, _ := http.NewRequest(http.MethodPost, "/api/v1/fetch", bytes.NewBuffer(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("Expected status code 500, got %d", w.Code)
	}

	if bytes.Contains(logs.Bytes(), []byte(targetURL)) {
		t.Fatalf("Fetch failure log leaked URL: %s", logs.String())
	}
}

func TestFetchFailureCategories(t *testing.T) {
	for _, tc := range []struct {
		category string
		status   int
	}{{"not_found", 404}, {"robots_denied", 403}, {"rate_limited", 429}, {"timeout", 504}, {"unreachable", 502}, {"unknown https://private.example", 500}} {
		worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(scraper.ExtractResponse{Error: tc.category})
		}))
		server := NewAPIServer(&MockSearchProvider{}, scraper.NewScraperClient(worker.URL), slog.Default())
		router := gin.New()
		router.POST("/fetch", server.HandleFetch)
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/fetch", strings.NewReader(`{"url":"https://private.example"}`))
		request.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(response, request)
		worker.Close()
		if response.Code != tc.status || strings.Contains(response.Body.String(), "private.example") {
			t.Fatalf("%s: %d %s", tc.category, response.Code, response.Body.String())
		}
		expected := tc.category
		if tc.status == 500 {
			expected = "extraction_failed"
		}
		var result ErrorResponse
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.Error != expected {
			t.Fatalf("unexpected response %s", response.Body.String())
		}
	}
}

type detailedMockProvider struct {
	MockSearchProvider
	resp search.Response
	err  error
}

func (m *detailedMockProvider) SearchDetailed(context.Context, search.Request) (search.Response, error) {
	return m.resp, m.err
}

func TestHandleSearchDetailed(t *testing.T) {
	gin.SetMode(gin.TestMode)

	post := func(provider search.SearchProvider) *httptest.ResponseRecorder {
		router := gin.New()
		NewAPIServer(provider, scraper.NewScraperClient("http://example.com"), slog.Default()).RegisterRoutes(router.Group("/api/v1"))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/search", strings.NewReader(`{"query":"q","mode":"aggregate"}`)))
		return w
	}

	w := post(&detailedMockProvider{resp: search.Response{Results: search.Results{}, Providers: []string{"staan", "mojeek"}}})
	if w.Code != http.StatusOK || w.Header().Get("X-Searchbase-Providers") != "staan,mojeek" {
		t.Errorf("Expected 200 naming both providers, got %d and %q", w.Code, w.Header().Get("X-Searchbase-Providers"))
	}

	if w := post(&detailedMockProvider{err: &search.RequestError{}}); w.Code != http.StatusBadRequest {
		t.Errorf("Expected 400 for a request the server can't serve, got %d", w.Code)
	}
}
