package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"

	_ "github.com/coolapso/searchbase/search-gateway/docs"
	"github.com/coolapso/searchbase/search-gateway/internal/scraper"
	"github.com/coolapso/searchbase/search-gateway/internal/search"
	"github.com/gin-gonic/gin"
)

// FetchRequest is the public REST payload for extracting one known URL.
type FetchRequest struct {
	URL      string `json:"url" binding:"required" example:"https://example.com" description:"The exact URL of the webpage to fetch"`
	JSRender bool   `json:"js_render" example:"false" description:"Whether to use a headless browser to execute JavaScript"`
}

// FetchResponse is the public REST response returned after URL extraction.
type FetchResponse struct {
	Title    string `json:"title"`
	URL      string `json:"url"`
	Snippet  string `json:"snippet"`
	Markdown string `json:"markdown,omitempty"`
}

// ErrorResponse is the common JSON error shape returned by REST handlers.
type ErrorResponse struct {
	Error string `json:"error"`
}

// APIServer owns REST handlers and their shared dependencies.
type APIServer struct {
	SearchProvider search.SearchProvider
	ScraperClient  *scraper.ScraperClient
	logger         *slog.Logger
}

// NewAPIServer wires REST handlers to the configured search provider and worker client.
func NewAPIServer(provider search.SearchProvider, scraperClient *scraper.ScraperClient, logger *slog.Logger) *APIServer {
	return &APIServer{
		SearchProvider: provider,
		ScraperClient:  scraperClient,
		logger:         logger.With(slog.String("component", "api")),
	}
}

// providersHeader names the providers that answered a search, separated by
// commas, for callers that treat an aggregated search differently.
const providersHeader = "X-Searchbase-Providers"

// detailedSearcher is a search provider that says which providers answered.
type detailedSearcher interface {
	SearchDetailed(ctx context.Context, req search.Request) (search.Response, error)
}

// RegisterRoutes mounts the versioned REST API routes.
func (s *APIServer) RegisterRoutes(r *gin.RouterGroup) {
	r.POST("/search", s.HandleSearch)
	r.POST("/fetch", s.HandleFetch)
	r.GET("/healthz", s.HandleHealth)
}

// RegisterSwaggerRoutes exposes the generated Swagger UI.
func (s *APIServer) RegisterSwaggerRoutes(r *gin.Engine) {
	r.GET("/docs/*any", ginSwagger.WrapHandler(swaggerFiles.Handler))
	r.GET("/docs", func(c *gin.Context) {
		c.Redirect(http.StatusMovedPermanently, "/docs/index.html")
	})
}

// @Summary  API Health Check
// @ID healthCheck
// @Description  Checks the API server is running and responds with a 200 status.
// @Tags  Health Check
// @Accept plain
// @Produce plain
// @Success 200 {string} OK
// @Failure 400 {object} ErrorResponse
// @Router /api/v1/healthz [get]
func (s *APIServer) HandleHealth(c *gin.Context) {
	c.String(http.StatusOK, "OK")
}

// @Summary Search the Web
// @ID webSearch
// @Description Use this tool to search the internet for a general query. Do NOT use this if you already have a specific URL.
// @Description Staan returns up to ten results per page; smaller positive limits truncate locally. It supports us-en, fr-fr and de-de regions and pages 1-4 (higher pages cap at 4). Other and empty regions use us-en. Staan ignores engine, timelimit and safesearch; queries over 400 characters are rejected upstream.
// @Description With several providers configured, mode chooses how they are used: fallback asks them in order until one answers, round_robin takes turns, aggregate asks all of them and merges the results (one upstream call per provider). provider uses that one only, with no fallback.
// @Tags Search
// @Accept json
// @Produce json
// @Param request body search.Request true "Search request payload"
// @Success 200 {object} search.Results
// @Header 200 {string} X-Searchbase-Providers "The providers that answered, separated by commas"
// @Failure 400 {object} ErrorResponse "Invalid request, missing query, or a provider or mode this server doesn't have"
// @Failure 502 {object} ErrorResponse "Safe provider-specific error for upstream request, status or response failures"
// @Failure 500 {object} ErrorResponse
// @Router /api/v1/search [post]
func (s *APIServer) HandleSearch(c *gin.Context) {
	var req search.Request
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: "invalid request format or missing required fields"})
		return
	}

	if req.Query == "" {
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: "missing required field: query"})
		return
	}

	req.Normalize()

	resp, err := s.search(c.Request.Context(), req)
	var requestErr *search.RequestError
	if errors.As(err, &requestErr) {
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: requestErr.Error()})
		return
	}
	if err != nil {
		s.logger.Error("search provider error", "error", err)
		c.JSON(http.StatusBadGateway, ErrorResponse{Error: err.Error()})
		return
	}

	if len(resp.Providers) > 0 {
		c.Header(providersHeader, strings.Join(resp.Providers, ","))
	}
	c.JSON(http.StatusOK, resp.Results)
}

func (s *APIServer) search(ctx context.Context, req search.Request) (search.Response, error) {
	if detailed, ok := s.SearchProvider.(detailedSearcher); ok {
		return detailed.SearchDetailed(ctx, req)
	}
	results, err := s.SearchProvider.Search(ctx, req)
	return search.Response{Results: results}, err
}

// @Summary Get a website content
// @ID fetchUrl
// @Description Use this tool ONLY when you already have a specific, exact URL (http://...) that you want to extract and read. Do NOT pass search queries into this tool.
// @Description Fetch failures return fixed URL-free categories in the error field. Detailed upstream classification requires the Lightpanda worker; unknown or legacy worker failures return extraction_failed.
// @Tags fetchSingleUrl
// @Accept json
// @Produce json
// @Param request body FetchRequest true "Fetch request payload"
// @Success 200 {object} FetchResponse
// @Failure 400 {object} ErrorResponse "Invalid request format or missing required fields"
// @Failure 403 {object} ErrorResponse "forbidden (upstream 401/403) or robots_denied"
// @Failure 404 {object} ErrorResponse "not_found (upstream 404/410)"
// @Failure 429 {object} ErrorResponse "rate_limited (upstream 429)"
// @Failure 500 {object} ErrorResponse "extraction_failed (unclassified extraction failure)"
// @Failure 502 {object} ErrorResponse "unreachable (DNS/connect failure or private-network blocking) or upstream_error"
// @Failure 504 {object} ErrorResponse "timeout (upstream timeout or extraction deadline expired)"
// @Router /api/v1/fetch [post]
func (s *APIServer) HandleFetch(c *gin.Context) {
	var req FetchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: "invalid request format or missing required fields"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()

	markdown, scrapeErr := s.ScraperClient.Extract(ctx, req.URL, req.JSRender)
	if scrapeErr != nil {
		s.logger.Error("failed to scrape URL")
		category, status := scraper.FetchFailure(scrapeErr)
		c.JSON(status, ErrorResponse{Error: category})
		return
	}

	c.JSON(http.StatusOK, FetchResponse{
		URL:      req.URL,
		Markdown: markdown,
	})
}
