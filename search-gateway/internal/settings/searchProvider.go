package settings

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/viper"
)

// Search modes: how the gateway uses its providers when there are several.
const (
	SearchModeFallback   = "fallback"
	SearchModeRoundRobin = "round_robin"
	SearchModeAggregate  = "aggregate"
)

// SearchModes lists the accepted search modes.
var SearchModes = []string{SearchModeFallback, SearchModeRoundRobin, SearchModeAggregate}

// Search groups the configured search providers and how they are used.
type Search struct {
	providers       []*SearchProvider
	mode            string
	providerTimeout time.Duration
}

// Providers returns the configured providers in order of preference.
func (s *Search) Providers() []*SearchProvider { return s.providers }
func (s *Search) Mode() string                 { return s.mode }

// ProviderTimeout is how long one provider may take when there are several.
func (s *Search) ProviderTimeout() time.Duration { return s.providerTimeout }

// ProviderNames returns the configured providers' names in order of preference.
func (s *Search) ProviderNames() []string {
	names := make([]string, 0, len(s.providers))
	for _, p := range s.providers {
		names = append(names, p.name)
	}
	return names
}

// SearchProvider stores startup configuration for one search backend.
type SearchProvider struct {
	name    string
	address string
	token   string
	weight  int
}

func (sp *SearchProvider) Name() string    { return sp.name }
func (sp *SearchProvider) Address() string { return sp.address }
func (sp *SearchProvider) Token() string   { return sp.token }

// Weight is the provider's share of searches in round_robin mode.
func (sp *SearchProvider) Weight() int { return sp.weight }

type providerSpec struct {
	addressEnv string
	tokenEnv   string
}

var providerSpecs = map[string]providerSpec{
	"searchbase_ddg": {},
	"ddgs":           {addressEnv: "DDGS_PROVIDER_ADDRESS"},
	"searxng":        {addressEnv: "SEARXNG_PROVIDER_ADDRESS"},
	"brave":          {tokenEnv: "BRAVE_API_TOKEN"},
	"mojeek":         {tokenEnv: "MOJEEK_API_KEY"},
	"staan":          {tokenEnv: "STAAN_API_KEY"},
}

// newSearch reads SEARCHBASE_SEARCH_PROVIDER, one provider or a comma-separated
// list, and the settings that say how several providers are used.
func newSearch(v *viper.Viper) (*Search, error) {
	s := &Search{
		mode:            strings.ToLower(strings.TrimSpace(v.GetString("SEARCH_MODE"))),
		providerTimeout: time.Duration(v.GetInt("SEARCH_PROVIDER_TIMEOUT")) * time.Second,
	}

	if !slices.Contains(SearchModes, s.mode) {
		return nil, fmt.Errorf("unsupported search mode: SEARCHBASE_SEARCH_MODE must be one of %s", strings.Join(SearchModes, ", "))
	}
	if s.providerTimeout <= 0 {
		return nil, fmt.Errorf("invalid search provider timeout: SEARCHBASE_SEARCH_PROVIDER_TIMEOUT must be a number of seconds, 1 or more")
	}

	for _, name := range strings.Split(v.GetString("SEARCH_PROVIDER"), ",") {
		name = strings.TrimSpace(name)
		if slices.Contains(s.ProviderNames(), name) {
			return nil, fmt.Errorf("search provider set twice: %s", name)
		}
		p, err := newSearchProvider(v, name)
		if err != nil {
			return nil, err
		}
		s.providers = append(s.providers, p)
	}

	if err := s.setWeights(v.GetString("SEARCH_PROVIDER_WEIGHTS")); err != nil {
		return nil, err
	}

	return s, nil
}

func newSearchProvider(v *viper.Viper, name string) (*SearchProvider, error) {
	spec, ok := providerSpecs[name]
	if !ok {
		return nil, fmt.Errorf("unsupported search provider: %s", name)
	}

	p := &SearchProvider{name: name, weight: 1}
	if spec.addressEnv != "" {
		p.address = v.GetString(spec.addressEnv)
		if p.address == "" {
			return nil, fmt.Errorf("provider address not set: searchbase provider %s requires SEARCHBASE_%s", name, spec.addressEnv)
		}
	}
	if spec.tokenEnv != "" {
		p.token = v.GetString(spec.tokenEnv)
		if p.token == "" {
			return nil, fmt.Errorf("provider API Token not set: searchbase provider %s requires SEARCHBASE_%s", name, spec.tokenEnv)
		}
	}

	return p, nil
}

// setWeights applies a list such as "staan=3,mojeek=1". Providers it leaves out
// keep a weight of 1.
func (s *Search) setWeights(weights string) error {
	if strings.TrimSpace(weights) == "" {
		return nil
	}

	for _, entry := range strings.Split(weights, ",") {
		name, value, _ := strings.Cut(entry, "=")
		name = strings.TrimSpace(name)
		weight, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || weight < 1 || weight > 1000 {
			return fmt.Errorf("invalid search provider weights: SEARCHBASE_SEARCH_PROVIDER_WEIGHTS must look like staan=3,mojeek=1, with weights from 1 to 1000")
		}
		i := slices.Index(s.ProviderNames(), name)
		if i < 0 {
			return fmt.Errorf("invalid search provider weights: %s is not in SEARCHBASE_SEARCH_PROVIDER", name)
		}
		s.providers[i].weight = weight
	}

	return nil
}
