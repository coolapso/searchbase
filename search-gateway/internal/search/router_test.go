package search

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coolapso/searchbase/search-gateway/internal/settings"
)

type fakeProvider struct {
	urls  []string
	err   error
	hang  bool
	calls int
	last  Request
}

func (f *fakeProvider) Search(ctx context.Context, req Request) (Results, error) {
	f.calls++
	f.last = req
	if f.hang {
		<-ctx.Done()
		return nil, errors.New("fake search provider request failed")
	}
	if f.err != nil {
		return nil, f.err
	}
	return resultsOf(f.urls...), nil
}

func resultsOf(urls ...string) Results {
	results := make(Results, 0, len(urls))
	for _, u := range urls {
		results = append(results, Result{Title: u, URL: u})
	}
	return results
}

func urlsOf(results Results) []string {
	urls := make([]string, 0, len(results))
	for _, r := range results {
		urls = append(urls, r.URL)
	}
	return urls
}

func testRouter(mode string, staan, mojeek *fakeProvider) *Router {
	return newRouter([]*backend{
		{name: "staan", provider: staan, weight: 2},
		{name: "mojeek", provider: mojeek, weight: 1},
	}, mode, time.Second)
}

func mustSearch(t *testing.T, r *Router, req Request) Response {
	t.Helper()
	resp, err := r.SearchDetailed(context.Background(), req)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	return resp
}

func expectProviders(t *testing.T, resp Response, want ...string) {
	t.Helper()
	if !slices.Equal(resp.Providers, want) {
		t.Fatalf("Expected providers %v, got %v", want, resp.Providers)
	}
}

func TestRouter_Fallback(t *testing.T) {
	staan := &fakeProvider{urls: []string{"https://s.example"}}
	mojeek := &fakeProvider{urls: []string{"https://m.example"}}
	r := testRouter(settings.SearchModeFallback, staan, mojeek)

	expectProviders(t, mustSearch(t, r, Request{Query: "q"}), "staan")
	if mojeek.calls != 0 {
		t.Fatal("Expected the second provider not to be asked while the first works")
	}

	// No results is an answer, not a failure.
	staan.urls = nil
	expectProviders(t, mustSearch(t, r, Request{Query: "q"}), "staan")

	staan.err = &statusError{provider: "staan", status: 503}
	expectProviders(t, mustSearch(t, r, Request{Query: "q"}), "mojeek")

	// The failed provider is left alone for a while, then tried first again.
	staan.err, staan.calls = nil, 0
	expectProviders(t, mustSearch(t, r, Request{Query: "q"}), "mojeek")
	if staan.calls != 0 {
		t.Fatal("Expected a provider that just failed to be tried last")
	}
	r.now = func() time.Time { return time.Now().Add(providerCooldown + time.Second) }
	expectProviders(t, mustSearch(t, r, Request{Query: "q"}), "staan")
}

func TestRouter_RefusedQueryFallsBackWithoutCooldown(t *testing.T) {
	staan := &fakeProvider{err: &statusError{provider: "staan", status: 400}}
	r := testRouter(settings.SearchModeFallback, staan, &fakeProvider{})

	expectProviders(t, mustSearch(t, r, Request{Query: "a query that is too long"}), "mojeek")
	staan.err = nil
	expectProviders(t, mustSearch(t, r, Request{Query: "q"}), "staan")
}

func TestRouter_HangingProviderTimesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := testRouter(settings.SearchModeFallback, &fakeProvider{hang: true}, &fakeProvider{})
		start := time.Now()
		expectProviders(t, mustSearch(t, r, Request{Query: "q"}), "mojeek")
		if took := time.Since(start); took != time.Second {
			t.Fatalf("Expected the fallback after the provider timeout, took %s", took)
		}
	})
}

func TestRouter_CanceledSearchStops(t *testing.T) {
	staan, mojeek := &fakeProvider{hang: true}, &fakeProvider{}
	r := testRouter(settings.SearchModeFallback, staan, mojeek)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := r.Search(ctx, Request{Query: "q"}); err == nil {
		t.Fatal("Expected an error")
	}
	if mojeek.calls != 0 {
		t.Fatal("Expected no fallback for a caller that went away")
	}
	staan.hang = false
	expectProviders(t, mustSearch(t, r, Request{Query: "q"}), "staan")
}

func TestRouter_RoundRobinFollowsWeights(t *testing.T) {
	staan, mojeek := &fakeProvider{}, &fakeProvider{}
	r := testRouter(settings.SearchModeRoundRobin, staan, mojeek)

	var got []string
	for range 6 {
		got = append(got, mustSearch(t, r, Request{Query: "q"}).Providers...)
	}
	if want := []string{"staan", "mojeek", "staan", "staan", "mojeek", "staan"}; !slices.Equal(got, want) {
		t.Fatalf("Expected turns %v, got %v", want, got)
	}

	staan.err = errors.New("staan search provider request failed")
	for range 4 {
		expectProviders(t, mustSearch(t, r, Request{Query: "q"}), "mojeek")
	}
	if staan.calls > 4+1 {
		t.Fatalf("Expected a failed provider to lose its turns, got %d calls", staan.calls)
	}
}

func TestRouter_ChosenProviderHasNoFallback(t *testing.T) {
	staan := &fakeProvider{}
	mojeek := &fakeProvider{err: errors.New("mojeek search provider request failed")}
	r := testRouter(settings.SearchModeAggregate, staan, mojeek)

	_, err := r.Search(context.Background(), Request{Query: "q", Provider: "mojeek"})
	if err == nil || err.Error() != "mojeek search provider request failed" {
		t.Fatalf("Expected the chosen provider's error, got %v", err)
	}
	if staan.calls != 0 {
		t.Fatal("Expected the query to go to the chosen provider only")
	}
}

func TestRouter_RejectsUnknownProviderAndMode(t *testing.T) {
	r := testRouter(settings.SearchModeFallback, &fakeProvider{}, &fakeProvider{})
	for _, req := range []Request{{Query: "q", Provider: "brave"}, {Query: "q", Mode: "random"}} {
		_, err := r.Search(context.Background(), req)
		var requestErr *RequestError
		if !errors.As(err, &requestErr) {
			t.Errorf("Expected a request error for %+v, got %v", req, err)
		}
	}
}

func TestRouter_Aggregate(t *testing.T) {
	staan := &fakeProvider{urls: []string{"https://a.example", "https://both.example/page/"}}
	mojeek := &fakeProvider{urls: []string{"http://www.both.example/page?utm_source=x", "https://m.example"}}
	r := testRouter(settings.SearchModeFallback, staan, mojeek)

	resp := mustSearch(t, r, Request{Query: "q", Mode: "aggregate", Limit: 2})
	expectProviders(t, resp, "staan", "mojeek")
	want := []string{"http://www.both.example/page?utm_source=x", "https://a.example"}
	if got := urlsOf(resp.Results); !slices.Equal(got, want) {
		t.Fatalf("Expected %v, got %v", want, got)
	}
	if staan.last.Limit != aggregateDefaultLimit {
		t.Fatalf("Expected full pages to merge, asked for %d", staan.last.Limit)
	}

	staan.err = errors.New("staan search provider request failed")
	expectProviders(t, mustSearch(t, r, Request{Query: "q", Mode: "aggregate"}), "mojeek")

	mojeek.err = errors.New("mojeek search provider request failed")
	_, err := r.Search(context.Background(), Request{Query: "secret", Mode: "aggregate"})
	if err == nil || !strings.HasPrefix(err.Error(), "all search providers failed: ") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("Expected a safe error naming the failures, got %v", err)
	}
}

func TestRouter_AggregateWithTimeLimit(t *testing.T) {
	staan, mojeek := &fakeProvider{}, &fakeProvider{}
	r := testRouter(settings.SearchModeAggregate, staan, mojeek)

	expectProviders(t, mustSearch(t, r, Request{Query: "q", TimeLimit: "day"}), "mojeek")
	expectProviders(t, mustSearch(t, r, Request{Query: "q", TimeLimit: "week"}), "staan", "mojeek")

	mojeek.err = errors.New("mojeek search provider request failed")
	expectProviders(t, mustSearch(t, r, Request{Query: "q", TimeLimit: "day"}), "staan")
}

func TestMerge(t *testing.T) {
	first := Results{{Title: "low", URL: "https://x.example"}, {Title: "low", URL: "https://y.example"}, {Title: "again", URL: "https://x.example/"}}
	second := Results{{Title: "high", URL: "https://y.example"}}

	got := merge([]Results{first, second}, 10)
	if len(got) != 2 || got[0].Title != "high" || got[1].Title != "low" {
		t.Fatalf("Unexpected merge: %+v", got)
	}
	if got := merge(nil, 10); got == nil || len(got) != 0 {
		t.Fatalf("Expected an empty list, not null, got %#v", got)
	}
}

func TestComparableURL(t *testing.T) {
	same := []string{"https://example.com/a?b=1&c=2", "http://www.Example.com:80/a/?c=2&b=1&utm_medium=x#part", "https://example.com/a?b=1&c=2&gclid=z"}
	for _, u := range same[1:] {
		if comparableURL(u) != comparableURL(same[0]) {
			t.Errorf("Expected %s to equal %s", u, same[0])
		}
	}
	for _, u := range []string{"https://example.com/A?b=1&c=2", "https://example.com/a?b=2&c=2", "https://docs.example.com/a?b=1&c=2", "https://example.com:8443/a?b=1&c=2"} {
		if comparableURL(u) == comparableURL(same[0]) {
			t.Errorf("Expected %s to differ from %s", u, same[0])
		}
	}
}
