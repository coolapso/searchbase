package search

import (
	"net/url"
	"slices"
	"strings"
)

const (
	// aggregateDefaultLimit is how many merged results a search gets when it
	// sets no limit, as many as one provider's page.
	aggregateDefaultLimit = 10

	// rankConstant is reciprocal rank fusion's usual constant. It keeps one
	// provider's first result from outweighing a page that several found.
	rankConstant = 60
)

// trackingParams are query parameters that don't change the page.
var trackingParams = []string{"fbclid", "gclid", "dclid", "msclkid", "yclid", "igshid", "mc_cid", "mc_eid"}

type mergedResult struct {
	result Result
	rank   int
	score  float64
}

// merge combines the providers' results with reciprocal rank fusion: each
// result scores 1/(60+rank) in every list it is in, so pages that several
// providers found come first. A page keeps the title and snippet of the
// provider that ranked it highest. The lists' order breaks ties.
func merge(lists []Results, limit int) Results {
	var merged []*mergedResult
	byURL := make(map[string]*mergedResult)

	for _, list := range lists {
		inList := make(map[string]bool, len(list))
		for i, result := range list {
			key := comparableURL(result.URL)
			if inList[key] {
				continue
			}
			inList[key] = true

			rank := i + 1
			m, found := byURL[key]
			if !found {
				m = &mergedResult{result: result, rank: rank}
				byURL[key] = m
				merged = append(merged, m)
			} else if rank < m.rank {
				m.result, m.rank = result, rank
			}
			m.score += 1.0 / float64(rankConstant+rank)
		}
	}

	slices.SortStableFunc(merged, func(a, b *mergedResult) int {
		switch {
		case a.score > b.score:
			return -1
		case a.score < b.score:
			return 1
		}
		return 0
	})

	results := make(Results, 0, min(limit, len(merged)))
	for _, m := range merged[:min(limit, len(merged))] {
		results = append(results, m.result)
	}
	return results
}

// comparableURL is the form in which two providers' URLs of the same page are
// equal. It is only compared, never returned.
func comparableURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}

	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	if port := u.Port(); port != "" && port != "80" && port != "443" {
		host += ":" + port
	}

	query := u.Query()
	for name := range query {
		if strings.HasPrefix(name, "utm_") || slices.Contains(trackingParams, name) {
			query.Del(name)
		}
	}

	return host + strings.TrimRight(u.EscapedPath(), "/") + "?" + query.Encode()
}
