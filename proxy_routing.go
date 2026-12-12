package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
)

type proxyConfig struct {
	requestDefaults    *requestDefaults
	BrowserConcurrency *int                `json:"browser_concurrency"`
	MaxConcurrency     int                 `json:"max_concurrency"`
	Proxies            map[string]string   `json:"proxies"`
	Pools              map[string][]string `json:"pools"`
}

type proxyPool struct {
	members           []string
	browserCompatible bool
	next              atomic.Uint64
}

func (p *proxyPool) choose() string {
	return p.members[(p.next.Add(1)-1)%uint64(len(p.members))]
}

type proxyRoutes struct {
	endpoints map[string]*url.URL
	pools     map[string]*proxyPool
}

func loadProxyConfig(path string) (proxyConfig, error) {
	if path == "" {
		return proxyConfig{}, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return proxyConfig{}, fmt.Errorf("open proxy config: %w", err)
	}
	defer func() { _ = file.Close() }()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	var config *proxyConfig
	if err := decoder.Decode(&config); err != nil || config == nil {
		return proxyConfig{}, errors.New("invalid proxy config JSON")
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return proxyConfig{}, errors.New("proxy config must contain one JSON object")
	}
	return *config, nil
}

func (c proxyConfig) routes() (proxyRoutes, error) {
	if c.MaxConcurrency < 0 {
		return proxyRoutes{}, errors.New("max_concurrency must be nonnegative")
	}
	if c.BrowserConcurrency != nil && *c.BrowserConcurrency < 1 {
		return proxyRoutes{}, errors.New("browser_concurrency must be a positive integer")
	}
	routes := proxyRoutes{
		endpoints: make(map[string]*url.URL, len(c.Proxies)),
		pools:     make(map[string]*proxyPool, len(c.Pools)),
	}
	for name, address := range c.Proxies {
		endpoint, err := url.Parse(address)
		if !validRouteName(name) || err != nil || !validProxyURL(endpoint) {
			return proxyRoutes{}, fmt.Errorf("invalid proxy endpoint %q", name)
		}
		routes.endpoints[name] = endpoint
	}
	for name, members := range c.Pools {
		if !validRouteName(name) || routes.endpoints[name] != nil || len(members) == 0 {
			return proxyRoutes{}, fmt.Errorf("invalid proxy pool %q", name)
		}
		seen := make(map[string]bool, len(members))
		browserCompatible := true
		for _, member := range members {
			endpoint := routes.endpoints[member]
			if endpoint == nil || seen[endpoint.String()] {
				return proxyRoutes{}, fmt.Errorf("invalid or duplicate member in proxy pool %q", name)
			}
			seen[endpoint.String()] = true
			browserCompatible = browserCompatible && endpoint.User == nil
		}
		routes.pools[name] = &proxyPool{members: members, browserCompatible: browserCompatible}
	}
	return routes, nil
}

var routeNamePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func validRouteName(name string) bool {
	return routeNamePattern.MatchString(name)
}

func validProxyURL(endpoint *url.URL) bool {
	switch endpoint.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return false
	}
	return endpoint.Hostname() != "" && !strings.ContainsAny(endpoint.Host, ";,=") && endpoint.Path == "" && !endpoint.ForceQuery &&
		endpoint.RawQuery == "" && endpoint.Fragment == ""
}
