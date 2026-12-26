package search

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/coolapso/searchbase/search-gateway/internal/settings"
)

// providerCooldown is how long a provider that failed is tried last.
const providerCooldown = 30 * time.Second

// Response is a search's results and the providers that answered it.
type Response struct {
	Results   Results
	Providers []string
}

// Detailed searches with any provider, and says which providers answered if it
// is one that knows, as the Router does.
func Detailed(ctx context.Context, provider SearchProvider, req Request) (Response, error) {
	if detailed, ok := provider.(interface {
		SearchDetailed(context.Context, Request) (Response, error)
	}); ok {
		return detailed.SearchDetailed(ctx, req)
	}
	results, err := provider.Search(ctx, req)
	return Response{Results: results}, err
}

// Router is the SearchProvider that spreads searches over the configured
// providers. With a single provider it only passes searches on to it.
type Router struct {
	backends []*backend
	mode     string
	timeout  time.Duration
	tracer   trace.Tracer
	now      func() time.Time

	// mu guards the backends' cooldown and round-robin state.
	mu sync.Mutex
}

type backend struct {
	name     string
	provider SearchProvider
	weight   int

	current      int
	coolingUntil time.Time
}

// NewRouter builds the configured providers and the router in front of them.
func NewRouter(s *settings.Search) (*Router, error) {
	backends := make([]*backend, 0, len(s.Providers()))
	for _, p := range s.Providers() {
		provider, err := NewProvider(p)
		if err != nil {
			return nil, err
		}
		backends = append(backends, &backend{name: p.Name(), provider: provider, weight: p.Weight()})
	}

	return newRouter(backends, s.Mode(), s.ProviderTimeout()), nil
}

func newRouter(backends []*backend, mode string, timeout time.Duration) *Router {
	return &Router{
		backends: backends,
		mode:     mode,
		timeout:  timeout,
		tracer:   otel.Tracer("search-gateway"),
		now:      time.Now,
	}
}

// Search implements SearchProvider.
func (r *Router) Search(ctx context.Context, req Request) (Results, error) {
	resp, err := r.SearchDetailed(ctx, req)
	return resp.Results, err
}

// SearchDetailed answers a search and says which providers answered it. A
// request that names an unknown provider or mode fails with a *RequestError.
func (r *Router) SearchDetailed(ctx context.Context, req Request) (Response, error) {
	ctx, span := r.tracer.Start(ctx, "Router.Search")
	defer span.End()

	resp, err := r.route(ctx, req)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "search failed")
		return Response{}, err
	}

	span.SetAttributes(
		attribute.StringSlice("search.providers", resp.Providers),
		attribute.Int("search.results_count", len(resp.Results)),
	)
	return resp, nil
}

func (r *Router) route(ctx context.Context, req Request) (Response, error) {
	req.Normalize()

	mode := r.mode
	if req.Mode != "" {
		mode = strings.ToLower(req.Mode)
	}
	if !slices.Contains(settings.SearchModes, mode) {
		return Response{}, &RequestError{"unknown mode: use " + strings.Join(settings.SearchModes, ", ")}
	}

	// Whoever names a provider decides who gets the query, so no other one does.
	if req.Provider != "" {
		for _, b := range r.backends {
			if strings.EqualFold(b.name, req.Provider) {
				return r.firstOf(ctx, []*backend{b}, req)
			}
		}
		return Response{}, &RequestError{"unknown provider: this server has " + strings.Join(names(r.backends), ", ")}
	}

	switch mode {
	case settings.SearchModeAggregate:
		return r.aggregate(ctx, req)
	case settings.SearchModeRoundRobin:
		return r.firstOf(ctx, r.roundRobinOrder(), req)
	default:
		return r.firstOf(ctx, r.fallbackOrder(r.backends), req)
	}
}

// firstOf asks the backends one after another until one answers. An answer
// without results is an answer.
func (r *Router) firstOf(ctx context.Context, backends []*backend, req Request) (Response, error) {
	var errs []error
	for _, b := range backends {
		results, err := r.ask(ctx, b, req)
		if err == nil {
			return Response{Results: results, Providers: []string{b.name}}, nil
		}
		errs = append(errs, err)
		if ctx.Err() != nil {
			break
		}
	}
	return Response{}, joinErrors(errs)
}

// aggregate asks the backends at the same time and merges what they answer. It
// leaves out those that failed lately, so one that hangs doesn't slow down
// every search, and asks them only if no other answers.
func (r *Router) aggregate(ctx context.Context, req Request) (Response, error) {
	r.mu.Lock()
	healthy, cooling := r.byHealth(r.backends)
	r.mu.Unlock()
	if len(healthy) == 0 {
		healthy, cooling = cooling, nil
	}
	asked, left := splitByTimeLimit(healthy, req.TimeLimit)
	left = append(left, cooling...)

	limit := req.Limit
	if limit <= 0 {
		limit = aggregateDefaultLimit
	}
	each := req
	if limit <= aggregateDefaultLimit {
		// Full first pages: a page both find is worth more than either's order.
		each.Limit = aggregateDefaultLimit
	}

	lists := make([]Results, len(asked))
	errs := make([]error, len(asked))
	var wg sync.WaitGroup
	for i, b := range asked {
		wg.Go(func() { lists[i], errs[i] = r.ask(ctx, b, each) })
	}
	wg.Wait()

	var resp Response
	var answered []Results
	for i, b := range asked {
		if errs[i] == nil {
			answered = append(answered, lists[i])
			resp.Providers = append(resp.Providers, b.name)
		}
	}
	if len(answered) > 0 {
		resp.Results = merge(answered, limit)
		return resp, nil
	}

	if len(left) > 0 && ctx.Err() == nil {
		resp, err := r.firstOf(ctx, r.fallbackOrder(left), req)
		if err == nil {
			return resp, nil
		}
		errs = append(errs, err)
	}
	return Response{}, joinErrors(errs)
}

// ask sends the search to one backend and records whether it works.
func (r *Router) ask(ctx context.Context, b *backend, req Request) (Results, error) {
	askCtx := ctx
	if len(r.backends) > 1 {
		var cancel context.CancelFunc
		askCtx, cancel = context.WithTimeout(ctx, r.timeout)
		defer cancel()
	}

	results, err := b.provider.Search(askCtx, req)

	// A caller that went away or a refused query says nothing about the provider.
	if err != nil && (ctx.Err() != nil || refusedQuery(err)) {
		return nil, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		b.coolingUntil = r.now().Add(providerCooldown)
		return nil, err
	}
	b.coolingUntil = time.Time{}
	return results, nil
}

// fallbackOrder keeps the given order, with the backends that failed lately last.
func (r *Router) fallbackOrder(backends []*backend) []*backend {
	r.mu.Lock()
	defer r.mu.Unlock()

	healthy, cooling := r.byHealth(backends)
	return append(healthy, cooling...)
}

// roundRobinOrder puts the backend whose turn it is first, and the others after
// it as its fallbacks. Turns follow the weights, spread evenly: with weights 2
// and 1 they go a, b, a.
func (r *Router) roundRobinOrder() []*backend {
	r.mu.Lock()
	defer r.mu.Unlock()

	healthy, cooling := r.byHealth(r.backends)
	candidates := healthy
	if len(candidates) == 0 {
		candidates = cooling
	}

	total := 0
	var next *backend
	for _, b := range candidates {
		b.current += b.weight
		total += b.weight
		if next == nil || b.current > next.current {
			next = b
		}
	}
	next.current -= total

	order := []*backend{next}
	for _, b := range append(healthy, cooling...) {
		if b != next {
			order = append(order, b)
		}
	}
	return order
}

// byHealth splits the backends by whether they failed lately. It needs r.mu.
func (r *Router) byHealth(backends []*backend) (healthy, cooling []*backend) {
	now := r.now()
	for _, b := range backends {
		if now.Before(b.coolingUntil) {
			cooling = append(cooling, b)
		} else {
			healthy = append(healthy, b)
		}
	}
	return healthy, cooling
}

// splitByTimeLimit leaves out of an aggregated search the backends that would
// ignore its time limit: their older pages would mix with the others' results.
func splitByTimeLimit(backends []*backend, timeLimit string) (asked, left []*backend) {
	for _, b := range backends {
		if timeLimit != "" && ignoresTimeLimit(b.name, timeLimit) {
			left = append(left, b)
		} else {
			asked = append(asked, b)
		}
	}
	if len(asked) == 0 {
		return left, nil
	}
	return asked, left
}

func ignoresTimeLimit(provider, timeLimit string) bool {
	return provider == "staan" || (provider == "mojeek" && timeLimit == "w")
}

// refusedQuery tells a provider refusing this query, such as one that is too
// long, from a provider that doesn't work.
func refusedQuery(err error) bool {
	var status *statusError
	if !errors.As(err, &status) {
		return false
	}
	switch status.status {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusRequestURITooLong, http.StatusUnprocessableEntity:
		return true
	}
	return false
}

// joinErrors keeps a single provider's error as it is.
func joinErrors(errs []error) error {
	if len(errs) == 1 {
		return errs[0]
	}
	messages := make([]string, 0, len(errs))
	for _, err := range errs {
		messages = append(messages, err.Error())
	}
	return fmt.Errorf("all search providers failed: %s", strings.Join(messages, "; "))
}

func names(backends []*backend) []string {
	list := make([]string, 0, len(backends))
	for _, b := range backends {
		list = append(list, b.name)
	}
	return list
}
